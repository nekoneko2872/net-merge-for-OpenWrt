package updater

import (
	"encoding/json"
	"testing"
)

func stableRelease() release {
	f := false
	r := release{Tag: "v0.10.0", Draft: &f, Prerelease: &f}
	for _, file := range []string{"net-merge-0.10.0-r10.apk", "luci-app-net-merge-0.10.0-r10.apk",
		"luci-i18n-net-merge-ja-0.10.0-r10.apk", sumsName, keyName} {
		r.Assets = append(r.Assets, ghAsset{file, "sha256:" + keyPin, 178})
	}
	return r
}
func parsed(r release) (candidate, error) {
	b, e := json.Marshal(r)
	if e != nil {
		return candidate{}, e
	}
	return parseRelease(b)
}

func TestReleaseAndApproval(t *testing.T) {
	r := stableRelease()
	c, e := parsed(r)
	if e != nil || c.Version != "0.10.0-r10" {
		t.Fatal(c, e)
	}
	r.Assets[0], r.Assets[4] = r.Assets[4], r.Assets[0]
	d, e := parsed(r)
	if e != nil || d.ticket() != c.ticket() {
		t.Fatal("order changed approval", e)
	}
	r.Assets[2].Size++
	d, e = parsed(r)
	if e != nil || d.ticket() == c.ticket() {
		t.Fatal("approval survived changed asset", e)
	}
}
func TestInvalidRelease(t *testing.T) {
	for n, edit := range map[string]func(*release){
		"draft":              func(r *release) { v := true; r.Draft = &v },
		"prerelease":         func(r *release) { v := true; r.Prerelease = &v },
		"unknown":            func(r *release) { r.Draft = nil },
		"path":               func(r *release) { r.Tag = "v1.2.3/extra" },
		"duplicate":          func(r *release) { r.Assets = append(r.Assets, r.Assets[1]) },
		"missing":            func(r *release) { r.Assets = r.Assets[1:] },
		"size":               func(r *release) { r.Assets[0].Size = 1 << 30 },
		"unpinned":           func(r *release) { r.Assets[4].Digest = "sha256:" + fixtureHash([]byte("another key")) },
		"no digest":          func(r *release) { r.Assets[2].Digest = "" },
		"multiple revisions": func(r *release) { a := r.Assets[0]; a.Name = "net-merge-0.10.0-r1.apk"; r.Assets = append(r.Assets, a) },
	} {
		t.Run(n, func(t *testing.T) {
			r := stableRelease()
			edit(&r)
			if _, e := parsed(r); e == nil {
				t.Fatal("unexpected accepted release")
			}
		})
	}
}
func TestMonotonic(t *testing.T) {
	inOrder := []string{"0.1.2-r1", "0.1.2-r2", "0.1.2-r10", "0.1.9-r1", "0.1.10-r1", "0.2.0-r1", "1.0.0-r0"}
	for i, a := range inOrder {
		for j, b := range inOrder {
			v, e := compare(a, b)
			if e != nil || i == j && v != 0 || i < j && v != -1 || i > j && v != 1 {
				t.Fatal(a, b, v, e)
			}
		}
	}
	for _, a := range []string{"0.1.1", "0.1.1-rc1", "0.1.1-r01", "1.0.0+shim-r1", "0.1.1-r1/../foo", "0.1.1-r4294967296"} {
		if _, e := compare(a, a); e != nil {
			continue
		}
		t.Fatal("accepted", a)
	}
}

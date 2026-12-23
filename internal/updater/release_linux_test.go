package updater

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func stableRelease() release {
	f := false
	r := release{Tag: "v0.10.0", Draft: &f, Prerelease: &f}
	for _, file := range []string{"net-merge-0.10.0-r10.apk", "luci-app-net-merge-0.10.0-r10.apk",
		"luci-i18n-net-merge-ja-0.10.0-r10.apk", sumsName, keyName} {
		r.Assets = append(r.Assets, ghAsset{Name: file, Digest: "sha256:" + keyPin, Size: 178, URL: assetURL(uint64(len(r.Assets) + 1))})
	}
	return r
}
func parsed(r release) (candidate, error) {
	b, e := json.Marshal(r)
	if e != nil {
		return candidate{}, e
	}
	return parseRelease(b, platform{legacyArch, legacyTarget})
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
	r.Assets[2].Size--
	r.Assets[2].URL = assetURL(99)
	d, e = parsed(r)
	if e != nil || d.ticket() == c.ticket() {
		t.Fatal("approval survived asset replacement", e)
	}
}

func TestAPIRequests(t *testing.T) {
	meta, err := fetchArgs(latestURL)
	if err != nil || !slices.Equal(meta, []string{"-T", "15", "-O", "-", latestURL}) {
		t.Fatal(meta, err)
	}
	url := "https://api.github.com/repos/nekoneko2872/net-merge-for-OpenWrt/releases/assets/929065460"
	data, err := fetchArgs(url)
	if err != nil || !slices.Equal(data, []string{"-T", "20", "--header=Accept: application/octet-stream", "-O", "-", url}) {
		t.Fatal(data, err)
	}
	for _, bad := range []string{"", "1", "https://example.org/assets/1", assetBase + "0", assetBase + "01", assetBase + "1?x", assetBase + "1/../2", assetBase + "18446744073709551616"} {
		r := stableRelease()
		r.Assets[0].URL = bad
		if _, err := parsed(r); err == nil {
			t.Errorf("accepted invalid URL %q", bad)
		}
	}
}
func TestInvalidRelease(t *testing.T) {
	for n, edit := range map[string]func(*release){
		"draft":        func(r *release) { v := true; r.Draft = &v },
		"prerelease":   func(r *release) { v := true; r.Prerelease = &v },
		"unknown":      func(r *release) { r.Draft = nil },
		"path":         func(r *release) { r.Tag = "v1.2.3/extra" },
		"duplicate":    func(r *release) { r.Assets = append(r.Assets, r.Assets[1]) },
		"duplicate ID": func(r *release) { r.Assets[2].URL = r.Assets[1].URL },
		"missing":      func(r *release) { r.Assets = r.Assets[1:] },
		"size":         func(r *release) { r.Assets[0].Size = 1 << 30 },
		"unpinned":     func(r *release) { r.Assets[4].Digest = "sha256:" + fixtureHash([]byte("another key")) },
		"no digest":    func(r *release) { r.Assets[2].Digest = "" },
		"multiple UI revisions": func(r *release) {
			a := r.Assets[1]
			a.Name = "luci-app-net-merge-0.10.0-r3.apk"
			r.Assets = append(r.Assets, a)
		},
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

func TestReleaseTransport(t *testing.T) {
	c, err := parsed(stableRelease())
	if err != nil {
		t.Fatal(err)
	}
	// 5 direct downloads, or just one failed direct + 5 API downloads.
	for _, blocked := range []bool{true, false} {
		direct, api := 0, 0
		get := releaseDownloader(c, func(url, p string, size int64) error {
			a, e := fetchArgs(url)
			if e != nil || a[len(a)-1] != url {
				t.Fatal(url, a, e)
			}
			if strings.HasPrefix(url, browserBase) {
				direct++
				if url != browserBase+c.Tag+"/"+p || slices.Contains(a, "--header=Accept: application/octet-stream") {
					t.Fatal(url, a)
				}
				if blocked {
					return errTransport
				}
			} else {
				api++
			}
			return nil
		})
		for name, id := range c.AssetIDs {
			if e := get(assetURL(id), name, c.Sizes[name]); e != nil {
				t.Fatal(e)
			}
		}
		if blocked && (direct != 1 || api != 5) || !blocked && (direct != 5 || api != 0) {
			t.Fatal(blocked, direct, api)
		}
	}
	n := 0
	fail := releaseDownloader(c, func(string, string, int64) error { n++; return errors.New("size mismatch") })
	if fail(assetURL(c.AssetIDs[keyName]), keyName, 178) == nil || n != 1 {
		t.Fatal(n)
	}
	if fail(assetURL(999), keyName, 178) == nil || n != 1 {
		t.Fatal(n)
	}
	for _, s := range []string{browserBase + "v1.2.3/../x", browserBase + "v1.2.3/x?token=y", browserBase + "not-a-tag/x", browserBase + "v1.2.3/.x"} {
		if _, err := fetchArgs(s); err == nil {
			t.Fatal(s)
		}
	}
}
func TestRateResetNote(t *testing.T) {
	now := time.Unix(1000000, 0)
	if got := rateResetNote([]byte(`{"resources":{"core":{"remaining":0,"reset":1002000}}}`), now); !strings.Contains(got, "1970-01-12T14:20:00Z") {
		t.Fatal(got)
	}
	for _, s := range []string{`{}`, `{"resources":{"core":{"reset":1002000}}}`, `{"resources":{"core":{"remaining":1,"reset":1002000}}}`} {
		if got := rateResetNote([]byte(s), now); got != "" {
			t.Fatal(got)
		}
	}
}

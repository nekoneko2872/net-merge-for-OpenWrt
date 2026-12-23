package updater

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func fixtureHash(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

type txnFixture struct {
	txn                                                       transaction
	c                                                         candidate
	body                                                      map[string][]byte
	commandError, wrongMeta, wrongArch, extraPlan, spaceError bool
	calls                                                     []string
	downloads                                                 []string
	version                                                   string
}

func newTxn(t *testing.T) *txnFixture {
	t.Helper()
	f := &txnFixture{c: candidate{Tag: "v1.2.1", Version: "1.2.1-r1", Arch: "x86_64", Sizes: map[string]int64{}, Hashes: map[string]string{}, AssetIDs: map[string]uint64{}}, body: map[string][]byte{}, version: "1.2.0-r1"}
	f.body[keyName] = []byte("public key fixture")
	var manifest string
	for _, p := range packageNames {
		file := f.c.file(p)
		f.body[file] = []byte(p)
		manifest += fixtureHash(f.body[file]) + "  " + file + "\n"
	}
	f.body[f.c.manifest()] = []byte(manifest + fixtureHash(f.body[keyName]) + "  " + keyName + "\n")
	for file, b := range f.body {
		f.c.Sizes[file] = int64(len(b))
		f.c.Hashes[file] = fixtureHash(b)
		f.c.AssetIDs[file] = uint64(len(f.c.AssetIDs) + 1)
	}
	f.txn = transaction{
		tmp: t.TempDir(), overlay: "/overlay", keyHash: fixtureHash(f.body[keyName]),
		current: func() (string, error) { return f.version, nil },
		space: func(p string, n int64) error {
			if n < apkMiB {
				t.Fatal("no headroom")
			}
			if p == "/overlay" && f.spaceError {
				return errors.New("full")
			}
			return nil
		},
		fetch: func(u, path string, n int64) error {
			file := filepath.Base(path)
			f.downloads = append(f.downloads, file)
			if u != assetURL(f.c.AssetIDs[file]) {
				t.Fatalf("unexpected download URL %q", u)
			}
			st, err := os.Stat(filepath.Dir(path))
			if err != nil || st.Mode().Perm() != 0700 {
				t.Fatalf("unsafe staging path %q: %v", path, err)
			}
			return os.WriteFile(path, f.body[file], 0600)
		},
		apk: func(commit bool, args ...string) ([]byte, error) {
			if len(args) < 3 || args[0] != "--keys-dir" || filepath.Base(args[1]) != "keys" || !filepath.IsAbs(args[1]) {
				t.Fatalf("no private trust dir: %v", args)
			}
			keys, err := os.ReadDir(args[1])
			if err != nil || len(keys) != 1 || keys[0].Name() != keyName {
				t.Fatalf("bad keys dir: %v", err)
			}
			f.calls = append(f.calls, args[2])
			switch args[2] {
			case "verify":
				if f.commandError {
					return nil, errors.New("untrusted signature")
				}
				if commit || len(args) != 6 {
					t.Fatal(args)
				}
			case "adbdump":
				name := ""
				for _, n := range packageNames {
					if filepath.Base(args[len(args)-1]) == f.c.file(n) {
						name = n
					}
				}
				if f.wrongMeta {
					name = "different-package"
				}
				if commit {
					t.Fatal("adbdump writes packages")
				}
				arch := wantArch(name, f.c.Arch)
				if f.wrongArch && name == "net-merge" {
					arch = legacyArch
				}
				return json.Marshal(map[string]any{"info": apkInfo{Name: name, Version: f.c.Version, Arch: arch, InstalledSize: 3 * apkMiB}})
			case "add":
				if !commit {
					if len(args) != 8 || args[3] != "--simulate" || args[4] != "--force-non-repository" {
						t.Fatal(args)
					}
					var lines []string
					for i, p := range packageNames {
						lines = append(lines, fmt.Sprintf("(%d/3) Upgrading %s (%s -> %s)", i+1, p, f.version, f.c.Version))
					}
					if f.extraPlan {
						lines = append(lines, "(4/4) Purging unrelated (1.0-r0)")
					}
					return []byte(strings.Join(lines, "\n") + "\nOK\n"), nil
				}
				if len(args) != 7 || args[3] != "--force-non-repository" || slices.Contains(args, "--simulate") {
					t.Fatal(args)
				}
				f.calls = append(f.calls, "commit")
				f.version = f.c.Version
			default:
				t.Fatal("unexpected apk invocation", args)
			}
			return nil, nil
		},
	}
	return f
}

func TestAPKTransaction(t *testing.T) {
	f := newTxn(t)
	if err := f.txn.apply(f.c); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.calls, []string{"verify", "adbdump", "adbdump", "adbdump", "add", "add", "commit"}) {
		t.Fatal(f.calls)
	}
	if ls, e := os.ReadDir(f.txn.tmp); e != nil || len(ls) != 0 {
		t.Fatal("staging residue")
	}
	if err := f.txn.apply(f.c); err == nil {
		t.Fatal("same version accepted")
	}
}

func TestAPKTransactionRefusals(t *testing.T) {
	for name, edit := range map[string]func(*txnFixture){
		"downgrade":                 func(f *txnFixture) { f.version = "1.3.0-r1" },
		"mismatched tag":            func(f *txnFixture) { f.c.Tag = "v1.2.2" },
		"asset replaced":            func(f *txnFixture) { f.body[f.c.file("net-merge")] = []byte("new-merge") },
		"oversize asset":            func(f *txnFixture) { f.c.Sizes[f.c.manifest()] = 16<<10 + 1 },
		"missing digest":            func(f *txnFixture) { delete(f.c.Hashes, f.c.manifest()) },
		"rotated key":               func(f *txnFixture) { f.txn.keyHash = strings.Repeat("a", 64) },
		"wrong signature":           func(f *txnFixture) { f.commandError = true },
		"wrong signed architecture": func(f *txnFixture) { f.wrongArch = true },
		"wrong signed name":         func(f *txnFixture) { f.wrongMeta = true },
		"overlay full":              func(f *txnFixture) { f.spaceError = true },
		"unexpected solver change":  func(f *txnFixture) { f.extraPlan = true },
		"release manifest does not cover files": func(f *txnFixture) {
			b := []byte("broken manifest")
			f.body[f.c.manifest()] = b
			f.c.Hashes[f.c.manifest()] = fixtureHash(b)
			f.c.Sizes[f.c.manifest()] = int64(len(b))
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTxn(t)
			edit(f)
			if err := f.txn.apply(f.c); err == nil || slices.Contains(f.calls, "commit") {
				t.Fatal("did not fail closed", err, f.calls)
			}
			if files, e := os.ReadDir(f.txn.tmp); e != nil || len(files) != 0 {
				t.Fatal("staging residue")
			}
		})
	}
}
func TestInstalledReleaseSet(t *testing.T) {
	var ps []apkInfo
	for _, p := range packageNames {
		ps = append(ps, apkInfo{Name: p, Version: "1.2.3-r1", Arch: wantArch(p, "x86_64"), Status: []string{"installed"}})
	}
	check := func(want bool) {
		t.Helper()
		b, _ := json.Marshal(ps)
		_, err := localVersion(b, "x86_64")
		if (err == nil) != want {
			t.Fatal(ps, err)
		}
	}
	check(true)
	ps[2].Arch = legacyArch
	check(false)
	ps[2].Arch = "x86_64"
	ps[1].Status = []string{"installed", "broken-files"}
	check(false)
	ps[1].Status = []string{"installed"}
	ps[1].Version = "1.1.0-r1"
	check(false)
	ps[1].Version = "1.2.3-r1"
	ps[1].Arch = "all"
	check(false)
	ps[1] = ps[0]
	check(false)
	ps = ps[:2]
	check(false)
}

func TestRejectBadManifestBeforeAPKDownloads(t *testing.T) {
	f := newTxn(t)
	f.body[f.c.manifest()] = []byte("wrong manifest")
	f.c.Hashes[f.c.manifest()] = fixtureHash(f.body[f.c.manifest()])
	f.c.Sizes[f.c.manifest()] = int64(len(f.body[f.c.manifest()]))
	if err := f.txn.apply(f.c); err == nil {
		t.Fatal("bad manifest accepted")
	}
	if !slices.Equal(f.downloads, []string{keyName, f.c.manifest()}) || len(f.calls) != 0 {
		t.Fatalf("wasted work downloading or reading APKs: %v %v", f.downloads, f.calls)
	}
}

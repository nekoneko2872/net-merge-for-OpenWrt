package updater

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	legacyArch   = "aarch64_cortex-a53"
	legacyTarget = "qualcommax/ipq807x"
	apkMiB       = 1 << 20
)

type apkInfo struct {
	Name          string
	Version       string
	Arch          string
	Status        []string
	InstalledSize int64 `json:"installed-size"`
}

func wantArch(name, arch string) string {
	if name == "net-merge" {
		return arch
	}
	return "noarch"
}

// Keep diagnostics and JSON bounded, but always drain the child's pipes.
// In particular, a verbose post-install script must not interrupt apk add.
type apkOutput struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (b *apkOutput) Write(p []byte) (int, error) {
	n := len(p)
	if n > b.max-b.buf.Len() {
		p = p[:b.max-b.buf.Len()]
		b.truncated = true
	}
	_, _ = b.buf.Write(p)
	return n, nil
}

func runAPK(commit bool, args ...string) ([]byte, error) {
	// OpenWrt installs apk here. Don't inherit repositories, alternate config,
	// proxies, package-manager overrides, or PATH from rpcd.
	ctx := context.Background()
	if !commit {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/apk", append([]string{"--repositories-file", "/dev/null", "--no-network", "--no-cache"}, args...)...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "HOME=/root"}
	out, diag := &apkOutput{max: 256 << 10}, &apkOutput{max: 512}
	cmd.Stdout = out
	cmd.Stderr = diag
	if err := cmd.Run(); err != nil {
		note := strings.TrimSpace(diag.buf.String())
		if note == "" {
			note = string(out.buf.Bytes()[:min(512, out.buf.Len())])
		}
		return nil, fmt.Errorf("apk failed: %w: %s", err, strings.TrimSpace(note))
	}
	if !commit && out.truncated {
		return nil, errors.New("apk output exceeds safety limit")
	}
	return out.buf.Bytes(), nil
}

func readAPKSmall(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s too large", filepath.Base(path))
	}
	return b, err
}

func localVersion(b []byte, arch string) (string, error) {
	var records []apkInfo
	bad := errors.New("all three release APKs must be installed at the same supported version and architecture, with no broken files or scripts")
	if json.Unmarshal(b, &records) != nil || len(records) != len(packageNames) {
		return "", bad
	}
	ref := records[0].Version
	if _, err := compare(ref, ref); err != nil {
		return "", bad
	}
	seen := map[string]bool{}
	for _, p := range records {
		if !slices.Contains(packageNames, p.Name) || seen[p.Name] || p.Version != ref || p.Arch != wantArch(p.Name, arch) || !slices.Equal(p.Status, []string{"installed"}) {
			return "", bad
		}
		seen[p.Name] = true
	}
	return ref, nil
}

func installedVersion() (string, error) {
	pl, err := readPlatform()
	if err != nil {
		return "", err
	}
	b, err := runAPK(false, append([]string{"query", "--from", "installed", "--match", "name", "--fields", "name,version,arch,status", "--format", "json"}, packageNames...)...)
	if err != nil {
		return "", err
	}
	return localVersion(b, pl.arch)
}

func enoughSpace(path string, bytes int64) error {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil {
		return err
	}
	if fs.Bsize <= 0 || uint64(fs.Bavail) < uint64((bytes+int64(fs.Bsize)-1)/int64(fs.Bsize)) {
		return fmt.Errorf("not enough space on %s (need %d KiB free)", path, (bytes+1023)/1024)
	}
	return nil
}

func hashFile(path string, size int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, size+1))
	if err != nil {
		return "", err
	}
	if n != size {
		return "", fmt.Errorf("wrong length: %s", filepath.Base(path))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Parse data only, never pass remote paths to sha256sum or the shell.
func checkManifest(b []byte, want map[string]string) error {
	seen := map[string]bool{}
	for l := range strings.SplitSeq(strings.TrimSuffix(string(b), "\n"), "\n") {
		sum, name, ok := strings.Cut(l, "  ")
		expect, found := want[name]
		if !ok || !found || seen[name] || sum != expect {
			return errors.New("invalid SHA256SUMS or mismatched checksum")
		}
		seen[name] = true
	}
	if len(want) != len(seen) {
		return errors.New("incomplete SHA256SUMS")
	}
	return nil
}

// Require exactly the three expected upgrades in apk v3's C-locale simulation.
// In particular, a solver plan removing another package is not authorized.
func checkPlan(b []byte, old, new string) error {
	left := map[string]bool{}
	for _, p := range packageNames {
		left["Upgrading "+p+" ("+old+" -> "+new+")"] = true
	}
	step := 0
	for line := range strings.SplitSeq(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line == "OK" || strings.HasPrefix(line, "OK:") {
			continue
		}
		step++
		desc, ok := strings.CutPrefix(line, fmt.Sprintf("(%d/%d) ", step, len(packageNames)))
		if !ok || !left[desc] {
			return errors.New("apk simulation proposes changes other than the three expected upgrades")
		}
		delete(left, desc)
	}
	if len(left) != 0 {
		return errors.New("apk simulation did not confirm all three upgrades")
	}
	return nil
}

type transaction struct {
	tmp     string
	overlay string
	keyHash string
	current func() (string, error)
	space   func(string, int64) error
	fetch   func(string, string, int64) error
	apk     func(bool, ...string) ([]byte, error)
}

func install(c candidate) error {
	pl, err := readPlatform()
	if err != nil {
		return err
	}
	if c.Arch != pl.arch || c.Legacy && !pl.legacy() {
		return errors.New("release does not match the installed OpenWrt platform")
	}
	store, err := persistentStore()
	if err != nil {
		return err
	}
	t := transaction{"/tmp", store, keyPin, installedVersion, enoughSpace, releaseDownloader(c, fetchFile), runAPK}
	return t.apply(c)
}

func (t transaction) apply(c candidate) error {
	old, err := t.current()
	if err != nil {
		return err
	}
	cmp, err := compare(c.Version, old)
	base, _, ok := strings.Cut(c.Version, "-r")
	if err != nil || cmp <= 0 || !ok || c.Tag != "v"+base {
		return errors.New("target must be a strictly newer stable release")
	}
	manifest := c.manifest()
	files := []string{keyName, manifest}
	for _, name := range packageNames {
		files = append(files, c.file(name))
	}
	size := int64(0)
	want := make(map[string]string, len(files)-1)
	for _, f := range files {
		limit := int64(32 * apkMiB)
		if f == keyName || f == manifest {
			limit = 16 << 10
		}
		n := c.Sizes[f]
		h := strings.TrimPrefix(c.Hashes[f], "sha256:")
		if n <= 0 || n > limit || len(h) != 64 || c.AssetIDs[f] == 0 {
			return fmt.Errorf("missing or unsafe release asset: %s", f)
		}
		size += n
		if f != manifest {
			want[f] = h
		}
	}
	if err = t.space(t.tmp, size+apkMiB); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(t.tmp, "net-merge-apk-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	keys := filepath.Join(dir, "keys")
	if err = os.Mkdir(keys, 0700); err != nil {
		return err
	}
	for _, f := range files {
		p := filepath.Join(dir, f)
		if f == keyName {
			p = filepath.Join(keys, keyName)
		}
		if err = t.fetch(assetURL(c.AssetIDs[f]), p, c.Sizes[f]); err != nil {
			return fmt.Errorf("download %s: %w", f, err)
		}
		h, err := hashFile(p, c.Sizes[f])
		if err != nil {
			return err
		}
		if h != strings.TrimPrefix(c.Hashes[f], "sha256:") {
			return fmt.Errorf("asset digest mismatch: %s", f)
		}
		if f == keyName && h != t.keyHash {
			return errors.New("publisher signing key changed; manual verification required")
		}
		// The key and matching manifest are small. Refuse an inconsistent
		// release before fetching any large APKs. Each APK is still verified
		// against this digest and the publisher signature before installation.
		if f == manifest {
			b, err := readAPKSmall(p, 16<<10)
			if err != nil {
				return err
			}
			if err = checkManifest(b, want); err != nil {
				return err
			}
		}
	}
	cmd := func(commit bool, args ...string) ([]byte, error) {
		return t.apk(commit, append([]string{"--keys-dir", keys}, args...)...)
	}
	paths := make([]string, 0, len(packageNames))
	for _, p := range packageNames {
		paths = append(paths, filepath.Join(dir, c.file(p)))
	}
	if _, err = cmd(false, append([]string{"verify"}, paths...)...); err != nil {
		return err
	}
	bytesNeeded := int64(apkMiB)
	for i, p := range packageNames {
		b, err := cmd(false, "adbdump", "--format", "json", paths[i])
		if err != nil {
			return err
		}
		var m struct{ Info apkInfo }
		if json.Unmarshal(b, &m) != nil || m.Info.Name != p || m.Info.Version != c.Version || m.Info.Arch != wantArch(p, c.Arch) || m.Info.InstalledSize <= 0 || m.Info.InstalledSize > 128*apkMiB {
			return fmt.Errorf("unexpected signed metadata for %s", p)
		}
		bytesNeeded += m.Info.InstalledSize
	}
	if err = t.space(t.overlay, bytesNeeded); err != nil {
		return err
	}
	sim, err := cmd(false, append([]string{"add", "--simulate", "--force-non-repository"}, paths...)...)
	if err != nil {
		return err
	}
	if err = checkPlan(sim, old, c.Version); err != nil {
		return err
	}
	if v, e := t.current(); e != nil || v != old {
		return errors.New("installed packages changed during preflight; check again")
	}
	if _, err = cmd(true, append([]string{"add", "--force-non-repository"}, paths...)...); err != nil {
		return fmt.Errorf("installation failed; inspect apk status before retrying: %w", err)
	}
	if v, e := t.current(); e != nil || v != c.Version {
		return errors.New("apk finished but the installed package set could not be confirmed; inspect apk status")
	}
	return nil
}

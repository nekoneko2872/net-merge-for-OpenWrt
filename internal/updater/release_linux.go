// Package updater checks only this project's stable GitHub release. Network
// access uses OpenWrt's TLS client so the controller need not embed a TLS stack.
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
	"strconv"
	"strings"
	"time"
)

const (
	repo         = "nekoneko2872/net-merge-for-OpenWrt"
	latestURL    = "https://api.github.com/repos/" + repo + "/releases/latest"
	downloadBase = "https://github.com/" + repo + "/releases/download/"
	keyName      = "net-merge-public.pem"
	sumsName     = "SHA256SUMS"
	// The existing v0.1.2 installer pins this signing key. Rotation requires
	// an independently trusted update, not simply an asset from a new release.
	keyPin = "3d6cc8218baebdcd92a8e76029719dc8b66d2962412f9e9a33fac31f8fd9a3e0"
)

var packageNames = []string{"luci-app-net-merge", "luci-i18n-net-merge-ja", "net-merge"}

type candidate struct {
	Tag, Version string
	Sizes        map[string]int64
	Hashes       map[string]string
}

func (c candidate) file(name string) string { return name + "-" + c.Version + ".apk" }

func (c candidate) ticket() string {
	// json.Marshal sorts map keys. The approval covers these exact assets,
	// not whatever GitHub happens to serve as latest when installation starts.
	b, _ := json.Marshal(c)
	hash := sha256.Sum256(b)
	return hex.EncodeToString(hash[:])
}

func versionParts(s string) ([4]uint64, error) {
	var parts [4]uint64
	base, rev, ok := strings.Cut(s, "-r")
	ns := strings.Split(base, ".")
	if !ok || len(ns) != 3 {
		return parts, errors.New("unsupported package version")
	}
	for i, x := range append(ns, rev) {
		if x == "" || len(x) > 1 && x[0] == '0' || strings.Trim(x, "0123456789") != "" {
			return parts, errors.New("unsupported package version")
		}
		n, err := strconv.ParseUint(x, 10, 32)
		if err != nil {
			return parts, errors.New("unsupported package version")
		}
		parts[i] = n
	}
	return parts, nil
}
func compare(a, b string) (int, error) {
	p, err := versionParts(a)
	if err != nil {
		return 0, err
	}
	q, err := versionParts(b)
	if err != nil {
		return 0, err
	}
	for i := range p {
		if p[i] < q[i] {
			return -1, nil
		}
		if p[i] > q[i] {
			return 1, nil
		}
	}
	return 0, nil
}

type ghAsset struct {
	Name, Digest string
	Size         int64
}
type release struct {
	Tag               string `json:"tag_name"`
	Draft, Prerelease *bool
	Assets            []ghAsset
}

func parseRelease(b []byte) (candidate, error) {
	var r release
	c := candidate{Sizes: map[string]int64{}, Hashes: map[string]string{}}
	if err := json.Unmarshal(b, &r); err != nil || r.Draft == nil || *r.Draft || r.Prerelease == nil || *r.Prerelease || !strings.HasPrefix(r.Tag, "v") {
		return c, errors.New("GitHub did not return a stable release")
	}
	c.Tag = r.Tag
	ver := r.Tag[1:]
	if _, err := versionParts(ver + "-r0"); err != nil {
		return c, errors.New("unsupported release tag")
	}
	// Derive the one package revision from the core asset. Reject ambiguous
	// builds rather than guessing which package belongs to which target.
	for _, a := range r.Assets {
		v, ok := strings.CutPrefix(a.Name, "net-merge-"+ver+"-r")
		if !ok {
			continue
		}
		v, ok = strings.CutSuffix(v, ".apk")
		if !ok {
			continue
		}
		if _, err := versionParts(ver + "-r" + v); err != nil {
			continue
		}
		if c.Version != "" {
			return c, errors.New("ambiguous release package revision")
		}
		c.Version = ver + "-r" + v
	}
	if c.Version == "" {
		return c, errors.New("no supported APK bundle in this release")
	}
	want := map[string]int64{keyName: 16 << 10, sumsName: 16 << 10}
	for _, p := range packageNames {
		want[c.file(p)] = 16 << 20
	}
	for _, a := range r.Assets {
		limit, ok := want[a.Name]
		if !ok {
			continue
		}
		h, ok := strings.CutPrefix(a.Digest, "sha256:")
		if _, dup := c.Sizes[a.Name]; dup || !ok || len(h) != 64 || strings.Trim(h, "0123456789abcdef") != "" ||
			a.Size <= 0 || a.Size > limit {
			return c, errors.New("invalid release asset metadata")
		}
		c.Sizes[a.Name] = a.Size
		c.Hashes[a.Name] = h
	}
	if len(c.Sizes) != len(want) {
		return c, errors.New("release is missing required assets or SHA-256 digests")
	}
	if c.Hashes[keyName] != keyPin {
		return c, errors.New("release signing key changed; manual verification required")
	}
	return c, nil
}

func latest() (candidate, error) {
	var b bytes.Buffer
	if err := fetch(latestURL, &b, 512<<10); err != nil {
		return candidate{}, err
	}
	return parseRelease(b.Bytes())
}

// Never trust release-supplied URLs or data as command arguments. uclient-fetch
// only receives the compiled API endpoint or locally constructed asset URLs.
func fetch(url string, dst io.Writer, limit int64) error {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/uclient-fetch", "-q", "-T", "20", "-O", "-", url)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return fmt.Errorf("start OpenWrt HTTPS client: %w", err)
	}
	n, copyErr := io.Copy(dst, io.LimitReader(out, limit+1))
	if n > limit || copyErr != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if copyErr != nil {
		return copyErr
	}
	if n > limit {
		return errors.New("download exceeds expected size")
	}
	if waitErr != nil {
		return errors.New("GitHub download failed; check network, clock and TLS certificates")
	}
	return nil
}

func fetchFile(url, path string, limit int64) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	e := fetch(url, f, limit)
	ce := f.Close()
	if e != nil {
		return e
	}
	return ce
}

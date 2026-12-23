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
	repo        = "nekoneko2872/net-merge-for-OpenWrt"
	releasesAPI = "https://api.github.com/repos/" + repo + "/releases/"
	latestURL   = releasesAPI + "latest"
	assetBase   = releasesAPI + "assets/"
	keyName     = "net-merge-public.pem"
	sumsName    = "SHA256SUMS"
	// v0.1.3 establishes the LuCI update key through manual installation.
	// Subsequent key rotations also require an independently trusted installer.
	keyPin = "bf421770760679bc1c15db95d876cc8c20f9d69aea4c7bb4e17e21d60c852621"
)

var packageNames = []string{"luci-app-net-merge", "luci-i18n-net-merge-ja", "net-merge"}

type candidate struct {
	Tag, Version, Arch string
	Legacy             bool
	Sizes              map[string]int64
	Hashes             map[string]string
	AssetIDs           map[string]uint64
}

func (c candidate) file(name string) string {
	suffix := ""
	if !c.Legacy && name == "net-merge" {
		suffix = "_" + c.Arch
	}
	return name + "-" + c.Version + suffix + ".apk"
}

func (c candidate) manifest() string {
	if c.Legacy {
		return sumsName
	}
	return sumsName + "." + c.Arch
}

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
	URL          string `json:"url"`
}
type release struct {
	Tag               string `json:"tag_name"`
	Draft, Prerelease *bool
	Assets            []ghAsset
}

func assetURL(id uint64) string {
	return assetBase + strconv.FormatUint(id, 10)
}

// Accept only canonical asset endpoints belonging to this repository.
func assetID(url string) (uint64, error) {
	id, err := strconv.ParseUint(strings.TrimPrefix(url, assetBase), 10, 64)
	if err != nil || id == 0 || assetURL(id) != url {
		return 0, errors.New("invalid GitHub release asset URL")
	}
	return id, nil
}

func parseRelease(b []byte, pl platform) (candidate, error) {
	var r release
	c := candidate{Arch: pl.arch, Sizes: map[string]int64{}, Hashes: map[string]string{}, AssetIDs: map[string]uint64{}}
	if err := json.Unmarshal(b, &r); err != nil || r.Draft == nil || *r.Draft || r.Prerelease == nil || *r.Prerelease || !strings.HasPrefix(r.Tag, "v") {
		return c, errors.New("GitHub did not return a stable release")
	}
	c.Tag = r.Tag
	ver := r.Tag[1:]
	if _, err := versionParts(ver + "-r0"); err != nil {
		return c, errors.New("unsupported release tag")
	}
	// An incomplete modern bundle is an error, not permission to switch to
	// the legacy filenames. Only the original IPQ807x release used those.
	suffix := "_" + pl.arch + ".apk"
	hasModern := false
	for _, a := range r.Assets {
		if a.Name == c.manifest() || strings.HasPrefix(a.Name, "net-merge-"+ver+"-r") && strings.HasSuffix(a.Name, suffix) {
			hasModern = true
			break
		}
	}
	if !hasModern && pl.legacy() {
		c.Legacy = true
		suffix = ".apk"
	}
	for _, a := range r.Assets {
		rev, ok := strings.CutPrefix(a.Name, "net-merge-"+ver+"-r")
		if !ok {
			continue
		}
		rev, ok = strings.CutSuffix(rev, suffix)
		if !ok {
			continue
		}
		v := ver + "-r" + rev
		if _, err := versionParts(v); err != nil {
			continue
		}
		if c.Version != "" {
			return c, errors.New("ambiguous release package revision")
		}
		c.Version = v
	}
	if c.Version == "" {
		return c, fmt.Errorf("release %s has no compatible APK bundle for %s", r.Tag, pl.arch)
	}
	uiCount := 0
	for _, a := range r.Assets {
		v, ok := strings.CutPrefix(a.Name, "luci-app-net-merge-")
		if !ok {
			continue
		}
		v, ok = strings.CutSuffix(v, ".apk")
		if _, err := versionParts(v); !ok || err != nil || !strings.HasPrefix(v, ver+"-r") {
			continue
		}
		uiCount++
		if uiCount != 1 || v != c.Version {
			return c, errors.New("ambiguous or inconsistent release package revision")
		}
	}
	want := map[string]int64{keyName: 16 << 10, c.manifest(): 16 << 10}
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
		id, err := assetID(a.URL)
		if err != nil {
			return c, err
		}
		for _, other := range c.AssetIDs {
			if id == other {
				return c, errors.New("duplicate GitHub release asset ID")
			}
		}
		c.AssetIDs[a.Name] = id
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
	pl, err := readPlatform()
	if err != nil {
		return candidate{}, err
	}
	var b bytes.Buffer
	if err := fetch(latestURL, &b, 512<<10); err != nil {
		return candidate{}, err
	}
	return parseRelease(b.Bytes(), pl)
}

func fetchArgs(url string) ([]string, error) {
	if url == latestURL {
		return []string{"-q", "-T", "15", "-O", "-", latestURL}, nil
	}
	id, err := assetID(url)
	if err != nil {
		return nil, err
	}
	return []string{"-q", "-T", "20", "--header=Accept: application/octet-stream", "-O", "-", assetURL(id)}, nil
}

func fetch(url string, dst io.Writer, limit int64) error {
	args, err := fetchArgs(url)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/uclient-fetch", args...)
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

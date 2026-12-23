package updater

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

type platform struct{ arch, target string }

func (p platform) legacy() bool { return p.arch == legacyArch && p.target == legacyTarget }

// The release matrix is authoritative. A safe architecture token is not a
// compatibility claim; the release and the signed APK must both match it.
func platformToken(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || i > 0 && (c == '-' || c == '_') {
			continue
		}
		return false
	}
	return true
}

func parsePlatform(arch, release []byte) (platform, error) {
	bad := errors.New("requires OpenWrt with apk v3 and a matching release package architecture")
	p := platform{arch: strings.TrimSpace(string(arch))}
	if !platformToken(p.arch) || p.arch == "noarch" || p.arch == "all" {
		return platform{}, bad
	}
	fields := map[string]string{}
	for line := range strings.SplitSeq(string(release), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || k != "DISTRIB_ID" && k != "DISTRIB_TARGET" {
			continue
		}
		if _, dup := fields[k]; dup {
			return platform{}, bad
		}
		if len(v) >= 2 && (v[0] == '\'' || v[0] == '"') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		fields[k] = v
	}
	p.target = fields["DISTRIB_TARGET"]
	t, st, ok := strings.Cut(p.target, "/")
	if fields["DISTRIB_ID"] != "OpenWrt" || !ok || !platformToken(t) || !platformToken(st) {
		return platform{}, bad
	}
	return p, nil
}

func readPlatform() (platform, error) {
	arch, e1 := readAPKSmall("/etc/apk/arch", 256)
	if errors.Is(e1, os.ErrNotExist) {
		arch, e1 = runAPK(false, "--print-arch")
	}
	release, e2 := readAPKSmall("/etc/openwrt_release", 16<<10)
	if e1 != nil || e2 != nil {
		return platform{}, errors.New("cannot determine OpenWrt release or APK architecture")
	}
	return parsePlatform(arch, release)
}

type mount struct{ source, fs, options string }

func (m mount) hasOption(opt string) bool {
	for s := range strings.SplitSeq(m.options, ",") {
		if s == opt {
			return true
		}
	}
	return false
}

// OpenWrt's squashfs images may mount an ext4 rootfs_data region via a
// loop device. Accept this only when the kernel reports a recognized backing
// block device, not a RAM disk, another loop, or arbitrary file.
var loopName = regexp.MustCompile(`^/dev/loop[0-9]+$`)
var blockPath = regexp.MustCompile(`^/dev/[a-zA-Z0-9_-]+$`)
var diskName = regexp.MustCompile(`^(sd[a-z]+[0-9]*|nvme[0-9]+n[0-9]+(p[0-9]+)?|mmcblk[0-9]+(p[0-9]+)?|vd[a-z]+[0-9]*|xvd[a-z]+[0-9]*|mtdblock[0-9]+)$`)

func loopBackingOK(source string, read func(string, int64) ([]byte, error), identity func(string) string) bool {
	name := strings.TrimPrefix(source, "/dev/")
	if !loopName.MatchString(source) || identity(source) != name {
		return false
	}
	b, err := read("/sys/class/block/"+name+"/loop/backing_file", 4096)
	if err != nil {
		return false
	}
	backing := strings.TrimSuffix(string(b), "\n")
	return blockPath.MatchString(backing) && diskName.MatchString(identity(backing))
}

// Match the actual kernel device, not the pathname's spelling. Fstools can
// refer to /dev/root as a backing alias for the physical root partition.
func blockIdentity(path string) string {
	if !blockPath.MatchString(path) {
		return ""
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode()&os.ModeDevice == 0 || fi.Mode()&os.ModeCharDevice != 0 {
		return ""
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	dev := fmt.Sprintf("%d:%d", unix.Major(uint64(st.Rdev)), unix.Minor(uint64(st.Rdev)))
	kernel, err := filepath.EvalSymlinks("/sys/dev/block/" + dev)
	if err != nil {
		return ""
	}
	info, err := readAPKSmall(filepath.Join(kernel, "dev"), 128)
	if err != nil || strings.TrimSuffix(string(info), "\n") != dev {
		return ""
	}
	return filepath.Base(kernel)
}

func persistentLoop(source string) bool {
	return loopBackingOK(source, readAPKSmall, blockIdentity)
}

func (m mount) writableDisk(loopOK func(string) bool) bool {
	for _, prefix := range []string{"tmpfs", "ramfs", "rootfs", "/dev/ram", "/dev/zram"} {
		if strings.HasPrefix(m.source, prefix) {
			return false
		}
	}
	if !m.hasOption("rw") || m.hasOption("ro") {
		return false
	}
	switch m.fs {
	case "ext4", "btrfs", "f2fs", "jffs2", "ubifs", "xfs":
		return !strings.HasPrefix(m.source, "/dev/loop") || loopOK(m.source)
	}
	return false
}

// apk's non-repository protection is intended for diskless systems. The
// override is never passed on initramfs, RAM overlays or unknown layouts.
var splitDirs = [...]string{"/bin", "/etc", "/lib", "/opt", "/root", "/sbin", "/usr", "/www"}

func installStore(mounts []byte, loopOK func(string) bool, identity func(string) string, splitDirsOK func() bool) (string, error) {
	var root, overlay mount
	nestedUpper, unsafeSplit := false, false
	var split [len(splitDirs)]bool
	var roots, stores int
	for line := range strings.SplitSeq(string(mounts), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		switch f[1] {
		case "/":
			roots++
			root = mount{f[0], f[2], f[3]}
		case "/overlay":
			stores++
			overlay = mount{f[0], f[2], f[3]}
		default:
			if f[1] == "/overlay/upper" || strings.HasPrefix(f[1], "/overlay/upper/") {
				nestedUpper = true
			}
			if strings.HasPrefix(f[1], "/overlay/") {
				unsafeSplit = true
			}
			for i, dir := range splitDirs {
				if strings.HasPrefix(f[1], dir+"/") {
					unsafeSplit = true
				}
				if f[1] != dir {
					continue
				}
				m := mount{f[0], f[2], f[3]}
				if split[i] || m.fs != "overlay" || !m.hasOption("rw") || m.hasOption("ro") ||
					!m.hasOption("lowerdir="+dir) || !m.hasOption("upperdir=/overlay/upper"+dir) ||
					!m.hasOption("workdir=/overlay/work"+dir) {
					unsafeSplit = true
				}
				split[i] = true
			}
		}
	}
	if root.writableDisk(loopOK) {
		return "/", nil
	}
	if (root.fs == "overlay" || root.fs == "overlayfs") && root.hasOption("rw") && !root.hasOption("ro") &&
		root.hasOption("upperdir=/overlay/upper") && overlay.writableDisk(loopOK) && !nestedUpper {
		return "/overlay", nil
	}
	// Some Air5 systems boot a tmpfs root but persist all installed payload and
	// APK database directories as separate overlay mounts on one ext4 disk.
	// Do not infer persistence merely from /overlay existing or being writable.
	if roots == 1 && stores == 1 && root.fs == "tmpfs" && root.source == "tmpfs" &&
		root.hasOption("rw") && !root.hasOption("ro") && !unsafeSplit && overlay.fs == "ext4" &&
		overlay.writableDisk(loopOK) && blockPath.MatchString(overlay.source) && diskName.MatchString(identity(overlay.source)) {
		for _, ok := range split {
			if !ok {
				return "", errors.New("incomplete persistent directory overlays")
			}
		}
		if !splitDirsOK() {
			return "", errors.New("cannot verify physical overlay directories")
		}
		return "/overlay", nil
	}
	return "", errors.New("apk update requires a writable persistent root or OpenWrt /overlay; refusing RAM-only or unrecognized storage")
}

func splitDirsOnDisk() bool {
	check := func(path string) bool {
		fi, err := os.Lstat(path)
		return err == nil && fi.IsDir()
	}
	if !check("/overlay") {
		return false
	}
	for _, base := range []string{"/overlay/upper", "/overlay/work"} {
		if !check(base) {
			return false
		}
		for _, dir := range splitDirs {
			if !check(base + dir) {
				return false
			}
		}
	}
	return true
}

func persistentStore() (string, error) {
	mounts, err := readAPKSmall("/proc/self/mounts", 256<<10)
	if err != nil {
		return "", fmt.Errorf("cannot check persistent storage: %w", err)
	}
	path, err := installStore(mounts, persistentLoop, blockIdentity, splitDirsOnDisk)
	if err == nil && path == "/overlay" {
		fi, e := os.Lstat("/overlay/upper")
		if e != nil || !fi.IsDir() {
			return "", errors.New("cannot verify writable OpenWrt overlay upper directory")
		}
	}
	return path, err
}

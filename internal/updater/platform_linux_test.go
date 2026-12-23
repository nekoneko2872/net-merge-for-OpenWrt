package updater

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestPlatformFromOpenWrt(t *testing.T) {
	for _, p := range []platform{
		{legacyArch, legacyTarget}, {"x86_64", "x86/64"}, {"aarch64_cortex-a53", "mediatek/filogic"},
		{"arm_cortex-a7_neon-vfpv4", "ipq40xx/generic"}, {"mipsel_24kc", "ramips/mt7621"},
	} {
		for _, q := range []string{"", "'", "\""} {
			info := "DISTRIB_ID=" + q + "OpenWrt" + q + "\nDISTRIB_TARGET=" + q + p.target + q + "\n"
			got, err := parsePlatform([]byte(p.arch+"\n"), []byte(info))
			if err != nil || got != p {
				t.Fatal(got, err)
			}
		}
	}
	for _, tc := range []struct{ arch, id, target string }{
		{"all", "OpenWrt", "x86/64"}, {"x86_64\naarch64", "OpenWrt", "x86/64"}, {"../x", "OpenWrt", "x86/64"},
		{"x86_64", "Vendor", "x86/64"}, {"x86_64", "OpenWrt", "../64"}, {"x86_64", "OpenWrt", ""},
		{"x86_64", "OpenWrt", "x86/64\nDISTRIB_TARGET=x86/64"},
	} {
		if _, err := parsePlatform([]byte(tc.arch), []byte("DISTRIB_ID="+tc.id+"\nDISTRIB_TARGET="+tc.target)); err == nil {
			t.Fatal(tc)
		}
	}
}

func TestPlatformSpecificBundle(t *testing.T) {
	r := stableRelease() // includes original aliases and noarch packages
	platforms := []platform{{"x86_64", "x86/64"}, {"aarch64_cortex-a53", "mediatek/filogic"}, {"aarch64_generic", "armsr/armv8"}}
	add := func(name string) {
		r.Assets = append(r.Assets, ghAsset{Name: name, Digest: "sha256:" + keyPin, Size: 178, URL: assetURL(uint64(len(r.Assets) + 1))})
	}
	for _, pl := range platforms {
		add("net-merge-0.10.0-r10_" + pl.arch + ".apk")
		add(sumsName + "." + pl.arch)
	}
	parse := func(r release, pl platform) (candidate, error) { b, _ := json.Marshal(r); return parseRelease(b, pl) }
	for _, pl := range append(platforms, platform{legacyArch, legacyTarget}) {
		c, err := parse(r, pl)
		if err != nil || c.Legacy || c.Arch != pl.arch || len(c.Sizes) != 5 || c.Version != "0.10.0-r10" {
			t.Fatal(pl, c, err)
		}
		if c.AssetIDs[c.manifest()] == 0 || c.AssetIDs[c.file("net-merge")] == 0 || c.AssetIDs[sumsName] != 0 || c.AssetIDs["net-merge-0.10.0-r10.apk"] != 0 {
			t.Fatal(c)
		}
	}
	if _, err := parse(r, platform{"mips_24kc", "ath79/generic"}); err == nil {
		t.Fatal("selected cross-arch release")
	}
	legacy := stableRelease()
	for _, pl := range platforms {
		if _, err := parse(legacy, pl); err == nil {
			t.Fatal("legacy bundle works outside original platform", pl)
		}
	}
	for _, a := range r.Assets {
		if a.Name == "net-merge-0.10.0-r10_"+legacyArch+".apk" || a.Name == sumsName+"."+legacyArch {
			partial := stableRelease()
			partial.Assets = append(partial.Assets, a)
			if _, err := parse(partial, platform{legacyArch, legacyTarget}); err == nil {
				t.Fatal("accepted incomplete modern bundle")
			}
		}
	}
}

func TestInstallStore(t *testing.T) {
	overlay := "overlayfs:/overlay / overlay rw,noatime,lowerdir=/,upperdir=/overlay/upper,workdir=/overlay/work 0 0\n"
	ext := "/dev/mmcblk0p3 /overlay ext4 rw,relatime 0 0\n"
	for _, tc := range []struct{ mounts, want string }{
		{"/dev/root / ext4 rw,relatime 0 0\n", "/"},
		{ext + overlay, "/overlay"},
		{"ubi0:rootfs_data /overlay ubifs rw 0 0\n" + overlay, "/overlay"},
		{"tmpfs / tmpfs rw 0 0\n", ""},
		{"/dev/zram0 / ext4 rw 0 0\n", ""},
		{"/dev/loop0 / ext4 rw 0 0\n", ""},
		{"/dev/ram1 /overlay ext4 rw 0 0\n" + overlay, ""},
		{"/dev/root / ext4 ro,relatime 0 0\n", ""},
		{"tmpfs /overlay tmpfs rw 0 0\n" + overlay, ""},
		{strings.Replace(ext, " rw,", " ro,", 1) + overlay, ""},
		{ext + strings.Replace(overlay, "rw,", "ro,", 1), ""},
		{ext + strings.Replace(overlay, "=/overlay/upper", "=/tmp/upper", 1), ""},
		{ext + overlay + "tmpfs /overlay/upper tmpfs rw 0 0\n", ""},
		{ext + overlay + "tmpfs /overlay/upper/usr tmpfs rw 0 0\n", ""},
		{ext + overlay + "tmpfs /overlay tmpfs rw 0 0\n", ""},
		{"", ""},
	} {
		p, err := installStore([]byte(tc.mounts), func(string) bool { return false }, blockIdentity, func() bool { return true })
		if p != tc.want || (err == nil) != (tc.want != "") {
			t.Fatal(tc, p, err)
		}
	}
}

func TestReleasedClientMigrationToPortableBundle(t *testing.T) {
	r := stableRelease()
	r.Tag = "v0.1.6"
	for i := range r.Assets {
		r.Assets[i].Name = strings.ReplaceAll(r.Assets[i].Name, "0.10.0-r10", "0.1.6-r1")
	}
	core := r.Assets[0]
	core.Name = "net-merge-0.1.6-r1_" + legacyArch + ".apk"
	core.URL = assetURL(78)
	sums := r.Assets[3]
	sums.Name = sumsName + "." + legacyArch
	sums.URL = assetURL(79)
	r.Assets = append(r.Assets, core, sums)
	c, err := parsed(r)
	if err != nil || c.Legacy {
		t.Fatal(c, err)
	}
	for installed, want := range map[string]int{"0.1.5-r1": 1, "0.1.6-r1": 0, "0.1.6-r2": -1} {
		got, err := compare(c.Version, installed)
		if err != nil || got != want {
			t.Fatal(c.Version, installed, got, err)
		}
	}
}

func TestRejectUnexpectedSimulationOutput(t *testing.T) {
	old, next := "0.1.5-r1", "0.1.6-r1"
	plan := "(1/3) Upgrading net-merge (0.1.5-r1 -> 0.1.6-r1)\n(2/3) Upgrading luci-app-net-merge (0.1.5-r1 -> 0.1.6-r1)\n(3/3) Upgrading luci-i18n-net-merge-ja (0.1.5-r1 -> 0.1.6-r1)\nOK: 23 MiB in 205 packages\n"
	if err := checkPlan([]byte(plan), old, next); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{plan + "Purging another\n", strings.Replace(plan, "(1/3)", "(1/4)", 1), strings.Replace(plan, "(1/3)", "(2/3)", 1)} {
		if err := checkPlan([]byte(invalid), old, next); err == nil {
			t.Fatal("accepted unexpected simulation output")
		}
	}
}

func TestLoopBackingProof(t *testing.T) {
	for _, tc := range []struct {
		source, backing, kernel string
		readable, want          bool
	}{
		{"/dev/loop0", "/dev/sda3\n", "sda3", true, true},
		{"/dev/loop3", "/dev/mmcblk0p14\n", "mmcblk0p14", true, true},
		{"/dev/loop4", "/dev/nvme0n1p2", "nvme0n1p2", true, true},
		{"/dev/loop4", "/dev/root", "nvme0n1p2", true, true},
		{"/dev/loop4", "/dev/root", "zram0", true, false},
		{"/dev/loop0", "/tmp/squashfs.img", "sda3", true, false},
		{"/dev/loop0", "/dev/zram0", "zram0", true, false},
		{"/dev/loop0", "/dev/ram1", "ram1", true, false},
		{"/dev/loop0", "/dev/loop1", "loop1", true, false},
		{"/dev/loop0", "/dev/sda3 (deleted)", "sda3", true, false},
		{"/dev/loop0", "/dev/sda3\n/dev/sda1", "sda3", true, false},
		{"/dev/loop0", "/dev/sda3", "", true, false},
		{"/dev/loop0", "/dev/sda3", "sda3", false, false},
		{"/dev/loop../0", "/dev/sda3", "sda3", true, false},
	} {
		got := loopBackingOK(tc.source, func(path string, max int64) ([]byte, error) {
			if !tc.readable {
				return nil, errors.New("unavailable")
			}
			wantPath := "/sys/class/block/" + strings.TrimPrefix(tc.source, "/dev/") + "/loop/backing_file"
			if path != wantPath || max != 4096 {
				t.Fatal(path, max)
			}
			return []byte(tc.backing), nil
		}, func(p string) string {
			if p == tc.source {
				return strings.TrimPrefix(p, "/dev/")
			}
			if p == strings.TrimSuffix(tc.backing, "\n") {
				return tc.kernel
			}
			return ""
		})
		if got != tc.want {
			t.Fatal(tc, got)
		}
	}

	mounts := []byte("/dev/loop0 /overlay ext4 rw,relatime 0 0\noverlayfs:/overlay / overlay rw,upperdir=/overlay/upper,workdir=/overlay/work 0 0\n")
	got, err := installStore(mounts, func(s string) bool { return s == "/dev/loop0" }, blockIdentity, func() bool { return true })
	if got != "/overlay" || err != nil {
		t.Fatal(got, err)
	}
}

func TestSplitOverlayDisk(t *testing.T) {
	root := "tmpfs / tmpfs rw,relatime 0 0\n/dev/sdb /overlay ext4 rw,noatime 0 0\n"
	var parts string
	for _, d := range splitDirs {
		parts += "overlayfs:" + d + " " + d + " overlay rw,noatime,lowerdir=" + d + ",upperdir=/overlay/upper" + d + ",workdir=/overlay/work" + d + " 0 0\n"
	}
	valid := root + parts
	for _, tc := range []struct {
		name, mounts, device string
		dirs, ok             bool
	}{
		{"actual", valid, "sdb", true, true},
		{"other mount points", valid + "proc /proc proc rw 0 0\n", "sdb", true, true},
		{"RAM alias", valid, "zram0", true, false}, {"unknown device", valid, "", true, false},
		{"symlink in uppers", valid, "sdb", false, false},
		{"read-only disk", strings.Replace(valid, "ext4 rw", "ext4 ro", 1), "sdb", true, false},
		{"missing directory", strings.Replace(valid, " /lib overlay", " /other overlay", 1), "sdb", true, false},
		{"wrong upper", strings.Replace(valid, "upperdir=/overlay/upper/lib", "upperdir=/tmp/lib", 1), "sdb", true, false},
		{"wrong work", strings.Replace(valid, "workdir=/overlay/work/usr", "workdir=/tmp/usr", 1), "sdb", true, false},
		{"wrong lower", strings.Replace(valid, "lowerdir=/etc", "lowerdir=/tmp/etc", 1), "sdb", true, false},
		{"read-only payload", strings.Replace(valid, "/usr overlay rw", "/usr overlay ro", 1), "sdb", true, false},
		{"nested db", valid + "tmpfs /lib/apk tmpfs rw 0 0\n", "sdb", true, false},
		{"nested work", valid + "tmpfs /overlay/work/bin tmpfs rw 0 0\n", "sdb", true, false},
		{"duplicate", valid + parts, "sdb", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, err := installStore([]byte(tc.mounts), func(string) bool { return false }, func(p string) string {
				if p != "/dev/sdb" {
					t.Fatalf("unexpected device %q", p)
				}
				return tc.device
			}, func() bool { return tc.dirs })
			if (err == nil) != tc.ok || tc.ok && path != "/overlay" {
				t.Fatalf("%q %v", path, err)
			}
		})
	}
}

"""Host-side target selection and release layout regression tests (no SDK or private key)."""
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

import assemble_release
from release_gate import LEGACY, PACKAGES, TARGETS, select_paths, sha
from build_target import sdk_target, verify_elf


class Packaging(unittest.TestCase):
    def test_config_matrix_and_conflicts(self):
        with TemporaryDirectory() as d:
            path = Path(d) / ".config"
            for arch, (isa, _, _) in TARGETS.items():
                path.write_text(f'CONFIG_USE_APK=y\nCONFIG_ARCH="{isa}"\nCONFIG_TARGET_ARCH_PACKAGES="{arch}"\n')
                self.assertEqual(sdk_target(path), arch)
            for apk, isa, arch in [("n", "arm", "arm_cortex-a7"), ("y", "mipsel", "mips_24kc"),
                                   ("y", "mips", "mips_mips32"), ("y", "arm", "arm_arm926ej-s")]:
                path.write_text(f'CONFIG_USE_APK={apk}\nCONFIG_ARCH="{isa}"\nCONFIG_TARGET_ARCH_PACKAGES="{arch}"\n')
                with self.assertRaises(ValueError):
                    sdk_target(path)

    def test_elf_mips_endian_is_not_interchangeable(self):
        with TemporaryDirectory() as d:
            p = Path(d) / "elf"
            hdr = bytearray(64)
            hdr[:6] = b"\x7fELF\x01\x02"
            hdr[19] = 8
            p.write_bytes(hdr)
            verify_elf(p, "mips_24kc")
            with self.assertRaises(ValueError):
                verify_elf(p, "mipsel_24kc")
            with self.assertRaises(ValueError):
                verify_elf(p, "x86_64")

    def test_arch_manifests_and_a53_only_legacy_alias(self):
        version = "0.1.6-r1"
        with TemporaryDirectory() as t:
            root = Path(t)
            key = root / "public"
            key.write_bytes(b"fixture only")
            core = root / "core"
            core.write_bytes(b"core fixture")
            for name in PACKAGES[:2]:
                (root / f"{name}-{version}.apk").write_bytes(name.encode())

            def verified_fixture(stage, key, apk, arch):
                paths = select_paths(stage, arch)
                return {name: {"sha256": sha(path), "name": path.name, "depends": sorted(assemble_release.REQUIRED[name])}
                        for name, path in zip(PACKAGES, paths)}

            out = root / "out"
            with patch.object(assemble_release, "PIN", sha(key)), patch.object(assemble_release, "inspect", verified_fixture):
                assemble_release.assemble(out, version, key, root, {"x86_64":core, LEGACY:core}, "apk")
            for arch in ["x86_64", LEGACY]:
                s = (out / ("SHA256SUMS." + arch)).read_text()
                self.assertEqual(s.count("\n"), 4)
                self.assertIn(f"  net-merge-{version}_{arch}.apk\n", s)
                self.assertTrue(s.endswith("  net-merge-public.pem\n"))
            legacy = (out / ("SHA256SUMS." + LEGACY)).read_bytes().replace(("_"+LEGACY+".apk").encode(), b".apk")
            self.assertEqual((out / "SHA256SUMS").read_bytes(), legacy)
            other = root / "x86"
            with patch.object(assemble_release, "PIN", sha(key)), patch.object(assemble_release, "inspect", verified_fixture):
                assemble_release.assemble(other, version, key, root, {"x86_64":core}, "apk")
            self.assertFalse((other/"SHA256SUMS").exists())
            self.assertFalse((other/f"net-merge-{version}.apk").exists())

    def test_missing_feed_runtime_dependencies_fail_closed(self):
        bundle = {k: {"depends": sorted(v)} for k, v in assemble_release.REQUIRED.items()}
        bundle["luci-app-net-merge"]["depends"] = ["net-merge=0.1.6-r1", "luci-base>=0"]
        assemble_release.verify_dependencies(bundle)
        bundle["net-merge"]["depends"].remove("nftables-json")
        with self.assertRaisesRegex(ValueError, "nftables-json"):
            assemble_release.verify_dependencies(bundle)

    def test_key_or_package_failure_leaves_no_release(self):
        with TemporaryDirectory() as t:
            root = Path(t)
            key = root / "public"
            key.write_bytes(b"wrong key")
            with self.assertRaisesRegex(ValueError, "distribution key"):
                assemble_release.assemble(root/"out", "1.2.0-r1", key, root, {LEGACY:root/"core"}, "apk")
            self.assertFalse((root/"out").exists())

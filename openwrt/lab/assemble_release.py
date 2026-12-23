#!/usr/bin/env python3
"""Stage a flat GitHub release locally. Never signs packages, tags, uploads or publishes."""
import argparse
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
from tempfile import TemporaryDirectory

from release_gate import LEGACY, PACKAGES, PIN, ROOT, TARGETS, VERSION, inspect, manifest, sha


# An unprepared SDK may only WARN about missing feeds and silently omit
# runtime dependencies. Do not ship those packages even if correctly signed.
REQUIRED = {
    "net-merge": set("ca-bundle jsonfilter kmod-nf-conntrack kmod-nft-core netifd nftables-json procd rpcd ubus uci uclient-fetch".split()),
    "luci-app-net-merge": {"net-merge", "luci-base"},
    "luci-i18n-net-merge-ja": {"luci-app-net-merge"},
}


def verify_dependencies(bundle):
    for name, required in REQUIRED.items():
        deps = {re.split(r"[<>=~]", d, maxsplit=1)[0] for d in bundle[name]["depends"]}
        missing = required - deps
        if missing:
            raise ValueError(f"{name} lacks required APK dependencies: {', '.join(sorted(missing))}")


def assemble(out, version, key, common, targets, apk):
    if not re.fullmatch(VERSION, version):
        raise ValueError("expected MAJOR.MINOR.PATCH-rN")
    if not targets or set(targets) - TARGETS.keys():
        raise ValueError("missing or unsupported APK architecture")
    out = out.resolve()
    if out.exists():
        raise ValueError("choose a new output directory")
    # Build in a sibling temp directory. No partly validated bundle is left at out.
    with TemporaryDirectory(dir=out.parent, prefix=".net-merge-release-") as tmp:
        stage = Path(tmp) / "assets"
        stage.mkdir()
        public = stage / "net-merge-public.pem"
        shutil.copyfile(key, public)
        if sha(public) != PIN:
            raise ValueError("release assembly requires the established distribution key")
        for pkg in PACKAGES[:2]:
            name = f"{pkg}-{version}.apk"
            shutil.copyfile(common / name, stage / name)
        for arch, path in targets.items():
            name = f"net-merge-{version}_{arch}.apk"
            shutil.copyfile(path, stage / name)
            # Inspect copied bytes: signature, package identity/version/arch, daemon ELF.
            bundle = inspect(stage, public, apk, arch)
            verify_dependencies(bundle)
            (stage / ("SHA256SUMS." + arch)).write_bytes(manifest(bundle, PIN))
            if arch == LEGACY:
                bare = f"net-merge-{version}.apk"
                shutil.copyfile(stage / name, stage / bare)
                bundle["net-merge"]["name"] = bare
                (stage / "SHA256SUMS").write_bytes(manifest(bundle, PIN))
        shutil.copyfile(ROOT / "install.sh", stage / "install.sh")
        # A complete, non-empty stage is renamed in one operation; another
        # completed assembly at this name cannot be replaced by rename().
        if out.exists():
            raise ValueError("output directory now exists")
        os.rename(stage, out)
    return out


def core(s):
    arch, sep, path = s.partition("=")
    if not sep or arch not in TARGETS or not path:
        raise argparse.ArgumentTypeError("expected supported APKARCH=path/to/core.apk")
    return arch, Path(path)


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--version", required=True, help="package version including -rN")
    p.add_argument("--key", type=Path, required=True, help="pinned distribution PUBLIC key")
    p.add_argument("--common", type=Path, required=True, help="directory with the two signed noarch APKs")
    p.add_argument("--core", action="append", type=core, required=True, metavar="APKARCH=CORE.apk")
    p.add_argument("--apk", default="apk", help="Linux apk-tools v3 executable")
    p.add_argument("output", type=Path, help="new local directory")
    args = p.parse_args()
    targets = dict(args.core)
    if len(targets) != len(args.core):
        p.error("duplicate --core architecture")
    out = assemble(args.output, args.version, args.key, args.common, targets, args.apk)
    for path in sorted(out.iterdir()):
        print(path.name)


if __name__ == "__main__":
    try:
        main()
    except (ValueError, KeyError, OSError, subprocess.CalledProcessError) as e:
        sys.exit(str(e))

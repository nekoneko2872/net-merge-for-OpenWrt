#!/usr/bin/env python3
"""Release gate: authenticate each local APK; measure the extracted payload, not archive bytes.
No install, maintainer script, network access or device writes. Requires a host apk-tools v3.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
from tempfile import TemporaryDirectory

PACKAGES = ("luci-app-net-merge", "luci-i18n-net-merge-ja", "net-merge")
BUDGET = 2_000_000
ROOT = Path(__file__).resolve().parents[2]
PIN = "bf421770760679bc1c15db95d876cc8c20f9d69aea4c7bb4e17e21d60c852621"


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def payload(root):
    size = 0
    for base, dirs, files in os.walk(root, followlinks=False):
        for name in dirs + files:
            item = Path(base) / name
            mode = item.lstat().st_mode
            if stat.S_ISREG(mode) or stat.S_ISLNK(mode):
                size += item.lstat().st_size
            elif not stat.S_ISDIR(mode):
                raise ValueError("unexpected special file in package: " + str(item))
    return size


# Single SDK output directory or a flat multi-arch release. Never guess an ABI.
sys.path.insert(0, str(ROOT / "openwrt"))
from build_target import TARGETS, verify_elf

VERSION = r"(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)-r(?:0|[1-9][0-9]*)"
LEGACY = "aarch64_cortex-a53"


def select_paths(directory, arch):
    paths = []
    for name in PACKAGES:
        patterns = [re.escape(name) + "-" + VERSION + r"\.apk"]
        if name == "net-merge":
            patterns.insert(0, re.escape(name) + "-" + VERSION + "_" + re.escape(arch) + r"\.apk")
        for pattern in patterns:
            matches = [p for p in directory.glob(name + "-*.apk") if re.fullmatch(pattern, p.name)]
            if len(matches) > 1:
                raise ValueError(f"multiple versions of {name} in {directory}")
            if matches:
                paths.extend(matches)
                break
        else:
            raise ValueError(f"missing {name} for {arch} in {directory}")
    return paths


def inspect(directory, key, apk, arch=LEGACY):
    return inspect_paths(select_paths(directory, arch), key, apk, arch)


def inspect_paths(paths, key, apk, arch):
    if arch not in TARGETS:
        raise ValueError("unknown architecture " + arch)
    result = {}
    with TemporaryDirectory(prefix="net-merge-release-") as temp:
        keys = Path(temp) / "keys"
        keys.mkdir()
        shutil.copyfile(key, keys / "net-merge-public.pem")
        cmd = [apk, "--no-network", "--no-cache", "--repositories-file", "/dev/null", "--keys-dir", str(keys)]
        for path in paths:
            subprocess.run(cmd + ["verify", str(path)], stdout=subprocess.DEVNULL, check=True)
            info = json.loads(subprocess.check_output(cmd + ["adbdump", "--format", "json", str(path)]))["info"]
            name, version = info["name"], info["version"]
            names = {f"{name}-{version}.apk"}
            if name == "net-merge":
                names.add(f"{name}-{version}_{arch}.apk")
            if (not re.fullmatch(VERSION, version) or name not in PACKAGES or name in result
                    or path.name not in names or info["arch"] != (arch if name == "net-merge" else "noarch")):
                raise ValueError("unexpected APK identity: " + str(path))
            dst = Path(temp) / name
            dst.mkdir()
            subprocess.run(cmd + ["extract", "--no-chown", "--destination", str(dst), str(path)], stdout=subprocess.DEVNULL, check=True)
            if name == "net-merge":
                verify_elf(dst / "usr/sbin/net-merge", arch)
            result[name] = {"bytes": payload(dst), "version": version, "archive_bytes": path.stat().st_size,
                            "depends": info.get("depends", []), "installed_size": int(info["installed-size"]), "sha256": sha(path), "name": path.name}
    if set(result) != set(PACKAGES):
        raise ValueError("expected one verified APK per package")
    if len({r["version"] for r in result.values()}) != 1:
        raise ValueError("mixed package versions")
    return result


def delta(old, new):
    return sum(r["bytes"] for r in new.values()) - sum(r["bytes"] for r in old.values())


def manifest(bundle, key_hash):
    return ("".join(f"{bundle[n]['sha256']}  {bundle[n]['name']}\n" for n in PACKAGES)
            + f"{key_hash}  net-merge-public.pem\n").encode()


def bootstrap(bundle, directory, key, arch=LEGACY):
    if sha(key) != PIN or sha(directory / "net-merge-public.pem") != PIN:
        raise ValueError("bootstrap requires the established distribution key")
    suffix = "." + arch if bundle["net-merge"]["name"].endswith("_" + arch + ".apk") else ""
    if not suffix and arch != LEGACY:
        raise ValueError("missing architecture-qualified release asset")
    if (directory / ("SHA256SUMS" + suffix)).read_bytes() != manifest(bundle, PIN):
        raise ValueError("manifest does not match the verified release")
    return (ROOT / "install.sh").read_text(encoding="utf-8")


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("baseline", type=Path)
    p.add_argument("candidate", type=Path)
    p.add_argument("--apk", default="apk")
    p.add_argument("--baseline-key", type=Path, required=True)
    p.add_argument("--candidate-key", type=Path, required=True)
    p.add_argument("--arch", choices=sorted(TARGETS), default=LEGACY, help="candidate APK ABI")
    p.add_argument("--baseline-arch", choices=sorted(TARGETS), help="default: same as candidate")
    p.add_argument("--installer", type=Path, help="copy the universal installer after all checks; production key only")
    args = p.parse_args()
    old = inspect(args.baseline.resolve(), args.baseline_key, args.apk, args.baseline_arch or args.arch)
    new = inspect(args.candidate.resolve(), args.candidate_key, args.apk, args.arch)
    change = delta(old, new)
    print(json.dumps({"baseline": old, "candidate": new, "delta_bytes": change,
                      "pass": abs(change) <= BUDGET, "budget_bytes": BUDGET}, indent=2))
    if abs(change) > BUDGET:
        raise ValueError("expanded payload size outside +/-2,000,000 bytes")
    if args.installer:
        content = bootstrap(new, args.candidate, args.candidate_key, args.arch)
        with args.installer.open("x", encoding="utf-8", newline="\n") as f:
            f.write(content)
        print("Installer SHA-256: " + sha(args.installer), file=sys.stderr)


if __name__ == "__main__":
    try:
        main()
    except (ValueError, KeyError, OSError, subprocess.CalledProcessError) as error:
        sys.exit(str(error))

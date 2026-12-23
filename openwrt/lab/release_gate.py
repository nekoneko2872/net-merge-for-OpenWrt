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


def inspect(directory, key, apk):
    paths = sorted(directory.glob("*.apk"))
    if len(paths) != 3:
        raise ValueError("expected exactly three APK files in " + str(directory))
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
            if (not re.fullmatch(r"(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)-r(?:0|[1-9][0-9]*)", version)
                    or name not in PACKAGES or name in result or path.name != f"{name}-{version}.apk"
                    or info["arch"] != ("aarch64_cortex-a53" if name == "net-merge" else "noarch")):
                raise ValueError("unexpected APK identity: " + str(path))
            dst = Path(temp) / name
            dst.mkdir()
            subprocess.run(cmd + ["extract", "--no-chown", "--destination", str(dst), str(path)], stdout=subprocess.DEVNULL, check=True)
            result[name] = {"bytes": payload(dst), "version": version, "archive_bytes": path.stat().st_size,
                            "installed_size": int(info["installed-size"]), "sha256": sha(path), "name": path.name}
    if len({r["version"] for r in result.values()}) != 1:
        raise ValueError("mixed package versions")
    return result


def delta(old, new):
    return sum(r["bytes"] for r in new.values()) - sum(r["bytes"] for r in old.values())


def bootstrap(bundle, directory, key):
    # The initial trust anchor must never be learned from newly downloaded contents.
    if sha(key) != PIN or sha(directory / "net-merge-public.pem") != PIN:
        raise ValueError("bootstrap requires the established distribution key")
    sums = directory / "SHA256SUMS"
    manifest = "".join(f"{bundle[n]['sha256']}  {bundle[n]['name']}\n" for n in PACKAGES)
    if sums.read_bytes() != (manifest + f"{PIN}  net-merge-public.pem\n").encode():
        raise ValueError("SHA256SUMS does not match the verified release")
    ver = bundle["net-merge"]["version"]
    tag = "v" + ver.split("-r")[0]
    s = (ROOT / "install.sh").read_text(encoding="utf-8")
    for before, after in [
        ("tag=v0.1.5", "tag=" + tag), ("-0.1.5-r1.apk", "-" + ver + ".apk"),
        ("check_free_space /tmp 2745", "check_free_space /tmp " + str(1040 + (sum(r["archive_bytes"] for r in bundle.values())+1023)//1024)),
        ('check_free_space "$overlay" 5325', 'check_free_space "$overlay" ' + str(1024 + (sum(r["installed_size"] for r in bundle.values())+1023)//1024)),
        ('157d263bbb363d8689ab1ee74d2745f1297ae7ac02e28f01d1433ea9ba126df3  SHA256SUMS', sha(sums) + '  SHA256SUMS'),
    ]:
        if before not in s:
            raise ValueError("unexpected bootstrap template")
        s = s.replace(before, after)
    return s


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("baseline", type=Path)
    p.add_argument("candidate", type=Path)
    p.add_argument("--apk", default="apk")
    p.add_argument("--baseline-key", type=Path, required=True)
    p.add_argument("--candidate-key", type=Path, required=True)
    p.add_argument("--installer", type=Path, help="write new, release-specific install.sh after all checks; production key only")
    args = p.parse_args()
    old = inspect(args.baseline.resolve(), args.baseline_key, args.apk)
    new = inspect(args.candidate.resolve(), args.candidate_key, args.apk)
    change = delta(old, new)
    print(json.dumps({"baseline": old, "candidate": new, "delta_bytes": change,
                      "pass": abs(change) <= BUDGET, "budget_bytes": BUDGET}, indent=2))
    if abs(change) > BUDGET:
        raise ValueError("expanded payload size outside +/-2,000,000 bytes")
    if args.installer:
        content = bootstrap(new, args.candidate, args.candidate_key)
        with args.installer.open("x", encoding="utf-8", newline="\n") as f:
            f.write(content)
        print("Installer SHA-256: " + sha(args.installer), file=sys.stderr)


if __name__ == "__main__":
    try:
        main()
    except (ValueError, KeyError, OSError, subprocess.CalledProcessError) as error:
        sys.exit(str(error))

#!/usr/bin/env python3
"""Build a portable static Go executable matching this prepared OpenWrt APK SDK."""
import argparse
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys

# Linux ELF class, byte order (1 = little), machine, Go settings. Use CPU floors,
# not the host CPU. APK architecture eligibility remains an exact string match.
TARGETS = {}


def register(arches, sdk_arch, elf, **env):
    for arch in arches.split():
        TARGETS[arch] = (sdk_arch, elf, env)


register("x86_64", "x86_64", (2, 1, 62), GOARCH="amd64", GOAMD64="v1")
register("aarch64_generic aarch64_cortex-a53 aarch64_cortex-a72 aarch64_cortex-a76",
         "aarch64", (2, 1, 183), GOARCH="arm64", GOARM64="v8.0")
register("arm_cortex-a7 arm_cortex-a9", "arm", (1, 1, 40), GOARCH="arm", GOARM="7,softfloat")
register("arm_cortex-a5_vfpv4 arm_cortex-a7_vfpv4 arm_cortex-a7_neon-vfpv4 "
         "arm_cortex-a8_vfpv3 arm_cortex-a9_neon arm_cortex-a9_vfpv3-d16 arm_cortex-a15_neon-vfpv4",
         "arm", (1, 1, 40), GOARCH="arm", GOARM="7,hardfloat")
register("mips_24kc", "mips", (1, 2, 8), GOARCH="mips", GOMIPS="softfloat")
register("mipsel_24kc mipsel_24kc_24kf mipsel_74kc", "mipsel", (1, 1, 8), GOARCH="mipsle", GOMIPS="softfloat")


def sdk_target(config):
    s = config.read_text(encoding="utf-8")
    def value(k):
        m = re.search(r'^CONFIG_' + k + r'="([^"\n]+)"$', s, re.M)
        return m[1] if m else ""
    arch = value("TARGET_ARCH_PACKAGES")
    if not re.search(r"^CONFIG_USE_APK=y$", s, re.M):
        raise ValueError("SDK must use apk (CONFIG_USE_APK=y); prepare it with make defconfig")
    if arch not in TARGETS or value("ARCH") != TARGETS[arch][0]:
        raise ValueError("unsupported or inconsistent SDK target: " + value("ARCH") + "/" + arch)
    return arch


def verify_elf(path, arch):
    with path.open("rb") as f:
        h = f.read(64)
    if len(h) < 52 or h[:4] != b"\x7fELF" or h[5] not in (1, 2):
        raise ValueError("not an ELF binary: " + str(path))
    order = "little" if h[5] == 1 else "big"
    if (h[4], h[5], int.from_bytes(h[18:20], order)) != TARGETS[arch][1]:
        raise ValueError("ELF class, machine or endianness does not match " + arch)


def build(config, output, binary=None):
    arch = sdk_target(config)
    settings = dict(TARGETS[arch][2], CGO_ENABLED="0", GOOS="linux")
    if os.environ.get("GOARCH") not in (None, "", settings["GOARCH"]):
        raise ValueError("GOARCH conflicts with SDK " + arch + "; unset it")
    if binary is None:
        subprocess.run(["go", "build", "-buildvcs=false", "-trimpath", "-ldflags=-s -w",
                        "-o", str(output), "./cmd/net-merge-openwrt"], check=True,
                       cwd=Path(__file__).resolve().parents[1], env=dict(os.environ, **settings))
    target = binary or output
    verify_elf(target, arch)
    info = subprocess.check_output(["go", "version", "-m", str(target)], text=True)
    actual = dict(re.findall(r"^\s*build\s+([A-Z0-9_]+)=(\S+)$", info, re.M))
    if not re.search(r"^\s*path\s+net-merge/cmd/net-merge-openwrt$", info, re.M):
        raise ValueError("unexpected Go command in " + str(target))
    for k, v in settings.items():
        a = actual.get(k)
        if k == "GOARM" and a == "7":
            a = "7,hardfloat"  # Go's ARMv7 default.
        if a != v:
            raise ValueError(f"{target}: expected {k}={v}, got {a}")
    if binary is not None:
        shutil.copyfile(binary, output)
    print(f"{arch}: {' '.join(f'{k}={v}' for k, v in settings.items())}")


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("config", type=Path)
    p.add_argument("output", type=Path)
    p.add_argument("--binary", type=Path, help="verify existing Go ELF instead of compiling")
    a = p.parse_args()
    try:
        build(a.config, a.output.resolve(), a.binary)
    except (ValueError, OSError, subprocess.CalledProcessError) as e:
        sys.exit(str(e))

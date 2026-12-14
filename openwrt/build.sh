#!/bin/sh
# Usage: SDK=... PO2LMO=... [BINARY=...] ./openwrt/build.sh
set -eu
: "${SDK:?Set SDK to a prepared OpenWrt SDK directory}"
root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
cd "$root"
sdk=$(cd "$SDK" && pwd)
pkg="$sdk/package/net-merge"
if [ -e "$pkg" ] && [ ! -f "$pkg/.net-merge-build" ]; then
 echo "Existing package directory: $pkg" >&2
 exit 1
fi
mkdir -p "$pkg/bin"
touch "$pkg/.net-merge-build"
cp openwrt/Makefile LICENSE "$pkg/"
cp -R openwrt/files licenses "$pkg/"
if [ -n "${BINARY:-}" ]; then
 cp "$BINARY" "$pkg/bin/net-merge"
else
 CGO_ENABLED=0 GOOS=linux GOARCH=${GOARCH:-arm64} go build -trimpath -ldflags="-s -w" -o "$pkg/bin/net-merge" ./cmd/net-merge-openwrt
fi
arch=$(sed -n 's/^CONFIG_ARCH="\(.*\)"/\1/p' "$sdk/.config")
case "$arch:$(file -b "$pkg/bin/net-merge")" in
 aarch64:*aarch64*|x86_64:*x86-64*|arm:*ARM*|mips*:*MIPS*) ;;
 *) echo "Binary does not match SDK architecture $arch" >&2; exit 1 ;;
esac
"${PO2LMO:-po2lmo}" openwrt/po/ja/net-merge.po "$pkg/bin/net-merge.ja.lmo"
cd "$sdk"
for p in net-merge luci-app-net-merge luci-i18n-net-merge-ja; do
 sed -i "/^CONFIG_PACKAGE_$p=/d; /^# CONFIG_PACKAGE_$p is not set/d" .config
 echo "CONFIG_PACKAGE_$p=m" >>.config
done
make defconfig
make package/net-merge/clean V=s
make -j2 package/net-merge/compile V=s
find bin/packages -type f -name '*net-merge*.apk' -print

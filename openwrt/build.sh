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
cd "$sdk"
for p in net-merge luci-app-net-merge luci-i18n-net-merge-ja; do
 sed -i "/^CONFIG_PACKAGE_$p=/d; /^# CONFIG_PACKAGE_$p is not set/d" .config
 echo "CONFIG_PACKAGE_$p=m" >>.config
done
make defconfig
cd "$root"
if [ -n "${BINARY:-}" ]; then
 python3 openwrt/build_target.py "$sdk/.config" "$pkg/bin/net-merge" --binary "$BINARY"
else
 python3 openwrt/build_target.py "$sdk/.config" "$pkg/bin/net-merge"
fi
"${PO2LMO:-po2lmo}" openwrt/po/ja/net-merge.po "$pkg/bin/net-merge.ja.lmo"
cd "$sdk"
# The static daemon and LuCI assets need no target libraries at build time.
# Keep runtime dependencies in APK metadata without rebuilding all kernel modules.
case "${BUILD_SDK_DEPS:-0}" in
 0) set -- NO_DEPS=1 ;;
 1) set -- ;;
 *) echo "BUILD_SDK_DEPS must be 0 or 1" >&2; exit 1 ;;
esac
make "$@" package/net-merge/clean V=s
make "$@" -j2 package/net-merge/compile V=s
find bin/packages -type f -name '*net-merge*.apk' -print

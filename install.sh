#!/bin/sh
set -eu

install_net_merge() {
	[ "$(id -u)" = 0 ] || { echo 'root で実行してください。' >&2; return 1; }
	grep -qx 'aarch64_cortex-a53' /etc/apk/arch || {
		echo 'この APK は aarch64_cortex-a53 用です。' >&2
		return 1
	}
	umask 077
	tmp=$(mktemp -d /tmp/net-merge.XXXXXX)
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 1' HUP INT TERM
	cd "$tmp"
	base=https://github.com/nekoneko2872/net-merge-for-OpenWrt/releases/download/v0.1.1
	set -- luci-app-net-merge-0.1.1-r1.apk luci-i18n-net-merge-ja-0.1.1-r1.apk net-merge-0.1.1-r1.apk
	for file in net-merge-public.pem SHA256SUMS "$@"; do
		wget -O "$file" "$base/$file"
	done
	echo 'c7d9deed746ad11ca054576e47cb6cea6b75d74b5e5efeeb36877882ab876ea1  net-merge-public.pem' | sha256sum -c -
	[ "$(sha256sum "$@" net-merge-public.pem)" = "$(cat SHA256SUMS)" ] || {
		echo 'SHA256SUMS と一致しないため中止しました。' >&2
		return 1
	}
	mkdir keys
	cp net-merge-public.pem keys/
	# Only the three local packages are candidates. Never resolve missing
	# dependencies against a different SNAPSHOT or a cached feed.
	set -- --keys-dir "$tmp/keys" --repositories-file /dev/null --no-network --no-cache
	apk "$@" verify ./*.apk
	apk "$@" add --simulate ./*.apk
	apk "$@" add ./*.apk
	echo '導入しました。LuCI の「ネットワーク → Net Merge」を開いてください。'
}

install_net_merge

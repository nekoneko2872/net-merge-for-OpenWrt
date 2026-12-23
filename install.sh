#!/bin/sh
set -eu

check_free_space() {
	path=$1
	needed=$2
	available=$(LC_ALL=C df -Pk "$path" | awk 'END {print $4}')
	case "$available" in
		''|*[!0-9]*) printf '空き容量を確認できません: %s\n' "$path" >&2; return 1 ;;
	esac
	printf '%s: 空き %s KiB / 目安 %s KiB\n' "$path" "$available" "$needed"
	if [ "$available" -lt "$needed" ]; then
		printf '空き容量不足: %s（あと %s KiB が必要）\n' "$path" "$((needed - available))" >&2
		return 1
	fi
}

report_optional() {
	if ! apk info -e kmod-nf-conntrack-netlink >/dev/null 2>&1; then
		echo '任意: conntrack netlink 未導入。接続数は /proc からの取得を試みます。'
	fi
	if ! apk info -e kmod-nft-connlimit >/dev/null 2>&1; then
		echo '任意: nft connlimit 未導入。UDP 上限は接続数を取得できる場合のみ定期確認します。'
	fi
}

# Match the runtime updater's target as well as the CPU family.
platform_ok() {
	[ "$(cat "$1")" = aarch64_cortex-a53 ] || return 1
	grep -qxE 'DISTRIB_TARGET=(qualcommax/ipq807x|"qualcommax/ipq807x"|'"'"'qualcommax/ipq807x'"'"')' "$2"
}

download_assets() {
	api=https://api.github.com/repos/nekoneko2872/net-merge-for-OpenWrt/releases
	tag=v0.1.5
	wget -T 15 -O release.json "$api/tags/$tag"
	[ "$(jsonfilter -i release.json -e '@.tag_name')" = "$tag" ] || {
		echo 'GitHub のリリース情報を確認できません。' >&2
		return 1
	}
	for file in "$@"; do
		url=$(jsonfilter -i release.json -e "@.assets[@.name=\"$file\"].url")
		case "${url##*/}" in
			''|0*|*[!0-9]*) echo "配布 URL を確認できません: $file" >&2; return 1 ;;
		esac
		[ "$url" = "$api/assets/${url##*/}" ] || return 1
		wget -T 20 --header='Accept: application/octet-stream' -O "$file" "$url"
	done
}

install_net_merge() {
	check_only=0
	case "${1:-}" in
		'') ;;
		--check) check_only=1 ;;
		*) echo '使い方: sh install.sh [--check]' >&2; return 2 ;;
	esac
	[ "$#" -le 1 ] || { echo '使い方: sh install.sh [--check]' >&2; return 2; }
	[ "$(id -u)" = 0 ] || { echo 'root で実行してください。' >&2; return 1; }
	platform_ok /etc/apk/arch /etc/openwrt_release || {
		echo 'この APK は qualcommax/ipq807x (aarch64_cortex-a53) 用です。' >&2
		return 1
	}
	# Leave headroom over the released APKs' payload and download sizes.
	overlay=/
	[ ! -d /overlay/upper ] || overlay=/overlay
	check_free_space /tmp 2745
	check_free_space "$overlay" 5325
	report_optional
	umask 077
	tmp=$(mktemp -d /tmp/net-merge.XXXXXX)
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 1' HUP INT TERM
	cd "$tmp"
	set -- luci-app-net-merge-0.1.5-r1.apk luci-i18n-net-merge-ja-0.1.5-r1.apk net-merge-0.1.5-r1.apk
	download_assets net-merge-public.pem SHA256SUMS "$@"
	echo 'bf421770760679bc1c15db95d876cc8c20f9d69aea4c7bb4e17e21d60c852621  net-merge-public.pem' | sha256sum -c -
	echo '157d263bbb363d8689ab1ee74d2745f1297ae7ac02e28f01d1433ea9ba126df3  SHA256SUMS' | sha256sum -c -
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
	if ! apk "$@" add --simulate ./*.apk; then
		echo '必須依存または既存パッケージを確認してください（詳細は上の APK 出力）。' >&2
		return 1
	fi
	if [ "$check_only" = 1 ]; then
		echo '事前確認に合格しました。インストールは行っていません。'
		return 0
	fi
	apk "$@" add ./*.apk
	echo '導入しました。LuCI の「ネットワーク → Net Merge」を開いてください。'
}

install_net_merge "$@"

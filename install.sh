#!/bin/sh
# POSIX / BusyBox ash. No third-party feeds, permanent keys, or system upgrades.
set -eu
LC_ALL=C
export LC_ALL
api='https://api.github.com/repos/nekoneko2872/net-merge-for-OpenWrt/releases'
browser='https://github.com/nekoneko2872/net-merge-for-OpenWrt/releases/download'
pin='bf421770760679bc1c15db95d876cc8c20f9d69aea4c7bb4e17e21d60c852621'

die() { printf 'Net Merge: %s\n' "$*" >&2; exit 1; }
usage() { echo 'Usage: sh install.sh [--check | --confirm] [--version vX.Y.Z]'; }
valid_tag() {
	case "$1" in ''|*[!v0-9.]*) return 1;; esac
	printf '%s\n' "$1" | grep -Eq '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'
}
# Read OpenWrt metadata as data; do not execute the file.
release_value() {
	awk -F= -v k="$1" '$1==k {v=substr($0,length(k)+2); q=substr(v,1,1);
		if ((q=="\"" || q=="\047") && substr(v,length(v))==q) v=substr(v,2,length(v)-2);
		print v}' "$2"
}
# A squashfs root may use a loop device over the root partition (fstools'
# rootdisk driver). Prove its actual backing block device, not its alias.
block_kernel_name() {
	[ -b "$1" ] || return 1
	# OpenWrt's stock BusyBox may omit stat. ls -lnL reports decimal rdev.
	devnum=$(ls -lnL "$1" | awk '
	$1 ~ /^b/ && $5 ~ /^[0-9]+,$/ && $6 ~ /^[0-9]+$/ {
		sub(/,$/,"",$5); print $5 ":" $6; n++
	}
	END {if(n!=1) exit 1}') || return 1
	npath=$(readlink -f "/sys/dev/block/$devnum") || return 1
	[ "$(cat "$npath/dev")" = "$devnum" ] || return 1
	printf '%s\n' "${npath##*/}"
}
loop_backing_ok() {
	loop=${1#/dev/loop}
	case "$loop" in ''|*[!0-9]*) return 1;; esac
	[ "$(block_kernel_name "$1")" = "loop$loop" ] || return 1
	backing=$(cat "/sys/class/block/loop$loop/loop/backing_file") || return 1
	case "$backing" in /dev/*) ;; *) return 1;; esac
	node=${backing#/dev/}
	case "$node" in ''|*[!a-zA-Z0-9_-]*) return 1;; esac
	kernel=$(block_kernel_name "$backing") || return 1
	printf '%s\n' "$kernel" | grep -Eq '^(sd[a-z]+[0-9]*|vd[a-z]+[0-9]*|xvd[a-z]+[0-9]*|nvme[0-9]+n[0-9]+(p[0-9]+)?|mmcblk[0-9]+(p[0-9]+)?|mtdblock[0-9]+)$'
}
# Restrict apk's local-package exception to demonstrably persistent filesystems.
# A bare /overlay/upper directory does NOT prove it survives a reboot (failsafe).
persistent_store() {
	candidate=$(awk '
	function rw(opts) {return ("," opts ",") ~ /,rw,/ && ("," opts ",") !~ /,ro,/}
	function disk(src,fs) {return src !~ /^(tmpfs|ramfs|rootfs|\/dev\/(ram|zram))/ &&
		fs ~ /^(ext4|f2fs|btrfs|jffs2|ubifs|xfs)$/}
	BEGIN {split("/bin /etc /lib /opt /root /sbin /usr /www", dirs, " ")}
    $2=="/" {roots++; root=$1; fs=$3; opts=$4}
	$2=="/overlay" {stores++; overlay=$1; ofs=$3; oopt=$4}
	$2=="/overlay/upper" || index($2,"/overlay/upper/")==1 {nested=1}
	index($2,"/overlay/")==1 {bad_split=1}
    {
        for (i in dirs) {
            d=dirs[i]
            if (index($2,d "/")==1) bad_split=1
            if ($2!=d) continue
            o="," $4 ","
            if (seen[d]++ || $3!="overlay" || !rw($4) || !index(o,",lowerdir=" d ",") ||
                !index(o,",upperdir=/overlay/upper" d ",") || !index(o,",workdir=/overlay/work" d ",")) bad_split=1
        }
    }
    END {
        if (!rw(opts)) exit 1
		if (disk(root,fs)) {print "/ " root; exit}
		if ((fs=="overlay" || fs=="overlayfs") && ("," opts ",") ~ /,upperdir=\/overlay\/upper,/ &&
		    !nested && rw(oopt) && disk(overlay,ofs)) {print "/overlay " overlay; exit}
        if (fs=="tmpfs" && root=="tmpfs" && roots==1 && stores==1 && !bad_split &&
            ofs=="ext4" && rw(oopt) && overlay ~ /^\/dev\/[a-zA-Z0-9_-]+$/) {
            for (i in dirs) if (seen[dirs[i]]!=1) exit 1
            print "split " overlay; exit
        }
		exit 1
	}' "$1") || return 1
	source=${candidate#* }
	case "$candidate" in
        split\ *)
            [ -d /overlay ] && [ ! -L /overlay ] || return 1
            for base in /overlay/upper /overlay/work; do
                [ -d "$base" ] && [ ! -L "$base" ] || return 1
                for sub in bin etc lib opt root sbin usr www; do
                    [ -d "$base/$sub" ] && [ ! -L "$base/$sub" ] || return 1
                done
            done
            kernel=$(block_kernel_name "$source") || return 1
            printf '%s\n' "$kernel" | grep -Eq '^(sd[a-z]+[0-9]*|vd[a-z]+[0-9]*|xvd[a-z]+[0-9]*|nvme[0-9]+n[0-9]+(p[0-9]+)?|mmcblk[0-9]+(p[0-9]+)?|mtdblock[0-9]+)$' || return 1
            printf '%s\n' '/overlay'; return;;
    esac
    case "$source" in /dev/loop*) loop_backing_ok "$source" || return 1;; esac
	printf '%s\n' "${candidate%% *}"
}
space() {
	free=$(df -Pk "$1" | awk 'END {print $4}')
	case "$free" in ''|*[!0-9]*) die "空き容量を確認できません: $1";; esac
	[ "$free" -ge "$2" ] || die "$1 の空き容量が不足しています (必要 $2 KiB、空き $free KiB)。"
}
# Bound writes even when the remote server sends more data than advertised.
fetch() (
	limit=$1; out=$2; wait=$3; shift 3
	ulimit -f $(( (limit + 511) / 512 )) || return 1
	wget -T "$wait" -O "$out" "$@" || return 2
	[ "$(wc -c < "$out")" -le "$limit" ] || die "配布サイズの上限を超過: $out"
)
# Status commands are advisory: never skip verification or spin on a 403.
api_error() {
    if fetch 16384 rate.json 4 'https://api.github.com/rate_limit' 2>/dev/null; then
        remaining=$(jsonfilter -i rate.json -e '@.resources.core.remaining' 2>/dev/null) || remaining=
        reset=$(jsonfilter -i rate.json -e '@.resources.core.reset' 2>/dev/null) || reset=
        case "$reset" in ''|*[!0-9]*) ;; *)
            [ "$remaining" != 0 ] || die "GitHub API rate limit exhausted: retry after Unix time $reset.";;
        esac
    fi
    die "Cannot download $1 from GitHub. Check the HTTP status, network, clock and TLS; do not bypass verification."
}
j() { jsonfilter -i release.json -e "$1"; }
field() { j "@.assets[@.name=\"$1\"].$2"; }
has() { grep -Fxq "$1" names; }
# Record only trusted, bounded scalar values and locally constructed filenames.
# The manifest is never allowed to supply paths or command arguments.
prepare_asset() {
	file=$1; limit=$2
	url=$(field "$file" url) || die "配布 URL が見つかりません: $file"
	id=${url##*/}
	case "$id" in ''|0*|*[!0-9]*) die "不正な配布 ID: $file";; esac
	[ "$url" = "$api/assets/$id" ] || die "配布 URL が一致しません: $file"
	size=$(field "$file" size) || die "配布サイズが見つかりません: $file"
	case "$size" in ''|0*|*[!0-9]*) die "不正な配布サイズ: $file";; esac
	[ "${#size}" -le 9 ] && [ "$size" -le "$limit" ] || die "配布サイズが上限を超えています: $file"
	digest=$(field "$file" digest) || die "配布 SHA-256 が見つかりません: $file"
	hash=${digest#sha256:}
	case "$hash" in *[!0123456789abcdef]*) die "不正な SHA-256: $file";; esac
	[ "$digest" = "sha256:$hash" ] && [ "${#hash}" -eq 64 ] || die "不正な SHA-256: $file"
	if [ "$file" = net-merge-public.pem ]; then
		[ "$hash" = "$pin" ] || die '配布署名鍵が変更されています。インストールを中止しました。'
	fi
	if grep -q "^$id " downloads; then die '配布 ID が重複しています。'; fi
	printf '%s %s %s %s\n' "$id" "$size" "$hash" "$file" >> downloads
}
apk_local() {
	apk --repositories-file /dev/null --no-network --no-cache --keys-dir "$tmp/keys" "$@"
}
# Only install/upgrade these exact three packages. Same-version packages can
# be omitted by apk (a no-op) but must then already be installed at that version.
check_plan() {
	awk -v ver="$version" '
	NR==FNR {want[$1]=1; next}
	/^\(/ {
		if ($1 !~ /^\([0-9]+\/[0-9]+\)$/ || !($3 in want) || seen[$3]++) exit 1
		if ($2=="Installing" || $2=="Reinstalling") {
			if (NF!=4 || $4!="(" ver ")") exit 1
		} else if ($2=="Upgrading") {
			if (NF!=6 || $4 !~ /^\([0-9][0-9A-Za-z._+~-]*$/ || $5!="->" || $6!=ver ")") exit 1
		} else exit 1
		print $3
		next
	}
	/^OK([: ]|$)/ || /^$/ {next}
	{exit 1}
	' packages plan > planned || die '予定外の変更があるため中止しました (上の APK 出力を確認してください)。'
	while read -r pkg; do
		if ! grep -Fxq "$pkg" planned; then
			apk_local info -e "$pkg=$version" >/dev/null 2>&1 || die "APK が $pkg=$version の導入を確認できません。"
		fi
	done < packages
}

install_net_merge() {
	check_only=0; confirm=0; tag_opt=
	while [ "$#" -ne 0 ]; do
		case "$1" in
			--check) [ "$confirm" = 0 ] || { usage >&2; exit 2; }; check_only=1;;
            --confirm) [ "$check_only" = 0 ] || { usage >&2; exit 2; }; confirm=1;;
			--version)
				[ -z "$tag_opt" ] && [ "$#" -ge 2 ] && valid_tag "$2" || { usage >&2; exit 2; }
				tag_opt=$2; shift;;
			--help|-h) usage; exit 0;;
			*) usage >&2; exit 2;;
		esac
		shift
	done
    [ "$confirm" = 0 ] || [ -t 0 ] || die '--confirm requires an interactive terminal.'
	[ "$(id -u)" = 0 ] || die 'root で実行してください。'
	for tool in apk jsonfilter wget sha256sum; do command -v "$tool" >/dev/null || die "$tool が必要です (apk 版の OpenWrt が対象)。"; done
	case "$(apk --version)" in 'apk-tools 3.'*) ;; *) die 'apk-tools v3 が必要です。opkg/IPK には対応していません。';; esac
	rel=/etc/openwrt_release
	[ -r "$rel" ] && [ "$(release_value DISTRIB_ID "$rel")" = OpenWrt ] || die '公式 OpenWrt のリリース情報を確認できません。'
	target=$(release_value DISTRIB_TARGET "$rel")
	case "$target" in *[!A-Za-z0-9_./-]*|/*|*/|'') die '不正な OpenWrt ターゲットです。';; */*) ;; *) die 'OpenWrt ターゲットを確認できません。';; esac
	if [ -r /etc/apk/arch ]; then arch=$(cat /etc/apk/arch); else arch=$(apk --print-arch); fi
	case "$arch" in ''|*[!a-zA-Z0-9_-]*) die 'APK アーキテクチャーを確認できません。';; esac
	overlay=$(persistent_store /proc/mounts) || die '書き込み可能な永続 root/overlay を確認できません。RAM 起動・復旧モードでは導入しません。'
	[ "$overlay" = / ] || { [ -d /overlay/upper ] && [ ! -L /overlay/upper ]; } || die '永続 overlay の上書き領域が見つかりません。'
	umask 077
	space /tmp 1024
	tmp=$(mktemp -d /tmp/net-merge.XXXXXX)
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 1' HUP INT TERM
	cd "$tmp"
	endpoint=$api/latest; [ -z "$tag_opt" ] || endpoint=$api/tags/$tag_opt
	fetch 524288 release.json 20 "$endpoint" || api_error release.json
	tag=$(j '@.tag_name') && valid_tag "$tag" && [ "$(j '@.draft')" = false ] && [ "$(j '@.prerelease')" = false ] || die '安定版のリリース情報を確認できません。'
	[ -z "$tag_opt" ] || [ "$tag" = "$tag_opt" ] || die '指定タグと取得したタグが一致しません。'
	j '@.assets[*].name' > names || die '配布ファイル一覧がありません。'
	base=${tag#v}
	# One common LuCI package revision identifies the whole signed bundle.
	rev=$(awk -v pre="luci-app-net-merge-$base-r" 'index($0,pre)==1 {
		r=substr($0,length(pre)+1); if (sub(/\.apk$/,"",r) && r ~ /^(0|[1-9][0-9]*)$/) {n++; v=r}
	} END {if(n!=1) exit 1; print v}' names) || die "$tag の APK リビジョンを特定できません。"
	version=$base-r$rev
	ui=luci-app-net-merge-$version.apk; ja=luci-i18n-net-merge-ja-$version.apk
	core=net-merge-${version}_$arch.apk; sums=SHA256SUMS.$arch
	# Mixed revisions or a partial modern bundle must never trigger legacy fallback.
	core_count=$(awk -v pre="net-merge-$base-r" -v end="_$arch.apk" '
		index($0,pre)==1 && length($0)>length(pre)+length(end) && substr($0,length($0)-length(end)+1)==end {
			r=substr($0,length(pre)+1,length($0)-length(pre)-length(end)); if (r ~ /^(0|[1-9][0-9]*)$/) n++
		} END {print n+0}' names)
	[ "$core_count" -le 1 ] || die "$tag に $arch 用の APK が複数あります。"
	if ! has "$sums" && [ "$core_count" -eq 0 ]; then
		[ "$arch/$target" = 'aarch64_cortex-a53/qualcommax/ipq807x' ] || die "$tag に $arch ($target) 用の APK はありません。"
		core=net-merge-$version.apk; sums=SHA256SUMS
	fi
	printf 'Net Merge %s (%s / %s)\n' "$version" "$target" "$arch"
	: > downloads
	prepare_asset net-merge-public.pem 16384; prepare_asset "$sums" 16384
	for file in "$ui" "$ja" "$core"; do prepare_asset "$file" 16777216; done
	needed=$(awk '{s+=$2} END {print 1024+int((s+1023)/1024)}' downloads)
	space /tmp "$needed"
	use_api=0
    while read -r id size hash file; do
        if [ "$use_api" = 0 ]; then
            # Try only one direct-host timeout per run. Never retry a digest failure.
            if fetch "$size" "$file" 5 "$browser/$tag/$file"; then :
            elif [ "$?" = 2 ]; then use_api=1
            else die "Unexpected direct asset size: $file"; fi
        fi
        if [ "$use_api" = 1 ]; then
            fetch "$size" "$file" 20 --header='Accept: application/octet-stream' "$api/assets/$id" || api_error "$file"
        fi
		[ "$(wc -c < "$file")" -eq "$size" ] && printf '%s  %s\n' "$hash" "$file" | sha256sum -c - || die "配布データが一致しません: $file"
	done < downloads
	sha256sum "$ui" "$ja" "$core" net-merge-public.pem > expected
	expected_hash=$(sha256sum expected); manifest_hash=$(sha256sum "$sums")
	[ "${expected_hash%% *}" = "${manifest_hash%% *}" ] || die 'チェックサム一覧が選択した APK と一致しません。'
	mkdir keys; cp net-merge-public.pem keys/
	set -- "./$ui" "./$ja" "./$core"
	apk_local verify "$@" || die 'APK 署名を検証できません。'
	printf '%s\n' luci-app-net-merge luci-i18n-net-merge-ja net-merge > packages
	bytes=0
	for file in "$@"; do
		case "$file" in "./$ui") pkg=luci-app-net-merge; apkarch=noarch;; "./$ja") pkg=luci-i18n-net-merge-ja; apkarch=noarch;; *) pkg=net-merge; apkarch=$arch;; esac
		apk_local adbdump --format json "$file" > info || die "APK メタデータを確認できません: $file"
		[ "$(jsonfilter -i info -e '@.info.name')" = "$pkg" ] &&
		[ "$(jsonfilter -i info -e '@.info.version')" = "$version" ] &&
		[ "$(jsonfilter -i info -e '@.info.arch')" = "$apkarch" ] || die "署名済みパッケージの名前・版・アーキテクチャーが一致しません: $file"
		n=$(jsonfilter -i info -e '@.info["installed-size"]') || die "展開サイズがありません: $file"
		case "$n" in ''|0*|*[!0-9]*) die "不正な展開サイズ: $file";; esac
		[ "${#n}" -le 9 ] && [ "$n" -le 134217728 ] || die "展開サイズが上限を超えています: $file"
		bytes=$((bytes + n))
	done
	space "$overlay" $((1024 + (bytes + 1023) / 1024))
	# Never download feed packages, persist the publisher key, or ignore signatures.
	# On a verified disk-backed root, apk may call local files "non-repository".
	if ! apk_local add --force-non-repository --simulate "$@" > plan 2>&1; then
		cat plan >&2; die '依存関係または既存パッケージが競合しています。表示された不足パッケージはこの機器の公式フィードで揃えてください。'
	fi
	cat plan
	check_plan
	if [ "$check_only" = 1 ]; then echo '事前確認に合格しました。インストールは行っていません。'; return; fi
    # Keep the verified files in this private, temporary workspace while the
    # administrator reads the plan. No persistent cache or second download.
    if [ "$confirm" = 1 ]; then
        printf 'Apply this verified package plan now? [y/N] ' >&2
        if ! IFS= read -r answer; then answer=; fi
        case "$answer" in y|Y) ;; *) echo 'Cancelled; no packages changed.'; return;; esac
        apk_local add --force-non-repository --simulate "$@" > reconfirm 2>&1 || die 'APK preflight changed. Check again.'
        first=$(sha256sum plan); second=$(sha256sum reconfirm)
        [ "${first%% *}" = "${second%% *}" ] || die 'APK plan changed during confirmation. Check again.'
    fi
	apk_local add --force-non-repository "$@" || die 'APK の適用に失敗しました。apk の出力を確認してください。'
	while read -r pkg; do apk_local info -e "$pkg=$version" >/dev/null || die "導入後の $pkg を確認できません。"; done < packages
	echo 'インストールしました。LuCI の「ネットワーク → Net Merge」を開いてください。'
}

install_net_merge "$@"

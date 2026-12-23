# Net Merge for OpenWrt

自宅の固定回線とスマホのテザリングなど、複数の WAN に通信を振り分ける LuCI アプリです。新しい接続ごとに回線を選びます。1 本の TCP 接続で両方の速度を足すことはできません。

## インストール

配布している APK は OpenWrt SNAPSHOT の qualcommax/ipq807x（aarch64_cortex-a53）向けです。LuCI と firewall4 が必要です。

初回導入、v0.1.2 以前からの移行、または `github.com` への接続に失敗する場合は、次の SSH 手順を使ってください。v0.1.3 以降で通常のダウンロードが可能な場合は、LuCI の「ネットワーク → Net Merge → ソフトウェア更新」から更新できます。

ルーターに SSH でログインし、root で次のブロックをまとめて実行してください。空き容量、署名、依存関係を確認します。この時点ではインストールしません。

公開済みの v0.1.5 は、導入スクリプト内でも `github.com` に接続します。下の関数はスクリプト、公開鍵、チェックサム、3 個の APK をすべて GitHub API から取得します。`api.github.com` とリダイレクト先の配布サーバーへの HTTPS 接続、`jsonfilter`、`wget` が必要です。

```sh
nm_install() (
    set -eu
    work=$(mktemp -d /tmp/nm.XXXXXX)
    trap 'rm -rf "$work"' EXIT
    api=https://api.github.com/repos/nekoneko2872/net-merge-for-OpenWrt/releases
    wget -T 15 -O "$work/release.json" "$api/tags/v0.1.5"
    [ "$(jsonfilter -i "$work/release.json" -e '@.tag_name')" = v0.1.5 ]

    # v0.1.5 のスクリプト内の wget -O ファイル名 URL も API 経由にする
    wget() {
        [ "$1" = -O ] || return 1
        url=$(jsonfilter -i "$work/release.json" -e "@.assets[@.name=\"$2\"].url")
        case "${url##*/}" in ''|0*|*[!0-9]*) return 1 ;; esac
        [ "$url" = "$api/assets/${url##*/}" ] || return 1
        echo "$url"
        command wget -T 20 --header='Accept: application/octet-stream' -O "$2" "$url"
    }
    cd "$work"
    wget -O install.sh || exit 1
    echo '8ba369bee3f9e0c2ef5797e3cd0d3d802d25317619e4f043d4bf4df5ab00d1d1  install.sh' | sha256sum -c - || exit 1
    ( . ./install.sh )
)
nm_install --check
```

「事前確認に合格しました」と表示されたら、同じ SSH セッションで次を実行します。ファイルを再取得し、署名とハッシュをもう一度検証してから導入します。

```sh
nm_install
```

[v0.1.5の配布ファイル](https://github.com/nekoneko2872/net-merge-for-OpenWrt/releases/tag/v0.1.5)から本体、LuCI画面、日本語訳の3個を導入します。必要な空き容量の目安はoverlayに5,325 KiB、`/tmp`に2,745 KiBです。既存の `/etc/config/net-merge` は設定ファイルとして扱われます。更新後にLuCIを再読み込みしてください。

必要なパッケージが足りない場合は、導入前の確認で止まります。別の SNAPSHOT からカーネルモジュールを取り寄せることはありません。
`kmod-nf-conntrack-netlink` と `kmod-nft-connlimit` は任意です。未導入でも Net Merge 自体は利用できます。

## 管理画面から更新（0.1.3 以降）

v0.1.3～v0.1.5 の LuCI 更新機能はファイルの取得に `github.com` を使用します。接続できない環境で v0.1.5 を導入する場合は、上記の SSH 手順を使ってください。

LuCI の「ネットワーク → Net Merge → ソフトウェア更新」で、導入済みの版、GitHub の最新安定版、最終確認時刻を表示します。「今すぐ確認」はメタデータだけを取得します。新版が見つかったら、版を確認して「更新をインストール」を押します。**自動で行うのは確認だけ**です。ルーターを再起動する操作ではありませんが、更新中は経路や LuCI 接続が一時的に途切れることがあります。電源を切らず、完了後は画面を再読み込みしてください。

- 初回は起動後約 45 秒で確認し、以後 12 時間ごと、失敗時は 15 分後に再確認します。時計・WAN・HTTPS 用 CA が必要です。残り時間・状態は RAM に保存し、再起動後に取り直します。回線合成を無効にしても確認は続きます。自動確認を停止するには `/etc/init.d/net-merge-update disable && /etc/init.d/net-merge-update stop`、再開時は `enable` と `start` を実行してください。
- 通常の LuCI root 管理者は利用できます。独自ロールには閲覧用の `luci-app-net-merge` に加え、手動確認・更新用の `luci-app-net-merge-update` 書込権限が必要です。公開 URL やシェルコマンドを入力する機能はありません。
- 対象は上記の qualcommax/ipq807x 版で、3 個の APK が同じ版で正常に導入済みの場合だけです。固定した公開鍵・APK 署名・SHA-256・署名済みパッケージ名/版/アーキテクチャ・空き容量・依存関係を確認します。確認した候補が変わった時、同じ版・旧版、鍵が変わった時、別のパッケージ変更が必要な時は導入しません。設定の `/etc/config/net-merge` は従来の conffile のままです。
- 停電やインストールエラー時はロールバックを保証しません。LuCI の結果、`logread`、`apk query --from installed --fields name,version,status net-merge luci-app-net-merge luci-i18n-net-merge-ja` を確認してください。不揃い・破損は信頼する同じリリースの 3 APK で手動修復し、自動的な再インストールは行いません。
- v0.1.3以降の公開鍵ファイル `net-merge-public.pem` のSHA-256は `bf421770760679bc1c15db95d876cc8c20f9d69aea4c7bb4e17e21d60c852621` です。インストーラーと更新機能は同じ値を照合し、検証した鍵を一時ディレクトリでだけ使用します。

**配布する方へ**　リポジトリ直下の `install.sh` は[配布用スクリプトの生成](openwrt/lab/PERFORMANCE-RELEASE.ja.md)に使うテンプレートです。導入には上記のリリースに添付されたスクリプトを使ってください。正式リリースは `vX.Y.Z` タグとし、3個のAPKを同じ対象向けに共通バージョン `X.Y.Z-rN` で公開します。v0.1.3から継続使用する鍵で署名してください。配布には `net-merge-public.pem`、その鍵と3個のAPKだけを記した `SHA256SUMS`（小文字のSHA-256、半角スペース2個、ファイル名）、GitHubが生成する各アセットのSHA-256が必要です。鍵の変更時は手動移行が必要です。版を更新するときは初回導入スクリプトのファイル名、鍵、必要容量と、上記コマンドのスクリプトのハッシュも確認してください。

## 最初の設定

1. 先に OpenWrt で各 WAN が単独で通信できることを確かめます。IPv4 では LAN から各 WAN への転送とマスカレードも確認してください。
2. LuCI の「ネットワーク → Net Merge」を開きます。初期設定はオフです。表示されなければページを再読み込みしてください。
3. WAN を追加し、固定スロット番号に 1、2 のように別々の値を入れます。両方を同時に使うなら優先順位を同じにします。予備回線にする場合は、そちらの数字を大きくします。
4. 有効にして「保存＆適用」を押します。再起動後も使う場合は自動起動もオンにしてください。

自動モードでは、帯域、負荷、往復遅延と、取得できる場合は回線ごとの接続数を使います。接続数は netlink、`/proc/net/nf_conntrack`、`/proc/net/ip_conntrack` の順で取得を試みます。どれも使えない場合は接続数の欄に「—」が出ます。手動モードでは設定したウェイトに従います。

connlimit がない環境では、UDP の接続数を定期的に確認します。短時間に接続が集中すると上限を超えることがあります。接続数も取れなければ UDP の上限は無効です。UDP タイムアウトを指定できない場合はカーネルの既定値を使います。いずれも稼働中の画面に表示します。

## 回線の表示と測定

- IPv4 の通常配分は**新規接続の割り当て確率**です。実測トラフィックや 1 接続の速度を表す数字ではありません。IPv6 は送信元プレフィックスで回線を選びます。
- ゲームモードは対応する新規 IPv4 UDP 接続に適用されます。ゲーム端末の IPv4 アドレスを指定すると、その端末だけに絞れます。ゲームの自動検出ではありません。
- 基準速度の手動計測は 1 回線につき上り・下りそれぞれ最大 8 MiB のデータを転送します。従量制の回線は測定対象から外せます。
- 同じ回線で IP が変わっても帯域推定を参考値として引き継ぐ場合は、その WAN に固定の回線識別名を設定します。事業者や SIM を替えた場合は識別名も変えてください。

## 停止と確認

状態は `ubus call net-merge status` で確認できます。切り分けのために一度止めるには `/etc/init.d/net-merge stop` を実行してください。

mwan3 や pbr と併用する場合は、経路表 27401〜27416、ルール優先度 27400〜27416、mark 0x4e4d0001〜0x4e4d0010 の重複に注意してください。フローオフロードが有効だと、帯域制限が一部の通信に効かないことがあります。

## 性能計測・配布

[LAN側からの性能計測](openwrt/lab/PERFORMANCE.ja.md)と、[高速化版の配布・LuCI更新の確認手順](openwrt/lab/PERFORMANCE-RELEASE.ja.md)を参照してください。

## ビルド

Linux、Go 1.27、LuCI の po2lmo、対象の OpenWrt SDK を使います。SDK 側で `make defconfig` を済ませ、APK の署名鍵を用意してから実行します。

```sh
go test ./...
SDK=/path/to/sdk PO2LMO=/path/to/po2lmo GOARCH=arm64 sh openwrt/build.sh
```

出力先は SDK の `bin/packages/` 以下です。同梱のインストーラーは公開版専用で、署名公開鍵のハッシュを固定しています。

[net-merge 0.3.7](https://github.com/net-merge/net-merge/tree/2b333a3) の回線選択処理をベースにしています。元のコードには [MIT ライセンス](licenses/net-merge-MIT)、本リポジトリでの追加分には [Apache License 2.0](LICENSE) が適用されます。

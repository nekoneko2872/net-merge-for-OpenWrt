# Net Merge for OpenWrt

自宅の固定回線とスマホのテザリングなど、複数の WAN に通信を振り分ける LuCI アプリです。新しい接続ごとに回線を選びます。1 本の TCP 接続で両方の速度を足すことはできません。

## インストール

配布している APK は OpenWrt SNAPSHOT の qualcommax/ipq807x（aarch64_cortex-a53）向けです。LuCI と firewall4 が入ったルーターに SSH でログインして、root で次の 1 行を実行してください。

```sh
f=$(mktemp) && wget -O "$f" https://github.com/nekoneko2872/net-merge-for-OpenWrt/releases/download/v0.1.1/install.sh && sh "$f"
```

[配布ファイル](https://github.com/nekoneko2872/net-merge-for-OpenWrt/releases/tag/v0.1.1)のチェックサムと APK の署名を確認し、本体、LuCI 画面、日本語訳の 3 個だけを入れます。公開鍵はこのときだけ使います。空き容量は 4 MiB 強を見込んでください。

必要なパッケージが足りない場合は、導入前の確認で止まります。別の SNAPSHOT からカーネルモジュールを取り寄せることはありません。
このリポジトリの `install.sh` に `--check` を付けると、空き容量、署名、必須依存を確認するだけで、APK はインストールしません。
`kmod-nf-conntrack-netlink` と `kmod-nft-connlimit` は任意です。未導入でも Net Merge 自体は利用できます。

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

## ビルド

Linux、Go 1.27、LuCI の po2lmo、対象の OpenWrt SDK を使います。SDK 側で `make defconfig` を済ませ、APK の署名鍵を用意してから実行します。

```sh
go test ./...
SDK=/path/to/sdk PO2LMO=/path/to/po2lmo GOARCH=arm64 sh openwrt/build.sh
```

出力先は SDK の `bin/packages/` 以下です。同梱のインストーラーは公開版専用で、署名公開鍵のハッシュを固定しています。

[net-merge 0.3.7](https://github.com/net-merge/net-merge/tree/2b333a3) の回線選択処理をベースにしています。元のコードには [MIT ライセンス](licenses/net-merge-MIT)、本リポジトリでの追加分には [Apache License 2.0](LICENSE) が適用されます。

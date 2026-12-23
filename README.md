# Net Merge for OpenWrt

固定回線とテザリングなど、複数の WAN を一台の OpenWrt ルーターで使うための LuCI アプリです。同じ優先順位の回線に新しい接続を分散するほか、普段は固定回線だけを使い、切断時にモバイル回線へ切り替える構成も選べます。

**複数の接続を別々の回線に載せる方式です。1 本の TCP 接続の速度を足し合わせるボンディングではありません。**

[最新の安定版](https://github.com/nekoneko2872/net-merge-for-OpenWrt/releases/latest) · [すべてのリリース](https://github.com/nekoneko2872/net-merge-for-OpenWrt/releases) · [ビルド・配布](openwrt/RELEASE.md)

## できること／できないこと

| 用途 | 対応範囲 |
| --- | --- |
| IPv4 の負荷分散 | 新規接続ごとに WAN を選択。帯域の余裕・遅延などに基づく自動配分と、固定ウェイトでの配分に対応。表示する配分率は新規接続の割当予定で、実測の通信量ではありません。 |
| フェイルオーバー | 回線障害を検知すると、新しい接続を使用可能な回線に割り当てます。進行中の通話やダウンロードを、切断せず別の回線に移す機能はありません。 |
| IPv6 | 送信元プレフィックスに対応する WAN へ転送。IPv4 と同じウェイト配分にはなりません。 |
| ゲーム・帯域管理 | 指定端末の新規 IPv4 UDP 接続を低遅延の回線へ誘導し、WAN ごとの帯域上限も設定可能。ゲームの自動判定はしません。 |
| 監視・更新 | LuCI で WAN 別の速度・通信量・疎通を確認。GitHub の安定版を約 12 時間ごとに確認し、管理者が選んだときだけインストールします。 |

## 対応環境

対象は **OpenWrt 25.12 以降の APK 方式**を使う標準的なルーターです。SNAPSHOT は、そのビルドに合う依存パッケージが揃う場合に限ります。機種名や「ARM64」という表記だけでは導入可否を判断できません。

- 必須：LuCI、firewall4（nftables）、netifd、procd、永続的に書き込めるルートまたは overlay。ルーターから GitHub API と配布ファイルのリダイレクト先へ HTTPS で接続できること。
- 配布 APK を使えるのは、**そのリリースに機器の APK アーキテクチャと一致する本体がある場合のみ**です。`cat /etc/apk/arch`（ファイルがなければ `apk --print-arch`）で確認できます。旧形式の配布物（例：[v0.1.5](https://github.com/nekoneko2872/net-merge-for-OpenWrt/releases/tag/v0.1.5)）は `qualcommax/ipq807x`・`aarch64_cortex-a53` 専用です。
- Airターミナル5（CKB01）の一部の OpenWrt 構成では、8 つのシステムディレクトリが永続 ext4 overlay に個別マウントされている場合も検査対象です。RAM のみの構成は対象外です。対象の Air5 で v0.1.6 を使用中の場合は、この新しい SSH 手順で一度更新してください。
- APK がない機種は、[対象 SDK でのビルド](openwrt/RELEASE.md)を参照してください。ビルド対象に入っていても全機種実機検証済みという意味ではありません。
- 対象外：[24.10 以前](https://lists.openwrt.org/pipermail/openwrt-announce/2026-December/000091.html)の opkg／IPK 世代、ベンダー独自ファームウェア、initramfs のみで動作している環境。カーネルモジュールを別の OpenWrt ビルドから流用しないでください。

## インストール

### 最新の安定版（通常はこちら）

ルーターへ SSH でログインし、root で次を実行します。**引数で版を指定しなければ GitHub Releases の最新安定版**が対象です。取得 URL と SHA-256 は導入スクリプトを固定するためのもので、インストールする版は固定しません。まずダウンロード、空き容量、APK の署名・依存関係を検査し、対話的に適用を確認します。

```sh
nm_install() (
    set -eu
    f=$(mktemp) || exit 1
    trap 'rm -f "$f"' EXIT
    wget -T 20 --header='Accept: application/vnd.github.raw+json' -O "$f" \
        'https://api.github.com/repos/nekoneko2872/net-merge-for-OpenWrt/git/blobs/7c8ede013b1da28f19a1d65c448e7eda2e5636d4' || exit 1
    printf '%s  %s\n' '8d7621ea6f1f9e7bb84554911cf6901675b3b9d032e84822f4da440eb8bb345f' "$f" | sha256sum -c - || exit 1
    sh "$f" "$@"
)
nm_install --confirm
```

事前確認に合格し、予定の 3 パッケージだけが表示されたら `y` を入力します。検証済みのファイルをそのまま使用するため、確認と適用で再ダウンロードしません。初期状態では回線分散はオフです。

確認だけで終了する場合は `nm_install --check`、非対話で適用する場合は `nm_install` を使います。各ファイルは通常の GitHub Releases から取得し、直通接続に失敗した場合は API 経由に切り替えます。

`sha256sum` が不一致なら実行しないでください。ファイルを破棄し、このリポジトリの README からやり直してください。未公開のチェックアウトでは、上の URL はまだ存在せず 404 になります。その場合は、手元のチェックアウトの `install.sh` をルーターへコピーし、そのファイルを `sh ./install.sh --confirm` で実行してください。取得できる APK は、いずれの方法でも**公開済みのものだけ**です。

### 過去のリリースを指定する

初回導入で版を固定するには、上で定義した関数に[リリース一覧](https://github.com/nekoneko2872/net-merge-for-OpenWrt/releases)のタグを渡します。例は v0.1.5 です。指定できるのは共通の配布署名鍵と必要な検証ファイルが揃う安定版（v0.1.3 以降）に限ります。対象機種・署名・依存関係の検査は省略しません。導入済みの新版を強制的にダウングレードする手順ではありません。

```sh
nm_install --version v0.1.5 --confirm
```

## 最初の設定

1. まず各 WAN が単独で通信できるよう、OpenWrt 側で設定します。IPv4 では LAN から各 WAN への転送とマスカレードも確認してください。
2. LuCI の **ネットワーク → Net Merge** を開き、利用端末がいる LAN と、使用する WAN を選びます。LAN と WAN に同じデバイスは使えません。
3. WAN ごとに別々の固定スロット番号を指定します（例：固定回線は 1、テザリングは 2）。**同時に使うなら同じ優先順位**、予備にするなら予備側の数字を大きくします。
4. 有効にして「保存＆適用」を押します。再起動後も使う場合は自動起動もオンにしてください。

**通信量の表示**：詳細設定の「通信量の単位」で、WAN の受信量・送信量に **自動／TB 優先／GB 優先／MB 優先／複合**を選べます。複合は `1 TB 250 GB` のように表示します（1 GB = 1000 MB）。速度・推定帯域は別の値なので、この設定にかかわらず bit/s・Mbit/s・Gbit/s などを自動で使い分けます。

## 更新とトラブルシューティング

- **更新**：LuCI の「ソフトウェア更新」で「今すぐ確認」→ 版を確認 →「更新をインストール」。定期確認だけで勝手に更新することはありません。更新中は経路や管理画面が一時的に切れることがあるため、可能なら有線 LAN から操作してください。設定ファイルは `/etc/config/net-merge` です。作業前にバックアップしてください。
- **旧版からの更新**：v0.1.3～v0.1.5 の管理画面は `github.com` に到達できない環境や、APK が「non-repository package」として拒否される環境で更新できない場合があります。新しいインストーラーが公開されたら、上の SSH 手順から更新できます。
- **インストールが止まる**：`--check` の出力で、配布対象、空き容量、必須パッケージを確認してください。依存不足の場合はその機器と同じリリース・カーネルの公式フィードから不足分を入れます。署名や依存検査を無効にして進めないでください。
- **従量制回線の測定**：手動の基準速度測定は WAN 1 本につき上下それぞれ最大 8 MiB を転送します。方向ごとに予備測定で転送量を決め、片方向が失敗しても成功した方向の結果を使います。低速な下りも測るには、要求サイズに応じて返す[基準サーバー](openwrt/lab/reference.py)を使ってください。テザリングなどは測定対象から外せます。
- **帯域・接続数の上限が効かない**：フローオフロードされる通信には帯域制限が効かない場合があります。`kmod-nft-connlimit` がないと UDP の接続数は定期確認になるため、短時間に接続が集中すると上限を超えます。接続数を取得できない構成ではこの上限は無効です。
- **他の経路制御と併用する**：mwan3 / pbr を使う場合は、経路表 `27401–27416`、ルール優先度 `27400–27416`、mark `0x4e4d0001–0x4e4d0010` が重ならないか確認してください。

```sh
ubus call net-merge status      # 回線・デーモンの状態
logread -e net-merge            # 関連ログ
```

一時停止は `/etc/init.d/net-merge stop`。更新の定期確認は別サービスで、分散を止めても続きます。

## 開発・テスト

Linux、Go 1.27、LuCI の `po2lmo`、対象機種に合う OpenWrt SDK を用意します。SDK は `make defconfig` まで済ませてください。

```sh
go test ./...
node --test openwrt/lab/*.test.cjs
python3 -m unittest discover -s openwrt/lab -p 'test_*.py'
SDK=/path/to/prepared-sdk PO2LMO=/path/to/po2lmo sh openwrt/build.sh
```

APK の出力先は SDK の `bin/packages/` 以下です。[配布物の生成](openwrt/RELEASE.md)／[リリースノートの書き方](docs/releases.ja.md)／[LAN 側からの性能計測](openwrt/lab/PERFORMANCE.ja.md)を参照してください。

### TODO

- [ ] 対象アーキテクチャ別に署名付き APK を継続配布し、リリースごとに機種・OpenWrt 版・導入／更新結果を記録する。
- [ ] 実回線 2 本で、単一接続と並列接続の速度、負荷時の遅延、切断から新規接続が復帰するまでの時間を比較する。
- [ ] ソフトウェア／ハードウェアオフロードの有無を分けて帯域上限を実測し、機種ごとの制約を記録する。

## ライセンス

[net-merge 0.3.7](https://github.com/net-merge/net-merge/tree/2b333a3) 由来の回線選択処理は [MIT](licenses/net-merge-MIT)、本リポジトリでの追加分は [Apache License 2.0](LICENSE) です。

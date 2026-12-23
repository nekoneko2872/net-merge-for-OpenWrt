# OpenWrt APK のビルドと配布

利用者向けの導入方法は [README](../README.md)。以下は、同じリリースに複数の CPU 向け APK を載せるためのメンテナー手順。ビルド・検証コマンドはローカルで完結し、GitHub へは公開しない。

## 1. SDK ごとにビルド

Linux、Python 3、Go（[go.mod](../go.mod) に記載の版）、LuCI の `po2lmo` を用意する。[OpenWrt の公式配布](https://downloads.openwrt.org/)から対象リリース・ターゲットの SDK を取得し、チェックサムを確認する。各 SDK で先に `make defconfig` を実行すること。

```sh
SDK=/path/to/prepared-sdk PO2LMO=/path/to/po2lmo sh openwrt/build.sh
```

静的な Go バイナリと LuCI の資材だけを詰めるため、標準では依存パッケージや全カーネルモジュールの再コンパイルを省く。APK の実行時依存は維持される。SDK の依存パッケージも再ビルドする場合は `BUILD_SDK_DEPS=1` を追加する。

SDK の `.config` から `CONFIG_TARGET_ARCH_PACKAGES` と `CONFIG_ARCH` を読み、対応する Linux 用の静的 Go バイナリをビルドする。`GOARCH` を手指定する必要はない。`BINARY=/path/to/net-merge` を渡す場合も、ELF の CPU・32/64 bit・エンディアンと Go のビルド情報を照合する。出力先は SDK の `bin/packages/` 以下。SDK が依存パッケージの定義不足を警告した場合は、対象リリースに合う feeds を用意してビルドし直す。必須依存の抜けた APK は配布用にまとめられない。

| 系統 | 対象 APK アーキテクチャ |
|---|---|
| x86-64 | `x86_64`（Go の CPU レベルは v1） |
| ARM64 | `aarch64_generic`、`aarch64_cortex-a53`、`aarch64_cortex-a72`、`aarch64_cortex-a76` |
| ARMv7 | `arm_cortex-a7`、`arm_cortex-a9` と、[ビルド定義](build_target.py)に列挙した Cortex-A5/A7/A8/A9/A15 の VFP・NEON 付き ABI |
| 32-bit MIPS | `mips_24kc`、`mipsel_24kc`、`mipsel_24kc_24kf`、`mipsel_74kc`（big/little endian は別バイナリ） |

上表は**ビルド可能な組み合わせ**で、すべての機種での動作確認表ではない。対象外の ABI を別の名前で配布しない。OpenWrt 25.12 系・対応 snapshot の apk 環境を対象とし、opkg/IPK、独自ファーム、依存 kmod を同じカーネル用の公式 feed から取得できない環境は対象外。特にストレージの小さい MIPS では初回インストールの事前確認が必要。

## 2. 署名済み成果物をまとめる

全 SDK を同じソース版・パッケージリビジョンでビルドする。配布用の APK は従来と同じ配布鍵で署名されたものに限る。この手順は署名せず、秘密鍵も必要としない。二つの LuCI パッケージは、代表の SDK で生成した同じ `noarch` APK を全 CPU で共有する。

```sh
V=0.1.6-r1                 # openwrt/Makefile の PKG_VERSION-rPKG_RELEASE
APK=/path/to/sdk/staging_dir/host/bin/apk
python3 openwrt/lab/assemble_release.py --version "$V" --apk "$APK" \
  --key /path/to/net-merge-public.pem --common /build/a53/packages \
  --core aarch64_cortex-a53=/build/a53/packages/net-merge-${V}.apk \
  --core x86_64=/build/x86/packages/net-merge-${V}.apk \
  /path/to/new-release-dir
```

`--common` は LuCI と翻訳の APK があるディレクトリ。`--core` は実際に用意した CPU 分だけ指定する。出力ディレクトリは新規・親は既存とする。ツールは鍵のフィンガープリント・APK 署名・名前・リビジョン・APK 内部の arch・本体 ELF・必須依存関係 を確認してから、以下を生成する。

- CPU 別：`net-merge-<version>_<apkarch>.apk`、`SHA256SUMS.<apkarch>`
- 共通：`luci-app-net-merge-<version>.apk`、`luci-i18n-net-merge-ja-<version>.apk`、`net-merge-public.pem`、`install.sh`
- **A53 が含まれる場合のみ**、旧版の更新画面用に同じ本体の `net-merge-<version>.apk` と `SHA256SUMS`

各マニフェストは順に LuCI、翻訳、その CPU の本体、公開鍵の SHA-256 を含む。未ビルドの CPU 向けファイルを加えない。出力済みディレクトリや既存リリースの資材も上書きしない。

## 3. 公開前の確認

```sh
python3 openwrt/lab/release_gate.py /path/to/baseline /path/to/new-release-dir \
  --arch aarch64_cortex-a53 --apk "$APK" \
  --baseline-key /path/to/old-public.pem --candidate-key /path/to/net-merge-public.pem
```

同一 ABI の前回版と今回版を比較し、3 APK を展開したファイルサイズの差が ±2,000,000 bytes を超えたら失敗とする。初めて配布する CPU は、必要なら `--baseline-arch aarch64_cortex-a53` で以前の A53 版と比較できる（異なる CPU 間の参考値として明記）。テスト鍵での検証は `release_gate.py` で行い、本番の配布ディレクトリには含めない。

- [ ] 対象 CPU ごとに空き容量・依存関係・初回 `--check` と導入を確認。
- [ ] 代表機で LuCI からの更新、設定の保持、再起動後の起動を確認。旧 A53 版からの移行も試す。
- [ ] 全資材を同一の正式リリースに添付。配布する CPU、対応する OpenWrt 系列、実機確認済みと未検証を区別してリリースノートに記載。

# TVT Clip Studio

64bit版 TVTest 向けの **TS リングバッファプラグイン (`TVTClipStudio.tvtp`)** と、**Pure Go 製 高画質キャプチャ・アニメーション GIF・パノラマ結合・ローカル AI タグ付け・DuckDB 検索ライブラリサーバー (`tvtclipstudio.exe`)** を統合したマルチメディアワークベンチです。

---

## 主な特徴

- **TS リングバッファプラグイン (`src/plugin/TVTClipStudio.cpp`)**
  - 視聴中の TS ストリームをオンデマンド確保のチャンク構造でバッファリングし、`TVTClipStudio.ini`（`RingBufferMB` / `MaxRewindMinutes`）で設定した容量・時間上限まで遡って切り出しできます。
  - TVTest 上から `[V]` 瞬撮、`[B]` 連写ピッカー、`[X]` / `Shift+X`（全バッファ）Studio 起動、`Ctrl+X` クイック動画、`[Z]` 区間マーク、`[F8]` / `[F9]` 自動連続キャプチャを実行できます。
- **高画質静止画・タイムラインズーム・音声同期再生**
  - `bwdif` / `bwdif60` / `ivtc24` / `estdif` / `estdif60` I/P 解除に加え、Vulkan Real-ESRGAN アップスケール (`anime_ai` / `live_ai`) に対応しています。
  - フィルムストリップ + 音声波形オーバーレイ、`全体` / `±1分` / `±10秒` タイムラインズーム、複数区間連結 (`+ 区間追加`) を備えています。
- **アニメーション GIF / WebP / APNG 書き出し**
  - `gifski` / `FFmpeg PaletteGen` / `WebP` / `APNG` 書き出し、再生速度変更、往復ループ、`CF_HDROP` クリップボードコピーに対応しています。
  - 標準 GIF89a 互換モード時は解像度・フレーム数・総ピクセル数・ファイル容量を上限内へ自動調整し、一部ビューワーで読み込み失敗原因となりやすい非標準拡張ブロックを抑止した標準 GIF89a を出力します。
- **ICE 風 スクロールシーン自動検知＆パノラマ結合 (`src/server/stitch.go`)**
  - Pure Go の 2D FFT 位相限定相関でカメラパン・スクロールカットを自動検知し、フェザー合成・局ロゴ軽減・自動トリミング付きの 1 枚絵パノラマとして保存できます。
- **ローカル AI (VLM) 自動メタデータ解析＆埋め込み (`src/server/local_ai.go`, `metadata.go`)**
  - `llama-server` (CUDA / Vulkan) または OpenAI 互換 API をオンデマンドで呼び出し（待機時は `LocalAIIdleSec` 後に自動停止して VRAM を解放）、日本語キャプション・タグ・画面内文字 (OCR)・カット種別を PNG (`iTXt` / `eXIf`) / JPEG (EXIF / SubIFD / XMP / IPTC) / WebP / GIF へ書き込みます。
- **DuckDB 検索ライブラリ (`🔎 ライブラリ`) & ARIB 字幕セリフ抽出 (`src/server/catalog_duckdb.go`, `subtitle.go`)**
  - `Tools\duckdb.exe` を永続パイプワーカー（非同期キュー + バッチトランザクション + 待機時自動クローズ）として動作させ、日付・番組タイトル・話数・ARIB 字幕セリフ (`libaribb24`)・シーン・OCR 文字・タグから高速に検索およびインライン編集できます。

---

## システム構成

```mermaid
flowchart LR
    TVT["TVTest x64 + TVTClipStudio.tvtp"] -->|"TSチャンクダンプ / HTTP POST"| GoSrv["tvtclipstudio.exe (Pure Go)"]
    GoSrv <-->|"SSE / REST API"| WebUI["Studio Web UI (スタジオ / ライブラリ / オプション)"]
    GoSrv -->|"動画・音声・字幕解析"| FF["FFmpeg / FFprobe"]
    GoSrv -->|"高品質GIF / AI超解像"| OptTools["gifski / Real-ESRGAN Vulkan"]
    GoSrv <-->|"オンデマンド起動・VRAM解放"| VLM["llama-server + VLM GGUF"]
    GoSrv <-->|"Base64 Pipe / 非同期バッチ"| DuckDB["DuckDB CLI (catalog.duckdb)"]
```

---

## クイックスタート

### 方法 A: かんたんインストーラーを使う（推奨）

1. 本リポジトリまたは GitHub Releases のビルド済み ZIP を取得・展開し、ルート直下の **`Setup_TVTClipStudio.bat`** をダブルクリックします。
2. 対話ウィザードに従って **64bit 版 `TVTest.exe` のフォルダ** を指定します。
   - Releases ZIP に同梱されたビルド済みバイナリ（`dist\`）をそのまま配置できるほか、ソースからのビルド環境では Go (`tvtclipstudio.exe`) と MinGW-w64 (`TVTClipStudio.tvtp`) を対象フォルダへ直接ビルド配置します。
   - `FFmpeg` / `DuckDB` / `gifski` / `Real-ESRGAN`（および任意で `llama-server` + VLM モデル）を `Tools\` 配下へポータブル配置できます。
   - 希望に応じて `TVTest.ini` の自動バックアップを作成したうえでプラグイン登録とショートカットキーを追記できます。

CLI から非対話で一括導入・更新する例（`<TVTestフォルダ>` は 64bit 版 TVTest の配置先に置き換えてください）:

```powershell
.\scripts\install.ps1 -TargetDir "<TVTestフォルダ>" -NonInteractive -InstallTools "recommended" -ConfigureTVTestIni -Verify
```

アンインストールは **`Uninstall_TVTClipStudio.bat`** を実行します（出力済みメディア `Output\`・検索 DB `Data\`・設定 `Plugins\TVTClipStudio.ini` は保護されます）。

詳しくは [導入・ビルドガイド (docs/SETUP.md)](docs/SETUP.md) を参照してください。

---

## ディレクトリ構成

```text
.
├── TVTClipStudio.ini.example         # 設定テンプレート (導入先は Plugins\TVTClipStudio.ini)
├── Setup_TVTClipStudio.bat           # 対話式/CLI インストーラー起動バッチ
├── Uninstall_TVTClipStudio.bat       # 安全なアンインストーラー起動バッチ
├── docs/                             # 詳細ドキュメント群
├── scripts/
│   ├── install.ps1                   # ビルド・外部ツール導入・TVTest.ini 設定本体
│   ├── Launch_ClipStudio_Only.bat    # Studio のみスタンドアロン起動する補助バッチ
│   └── Stop_ClipStudio_Server.bat    # 稼働中の tvtclipstudio.exe を安全停止する補助バッチ
└── src/
    ├── plugin/
    │   ├── TVTClipStudio.cpp         # TVTest 64bit プラグイン C++20 ソース
    │   ├── TVTestPlugin.h            # TVTest プラグイン SDK ヘッダ (公式 CC0 / 無改変)
    │   ├── TVTClipStudio_test.cpp    # プラグイン C++20 単体・並行テスト
    │   ├── build_plugin.bat          # プラグイン手動ビルドスクリプト (出力先: dist\)
    │   └── test_plugin.bat           # プラグインテスト実行スクリプト
    └── server/
        ├── *.go / *_test.go / go.mod # Pure Go (CGO_ENABLED=0) バックエンド＆テスト一式
        ├── build_server.bat          # サーバー手動ビルドスクリプト (出力先: dist\)
        └── static/                   # Web UI (ビルド時に tvtclipstudio.exe へ埋め込み)
```

---

## ドキュメント一覧

| ドキュメント | 内容 |
| --- | --- |
| [docs/SETUP.md](docs/SETUP.md) | 動作要件、自動インストーラー、手動ビルド、外部ツール配置、ショートカット登録 |
| [docs/USAGE.md](docs/USAGE.md) | スタジオ編集操作、ショートカット一覧、パノラマ結合、アニメーション GIF、AI タグ付け、DuckDB 検索、トラブルシューティング |
| [docs/CONFIGURATION.md](docs/CONFIGURATION.md) | `TVTClipStudio.ini` 全 36 キー詳細、フォルダ整理テンプレート、画質プリセット、ローカル AI 設定 |
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | リングバッファ、2D FFT パノラマ、標準 GIF89a 出力、オンデマンド VLM / DuckDB 設計詳細 |
| [docs/API.md](docs/API.md) | CLI フラグ、HTTP REST API 全 48 ルート、SSE イベント仕様 |

---

## フォルダ整理ルール例 (`FolderStructure=program_episode`)

- 番組情報の例: `サンプルドラマ #01「はじまり」[字]`
- 保存先の例: `Output\Capture\サンプルドラマ\第01話_はじまり\20261202_000000_000.png`
- Web UI 上部の **「⚙ オプション」** または `Plugins\TVTClipStudio.ini` から `program_episode` / `program` / `date_program` / `flat` / `custom` を切り替えられます。

---

## 利用上の注意（著作権・私的使用について）

> [!IMPORTANT]
> 本ツールで取得・保存した画像（静止画 / アニメーション GIF）および動画は、著作権法で認められた **「私的使用のための複製」の範囲内** でのみお楽しみください。SNS・動画共有サイト・掲示板などインターネット上へのアップロードや第三者への配布は著作権侵害（違法行為）となる可能性がありますので、絶対に行わないでください。

---

## 配布ポリシーについて

著作権・ライセンス・ファイルサイズの都合上、コンパイル済みバイナリ (`*.exe` / `*.tvtp`)、外部 CLI ツール (`Tools/`)、AI モデル (`*.gguf`)、設定 (`Plugins/TVTClipStudio.ini`) は本リポジトリに含まれていません。インストーラーまたは手動手順により各自の環境へ配置してください。

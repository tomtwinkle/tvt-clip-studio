# 導入・ビルドガイド

TVT Clip Studio を **64bit 版 TVTest** 環境へ導入・ビルド・更新・アンインストールする手順です。

---

## 1. 動作要件

| 項目 | 要件 / 備考 |
| --- | --- |
| **OS** | Windows 10 / 11 (64bit / amd64) |
| **ホストアプリ** | **64bit 版 TVTest**（32bit 版 `TVTest.exe` では `TVTClipStudio.tvtp` を読み込めません） |
| **必須外部ツール** | `ffmpeg.exe` / `ffprobe.exe`（`libaribb24` 対応 GPL ビルド推奨。動画/静止画/音声/字幕抽出に使用） |
| **推奨外部ツール** | `Tools\duckdb.exe` (v2.x)、`Tools\gifski.exe`、`Tools\realesrgan-ncnn-vulkan\` |
| **ローカル AI 用（任意）** | `Tools\llama-server.exe`（CUDA または Vulkan）＋ `Tools\models\vlm\` 配下の VLM GGUF + `mmproj` |
| **ソースビルド時** | Go `1.24+`（`go.mod` 指定 `go 1.27.4`、`CGO_ENABLED=0`）、MinGW-w64 `g++` (x86_64 C++20 静的リンク) |

> [!NOTE]
> `Setup_TVTClipStudio.bat` / `scripts/install.ps1` を使用する場合、リポジトリ作業ツリー自体は汚さず、ビルド成果物を指定した TVTest フォルダへ直接出力できます。

---

## 2. 方法 A: かんたんインストーラー（推奨）

### 2.1 対話ウィザードで導入する

1. GitHub Releases のビルド済み ZIP を展開したフォルダ、または本リポジトリ直下の **`Setup_TVTClipStudio.bat`** をダブルクリックします（Release ZIP の場合は `dist\` 内のビルド済みバイナリがそのまま配置されるため、開発用コンパイラは不要です）。
2. 64bit 版 `TVTest.exe` が入っているフォルダを指定します（`B` を入力するとフォルダ選択ダイアログが開きます）。
   - `TVTest.exe` が 32bit (x86) の場合は安全のためエラーで停止します。
   - 対象の `TVTest.exe` が起動中、または `tvtclipstudio.exe` が稼働中の場合は上書きロックを防ぐため安全停止を促します。
3. `Tools\` に導入する外部ツールを選択します。
   - **推奨セット**: `ffmpeg`（`PATH` と `Tools\` の両方に無い場合のみ）・`duckdb.exe`・`gifski.exe`・`realesrgan-ncnn-vulkan`
   - **すべて**: 推奨セット ＋ `llama-server.exe`（NVIDIA GPU 検出時は CUDA 12.4、それ以外は Vulkan）＋ `Qwen3VL-4B-Instruct-Q4_K_M.gguf` / `mmproj-Qwen3VL-4B-Instruct-Q8_0.gguf`（合計約 2.8 GB）
   - **個別指定** または **スキップ**
4. 対象フォルダに `TVTest.ini` が存在する場合、自動バックアップ（`TVTest.ini.bak_YYYYMMDD_HHMMSS`）を作成したうえで `[Plugin]` 登録と推奨ショートカットを追加するか確認します（既存のキー割り当てと衝突するキーは上書きせずスキップします）。

### 2.2 コマンドライン (`scripts/install.ps1`) からの実行例

`Setup_TVTClipStudio.bat` に引数を渡すか、PowerShell から `scripts\install.ps1` を直接呼び出せます（`<TVTestフォルダ>` は 64bit 版 TVTest の配置先に置き換えてください）。

```powershell
# 推奨ツール一式 + TVTest.ini 自動登録 + 起動ヘルスチェックまで一括実行
.\scripts\install.ps1 -TargetDir "<TVTestフォルダ>" -NonInteractive -InstallTools "recommended" -ConfigureTVTestIni -Verify

# ローカル AI (llama-server + Qwen3-VL-4B) まで含めてフル導入
.\scripts\install.ps1 -TargetDir "<TVTestフォルダ>" -NonInteractive -InstallTools "all" -ConfigureTVTestIni -Verify

# 既存環境をソース変更後に再ビルド＆上書き更新（設定 INI・既存 Tools\ は保持）
.\scripts\install.ps1 -TargetDir "<TVTestフォルダ>" -NonInteractive -ForceRebuild -Verify

# ファイル変更なしで配置状態のみ診断
.\scripts\install.ps1 -TargetDir "<TVTestフォルダ>" -CheckOnly
```

### 2.3 インストーラー主要オプション一覧

| パラメータ | 説明 |
| --- | --- |
| `-TargetDir <Dir>` | 導入先の 64bit 版 TVTest フォルダパス |
| `-NonInteractive` | 対話確認を省略して実行（`-TargetDir` 必須） |
| `-InstallTools <Spec>` | `none` / `recommended` / `all`、または `ffmpeg,duckdb,gifski,esrgan,llama,vlm` のカンマ区切り指定 |
| `-LlamaBackend <Mode>` | `auto`（既定: NVIDIA GPU 検出時は `cuda`、それ以外は `vulkan`） / `cuda` / `vulkan` |
| `-FetchSDK` | `src\plugin\TVTestPlugin.h` が無い環境向けフォールバック（公式 `DBCTRADO/TVTest` から取得） |
| `-ConfigureTVTestIni` | `TVTest.ini` を元エンコーディングのままバックアップ付きで更新し、プラグインと非衝突ショートカットを登録 |
| `-ForceRebuild` | ビルド済みバイナリがローカルにあってもソースから再ビルド |
| `-SkipBuild` | ソースビルドを行わず既存の `dist\tvtclipstudio.exe` と `dist\TVTClipStudio.tvtp` のみ配置 |
| `-Verify` | 配置後に `tvtclipstudio.exe --standalone --port 48115` で `/api/health` と `/api/shutdown` を疎通検証 |
| `-CheckOnly` | ファイル変更を行わず配置済みコンポーネントと外部ツールの有無を診断（終了コード 0/1） |
| `-Uninstall` | プラグイン本体・サーバー・Web UI・起動バッチ・`TVTest.ini` 登録を安全に削除 |
| `-PurgeUserData` | `-Uninstall` 併用時のみ `Plugins\TVTClipStudio.ini` も削除（`Output\` と `Data\` は自動削除しません） |

---

## 3. 方法 B: 手動ビルド＆配置

### 3.1 開発ツールの準備

```powershell
# 例: winget を使う場合
winget install GoLang.Go
winget install BrechtSanders.WinLibs.POSIX.UCRT
```

### 3.2 Go サーバー (`tvtclipstudio.exe`) のビルド

外部 Go パッケージ依存はゼロ（標準ライブラリのみ・`CGO_ENABLED=0`）です。

```bat
cd src\server
build_server.bat
```

成功すると `dist\tvtclipstudio.exe` が生成されます。`src\server\static\` の Web UI はビルド時に `tvtclipstudio.exe` へ内蔵 (`//go:embed`) されるため、TVTest フォルダ側には `Studio\tvtclipstudio.exe` のみを配置してください。

### 3.3 TVTest プラグイン (`TVTClipStudio.tvtp`) のビルド

公式 CC0 ヘッダ (`src\plugin\TVTestPlugin.h`) を同梱しているため、64bit MinGW-w64 `g++` があればそのままビルドできます。

```bat
cd src\plugin
build_plugin.bat
```

成功すると `dist\TVTClipStudio.tvtp` が生成されます。TVTest フォルダ側の `Plugins\TVTClipStudio.tvtp` へ配置してください。

### 3.4 設定テンプレートとランチャーのコピーと配置

リポジトリ直下の `TVTClipStudio.ini.example` を TVTest フォルダ側の `Plugins\TVTClipStudio.ini` としてコピーし、必要に応じて出力先等を調整してください。通常運用では `TVTest.exe` を起動するだけでプラグインがサーバーを自動起動・終了します（TVTest 無しで単体利用したい場合は `scripts\Launch_ClipStudio_Only.bat` / `Stop_ClipStudio_Server.bat` を TVTest フォルダ直下へ配置してください）。

### 3.5 自動テストの実行

**Go サーバー単体テスト (`src\server\`)**:

```powershell
cd src\server
$env:GOOS = "windows"; $env:GOARCH = "amd64"; $env:CGO_ENABLED = "0"
go test -v -cover ./...
go vet ./...
```

**TVTest プラグイン C++20 単体・並行テスト (`src\plugin\`)**:

```bat
cd src\plugin
test_plugin.bat
```

---

## 4. 外部ツールの配置レイアウト (`Tools\`)

`tvtclipstudio.exe` は起動時に自身のベースディレクトリ配下の `Tools\` をプロセス内 `PATH` の先頭へ自動追加するため、システム環境変数を汚さずポータブル運用できます。

| 配置パス | 対応機能 | 備考 |
| --- | --- | --- |
| `Tools\ffmpeg.exe` / `ffprobe.exe` | **全機能（必須）** | システム `PATH` に既に存在する場合でも `Tools\` が優先されます。ARIB 字幕抽出には `libaribb24` 対応版が必要 |
| `Tools\duckdb.exe` | `🔎 ライブラリ` 検索・メタデータ DB | DuckDB CLI v2.x Windows amd64 |
| `Tools\gifski.exe` | 高画質アニメーション GIF 出力・再圧縮 | 未配置時は `ffmpeg_palette` エンコーダーのみ使用可能 |
| `Tools\realesrgan-ncnn-vulkan\realesrgan-ncnn-vulkan.exe` + `models\` | `anime_ai` / `live_ai` 静止画アップスケール | Vulkan 対応 GPU が必要 |
| `Tools\llama-server.exe` (+ `*.dll`) | ローカル AI 画像分析・タグ付け・OCR | CUDA 12.4 版または Vulkan 版 (`llama.cpp`) |
| `Tools\models\vlm\*.gguf` | ローカル AI VLM モデル & `mmproj` | 既定は `Qwen3VL-4B-Instruct-Q4_K_M.gguf` + `mmproj-Qwen3VL-4B-Instruct-Q8_0.gguf` |

---

## 5. TVTest プラグインコマンドと推奨ショートカット

TVTest の **「設定」→「プラグイン」** で `TVTClipStudio.tvtp` にチェックを入れ、**「設定」→「キー割り当て」** から以下のコマンドに好みのキーを割り当てます（インストーラーの `TVTest.ini` 自動登録を有効にすると、競合しない範囲で下記推奨キーが登録されます）。

| コマンド ID (`TVTClipStudio.tvtp:<ID>`) | 日本語メニュー名 | 推奨キー | 動作 |
| --- | --- | --- | --- |
| `InstantCapture` | 即座に画像保存 | `V` | 直近 `InstantCaptureSeconds` 秒（2〜3枚同時保存時は `SubtitleCaptureSeconds` 秒）の最良フレームを無劣化 PNG 保存 (クリップボード非保存) |
| `OpenStudio` | TVT Clip Studio を開く (設定秒数) | `X` | 直近 `DefaultDumpSeconds` 秒の TS をダンプし Studio UI を開く |
| `OpenStudioFull` | TVT Clip Studio を開く (全バッファ) | `Shift+X` | `RingBufferMB` / `MaxRewindMinutes` の範囲で保持中のリングバッファ全体を Studio UI で開く |
| `QuickClip` | クイック動画切り出し (NVENC) | `Ctrl+X` | 直近 `QuickClipSeconds` 秒を MP4 で即保存 |
| `BurstCapture` | ベストフレーム連続ピッカーを開く | `B` | 直近 `BurstCaptureSeconds` 秒を 60fps 展開してフレームピッカーを開く |
| `ToggleMark` | リアルタイム区間マーク開始/終了 | `Z` | 1 回目で IN 点、2 回目で OUT 点を確定してその区間の TS を Studio へ送信 |
| `ToggleAutoCapture` | 自動連続キャプチャ ON/OFF (定期) | `F8` | `AutoCaptureIntervalMs` 間隔で自動連続キャプチャ（重複/暗転スキップ対応） |
| `ToggleAutoCaptureScene` | 自動連続キャプチャ ON/OFF (シーン変化) | `F9` | シーン変化しきい値を超えた場面のみ自動連続キャプチャ |

---

## 6. 通常起動と単体起動・停止補助バッチ

通常運用ではそのまま **`TVTest.exe` を起動するだけ** で、`TVTClipStudio.tvtp` (`AutoStartServer=1` 既定) が `Studio\tvtclipstudio.exe` を自動起動・自動終了します。以下は TVTest 無しで単体利用したい場合向けの補助バッチです。

| バッチファイル | 用途 |
| --- | --- |
| `Launch_ClipStudio_Only.bat` | TVTest を起動せず Studio サーバー (`--standalone --port 48099 --open`) のみを起動（録画済み TS/MP4 の編集や `🔎 ライブラリ` 閲覧向け） |
| `Stop_ClipStudio_Server.bat` | ポート `48099`〜`48114` で単体稼働中の `tvtclipstudio.exe` へ `/api/shutdown` を送信して安全停止 |

---

## 7. アンインストール

**`Uninstall_TVTClipStudio.bat`** を実行するか、以下の CLI を実行します。

```powershell
.\scripts\install.ps1 -TargetDir "<TVTestフォルダ>" -Uninstall -NonInteractive
```

- 削除されるもの: `Plugins\TVTClipStudio.tvtp`、`Studio\tvtclipstudio.exe`、補助バッチ、`TVTest.ini` 内の `TVTClipStudio` 登録（バックアップ作成後）。旧バージョンの `Studio\static\` が残っている場合も自動で掃除されます。
- 保護されて残るもの: `Output\`、`Data\catalog.duckdb`、`Tools\`、`Plugins\TVTClipStudio.ini`（`-PurgeUserData` 指定時のみ INI を削除）。

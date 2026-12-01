# 設定リファレンス (`Plugins\TVTClipStudio.ini`)

`Plugins\TVTClipStudio.ini`（テンプレート: リポジトリ直下の `TVTClipStudio.ini.example`）の `[Settings]` セクションでプラグインとサーバーの動作を設定します。
Web UI 上部の **「⚙ オプション」** からも出力設定・フォルダルール・ローカル AI・自動キャプチャ設定の多くを編集・保存できます。

---

## 1. 全 36 キー一覧

### 1.1 リングバッファ・取得時間

| キー | 既定値 | 有効範囲 / 値 | 反映タイミング | 説明 |
| --- | --- | --- | --- | --- |
| `RingBufferMB` | `6144` | `64`〜`8192` (MB) | コマンド実行時に動的反映 | TS リングバッファの最大 RAM 上限（チャンク単位で必要時に確保） |
| `MaxRewindMinutes` | `30` | `1`〜`30` (分) | コマンド実行時に動的反映 | リングバッファで遡れる最大時間。容量上限と時間上限の小さい方でトリム |
| `DefaultDumpSeconds` | `300` | `5`〜`1800` (秒) | コマンド実行時に動的反映 | `OpenStudio` コマンドでダンプする直近秒数 |
| `QuickClipSeconds` | `30` | `3`〜`1800` (秒) | コマンド実行時に動的反映 | `QuickClip` コマンドで切り出す直近秒数 |
| `InstantCaptureSeconds` | `2` | `1`〜`30` (秒) | コマンド実行時に動的反映 | `InstantCapture` コマンドで解析する直近秒数 |
| `BurstCaptureSeconds` | `3` | `1`〜`30` (秒) | コマンド実行時に動的反映 | `BurstCapture` コマンドで 60fps 展開する直近秒数 |
| `CaptureDelayMs` | `300` | `0` 以上の整数 (ms) | オプション保存時即時 | キャプチャ処理のタイミング調整用ディレイ値 |

### 1.2 サーバー・一時ファイル

| キー | 既定値 | 有効範囲 / 値 | 反映タイミング | 説明 |
| --- | --- | --- | --- | --- |
| `ServerPort` | `48099` | `1024`〜`65535` | TVTest 再起動後 | Go サーバーが待ち受けるローカルホスト TCP ポート基準値 |
| `AutoStartServer` | `1` | `0` / `1` | TVTest 再起動後 | `1` の場合、未起動なら `Studio\tvtclipstudio.exe` を自動起動 |
| `TempDir` | `..\Temp` | 相対パスまたは絶対パス | サーバー / TVTest 再起動後 | セッション TS・ログ・作業一時ディレクトリ（相対パスは `Plugins\` 基準） |
| `MaxTempFiles` | `10` | `2`〜`100` | コマンド実行時に動的反映 | `Temp\Sessions\` 等で未保護のまま保持する一時ファイルの最大数 |

### 1.3 出力先・ファイル整理・検索メタデータ

| キー | 既定値 | 有効範囲 / 値 | 反映タイミング | 説明 |
| --- | --- | --- | --- | --- |
| `StillOutputDir` | `..\Output\Capture` | 相対パスまたは絶対パス | オプション保存時即時 | 静止画およびパノラマ画像の保存ルート |
| `GifOutputDir` | `..\Output\GIF` | 相対パスまたは絶対パス | オプション保存時即時 | GIF / WebP / APNG アニメーションの保存ルート |
| `ClipOutputDir` | `..\Output\Clips` | 相対パスまたは絶対パス | オプション保存時即時 | 切り出し MP4 動画の保存ルート |
| `CatalogDBPath` | `..\Data\catalog.duckdb` | 相対パスまたは絶対パス | サーバー再起動後 | DuckDB カタログデータベースファイルの保存先（相対パスは `Plugins\` 基準） |
| `StillCopyClipboard` | `1` | `0` / `1` | オプション保存時即時 | 静止画保存・瞬撮時に Windows クリップボードへ自動コピーするか |
| `OrganizeByProgram` | `1` | `0` / `1` | オプション保存時即時 | `FolderStructure` 未指定時の後方互換フラグ (`1`=`program_episode`, `0`=`flat`) |
| `FolderStructure` | `program_episode` | `program_episode` / `program` / `date_program` / `flat` / `custom` | オプション保存時即時 | 出力サブフォルダ・ファイル名構成モード |
| `CustomSubdirTemplate` | `{program}\{episode}` | テンプレート文字列 | オプション保存時即時 | `FolderStructure=custom` 時のサブフォルダ構成テンプレート |
| `CustomFilenameTemplate` | `{date}_{time}_{ms}` | テンプレート文字列 | オプション保存時即時 | `FolderStructure=custom` 時のファイル名（拡張子なし）テンプレート |
| `EmbedSearchMetadata` | `1` | `0` / `1` | オプション保存時即時 | EXIF / XMP / IPTC / PNG `iTXt` / GIF Comment 等の検索メタデータを埋め込むか |
| `IncludeSceneInFilename` | `0` | `0` / `1` | オプション保存時即時 | `1` の場合、シーン分類タグ等をファイル名タグへ付加 |

### 1.4 ローカル AI メタデータ解析

| キー | 既定値 | 有効範囲 / 値 | 反映タイミング | 説明 |
| --- | --- | --- | --- | --- |
| `AutoLocalAIMetadata` | `1` | `0` / `1` | オプション保存時即時 | 静止画保存・パノラマ結合時にバックグラウンドで AI 解析・タグ追記を自動実行するか |
| `LocalAIMode` | `llama_server` | `llama_server` / `openai_api` / `off` | オプション保存時即時 | ローカル VLM の動作方式 |
| `LocalAIEndpoint` | `(空)` | HTTP URL | オプション保存時即時 | `LocalAIMode=openai_api` 時のみ必須（例: `http://127.0.0.1:8080` または `/v1/chat/completions`） |
| `LocalAIModel` | `Qwen3VL-4B-Instruct-Q4_K_M.gguf` | GGUF ファイル名または API モデル ID | オプション保存時即時 | `llama_server` では `Tools\models\vlm\` 内の優先モデル名、`openai_api` ではモデル識別子 |
| `LocalAIIdleSec` | `180` | `30`〜`1800` (秒) | サーバー実行時参照 | 無通信が指定秒数続くと自動起動した `llama-server` を終了し VRAM を解放 |

### 1.5 画質プリセット・自動連続キャプチャ

| キー | 既定値 | 有効範囲 / 値 | 反映タイミング | 説明 |
| --- | --- | --- | --- | --- |
| `CapturePreset` | `anime_ai` | `anime_ai` / `live_ai` / `fast_deblock` / `sharp_deblock` / `pure` | オプション保存時即時 | スタジオ静止画保存および瞬撮の既定プリセット |
| `AutoCapturePreset` | `anime_ai` | 同上 | オプション保存時即時 | `[F8]` / `[F9]` 自動連続キャプチャ時の画質プリセット |
| `AutoCaptureIntervalMs` | `2000` | `500`〜`60000` (ms) | コマンド開始時に反映 | `[F8]` 定期自動キャプチャの取得間隔 |
| `AutoCaptureMode` | `interval` | `interval` / `scene` | 起動設定 | 既定の自動キャプチャモード（コマンド側では `[F8]`=`interval`、`[F9]`=`scene` を明示切替） |
| `AutoCaptureSkipDuplicate` | `1` | `0` / `1` | 自動キャプチャ実行時 | 連続する類似フレームの重複保存をスキップするか |
| `AutoCaptureSkipBlack` | `1` | `0` / `1` | 自動キャプチャ実行時 | 真っ暗な場面（暗転・CM 切り替わり等）の保存をスキップするか |
| `AutoCaptureDuplicateThreshold` | `3.5` | 浮動小数点数 | 自動キャプチャ実行時 | フレーム平均絶対差分 (MAD) がこの値未満なら重複とみなしてスキップ |
| `AutoCaptureSceneThreshold` | `12.0` | 浮動小数点数 | 自動キャプチャ実行時 | シーン変化モード時、MAD がこの値以上変化したフレームのみ保存 |
| `AutoCaptureStopOnChannelChange` | `0` | `0` / `1` | TVTest プラグイン側判定 | `1` の場合、TVTest でチャンネルまたは番組が切り替わったら自動キャプチャを自動停止 |

---

## 2. フォルダ整理ルール (`FolderStructure`) とテンプレート変数

例として番組イベント名が `サンプルドラマ #01「はじまり」[字]`、保存先ルートが `Output\Capture` の場合を示します。

| `FolderStructure` | 出力パスの構成例 |
| --- | --- |
| `program_episode`（既定） | `Output\Capture\サンプルドラマ\第01話_はじまり\20261202_000000_000.png` |
| `program` | `Output\Capture\サンプルドラマ\20261202_000000_000_第01話_はじまり.png` |
| `date_program` | `Output\Capture\2026-12-02\サンプルドラマ\20261202_000000_000_第01話_はじまり.png` |
| `flat` | `Output\Capture\20261202_000000_000_<チャンネル>_<番組名>.png` |
| `custom` | `CustomSubdirTemplate` と `CustomFilenameTemplate` を展開したパス |

### `custom` モードで使用できる全 13 変数

| 変数 | 展開内容 |
| --- | --- |
| `{date}` | 年月日 (`YYYYMMDD`) |
| `{date_dash}` | 年月日ハイフン区切り (`YYYY-MM-DD`) |
| `{year}` | 年 4 桁 (`YYYY`) |
| `{month}` | 月 2 桁 (`MM`) |
| `{day}` | 日 2 桁 (`DD`) |
| `{time}` | 時分秒 (`HHMMSS`) |
| `{ms}` | ミリ秒 3 桁 (`000`〜`999`) |
| `{program}` | 正規化・サニタイズ済みの番組タイトル |
| `{episode}` | 正規化・サニタイズ済みの話数・サブタイトル（例: `第01話_はじまり`） |
| `{channel}` | サニタイズ済みの局・チャンネル名 |
| `{event}` | サニタイズ済みの元イベント名 |
| `{tag}` | ファイル種別やシーン付加タグ（省略時は空） |
| `{scene}` | シーン分類名 |

> [!TIP]
> 既存の番組名フォルダで `全角/半角` や軽微な表記ゆれにより複数フォルダに分裂した場合は、オプション画面の **「既存フォルダを正規化・統合」**（`/api/normalize_folders`）で表記統合できます。

---

## 3. 画質プリセット & I/P 解除モード

### 画質プリセット (`CapturePreset` / `AutoCapturePreset`)

| プリセット名 | 処理内容 |
| --- | --- |
| `anime_ai` | 弱 deblock + atadenoise 後に `realesrgan-ncnn-vulkan` (`realesr-animevideov3-x2`, 2x) で AI 超解像し、Lanczos で表示解像度へ高精度リサイズ |
| `live_ai` | 弱 deblock + atadenoise 後に `realesrgan-ncnn-vulkan` (`realesrgan-x4plus`, 4x, `-t 512`) で実写向け AI 超解像しリサイズ |
| `fast_deblock` | 強 deblock + atadenoise + BT.709 フルレンジ変換 + Lanczos リサイズ（Vulkan AI 不使用で高速） |
| `sharp_deblock` | `fast_deblock` の処理に加え、最後に `cas=strength=0.30` 鮮鋭化を適用 |
| `pure` | I/P 解除と BT.709 フルレンジ Lanczos スケーリングのみ（デブロッキング・AI 加工なし） |

※ `anime_ai` / `live_ai` 選択時でも `Tools\realesrgan-ncnn-vulkan\realesrgan-ncnn-vulkan.exe` が未配置の場合は自動的に非 AI チェーンへフォールバックします。

### I/P 解除 (`deint`) モード

- `bwdif` (`bwdif=mode=send_frame:parity=auto:deint=all`)
- `bwdif60` (`bwdif=mode=send_field:parity=auto:deint=all`)
- `ivtc24` (`fieldmatch=order=auto:combmatch=full` — アニメ等のテレシネ 24fps 素材向け)
- `estdif` (`estdif=mode=frame:parity=auto:deint=all`)
- `estdif60` (`estdif=mode=field:parity=auto:deint=all`)
- `none`（プログレッシブ素材等、I/P 解除なし）

---

## 4. ローカル AI (`LocalAIMode`) の設定ガイド

- **`llama_server`（既定・推奨）**:
  - `Tools\llama-server.exe` と `Tools\models\vlm\` 内の GGUF モデル＋対応 `mmproj`（Q8_0 優先・自動選択）を利用します。
  - 常駐させず解析リクエスト時のみ起動し、`LocalAIIdleSec` 秒無通信で自動停止して VRAM を解放します。
- **`openai_api`**:
  - LM Studio・Ollama・別ホスト上の OpenAI Vision 互換 `/v1/chat/completions` API へ接続したい場合に使用します。
  - `LocalAIEndpoint` にベース URL（例: `http://127.0.0.1:1234`）または完全なチャット完了 URL を設定してください。
- **`off`**:
  - ローカル AI 解析および自動起動を完全に無効化します。

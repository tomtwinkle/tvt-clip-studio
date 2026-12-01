# CLI フラグ・HTTP API・SSE リファレンス

`Studio\tvtclipstudio.exe` の起動引数、HTTP REST API 全 48 ルート、および Server-Sent Events (SSE) 仕様のリファレンスです。

---

## 1. CLI フラグ一覧 (`Studio\tvtclipstudio.exe`)

| フラグ | 型 / 既定値 | 説明 |
| --- | --- | --- |
| `--port` | `int` (`0`) | 待ち受け HTTP ポート番号（省略または `0` 時は INI の `ServerPort` を使用） |
| `--instance` | `int` (`1`) | `--open` 指定時に最初に開くインスタンス番号 |
| `--parent-pid` | `int` (`0`) | レガシー親プロセス監視用 PID |
| `--open` | `bool` (`false`) | 起動完了後に Studio Web UI をブラウザで開く |
| `--standalone` | `bool` (`false`) | TVTest クライアント未接続でも自動終了せずサーバーを維持する |
| `--catalog-db` | `string` (`""`) | DuckDB カタログファイルのパス (`CatalogDBPath`) を上書き |
| `--warm-ai` | `bool` (`false`) | 後方互換用の予約フラグ（現在は無視されオンデマンド起動を使用） |

---

## 2. HTTP REST API 一覧（全 48 ルート）

### 2.1 Web UI・ヘルス・ライフサイクル・SSE

| メソッド | パス | 概要 |
| --- | --- | --- |
| `GET` | `/` | Studio Web UI (`index.html`) を配信 |
| `GET` | `/static/` | 静的アセット (`app.js`, `style.css` 等) を配信 |
| `GET` | `/api/health` | 稼働確認（`ok`, `port`, `clients` 等を返却） |
| `GET` | `/api/state` | 指定 `instance` の現在ロード状態・出力設定サマリを取得 |
| `GET` | `/api/events` | SSE ストリーム購読（`?instance=<N>`） |
| `POST` | `/api/clients/register` | TVTest プラグイン等のクライアント登録 |
| `POST` | `/api/clients/unregister` | クライアント登録解除（残 0 かつ非 `--standalone` 時は自動終了対象） |
| `POST` | `/api/shutdown` | 進行中ジョブを整理し、DuckDB・`llama-server` を安全停止して終了 |

### 2.2 メディア読み込み・タイムライン再生・字幕

| メソッド | パス | 概要 |
| --- | --- | --- |
| `POST` | `/api/load` | TS スナップショットまたは動画ファイルをセッションへ読み込み（任意で `focusTimeSec`, `trimIn`, `trimOut`, `mode`） |
| `POST` | `/api/pin_session` | 一時 TS セッションの保護状態 (`pinned`) を切り替え |
| `GET` | `/api/frame` | 指定時刻・デインタレース (`deint`) でプレビュー JPEG/PNG フレームを抽出 |
| `GET` | `/api/filmstrip` | タイムライン背景用の連続サムネイル列を生成 |
| `GET` | `/api/burst_thumbs` | 連写ピッカー用に前後フレームの高密度サムネイル列を生成 |
| `GET` | `/api/waveform` | タイムライン重ね合わせ用の音声振幅波形データを取得 |
| `GET` | `/api/audio` | ブラウザ `<audio>` 同期再生用の変換済み音声ストリームを提供 |
| `GET` | `/api/subtitle_at` | 指定タイムスタンプ周辺の ARIB 字幕セリフを抽出 |

### 2.3 キャプチャ・書き出し（静止画 / パノラマ / GIF / 動画）

| メソッド | パス | 概要 |
| --- | --- | --- |
| `POST` | `/api/instant_capture` | パス指定の TS から最良フレームを無劣化静止画保存（＋クリップボードコピー・AI 自動解析キュー投入） |
| `POST` | `/api/capture_bytes` | Base64 TS バイト列を直接受け取って瞬撮または自動キャプチャ (`interval` / `scene`) を実行 |
| `POST` | `/api/auto_status` | TVTest 側の自動連続キャプチャ状態変化を UI へ通知・ブロードキャスト |
| `POST` | `/api/quick_clip` | 指定 TS 区間を高速 MP4 動画（NVENC 優先）として即保存 |
| `POST` | `/api/export/still` | スタジオ選択フレームを画質プリセット・クロップ・I/P 解除・メタデータ付きで静止画保存（複数前後コマも可） |
| `POST` | `/api/detect_scroll_scenes` | 読み込んだ動画内のスクロール／カメラパン区間候補を自動検知 |
| `POST` | `/api/export/stitch` | 指定区間のフレーム群を 2D FFT 位相限定相関でパノラマ結合して保存 |
| `POST` | `/api/export/gif` | 選択区間（単一または複数連結）から GIF (`gifski` / `ffmpeg_palette`)・WebP・APNG を書き出し（`xCompatible` 対応） |
| `POST` | `/api/compress_gif` | 既存の GIF ファイルを指定容量上限（既定 14.8 MB）以内へ再圧縮 |
| `POST` | `/api/export/clip` | 選択区間（単一または複数連結）を高画質 MP4/MKV 等へ切り出し |
| `GET` | `/api/output_file` | 生成済み出力ファイル（`still` / `gif` / `clip`）のプレビュー配信 |

### 2.4 ローカル AI・OCR

| メソッド | パス | 概要 |
| --- | --- | --- |
| `GET` | `/api/ai/status` | ローカル AI (`LocalAIMode`, `llama-server` 稼働状態、検出モデル・`mmproj` パス、キュー残数) を取得 |
| `POST` | `/api/ai_analyze_frame` | 現在タイムライン上の指定時刻フレームに対してオンデマンド VLM 解析を実行 |
| `POST` | `/api/ocr_frame` | 現在フレームの画面内文字 (OCR) を抽出 |

### 2.5 DuckDB 検索ライブラリ (`🔎 ライブラリ`)

| メソッド | パス | 概要 |
| --- | --- | --- |
| `GET` | `/api/catalog/status` | DuckDB 稼働状態・総件数・メディア種別別カウント・DB ファイルサイズ等を取得 |
| `GET` | `/api/catalog/facets` | 検索フィルタ用の番組一覧・話数一覧・上位タグ一覧を取得 |
| `POST` | `/api/catalog/search` | フリーワード・番組・話数・日付・種別・字幕・シーン・タグ・ソート順・ページングで検索 |
| `GET` | `/api/catalog/item` | 指定 `id` のカタログレコード詳細を取得 |
| `POST` | `/api/catalog/update` | カタログ項目（番組名・話数・字幕・シーン・タグ・メモ・OCR）を更新しファイル側メタデータとも同期 |
| `POST` | `/api/catalog/delete` | 指定 `id` のレコードを DB から除外（`deleteFile` オプション未指定時は実ファイルは保持） |
| `POST` | `/api/catalog/scan` | 出力ルート (`StillOutputDir` / `GifOutputDir` / `ClipOutputDir`) の増分スキャンを非同期開始 |
| `POST` | `/api/catalog/ai_analyze` | 既存カタログアイテムに対してオンデマンドでローカル AI メタデータ解析を実行 |
| `GET` | `/api/catalog/thumb` | カタログカード表示用の縮小サムネイルを取得（キャッシュ・FFmpeg フォールバック対応） |
| `GET` | `/api/catalog/file` | カタログアイテムの実ファイル（画像・GIF・動画プレビュー）を配信 |

### 2.6 設定・OS ヘルパー

| メソッド | パス | 概要 |
| --- | --- | --- |
| `GET` / `POST` | `/api/settings` | `TVTClipStudio.ini` 設定の取得および保存 |
| `POST` | `/api/preview_path` | 現在の番組情報・構造モード・テンプレートでの保存先パス例をリアルタイム試算 |
| `POST` | `/api/normalize_folders` | 既存出力フォルダの表記ゆれを正規化・統合 |
| `POST` | `/api/open_dir` | 指定フォルダを Windows エクスプローラーで開く |
| `POST` | `/api/open_folder` | 指定ファイルの保存先フォルダをエクスプローラーで選択表示する |
| `POST` | `/api/copy_file_clipboard` | 画像（PNG/JPEG/WebP 等）または GIF ファイル (`CF_HDROP`) をクリップボードへコピー |
| `POST` | `/api/browse_file` | Windows ネイティブのファイル選択ダイアログを開き、選択パスを返す |
| `POST` | `/api/browse_folder` | Windows ネイティブのフォルダ選択ダイアログを開き、選択パスを返す |

---

## 3. SSE イベント一覧 (`/api/events`)

フロントエンドは `EventSource("/api/events?instance=<N>")` で JSON メッセージ（`type` フィールド）を受信します。

| `type` | 発生タイミング | 主な用途 |
| --- | --- | --- |
| `loaded` | 新しい TS / 動画の読み込み完了 | プレイヤー・タイムライン・番組情報の更新 |
| `audio_ready` | 音声波形および再生用音声の準備完了 | 波形 Canvas 描画・再生速度同期の有効化 |
| `toast` | 瞬撮・自動キャプチャ完了や通知 | トースト通知表示および結果カードの更新 |
| `auto_status` | 自動連続キャプチャの開始・停止・保存更新 | ヘッダーステータスバッジの即時更新 |
| `ai_metadata_ready` | 非同期ローカル AI 解析・埋め込み完了 | 「AIタグ済」表示更新・ライブラリ一覧の再描画 |
| `catalog_scan_done` | DuckDB フォルダ再スキャン完了 | スキャン件数通知と検索結果・ファセット更新 |
| `catalog_updated` | ライブラリ項目の新規登録・更新 | ライブラリ閲覧中の自動再検索 |

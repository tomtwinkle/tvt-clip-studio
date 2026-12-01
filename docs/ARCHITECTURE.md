# アーキテクチャ設計

TVT Clip Studio は **「TVTest 内の軽量・低メモリ C++20 プラグイン」** と **「非同期処理・ゼロ外部 Go 依存・オンデマンド外部ワーカーで構成される Pure Go バックエンド」** の 2 層構成です。

---

## 1. C++20 TS リングバッファプラグイン (`src/plugin/TVTClipStudio.cpp`)

### 1.1 チャンク式 TS リングバッファ（容量・時間上限管理）
- 188 バイト TS パケット単位のチャンク構造 (`RingChunk` / `std::deque<std::shared_ptr<RingChunk>>`) でオンデマンドにメモリを確保・再利用します。
- 以下の **2 つの設定上限を両方満たすように** 先頭チャンクを自動解放します（既定値・設定範囲は [設定リファレンス](CONFIGURATION.md) を参照）:
  1. 容量上限: `RingBufferMB`
  2. 時間上限: `MaxRewindMinutes`
- `RingSlice`（共有ポインタ配列）によるスナップショット参照を用いるため、ダンプ実行中も TS 受信スレッドの長時間のロック競合を避けられます。

### 1.2 マルチインスタンス＆サーバーライフサイクル管理
- 同一 PC 上で複数 TVTest を同時起動しても競合しないよう、名前付きミューテックス `Local\TVTClipStudio_Slot_N` でインスタンス ID を割り当てます。
- 共有サーバー起動時は `Local\TVTClipStudio_ServerStart` ミューテックスで多重起動を防ぎつつ `/api/clients/register` と `/api/clients/unregister` でクライアント参照カウントを管理します。

---

## 2. Pure Go バックエンド (`src/server/`, `CGO_ENABLED=0`)

- **外部パッケージ依存ゼロ**（標準ライブラリのみ）で、Web UI (`src/server/static/*`) を `//go:embed` で内蔵した単一バイナリ `Studio\tvtclipstudio.exe` をビルドします。
- 起動時に実行ディレクトリからベースディレクトリを解決し、`<baseDir>\Tools` が存在する場合はプロセス内 `PATH` の先頭へ追加します。
- 1 サーバープロセスで複数の `instanceId`（複数 TVTest インスタンスやブラウザタブ）を分離管理し、`/api/events` (SSE) でリアルタイムに状態・トースト・AI 完了・カタログ更新を配信します。

---

## 3. ICE 風 スクロールパノラマ結合 (`src/server/stitch.go`)

1. **スクロールカット自動検知 (`/api/detect_scroll_scenes`)**:
   - 指定間隔でデコードしたフレーム群の移動ベクトルと一貫性を解析し、横・縦・斜めパン区間を自動抽出します。
2. **2D FFT 位相限定相関＋マルチフレーム位置合わせ (`/api/export/stitch`)**:
   - Pure Go 実装の 2D FFT による位相限定相関でサブピクセル〜ピクセル単位の平行移動量を推定し、誤検出を除外します。
   - 複数フレームの累積キャンバスへフェザー合成し、コーナー部の放送局ロゴ軽減処理（複数フレーム中央値/周辺比較）や黒帯・不揃い端の自動トリミングを適用して高解像度 1 枚絵として保存します。

---

## 4. アニメーション GIF / 標準 GIF89a 出力 (`src/server/ai_export.go`, `metadata.go`)

1. **タイムライン区間＆再生速度の整合**:
   - 再生速度変更時もフロントエンドの正規化区間 `[start, end]` を維持したままフレームサンプリングレートとディレイを再計算します。
2. **標準 GIF89a 出力ガードレール (`enforceXGIFLimits`)**:
   - 標準 GIF89a 互換モード有効時は以下に自動収束させます:
     - 解像度: 最大 `1280×1080`（2px 単位の偶数）
     - 総フレーム数: 最大 `350` フレーム（ブーメラン往復時は片道 `175` フレームで折り返し計 `348 <= 350`）
     - 総ピクセル数: 安全マージン込み `290,000,000` ピクセル以下
     - ファイル容量: 安全マージン込み `14.8 MB` 以下（`gifski` / `FFmpeg PaletteGen` で FPS・幅・品質を段階最適化）
3. **GIF89a 互換メタデータ (`EmbedGIFMetadataWithOptions`)**:
   - 258 バイト XMP マジックトレーラー付き Application Extension は一部メディアパーサーでの読み込み失敗原因となることがあるため、標準 GIF89a 互換モード時は XMP 拡張ブロックを付与せず標準の GIF89a Comment Extension のみを書き込みます。
4. **Win32 `CF_HDROP` クリップボードコピー (`win32_windows.go`)**:
   - GIF ファイルの「コピー」では静止画ビットマップ展開ではなく `CF_HDROP`（実ファイルドロップ形式）でクリップボードへ格納するため、アニメーションを保持したまま他アプリへ貼り付け可能です。

---

## 5. オンデマンド ローカル AI & 検索メタデータ (`local_ai.go`, `metadata.go`)

- **オンデマンドプロセス＆シリアルワーカー**:
  - 解析キューへ投入されたときだけローカルループバック空きポートで `llama-server.exe`（`--mmproj` 付き）を起動し、直列ワーカーで推論を実行します。
  - 最終利用から `LocalAIIdleSec` 秒経過すると自動終了し、GPU VRAM を解放します。
- **アトミックなマルチフォーマットメタデータ書き込み**:
  - 既存のメタデータチャンクを破壊せず再構築し、一時ファイル経由のアトミック置換で以下を埋め込みます:
    - **PNG**: `eXIf` + Unicode `iTXt` (`Title`, `Description`, `Comment`, `Keywords`, `Author`, `Creation Time`, `Software`, `XML:com.adobe.xmp`)
    - **JPEG**: EXIF IFD0/Exif SubIFD (`UserComment` UTF-16BE) + Adobe XMP + IPTC IIM
    - **WebP / GIF**: WebP `EXIF`/`XMP` チャンク、GIF Comment Extension

---

## 6. オンデマンド DuckDB カタログ & ARIB 字幕抽出 (`catalog_duckdb.go`, `subtitle.go`)

### 6.1 永続パイプワーカー & UTF-8 安全トランスポート
- `Tools\duckdb.exe <CatalogDBPath>` を標準入出力パイプ接続のオンデマンドワーカー（`PRAGMA threads=2; PRAGMA memory_limit='256MB';`）として起動し、無操作時は自動 `CHECKPOINT;` 後に終了します。
- Windows 日本語ロケール環境でのコードページ文字化けや SQL インジェクションを完全に防ぐため、**送信するテキスト値はすべて Base64 (`decode(from_base64('...'))`)、受信する検索結果行はすべて `SELECT base64(encode(CAST(to_json(_q) AS VARCHAR)))`** を用いる純 ASCII トランスポートを採用しています。
- 書き込み操作は最大 512 件の非同期チャネルへ積まれ、最大 64 件ごとの `BEGIN TRANSACTION ... COMMIT; CHECKPOINT;` バッチとして処理されるため UI をブロックしません。

### 6.2 `media_items` テーブルスキーマ (`Data\catalog.duckdb`)

主要な検索インデックス:
- `idx_media_captured_at (captured_at)`
- `idx_media_date_prog (capture_date, program)`
- `idx_media_type (media_type)`

| カラム名 | 型 | 説明 |
| --- | --- | --- |
| `id` | `VARCHAR PRIMARY KEY` | ファイルパスのハッシュ/一意 ID |
| `file_path` | `VARCHAR UNIQUE NOT NULL` | メディアファイルの絶対パス |
| `file_name` | `VARCHAR NOT NULL` | ファイル名 |
| `media_type` | `VARCHAR NOT NULL` | `still` / `panorama` / `gif` / `video` |
| `ext` | `VARCHAR NOT NULL` | 拡張子 |
| `captured_at` | `TIMESTAMP NOT NULL` | 取得日時 |
| `capture_date` | `DATE NOT NULL` | 取得日 |
| `program` | `VARCHAR` | 正規化済み番組タイトル |
| `episode` | `VARCHAR` | 話数・サブタイトル |
| `channel` | `VARCHAR` | 放送局・チャンネル名 |
| `event_raw` | `VARCHAR` | 元の番組情報文字列 |
| `dialogue` | `VARCHAR` | ARIB 字幕から抽出したセリフ |
| `dialogue_source` | `VARCHAR` | セリフ抽出元情報 |
| `scene_cut` | `VARCHAR` | カット分類（例: 通常カット、パノラマ） |
| `scene_note` | `VARCHAR` | AI または手動のシーン解説メモ |
| `ocr_text` | `VARCHAR` | 画面内テロップ・OCR 文字列 |
| `tags` | `VARCHAR` | 検索タグ一覧 |
| `metadata_text` | `VARCHAR` | 埋め込みメタデータ原文要約 |
| `search_blob` | `VARCHAR` | 横断全文検索用正規化テキスト |
| `width` / `height` | `INTEGER` | ピクセル解像度 |
| `duration_sec` | `DOUBLE` | 動画 / GIF の再生時間（秒） |
| `frame_count` | `INTEGER` | フレーム数 |
| `file_size` | `BIGINT` | ファイルサイズ（バイト） |
| `mtime_unix` | `BIGINT` | 更新時刻 (Unix 秒) |
| `source_path` | `VARCHAR` | 元の TS / 動画パス（スタジオ再読み込み用） |
| `source_time_sec` | `DOUBLE` | 元 TS / 動画内のタイムスタンプ（秒） |
| `ai_enriched` | `BOOLEAN` | ローカル AI 解析済みフラグ |
| `created_at` / `updated_at` | `TIMESTAMP` | レコード作成・更新日時 (`now()`) |

### 6.3 ARIB 字幕セリフ抽出 (`src/server/subtitle.go`)
- TS ファイル内の字幕ストリーム (`ffmpegStreamSpec(probe, "subtitle")`) を検出し、指定タイムスタンプ周辺の字幕イベントを FFmpeg (`libaribb24`) 経由の ASS 出力としてパース・整形したうえで `dialogue` に保存します。

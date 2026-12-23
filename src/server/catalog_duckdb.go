package main

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type CatalogRecord struct {
	ID             string   `json:"id"`
	FilePath       string   `json:"filePath"`
	FileName       string   `json:"fileName"`
	MediaType      string   `json:"mediaType"` // still, panorama, gif, video
	Ext            string   `json:"ext"`
	CapturedAt     string   `json:"capturedAt"`  // YYYY-MM-DD HH:MM:SS
	CaptureDate    string   `json:"captureDate"` // YYYY-MM-DD
	Program        string   `json:"program"`
	Episode        string   `json:"episode"`
	Channel        string   `json:"channel"`
	EventRaw       string   `json:"eventRaw"`
	Dialogue       string   `json:"dialogue"`
	DialogueSource string   `json:"dialogueSource"`
	SceneCut       string   `json:"sceneCut"`
	SceneNote      string   `json:"sceneNote"`
	OCRText        string   `json:"ocrText"`
	Tags           string   `json:"tags"`
	MetadataText   string   `json:"metadataText"`
	Width          int      `json:"width"`
	Height         int      `json:"height"`
	DurationSec    float64  `json:"durationSec"`
	FrameCount     int      `json:"frameCount"`
	FileSize       int64    `json:"fileSize"`
	MtimeUnix      int64    `json:"mtimeUnix"`
	SourcePath     string   `json:"sourcePath"`
	SourceTimeSec  *float64 `json:"sourceTimeSec,omitempty"`
	AIEnriched     bool     `json:"aiEnriched"`
	UpdatedAt      string   `json:"updatedAt,omitempty"`
	ThumbURL       string   `json:"thumbUrl,omitempty"`
	FileURL        string   `json:"fileUrl,omitempty"`
}

type CatalogQuery struct {
	Q         string
	MediaType string
	Program   string
	Episode   string
	DateFrom  string
	DateTo    string
	Dialogue  string
	Scene     string
	Tag       string
	Sort      string
	Limit     int
	Offset    int
}

type CatalogEditPatch struct {
	ID        string `json:"id"`
	Program   string `json:"program"`
	Episode   string `json:"episode"`
	Channel   string `json:"channel"`
	Dialogue  string `json:"dialogue"`
	SceneCut  string `json:"sceneCut"`
	SceneNote string `json:"sceneNote"`
	OCRText   string `json:"ocrText"`
	Tags      string `json:"tags"`
	// MarkAIEnriched flags the row as AI-analyzed (set by AI analysis paths only).
	MarkAIEnriched bool `json:"-"`
}

type catalogOpKind int

const (
	opUpsert catalogOpKind = iota
	opAIUpdate
	opDialogueUpdate
	opFileStatUpdate
)

type catalogOp struct {
	kind   catalogOpKind
	rec    CatalogRecord
	aiMeta struct {
		filePath     string
		caption      string
		cutType      string
		ocr          string
		tags         string
		metadataText string
	}
	dlg struct {
		filePath string
		text     string
		source   string
	}
	fileStat struct {
		filePath  string
		sizeBytes int64
		mtimeUnix int64
	}
}

type sqlErrTail struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (b *sqlErrTail) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.max <= 0 {
		b.max = 16384
	}
	if len(p) >= b.max {
		b.buf = append(b.buf[:0], p[len(p)-b.max:]...)
		return len(p), nil
	}
	if len(b.buf)+len(p) > b.max {
		drop := len(b.buf) + len(p) - b.max
		copy(b.buf, b.buf[drop:])
		b.buf = b.buf[:len(b.buf)-drop]
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *sqlErrTail) Consume() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.buf) == 0 {
		return ""
	}
	s := strings.TrimSpace(string(b.buf))
	b.buf = b.buf[:0]
	return s
}

func sqlText(s string) string {
	if s == "" {
		return "''"
	}
	return "decode(from_base64('" + base64.StdEncoding.EncodeToString([]byte(s)) + "'))"
}

func normalizeSearchText(s string) string {
	s = toHalfWidthASCII(strings.TrimSpace(s))
	s = strings.ToLower(s)
	return strings.Join(strings.Fields(s), " ")
}

func CanonicalFileID(p string) string {
	clean := strings.ToLower(filepath.Clean(strings.TrimSpace(p)))
	sum := sha1.Sum([]byte(clean))
	return hex.EncodeToString(sum[:])[:16]
}

func buildSearchBlob(rec CatalogRecord) string {
	parts := []string{
		rec.Program,
		rec.Episode,
		rec.Channel,
		rec.EventRaw,
		rec.CaptureDate,
		rec.CapturedAt,
		rec.Dialogue,
		rec.SceneCut,
		rec.SceneNote,
		rec.OCRText,
		rec.Tags,
		rec.MetadataText,
		rec.FileName,
	}
	return normalizeSearchText(strings.Join(parts, " "))
}

func resolveDuckDBExe(baseDir string) string {
	candidates := []string{
		filepath.Join(baseDir, "Tools", "duckdb.exe"),
	}
	if p, err := exec.LookPath("duckdb.exe"); err == nil {
		candidates = append(candidates, p)
	} else if p, err := exec.LookPath("duckdb"); err == nil {
		candidates = append(candidates, p)
	}
	for _, c := range candidates {
		if c != "" {
			if st, err := os.Stat(c); err == nil && !st.IsDir() {
				return c
			}
		}
	}
	return ""
}

const duckdbSchemaSQL = `
CREATE TABLE IF NOT EXISTS media_items (
    id VARCHAR PRIMARY KEY,
    file_path VARCHAR UNIQUE NOT NULL,
    file_name VARCHAR NOT NULL,
    media_type VARCHAR NOT NULL,
    ext VARCHAR NOT NULL,
    captured_at TIMESTAMP NOT NULL,
    capture_date DATE NOT NULL,
    program VARCHAR DEFAULT '',
    episode VARCHAR DEFAULT '',
    channel VARCHAR DEFAULT '',
    event_raw VARCHAR DEFAULT '',
    dialogue VARCHAR DEFAULT '',
    dialogue_source VARCHAR DEFAULT '',
    scene_cut VARCHAR DEFAULT '',
    scene_note VARCHAR DEFAULT '',
    ocr_text VARCHAR DEFAULT '',
    tags VARCHAR DEFAULT '',
    metadata_text VARCHAR DEFAULT '',
    search_blob VARCHAR DEFAULT '',
    width INTEGER DEFAULT 0,
    height INTEGER DEFAULT 0,
    duration_sec DOUBLE DEFAULT 0,
    frame_count INTEGER DEFAULT 0,
    file_size BIGINT DEFAULT 0,
    mtime_unix BIGINT DEFAULT 0,
    source_path VARCHAR DEFAULT '',
    source_time_sec DOUBLE,
    ai_enriched BOOLEAN DEFAULT FALSE,
    created_at TIMESTAMP DEFAULT now(),
    updated_at TIMESTAMP DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_media_captured_at ON media_items(captured_at);
CREATE INDEX IF NOT EXISTS idx_media_date_prog ON media_items(capture_date, program);
CREATE INDEX IF NOT EXISTS idx_media_type ON media_items(media_type);
`

type duckdbWorker struct {
	baseDir  string
	dbPath   string
	mu       sync.Mutex
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	lineCh   chan string
	errBuf   *sqlErrTail
	running  bool
	lastUsed time.Time
	nonce    uint64
}

func newDuckDBWorker(baseDir, dbPath string) *duckdbWorker {
	return &duckdbWorker{
		baseDir: baseDir,
		dbPath:  filepath.Clean(dbPath),
		errBuf:  &sqlErrTail{max: 16384},
	}
}

func (w *duckdbWorker) closeLocked(checkpoint bool) {
	if !w.running {
		return
	}
	if w.stdin != nil {
		if checkpoint {
			_, _ = io.WriteString(w.stdin, "CHECKPOINT;\n.quit\n")
		} else {
			_, _ = io.WriteString(w.stdin, ".quit\n")
		}
		_ = w.stdin.Close()
		w.stdin = nil
	}
	if w.cmd != nil && w.cmd.Process != nil {
		done := make(chan struct{})
		cmd := w.cmd
		go func() {
			_, _ = cmd.Process.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = w.cmd.Process.Kill()
			<-done
		}
	}
	w.cmd = nil
	w.lineCh = nil
	w.running = false
}

func (w *duckdbWorker) ensureStartedLocked() error {
	if w.running && w.cmd != nil && w.stdin != nil && w.lineCh != nil {
		w.lastUsed = time.Now()
		return nil
	}
	exe := resolveDuckDBExe(w.baseDir)
	if exe == "" {
		return errors.New("duckdb.exe が見つかりません (Tools\\duckdb.exe)")
	}
	if err := os.MkdirAll(filepath.Dir(w.dbPath), 0755); err != nil {
		return err
	}

	cmd := exec.Command(exe, w.dbPath)
	hideCmdWindow(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return err
	}
	w.errBuf.Consume()
	cmd.Stderr = w.errBuf

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return err
	}

	lineCh := make(chan string, 256)
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
		for sc.Scan() {
			lineCh <- strings.TrimRight(sc.Text(), "\r\n")
		}
		_ = sc.Err()
		close(lineCh)
	}()

	w.cmd = cmd
	w.stdin = stdin
	w.lineCh = lineCh
	w.running = true
	w.lastUsed = time.Now()

	initSQL := strings.Join([]string{
		".bail off",
		".mode list",
		".headers off",
		`.nullvalue ""`,
		"PRAGMA threads=2;",
		"PRAGMA memory_limit='256MB';",
		duckdbSchemaSQL,
	}, "\n")
	if _, err := w.runLocked(initSQL, 15*time.Second); err != nil {
		w.closeLocked(false)
		return fmt.Errorf("duckdb init failed: %w", err)
	}
	return nil
}

func (w *duckdbWorker) runLocked(sqlScript string, timeout time.Duration) ([]string, error) {
	if !w.running || w.stdin == nil || w.lineCh == nil {
		return nil, errors.New("duckdb worker not running")
	}
	n := atomic.AddUint64(&w.nonce, 1)
	sentinel := fmt.Sprintf("__TVT_DONE_%d__", n)
	w.errBuf.Consume()

	payload := strings.TrimSpace(sqlScript)
	if payload != "" {
		payload += "\n"
	}
	payload += fmt.Sprintf(".print %s\n", sentinel)

	if _, err := io.WriteString(w.stdin, payload); err != nil {
		return nil, err
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	var lines []string
	for {
		select {
		case ln, ok := <-w.lineCh:
			if !ok {
				return lines, io.EOF
			}
			if ln == sentinel {
				w.lastUsed = time.Now()
				if eMsg := w.errBuf.Consume(); eMsg != "" {
					return lines, errors.New(eMsg)
				}
				return lines, nil
			}
			if ln != "" {
				lines = append(lines, ln)
			}
		case <-timer.C:
			return lines, fmt.Errorf("duckdb query timeout (%v)", timeout)
		}
	}
}

func (w *duckdbWorker) execStmt(sqlStmt string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	for attempt := 0; attempt < 2; attempt++ {
		if err := w.ensureStartedLocked(); err != nil {
			return err
		}
		_, err := w.runLocked(sqlStmt, 20*time.Second)
		if err == nil {
			return nil
		}
		// Only auto-respawn if pipe failed; SQL syntax/constraint error does not need retry
		if errors.Is(err, io.EOF) || strings.Contains(err.Error(), "broken pipe") || strings.Contains(err.Error(), "timeout") {
			w.closeLocked(false)
			continue
		}
		return err
	}
	return errors.New("duckdb execStmt failed after retry")
}

func (w *duckdbWorker) execQueryJSON(innerSelectSQL string) ([]map[string]any, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	wrapped := "SELECT base64(encode(CAST(to_json(_q) AS VARCHAR))) FROM (\n" + strings.TrimRight(strings.TrimSpace(innerSelectSQL), ";") + "\n) AS _q;"
	for attempt := 0; attempt < 2; attempt++ {
		if err := w.ensureStartedLocked(); err != nil {
			return nil, err
		}
		lines, err := w.runLocked(wrapped, 20*time.Second)
		if err != nil {
			if errors.Is(err, io.EOF) || strings.Contains(err.Error(), "broken pipe") || strings.Contains(err.Error(), "timeout") {
				w.closeLocked(false)
				continue
			}
			return nil, err
		}
		rows := make([]map[string]any, 0, len(lines))
		for _, ln := range lines {
			raw, dErr := base64.StdEncoding.DecodeString(strings.TrimSpace(ln))
			if dErr != nil || len(raw) == 0 {
				continue
			}
			var m map[string]any
			if json.Unmarshal(raw, &m) == nil && m != nil {
				rows = append(rows, m)
			}
		}
		return rows, nil
	}
	return nil, errors.New("duckdb query failed after retry")
}

func (w *duckdbWorker) setDBPath(newPath string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	clean := filepath.Clean(newPath)
	if strings.EqualFold(clean, w.dbPath) {
		return
	}
	w.closeLocked(true)
	w.dbPath = clean
}

type CatalogManager struct {
	baseDir    string
	cfg        StudioConfig
	mu         sync.Mutex
	worker     *duckdbWorker
	writeCh    chan catalogOp
	stopCh     chan struct{}
	wg         sync.WaitGroup
	stopped    bool
	scanning   atomic.Bool
	lastScanAt string
	lastCount  int
	onScanDone func(count int, elapsedSec float64, err error)
}

func NewCatalogManager(baseDir string, cfg StudioConfig, dbPathOverride string, onScanDone func(count int, elapsedSec float64, err error)) *CatalogManager {
	dbPath := strings.TrimSpace(dbPathOverride)
	if dbPath == "" {
		dbPath = strings.TrimSpace(cfg.CatalogDBPath)
	}
	if dbPath == "" {
		dbPath = filepath.Join(baseDir, "Data", "catalog.duckdb")
	}
	m := &CatalogManager{
		baseDir:    baseDir,
		cfg:        cfg,
		worker:     newDuckDBWorker(baseDir, dbPath),
		writeCh:    make(chan catalogOp, 512),
		stopCh:     make(chan struct{}),
		onScanDone: onScanDone,
	}
	m.wg.Add(2)
	go m.writerLoop()
	go m.reaperLoop()
	return m
}

func (m *CatalogManager) UpdateConfig(cfg StudioConfig) {
	m.mu.Lock()
	m.cfg = cfg
	dbPath := strings.TrimSpace(cfg.CatalogDBPath)
	m.mu.Unlock()
	if dbPath != "" {
		m.worker.setDBPath(dbPath)
	}
}

func (m *CatalogManager) Stop() {
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return
	}
	m.stopped = true
	close(m.stopCh)
	m.mu.Unlock()
	m.wg.Wait()

	m.worker.mu.Lock()
	m.worker.closeLocked(true)
	m.worker.mu.Unlock()
}

func (m *CatalogManager) reaperLoop() {
	defer m.wg.Done()
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-t.C:
			m.worker.mu.Lock()
			if m.worker.running && time.Since(m.worker.lastUsed) > 60*time.Second {
				m.worker.closeLocked(true)
			}
			m.worker.mu.Unlock()
		}
	}
}

func (m *CatalogManager) writerLoop() {
	defer m.wg.Done()
	drainAll := func(first catalogOp) {
		batch := []catalogOp{first}
		for len(batch) < 64 {
			select {
			case op := <-m.writeCh:
				batch = append(batch, op)
			default:
				goto flush
			}
		}
	flush:
		if err := m.applyBatch(batch); err != nil {
			logMsg("[duckdb] Batch apply error: %v", err)
		}
	}

	for {
		select {
		case <-m.stopCh:
			for {
				select {
				case op := <-m.writeCh:
					drainAll(op)
				default:
					return
				}
			}
		case op := <-m.writeCh:
			drainAll(op)
		}
	}
}

func buildUpsertSQL(rec CatalogRecord) string {
	if rec.ID == "" {
		rec.ID = CanonicalFileID(rec.FilePath)
	}
	if rec.FileName == "" {
		rec.FileName = filepath.Base(rec.FilePath)
	}
	if rec.Ext == "" {
		rec.Ext = strings.ToLower(strings.TrimPrefix(filepath.Ext(rec.FilePath), "."))
	}
	if parsed, err := time.ParseInLocation("2006-01-02 15:04:05", strings.TrimSpace(rec.CapturedAt), time.Local); err == nil {
		rec.CapturedAt = parsed.Format("2006-01-02 15:04:05")
		rec.CaptureDate = parsed.Format("2006-01-02")
	} else {
		now := time.Now().In(time.Local)
		rec.CapturedAt = now.Format("2006-01-02 15:04:05")
		rec.CaptureDate = now.Format("2006-01-02")
	}
	blob := buildSearchBlob(rec)
	srcTSql := "NULL"
	if rec.SourceTimeSec != nil {
		srcTSql = fmt.Sprintf("%.4f", *rec.SourceTimeSec)
	}
	aiSql := "FALSE"
	if rec.AIEnriched {
		aiSql = "TRUE"
	}
	return fmt.Sprintf(`
INSERT INTO media_items (
    id, file_path, file_name, media_type, ext, captured_at, capture_date,
    program, episode, channel, event_raw, dialogue, dialogue_source,
    scene_cut, scene_note, ocr_text, tags, metadata_text, search_blob,
    width, height, duration_sec, frame_count, file_size, mtime_unix,
    source_path, source_time_sec, ai_enriched, created_at, updated_at
) VALUES (
    %s, %s, %s, %s, %s, TIMESTAMP '%s', DATE '%s',
    %s, %s, %s, %s, %s, %s,
    %s, %s, %s, %s, %s, %s,
    %d, %d, %.3f, %d, %d, %d,
    %s, %s, %s, now(), now()
) ON CONFLICT (id) DO UPDATE SET
    file_path = excluded.file_path,
    file_name = excluded.file_name,
    media_type = excluded.media_type,
    ext = excluded.ext,
    captured_at = excluded.captured_at,
    capture_date = excluded.capture_date,
    program = CASE WHEN excluded.program <> '' THEN excluded.program ELSE media_items.program END,
    episode = CASE WHEN excluded.episode <> '' THEN excluded.episode ELSE media_items.episode END,
    channel = CASE WHEN excluded.channel <> '' THEN excluded.channel ELSE media_items.channel END,
    event_raw = CASE WHEN excluded.event_raw <> '' THEN excluded.event_raw ELSE media_items.event_raw END,
    dialogue = CASE WHEN excluded.dialogue <> '' THEN excluded.dialogue ELSE media_items.dialogue END,
    dialogue_source = CASE WHEN excluded.dialogue_source <> '' THEN excluded.dialogue_source ELSE media_items.dialogue_source END,
    scene_cut = CASE WHEN excluded.scene_cut <> '' THEN excluded.scene_cut ELSE media_items.scene_cut END,
    scene_note = CASE WHEN excluded.scene_note <> '' THEN excluded.scene_note ELSE media_items.scene_note END,
    ocr_text = CASE WHEN excluded.ocr_text <> '' THEN excluded.ocr_text ELSE media_items.ocr_text END,
    tags = CASE WHEN excluded.tags <> '' THEN excluded.tags ELSE media_items.tags END,
    metadata_text = CASE WHEN excluded.metadata_text <> '' THEN excluded.metadata_text ELSE media_items.metadata_text END,
    search_blob = CASE WHEN media_items.search_blob <> '' AND excluded.dialogue = '' AND media_items.dialogue <> '' THEN trim(media_items.search_blob || ' ' || excluded.search_blob) ELSE excluded.search_blob END,
    width = CASE WHEN excluded.width > 0 THEN excluded.width ELSE media_items.width END,
    height = CASE WHEN excluded.height > 0 THEN excluded.height ELSE media_items.height END,
    duration_sec = CASE WHEN excluded.duration_sec > 0 THEN excluded.duration_sec ELSE media_items.duration_sec END,
    frame_count = CASE WHEN excluded.frame_count > 0 THEN excluded.frame_count ELSE media_items.frame_count END,
    file_size = excluded.file_size,
    mtime_unix = excluded.mtime_unix,
    source_path = CASE WHEN excluded.source_path <> '' THEN excluded.source_path ELSE media_items.source_path END,
    source_time_sec = COALESCE(excluded.source_time_sec, media_items.source_time_sec),
    ai_enriched = excluded.ai_enriched OR media_items.ai_enriched,
    updated_at = now();`,
		sqlText(rec.ID), sqlText(rec.FilePath), sqlText(rec.FileName), sqlText(rec.MediaType), sqlText(rec.Ext),
		rec.CapturedAt, rec.CaptureDate,
		sqlText(rec.Program), sqlText(rec.Episode), sqlText(rec.Channel), sqlText(rec.EventRaw),
		sqlText(rec.Dialogue), sqlText(rec.DialogueSource),
		sqlText(rec.SceneCut), sqlText(rec.SceneNote), sqlText(rec.OCRText), sqlText(rec.Tags),
		sqlText(rec.MetadataText), sqlText(blob),
		rec.Width, rec.Height, rec.DurationSec, rec.FrameCount, rec.FileSize, rec.MtimeUnix,
		sqlText(rec.SourcePath), srcTSql, aiSql,
	)
}

func (m *CatalogManager) applyBatch(batch []catalogOp) error {
	if len(batch) == 0 {
		return nil
	}
	var sb strings.Builder
	sb.WriteString("BEGIN TRANSACTION;\n")
	for _, op := range batch {
		switch op.kind {
		case opUpsert:
			sb.WriteString(buildUpsertSQL(op.rec))
			sb.WriteByte('\n')
		case opAIUpdate:
			id := CanonicalFileID(op.aiMeta.filePath)
			var fsz, mtimeUnix int64
			if st, err := os.Stat(op.aiMeta.filePath); err == nil {
				fsz = st.Size()
				mtimeUnix = st.ModTime().Unix()
			}
			// Recompute search_blob in SQL directly from merged columns!
			sb.WriteString(fmt.Sprintf(`
UPDATE media_items SET
    scene_note = CASE WHEN %s <> '' THEN %s ELSE scene_note END,
    scene_cut = CASE WHEN %s <> '' AND (scene_cut = '' OR scene_cut = '通常カット') THEN %s ELSE scene_cut END,
    ocr_text = CASE WHEN %s <> '' THEN %s ELSE ocr_text END,
    dialogue = CASE WHEN %s <> '' AND trim(coalesce(dialogue,'')) = '' THEN %s ELSE dialogue END,
    dialogue_source = CASE WHEN %s <> '' AND trim(coalesce(dialogue,'')) = '' THEN 'ai_ocr' ELSE dialogue_source END,
    tags = CASE WHEN %s <> '' THEN trim(CASE WHEN tags = '' THEN %s ELSE tags || ', ' || %s END) ELSE tags END,
    metadata_text = CASE WHEN %s <> '' THEN %s ELSE metadata_text END,
    file_size = CASE WHEN %d > 0 THEN %d ELSE file_size END,
    mtime_unix = CASE WHEN %d > 0 THEN %d ELSE mtime_unix END,
    ai_enriched = TRUE,
    search_blob = lower(trim(
        coalesce(program,'') || ' ' || coalesce(episode,'') || ' ' || coalesce(channel,'') || ' ' ||
        coalesce(event_raw,'') || ' ' || CAST(capture_date AS VARCHAR) || ' ' ||
        coalesce(CASE WHEN %s <> '' AND trim(coalesce(dialogue,'')) = '' THEN %s ELSE dialogue END,'') || ' ' ||
        coalesce(CASE WHEN %s <> '' AND (scene_cut = '' OR scene_cut = '通常カット') THEN %s ELSE scene_cut END,'') || ' ' ||
        coalesce(CASE WHEN %s <> '' THEN %s ELSE scene_note END,'') || ' ' ||
        coalesce(CASE WHEN %s <> '' THEN %s ELSE ocr_text END,'') || ' ' ||
        coalesce(CASE WHEN %s <> '' THEN (CASE WHEN tags = '' THEN %s ELSE tags || ', ' || %s END) ELSE tags END,'') || ' ' ||
        coalesce(CASE WHEN %s <> '' THEN %s ELSE metadata_text END,'') || ' ' || coalesce(file_name,'') || ' ' || coalesce(search_blob,'')
    )),
    updated_at = now()
WHERE id = %s;`,
				sqlText(op.aiMeta.caption), sqlText(op.aiMeta.caption),
				sqlText(op.aiMeta.cutType), sqlText(op.aiMeta.cutType),
				sqlText(op.aiMeta.ocr), sqlText(op.aiMeta.ocr),
				sqlText(op.aiMeta.ocr), sqlText(op.aiMeta.ocr),
				sqlText(op.aiMeta.ocr),
				sqlText(op.aiMeta.tags), sqlText(op.aiMeta.tags), sqlText(op.aiMeta.tags),
				sqlText(op.aiMeta.metadataText), sqlText(op.aiMeta.metadataText),
				fsz, fsz, mtimeUnix, mtimeUnix,
				sqlText(op.aiMeta.ocr), sqlText(op.aiMeta.ocr),
				sqlText(op.aiMeta.cutType), sqlText(op.aiMeta.cutType),
				sqlText(op.aiMeta.caption), sqlText(op.aiMeta.caption),
				sqlText(op.aiMeta.ocr), sqlText(op.aiMeta.ocr),
				sqlText(op.aiMeta.tags), sqlText(op.aiMeta.tags), sqlText(op.aiMeta.tags),
				sqlText(op.aiMeta.metadataText), sqlText(op.aiMeta.metadataText),
				sqlText(id),
			))
			sb.WriteByte('\n')
		case opDialogueUpdate:
			id := CanonicalFileID(op.dlg.filePath)
			sb.WriteString(fmt.Sprintf(`
UPDATE media_items SET
    dialogue = CASE WHEN trim(coalesce(dialogue,'')) = '' THEN %s ELSE dialogue END,
    dialogue_source = CASE WHEN trim(coalesce(dialogue,'')) = '' THEN %s ELSE dialogue_source END,
    search_blob = lower(trim(
        coalesce(program,'') || ' ' || coalesce(episode,'') || ' ' || coalesce(channel,'') || ' ' ||
        coalesce(event_raw,'') || ' ' || CAST(capture_date AS VARCHAR) || ' ' ||
        coalesce(CASE WHEN trim(coalesce(dialogue,'')) = '' THEN %s ELSE dialogue END,'') || ' ' ||
        coalesce(scene_cut,'') || ' ' || coalesce(scene_note,'') || ' ' || coalesce(ocr_text,'') || ' ' ||
        coalesce(tags,'') || ' ' || coalesce(metadata_text,'') || ' ' || coalesce(file_name,'')
    )),
    updated_at = now()
WHERE id = %s;`,
				sqlText(op.dlg.text), sqlText(op.dlg.source),
				sqlText(op.dlg.text), sqlText(id),
			))
			sb.WriteByte('\n')
		case opFileStatUpdate:
			id := CanonicalFileID(op.fileStat.filePath)
			sb.WriteString(fmt.Sprintf(
				"UPDATE media_items SET file_size = %d, mtime_unix = %d, updated_at = now() WHERE id = %s;\n",
				op.fileStat.sizeBytes, op.fileStat.mtimeUnix, sqlText(id),
			))
		}
	}
	sb.WriteString("COMMIT;\nCHECKPOINT;")
	return m.worker.execStmt(sb.String())
}

// EnqueueFileStatUpdate asynchronously refreshes file_size and mtime_unix after
// background ESRGAN replacement without touching other catalog columns.
func (m *CatalogManager) EnqueueFileStatUpdate(filePath string, sizeBytes, mtimeUnix int64) bool {
	m.mu.Lock()
	stopped := m.stopped
	m.mu.Unlock()
	if stopped || strings.TrimSpace(filePath) == "" || sizeBytes <= 0 {
		return false
	}
	op := catalogOp{kind: opFileStatUpdate}
	op.fileStat.filePath = filePath
	op.fileStat.sizeBytes = sizeBytes
	op.fileStat.mtimeUnix = mtimeUnix
	select {
	case m.writeCh <- op:
		return true
	default:
		return false
	}
}

func (m *CatalogManager) EnqueueUpsert(rec CatalogRecord) bool {
	m.mu.Lock()
	stopped := m.stopped
	m.mu.Unlock()
	if stopped || strings.TrimSpace(rec.FilePath) == "" {
		return false
	}
	if rec.ID == "" {
		rec.ID = CanonicalFileID(rec.FilePath)
	}
	select {
	case m.writeCh <- catalogOp{kind: opUpsert, rec: rec}:
		return true
	default:
		logMsg("[duckdb] write queue full, dropped upsert for %s", filepath.Base(rec.FilePath))
		return false
	}
}

func (m *CatalogManager) EnqueueAIUpdate(filePath, caption, cutType, ocr string, tags []string, metadataText string) bool {
	m.mu.Lock()
	stopped := m.stopped
	m.mu.Unlock()
	if stopped || strings.TrimSpace(filePath) == "" {
		return false
	}
	op := catalogOp{kind: opAIUpdate}
	op.aiMeta.filePath = filePath
	op.aiMeta.caption = strings.TrimSpace(caption)
	op.aiMeta.cutType = strings.TrimSpace(cutType)
	op.aiMeta.ocr = strings.TrimSpace(ocr)
	op.aiMeta.tags = strings.Join(tags, ", ")
	op.aiMeta.metadataText = strings.TrimSpace(metadataText)
	select {
	case m.writeCh <- op:
		return true
	default:
		return false
	}
}

func (m *CatalogManager) EnqueueDialogueUpdate(filePath, dialogue, source string) bool {
	m.mu.Lock()
	stopped := m.stopped
	m.mu.Unlock()
	if stopped || strings.TrimSpace(filePath) == "" || strings.TrimSpace(dialogue) == "" {
		return false
	}
	op := catalogOp{kind: opDialogueUpdate}
	op.dlg.filePath = filePath
	op.dlg.text = strings.TrimSpace(dialogue)
	op.dlg.source = strings.TrimSpace(source)
	select {
	case m.writeCh <- op:
		return true
	default:
		return false
	}
}

func rowToCatalogRecord(row map[string]any) CatalogRecord {
	getStr := func(k string) string {
		if v, ok := row[k]; ok && v != nil {
			if s, ok := v.(string); ok {
				return s
			}
			return fmt.Sprintf("%v", v)
		}
		return ""
	}
	getInt := func(k string) int {
		if v, ok := row[k]; ok && v != nil {
			if f, ok := v.(float64); ok {
				return int(f)
			}
		}
		return 0
	}
	getInt64 := func(k string) int64 {
		if v, ok := row[k]; ok && v != nil {
			if f, ok := v.(float64); ok {
				return int64(f)
			}
		}
		return 0
	}
	getFloat := func(k string) float64 {
		if v, ok := row[k]; ok && v != nil {
			if f, ok := v.(float64); ok {
				return f
			}
		}
		return 0
	}
	var srcT *float64
	if v, ok := row["source_time_sec"]; ok && v != nil {
		if f, ok := v.(float64); ok {
			srcT = &f
		}
	}
	aiEnr := false
	if v, ok := row["ai_enriched"].(bool); ok {
		aiEnr = v
	}
	id := getStr("id")
	rec := CatalogRecord{
		ID:             id,
		FilePath:       getStr("file_path"),
		FileName:       getStr("file_name"),
		MediaType:      getStr("media_type"),
		Ext:            getStr("ext"),
		CapturedAt:     getStr("captured_at"),
		CaptureDate:    getStr("capture_date"),
		Program:        getStr("program"),
		Episode:        getStr("episode"),
		Channel:        getStr("channel"),
		EventRaw:       getStr("event_raw"),
		Dialogue:       getStr("dialogue"),
		DialogueSource: getStr("dialogue_source"),
		SceneCut:       getStr("scene_cut"),
		SceneNote:      getStr("scene_note"),
		OCRText:        getStr("ocr_text"),
		Tags:           getStr("tags"),
		MetadataText:   getStr("metadata_text"),
		Width:          getInt("width"),
		Height:         getInt("height"),
		DurationSec:    getFloat("duration_sec"),
		FrameCount:     getInt("frame_count"),
		FileSize:       getInt64("file_size"),
		MtimeUnix:      getInt64("mtime_unix"),
		SourcePath:     getStr("source_path"),
		SourceTimeSec:  srcT,
		AIEnriched:     aiEnr,
		UpdatedAt:      getStr("updated_at"),
		ThumbURL:       fmt.Sprintf("/api/catalog/thumb?id=%s&m=%d", id, getInt64("mtime_unix")),
		FileURL:        fmt.Sprintf("/api/catalog/file?id=%s", id),
	}
	return rec
}

var reDigitsOnly = regexp.MustCompile(`\d+`)

func buildWhereClause(q CatalogQuery) string {
	var conds []string
	addCond := func(c string) {
		if c != "" {
			conds = append(conds, "("+c+")")
		}
	}
	if mt := strings.TrimSpace(q.MediaType); mt != "" && mt != "all" {
		addCond("media_type = " + sqlText(mt))
	}
	if prog := strings.TrimSpace(q.Program); prog != "" {
		rawLow := strings.ToLower(prog)
		normP := normalizeSearchText(prog)
		addCond(fmt.Sprintf("program = %s OR contains(lower(program), %s) OR contains(search_blob, %s)", sqlText(prog), sqlText(rawLow), sqlText(normP)))
	}
	if ep := strings.TrimSpace(q.Episode); ep != "" {
		rawLowE := strings.ToLower(ep)
		normE := normalizeSearchText(ep)
		parts := []string{
			fmt.Sprintf("contains(lower(episode), %s)", sqlText(rawLowE)),
			fmt.Sprintf("contains(lower(episode), %s)", sqlText(normE)),
		}
		if digits := reDigitsOnly.FindString(normE); digits != "" && digits == normE {
			n, _ := strconv.Atoi(digits)
			padded := fmt.Sprintf("第%02d", n)
			unpadded := fmt.Sprintf("第%d", n)
			num2 := fmt.Sprintf("%02d", n)
			parts = append(parts,
				fmt.Sprintf("contains(lower(episode), %s)", sqlText(padded)),
				fmt.Sprintf("contains(lower(episode), %s)", sqlText(unpadded)),
				fmt.Sprintf("contains(lower(episode), %s)", sqlText(num2)),
			)
		}
		addCond(strings.Join(parts, " OR "))
	}
	if df := strings.TrimSpace(q.DateFrom); df != "" {
		if parsed, err := time.Parse("2006-01-02", df); err == nil {
			addCond(fmt.Sprintf("capture_date >= DATE '%s'", parsed.Format("2006-01-02")))
		}
	}
	if dt := strings.TrimSpace(q.DateTo); dt != "" {
		if parsed, err := time.Parse("2006-01-02", dt); err == nil {
			addCond(fmt.Sprintf("capture_date <= DATE '%s'", parsed.Format("2006-01-02")))
		}
	}
	if dlg := strings.TrimSpace(q.Dialogue); dlg != "" {
		for _, tok := range strings.Fields(dlg) {
			lowT := strings.ToLower(tok)
			normT := normalizeSearchText(tok)
			addCond(fmt.Sprintf("contains(lower(coalesce(dialogue,'') || ' ' || coalesce(ocr_text,'')), %s) OR contains(lower(coalesce(dialogue,'') || ' ' || coalesce(ocr_text,'')), %s)", sqlText(lowT), sqlText(normT)))
		}
	}
	if sc := strings.TrimSpace(q.Scene); sc != "" {
		for _, tok := range strings.Fields(sc) {
			lowT := strings.ToLower(tok)
			normT := normalizeSearchText(tok)
			addCond(fmt.Sprintf("contains(lower(coalesce(scene_cut,'') || ' ' || coalesce(scene_note,'') || ' ' || coalesce(tags,'')), %s) OR contains(search_blob, %s)", sqlText(lowT), sqlText(normT)))
		}
	}
	if tg := strings.TrimSpace(q.Tag); tg != "" {
		terms := animeTagSearchTerms(tg)
		if len(terms) == 0 {
			terms = []string{tg}
		}
		var parts []string
		for _, term := range terms {
			lowT := strings.ToLower(term)
			normT := normalizeSearchText(term)
			parts = append(parts, fmt.Sprintf("contains(lower(coalesce(tags,'') || ' ' || coalesce(scene_cut,'')), %s) OR contains(search_blob, %s)", sqlText(lowT), sqlText(normT)))
		}
		addCond(strings.Join(parts, " OR "))
	}
	if kw := strings.TrimSpace(q.Q); kw != "" {
		for _, tok := range strings.Fields(kw) {
			lowT := strings.ToLower(tok)
			normT := normalizeSearchText(tok)
			addCond(fmt.Sprintf("contains(search_blob, %s) OR contains(lower(coalesce(program,'') || ' ' || coalesce(episode,'') || ' ' || coalesce(dialogue,'') || ' ' || coalesce(scene_note,'') || ' ' || coalesce(tags,'') || ' ' || coalesce(metadata_text,'') || ' ' || coalesce(file_name,'')), %s)", sqlText(normT), sqlText(lowT)))
		}
	}
	if len(conds) == 0 {
		return "TRUE"
	}
	return strings.Join(conds, " AND ")
}

func (m *CatalogManager) Search(q CatalogQuery) (map[string]any, error) {
	t0 := time.Now()
	if q.Limit <= 0 || q.Limit > 200 {
		q.Limit = 60
	}
	if q.Offset < 0 {
		q.Offset = 0
	}
	where := buildWhereClause(q)
	orderBy := "captured_at DESC, updated_at DESC"
	switch strings.ToLower(strings.TrimSpace(q.Sort)) {
	case "oldest":
		orderBy = "captured_at ASC, updated_at ASC"
	case "program":
		orderBy = "program ASC, episode ASC, captured_at DESC"
	case "size":
		orderBy = "file_size DESC, captured_at DESC"
	}

	cntRows, err := m.worker.execQueryJSON(fmt.Sprintf("SELECT COUNT(*) AS cnt FROM media_items WHERE %s", where))
	if err != nil {
		return nil, err
	}
	total := 0
	if len(cntRows) > 0 {
		if f, ok := cntRows[0]["cnt"].(float64); ok {
			total = int(f)
		}
	}

	rows, err := m.worker.execQueryJSON(fmt.Sprintf(`
SELECT
    id, file_path, file_name, media_type, ext,
    strftime(captured_at, '%%Y-%%m-%%d %%H:%%M:%%S') AS captured_at,
    CAST(capture_date AS VARCHAR) AS capture_date,
    program, episode, channel, event_raw,
    dialogue, dialogue_source, scene_cut, scene_note, ocr_text, tags, metadata_text,
    width, height, duration_sec, frame_count, file_size, mtime_unix,
    source_path, source_time_sec, ai_enriched,
    strftime(updated_at, '%%Y-%%m-%%d %%H:%%M:%%S') AS updated_at
FROM media_items
WHERE %s
ORDER BY %s
LIMIT %d OFFSET %d`, where, orderBy, q.Limit, q.Offset))
	if err != nil {
		return nil, err
	}
	items := make([]CatalogRecord, 0, len(rows))
	for _, r := range rows {
		items = append(items, rowToCatalogRecord(r))
	}
	return map[string]any{
		"ok":        true,
		"total":     total,
		"items":     items,
		"limit":     q.Limit,
		"offset":    q.Offset,
		"elapsedMs": time.Since(t0).Milliseconds(),
	}, nil
}

func (m *CatalogManager) GetByID(id string) (*CatalogRecord, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, errors.New("missing id")
	}
	rows, err := m.worker.execQueryJSON(fmt.Sprintf(`
SELECT
    id, file_path, file_name, media_type, ext,
    strftime(captured_at, '%%Y-%%m-%%d %%H:%%M:%%S') AS captured_at,
    CAST(capture_date AS VARCHAR) AS capture_date,
    program, episode, channel, event_raw,
    dialogue, dialogue_source, scene_cut, scene_note, ocr_text, tags, metadata_text,
    width, height, duration_sec, frame_count, file_size, mtime_unix,
    source_path, source_time_sec, ai_enriched,
    strftime(updated_at, '%%Y-%%m-%%d %%H:%%M:%%S') AS updated_at
FROM media_items WHERE id = %s LIMIT 1`, sqlText(id)))
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errors.New("record not found")
	}
	rec := rowToCatalogRecord(rows[0])
	return &rec, nil
}

func (m *CatalogManager) isStopped() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stopped
}

// IsScanning reports whether a folder rescan is currently running.
func (m *CatalogManager) IsScanning() bool {
	return m.scanning.Load()
}

// ListAIPending returns up to limit catalog rows that have not been AI-analyzed yet,
// newest first, skipping excludeIDs (e.g. items that recently failed).
func (m *CatalogManager) ListAIPending(limit int, excludeIDs []string) ([]CatalogRecord, error) {
	if m.isStopped() {
		return nil, errors.New("catalog stopped")
	}
	limit = max(1, min(200, limit))
	excludeSQL := ""
	if len(excludeIDs) > 0 {
		quoted := make([]string, 0, len(excludeIDs))
		for i, id := range excludeIDs {
			if i >= 500 {
				break
			}
			quoted = append(quoted, sqlText(id))
		}
		excludeSQL = " AND id NOT IN (" + strings.Join(quoted, ", ") + ")"
	}
	rows, err := m.worker.execQueryJSON(fmt.Sprintf(`
SELECT
    id, file_path, file_name, media_type, ext,
    strftime(captured_at, '%%Y-%%m-%%d %%H:%%M:%%S') AS captured_at,
    CAST(capture_date AS VARCHAR) AS capture_date,
    program, episode, channel, event_raw,
    dialogue, dialogue_source, scene_cut, scene_note, ocr_text, tags, metadata_text,
    width, height, duration_sec, frame_count, file_size, mtime_unix,
    source_path, source_time_sec, ai_enriched,
    strftime(updated_at, '%%Y-%%m-%%d %%H:%%M:%%S') AS updated_at
FROM media_items
WHERE NOT coalesce(ai_enriched, FALSE)%s
ORDER BY captured_at DESC
LIMIT %d`, excludeSQL, limit))
	if err != nil {
		return nil, err
	}
	out := make([]CatalogRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, rowToCatalogRecord(r))
	}
	return out, nil
}

// CountAIPending returns how many catalog rows still lack AI metadata.
func (m *CatalogManager) CountAIPending() (int, error) {
	if m.isStopped() {
		return 0, errors.New("catalog stopped")
	}
	rows, err := m.worker.execQueryJSON("SELECT COUNT(*) AS cnt FROM media_items WHERE NOT coalesce(ai_enriched, FALSE)")
	if err != nil {
		return 0, err
	}
	if len(rows) > 0 {
		if f, ok := rows[0]["cnt"].(float64); ok {
			return int(f), nil
		}
	}
	return 0, nil
}

func (m *CatalogManager) UpdateEditable(patch CatalogEditPatch) (*CatalogRecord, error) {
	if strings.TrimSpace(patch.ID) == "" {
		return nil, errors.New("missing id")
	}
	if m.isStopped() {
		return nil, errors.New("catalog stopped")
	}
	aiSql := "ai_enriched"
	if patch.MarkAIEnriched {
		aiSql = "TRUE"
	}
	sqlStmt := fmt.Sprintf(`
UPDATE media_items SET
    program = %s,
    episode = %s,
    channel = %s,
    dialogue = %s,
    scene_cut = %s,
    scene_note = %s,
    ocr_text = %s,
    tags = %s,
    ai_enriched = %s,
    search_blob = lower(trim(
        coalesce(%s,'') || ' ' || coalesce(%s,'') || ' ' || coalesce(%s,'') || ' ' ||
        coalesce(event_raw,'') || ' ' || CAST(capture_date AS VARCHAR) || ' ' || coalesce(%s,'') || ' ' ||
        coalesce(%s,'') || ' ' || coalesce(%s,'') || ' ' || coalesce(%s,'') || ' ' ||
        coalesce(%s,'') || ' ' || coalesce(metadata_text,'') || ' ' || coalesce(file_name,'')
    )),
    updated_at = now()
WHERE id = %s;
CHECKPOINT;`,
		sqlText(strings.TrimSpace(patch.Program)),
		sqlText(strings.TrimSpace(patch.Episode)),
		sqlText(strings.TrimSpace(patch.Channel)),
		sqlText(strings.TrimSpace(patch.Dialogue)),
		sqlText(strings.TrimSpace(patch.SceneCut)),
		sqlText(strings.TrimSpace(patch.SceneNote)),
		sqlText(strings.TrimSpace(patch.OCRText)),
		sqlText(strings.TrimSpace(patch.Tags)),
		aiSql,
		sqlText(strings.TrimSpace(patch.Program)),
		sqlText(strings.TrimSpace(patch.Episode)),
		sqlText(strings.TrimSpace(patch.Channel)),
		sqlText(strings.TrimSpace(patch.Dialogue)),
		sqlText(strings.TrimSpace(patch.SceneCut)),
		sqlText(strings.TrimSpace(patch.SceneNote)),
		sqlText(strings.TrimSpace(patch.OCRText)),
		sqlText(strings.TrimSpace(patch.Tags)),
		sqlText(patch.ID),
	)
	if err := m.worker.execStmt(sqlStmt); err != nil {
		return nil, err
	}
	return m.GetByID(patch.ID)
}

func (m *CatalogManager) DeleteByID(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("missing id")
	}
	return m.worker.execStmt(fmt.Sprintf("DELETE FROM media_items WHERE id = %s;\nCHECKPOINT;", sqlText(id)))
}

func (m *CatalogManager) Facets(selectedProgram string) (map[string]any, error) {
	typeRows, err := m.worker.execQueryJSON("SELECT media_type, COUNT(*) AS cnt FROM media_items GROUP BY media_type")
	if err != nil {
		return nil, err
	}
	byType := map[string]int{"still": 0, "panorama": 0, "gif": 0, "video": 0}
	total := 0
	for _, r := range typeRows {
		mt, _ := r["media_type"].(string)
		cnt := 0
		if f, ok := r["cnt"].(float64); ok {
			cnt = int(f)
		}
		if mt != "" {
			byType[mt] = cnt
		}
		total += cnt
	}

	progRows, err := m.worker.execQueryJSON("SELECT program, COUNT(*) AS cnt FROM media_items WHERE program <> '' GROUP BY program ORDER BY cnt DESC, program ASC LIMIT 120")
	if err != nil {
		return nil, err
	}

	epSQL := "SELECT DISTINCT episode FROM media_items WHERE episode <> '' ORDER BY episode ASC LIMIT 120"
	if sp := strings.TrimSpace(selectedProgram); sp != "" {
		epSQL = fmt.Sprintf("SELECT DISTINCT episode FROM media_items WHERE episode <> '' AND (program = %s OR contains(lower(program), %s)) ORDER BY episode ASC LIMIT 120", sqlText(sp), sqlText(strings.ToLower(sp)))
	}
	epRows, _ := m.worker.execQueryJSON(epSQL)
	var episodes []string
	for _, r := range epRows {
		if e, ok := r["episode"].(string); ok && e != "" {
			episodes = append(episodes, e)
		}
	}

	tagRows, _ := m.worker.execQueryJSON("SELECT program, scene_cut, tags FROM media_items WHERE scene_cut <> '' OR tags <> '' LIMIT 50000")
	tagFreq := make(map[string]int)
	for _, r := range tagRows {
		if sc, ok := r["scene_cut"].(string); ok && sc != "" && sc != "通常カット" {
			tagFreq[sc]++
		}
		if tg, ok := r["tags"].(string); ok && tg != "" {
			for _, tok := range splitSceneTags(tg) {
				if tok != "通常カット" && !strings.HasPrefix(tok, "202") {
					tagFreq[tok]++
				}
			}
		}
	}
	type tagItem struct {
		Tag   string `json:"tag"`
		Count int    `json:"count"`
	}
	var topTags []tagItem
	for k, c := range tagFreq {
		topTags = append(topTags, tagItem{Tag: k, Count: c})
	}
	sort.Slice(topTags, func(i, j int) bool {
		if topTags[i].Count != topTags[j].Count {
			return topTags[i].Count > topTags[j].Count
		}
		return topTags[i].Tag < topTags[j].Tag
	})
	if len(topTags) > 24 {
		topTags = topTags[:24]
	}
	crossProgramMotifs := BuildCrossProgramMotifs(tagRows, 2, 40)

	var dbSizeBytes int64
	if st, err := os.Stat(m.worker.dbPath); err == nil {
		dbSizeBytes = st.Size()
	}

	return map[string]any{
		"ok":                 true,
		"total":              total,
		"byType":             byType,
		"programs":           progRows,
		"episodes":           episodes,
		"topTags":            topTags,
		"crossProgramMotifs": crossProgramMotifs,
		"dbPath":             m.worker.dbPath,
		"dbSizeBytes":        dbSizeBytes,
		"scanning":           m.scanning.Load(),
	}, nil
}

// CrossProgramMotif summarizes a normalized tag observed across multiple
// distinct works so users can surface recurring tags in Library view.
type CrossProgramMotif struct {
	Tag          string   `json:"tag"`
	ProgramCount int      `json:"programCount"`
	ItemCount    int      `json:"itemCount"`
	Programs     []string `json:"programs"`
}

func BuildCrossProgramMotifs(rows []map[string]any, minPrograms, limit int) []CrossProgramMotif {
	if minPrograms <= 0 {
		minPrograms = 2
	}
	if limit <= 0 {
		limit = 40
	}
	type agg struct {
		progs map[string]string
		count int
	}
	byTag := make(map[string]*agg)
	for _, r := range rows {
		prog, _ := r["program"].(string)
		prog = strings.TrimSpace(prog)
		tagsRaw, _ := r["tags"].(string)
		if prog == "" || tagsRaw == "" {
			continue
		}
		pKey := CanonicalProgramKey(prog)
		if pKey == "" {
			pKey = strings.ToLower(prog)
		}
		seenInRow := make(map[string]bool)
		for _, tok := range splitSceneTags(tagsRaw) {
			canon, ok := isCrossProgramMotifTag(tok)
			if !ok || seenInRow[canon] {
				continue
			}
			seenInRow[canon] = true
			a, exists := byTag[canon]
			if !exists {
				a = &agg{progs: make(map[string]string)}
				byTag[canon] = a
			}
			a.count++
			if prev, pExists := a.progs[pKey]; !pExists || len([]rune(prog)) < len([]rune(prev)) {
				a.progs[pKey] = prog
			}
		}
	}
	out := make([]CrossProgramMotif, 0)
	for tag, a := range byTag {
		if len(a.progs) < minPrograms {
			continue
		}
		progs := make([]string, 0, len(a.progs))
		for _, name := range a.progs {
			progs = append(progs, name)
		}
		sort.Strings(progs)
		if len(progs) > 8 {
			progs = progs[:8]
		}
		out = append(out, CrossProgramMotif{
			Tag:          tag,
			ProgramCount: len(a.progs),
			ItemCount:    a.count,
			Programs:     progs,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ProgramCount != out[j].ProgramCount {
			return out[i].ProgramCount > out[j].ProgramCount
		}
		if out[i].ItemCount != out[j].ItemCount {
			return out[i].ItemCount > out[j].ItemCount
		}
		return out[i].Tag < out[j].Tag
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func (m *CatalogManager) Status() map[string]any {
	fac, err := m.Facets("")
	if err != nil {
		return map[string]any{
			"ok":       false,
			"error":    err.Error(),
			"dbPath":   m.worker.dbPath,
			"scanning": m.scanning.Load(),
			"duckExe":  resolveDuckDBExe(m.baseDir),
		}
	}
	fac["duckExe"] = resolveDuckDBExe(m.baseDir)
	m.mu.Lock()
	fac["lastScanAt"] = m.lastScanAt
	fac["lastCount"] = m.lastCount
	m.mu.Unlock()
	return fac
}

func (m *CatalogManager) InitialScanIfNeeded(cfg StudioConfig) {
	rows, err := m.worker.execQueryJSON("SELECT COUNT(*) AS cnt FROM media_items")
	if err != nil {
		return
	}
	cnt := 0
	if len(rows) > 0 {
		if f, ok := rows[0]["cnt"].(float64); ok {
			cnt = int(f)
		}
	}
	if cnt == 0 {
		m.ScanDirectoriesSync(cfg)
	}
}

func (m *CatalogManager) ScanDirectoriesAsync(cfg StudioConfig) bool {
	if !m.scanning.CompareAndSwap(false, true) {
		return false
	}
	go func() {
		defer m.scanning.Store(false)
		m.runScanInternal(cfg)
	}()
	return true
}

func (m *CatalogManager) ScanDirectoriesSync(cfg StudioConfig) (int, error) {
	if !m.scanning.CompareAndSwap(false, true) {
		return 0, errors.New("既にスキャンが実行中です")
	}
	defer m.scanning.Store(false)
	return m.runScanInternal(cfg)
}

func (m *CatalogManager) runScanInternal(cfg StudioConfig) (int, error) {
	t0 := time.Now()
	roots := uniqueCleanDirs([]string{cfg.StillOutputDir, cfg.GifOutputDir, cfg.ClipOutputDir})

	// Load existing file state so unchanged files skip expensive reads
	type existingMeta struct {
		id         string
		fileSize   int64
		mtimeUnix  int64
		aiEnriched bool
	}
	existing := make(map[string]existingMeta)
	if rows, err := m.worker.execQueryJSON("SELECT id, file_path, file_size, mtime_unix, ai_enriched FROM media_items"); err == nil {
		for _, r := range rows {
			fp, _ := r["file_path"].(string)
			if fp == "" {
				continue
			}
			var sz, mt int64
			if f, ok := r["file_size"].(float64); ok {
				sz = int64(f)
			}
			if f, ok := r["mtime_unix"].(float64); ok {
				mt = int64(f)
			}
			ai, _ := r["ai_enriched"].(bool)
			id, _ := r["id"].(string)
			existing[strings.ToLower(filepath.Clean(fp))] = existingMeta{id: id, fileSize: sz, mtimeUnix: mt, aiEnriched: ai}
		}
	}

	type scanCandidate struct {
		path string
		info os.FileInfo
	}
	seenPaths := make(map[string]bool)
	var candidates []scanCandidate
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, wErr error) error {
			if wErr != nil || d == nil {
				return nil
			}
			if d.IsDir() {
				name := strings.ToLower(d.Name())
				if strings.HasPrefix(name, ".") || name == "thumbcache" || name == "sessions" {
					return filepath.SkipDir
				}
				return nil
			}
			if isTempFileName(d.Name()) {
				return nil
			}
			ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(p), "."))
			switch ext {
			case "png", "jpg", "jpeg", "webp", "gif", "mp4", "mkv", "ts":
			default:
				return nil
			}
			lowClean := strings.ToLower(filepath.Clean(p))
			if seenPaths[lowClean] {
				return nil
			}
			seenPaths[lowClean] = true

			info, iErr := d.Info()
			if iErr != nil || info.Size() == 0 {
				return nil
			}
			if prev, ok := existing[lowClean]; ok && prev.fileSize == info.Size() && prev.mtimeUnix == info.ModTime().Unix() {
				return nil
			}
			candidates = append(candidates, scanCandidate{path: p, info: info})
			return nil
		})
	}

	ops := make([]catalogOp, len(candidates))
	if len(candidates) > 0 {
		workers := 1
		if len(candidates) >= 4 {
			workers = min(8, runtime.GOMAXPROCS(0))
		}
		if workers <= 1 {
			for i, cand := range candidates {
				ops[i] = catalogOp{kind: opUpsert, rec: extractRecordFromDiskFile(cand.path, cand.info, roots)}
			}
		} else {
			jobs := make(chan int, len(candidates))
			for i := range candidates {
				jobs <- i
			}
			close(jobs)
			var wg sync.WaitGroup
			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for idx := range jobs {
						cand := candidates[idx]
						ops[idx] = catalogOp{kind: opUpsert, rec: extractRecordFromDiskFile(cand.path, cand.info, roots)}
					}
				}()
			}
			wg.Wait()
		}
	}

	// Remove missing files from catalog
	var missingIDs []string
	for lowPath, prev := range existing {
		if !seenPaths[lowPath] {
			if resolveExistingOutputPath(lowPath) == "" {
				missingIDs = append(missingIDs, prev.id)
			}
		}
	}

	for i := 0; i < len(ops); i += 128 {
		end := min(len(ops), i+128)
		if err := m.applyBatch(ops[i:end]); err != nil {
			if m.onScanDone != nil {
				m.onScanDone(len(ops), time.Since(t0).Seconds(), err)
			}
			return 0, err
		}
	}
	if len(missingIDs) > 0 {
		var sb strings.Builder
		sb.WriteString("BEGIN TRANSACTION;\n")
		for _, id := range missingIDs {
			sb.WriteString(fmt.Sprintf("DELETE FROM media_items WHERE id = %s;\n", sqlText(id)))
		}
		sb.WriteString("COMMIT;\nCHECKPOINT;")
		_ = m.worker.execStmt(sb.String())
	}

	el := time.Since(t0).Seconds()
	cnt := len(seenPaths)
	m.mu.Lock()
	m.lastScanAt = time.Now().Format("2006-01-02 15:04:05")
	m.lastCount = cnt
	m.mu.Unlock()
	if m.onScanDone != nil {
		m.onScanDone(cnt, el, nil)
	}
	return cnt, nil
}

func uniqueCleanDirs(dirs []string) []string {
	var clean []string
	seen := make(map[string]bool)
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		c := filepath.Clean(d)
		low := strings.ToLower(c)
		if seen[low] {
			continue
		}
		seen[low] = true
		if st, err := os.Stat(c); err == nil && st.IsDir() {
			clean = append(clean, c)
		}
	}
	// Remove directories that are strict subdirectories of another listed root so WalkDir visits each file once
	sort.Slice(clean, func(i, j int) bool { return len(clean[i]) < len(clean[j]) })
	var roots []string
	for _, c := range clean {
		lowC := strings.ToLower(c)
		isSub := false
		for _, r := range roots {
			lowR := strings.ToLower(r)
			if strings.HasPrefix(lowC, lowR+string(filepath.Separator)) {
				isSub = true
				break
			}
		}
		if !isSub {
			roots = append(roots, c)
		}
	}
	return roots
}

var reFileStamp = regexp.MustCompile(`^(\d{4})(\d{2})(\d{2})_(\d{2})(\d{2})(\d{2})`)

func inferProgramEpisodeFromPath(filePath string, roots []string) (program string, episode string) {
	dir := filepath.Dir(filepath.Clean(filePath))
	bestRel := ""
	bestRoot := ""
	lowDir := strings.ToLower(dir)
	for _, r := range roots {
		lowR := strings.ToLower(r)
		if lowDir == lowR || strings.HasPrefix(lowDir, lowR+string(filepath.Separator)) {
			if len(r) > len(bestRoot) {
				bestRoot = r
				rel, err := filepath.Rel(r, dir)
				if err == nil && rel != "." {
					bestRel = rel
				}
			}
		}
	}
	if bestRel == "" {
		return "", ""
	}
	parts := strings.Split(bestRel, string(filepath.Separator))
	var filtered []string
	for _, pt := range parts {
		pt = strings.TrimSpace(pt)
		if pt == "" || pt == "." {
			continue
		}
		low := strings.ToLower(pt)
		if low == "gif" || low == "clips" || low == "capture" {
			continue
		}
		if len(pt) == 10 && pt[4] == '-' && pt[7] == '-' {
			continue
		}
		filtered = append(filtered, pt)
	}
	if len(filtered) >= 2 {
		last := filtered[len(filtered)-1]
		prev := filtered[len(filtered)-2]
		if canonEp, key := NormalizeEpisodeDirName(last); key != "" || strings.HasPrefix(last, "第") {
			if canonEp != "" {
				return NormalizeProgramName(prev), canonEp
			}
			return NormalizeProgramName(prev), last
		}
		return NormalizeProgramName(last), ""
	}
	if len(filtered) == 1 {
		return NormalizeProgramName(filtered[0]), ""
	}
	return "", ""
}

func inferMediaTypeFromPathAndMeta(filePath, ext, desc, tags string) string {
	lowName := strings.ToLower(filepath.Base(filePath))
	lowFull := strings.ToLower(filePath)
	switch ext {
	case "gif":
		return "gif"
	case "mp4", "mkv", "ts":
		return "video"
	case "webp":
		if strings.Contains(tags, "WebPアニメ") || strings.Contains(lowName, "anim") || strings.Contains(lowName, "fps") || strings.Contains(lowName, "mb") {
			return "gif"
		}
		if raw, err := os.ReadFile(filePath); err == nil && bytes.Contains(raw[:min(len(raw), 128)], []byte("ANIM")) {
			return "gif"
		}
	}
	if strings.Contains(lowName, "_pano") || strings.Contains(tags, "パノラマ結合") || strings.Contains(desc, "パノラマ結合") {
		return "panorama"
	}
	if strings.Contains(lowFull, `\gif\`) && ext == "png" && !strings.Contains(tags, "静止画") {
		return "gif"
	}
	return "still"
}

var xmlUnescaper = strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&apos;", "'")

func unescapeXML(s string) string {
	if strings.IndexByte(s, '&') < 0 {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(xmlUnescaper.Replace(s))
}

func extractXMLTagInner(s, openTag, closeTag string) (string, bool) {
	pos := strings.Index(s, openTag)
	if pos < 0 {
		return "", false
	}
	rest := s[pos+len(openTag):]
	end := strings.Index(rest, closeTag)
	if end < 0 {
		return "", false
	}
	return rest[:end], true
}

func extractFirstRDFLi(s string) (string, bool) {
	pos := strings.Index(s, "<rdf:li")
	if pos < 0 {
		return "", false
	}
	rest := s[pos+len("<rdf:li"):]
	gt := strings.IndexByte(rest, '>')
	if gt < 0 {
		return "", false
	}
	body := rest[gt+1:]
	end := strings.Index(body, "</rdf:li>")
	if end < 0 {
		return "", false
	}
	return body[:end], true
}

func extractAllRDFLi(s string) []string {
	var out []string
	cur := s
	for {
		pos := strings.Index(cur, "<rdf:li")
		if pos < 0 {
			break
		}
		rest := cur[pos+len("<rdf:li"):]
		gt := strings.IndexByte(rest, '>')
		if gt < 0 {
			break
		}
		body := rest[gt+1:]
		end := strings.Index(body, "</rdf:li>")
		if end < 0 {
			break
		}
		if val := unescapeXML(body[:end]); val != "" {
			out = append(out, val)
		}
		cur = body[end+len("</rdf:li>"):]
	}
	return out
}

func parseXMPPacketFields(xmp string) (title, desc, sceneCut, isoDate string, subjects []string) {
	if inner, ok := extractXMLTagInner(xmp, "<dc:title>", "</dc:title>"); ok {
		if alt, ok2 := extractXMLTagInner(inner, "<rdf:Alt>", "</rdf:Alt>"); ok2 {
			if li, ok3 := extractFirstRDFLi(alt); ok3 {
				title = unescapeXML(li)
			}
		}
	}
	if inner, ok := extractXMLTagInner(xmp, "<dc:description>", "</dc:description>"); ok {
		if alt, ok2 := extractXMLTagInner(inner, "<rdf:Alt>", "</rdf:Alt>"); ok2 {
			if li, ok3 := extractFirstRDFLi(alt); ok3 {
				desc = unescapeXML(li)
			}
		}
	}
	if rawSc, ok := extractXMLTagInner(xmp, "<Iptc4xmpCore:Scene>", "</Iptc4xmpCore:Scene>"); ok {
		if strings.Contains(rawSc, "<rdf:li") {
			for _, val := range extractAllRDFLi(rawSc) {
				sceneCut = val
				break
			}
		} else {
			sceneCut = unescapeXML(rawSc)
		}
	}
	if rawDate, ok := extractXMLTagInner(xmp, "<xmp:CreateDate>", "</xmp:CreateDate>"); ok {
		isoDate = unescapeXML(rawDate)
	}
	if inner, ok := extractXMLTagInner(xmp, "<dc:subject>", "</dc:subject>"); ok {
		if bag, ok2 := extractXMLTagInner(inner, "<rdf:Bag>", "</rdf:Bag>"); ok2 {
			subjects = extractAllRDFLi(bag)
		}
	}
	return
}

func applyStructuredDescription(desc string, rec *CatalogRecord) {
	if desc == "" {
		return
	}
	rec.MetadataText = desc
	for _, seg := range strings.Split(desc, " | ") {
		s := strings.TrimSpace(seg)
		switch {
		case strings.HasPrefix(s, "放送局: "):
			if rec.Channel == "" {
				rec.Channel = strings.TrimSpace(strings.TrimPrefix(s, "放送局: "))
			}
		case strings.HasPrefix(s, "日時: "):
			dtStr := strings.TrimSpace(strings.TrimPrefix(s, "日時: "))
			if len(dtStr) >= 19 {
				rec.CapturedAt = dtStr[:19]
				rec.CaptureDate = dtStr[:10]
			}
		case strings.HasPrefix(s, "カットシーン: "):
			cs := strings.TrimSpace(strings.TrimPrefix(s, "カットシーン: "))
			if rec.Tags == "" {
				rec.Tags = cs
			}
			parts := strings.Split(cs, ",")
			if len(parts) > 0 && rec.SceneCut == "" {
				rec.SceneCut = strings.TrimSpace(parts[0])
			}
		case strings.HasPrefix(s, "内容: "):
			note := strings.TrimSpace(strings.TrimPrefix(s, "内容: "))
			if idx := strings.Index(note, " / 文字: "); idx >= 0 {
				rec.SceneNote = strings.TrimSpace(note[:idx])
				rec.OCRText = strings.TrimSpace(note[idx+len(" / 文字: "):])
			} else {
				rec.SceneNote = note
			}
		case strings.HasPrefix(s, "番組情報: "):
			rec.EventRaw = strings.TrimSpace(strings.TrimPrefix(s, "番組情報: "))
		}
	}
}

func extractRecordFromDiskFile(filePath string, info os.FileInfo, roots []string) CatalogRecord {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(filePath), "."))
	dt := info.ModTime().In(time.Local)
	if m := reFileStamp.FindStringSubmatch(filepath.Base(filePath)); len(m) == 7 {
		if parsed, err := time.ParseInLocation("20060102_150405", m[1]+m[2]+m[3]+"_"+m[4]+m[5]+m[6], time.Local); err == nil {
			dt = parsed
		}
	}

	progDir, epDir := inferProgramEpisodeFromPath(filePath, roots)
	rec := CatalogRecord{
		ID:          CanonicalFileID(filePath),
		FilePath:    filepath.Clean(filePath),
		FileName:    filepath.Base(filePath),
		Ext:         ext,
		CapturedAt:  dt.Format("2006-01-02 15:04:05"),
		CaptureDate: dt.Format("2006-01-02"),
		Program:     progDir,
		Episode:     epDir,
		FileSize:    info.Size(),
		MtimeUnix:   info.ModTime().Unix(),
	}

	switch ext {
	case "png":
		extractPNGMeta(filePath, &rec)
	case "jpg", "jpeg":
		extractJPEGMeta(filePath, &rec)
	case "webp":
		extractWebPMeta(filePath, &rec)
	case "gif":
		extractGIFMeta(filePath, &rec)
	case "mp4", "mkv", "ts":
		extractVideoMetaFFprobe(filePath, &rec)
	}

	// Refine Program/Episode from EventRaw if path was flat
	if rec.Program == "" && rec.EventRaw != "" {
		p, e := ParseProgramAndEpisode(rec.EventRaw, rec.Channel)
		if p != "" {
			rec.Program = p
		}
		if rec.Episode == "" && e != "" {
			rec.Episode = e
		}
	}

	rec.MediaType = inferMediaTypeFromPathAndMeta(filePath, ext, rec.MetadataText, rec.Tags)
	return rec
}

func extractPNGMeta(filePath string, rec *CatalogRecord) {
	f, err := os.Open(filePath)
	if err != nil {
		return
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 32*1024)
	var hdr [8]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil || string(hdr[:]) != "\x89PNG\r\n\x1a\n" {
		return
	}
	fileOff := int64(8)
	var xmp, desc, title, kw, author, ctime string
	var bufLen [8]byte
	var chunkBuf []byte
	for {
		if _, err := io.ReadFull(br, bufLen[:]); err != nil {
			break
		}
		fileOff += 8
		length := binary.BigEndian.Uint32(bufLen[:4])
		ctype := string(bufLen[4:8])
		if ctype == "IDAT" || ctype == "IEND" || length > 4*1024*1024 {
			if ctype == "IDAT" {
				if xmp != "" || desc != "" || title != "" {
					break
				}
				// Metadata chunks written by metadata.go live before IDAT; seek directly past pixel data
				fileOff += int64(length) + 4
				if _, sErr := f.Seek(fileOff, io.SeekStart); sErr != nil {
					break
				}
				br.Reset(f)
				continue
			}
			break
		}
		need := int(length) + 4
		if cap(chunkBuf) < need {
			chunkBuf = make([]byte, need)
		}
		data := chunkBuf[:need]
		if _, err := io.ReadFull(br, data); err != nil {
			break
		}
		fileOff += int64(need)
		chunk := data[:length]
		switch ctype {
		case "IHDR":
			if len(chunk) >= 8 {
				rec.Width = int(binary.BigEndian.Uint32(chunk[0:4]))
				rec.Height = int(binary.BigEndian.Uint32(chunk[4:8]))
			}
		case "iTXt":
			if nul := bytes.IndexByte(chunk, 0); nul > 0 && nul+4 < len(chunk) {
				key := string(chunk[:nul])
				rest := chunk[nul+3:]
				if n1 := bytes.IndexByte(rest, 0); n1 >= 0 {
					rest = rest[n1+1:]
					if n2 := bytes.IndexByte(rest, 0); n2 >= 0 {
						val := strings.TrimSpace(string(rest[n2+1:]))
						switch key {
						case "XML:com.adobe.xmp":
							xmp = val
						case "Title":
							title = val
						case "Description":
							desc = val
						case "Keywords":
							kw = val
						case "Author":
							author = val
						case "Creation Time":
							ctime = val
						}
					}
				}
			}
		case "tEXt":
			if nul := bytes.IndexByte(chunk, 0); nul > 0 {
				key := string(chunk[:nul])
				val := strings.TrimSpace(string(chunk[nul+1:]))
				switch key {
				case "Description":
					if desc == "" {
						desc = val
					}
				case "Title":
					if title == "" {
						title = val
					}
				}
			}
		}
	}
	if xmp != "" {
		xt, xd, xsc, xdt, subs := parseXMPPacketFields(xmp)
		if desc == "" {
			desc = xd
		}
		if title == "" {
			title = xt
		}
		if rec.SceneCut == "" {
			rec.SceneCut = xsc
		}
		if len(subs) > 0 && rec.Tags == "" {
			rec.Tags = strings.Join(subs, ", ")
		}
		if xdt != "" && len(xdt) >= 19 {
			rec.CapturedAt = strings.Replace(xdt[:19], "T", " ", 1)
			rec.CaptureDate = rec.CapturedAt[:10]
		}
	}
	if rec.Channel == "" && author != "" {
		rec.Channel = author
	}
	if rec.Tags == "" && kw != "" {
		rec.Tags = kw
	}
	if ctime != "" && len(ctime) >= 19 {
		rec.CapturedAt = strings.Replace(ctime[:19], "T", " ", 1)
		rec.CaptureDate = rec.CapturedAt[:10]
	}
	applyStructuredDescription(desc, rec)
	if rec.MetadataText == "" && title != "" {
		rec.MetadataText = title
	}
}

func extractJPEGMeta(filePath string, rec *CatalogRecord) {
	if f, err := os.Open(filePath); err == nil {
		if cfg, _, err := image.DecodeConfig(f); err == nil {
			rec.Width, rec.Height = cfg.Width, cfg.Height
		}
		_ = f.Close()
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return
	}
	if idx := bytes.Index(raw, []byte("<x:xmpmeta")); idx >= 0 {
		end := bytes.Index(raw[idx:], []byte("</x:xmpmeta>"))
		if end > 0 {
			xmp := string(raw[idx : idx+end+12])
			xt, xd, xsc, xdt, subs := parseXMPPacketFields(xmp)
			if xsc != "" {
				rec.SceneCut = xsc
			}
			if len(subs) > 0 {
				rec.Tags = strings.Join(subs, ", ")
			}
			if xdt != "" && len(xdt) >= 19 {
				rec.CapturedAt = strings.Replace(xdt[:19], "T", " ", 1)
				rec.CaptureDate = rec.CapturedAt[:10]
			}
			applyStructuredDescription(xd, rec)
			if rec.MetadataText == "" && xt != "" {
				rec.MetadataText = xt
			}
		}
	}
}

func extractWebPMeta(filePath string, rec *CatalogRecord) {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return
	}
	if idx := bytes.Index(raw, []byte("<x:xmpmeta")); idx >= 0 {
		end := bytes.Index(raw[idx:], []byte("</x:xmpmeta>"))
		if end > 0 {
			xmp := string(raw[idx : idx+end+12])
			xt, xd, xsc, xdt, subs := parseXMPPacketFields(xmp)
			if xsc != "" {
				rec.SceneCut = xsc
			}
			if len(subs) > 0 {
				rec.Tags = strings.Join(subs, ", ")
			}
			if xdt != "" && len(xdt) >= 19 {
				rec.CapturedAt = strings.Replace(xdt[:19], "T", " ", 1)
				rec.CaptureDate = rec.CapturedAt[:10]
			}
			applyStructuredDescription(xd, rec)
			if rec.MetadataText == "" && xt != "" {
				rec.MetadataText = xt
			}
		}
	}
	if p, err := ProbeMedia(filePath, 0, 0); err == nil {
		rec.Width = p.DisplayWidth
		rec.Height = p.DisplayHeight
		rec.DurationSec = p.Duration
	}
}

func extractGIFMeta(filePath string, rec *CatalogRecord) {
	raw, err := os.ReadFile(filePath)
	if err != nil || len(raw) < 14 {
		return
	}
	rec.Width = int(binary.LittleEndian.Uint16(raw[6:8]))
	rec.Height = int(binary.LittleEndian.Uint16(raw[8:10]))

	comments, xmpBlock := extractGIFMetadataBlocks(raw)
	if len(comments) > 2 && comments[0] == 0x21 && comments[1] == 0xFE {
		var cb bytes.Buffer
		p := 2
		for p < len(comments) {
			if p >= len(comments) {
				break
			}
			if comments[p] == 0x21 && p+1 < len(comments) && comments[p+1] == 0xFE {
				p += 2
				continue
			}
			sz := int(comments[p])
			p++
			if sz == 0 {
				cb.WriteByte(' ')
				continue
			}
			end := min(len(comments), p+sz)
			cb.Write(comments[p:end])
			p = end
		}
		cmtStr := strings.TrimSpace(cb.String())
		if strings.Contains(cmtStr, " | ") {
			applyStructuredDescription(cmtStr, rec)
		} else if cmtStr != "" {
			rec.MetadataText = cmtStr
		}
	}
	if len(xmpBlock) > 0 {
		if idx := bytes.Index(xmpBlock, []byte("<x:xmpmeta")); idx >= 0 {
			if end := bytes.Index(xmpBlock[idx:], []byte("</x:xmpmeta>")); end > 0 {
				_, xd, xsc, xdt, subs := parseXMPPacketFields(string(xmpBlock[idx : idx+end+12]))
				if rec.SceneCut == "" {
					rec.SceneCut = xsc
				}
				if rec.Tags == "" && len(subs) > 0 {
					rec.Tags = strings.Join(subs, ", ")
				}
				if xdt != "" && len(xdt) >= 19 {
					rec.CapturedAt = strings.Replace(xdt[:19], "T", " ", 1)
					rec.CaptureDate = rec.CapturedAt[:10]
				}
				if rec.MetadataText == "" {
					applyStructuredDescription(xd, rec)
				}
			}
		}
	}
	// Quick GIF frame count estimate (0x2C image descriptors outside metadata)
	pos := 13
	if raw[10]&0x80 != 0 {
		pos += 3 * (1 << ((raw[10] & 0x07) + 1))
	}
	frames := 0
	for pos < len(raw) {
		b := raw[pos]
		if b == 0x3B {
			break
		}
		if b == 0x2C {
			frames++
			if pos+10 > len(raw) {
				break
			}
			pk := raw[pos+9]
			pos += 10
			if pk&0x80 != 0 {
				pos += 3 * (1 << ((pk & 0x07) + 1))
			}
			if pos < len(raw) {
				pos++
			}
			pos = skipGIFSubBlocks(raw, pos)
		} else if b == 0x21 {
			if pos+2 >= len(raw) {
				break
			}
			pos += 2
			pos = skipGIFSubBlocks(raw, pos)
		} else {
			break
		}
	}
	rec.FrameCount = frames
}

func extractVideoMetaFFprobe(filePath string, rec *CatalogRecord) {
	cmd := exec.Command(
		ffprobeExe(), "-v", "quiet",
		"-print_format", "json",
		"-show_format", "-show_streams",
		filePath,
	)
	hideCmdWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return
	}
	var parsed struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
			Width     int    `json:"width"`
			Height    int    `json:"height"`
		} `json:"streams"`
		Format struct {
			Duration string            `json:"duration"`
			Tags     map[string]string `json:"tags"`
		} `json:"format"`
	}
	if json.Unmarshal(out, &parsed) != nil {
		return
	}
	for _, s := range parsed.Streams {
		if s.CodecType == "video" && s.Width > 0 {
			rec.Width = s.Width
			rec.Height = s.Height
			break
		}
	}
	if d, err := strconv.ParseFloat(parsed.Format.Duration, 64); err == nil {
		rec.DurationSec = d
	}
	for k, v := range parsed.Format.Tags {
		switch strings.ToLower(k) {
		case "comment", "description":
			if strings.Contains(v, " | ") {
				applyStructuredDescription(v, rec)
			} else if rec.SceneNote == "" {
				rec.SceneNote = v
			}
		case "title":
			if rec.MetadataText == "" {
				rec.MetadataText = v
			}
		}
	}
}

func EnsureThumbnail(rec *CatalogRecord, tempDir string) (string, error) {
	if rec == nil || rec.FilePath == "" {
		return "", errors.New("invalid record")
	}
	cacheDir := filepath.Join(tempDir, "ThumbCache")
	_ = os.MkdirAll(cacheDir, 0755)
	thumbPath := filepath.Join(cacheDir, fmt.Sprintf("%s_%d.jpg", rec.ID, rec.MtimeUnix))
	if st, err := os.Stat(thumbPath); err == nil && st.Size() > 100 {
		return thumbPath, nil
	}

	srcPath := resolveExistingOutputPath(rec.FilePath)
	if srcPath == "" {
		return "", os.ErrNotExist
	}
	tmpThumb := filepath.Join(cacheDir, tempFilePrefix+filepath.Base(thumbPath))
	ext := strings.ToLower(rec.Ext)
	if ext == "png" || ext == "jpg" || ext == "jpeg" || ext == "gif" {
		if f, err := os.Open(srcPath); err == nil {
			img, _, dErr := image.Decode(f)
			_ = f.Close()
			if dErr == nil && img != nil {
				scaled := resizeThumbNearest(img, 360)
				if outF, oErr := os.Create(tmpThumb); oErr == nil {
					eErr := jpeg.Encode(outF, scaled, &jpeg.Options{Quality: 84})
					_ = outF.Close()
					if eErr == nil {
						if renameWithRetry(tmpThumb, thumbPath) == nil {
							return thumbPath, nil
						}
					}
					_ = os.Remove(tmpThumb)
				}
			}
		}
	}

	// Video, WebP, or Go-decode fallback -> FFmpeg single-frame thumbnail
	args := []string{}
	if ext == "mp4" || ext == "mkv" || ext == "ts" {
		seek := 0.5
		if rec.DurationSec > 4.0 {
			seek = 2.0
		} else if rec.DurationSec > 0.5 {
			seek = rec.DurationSec * 0.25
		}
		args = append(args, "-ss", fmt.Sprintf("%.3f", seek))
	}
	args = append(args,
		"-i", srcPath,
		"-frames:v", "1",
		"-vf", "scale=360:-2:flags=lanczos",
		"-q:v", "4",
		"-an", "-sn",
		tmpThumb,
	)
	if err := runFFmpeg(args...); err != nil {
		_ = os.Remove(tmpThumb)
		return "", err
	}
	if err := renameWithRetry(tmpThumb, thumbPath); err != nil {
		_ = os.Remove(tmpThumb)
		return "", err
	}
	return thumbPath, nil
}

func resizeThumbNearest(img image.Image, maxW int) image.Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= maxW || w <= 0 || h <= 0 {
		return img
	}
	nw := maxW
	nh := max(2, (h*nw)/w)
	dst := image.NewNRGBA(image.Rect(0, 0, nw, nh))
	xOffs := make([]int, nw)
	for x := 0; x < nw; x++ {
		xOffs[x] = b.Min.X + (x*w)/nw
	}
	switch src := img.(type) {
	case *image.NRGBA:
		for y := 0; y < nh; y++ {
			sy := b.Min.Y + (y*h)/nh
			sRow := (sy - src.Rect.Min.Y) * src.Stride
			dRow := y * dst.Stride
			for x := 0; x < nw; x++ {
				so := sRow + (xOffs[x]-src.Rect.Min.X)*4
				do := dRow + x*4
				dst.Pix[do] = src.Pix[so]
				dst.Pix[do+1] = src.Pix[so+1]
				dst.Pix[do+2] = src.Pix[so+2]
				dst.Pix[do+3] = src.Pix[so+3]
			}
		}
		return dst
	case *image.RGBA:
		for y := 0; y < nh; y++ {
			sy := b.Min.Y + (y*h)/nh
			sRow := (sy - src.Rect.Min.Y) * src.Stride
			dRow := y * dst.Stride
			for x := 0; x < nw; x++ {
				so := sRow + (xOffs[x]-src.Rect.Min.X)*4
				do := dRow + x*4
				a := src.Pix[so+3]
				if a == 255 {
					dst.Pix[do] = src.Pix[so]
					dst.Pix[do+1] = src.Pix[so+1]
					dst.Pix[do+2] = src.Pix[so+2]
					dst.Pix[do+3] = 255
				} else if a == 0 {
					dst.Pix[do] = 0
					dst.Pix[do+1] = 0
					dst.Pix[do+2] = 0
					dst.Pix[do+3] = 0
				} else {
					au := uint32(a)
					half := au / 2
					dst.Pix[do] = uint8(min(uint32(255), (uint32(src.Pix[so])*255+half)/au))
					dst.Pix[do+1] = uint8(min(uint32(255), (uint32(src.Pix[so+1])*255+half)/au))
					dst.Pix[do+2] = uint8(min(uint32(255), (uint32(src.Pix[so+2])*255+half)/au))
					dst.Pix[do+3] = a
				}
			}
		}
		return dst
	case *image.YCbCr:
		for y := 0; y < nh; y++ {
			sy := b.Min.Y + (y*h)/nh
			dRow := y * dst.Stride
			for x := 0; x < nw; x++ {
				sx := xOffs[x]
				yi := src.YOffset(sx, sy)
				ci := src.COffset(sx, sy)
				rr, gg, bb := color.YCbCrToRGB(src.Y[yi], src.Cb[ci], src.Cr[ci])
				do := dRow + x*4
				dst.Pix[do] = rr
				dst.Pix[do+1] = gg
				dst.Pix[do+2] = bb
				dst.Pix[do+3] = 255
			}
		}
		return dst
	}
	for y := 0; y < nh; y++ {
		sy := b.Min.Y + (y*h)/nh
		for x := 0; x < nw; x++ {
			dst.Set(x, y, img.At(xOffs[x], sy))
		}
	}
	return dst
}

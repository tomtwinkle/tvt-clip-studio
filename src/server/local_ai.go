package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

type LocalAIAnalysis struct {
	Caption      string   `json:"caption"`
	CutType      string   `json:"cutType"`
	Tags         []string `json:"tags"`
	Characters   []string `json:"characters,omitempty"`
	WebSources   []string `json:"webSources,omitempty"`
	OCR          string   `json:"ocr"`
	Model        string   `json:"model"`
	ElapsedSec   float64  `json:"elapsedSec"`
	MetadataText string   `json:"metadataText,omitempty"`
}

type AIEnrichJob struct {
	FilePath       string
	Ext            string
	Channel        string
	Event          string
	DT             time.Time
	Width          int
	Height         int
	CutType        string
	SceneNote      string
	Dialogue       string
	RangeText      string
	BaseVisualTags []string
	UserTags       []string
	TimeSec        *float64
	IsLive         bool
	InstanceID     int
	StagedTemp     bool
}

type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.max <= 0 {
		return len(p), nil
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

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

type LocalAIManager struct {
	baseDir    string
	cfg        StudioConfig
	mu         sync.Mutex
	inferMu    sync.Mutex
	cmd        *exec.Cmd
	port       int
	running    bool
	lastUsed   time.Time
	queue      chan AIEnrichJob
	stopCh     chan struct{}
	wg         sync.WaitGroup
	stopped    bool
	onComplete       func(AIEnrichJob, LocalAIAnalysis)
	onFinalized      func(instID int, filePath string, sizeBytes int64)
	gate             *CapturePriorityGate
	enhancePendingFn func() bool
	// inflight / recentDone track save-time enrichment jobs (keyed by CanonicalFileID)
	// so the library backfill never analyzes the same file twice in parallel.
	inflight   map[string]bool
	recentDone map[string]time.Time
}

// recentDoneTTL is how long a file analyzed by a save-time job is hidden from the
// library backfill (covers the gap until the async catalog writer flags ai_enriched).
const recentDoneTTL = 10 * time.Minute

func NewLocalAIManager(baseDir string, cfg StudioConfig, onComplete func(AIEnrichJob, LocalAIAnalysis)) *LocalAIManager {
	m := &LocalAIManager{
		baseDir:    baseDir,
		cfg:        cfg,
		queue:      make(chan AIEnrichJob, 64),
		stopCh:     make(chan struct{}),
		onComplete: onComplete,
		inflight:   make(map[string]bool),
		recentDone: make(map[string]time.Time),
	}
	m.wg.Add(2)
	go m.workerLoop()
	go m.reaperLoop()
	return m
}

func (m *LocalAIManager) SetCaptureGate(g *CapturePriorityGate, enhancePendingFn func() bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.gate = g
	m.enhancePendingFn = enhancePendingFn
	m.mu.Unlock()
}

func (m *LocalAIManager) SetOnFinalized(fn func(instID int, filePath string, sizeBytes int64)) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.onFinalized = fn
	m.mu.Unlock()
}

func (m *LocalAIManager) UpdateConfig(cfg StudioConfig) {
	m.mu.Lock()
	prevMode := m.cfg.LocalAIMode
	prevModel := m.cfg.LocalAIModel
	m.cfg = cfg
	needRestart := m.running && (cfg.LocalAIMode != prevMode || cfg.LocalAIModel != prevModel)
	if needRestart {
		m.stopProcessLocked()
	}
	m.mu.Unlock()
}

func (m *LocalAIManager) Stop() {
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return
	}
	m.stopped = true
	close(m.stopCh)
	m.stopProcessLocked()
	m.mu.Unlock()
	m.wg.Wait()
	for {
		select {
		case job := <-m.queue:
			if job.StagedTemp {
				_, _, _ = finalizeTempOutput(job.FilePath)
			}
			m.finishJob(job.FilePath)
		default:
			return
		}
	}
}

func (m *LocalAIManager) stopProcessLocked() {
	if m.cmd != nil && m.cmd.Process != nil {
		_ = m.cmd.Process.Kill()
		_, _ = m.cmd.Process.Wait()
	}
	m.cmd = nil
	m.running = false
	m.port = 0
}

func (m *LocalAIManager) reaperLoop() {
	defer m.wg.Done()
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-t.C:
			m.mu.Lock()
			idleSec := m.cfg.LocalAIIdleSec
			if idleSec < 30 {
				idleSec = 180
			}
			if m.running && time.Since(m.lastUsed) > time.Duration(idleSec)*time.Second {
				logMsg("[local-ai] Auto-stopping idle llama-server after %ds to free VRAM", idleSec)
				m.stopProcessLocked()
			}
			m.mu.Unlock()
		}
	}
}

func (m *LocalAIManager) workerLoop() {
	defer m.wg.Done()
	for {
		select {
		case <-m.stopCh:
			return
		case job := <-m.queue:
			m.mu.Lock()
			gate := m.gate
			enhPending := m.enhancePendingFn
			m.mu.Unlock()
			for {
				if !gate.WaitUntilQuiet(m.stopCh) {
					return
				}
				if enhPending == nil || !enhPending() {
					break
				}
				select {
				case <-m.stopCh:
					return
				case <-time.After(200 * time.Millisecond):
				}
			}
			m.enrichFile(job)
		}
	}
}

func (m *LocalAIManager) EnqueueEnrich(job AIEnrichJob) bool {
	m.mu.Lock()
	stopped := m.stopped
	cfg := m.cfg
	m.mu.Unlock()
	if stopped || !cfg.EmbedSearchMetadata || !cfg.AutoLocalAIMetadata || cfg.LocalAIMode == "off" || !m.backendAvailable(cfg) {
		return false
	}
	if strings.TrimSpace(job.FilePath) == "" {
		return false
	}
	id := CanonicalFileID(job.FilePath)
	m.mu.Lock()
	m.inflight[id] = true
	m.mu.Unlock()
	select {
	case m.queue <- job:
		return true
	default:
		m.mu.Lock()
		delete(m.inflight, id)
		m.mu.Unlock()
		logMsg("[local-ai] Enrichment queue full; skipped %s", filepath.Base(job.FilePath))
		return false
	}
}

func (m *LocalAIManager) finishJob(filePath string) {
	id := CanonicalFileID(filePath)
	now := time.Now()
	m.mu.Lock()
	delete(m.inflight, id)
	m.recentDone[id] = now
	for k, t := range m.recentDone {
		if now.Sub(t) > recentDoneTTL {
			delete(m.recentDone, k)
		}
	}
	m.mu.Unlock()
}

// backendAvailable reports whether the configured backend can be used without
// trying (and failing) to spawn llama-server.
func (m *LocalAIManager) backendAvailable(cfg StudioConfig) bool {
	switch strings.TrimSpace(cfg.LocalAIMode) {
	case "off":
		return false
	case "openai_api":
		return strings.TrimSpace(cfg.LocalAIEndpoint) != ""
	default:
		if resolveLlamaServerExe(m.baseDir) == "" {
			return false
		}
		modPath, mmPath := resolveVLMModels(m.baseDir, cfg.LocalAIModel)
		return modPath != "" && mmPath != ""
	}
}

// AutoAnalyzeEnabled is true when automatic AI metadata is switched on and the
// LLM backend is actually usable.
func (m *LocalAIManager) AutoAnalyzeEnabled() bool {
	m.mu.Lock()
	stopped := m.stopped
	cfg := m.cfg
	m.mu.Unlock()
	if stopped || !cfg.AutoLocalAIMetadata {
		return false
	}
	return m.backendAvailable(cfg)
}

// HasPendingJobs reports whether save-time enrichment jobs are queued or running;
// those always take priority over the library backfill.
func (m *LocalAIManager) HasPendingJobs() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.queue) > 0 || len(m.inflight) > 0
}

// IsTrackedBySaveJob reports whether a save-time job is handling (or just handled)
// the file with the given catalog id.
func (m *LocalAIManager) IsTrackedBySaveJob(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.inflight[id] {
		return true
	}
	if t, ok := m.recentDone[id]; ok && time.Since(t) <= recentDoneTTL {
		return true
	}
	return false
}

func resolveLlamaServerExe(baseDir string) string {
	candidates := []string{
		filepath.Join(baseDir, "Tools", "llama-server.exe"),
		filepath.Join(os.Getenv("USERPROFILE"), "scoop", "apps", "llama.cpp-cu124", "current", "llama-server.exe"),
		filepath.Join(os.Getenv("USERPROFILE"), "scoop", "shims", "llama-server.exe"),
	}
	if p, err := exec.LookPath("llama-server.exe"); err == nil {
		candidates = append([]string{p}, candidates...)
	} else if p, err := exec.LookPath("llama-server"); err == nil {
		candidates = append([]string{p}, candidates...)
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

func resolveVLMModels(baseDir, preferredModel string) (modelPath string, mmprojPath string) {
	vlmDir := filepath.Join(baseDir, "Tools", "models", "vlm")
	entries, err := os.ReadDir(vlmDir)
	if err != nil {
		return "", ""
	}
	var models []string
	var mmprojs []string
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		low := strings.ToLower(name)
		if !strings.HasSuffix(low, ".gguf") || strings.HasSuffix(low, ".part") {
			continue
		}
		info, err := ent.Info()
		if err != nil || info.Size() < 30*1024*1024 {
			continue
		}
		full := filepath.Join(vlmDir, name)
		if strings.HasPrefix(low, "mmproj") || strings.Contains(low, "mmproj") {
			mmprojs = append(mmprojs, full)
		} else {
			models = append(models, full)
		}
	}
	if len(models) == 0 {
		return "", ""
	}
	if pref := strings.TrimSpace(preferredModel); pref != "" {
		if filepath.IsAbs(pref) {
			if st, err := os.Stat(pref); err == nil && !st.IsDir() {
				modelPath = pref
			}
		} else {
			for _, cand := range models {
				if strings.EqualFold(filepath.Base(cand), pref) {
					modelPath = cand
					break
				}
			}
		}
	}
	if modelPath == "" {
		modelPath = models[0]
	}

	// Pick matching mmproj (prefer Q8_0 over F16 if both exist)
	baseLow := strings.ToLower(filepath.Base(modelPath))
	scoreMM := func(p string) int {
		low := strings.ToLower(filepath.Base(p))
		s := 0
		if strings.Contains(baseLow, "qwen3") && strings.Contains(low, "qwen3") {
			s += 20
		} else if strings.Contains(baseLow, "qwen2.5") && strings.Contains(low, "qwen2.5") {
			s += 20
		}
		if strings.Contains(low, "q8_0") {
			s += 5
		} else if strings.Contains(low, "f16") {
			s += 3
		}
		return s
	}
	bestScore := -1
	for _, mm := range mmprojs {
		sc := scoreMM(mm)
		if sc > bestScore {
			bestScore = sc
			mmprojPath = mm
		}
	}
	return modelPath, mmprojPath
}

func pickFreeLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func (m *LocalAIManager) Status() map[string]any {
	m.mu.Lock()
	cfg := m.cfg
	running := m.running
	port := m.port
	qLen := len(m.queue)
	m.mu.Unlock()

	mode := strings.TrimSpace(cfg.LocalAIMode)
	if mode == "" {
		mode = "llama_server"
	}
	exe := resolveLlamaServerExe(m.baseDir)
	modPath, mmPath := resolveVLMModels(m.baseDir, cfg.LocalAIModel)
	available := false
	endpoint := ""
	switch mode {
	case "llama_server":
		available = exe != "" && modPath != "" && mmPath != ""
		if running && port > 0 {
			endpoint = fmt.Sprintf("http://127.0.0.1:%d/v1", port)
		}
	case "openai_api":
		endpoint = strings.TrimSpace(cfg.LocalAIEndpoint)
		available = endpoint != ""
	}
	return map[string]any{
		"ok":                  true,
		"mode":                mode,
		"available":           available,
		"running":             running,
		"endpoint":            endpoint,
		"model":               filepath.Base(modPath),
		"modelExists":         modPath != "" && mmPath != "",
		"autoLocalAIMetadata": cfg.AutoLocalAIMetadata,
		"idleSec":             cfg.LocalAIIdleSec,
		"queueLen":            qLen,
	}
}

func (m *LocalAIManager) ensureBackend() (endpoint string, modelName string, err error) {
	m.mu.Lock()
	cfg := m.cfg
	if m.stopped {
		m.mu.Unlock()
		return "", "", errors.New("local AI manager stopped")
	}
	mode := strings.TrimSpace(cfg.LocalAIMode)
	if mode == "" {
		mode = "llama_server"
	}
	if mode == "off" {
		m.mu.Unlock()
		return "", "", errors.New("ローカルAIメタデータは無効です")
	}
	if mode == "openai_api" {
		ep := strings.TrimRight(strings.TrimSpace(cfg.LocalAIEndpoint), "/")
		m.lastUsed = time.Now()
		m.mu.Unlock()
		if ep == "" {
			return "", "", errors.New("LocalAIEndpoint が設定されていません")
		}
		if !strings.HasSuffix(ep, "/v1") && !strings.Contains(ep, "/v1/") {
			ep += "/v1"
		}
		mod := strings.TrimSpace(cfg.LocalAIModel)
		if mod == "" {
			mod = "qwen3-vl"
		}
		return ep, mod, nil
	}

	// Managed llama-server mode
	if m.running && m.cmd != nil && m.cmd.Process != nil && m.port > 0 {
		// Verify process hasn't exited
		if m.cmd.ProcessState == nil || !m.cmd.ProcessState.Exited() {
			ep := fmt.Sprintf("http://127.0.0.1:%d/v1", m.port)
			m.lastUsed = time.Now()
			mod := filepath.Base(cfg.LocalAIModel)
			m.mu.Unlock()
			if checkHealth(fmt.Sprintf("http://127.0.0.1:%d/health", m.port), 600*time.Millisecond) {
				return ep, mod, nil
			}
			m.mu.Lock()
			m.stopProcessLocked()
		}
	}

	exe := resolveLlamaServerExe(m.baseDir)
	if exe == "" {
		m.mu.Unlock()
		return "", "", errors.New("llama-server.exe が見つかりません")
	}
	modPath, mmPath := resolveVLMModels(m.baseDir, cfg.LocalAIModel)
	if modPath == "" || mmPath == "" {
		m.mu.Unlock()
		return "", "", errors.New(`VLMモデルまたはmmprojが見つかりません (Tools\models\vlm)`)
	}
	port, pErr := pickFreeLoopbackPort()
	if pErr != nil {
		m.mu.Unlock()
		return "", "", pErr
	}

	cmd := exec.Command(
		exe,
		"-m", modPath,
		"--mmproj", mmPath,
		"--host", "127.0.0.1",
		"--port", fmt.Sprintf("%d", port),
		"-ngl", "99",
		"-c", "4096",
		"--flash-attn", "on",
		"--image-max-tokens", "512",
		"--no-webui",
	)
	hideCmdWindow(cmd)
	errBuf := &tailBuffer{max: 16384}
	cmd.Stdout = io.Discard
	cmd.Stderr = errBuf
	if sErr := cmd.Start(); sErr != nil {
		m.mu.Unlock()
		return "", "", fmt.Errorf("llama-server起動失敗: %w", sErr)
	}
	m.cmd = cmd
	m.port = port
	m.running = true
	m.lastUsed = time.Now()
	m.mu.Unlock()

	healthURL := fmt.Sprintf("http://127.0.0.1:%d/health", port)
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		stopped := m.stopped
		m.mu.Unlock()
		if stopped {
			return "", "", errors.New("local AI manager stopped during startup")
		}
		if checkHealth(healthURL, 800*time.Millisecond) {
			logMsg("[local-ai] llama-server ready on 127.0.0.1:%d (model=%s)", port, filepath.Base(modPath))
			m.mu.Lock()
			m.lastUsed = time.Now()
			m.mu.Unlock()
			return fmt.Sprintf("http://127.0.0.1:%d/v1", port), filepath.Base(modPath), nil
		}
		time.Sleep(250 * time.Millisecond)
	}

	m.mu.Lock()
	m.stopProcessLocked()
	m.mu.Unlock()
	msg := strings.TrimSpace(errBuf.String())
	if len(msg) > 300 {
		msg = msg[len(msg)-300:]
	}
	return "", "", fmt.Errorf("llama-server 起動タイムアウト: %s", msg)
}

func checkHealth(url string, timeout time.Duration) bool {
	c := &http.Client{Timeout: timeout}
	resp, err := c.Get(url)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode == 200
}

func resizeForVision(img image.Image, maxDim int) image.Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= maxDim && h <= maxDim {
		return img
	}
	scale := float64(maxDim) / float64(max(w, h))
	nw := max(32, int(math.Round(float64(w)*scale)))
	nh := max(32, int(math.Round(float64(h)*scale)))
	dst := image.NewNRGBA(image.Rect(0, 0, nw, nh))
	for y := 0; y < nh; y++ {
		sy := b.Min.Y + (y*h)/nh
		for x := 0; x < nw; x++ {
			sx := b.Min.X + (x*w)/nw
			dst.Set(x, y, img.At(sx, sy))
		}
	}
	return dst
}

var (
	reThinkTag          = regexp.MustCompile(`(?s)<think>.*?</think>`)
	reCodeFence         = regexp.MustCompile("(?s)^```(?:json)?\\s*(.*?)\\s*```$")
	errVLMResponseParse = errors.New("invalid chat completion response")
)

type vlmHTTPError struct {
	statusCode int
	body       string
}

func (e *vlmHTTPError) Error() string {
	return fmt.Sprintf("HTTP %d: %s", e.statusCode, e.body)
}

func extractJSONObject(raw string) string {
	clean := strings.TrimSpace(reThinkTag.ReplaceAllString(raw, ""))
	if m := reCodeFence.FindStringSubmatch(clean); len(m) == 2 {
		clean = strings.TrimSpace(m[1])
	}
	if i0, i1 := strings.IndexByte(clean, '{'), strings.LastIndexByte(clean, '}'); i0 >= 0 && i1 > i0 {
		clean = clean[i0 : i1+1]
	}
	return clean
}

func postVLMChatCompletion(endpoint, modelName, systemPrompt string, userContent any, temperature float64, maxTokens int, timeout time.Duration, maxRespBytes int64) (content string, respModel string, err error) {
	reqBody := map[string]any{
		"model": modelName,
		"messages": []map[string]any{
			{
				"role":    "system",
				"content": systemPrompt,
			},
			{
				"role":    "user",
				"content": userContent,
			},
		},
		"temperature": temperature,
		"max_tokens":  maxTokens,
		"chat_template_kwargs": map[string]any{
			"enable_thinking": false,
		},
	}
	b, _ := json.Marshal(reqBody)
	client := &http.Client{Timeout: timeout}
	resp, err := client.Post(endpoint+"/chat/completions", "application/json", bytes.NewReader(b))
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", &vlmHTTPError{statusCode: resp.StatusCode, body: strings.TrimSpace(string(respBytes))}
	}
	var chatResp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Model string `json:"model"`
	}
	if err := json.Unmarshal(respBytes, &chatResp); err != nil || len(chatResp.Choices) == 0 {
		return "", "", errVLMResponseParse
	}
	return chatResp.Choices[0].Message.Content, chatResp.Model, nil
}

// mergeUniqueTags trims, skips empties, and deduplicates tags across groups preserving first-seen order.
func mergeUniqueTags(groups ...[]string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, g := range groups {
		for _, raw := range g {
			tg := strings.TrimSpace(raw)
			if tg != "" && !seen[tg] {
				seen[tg] = true
				out = append(out, tg)
			}
		}
	}
	return out
}

func parseAIAnalysisJSON(raw string) LocalAIAnalysis {
	var out LocalAIAnalysis
	clean := extractJSONObject(raw)

	var parsed struct {
		Caption    string   `json:"caption"`
		CutType    string   `json:"cutType"`
		Tags       []string `json:"tags"`
		Characters []string `json:"characters"`
		OCR        string   `json:"ocr"`
	}
	if err := json.Unmarshal([]byte(clean), &parsed); err == nil {
		out.Caption = strings.TrimSpace(parsed.Caption)
		out.CutType = strings.TrimSpace(parsed.CutType)
		out.OCR = strings.TrimSpace(parsed.OCR)
		out.Characters = cleanCharacterNames(parsed.Characters)
		out.Tags = mergeUniqueTagsCI(out.Characters, cleanAITags(parsed.Tags), 18)
		return out
	}
	// Fallback if model returned plain text
	txt := strings.TrimSpace(reThinkTag.ReplaceAllString(raw, ""))
	if len([]rune(txt)) > 160 {
		txt = string([]rune(txt)[:160])
	}
	out.Caption = txt
	return out
}

func mergeUniqueTagsCI(first, rest []string, maxCount int) []string {
	seen := make(map[string]bool)
	var out []string
	push := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || len([]rune(s)) > 24 {
			return
		}
		key := strings.ToLower(s)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, s)
	}
	for _, s := range first {
		push(s)
	}
	for _, s := range rest {
		if maxCount > 0 && len(out) >= maxCount {
			break
		}
		push(s)
	}
	return out
}

func cleanAITags(in []string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, raw := range in {
		s := normalizeAnimeSearchTag(raw)
		if s == "" || len([]rune(s)) > 24 {
			continue
		}
		key := strings.ToLower(s)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
		if len(out) >= 18 {
			break
		}
	}
	return out
}

func (m *LocalAIManager) AnalyzeImage(img image.Image, channel, event string) (LocalAIAnalysis, error) {
	return m.AnalyzeImageWithDialogue(img, channel, event, "")
}

func (m *LocalAIManager) AnalyzeImageWithDialogue(img image.Image, channel, event, dialogue string) (LocalAIAnalysis, error) {
	if img == nil {
		return LocalAIAnalysis{}, errors.New("画像が空です")
	}
	t0 := time.Now()
	m.inferMu.Lock()
	defer m.inferMu.Unlock()

	ep, modelName, err := m.ensureBackend()
	if err != nil {
		return LocalAIAnalysis{}, err
	}

	scaled := resizeForVision(img, 768)
	var jpgBuf bytes.Buffer
	if err := jpeg.Encode(&jpgBuf, scaled, &jpeg.Options{Quality: 85}); err != nil {
		return LocalAIAnalysis{}, err
	}
	dataURI := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpgBuf.Bytes())

	ctxHint := ""
	if event != "" || channel != "" {
		ctxHint = fmt.Sprintf("\n番組情報ヒント: 放送局=%s / 番組名=%s", channel, event)
	}
	m.mu.Lock()
	useWebCast := m.cfg.EnableWebCharacterSearch
	isLivePreset := m.cfg.CapturePreset == "live_ai"
	m.mu.Unlock()
	var webSources []string
	var castCtx ProgramCastContext
	if useWebCast && (strings.TrimSpace(event) != "" || strings.TrimSpace(channel) != "") {
		prog, _ := ParseProgramAndEpisode(event, channel)
		castCtx = SearchProgramCastContext(prog, event)
		MergeLearnedCharacters(&castCtx, prog)
		if len(castCtx.Candidates) > 0 {
			ctxHint += FormatRankedCastPromptHint(castCtx.Candidates, 12)
			webSources = castCtx.Sources
		}
	}
	prompt := buildAnimeMetadataPrompt(ctxHint, dialogue, isLivePreset)

	userContent := []map[string]any{
		{"type": "text", "text": prompt},
		{"type": "image_url", "image_url": map[string]any{"url": dataURI}},
	}
	content, respModel, err := postVLMChatCompletion(
		ep, modelName,
		"You are a concise Japanese image metadata tagger. Always output strict valid JSON only.",
		userContent, 0.2, 480, 60*time.Second, 4*1024*1024,
	)
	if err != nil {
		var he *vlmHTTPError
		if errors.As(err, &he) {
			return LocalAIAnalysis{}, fmt.Errorf("ローカルAI応答エラー HTTP %d: %s", he.statusCode, he.body)
		}
		if errors.Is(err, errVLMResponseParse) {
			return LocalAIAnalysis{}, errors.New("ローカルAI応答JSONの解析に失敗しました")
		}
		return LocalAIAnalysis{}, fmt.Errorf("ローカルAI推論通信エラー: %w", err)
	}

	m.mu.Lock()
	m.lastUsed = time.Now()
	m.mu.Unlock()

	res := parseAIAnalysisJSON(content)
	// Stage 2: Dedicated visual character verification against full ranked cast list
	if useWebCast && len(castCtx.Candidates) > 0 && res.CutType != "背景・風景" && res.CutType != "タイトル・ロゴ" {
		ranked := RankCastCandidatesForScene(castCtx, res.Caption, res.OCR, dialogue, 20)
		if verified := identifyCharactersWithVLM(ep, modelName, dataURI, castCtx.Program, res.Caption, res.OCR, ranked); len(verified) > 0 {
			mergedChars := cleanCharacterNames(append(verified, res.Characters...))
			res.Characters = mergedChars
			res.Tags = mergeUniqueTagsCI(mergedChars, res.Tags, 18)
		}
	}
	res.WebSources = webSources
	res.Model = modelName
	if respModel != "" {
		res.Model = filepath.Base(respModel)
	}
	res.ElapsedSec = math.Round(time.Since(t0).Seconds()*1000) / 1000
	return res, nil
}

// identifyCharactersWithVLM runs a focused Stage-2 VLM pass to match the capture image against
// a numbered official-portrait reference sheet (2-image visual-to-visual comparison when portraits
// are cached) or ranked text traits fallback.
func identifyCharactersWithVLM(ep, modelName, dataURI, program, sceneCaption, ocrText string, ranked []CastCandidate) []string {
	if ep == "" || dataURI == "" || len(ranked) == 0 {
		return nil
	}
	withPortraits := EnsureCandidatePortraits(ranked, 16)
	sheetBytes, indexed, sheetErr := BuildCharacterReferenceSheet(withPortraits, 16)
	useVisualSheet := sheetErr == nil && len(sheetBytes) > 500 && len(indexed) >= 2

	allowed := make(map[string]string, len(ranked)*2)
	for _, c := range ranked {
		allowed[c.Name] = c.Name
		if c.Reading != "" {
			allowed[c.Reading] = c.Name
		}
	}

	var b strings.Builder
	userContent := []map[string]any{}
	if useVisualSheet {
		b.WriteString(fmt.Sprintf("1枚目は番組『%s』のキャプチャ画像、2枚目は登場人物の番号付き参照ポートレート一覧です。", program))
		b.WriteString("\n1枚目に写っている主要人物・キャラクターと、2枚目のポートレート（顔立ち・髪色・髪型・眼鏡・頭巾/帽子・服装）が視覚的に一致する候補だけを特定してください。")
		if sceneCaption != "" {
			b.WriteString("\n画像の視覚メモ: " + sceneCaption)
		}
		if ocrText != "" {
			b.WriteString("\n画面内文字: " + ocrText)
		}
		b.WriteString("\n参照ポートレート番号一覧:")
		for idx, c := range indexed {
			label := c.Name
			if c.Reading != "" {
				label += "（" + c.Reading + "）"
			}
			if c.Traits != "" {
				tr := c.Traits
				if r := []rune(tr); len(r) > 90 {
					tr = string(r[:90]) + "…"
				}
				b.WriteString(fmt.Sprintf("\n%d: %s — %s", idx+1, label, tr))
			} else {
				b.WriteString(fmt.Sprintf("\n%d: %s", idx+1, label))
			}
		}
		b.WriteString("\n\n判定ルール:\n" +
			"1. 1枚目と2枚目のポートレートを直接見比べ、視覚的に明確に一致する番号と名前のみ返してください。\n" +
			"2. 確信度が0.60未満、または2枚目に一致する人物がいない場合は空配列を返してください。\n" +
			`出力JSONのみ: {"characters":[{"index":1,"name":"候補の正確な名前","confidence":0.90,"reason":"一致した視覚特徴"}]}`)
		sheetDataURI := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(sheetBytes)
		userContent = []map[string]any{
			{"type": "text", "text": b.String()},
			{"type": "image_url", "image_url": map[string]any{"url": dataURI}},
			{"type": "image_url", "image_url": map[string]any{"url": sheetDataURI}},
		}
	} else {
		b.WriteString(fmt.Sprintf("番組『%s』のキャプチャ画像に写っている主要キャラクター・人物を、以下の候補リストから特定してください。", program))
		if sceneCaption != "" {
			b.WriteString("\n画像の視覚メモ: " + sceneCaption)
		}
		if ocrText != "" {
			b.WriteString("\n画面内文字: " + ocrText)
		}
		b.WriteString("\n候補リスト:")
		for _, c := range ranked {
			label := c.Name
			if c.Reading != "" {
				label += "（" + c.Reading + "）"
			}
			if c.Traits != "" {
				tr := c.Traits
				if r := []rune(tr); len(r) > 150 {
					tr = string(r[:150]) + "…"
				}
				b.WriteString(fmt.Sprintf("\n- %s: %s", label, tr))
			} else {
				b.WriteString(fmt.Sprintf("\n- %s", label))
			}
		}
		b.WriteString("\n\n判定ルール:\n" +
			"1. 髪色・髪型・眼鏡・頭巾/帽子・服装・性別・年齢など外見的特徴が画像と明確に一致する候補のみ選んでください。\n" +
			"2. 確信度が0.60未満、または一致する候補が無い場合は空配列を返してください。\n" +
			"3. 必ず候補リストの正確な名前をそのまま返してください。\n" +
			`出力JSONのみ: {"characters":[{"name":"候補の正確な名前","confidence":0.85,"reason":"一致した外見特徴"}]}`)
		userContent = []map[string]any{
			{"type": "text", "text": b.String()},
			{"type": "image_url", "image_url": map[string]any{"url": dataURI}},
		}
	}

	content, _, err := postVLMChatCompletion(
		ep, modelName,
		"You are a precise anime and TV character visual matcher. Output strict valid JSON only.",
		userContent, 0.1, 256, 45*time.Second, 2*1024*1024,
	)
	if err != nil {
		return nil
	}
	clean := extractJSONObject(content)
	var parsed struct {
		Characters []struct {
			Index      int     `json:"index"`
			Name       string  `json:"name"`
			Confidence float64 `json:"confidence"`
			Reason     string  `json:"reason"`
		} `json:"characters"`
	}
	if err := json.Unmarshal([]byte(clean), &parsed); err != nil {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	for _, ch := range parsed.Characters {
		if ch.Confidence < 0.60 {
			continue
		}
		var canon string
		if useVisualSheet && ch.Index >= 1 && ch.Index <= len(indexed) {
			canon = indexed[ch.Index-1].Name
		} else {
			name := strings.TrimSpace(ch.Name)
			if idx := strings.IndexAny(name, "（("); idx > 0 {
				name = strings.TrimSpace(name[:idx])
			}
			if cName, ok := allowed[name]; ok {
				canon = cName
			}
		}
		if canon != "" && !seen[canon] {
			seen[canon] = true
			out = append(out, canon)
		}
	}
	return out
}

func (m *LocalAIManager) enrichFile(job AIEnrichJob) {
	m.mu.Lock()
	onFin := m.onFinalized
	m.mu.Unlock()
	finalized := false
	defer func() {
		if job.StagedTemp && !finalized {
			if renamed, sz, fErr := finalizeTempOutput(job.FilePath); fErr == nil && renamed && onFin != nil {
				onFin(max(1, job.InstanceID), job.FilePath, sz)
			}
		}
		m.finishJob(job.FilePath)
	}()
	diskPath := resolveStagedOrFinalPath(job.FilePath, job.StagedTemp)
	if diskPath == "" {
		return
	}
	var img image.Image
	raw, err := os.ReadFile(diskPath)
	if err != nil {
		return
	}
	ext := strings.ToLower(strings.TrimPrefix(job.Ext, "."))
	if ext == "" {
		ext = strings.ToLower(strings.TrimPrefix(filepath.Ext(job.FilePath), "."))
	}
	if img, _, err = image.Decode(bytes.NewReader(raw)); err != nil {
		// WebP or unsupported Go stdlib image: decode via FFmpeg PNG pipe
		pngBytes, pErr := runFFmpegPipe("-i", diskPath, "-frames:v", "1", "-f", "image2pipe", "-vcodec", "png", "-")
		if pErr != nil {
			return
		}
		if img, _, err = image.Decode(bytes.NewReader(pngBytes)); err != nil {
			return
		}
	}

	aiRes, err := m.AnalyzeImageWithDialogue(img, job.Channel, job.Event, job.Dialogue)
	if err != nil {
		logMsg("[local-ai] Analyze failed for %s: %v", filepath.Base(job.FilePath), err)
		return
	}

	mergedNote := strings.TrimSpace(job.SceneNote)
	if aiRes.Caption != "" && !strings.Contains(mergedNote, aiRes.Caption) {
		if mergedNote == "" {
			mergedNote = aiRes.Caption
		} else {
			mergedNote = mergedNote + " / " + aiRes.Caption
		}
	}
	if aiRes.OCR != "" && !strings.Contains(mergedNote, aiRes.OCR) {
		if mergedNote == "" {
			mergedNote = "文字: " + aiRes.OCR
		} else {
			mergedNote = mergedNote + " / 文字: " + aiRes.OCR
		}
	}

	mergedTags := append([]string{}, job.UserTags...)
	mergedTags = append(mergedTags, aiRes.Characters...)
	mergedTags = append(mergedTags, aiRes.Tags...)
	cutType := job.CutType
	if (cutType == "" || cutType == "通常カット") && aiRes.CutType != "" {
		cutType = aiRes.CutType
	}
	sc := SceneInfo{
		CutType:    cutType,
		VisualTags: job.BaseVisualTags,
	}
	w, h := job.Width, job.Height
	if w <= 0 || h <= 0 {
		w, h = img.Bounds().Dx(), img.Bounds().Dy()
	}
	metaVal := BuildStillMetadata(job.Channel, job.Event, job.DT, w, h, &sc, mergedNote, mergedTags, job.TimeSec, job.IsLive, job.RangeText)

	// Re-read current bytes so we embed cleanly & atomically under per-file lock while preserving DT mtime
	unlock := lockFilePath(job.FilePath)
	diskPath = resolveStagedOrFinalPath(job.FilePath, job.StagedTemp)
	if diskPath == "" {
		unlock()
		return
	}
	curRaw, err := os.ReadFile(diskPath)
	if err != nil {
		unlock()
		return
	}
	var outBytes []byte
	switch ext {
	case "png":
		outBytes = EmbedPNGMetadata(curRaw, metaVal)
	case "jpg", "jpeg":
		outBytes = EmbedJPEGMetadata(curRaw, metaVal)
	case "webp":
		outBytes = EmbedWebPMetadata(curRaw, metaVal)
	default:
		unlock()
		return
	}

	if err := atomicWriteFile(diskPath, outBytes, 0644); err != nil {
		unlock()
		return
	}
	_ = os.Chtimes(diskPath, metaVal.DT, metaVal.DT)
	unlock()

	if job.StagedTemp {
		if renamed, sz, fErr := finalizeTempOutput(job.FilePath); fErr == nil {
			finalized = true
			if renamed && onFin != nil {
				onFin(max(1, job.InstanceID), job.FilePath, sz)
			}
		}
	}
	logMsg("[local-ai] Enriched %s (cut=%s, tags=%d, %.2fs)", filepath.Base(job.FilePath), cutType, len(aiRes.Tags), aiRes.ElapsedSec)
	aiRes.MetadataText = metaVal.Description

	if m.onComplete != nil {
		m.onComplete(job, aiRes)
	}
}

// DetectStationLogoWithVLM asks the configured VLM (Qwen3-VL / OpenAI-compatible) to locate ONLY
// semi-transparent broadcast station watermarks in the top 20% strip of the frame, strictly
// excluding program title banners, news telops, subtitles, and clocks.
func (m *LocalAIManager) DetectStationLogoWithVLM(img image.Image, channel string) ([]LogoRegion, error) {
	if img == nil {
		return nil, errors.New("画像が空です")
	}
	b := img.Bounds()
	fullW, fullH := b.Dx(), b.Dy()
	if fullW < 320 || fullH < 180 {
		return nil, nil
	}
	stripH := max(40, int(math.Round(float64(fullH)*0.20)))
	strip := image.NewNRGBA(image.Rect(0, 0, fullW, stripH))
	for y := 0; y < stripH; y++ {
		for x := 0; x < fullW; x++ {
			strip.Set(x, y, img.At(b.Min.X+x, b.Min.Y+y))
		}
	}
	scaled := resizeForVision(strip, 960)
	var jpgBuf bytes.Buffer
	if err := jpeg.Encode(&jpgBuf, scaled, &jpeg.Options{Quality: 88}); err != nil {
		return nil, err
	}
	dataURI := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpgBuf.Bytes())

	m.inferMu.Lock()
	defer m.inferMu.Unlock()
	ep, modelName, err := m.ensureBackend()
	if err != nil {
		return nil, err
	}

	chHint := ""
	if strings.TrimSpace(channel) != "" {
		chHint = fmt.Sprintf("（放送局: %s）", strings.TrimSpace(channel))
	}
	prompt := "この画像はテレビ画面の上部20%を切り出した帯画像です" + chHint + "。" +
		"この中から『放送局の半透明ウォーターマーク（画面隅の半透明局ロゴ）』のみを検出してください。" +
		"重要: 番組タイトルロゴ・コーナー見出し・ニューステロップ・不透明な黒帯/白帯バナー・字幕・時刻表示は絶対にロゴに含めないでください。" +
		"放送局の透かしロゴが見当たらない場合は空配列を返してください。" +
		"\n必ず有効なJSONのみを返してください。box_2dは渡された帯画像に対する0〜1000の正規化座標[ymin,xmin,ymax,xmax]です:" +
		`{"logos":[{"label":"局ロゴ名","box_2d":[ymin,xmin,ymax,xmax],"confidence":0.9}]}`

	userContent := []map[string]any{
		{"type": "text", "text": prompt},
		{"type": "image_url", "image_url": map[string]any{"url": dataURI}},
	}
	content, _, err := postVLMChatCompletion(
		ep, modelName,
		"You are a precise broadcast watermark detector. Never label program titles or news telops as station logos. Output strict JSON only.",
		userContent, 0.1, 256, 45*time.Second, 2*1024*1024,
	)
	if err != nil {
		var he *vlmHTTPError
		if errors.As(err, &he) {
			return nil, fmt.Errorf("VLM logo detect HTTP %d", he.statusCode)
		}
		if errors.Is(err, errVLMResponseParse) {
			return nil, errors.New("VLM logo response parse error")
		}
		return nil, err
	}
	m.mu.Lock()
	m.lastUsed = time.Now()
	m.mu.Unlock()

	clean := extractJSONObject(content)
	var parsed struct {
		Logos []struct {
			Label      string    `json:"label"`
			Box2D      []float64 `json:"box_2d"`
			Confidence float64   `json:"confidence"`
		} `json:"logos"`
	}
	if err := json.Unmarshal([]byte(clean), &parsed); err != nil {
		return nil, err
	}
	var out []LogoRegion
	for _, lg := range parsed.Logos {
		if len(lg.Box2D) != 4 || lg.Confidence < 0.65 {
			continue
		}
		y0 := int(math.Round(lg.Box2D[0] / 1000.0 * float64(stripH)))
		x0 := int(math.Round(lg.Box2D[1] / 1000.0 * float64(fullW)))
		y1 := int(math.Round(lg.Box2D[2] / 1000.0 * float64(stripH)))
		x1 := int(math.Round(lg.Box2D[3] / 1000.0 * float64(fullW)))
		x0 = max(2, min(fullW-2, x0))
		y0 = max(2, min(stripH-2, y0))
		x1 = max(x0+1, min(fullW-2, x1))
		y1 = max(y0+1, min(stripH-2, y1))
		rw, rh := x1-x0, y1-y0
		// Sanity bounds: station watermark must be compact and inside upper corner ROI (never center/title banner!)
		if rw < 10 || rh < 8 || rw > int(float64(fullW)*0.13) || rh > int(float64(fullH)*0.09) {
			continue
		}
		if !isRectInStationLogoROI(image.Rect(x0, y0, x1, y1), fullW, fullH) {
			continue
		}
		out = append(out, LogoRegion{
			X:          x0,
			Y:          y0,
			W:          rw,
			H:          rh,
			Confidence: lg.Confidence,
			Source:     "vlm",
		})
	}
	return out, nil
}

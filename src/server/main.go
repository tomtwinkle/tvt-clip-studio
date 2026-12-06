package main

import (
	"bytes"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"image"
	"image/png"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed static/*
var embeddedStaticFS embed.FS

var (
	baseDir   string
	iniPath   string
	logPath   string
	logMu     sync.Mutex
	globalApp *StudioServer
)

func initPaths() {
	exePath, err := os.Executable()
	if err == nil {
		exeDir := filepath.Dir(exePath)
		// exe sits at Studio\tvtclipstudio.exe -> BaseDir is parent
		candBase := filepath.Dir(exeDir)
		if _, stErr := os.Stat(filepath.Join(candBase, "Plugins", "TVTClipStudio.ini")); stErr == nil {
			baseDir = candBase
		} else if strings.EqualFold(filepath.Base(exeDir), "Studio") {
			baseDir = candBase
		}
	}
	if baseDir == "" {
		wd, _ := os.Getwd()
		if _, err := os.Stat(filepath.Join(wd, "Plugins", "TVTClipStudio.ini")); err == nil {
			baseDir = wd
		} else if _, err := os.Stat(filepath.Join(filepath.Dir(wd), "Plugins", "TVTClipStudio.ini")); err == nil {
			baseDir = filepath.Dir(wd)
		} else if wd != "" {
			baseDir = wd
		} else {
			baseDir = "."
		}
	}
	iniPath = filepath.Join(baseDir, "Plugins", "TVTClipStudio.ini")
	logPath = filepath.Join(baseDir, "Temp", "TVTClipStudio_server.log")

	toolsDir := filepath.Join(baseDir, "Tools")
	if st, err := os.Stat(toolsDir); err == nil && st.IsDir() {
		curPath := os.Getenv("PATH")
		if !strings.Contains(strings.ToLower(curPath), strings.ToLower(toolsDir)) {
			_ = os.Setenv("PATH", toolsDir+string(os.PathListSeparator)+curPath)
		}
	}
}

func logMsg(format string, args ...any) {
	logMu.Lock()
	defer logMu.Unlock()
	_ = os.MkdirAll(filepath.Dir(logPath), 0755)
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	ts := time.Now().Format("2006-01-02 15:04:05.000")
	msg := fmt.Sprintf(format, args...)
	_, _ = fmt.Fprintf(f, "[%s] [go] %s\n", ts, msg)
}

func newUUID8() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

type AutoStatus struct {
	Active   bool   `json:"active"`
	Mode     string `json:"mode"`
	Saved    int    `json:"saved"`
	Skipped  int    `json:"skipped"`
	LastFile string `json:"lastFile"`
}

type SessionState struct {
	Loaded      bool       `json:"loaded"`
	Path        string     `json:"path"`
	ChannelName string     `json:"channelName"`
	EventName   string     `json:"eventName"`
	ServiceID   int        `json:"serviceId"`
	VideoPID    int        `json:"videoPid"`
	CapturedAt  string     `json:"capturedAt"`
	Pinned      bool       `json:"pinned"`
	Mode        string     `json:"mode"`
	CurrentTime float64    `json:"currentTime"`
	TrimIn      float64    `json:"trimIn"`
	TrimOut     float64    `json:"trimOut"`
	Probe       MediaProbe `json:"probe"`
	LoadID      string     `json:"loadId"`
}

type SidecarData struct {
	Path        string     `json:"path"`
	ChannelName string     `json:"channelName"`
	EventName   string     `json:"eventName"`
	ServiceID   int        `json:"serviceId"`
	VideoPID    int        `json:"videoPid"`
	CapturedAt  string     `json:"capturedAt"`
	Pinned      bool       `json:"pinned"`
	Probe       MediaProbe `json:"probe"`
}

type InstanceSession struct {
	ID           int
	CurrentState *SessionState
	AutoStatus   AutoStatus
	SSEClients   map[chan []byte]bool
}

type ClientInfo struct {
	PID        uint32
	InstanceID int
}

type StudioServer struct {
	mu           sync.RWMutex
	cfg          StudioConfig
	port         int
	standalone   bool
	sessionsDir  string
	frameCache   *FrameCache
	subCache     *SubtitleCache
	sessions     map[int]*InstanceSession
	outputTokens map[string]string
	tokenOrder   []string
	audioJobs    map[string]chan struct{}
	clients      map[uint32]ClientInfo
	localAI      *LocalAIManager
	catalog      *CatalogManager
	shutdownCh   chan struct{}
	shutdownOnce sync.Once
	// Automatic AI metadata backfill for library items (see ai_backfill.go)
	aiBackfillKick   chan struct{}
	aiBackfillActive atomic.Bool
}

func NewStudioServer(portOverride int, standalone bool, catalogDBOverride string) *StudioServer {
	cfg := LoadIniConfig(baseDir, iniPath)
	port := cfg.ServerPort
	if portOverride > 0 {
		port = portOverride
	}
	sessDir := filepath.Join(cfg.TempDir, "Sessions")
	_ = os.MkdirAll(sessDir, 0755)
	s := &StudioServer{
		cfg:            cfg,
		port:           port,
		standalone:     standalone,
		sessionsDir:    sessDir,
		frameCache:     NewFrameCache(180),
		subCache:       NewSubtitleCache(16),
		sessions:       make(map[int]*InstanceSession),
		outputTokens:   make(map[string]string),
		audioJobs:      make(map[string]chan struct{}),
		clients:        make(map[uint32]ClientInfo),
		shutdownCh:     make(chan struct{}),
		aiBackfillKick: make(chan struct{}, 1),
	}
	s.catalog = NewCatalogManager(baseDir, cfg, catalogDBOverride, func(count int, elapsedSec float64, err error) {
		payload := map[string]any{
			"type":       "catalog_scan_done",
			"count":      count,
			"elapsedSec": math.Round(elapsedSec*100) / 100,
		}
		if err != nil {
			payload["error"] = err.Error()
		}
		s.broadcast(1, payload)
		if err == nil {
			s.kickAIBackfill()
		}
	})
	s.localAI = NewLocalAIManager(baseDir, cfg, func(job AIEnrichJob, aiRes LocalAIAnalysis) {
		instID := maxInt(1, job.InstanceID)
		if s.catalog != nil {
			s.catalog.EnqueueAIUpdate(job.FilePath, aiRes.Caption, aiRes.CutType, aiRes.OCR, aiRes.Tags, aiRes.MetadataText)
		}
		s.broadcast(instID, map[string]any{
			"type":       "ai_metadata_ready",
			"id":         CanonicalFileID(job.FilePath),
			"path":       job.FilePath,
			"filename":   filepath.Base(job.FilePath),
			"caption":    aiRes.Caption,
			"cutType":    aiRes.CutType,
			"characters": aiRes.Characters,
			"tags":       aiRes.Tags,
			"ocr":        aiRes.OCR,
			"model":      aiRes.Model,
			"elapsedSec": aiRes.ElapsedSec,
		})
	})
	LoadLogoProfiles(baseDir)
	SetCastCacheDir(baseDir)
	go s.catalog.InitialScanIfNeeded(cfg)
	go s.runAIBackfillLoop()
	// Restore saved active_state_<N>.json files up to instance 16
	for id := 1; id <= 16; id++ {
		if _, err := os.Stat(s.activeStatePath(id)); err == nil {
			_ = s.getOrCreateInstance(id)
		}
	}
	return s
}

func (s *StudioServer) resolveNicoCommentsForSession(cfg StudioConfig, st *SessionState) (string, []NicoComment) {
	if st == nil || strings.TrimSpace(st.Path) == "" {
		return "", nil
	}
	if p, c := LoadNicoCommentsForMedia(cfg, st.Path); len(c) > 0 {
		return p, c
	}
	sp, _, c := AutoSaveNicoCommentsForSession(baseDir, cfg, st.Path, st.ChannelName, st.EventName, st.CapturedAt, st.Probe.Duration)
	return sp, c
}

func (s *StudioServer) resolveDialogueAt(probe MediaProbe, t float64, explicit string) (string, string) {
	explicit = strings.TrimSpace(explicit)
	if !probe.HasSubtitles || s.subCache == nil {
		if explicit != "" {
			return explicit, "manual"
		}
		return "", ""
	}
	cues, err := s.subCache.GetCues(probe)
	if err != nil || len(cues) == 0 {
		if explicit != "" {
			return explicit, "manual"
		}
		return "", ""
	}
	arib := LookupDialogueAt(cues, t)
	merged := MergeDialogueText(explicit, arib)
	if merged == "" {
		return "", ""
	}
	src := "arib_auto"
	if explicit != "" && arib != "" {
		src = "manual+arib"
	} else if explicit != "" {
		src = "manual"
	}
	return merged, src
}

func (s *StudioServer) resolveDialogueRange(probe MediaProbe, start, end float64, explicit string) (string, string) {
	explicit = strings.TrimSpace(explicit)
	if !probe.HasSubtitles || s.subCache == nil {
		if explicit != "" {
			return explicit, "manual"
		}
		return "", ""
	}
	cues, err := s.subCache.GetCues(probe)
	if err != nil || len(cues) == 0 {
		if explicit != "" {
			return explicit, "manual"
		}
		return "", ""
	}
	arib := LookupDialogueRange(cues, start, end)
	merged := MergeDialogueText(explicit, arib)
	if merged == "" {
		return "", ""
	}
	src := "arib_auto"
	if explicit != "" && arib != "" {
		src = "manual+arib"
	} else if explicit != "" {
		src = "manual"
	}
	return merged, src
}

func (s *StudioServer) enqueueCatalogFromResult(res map[string]any, mediaType, channel, event, dialogue, dialogueSource, sceneNote, sourcePath string, sourceTime *float64) {
	if s.catalog == nil || res == nil {
		return
	}
	if sk, _ := res["skipped"].(bool); sk {
		return
	}
	var paths []string
	if arr, ok := res["paths"].([]string); ok && len(arr) > 0 {
		paths = arr
	} else if p, ok := res["path"].(string); ok && p != "" {
		paths = []string{p}
	}
	if len(paths) == 0 {
		return
	}
	strVal := func(k string) string {
		if v, ok := res[k].(string); ok {
			return v
		}
		return ""
	}
	intVal := func(k string) int {
		switch t := res[k].(type) {
		case int:
			return t
		case int64:
			return int(t)
		case float64:
			return int(t)
		}
		return 0
	}
	floatVal := func(k string) float64 {
		switch t := res[k].(type) {
		case float64:
			return t
		case int:
			return float64(t)
		}
		return 0
	}
	var tagsStr string
	if stags, ok := res["sceneTags"].([]string); ok && len(stags) > 0 {
		tagsStr = strings.Join(stags, ", ")
	}
	prog := strVal("program")
	ep := strVal("episode")
	if prog == "" {
		prog, ep = ParseProgramAndEpisode(event, channel)
	}
	capAt := strVal("capturedAt")
	if capAt == "" {
		capAt = time.Now().Format("2006-01-02 15:04:05")
	}
	capDate := ""
	if len(capAt) >= 10 {
		capDate = capAt[:10]
	}

	for _, fp := range paths {
		if fp == "" {
			continue
		}
		var sz, mtUnix int64
		if st, err := os.Stat(fp); err == nil {
			sz = st.Size()
			mtUnix = st.ModTime().Unix()
		}
		mt := mediaType
		if mt == "" {
			mt = "still"
		}
		rec := CatalogRecord{
			ID:             CanonicalFileID(fp),
			FilePath:       filepath.Clean(fp),
			FileName:       filepath.Base(fp),
			MediaType:      mt,
			Ext:            strings.ToLower(strings.TrimPrefix(filepath.Ext(fp), ".")),
			CapturedAt:     capAt,
			CaptureDate:    capDate,
			Program:        prog,
			Episode:        ep,
			Channel:        strings.TrimSpace(channel),
			EventRaw:       strings.TrimSpace(event),
			Dialogue:       strings.TrimSpace(dialogue),
			DialogueSource: strings.TrimSpace(dialogueSource),
			SceneCut:       strVal("sceneCut"),
			SceneNote:      strings.TrimSpace(sceneNote),
			Tags:           tagsStr,
			MetadataText:   strVal("metadataText"),
			Width:          intVal("width"),
			Height:         intVal("height"),
			DurationSec:    floatVal("durationSec"),
			FrameCount:     intVal("frameCount"),
			FileSize:       sz,
			MtimeUnix:      mtUnix,
			SourcePath:     sourcePath,
			SourceTimeSec:  sourceTime,
		}
		s.catalog.EnqueueUpsert(rec)
	}
	s.kickAIBackfill()
}

func (s *StudioServer) maybeEnqueueAI(res map[string]any, instID int, skip bool) {
	if res == nil {
		return
	}
	rawJob, ok := res["_aiJob"].(AIEnrichJob)
	delete(res, "_aiJob")
	if !skip && ok && s.localAI != nil {
		rawJob.InstanceID = maxInt(1, instID)
		if s.localAI.EnqueueEnrich(rawJob) {
			res["aiMetadataQueued"] = true
		}
	}
}

func (s *StudioServer) triggerShutdown() {
	s.shutdownOnce.Do(func() {
		close(s.shutdownCh)
	})
}

func (s *StudioServer) activeStatePath(instanceID int) string {
	return filepath.Join(s.sessionsDir, fmt.Sprintf("active_state_%d.json", maxInt(1, instanceID)))
}

func (s *StudioServer) sidecarPath(tsPath string) string {
	stem := strings.TrimSuffix(filepath.Base(tsPath), filepath.Ext(tsPath))
	return filepath.Join(s.sessionsDir, stem+".json")
}

func (s *StudioServer) resolveExistingPath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if st, err := os.Stat(raw); err == nil && !st.IsDir() {
		return raw
	}
	cand := filepath.Join(s.sessionsDir, filepath.Base(raw))
	if st, err := os.Stat(cand); err == nil && !st.IsDir() {
		return cand
	}
	return ""
}

func (s *StudioServer) readSidecar(tsPath string) *SidecarData {
	raw, err := os.ReadFile(s.sidecarPath(tsPath))
	if err != nil {
		return nil
	}
	var sc SidecarData
	if err := json.Unmarshal(raw, &sc); err != nil {
		return nil
	}
	return &sc
}

func (s *StudioServer) writeSidecar(instanceID int, st *SessionState) {
	_ = os.MkdirAll(s.sessionsDir, 0755)
	sc := SidecarData{
		Path:        st.Path,
		ChannelName: st.ChannelName,
		EventName:   st.EventName,
		ServiceID:   st.ServiceID,
		VideoPID:    st.VideoPID,
		CapturedAt:  st.CapturedAt,
		Pinned:      st.Pinned,
		Probe:       st.Probe,
	}
	_ = atomicWriteJSON(s.sidecarPath(st.Path), sc)
	_ = atomicWriteJSON(s.activeStatePath(instanceID), st)
}

func (s *StudioServer) getOrCreateInstance(id int) *InstanceSession {
	if id < 1 {
		id = 1
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if inst, ok := s.sessions[id]; ok {
		return inst
	}
	inst := &InstanceSession{
		ID:         id,
		AutoStatus: AutoStatus{Mode: s.cfg.AutoCaptureMode},
		SSEClients: make(map[chan []byte]bool),
	}
	// Try restore active_state_<id>.json
	if raw, err := os.ReadFile(s.activeStatePath(id)); err == nil {
		var st SessionState
		if json.Unmarshal(raw, &st) == nil && st.Path != "" {
			if resolved := s.resolveExistingPath(st.Path); resolved != "" {
				st.Path = resolved
				st.Probe.Path = resolved
				if sc := s.readSidecar(resolved); sc != nil {
					st.Pinned = sc.Pinned
					if sc.CapturedAt != "" {
						st.CapturedAt = sc.CapturedAt
					}
				}
				inst.CurrentState = &st
			}
		}
	}
	s.sessions[id] = inst
	return inst
}

func (s *StudioServer) broadcast(instanceID int, payload any) {
	b, err := json.Marshal(payload)
	if err != nil {
		return
	}
	msg := append(append([]byte("data: "), b...), '\n', '\n')
	s.mu.RLock()
	inst := s.sessions[instanceID]
	var chans []chan []byte
	if inst != nil {
		for ch := range inst.SSEClients {
			chans = append(chans, ch)
		}
	}
	s.mu.RUnlock()
	for _, ch := range chans {
		select {
		case ch <- msg:
		default:
		}
	}
}

func (s *StudioServer) audioCachePaths(tsPath string, audioPID int) (string, string) {
	if strings.EqualFold(filepath.Clean(filepath.Dir(tsPath)), filepath.Clean(s.sessionsDir)) {
		stem := strings.TrimSuffix(filepath.Base(tsPath), filepath.Ext(tsPath))
		return filepath.Join(s.sessionsDir, stem+"_audio.m4a"), filepath.Join(s.sessionsDir, stem+"_wave.json")
	}
	abs, _ := filepath.Abs(tsPath)
	sig := fmt.Sprintf("%s|%d", abs, audioPID)
	if st, err := os.Stat(tsPath); err == nil {
		sig = fmt.Sprintf("%s|%d|%d|%d", abs, audioPID, st.Size(), st.ModTime().UnixNano())
	}
	h := sha1Short(sig)
	return filepath.Join(s.sessionsDir, "ext_"+h+"_audio.m4a"), filepath.Join(s.sessionsDir, "ext_"+h+"_wave.json")
}

func (s *StudioServer) ensureAudioTask(instanceID int, st *SessionState) (string, string, chan struct{}) {
	audioPath, wavePath := s.audioCachePaths(st.Path, st.Probe.AudioPID)
	if raw, err := os.ReadFile(wavePath); err == nil {
		var w WaveformResult
		if json.Unmarshal(raw, &w) == nil {
			if !w.HasAudio {
				return audioPath, wavePath, nil
			}
			if _, stErr := os.Stat(audioPath); stErr == nil {
				return audioPath, wavePath, nil
			}
		}
	}
	s.mu.Lock()
	if ch, ok := s.audioJobs[wavePath]; ok {
		s.mu.Unlock()
		return audioPath, wavePath, ch
	}
	ch := make(chan struct{})
	s.audioJobs[wavePath] = ch
	s.mu.Unlock()

	probeCopy := st.Probe
	tsPath := st.Path
	go func() {
		defer func() {
			close(ch)
			s.mu.Lock()
			delete(s.audioJobs, wavePath)
			s.mu.Unlock()
		}()
		res := ExtractAudioAndWaveform(probeCopy, audioPath, wavePath, 320)
		s.broadcast(instanceID, map[string]any{
			"type":      "audio_ready",
			"path":      tsPath,
			"hasAudio":  res.HasAudio,
			"peaks":     res.Peaks,
			"duration":  res.Duration,
			"offsetSec": res.OffsetSec,
		})
	}()
	return audioPath, wavePath, ch
}

func (s *StudioServer) preserveSnapshot(pathStr string) string {
	dir := filepath.Clean(filepath.Dir(pathStr))
	name := filepath.Base(pathStr)
	s.mu.RLock()
	tmpDir := filepath.Clean(s.cfg.TempDir)
	s.mu.RUnlock()
	if strings.EqualFold(dir, tmpDir) && strings.HasPrefix(name, "snap_") {
		dst := filepath.Join(s.sessionsDir, name)
		if _, err := os.Stat(dst); os.IsNotExist(err) {
			if os.Link(pathStr, dst) != nil {
				if raw, rErr := os.ReadFile(pathStr); rErr == nil {
					_ = os.WriteFile(dst, raw, 0644)
				}
			}
		}
		return dst
	}
	return pathStr
}

func (s *StudioServer) pruneSessions(maxUnpinned int) {
	s.mu.RLock()
	activeSet := make(map[string]bool)
	for _, inst := range s.sessions {
		if inst.CurrentState != nil && inst.CurrentState.Path != "" {
			activeSet[strings.ToLower(filepath.Clean(inst.CurrentState.Path))] = true
		}
	}
	sessDir := s.sessionsDir
	s.mu.RUnlock()

	entries, err := os.ReadDir(sessDir)
	if err != nil {
		return
	}
	type scEnt struct {
		mtime  time.Time
		jf     string
		tsPath string
		size   int64
	}
	var unpinned []scEnt
	var extWaves []struct {
		mtime time.Time
		path  string
	}
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		full := filepath.Join(sessDir, name)
		if strings.HasPrefix(name, "ext_") && strings.HasSuffix(name, "_wave.json") {
			if info, err := ent.Info(); err == nil {
				extWaves = append(extWaves, struct {
					mtime time.Time
					path  string
				}{info.ModTime(), full})
			}
			continue
		}
		if strings.HasPrefix(name, "active_state") || strings.HasSuffix(name, "_wave.json") || strings.HasSuffix(name, ".tmp.json") {
			continue
		}
		raw, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		var sc SidecarData
		if json.Unmarshal(raw, &sc) != nil {
			continue
		}
		if sc.Pinned || activeSet[strings.ToLower(filepath.Clean(sc.Path))] {
			continue
		}
		if info, err := ent.Info(); err == nil {
			var tsSize int64
			if st, sErr := os.Stat(sc.Path); sErr == nil {
				tsSize = st.Size()
			}
			unpinned = append(unpinned, scEnt{info.ModTime(), full, sc.Path, tsSize})
		}
	}
	sort.Slice(unpinned, func(i, j int) bool { return unpinned[i].mtime.After(unpinned[j].mtime) })
	const maxUnpinnedSessionBytes int64 = 12 * 1024 * 1024 * 1024
	var runningBytes int64
	for i := 0; i < len(unpinned); i++ {
		e := unpinned[i]
		keepByBytes := (runningBytes+e.size <= maxUnpinnedSessionBytes) || (i == 0)
		if i < maxUnpinned && keepByBytes {
			runningBytes += e.size
			continue
		}
		_ = os.Remove(e.jf)
		if strings.EqualFold(filepath.Clean(filepath.Dir(e.tsPath)), filepath.Clean(sessDir)) {
			_ = os.Remove(e.tsPath)
		}
		stem := strings.TrimSuffix(filepath.Base(e.jf), ".json")
		_ = os.Remove(filepath.Join(sessDir, stem+"_audio.m4a"))
		_ = os.Remove(filepath.Join(sessDir, stem+"_wave.json"))
		_ = os.Remove(filepath.Join(sessDir, stem+"_audio.part.m4a"))
	}
	sort.Slice(extWaves, func(i, j int) bool { return extWaves[i].mtime.After(extWaves[j].mtime) })
	for i := 15; i < len(extWaves); i++ {
		ew := extWaves[i].path
		_ = os.Remove(ew)
		baseStem := strings.TrimSuffix(filepath.Base(ew), "_wave.json")
		_ = os.Remove(filepath.Join(sessDir, baseStem+"_audio.m4a"))
		_ = os.Remove(filepath.Join(sessDir, baseStem+"_audio.part.m4a"))
	}
}

func (s *StudioServer) listRecentSnapshots() []map[string]any {
	seen := make(map[string]bool)
	type snapRow struct {
		pinned bool
		mtime  time.Time
		item   map[string]any
	}
	var rows []snapRow
	if entries, err := os.ReadDir(s.sessionsDir); err == nil {
		for _, ent := range entries {
			name := ent.Name()
			if ent.IsDir() || !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, "active_state") || strings.HasSuffix(name, "_wave.json") || strings.HasSuffix(name, ".tmp.json") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(s.sessionsDir, name))
			if err != nil {
				continue
			}
			var sc SidecarData
			if json.Unmarshal(raw, &sc) != nil {
				continue
			}
			tsFile := s.resolveExistingPath(sc.Path)
			if tsFile == "" {
				continue
			}
			st, err := os.Stat(tsFile)
			if err != nil {
				continue
			}
			bn := filepath.Base(tsFile)
			seen[bn] = true
			rows = append(rows, snapRow{
				pinned: sc.Pinned,
				mtime:  st.ModTime(),
				item: map[string]any{
					"name":        bn,
					"path":        tsFile,
					"sizeMB":      math.Round(float64(st.Size())/(1024*1024)*10) / 10,
					"mtime":       st.ModTime().Format("15:04:05"),
					"channelName": sc.ChannelName,
					"eventName":   sc.EventName,
					"pinned":      sc.Pinned,
				},
			})
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].pinned != rows[j].pinned {
			return rows[i].pinned
		}
		return rows[i].mtime.After(rows[j].mtime)
	})
	items := make([]map[string]any, 0, 30)
	for i := 0; i < len(rows) && len(items) < 30; i++ {
		items = append(items, rows[i].item)
	}
	s.mu.RLock()
	tDir := s.cfg.TempDir
	s.mu.RUnlock()
	if rawSnaps, err := filepath.Glob(filepath.Join(tDir, "snap_*.ts")); err == nil {
		sort.Slice(rawSnaps, func(i, j int) bool {
			si, _ := os.Stat(rawSnaps[i])
			sj, _ := os.Stat(rawSnaps[j])
			if si == nil || sj == nil {
				return rawSnaps[i] > rawSnaps[j]
			}
			return si.ModTime().After(sj.ModTime())
		})
		for i := 0; i < len(rawSnaps) && i < 10 && len(items) < 30; i++ {
			f := rawSnaps[i]
			bn := filepath.Base(f)
			if seen[bn] {
				continue
			}
			if st, err := os.Stat(f); err == nil {
				items = append(items, map[string]any{
					"name":        bn,
					"path":        f,
					"sizeMB":      math.Round(float64(st.Size())/(1024*1024)*10) / 10,
					"mtime":       st.ModTime().Format("15:04:05"),
					"channelName": "",
					"eventName":   "",
					"pinned":      false,
				})
			}
		}
	}
	return items
}

func (s *StudioServer) registerOutputToken(p string) string {
	tok := newUUID8()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.outputTokens[tok] = p
	s.tokenOrder = append(s.tokenOrder, tok)
	for len(s.tokenOrder) > 100 {
		old := s.tokenOrder[0]
		s.tokenOrder = s.tokenOrder[1:]
		delete(s.outputTokens, old)
	}
	return "/api/output_file?token=" + tok
}

func (s *StudioServer) resolveSessionState(instanceID int, reqPath string) (*SessionState, error) {
	inst := s.getOrCreateInstance(instanceID)
	if reqPath != "" {
		resolved := s.resolveExistingPath(reqPath)
		if resolved == "" {
			return nil, nil
		}
		if inst.CurrentState != nil && strings.EqualFold(filepath.Clean(inst.CurrentState.Path), filepath.Clean(resolved)) {
			return inst.CurrentState, nil
		}
		if sc := s.readSidecar(resolved); sc != nil && sc.Probe.VideoStreamIndex >= 0 && sc.Probe.Duration > 0 {
			sc.Probe.Path = resolved
			ch := sc.ChannelName
			if ch == "" {
				ch = strings.TrimSuffix(filepath.Base(resolved), filepath.Ext(resolved))
			}
			return &SessionState{
				Loaded:      true,
				Path:        resolved,
				ChannelName: ch,
				EventName:   sc.EventName,
				ServiceID:   sc.ServiceID,
				VideoPID:    sc.VideoPID,
				CapturedAt:  sc.CapturedAt,
				Pinned:      sc.Pinned,
				Probe:       sc.Probe,
			}, nil
		}
		probe, err := ProbeMedia(resolved, 0, 0)
		if err != nil {
			return nil, err
		}
		return &SessionState{
			Loaded:      true,
			Path:        resolved,
			ChannelName: strings.TrimSuffix(filepath.Base(resolved), filepath.Ext(resolved)),
			ServiceID:   probe.ProgramID,
			VideoPID:    probe.VideoPID,
			Probe:       probe,
		}, nil
	}
	if inst.CurrentState != nil && s.resolveExistingPath(inst.CurrentState.Path) != "" {
		return inst.CurrentState, nil
	}
	return nil, nil
}

func (s *StudioServer) loadMedia(instanceID int, path, channel, event string, serviceID, videoPID int, mode string, focusWindow bool, trimInOff, trimOutOff *float64) (*SessionState, error) {
	existing := s.resolveExistingPath(path)
	if existing == "" {
		return nil, fmt.Errorf("media file not found: %s", path)
	}
	preserved := s.preserveSnapshot(existing)
	sc := s.readSidecar(preserved)
	if sc != nil {
		if channel == "" {
			channel = sc.ChannelName
		}
		if event == "" {
			event = sc.EventName
		}
		if serviceID == 0 {
			serviceID = sc.ServiceID
		}
		if videoPID == 0 {
			videoPID = sc.VideoPID
		}
	}
	pinned := sc != nil && sc.Pinned
	capturedAt := ""
	if sc != nil {
		capturedAt = sc.CapturedAt
	}
	if capturedAt == "" {
		capturedAt = time.Now().Format("2006-01-02 15:04:05")
	}

	var probe MediaProbe
	if sc != nil && sc.Probe.Duration > 0 && sc.ServiceID == serviceID && sc.VideoPID == videoPID {
		probe = sc.Probe
		probe.Path = preserved
	} else {
		var err error
		probe, err = ProbeMedia(preserved, serviceID, videoPID)
		if err != nil {
			return nil, err
		}
	}

	s.frameCache.ClearPath(preserved)
	dur := probe.Duration
	defaultT := math.Max(0, dur-0.5)
	var trimIn, trimOut float64
	if trimInOff != nil && trimOutOff != nil {
		trimIn = math.Max(0, math.Min(dur-0.2, *trimInOff))
		trimOut = math.Max(trimIn+0.2, math.Min(dur, *trimOutOff))
		defaultT = trimIn
	} else {
		trimIn = math.Max(0, dur-5.0)
		trimOut = dur
	}
	if channel == "" {
		channel = strings.TrimSuffix(filepath.Base(preserved), filepath.Ext(preserved))
	}
	if serviceID == 0 {
		serviceID = probe.ProgramID
	}
	if videoPID == 0 {
		videoPID = probe.VideoPID
	}
	if mode == "" {
		mode = "studio"
	}

	st := &SessionState{
		Loaded:      true,
		Path:        preserved,
		ChannelName: channel,
		EventName:   event,
		ServiceID:   serviceID,
		VideoPID:    videoPID,
		CapturedAt:  capturedAt,
		Pinned:      pinned,
		Mode:        mode,
		CurrentTime: math.Round(defaultT*1000) / 1000,
		TrimIn:      math.Round(trimIn*1000) / 1000,
		TrimOut:     math.Round(trimOut*1000) / 1000,
		Probe:       probe,
		LoadID:      newUUID8()[:8],
	}

	inst := s.getOrCreateInstance(instanceID)
	s.mu.Lock()
	inst.CurrentState = st
	tmpDir := s.cfg.TempDir
	port := s.port
	s.mu.Unlock()

	s.writeSidecar(instanceID, st)
	s.pruneSessions(30)
	s.ensureAudioTask(instanceID, st)
	s.mu.RLock()
	cfgSnap := s.cfg
	s.mu.RUnlock()
	if probe.HasSubtitles && s.subCache != nil {
		go func(inst int, cfgCopy StudioConfig, pr MediaProbe, ch, ev string) {
			if savedPath, cachedCues := LoadSavedARIBSubtitles(cfgCopy, pr.Path); len(cachedCues) > 0 {
				s.subCache.SetCues(pr, cachedCues)
				s.broadcast(inst, map[string]any{
					"type":    "subtitles_ready",
					"path":    pr.Path,
					"count":   len(cachedCues),
					"srtPath": savedPath,
					"source":  "cached",
				})
				return
			}
			if cues, err := s.subCache.GetCues(pr); err == nil && len(cues) > 0 {
				srtPath, _, sErr := SaveARIBSubtitlesForMedia(cfgCopy, pr.Path, ch, ev, cues)
				if sErr == nil {
					logMsg("[arib-sub] Auto-saved %d subtitle cues for %s -> %s", len(cues), filepath.Base(pr.Path), filepath.Base(srtPath))
					s.broadcast(inst, map[string]any{
						"type":    "subtitles_ready",
						"path":    pr.Path,
						"count":   len(cues),
						"srtPath": srtPath,
						"source":  "arib",
					})
				}
			}
		}(instanceID, cfgSnap, probe, st.ChannelName, st.EventName)
	}
	if cfgSnap.SuppressLogos && st.ChannelName != "" && st.Probe.DisplayWidth > 0 && st.Probe.DisplayHeight > 0 {
		if _, hasProf := GetCachedLogoRegions(st.ChannelName, st.Probe.DisplayWidth, st.Probe.DisplayHeight); !hasProf {
			go func(pr MediaProbe, ch string) {
				// 1. Multi-frame temporal semi-transparent watermark detection (rejects opaque telops)
				var regions []LogoRegion
				for _, m := range DetectStaticLogoMasksFromMedia(pr, "bwdif30") {
					regions = append(regions, LogoRegion{
						X: m.Bounds.Min.X, Y: m.Bounds.Min.Y,
						W: m.Bounds.Dx(), H: m.Bounds.Dy(),
						Confidence: 0.9, Source: "temporal",
					})
				}
				// 2. If temporal detection found none and Local VLM is enabled, verify top strip via VLM
				if len(regions) == 0 && s.localAI != nil {
					if im, _, err := s.frameCache.GetFrameImage(pr, pr.Duration*0.5, "bwdif30"); err == nil && im != nil {
						if vRegs, vErr := s.localAI.DetectStationLogoWithVLM(im, ch); vErr == nil && len(vRegs) > 0 {
							regions = vRegs
						}
					}
				}
				if len(regions) > 0 {
					SaveLogoProfile(baseDir, ch, pr.DisplayWidth, pr.DisplayHeight, regions)
					logMsg("[logo] Verified %d station watermark region(s) for %s (%dx%d, source=%s)", len(regions), ch, pr.DisplayWidth, pr.DisplayHeight, regions[0].Source)
				}
			}(st.Probe, st.ChannelName)
		}
	}
	go func(inst int, cfgCopy StudioConfig, mediaPath, ch, ev, capAt string, dur float64) {
		if sp, src, comments := AutoSaveNicoCommentsForSession(baseDir, cfgCopy, mediaPath, ch, ev, capAt, dur); len(comments) > 0 {
			logMsg("[nico] Auto-saved %d comments for %s (source=%s -> %s)", len(comments), filepath.Base(mediaPath), src, filepath.Base(sp))
			s.broadcast(inst, map[string]any{
				"type":   "nico_comments_ready",
				"path":   mediaPath,
				"count":  len(comments),
				"source": src,
			})
		}
	}(instanceID, cfgSnap, st.Path, st.ChannelName, st.EventName, st.CapturedAt, st.Probe.Duration)
	s.broadcast(instanceID, map[string]any{
		"type":      "loaded",
		"state":     st,
		"snapshots": s.listRecentSnapshots(),
	})
	if focusWindow {
		go OpenOrFocusStudioWindow(baseDir, port, instanceID, tmpDir)
	}
	return st, nil
}

func parseInstanceID(r *http.Request, body map[string]any) int {
	if body != nil {
		if v, ok := body["instanceId"]; ok {
			switch t := v.(type) {
			case float64:
				if int(t) >= 1 {
					return int(t)
				}
			case int:
				if t >= 1 {
					return t
				}
			}
		}
	}
	if q := strings.TrimSpace(r.URL.Query().Get("instance")); q != "" {
		if n, err := strconv.Atoi(q); err == nil && n >= 1 {
			return n
		}
	}
	if h := strings.TrimSpace(r.Header.Get("X-TVT-Instance")); h != "" {
		if n, err := strconv.Atoi(h); err == nil && n >= 1 {
			return n
		}
	}
	return 1
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(payload)
}

func readJSONBody(r *http.Request) map[string]any {
	b, err := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
	if err != nil || len(b) == 0 {
		return map[string]any{}
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil || m == nil {
		return map[string]any{}
	}
	return m
}

func jsonStr(m map[string]any, key, def string) string {
	if v, ok := m[key]; ok && v != nil {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return def
}

func jsonFloat(m map[string]any, key string, def float64) float64 {
	if v, ok := m[key]; ok && v != nil {
		switch t := v.(type) {
		case float64:
			return t
		case int:
			return float64(t)
		}
	}
	return def
}

func jsonInt(m map[string]any, key string, def int) int {
	if v, ok := m[key]; ok && v != nil {
		switch t := v.(type) {
		case float64:
			return int(t)
		case int:
			return t
		}
	}
	return def
}

func jsonBool(m map[string]any, key string, def bool) bool {
	if v, ok := m[key]; ok && v != nil {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return def
}

func validateWritableDir(raw string) (bool, string, string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false, "", "フォルダパスが空です"
	}
	p := filepath.Clean(raw)
	if err := os.MkdirAll(p, 0755); err != nil {
		return false, raw, fmt.Sprintf("保存先フォルダを作成できません (%s): %v", raw, err)
	}
	tf, err := os.CreateTemp(p, ".tvtchk_*")
	if err != nil {
		return false, raw, fmt.Sprintf("保存先フォルダに書き込みできません (%s): %v", raw, err)
	}
	nm := tf.Name()
	_ = tf.Close()
	_ = os.Remove(nm)
	return true, p, ""
}

func main() {
	initPaths()
	portFlag := flag.Int("port", 0, "HTTP server port")
	instFlag := flag.Int("instance", 1, "Initial instance id for --open")
	parentPIDFlag := flag.Int("parent-pid", 0, "Legacy parent PID watcher")
	openFlag := flag.Bool("open", false, "Open Studio UI on startup")
	standaloneFlag := flag.Bool("standalone", false, "Keep server alive without registered TVTest clients")
	catalogDBFlag := flag.String("catalog-db", "", "Override DuckDB catalog database path")
	warmAIFlag := flag.Bool("warm-ai", false, "Ignored compatibility flag")
	_ = warmAIFlag
	flag.Parse()

	srv := NewStudioServer(*portFlag, *standaloneFlag, *catalogDBFlag)
	globalApp = srv

	if *parentPIDFlag > 0 {
		pid := uint32(*parentPIDFlag)
		srv.mu.Lock()
		srv.clients[pid] = ClientInfo{PID: pid, InstanceID: maxInt(1, *instFlag)}
		srv.mu.Unlock()
		WatchClientPID(pid, func() {
			srv.unregisterClientPID(pid)
		})
	}

	mux := http.NewServeMux()
	subStaticFS, _ := fs.Sub(embeddedStaticFS, "static")
	staticFS := http.FileServer(http.FS(subStaticFS))

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		instID := parseInstanceID(r, nil)
		raw, err := fs.ReadFile(subStaticFS, "index.html")
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		html := strings.Replace(string(raw), "<title>TVT Clip Studio</title>", fmt.Sprintf("<title>TVT Clip Studio [#%d]</title><meta name=\"tvt-instance\" content=\"%d\">", instID, instID), 1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store, must-revalidate")
		_, _ = w.Write([]byte(html))
	})

	mux.HandleFunc("/static/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, must-revalidate")
		http.StripPrefix("/static/", staticFS).ServeHTTP(w, r)
	})

	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		srv.mu.RLock()
		clientCount := len(srv.clients)
		srv.mu.RUnlock()
		writeJSON(w, 200, map[string]any{
			"ok":       true,
			"version":  "2.0-go",
			"port":     srv.port,
			"clients":  clientCount,
			"instance": parseInstanceID(r, nil),
		})
	})

	mux.HandleFunc("/api/clients/register", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		pid := uint32(jsonInt(body, "pid", 0))
		instID := parseInstanceID(r, body)
		_ = srv.getOrCreateInstance(instID)
		if pid > 0 {
			srv.mu.Lock()
			_, exists := srv.clients[pid]
			srv.clients[pid] = ClientInfo{PID: pid, InstanceID: instID}
			cnt := len(srv.clients)
			srv.mu.Unlock()
			if !exists {
				WatchClientPID(pid, func() {
					srv.unregisterClientPID(pid)
				})
			}
			logMsg("Registered TVTest client PID=%d instance=#%d (total=%d)", pid, instID, cnt)
		}
		writeJSON(w, 200, map[string]any{"ok": true, "instanceId": instID})
	})

	mux.HandleFunc("/api/clients/unregister", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		pid := uint32(jsonInt(body, "pid", 0))
		rem := srv.unregisterClientPID(pid)
		writeJSON(w, 200, map[string]any{"ok": true, "remainingClients": rem})
	})

	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		instID := parseInstanceID(r, nil)
		inst := srv.getOrCreateInstance(instID)
		srv.mu.RLock()
		cfg := srv.cfg
		st := inst.CurrentState
		autoSt := inst.AutoStatus
		srv.mu.RUnlock()

		ch, ev := "", ""
		isSample := st == nil
		if st != nil {
			ch = st.ChannelName
			ev = st.EventName
			if st.Loaded && st.Path != "" {
				if st.Probe.HasSubtitles && srv.subCache != nil {
					if _, savedCues := LoadSavedARIBSubtitles(cfg, st.Path); len(savedCues) == 0 {
						go func(inst int, c StudioConfig, pr MediaProbe, chName, evName string) {
							if cs, err := srv.subCache.GetCues(pr); err == nil && len(cs) > 0 {
								if sp, _, sErr := SaveARIBSubtitlesForMedia(c, pr.Path, chName, evName, cs); sErr == nil {
									srv.broadcast(inst, map[string]any{"type": "subtitles_ready", "path": pr.Path, "count": len(cs), "srtPath": sp, "source": "arib"})
								}
							}
						}(instID, cfg, st.Probe, st.ChannelName, st.EventName)
					}
				}
				if _, savedNico := LoadNicoCommentsForMedia(cfg, st.Path); len(savedNico) == 0 {
					go func(inst int, c StudioConfig, mediaPath, chName, evName, capAt string, dur float64) {
						if _, src, comments := AutoSaveNicoCommentsForSession(baseDir, c, mediaPath, chName, evName, capAt, dur); len(comments) > 0 {
							srv.broadcast(inst, map[string]any{"type": "nico_comments_ready", "path": mediaPath, "count": len(comments), "source": src})
						}
					}(instID, cfg, st.Path, st.ChannelName, st.EventName, st.CapturedAt, st.Probe.Duration)
				}
			}
		} else {
			ch = "TV"
			ev = "サンプル番組 #01 [字]"
		}
		stillPrev := ResolveOutputPreview(cfg, "still", ch, ev, "", "", nil, nil, "", "")
		stillPrev["isSample"] = isSample
		gifPrev := ResolveOutputPreview(cfg, "gif", ch, ev, "", "", nil, nil, "", "")
		gifPrev["isSample"] = isSample
		clipPrev := ResolveOutputPreview(cfg, "clip", ch, ev, "", "", nil, nil, "", "")
		clipPrev["isSample"] = isSample

		var stateVal any = st
		if st == nil {
			stateVal = map[string]any{"loaded": false}
		}

		writeJSON(w, 200, map[string]any{
			"instanceId": instID,
			"port":       srv.port,
			"state":      stateVal,
			"snapshots":  srv.listRecentSnapshots(),
			"autoStatus": autoSt,
			"settings":   cfg,
			"pathPreviews": map[string]any{
				"still": stillPrev,
				"gif":   gifPrev,
				"clip":  clipPrev,
			},
			"gifskiAvailable": func() bool {
				_, err := os.Stat(filepath.Join(baseDir, "Tools", "gifski.exe"))
				return err == nil
			}(),
		})
	})

	mux.HandleFunc("/api/events", func(w http.ResponseWriter, r *http.Request) {
		instID := parseInstanceID(r, nil)
		inst := srv.getOrCreateInstance(instID)
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", 500)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.WriteHeader(200)
		flusher.Flush()

		ch := make(chan []byte, 24)
		srv.mu.Lock()
		inst.SSEClients[ch] = true
		srv.mu.Unlock()
		defer func() {
			srv.mu.Lock()
			delete(inst.SSEClients, ch)
			srv.mu.Unlock()
		}()

		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case msg := <-ch:
				_, _ = w.Write(msg)
				flusher.Flush()
			case <-ticker.C:
				_, _ = w.Write([]byte(": keepalive\n\n"))
				flusher.Flush()
			}
		}
	})

	mux.HandleFunc("/api/load", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		var trimIn, trimOut *float64
		if v, ok := body["trimInOffset"]; ok && v != nil {
			f := jsonFloat(body, "trimInOffset", 0)
			trimIn = &f
		}
		if v, ok := body["trimOutOffset"]; ok && v != nil {
			f := jsonFloat(body, "trimOutOffset", 0)
			trimOut = &f
		}
		st, err := srv.loadMedia(
			instID,
			jsonStr(body, "path", ""),
			jsonStr(body, "channelName", ""),
			jsonStr(body, "eventName", ""),
			jsonInt(body, "serviceId", 0),
			jsonInt(body, "videoPid", 0),
			jsonStr(body, "mode", "studio"),
			jsonBool(body, "focusWindow", false),
			trimIn,
			trimOut,
		)
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "state": st})
	})

	mux.HandleFunc("/api/pin_session", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		inst := srv.getOrCreateInstance(instID)
		target := strings.TrimSpace(jsonStr(body, "path", ""))
		if target == "" && inst.CurrentState != nil {
			target = inst.CurrentState.Path
		}
		pinned := jsonBool(body, "pinned", true)
		resolved := srv.resolveExistingPath(target)
		if resolved == "" {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "Session snapshot not found"})
			return
		}
		if sc := srv.readSidecar(resolved); sc != nil {
			sc.Pinned = pinned
			_ = atomicWriteJSON(srv.sidecarPath(resolved), sc)
		}
		srv.mu.Lock()
		if inst.CurrentState != nil && strings.EqualFold(filepath.Clean(inst.CurrentState.Path), filepath.Clean(resolved)) {
			inst.CurrentState.Pinned = pinned
			_ = atomicWriteJSON(srv.activeStatePath(instID), inst.CurrentState)
		}
		srv.mu.Unlock()
		writeJSON(w, 200, map[string]any{"ok": true, "pinned": pinned, "snapshots": srv.listRecentSnapshots()})
	})

	mux.HandleFunc("/api/instant_capture", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		tsPath := jsonStr(body, "path", "")
		tsBytes, err := os.ReadFile(tsPath)
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		srv.mu.RLock()
		cfg := srv.cfg
		srv.mu.RUnlock()
		preset := jsonStr(body, "preset", "")
		if preset == "" {
			preset = cfg.CapturePreset
		}
		var orgPtr *bool
		if v, ok := body["organizeByProgram"]; ok && v != nil {
			b := jsonBool(body, "organizeByProgram", true)
			orgPtr = &b
		}
		chName := jsonStr(body, "channelName", "")
		evName := jsonStr(body, "eventName", "")
		// Never write to clipboard unless explicitly triggered by a clipboard copy button/key
		copyClip := jsonBool(body, "explicitClipboard", false)
		burnSub := jsonBool(body, "burnSubtitles", false)
		suppressLogos := jsonBool(body, "suppressLogos", cfg.SuppressLogos)
		var nicoList []NicoComment
		if jsonBool(body, "burnNicoComments", false) {
			_, nicoList = LoadNicoCommentsForMedia(cfg, tsPath)
		}
		svcID := jsonInt(body, "serviceId", 0)
		vidPID := jsonInt(body, "videoPid", 0)
		subPID := jsonInt(body, "subtitlePid", 0)
		res, err := CaptureFromTSBytesWithOptions(
			baseDir, tsBytes, cfg,
			chName, evName,
			svcID, vidPID, subPID, preset, "bwdif", "png", nil,
			burnSub, suppressLogos, copyClip, false, "interval",
			jsonStr(body, "outputDir", ""), orgPtr, jsonStr(body, "folderStructure", ""),
			nicoList,
		)
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		srv.enqueueCatalogFromResult(res, "still", chName, evName, "", "", "", tsPath, nil)
		if fp, _ := res["path"].(string); fp != "" && srv.catalog != nil {
			delaySec := float64(cfg.CaptureDelayMs) / 1000.0
			go func(raw []byte, outFile, tmpD string, sID, vPID, sPID int, dSec float64) {
				if dlg := ExtractARIBDialogueFromTSBytesForService(raw, tmpD, sID, vPID, sPID, dSec); dlg != "" {
					srv.catalog.EnqueueDialogueUpdate(outFile, dlg, "arib_auto")
				}
			}(tsBytes, fp, cfg.TempDir, svcID, vidPID, subPID, delaySec)
		}
		srv.maybeEnqueueAI(res, instID, false)
		res["previewUrl"] = srv.registerOutputToken(res["path"].(string))
		srv.broadcast(instID, map[string]any{
			"type":    "toast",
			"source":  "instant",
			"message": fmt.Sprintf("静止画保存 (%vs): %s", res["elapsedSec"], res["path"]),
			"result":  res,
		})
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/capture_bytes", func(w http.ResponseWriter, r *http.Request) {
		meta := map[string]any{}
		if hdr := r.Header.Get("X-TVT-Meta"); hdr != "" {
			if raw, err := base64.StdEncoding.DecodeString(hdr); err == nil {
				_ = json.Unmarshal(raw, &meta)
			}
		}
		tsBytes, err := io.ReadAll(io.LimitReader(r.Body, 48*1024*1024))
		if err != nil || len(tsBytes) < 188*10 {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "Empty or too-small TS payload"})
			return
		}
		instID := parseInstanceID(r, meta)
		inst := srv.getOrCreateInstance(instID)
		srv.mu.RLock()
		cfg := srv.cfg
		srv.mu.RUnlock()

		isAuto := jsonBool(meta, "isAuto", false)
		autoMode := jsonStr(meta, "autoMode", cfg.AutoCaptureMode)
		preset := jsonStr(meta, "preset", "")
		if preset == "" {
			if isAuto {
				preset = cfg.AutoCapturePreset
			} else {
				preset = cfg.CapturePreset
			}
		}
		// Pressing V alone must NOT copy to clipboard; require explicitClipboard=true
		copyClip := false
		if !isAuto {
			copyClip = jsonBool(meta, "explicitClipboard", false)
		}
		burnSub := jsonBool(meta, "burnSubtitles", false)
		suppressLogos := jsonBool(meta, "suppressLogos", cfg.SuppressLogos)
		var orgPtr *bool
		if v, ok := meta["organizeByProgram"]; ok && v != nil {
			b := jsonBool(meta, "organizeByProgram", true)
			orgPtr = &b
		}
		chName := jsonStr(meta, "channelName", "")
		evName := jsonStr(meta, "eventName", "")
		svcID := jsonInt(meta, "serviceId", 0)
		vidPID := jsonInt(meta, "videoPid", 0)
		subPID := jsonInt(meta, "subtitlePid", 0)
		res, err := CaptureFromTSBytesWithOptions(
			baseDir, tsBytes, cfg,
			chName, evName,
			svcID, vidPID, subPID, preset, "bwdif", "png", nil,
			burnSub, suppressLogos, copyClip, isAuto, autoMode,
			jsonStr(meta, "outputDir", ""), orgPtr, jsonStr(meta, "folderStructure", ""),
			nil,
		)
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		srv.enqueueCatalogFromResult(res, "still", chName, evName, "", "", "", "", nil)
		if fp, _ := res["path"].(string); fp != "" && srv.catalog != nil {
			if sk, _ := res["skipped"].(bool); !sk {
				delaySec := float64(cfg.CaptureDelayMs) / 1000.0
				go func(raw []byte, outFile, tmpD string, sID, vPID, sPID int, dSec float64) {
					if dlg := ExtractARIBDialogueFromTSBytesForService(raw, tmpD, sID, vPID, sPID, dSec); dlg != "" {
						srv.catalog.EnqueueDialogueUpdate(outFile, dlg, "arib_auto")
					}
				}(tsBytes, fp, cfg.TempDir, svcID, vidPID, subPID, delaySec)
			}
		}
		srv.maybeEnqueueAI(res, instID, false)
		if isAuto {
			srv.mu.Lock()
			inst.AutoStatus.Active = true
			inst.AutoStatus.Mode = autoMode
			if sk, _ := res["skipped"].(bool); sk {
				inst.AutoStatus.Skipped++
				autoCopy := inst.AutoStatus
				srv.mu.Unlock()
				srv.broadcast(instID, map[string]any{"type": "auto_status", "autoStatus": autoCopy})
				writeJSON(w, 200, res)
				return
			}
			inst.AutoStatus.Saved++
			inst.AutoStatus.LastFile, _ = res["filename"].(string)
			autoCopy := inst.AutoStatus
			srv.mu.Unlock()
			res["previewUrl"] = srv.registerOutputToken(res["path"].(string))
			srv.broadcast(instID, map[string]any{
				"type":       "auto_status",
				"source":     "auto",
				"autoStatus": autoCopy,
				"result":     res,
				"message":    fmt.Sprintf("自動連写保存: %s", res["path"]),
			})
			writeJSON(w, 200, res)
			return
		}
		res["previewUrl"] = srv.registerOutputToken(res["path"].(string))
		srv.broadcast(instID, map[string]any{
			"type":    "toast",
			"source":  "instant",
			"message": fmt.Sprintf("高画質キャプチャ (%vs): %s", res["elapsedSec"], res["path"]),
			"result":  res,
		})
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/capture_subtitle_bytes", func(w http.ResponseWriter, r *http.Request) {
		// Dedicated endpoint for TVTest [C] key: captures with ARIB subtitles burned in, without touching clipboard.
		meta := map[string]any{}
		if hdr := r.Header.Get("X-TVT-Meta"); hdr != "" {
			if raw, err := base64.StdEncoding.DecodeString(hdr); err == nil {
				_ = json.Unmarshal(raw, &meta)
			}
		}
		tsBytes, err := io.ReadAll(io.LimitReader(r.Body, 48*1024*1024))
		if err != nil || len(tsBytes) < 188*10 {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "Empty or too-small TS payload"})
			return
		}
		instID := parseInstanceID(r, meta)
		srv.mu.RLock()
		cfg := srv.cfg
		srv.mu.RUnlock()
		preset := jsonStr(meta, "preset", cfg.CapturePreset)
		copyClip := jsonBool(meta, "explicitClipboard", false)
		suppressLogos := jsonBool(meta, "suppressLogos", cfg.SuppressLogos)
		var orgPtr *bool
		if v, ok := meta["organizeByProgram"]; ok && v != nil {
			b := jsonBool(meta, "organizeByProgram", true)
			orgPtr = &b
		}
		chName := jsonStr(meta, "channelName", "")
		evName := jsonStr(meta, "eventName", "")
		svcID := jsonInt(meta, "serviceId", 0)
		vidPID := jsonInt(meta, "videoPid", 0)
		subPID := jsonInt(meta, "subtitlePid", 0)
		res, err := CaptureFromTSBytesWithOptions(
			baseDir, tsBytes, cfg,
			chName, evName,
			svcID, vidPID, subPID, preset, "bwdif", "png", nil,
			true, suppressLogos, copyClip, false, "interval",
			jsonStr(meta, "outputDir", ""), orgPtr, jsonStr(meta, "folderStructure", ""),
			nil,
		)
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		srv.enqueueCatalogFromResult(res, "still", chName, evName, "", "", "", "", nil)
		if fp, _ := res["path"].(string); fp != "" && srv.catalog != nil {
			delaySec := float64(cfg.CaptureDelayMs) / 1000.0
			go func(raw []byte, outFile, tmpD string, sID, vPID, sPID int, dSec float64) {
				if dlg := ExtractARIBDialogueFromTSBytesForService(raw, tmpD, sID, vPID, sPID, dSec); dlg != "" {
					srv.catalog.EnqueueDialogueUpdate(outFile, dlg, "arib_auto")
				}
			}(tsBytes, fp, cfg.TempDir, svcID, vidPID, subPID, delaySec)
		}
		srv.maybeEnqueueAI(res, instID, false)
		res["previewUrl"] = srv.registerOutputToken(res["path"].(string))
		srv.broadcast(instID, map[string]any{
			"type":    "toast",
			"source":  "instant",
			"message": fmt.Sprintf("字幕付きキャプチャ (%vs): %s", res["elapsedSec"], res["path"]),
			"result":  res,
		})
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/auto_status", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		inst := srv.getOrCreateInstance(instID)
		srv.mu.Lock()
		inst.AutoStatus.Active = jsonBool(body, "active", false)
		inst.AutoStatus.Mode = jsonStr(body, "mode", srv.cfg.AutoCaptureMode)
		if jsonBool(body, "reset", false) {
			inst.AutoStatus.Saved = 0
			inst.AutoStatus.Skipped = 0
			ClearAutoFingerprints()
		}
		autoCopy := inst.AutoStatus
		srv.mu.Unlock()
		srv.broadcast(instID, map[string]any{"type": "auto_status", "autoStatus": autoCopy})
		writeJSON(w, 200, map[string]any{"ok": true, "autoStatus": autoCopy})
	})

	mux.HandleFunc("/api/quick_clip", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		p, err := ProbeMedia(jsonStr(body, "path", ""), jsonInt(body, "serviceId", 0), jsonInt(body, "videoPid", 0))
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		srv.mu.RLock()
		cfg := srv.cfg
		srv.mu.RUnlock()
		chName := jsonStr(body, "channelName", "")
		evName := jsonStr(body, "eventName", "")
		res, err := ExportClipWithMeta(p, cfg, chName, evName, 0, p.Duration, "nvenc_h264_60", nil, false, 17, jsonStr(body, "outputDir", ""), "", "", "", "クイック切り出し", []string{"動画切り出し"})
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		dlg, dSrc := srv.resolveDialogueRange(p, 0, p.Duration, "")
		srv.enqueueCatalogFromResult(res, "video", chName, evName, dlg, dSrc, "クイック切り出し", p.Path, nil)
		res["previewUrl"] = srv.registerOutputToken(res["path"].(string))
		srv.broadcast(instID, map[string]any{"type": "toast", "message": fmt.Sprintf("クイック切り出し完了: %s", res["filename"]), "result": res})
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/frame", func(w http.ResponseWriter, r *http.Request) {
		instID := parseInstanceID(r, nil)
		st, err := srv.resolveSessionState(instID, r.URL.Query().Get("path"))
		if err != nil || st == nil {
			http.Error(w, "No media loaded", 404)
			return
		}
		t, _ := strconv.ParseFloat(r.URL.Query().Get("t"), 64)
		deint := r.URL.Query().Get("deint")
		if deint == "" {
			deint = "bwdif60"
		}
		fmtName := r.URL.Query().Get("fmt")
		var data []byte
		var actualT float64
		ctype := "image/jpeg"
		if fmtName == "png" {
			data, actualT, err = srv.frameCache.GetFramePNG(st.Probe, t, deint)
			ctype = "image/png"
		} else {
			data, actualT, err = srv.frameCache.GetFrameJPEG(st.Probe, t, deint)
		}
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("X-Actual-Time", fmt.Sprintf("%.4f", actualT))
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(data)
	})

	mux.HandleFunc("/api/waveform", func(w http.ResponseWriter, r *http.Request) {
		instID := parseInstanceID(r, nil)
		st, err := srv.resolveSessionState(instID, r.URL.Query().Get("path"))
		if err != nil || st == nil {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		_, wavePath, ch := srv.ensureAudioTask(instID, st)
		if ch == nil {
			if raw, rErr := os.ReadFile(wavePath); rErr == nil {
				var wf WaveformResult
				if json.Unmarshal(raw, &wf) == nil {
					writeJSON(w, 200, map[string]any{
						"ok":        true,
						"status":    "ready",
						"hasAudio":  wf.HasAudio,
						"peaks":     wf.Peaks,
						"duration":  wf.Duration,
						"offsetSec": wf.OffsetSec,
					})
					return
				}
			}
		}
		hasAud := st.Probe.AudioStreamIndex != nil || st.Probe.AudioPID > 0
		status := "ready"
		if hasAud {
			status = "preparing"
		}
		writeJSON(w, 200, map[string]any{
			"ok":       true,
			"status":   status,
			"hasAudio": hasAud,
			"peaks":    []float64{},
			"duration": st.Probe.Duration,
		})
	})

	mux.HandleFunc("/api/audio", func(w http.ResponseWriter, r *http.Request) {
		instID := parseInstanceID(r, nil)
		st, err := srv.resolveSessionState(instID, r.URL.Query().Get("path"))
		if err != nil || st == nil {
			http.Error(w, "No media loaded", 404)
			return
		}
		audioPath, _, ch := srv.ensureAudioTask(instID, st)
		if ch != nil {
			select {
			case <-ch:
			case <-time.After(15 * time.Second):
				http.Error(w, "Audio preparation timed out", 503)
				return
			}
		}
		f, err := os.Open(audioPath)
		if err != nil {
			http.Error(w, "No audio track", 404)
			return
		}
		defer f.Close()
		info, _ := f.Stat()
		w.Header().Set("Content-Type", "audio/mp4")
		w.Header().Set("Cache-Control", "no-store")
		http.ServeContent(w, r, filepath.Base(audioPath), info.ModTime(), f)
	})

	mux.HandleFunc("/api/filmstrip", func(w http.ResponseWriter, r *http.Request) {
		instID := parseInstanceID(r, nil)
		st, err := srv.resolveSessionState(instID, r.URL.Query().Get("path"))
		if err != nil || st == nil {
			writeJSON(w, 200, map[string]any{"thumbs": []any{}})
			return
		}
		cnt, _ := strconv.Atoi(r.URL.Query().Get("count"))
		if cnt <= 0 {
			cnt = 14
		}
		writeJSON(w, 200, map[string]any{"thumbs": GetFilmstrip(st.Probe, cnt)})
	})

	mux.HandleFunc("/api/burst_thumbs", func(w http.ResponseWriter, r *http.Request) {
		instID := parseInstanceID(r, nil)
		st, err := srv.resolveSessionState(instID, r.URL.Query().Get("path"))
		if err != nil || st == nil {
			writeJSON(w, 200, map[string]any{"items": []any{}})
			return
		}
		t, _ := strconv.ParseFloat(r.URL.Query().Get("t"), 64)
		deint := r.URL.Query().Get("deint")
		if deint == "" {
			deint = "bwdif60"
		}
		cnt, _ := strconv.Atoi(r.URL.Query().Get("count"))
		if cnt <= 0 {
			cnt = 15
		}
		writeJSON(w, 200, map[string]any{"items": GetBurstThumbs(st.Probe, t, deint, cnt)})
	})

	mux.HandleFunc("/api/export/still", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := srv.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		var cropMap map[string]any
		if c, ok := body["crop"].(map[string]any); ok {
			cropMap = c
		}
		var tagsList []string
		if arr, ok := body["sceneTags"].([]any); ok {
			for _, it := range arr {
				if s, ok := it.(string); ok {
					tagsList = append(tagsList, s)
				}
			}
		}
		var embedPtr, incScenePtr *bool
		if v, ok := body["embedMetadata"]; ok && v != nil {
			b := jsonBool(body, "embedMetadata", true)
			embedPtr = &b
		}
		if v, ok := body["includeSceneInFilename"]; ok && v != nil {
			b := jsonBool(body, "includeSceneInFilename", false)
			incScenePtr = &b
		}
		srv.mu.RLock()
		cfg := srv.cfg
		srv.mu.RUnlock()
		tVal := jsonFloat(body, "t", 0)
		sceneNoteVal := jsonStr(body, "sceneNote", "")
		explicitDlg := jsonStr(body, "dialogue", "")
		suppressLogos := jsonBool(body, "suppressLogos", cfg.SuppressLogos)
		var nicoList []NicoComment
		if jsonBool(body, "burnNicoComments", false) {
			_, nicoList = srv.resolveNicoCommentsForSession(cfg, st)
		}
		res, err := ExportStillWithOptions(
			baseDir, st.Probe, cfg, st.ChannelName, st.EventName,
			tVal, jsonStr(body, "deint", "bwdif60"), jsonStr(body, "format", "png"),
			cropMap, jsonBool(body, "burnSubtitles", false), suppressLogos, jsonBool(body, "copyClipboard", false),
			jsonInt(body, "burstCount", 1), jsonStr(body, "outputDir", ""), jsonStr(body, "enhancePreset", ""),
			jsonStr(body, "folderStructure", ""), st.CapturedAt, sceneNoteVal,
			jsonStr(body, "sceneTags", ""), tagsList, embedPtr, incScenePtr, nicoList,
		)
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		dlg := strings.TrimSpace(explicitDlg)
		dSrc := ""
		if dlg != "" {
			dSrc = "manual"
		}
		srv.enqueueCatalogFromResult(res, "still", st.ChannelName, st.EventName, dlg, dSrc, sceneNoteVal, st.Path, &tVal)
		if st.Probe.HasSubtitles && srv.catalog != nil {
			if fp, _ := res["path"].(string); fp != "" {
				go func(pr MediaProbe, ts float64, ex, outFile string) {
					if resolved, rSrc := srv.resolveDialogueAt(pr, ts, ex); resolved != "" && resolved != ex {
						srv.catalog.EnqueueDialogueUpdate(outFile, resolved, rSrc)
					}
				}(st.Probe, tVal, dlg, fp)
			}
		}
		srv.maybeEnqueueAI(res, instID, jsonBool(body, "skipAutoAI", false))
		res["previewUrl"] = srv.registerOutputToken(res["path"].(string))
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/ai/status", func(w http.ResponseWriter, r *http.Request) {
		if srv.localAI == nil {
			writeJSON(w, 200, map[string]any{"ok": true, "available": false, "mode": "off"})
			return
		}
		st := srv.localAI.Status()
		st["backfillActive"] = srv.aiBackfillActive.Load()
		if srv.catalog != nil {
			if n, err := srv.catalog.CountAIPending(); err == nil {
				st["pendingCount"] = n
			}
		}
		writeJSON(w, 200, st)
	})

	mux.HandleFunc("/api/ai_analyze_frame", func(w http.ResponseWriter, r *http.Request) {
		if srv.localAI == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "Local AI manager unavailable"})
			return
		}
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := srv.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		t := jsonFloat(body, "t", 0)
		deint := jsonStr(body, "deint", "bwdif60")
		img, _, err := srv.frameCache.GetFrameImage(st.Probe, t, deint)
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if cropMap, ok := body["crop"].(map[string]any); ok {
			if cb := NormalizeCrop(cropMap, st.Probe.DisplayWidth, st.Probe.DisplayHeight); cb != nil {
				if subIm, ok := img.(interface {
					SubImage(r image.Rectangle) image.Image
				}); ok {
					img = subIm.SubImage(image.Rect(cb.X, cb.Y, cb.X+cb.W, cb.Y+cb.H))
				}
			}
		}
		aiRes, aErr := srv.localAI.AnalyzeImage(img, st.ChannelName, st.EventName)
		if aErr != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": aErr.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{
			"ok":         true,
			"caption":    aiRes.Caption,
			"cutType":    aiRes.CutType,
			"tags":       aiRes.Tags,
			"characters": aiRes.Characters,
			"webSources": aiRes.WebSources,
			"ocr":        aiRes.OCR,
			"model":      aiRes.Model,
			"elapsedSec": aiRes.ElapsedSec,
		})
	})

	mux.HandleFunc("/api/ai/analyze_sakuga", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		catID := strings.TrimSpace(jsonStr(body, "id", ""))
		if catID != "" {
			if srv.catalog == nil {
				writeJSON(w, 503, map[string]any{"ok": false, "error": "catalog unavailable"})
				return
			}
			rec, err := srv.catalog.GetByID(catID)
			if err != nil || rec == nil {
				writeJSON(w, 404, map[string]any{"ok": false, "error": "対象ファイルが見つかりません"})
				return
			}
			var frames []image.Image
			if rec.MediaType == "video" || rec.MediaType == "gif" {
				dur := rec.DurationSec
				if dur <= 0.2 {
					dur = 2.0
				}
				for i := 0; i < 6; i++ {
					ts := dur * (float64(i) + 0.5) / 6.0
					pngBytes, pErr := runFFmpegPipe("-ss", fmt.Sprintf("%.3f", ts), "-i", rec.FilePath, "-frames:v", "1", "-f", "image2pipe", "-vcodec", "png", "-")
					if pErr == nil {
						if im, _, dErr := image.Decode(bytes.NewReader(pngBytes)); dErr == nil {
							frames = append(frames, im)
						}
					}
				}
			}
			if len(frames) == 0 {
				if raw, rErr := os.ReadFile(rec.FilePath); rErr == nil {
					if im, _, dErr := image.Decode(bytes.NewReader(raw)); dErr == nil {
						frames = append(frames, im)
					}
				}
			}
			if len(frames) == 0 {
				if pngBytes, pErr := runFFmpegPipe("-i", rec.FilePath, "-frames:v", "1", "-f", "image2pipe", "-vcodec", "png", "-"); pErr == nil {
					if im, _, dErr := image.Decode(bytes.NewReader(pngBytes)); dErr == nil {
						frames = append(frames, im)
					}
				}
			}
			evHint := rec.EventRaw
			if evHint == "" {
				evHint = strings.TrimSpace(rec.Program + " " + rec.Episode)
			}
			res, aErr := srv.localAI.AnalyzeSakugaCut(frames, rec.Channel, evHint, 0, rec.DurationSec)
			if aErr != nil {
				writeJSON(w, 500, map[string]any{"ok": false, "error": aErr.Error()})
				return
			}
			var updated *CatalogRecord
			if len(res.Tags) > 0 {
				merged := splitSceneTags(rec.Tags)
				seen := make(map[string]bool, len(merged))
				for _, t := range merged {
					seen[t] = true
				}
				for _, t := range res.Tags {
					if !seen[t] {
						seen[t] = true
						merged = append(merged, t)
					}
				}
				updated, _ = srv.catalog.UpdateEditable(CatalogEditPatch{
					ID:        rec.ID,
					Program:   rec.Program,
					Episode:   rec.Episode,
					Channel:   rec.Channel,
					Dialogue:  rec.Dialogue,
					SceneCut:  rec.SceneCut,
					SceneNote: rec.SceneNote,
					OCRText:   rec.OCRText,
					Tags:      strings.Join(merged, ", "),
				})
			}
			writeJSON(w, 200, map[string]any{"ok": true, "sakuga": res, "item": updated})
			return
		}

		instID := parseInstanceID(r, body)
		st, err := srv.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		tCur := jsonFloat(body, "t", 0)
		cStart := jsonFloat(body, "start", -1)
		cEnd := jsonFloat(body, "end", -1)
		if cStart < 0 || cEnd <= cStart || cEnd-cStart > 20.0 {
			cStart = math.Max(0, tCur-1.25)
			cEnd = math.Min(st.Probe.Duration, tCur+1.25)
		}
		if cEnd <= cStart {
			cEnd = math.Min(st.Probe.Duration, cStart+0.5)
		}
		deint := jsonStr(body, "deint", "bwdif60")
		const sampleCount = 6
		var frames []image.Image
		for i := 0; i < sampleCount; i++ {
			frac := float64(i) / float64(sampleCount-1)
			ts := cStart + (cEnd-cStart)*frac
			if im, _, fErr := srv.frameCache.GetFrameImage(st.Probe, ts, deint); fErr == nil && im != nil {
				frames = append(frames, im)
			}
		}
		if len(frames) == 0 {
			writeJSON(w, 500, map[string]any{"ok": false, "error": "カットのフレーム抽出に失敗しました"})
			return
		}
		res, aErr := srv.localAI.AnalyzeSakugaCut(frames, st.ChannelName, st.EventName, cStart, cEnd)
		if aErr != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": aErr.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "sakuga": res})
	})

	mux.HandleFunc("/api/ocr_frame", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := srv.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		t := jsonFloat(body, "t", 0)
		deint := jsonStr(body, "deint", "bwdif60")
		pngBytes, _, err := srv.frameCache.GetFramePNG(st.Probe, t, deint)
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if cropMap, ok := body["crop"].(map[string]any); ok {
			if cb := NormalizeCrop(cropMap, st.Probe.DisplayWidth, st.Probe.DisplayHeight); cb != nil {
				if img, _, dErr := image.Decode(bytes.NewReader(pngBytes)); dErr == nil {
					if subIm, ok := img.(interface {
						SubImage(r image.Rectangle) image.Image
					}); ok {
						cropped := subIm.SubImage(image.Rect(cb.X, cb.Y, cb.X+cb.W, cb.Y+cb.H))
						var buf bytes.Buffer
						if eErr := png.Encode(&buf, cropped); eErr == nil && buf.Len() > 0 {
							pngBytes = buf.Bytes()
						}
					}
				}
			}
		}
		srv.mu.RLock()
		tmpDir := srv.cfg.TempDir
		srv.mu.RUnlock()
		txt := OCRImageWindowsJA(pngBytes, tmpDir)
		writeJSON(w, 200, map[string]any{"ok": true, "text": txt})
	})

	mux.HandleFunc("/api/export/gif", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := srv.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		var cropMap map[string]any
		if c, ok := body["crop"].(map[string]any); ok {
			cropMap = c
		}
		var segs []GifSegment
		if rawSegs, ok := body["segments"].([]any); ok {
			for _, it := range rawSegs {
				if sm, ok := it.(map[string]any); ok {
					segs = append(segs, GifSegment{
						Start: jsonFloat(sm, "start", 0),
						End:   jsonFloat(sm, "end", 0),
					})
				}
			}
		}
		srv.mu.RLock()
		cfg := srv.cfg
		srv.mu.RUnlock()
		gStart := jsonFloat(body, "start", 0)
		gEnd := jsonFloat(body, "end", 3)
		explicitDlg := jsonStr(body, "dialogue", "")
		suppressLogos := jsonBool(body, "suppressLogos", cfg.SuppressLogos)
		var nicoList []NicoComment
		if jsonBool(body, "burnNicoComments", false) {
			_, nicoList = srv.resolveNicoCommentsForSession(cfg, st)
		}
		res, err := ExportGIFWithOptions(
			baseDir, st.Probe, cfg, st.ChannelName, st.EventName,
			gStart, gEnd,
			jsonStr(body, "encoder", "gifski"), jsonStr(body, "deint", "ivtc24"),
			jsonInt(body, "fps", 24), jsonInt(body, "width", 720), jsonInt(body, "quality", 95),
			jsonFloat(body, "speed", 1.0), jsonBool(body, "boomerang", false),
			cropMap, jsonBool(body, "burnSubtitles", false), suppressLogos,
			jsonStr(body, "outputDir", ""), jsonStr(body, "folderStructure", ""),
			segs, jsonStr(body, "compressLevel", "balanced"), jsonFloat(body, "maxSizeMB", 0),
			st.CapturedAt, jsonBool(body, "xCompatible", true), nicoList,
		)
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		rStart, rEnd := gStart, gEnd
		if len(segs) > 0 {
			rStart, rEnd = segs[0].Start, segs[len(segs)-1].End
		}
		dlg, dSrc := srv.resolveDialogueRange(st.Probe, rStart, rEnd, explicitDlg)
		srv.enqueueCatalogFromResult(res, "gif", st.ChannelName, st.EventName, dlg, dSrc, "", st.Path, &rStart)
		res["previewUrl"] = srv.registerOutputToken(res["path"].(string))
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/compress_gif", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		p := strings.TrimSpace(jsonStr(body, "path", ""))
		if p == "" {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "GIF path is required"})
			return
		}
		srv.mu.RLock()
		cfg := srv.cfg
		srv.mu.RUnlock()
		res, err := CompressExistingGIF(baseDir, p, cfg, jsonFloat(body, "maxSizeMB", 15.0), jsonStr(body, "compressLevel", "high"), jsonBool(body, "xCompatible", true))
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		var pCh, pEv, pDlg, pDSrc, pNote, pSrcPath string
		var pSrcT *float64
		if srv.catalog != nil {
			if par, gErr := srv.catalog.GetByID(CanonicalFileID(p)); gErr == nil && par != nil {
				pCh = par.Channel
				pEv = par.EventRaw
				pDlg = par.Dialogue
				pDSrc = par.DialogueSource
				pNote = par.SceneNote
				pSrcPath = par.SourcePath
				pSrcT = par.SourceTimeSec
			}
		}
		srv.enqueueCatalogFromResult(res, "gif", pCh, pEv, pDlg, pDSrc, pNote, pSrcPath, pSrcT)
		res["previewUrl"] = srv.registerOutputToken(res["path"].(string))
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/export/clip", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := srv.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		var cropMap map[string]any
		if c, ok := body["crop"].(map[string]any); ok {
			cropMap = c
		}
		cStart := jsonFloat(body, "start", 0)
		cEnd := jsonFloat(body, "end", 5)
		explicitDlg := jsonStr(body, "dialogue", "")
		sceneNoteVal := jsonStr(body, "sceneNote", "")
		dlg, dSrc := srv.resolveDialogueRange(st.Probe, cStart, cEnd, explicitDlg)
		srv.mu.RLock()
		cfg := srv.cfg
		srv.mu.RUnlock()
		suppressLogos := jsonBool(body, "suppressLogos", cfg.SuppressLogos)
		var nicoList []NicoComment
		if jsonBool(body, "burnNicoComments", false) {
			_, nicoList = srv.resolveNicoCommentsForSession(cfg, st)
		}
		res, err := ExportClipWithFullOptions(
			st.Probe, cfg, st.ChannelName, st.EventName,
			cStart, cEnd,
			jsonStr(body, "preset", "nvenc_h264_60"), cropMap,
			jsonBool(body, "burnSubtitles", false), suppressLogos, jsonInt(body, "cq", 17),
			jsonStr(body, "outputDir", ""), jsonStr(body, "folderStructure", ""),
			st.CapturedAt, dlg, sceneNoteVal, nil, nicoList,
		)
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		srv.enqueueCatalogFromResult(res, "video", st.ChannelName, st.EventName, dlg, dSrc, sceneNoteVal, st.Path, &cStart)
		res["previewUrl"] = srv.registerOutputToken(res["path"].(string))
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/detect_scroll_scenes", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := srv.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		startSec := jsonFloat(body, "start", 0)
		endSec := jsonFloat(body, "end", 0)
		suppressLogos := jsonBool(body, "suppressLogos", true)
		cands, err := DetectScrollScenes(st.Probe, startSec, endSec, suppressLogos)
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{
			"ok":         true,
			"candidates": cands,
			"count":      len(cands),
		})
	})

	mux.HandleFunc("/api/export/stitch", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := srv.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		var cropMap map[string]any
		if c, ok := body["crop"].(map[string]any); ok {
			cropMap = c
		}
		var tagsList []string
		for _, key := range []string{"sceneTags", "tags"} {
			if arr, ok := body[key].([]any); ok {
				for _, it := range arr {
					if s, ok := it.(string); ok {
						tagsList = append(tagsList, s)
					}
				}
			}
		}
		var embedPtr, incScenePtr *bool
		if v, ok := body["embedMetadata"]; ok && v != nil {
			b := jsonBool(body, "embedMetadata", true)
			embedPtr = &b
		}
		if v, ok := body["includeSceneInFilename"]; ok && v != nil {
			b := jsonBool(body, "includeSceneInFilename", false)
			incScenePtr = &b
		}
		preset := jsonStr(body, "enhancePreset", "")
		if preset == "" {
			preset = jsonStr(body, "preset", "")
		}
		fmtName := jsonStr(body, "format", "")
		if fmtName == "" {
			fmtName = jsonStr(body, "fmt", "png")
		}
		srv.mu.RLock()
		cfg := srv.cfg
		srv.mu.RUnlock()
		sStart := jsonFloat(body, "start", 0)
		sEnd := jsonFloat(body, "end", 0)
		sceneNoteVal := jsonStr(body, "sceneNote", "")
		explicitDlg := jsonStr(body, "dialogue", "")
		res, err := ExportStitch(
			baseDir, st.Probe, cfg, st.ChannelName, st.EventName,
			sStart, sEnd,
			jsonFloat(body, "sampleFps", 12), jsonStr(body, "deint", "bwdif30"),
			preset, fmtName, cropMap,
			jsonBool(body, "burnSubtitles", false),
			jsonBool(body, "suppressLogos", cfg.SuppressLogos),
			jsonBool(body, "autoCrop", true),
			jsonBool(body, "copyClipboard", false),
			jsonStr(body, "outputDir", ""), jsonStr(body, "folderStructure", ""),
			st.CapturedAt, sceneNoteVal, jsonStr(body, "sceneTags", ""),
			tagsList, embedPtr, incScenePtr,
		)
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		dlg, dSrc := srv.resolveDialogueRange(st.Probe, sStart, sEnd, explicitDlg)
		srv.enqueueCatalogFromResult(res, "panorama", st.ChannelName, st.EventName, dlg, dSrc, sceneNoteVal, st.Path, &sStart)
		srv.maybeEnqueueAI(res, instID, jsonBool(body, "skipAutoAI", false))
		res["previewUrl"] = srv.registerOutputToken(res["path"].(string))
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/output_file", func(w http.ResponseWriter, r *http.Request) {
		tok := r.URL.Query().Get("token")
		srv.mu.RLock()
		p := srv.outputTokens[tok]
		srv.mu.RUnlock()
		if p == "" {
			http.NotFound(w, r)
			return
		}
		if _, err := os.Stat(p); err != nil {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, p)
	})

	mux.HandleFunc("/api/open_folder", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		if OpenExplorerSelect(jsonStr(body, "path", "")) {
			writeJSON(w, 200, map[string]any{"ok": true})
		} else {
			writeJSON(w, 404, map[string]any{"ok": false})
		}
	})

	mux.HandleFunc("/api/open_dir", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		p, ok, fb := OpenExplorerDir(jsonStr(body, "path", ""), jsonBool(body, "create", true))
		if ok {
			writeJSON(w, 200, map[string]any{"ok": true, "path": p, "fallback": fb})
		} else {
			writeJSON(w, 404, map[string]any{"ok": false, "error": fmt.Sprintf("Folder not found: %s", p)})
		}
	})

	mux.HandleFunc("/api/copy_file_clipboard", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		p := jsonStr(body, "path", "")
		if _, err := os.Stat(p); err != nil {
			writeJSON(w, 404, map[string]any{"ok": false})
			return
		}
		ok, mode := CopyFileOrImageToClipboard(p)
		writeJSON(w, 200, map[string]any{"ok": ok, "mode": mode})
	})

	mux.HandleFunc("/api/browse_file", func(w http.ResponseWriter, r *http.Request) {
		chosen := BrowseFileDialog(baseDir)
		writeJSON(w, 200, map[string]any{"ok": chosen != "", "path": chosen})
	})

	mux.HandleFunc("/api/browse_folder", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		srv.mu.RLock()
		defDir := srv.cfg.StillOutputDir
		srv.mu.RUnlock()
		initDir := jsonStr(body, "initialDir", defDir)
		title := jsonStr(body, "title", "保存先フォルダを選択")
		chosen := BrowseFolderDialog(baseDir, initDir, title)
		writeJSON(w, 200, map[string]any{"ok": chosen != "", "path": chosen})
	})

	mux.HandleFunc("/api/preview_path", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		inst := srv.getOrCreateInstance(instID)
		srv.mu.RLock()
		cfg := srv.cfg
		st := inst.CurrentState
		srv.mu.RUnlock()

		var ch, ev string
		if _, has := body["channelName"]; has {
			ch = jsonStr(body, "channelName", "")
		} else if st != nil {
			ch = st.ChannelName
		}
		if _, has := body["eventName"]; has {
			ev = jsonStr(body, "eventName", "")
		} else if st != nil {
			ev = st.EventName
		}
		isSample := ev == "" && st == nil
		if isSample {
			if ch == "" {
				ch = "TV"
			}
			ev = "サンプル番組 #01 [字]"
		}
		var subTmplPtr, fileTmplPtr *string
		if _, ok := body["customSubdirTemplate"]; ok {
			v := jsonStr(body, "customSubdirTemplate", "")
			subTmplPtr = &v
		}
		if _, ok := body["customFilenameTemplate"]; ok {
			v := jsonStr(body, "customFilenameTemplate", "")
			fileTmplPtr = &v
		}
		res := ResolveOutputPreview(
			cfg, jsonStr(body, "kind", "still"), ch, ev,
			jsonStr(body, "outputDir", ""), jsonStr(body, "folderStructure", ""),
			subTmplPtr, fileTmplPtr, jsonStr(body, "ext", ""), jsonStr(body, "tag", ""),
		)
		res["isSample"] = isSample
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/normalize_folders", func(w http.ResponseWriter, r *http.Request) {
		srv.mu.RLock()
		roots := []string{filepath.Clean(srv.cfg.StillOutputDir), filepath.Clean(srv.cfg.GifOutputDir), filepath.Clean(srv.cfg.ClipOutputDir)}
		srv.mu.RUnlock()
		seen := make(map[string]bool)
		var results []map[string]any
		renCnt, mrgCnt, movCnt := 0, 0, 0
		for _, rt := range roots {
			abs, _ := filepath.Abs(rt)
			key := strings.ToLower(abs)
			if seen[key] {
				continue
			}
			seen[key] = true
			others := make(map[string]bool)
			for _, o := range roots {
				oAbs, _ := filepath.Abs(o)
				okKey := strings.ToLower(oAbs)
				if okKey != key {
					others[okKey] = true
				}
			}
			res := NormalizeAndMergeOutputDirs(rt, others)
			results = append(results, res)
			renCnt += len(res["renamedDirs"].([]string))
			mrgCnt += len(res["mergedDirs"].([]string))
			movCnt += res["movedFiles"].(int)
		}
		srv.mu.RLock()
		cfgForScan := srv.cfg
		srv.mu.RUnlock()
		if srv.catalog != nil {
			srv.catalog.ScanDirectoriesAsync(cfgForScan)
		}
		writeJSON(w, 200, map[string]any{
			"ok":           true,
			"results":      results,
			"renamedCount": renCnt,
			"mergedCount":  mrgCnt,
			"movedFiles":   movCnt,
		})
	})

	mux.HandleFunc("/api/nico_comments/save", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := srv.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		var raw []byte
		if srcPath := strings.TrimSpace(jsonStr(body, "commentFilePath", "")); srcPath != "" {
			b, rErr := os.ReadFile(srcPath)
			if rErr != nil {
				writeJSON(w, 400, map[string]any{"ok": false, "error": rErr.Error()})
				return
			}
			raw = b
		} else {
			raw = []byte(jsonStr(body, "content", ""))
		}
		srv.mu.RLock()
		cfg := srv.cfg
		srv.mu.RUnlock()
		savedPath, comments, sErr := SaveNicoCommentsForMedia(cfg, st.Path, st.ChannelName, st.EventName, raw)
		if sErr != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": sErr.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{
			"ok":       true,
			"path":     savedPath,
			"count":    len(comments),
			"comments": comments,
		})
	})

	mux.HandleFunc("/api/nico_comments/get", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := srv.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 200, map[string]any{"ok": true, "count": 0, "comments": []NicoComment{}})
			return
		}
		srv.mu.RLock()
		cfg := srv.cfg
		srv.mu.RUnlock()
		savedPath, comments := srv.resolveNicoCommentsForSession(cfg, st)
		if comments == nil {
			comments = []NicoComment{}
		}
		jkID := ResolveJikkyoChannelID(st.ChannelName)
		if jkID == "" {
			jkID = ResolveJikkyoChannelID(st.EventName)
		}
		hint := ""
		if len(comments) == 0 {
			if jkID == "" {
				hint = "実況ID不明"
			} else {
				hint = jkID + " ログ未検出 (NicoJK.iniのlogfileMode=1 / フォルダ設定を確認)"
			}
		}
		writeJSON(w, 200, map[string]any{
			"ok":       true,
			"path":     savedPath,
			"count":    len(comments),
			"jkId":     jkID,
			"hint":     hint,
			"comments": comments,
		})
	})

	mux.HandleFunc("/api/subtitle_cues", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := srv.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 200, map[string]any{"ok": true, "hasSubtitles": false, "cues": []SubtitleCue{}})
			return
		}
		if !st.Probe.HasSubtitles {
			writeJSON(w, 200, map[string]any{"ok": true, "hasSubtitles": false, "cues": []SubtitleCue{}})
			return
		}
		srv.mu.RLock()
		cfgSnap := srv.cfg
		srv.mu.RUnlock()
		// Prefer native libaribb24 ASS cues (preserves per-speaker ARIB colors like green/yellow/cyan/white)
		subDir := strings.TrimSpace(cfgSnap.SubtitlesDir)
		if subDir == "" {
			subDir = filepath.Join(cfgSnap.TempDir, "Subtitles")
		}
		assCachePath := filepath.Join(subDir, subtitleMediaKey(st.Path)+".ass")
		if rawASS, rErr := os.ReadFile(assCachePath); rErr == nil && len(rawASS) > 0 {
			if colorCues := ExtractARIBCuesWithColors(string(rawASS)); len(colorCues) > 0 {
				srv.subCache.SetCues(st.Probe, colorCues)
				writeJSON(w, 200, map[string]any{"ok": true, "hasSubtitles": true, "cues": colorCues, "count": len(colorCues)})
				return
			}
		} else if exASS, aErr := ExtractARIBSubtitlesASS(st.Probe); aErr == nil && strings.Contains(exASS, "Dialogue:") {
			_ = os.MkdirAll(subDir, 0755)
			_ = os.WriteFile(assCachePath, []byte(exASS), 0644)
			if colorCues := ExtractARIBCuesWithColors(exASS); len(colorCues) > 0 {
				srv.subCache.SetCues(st.Probe, colorCues)
				writeJSON(w, 200, map[string]any{"ok": true, "hasSubtitles": true, "cues": colorCues, "count": len(colorCues)})
				return
			}
		}
		if _, saved := LoadSavedARIBSubtitles(cfgSnap, st.Path); len(saved) > 0 {
			srv.subCache.SetCues(st.Probe, saved)
			writeJSON(w, 200, map[string]any{"ok": true, "hasSubtitles": true, "cues": saved, "count": len(saved)})
			return
		}
		cues, cErr := srv.subCache.GetCues(st.Probe)
		if cErr != nil || cues == nil {
			cues = []SubtitleCue{}
		}
		if len(cues) > 0 {
			go func(c StudioConfig, p, ch, ev string, cs []SubtitleCue) {
				_, _, _ = SaveARIBSubtitlesForMedia(c, p, ch, ev, cs)
			}(cfgSnap, st.Path, st.ChannelName, st.EventName, cues)
		}
		writeJSON(w, 200, map[string]any{"ok": true, "hasSubtitles": true, "cues": cues, "count": len(cues)})
	})

	mux.HandleFunc("/api/subtitle_at", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := srv.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		if !st.Probe.HasSubtitles {
			writeJSON(w, 200, map[string]any{"ok": true, "hasSubtitles": false, "dialogue": "", "cueCount": 0})
			return
		}
		cues, cErr := srv.subCache.GetCues(st.Probe)
		if cErr != nil {
			writeJSON(w, 200, map[string]any{"ok": true, "hasSubtitles": true, "dialogue": "", "cueCount": 0, "error": cErr.Error()})
			return
		}
		if len(cues) > 0 {
			srv.mu.RLock()
			cfgSnap := srv.cfg
			srv.mu.RUnlock()
			if _, existing := LoadSavedARIBSubtitles(cfgSnap, st.Path); len(existing) == 0 {
				go func(c StudioConfig, p, ch, ev string, cs []SubtitleCue) {
					_, _, _ = SaveARIBSubtitlesForMedia(c, p, ch, ev, cs)
				}(cfgSnap, st.Path, st.ChannelName, st.EventName, cues)
			}
		}
		var dlg string
		if _, hasEnd := body["end"]; hasEnd {
			dlg = LookupDialogueRange(cues, jsonFloat(body, "start", 0), jsonFloat(body, "end", 0))
		} else {
			dlg = LookupDialogueAt(cues, jsonFloat(body, "t", 0))
		}
		writeJSON(w, 200, map[string]any{
			"ok":           true,
			"hasSubtitles": true,
			"dialogue":     dlg,
			"cueCount":     len(cues),
		})
	})

	mux.HandleFunc("/api/catalog/status", func(w http.ResponseWriter, r *http.Request) {
		if srv.catalog == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "catalog unavailable"})
			return
		}
		writeJSON(w, 200, srv.catalog.Status())
	})

	mux.HandleFunc("/api/catalog/facets", func(w http.ResponseWriter, r *http.Request) {
		if srv.catalog == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "catalog unavailable"})
			return
		}
		res, err := srv.catalog.Facets(r.URL.Query().Get("program"))
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/catalog/search", func(w http.ResponseWriter, r *http.Request) {
		if srv.catalog == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "catalog unavailable"})
			return
		}
		q := r.URL.Query()
		lim, _ := strconv.Atoi(q.Get("limit"))
		off, _ := strconv.Atoi(q.Get("offset"))
		res, err := srv.catalog.Search(CatalogQuery{
			Q:         q.Get("q"),
			MediaType: q.Get("mediaType"),
			Program:   q.Get("program"),
			Episode:   q.Get("episode"),
			DateFrom:  q.Get("dateFrom"),
			DateTo:    q.Get("dateTo"),
			Dialogue:  q.Get("dialogue"),
			Scene:     q.Get("scene"),
			Tag:       q.Get("tag"),
			Sort:      q.Get("sort"),
			Limit:     lim,
			Offset:    off,
		})
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/catalog/item", func(w http.ResponseWriter, r *http.Request) {
		if srv.catalog == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "catalog unavailable"})
			return
		}
		rec, err := srv.catalog.GetByID(r.URL.Query().Get("id"))
		if err != nil {
			writeJSON(w, 404, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "item": rec})
	})

	mux.HandleFunc("/api/catalog/update", func(w http.ResponseWriter, r *http.Request) {
		if srv.catalog == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "catalog unavailable"})
			return
		}
		body := readJSONBody(r)
		patch := CatalogEditPatch{
			ID:        jsonStr(body, "id", ""),
			Program:   jsonStr(body, "program", ""),
			Episode:   jsonStr(body, "episode", ""),
			Channel:   jsonStr(body, "channel", ""),
			Dialogue:  jsonStr(body, "dialogue", ""),
			SceneCut:  jsonStr(body, "sceneCut", ""),
			SceneNote: jsonStr(body, "sceneNote", ""),
			OCRText:   jsonStr(body, "ocrText", ""),
			Tags:      jsonStr(body, "tags", ""),
		}
		rec, err := srv.catalog.UpdateEditable(patch)
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		go AutoLearnFromEditedTags(rec.Program, rec.FilePath, rec.SceneNote, splitSceneTags(rec.Tags))
		srv.broadcast(1, map[string]any{"type": "catalog_updated", "id": rec.ID, "path": rec.FilePath})
		writeJSON(w, 200, map[string]any{"ok": true, "item": rec})
	})

	mux.HandleFunc("/api/ai/learn_character", func(w http.ResponseWriter, r *http.Request) {
		if srv.catalog == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "catalog unavailable"})
			return
		}
		body := readJSONBody(r)
		id := jsonStr(body, "id", "")
		charName := strings.TrimSpace(jsonStr(body, "name", ""))
		if id == "" || charName == "" {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "id とキャラクター名が必要です"})
			return
		}
		rec, err := srv.catalog.GetByID(id)
		if err != nil || rec == nil {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "対象ファイルが見つかりません"})
			return
		}
		prog := strings.TrimSpace(rec.Program)
		if prog == "" {
			prog, _ = ParseProgramAndEpisode(rec.EventRaw, rec.Channel)
		}
		cand, lErr := SaveLearnedCharacterFromFile(prog, charName, rec.FilePath, rec.SceneNote)
		if lErr != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": lErr.Error()})
			return
		}
		// Also prepend learned character name into the item's tags and re-embed into image metadata
		var mergedTags []string
		seenTag := map[string]bool{charName: true}
		mergedTags = append(mergedTags, charName)
		for _, ex := range splitSceneTags(rec.Tags) {
			if ex != "" && !seenTag[ex] {
				seenTag[ex] = true
				mergedTags = append(mergedTags, ex)
			}
		}
		updated, _ := srv.catalog.UpdateEditable(CatalogEditPatch{
			ID:        rec.ID,
			Program:   rec.Program,
			Episode:   rec.Episode,
			Channel:   rec.Channel,
			Dialogue:  rec.Dialogue,
			SceneCut:  rec.SceneCut,
			SceneNote: rec.SceneNote,
			OCRText:   rec.OCRText,
			Tags:      strings.Join(mergedTags, ", "),
		})
		writeJSON(w, 200, map[string]any{"ok": true, "candidate": cand, "item": updated})
	})

	mux.HandleFunc("/api/catalog/delete", func(w http.ResponseWriter, r *http.Request) {
		if srv.catalog == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "catalog unavailable"})
			return
		}
		body := readJSONBody(r)
		id := jsonStr(body, "id", "")
		if err := srv.catalog.DeleteByID(id); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "id": id})
	})

	mux.HandleFunc("/api/catalog/scan", func(w http.ResponseWriter, r *http.Request) {
		if srv.catalog == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "catalog unavailable"})
			return
		}
		srv.mu.RLock()
		cfg := srv.cfg
		srv.mu.RUnlock()
		if r.URL.Query().Get("sync") == "1" {
			cnt, err := srv.catalog.ScanDirectoriesSync(cfg)
			if err != nil {
				writeJSON(w, 409, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true, "started": true, "count": cnt})
			return
		}
		started := srv.catalog.ScanDirectoriesAsync(cfg)
		writeJSON(w, 200, map[string]any{"ok": true, "started": started, "scanning": true})
	})

	mux.HandleFunc("/api/catalog/ai_analyze", func(w http.ResponseWriter, r *http.Request) {
		if srv.catalog == nil || srv.localAI == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "Catalog or Local AI unavailable"})
			return
		}
		body := readJSONBody(r)
		id := jsonStr(body, "id", "")
		rec, err := srv.catalog.GetByID(id)
		if err != nil || rec == nil {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "Item not found"})
			return
		}
		updated, aiRes, aErr := srv.analyzeCatalogRecord(*rec, false)
		if aErr != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": aErr.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "item": updated, "ai": aiRes})
	})

	mux.HandleFunc("/api/catalog/thumb", func(w http.ResponseWriter, r *http.Request) {
		if srv.catalog == nil {
			http.Error(w, "catalog unavailable", 503)
			return
		}
		rec, err := srv.catalog.GetByID(r.URL.Query().Get("id"))
		if err != nil || rec == nil {
			http.NotFound(w, r)
			return
		}
		srv.mu.RLock()
		tmpD := srv.cfg.TempDir
		srv.mu.RUnlock()
		tp, err := EnsureThumbnail(rec, tmpD)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=86400")
		http.ServeFile(w, r, tp)
	})

	mux.HandleFunc("/api/catalog/file", func(w http.ResponseWriter, r *http.Request) {
		if srv.catalog == nil {
			http.Error(w, "catalog unavailable", 503)
			return
		}
		rec, err := srv.catalog.GetByID(r.URL.Query().Get("id"))
		if err != nil || rec == nil {
			http.NotFound(w, r)
			return
		}
		if _, err := os.Stat(rec.FilePath); err != nil {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, rec.FilePath)
	})

	mux.HandleFunc("/api/settings", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		dirKeys := map[string]string{}
		for _, dk := range []string{"stillOutputDir", "gifOutputDir", "clipOutputDir", "tempDir"} {
			if _, has := body[dk]; has {
				ok, norm, errMsg := validateWritableDir(jsonStr(body, dk, ""))
				if !ok {
					writeJSON(w, 400, map[string]any{"ok": false, "error": errMsg})
					return
				}
				dirKeys[dk] = norm
			}
		}

		srv.mu.Lock()
		if v, ok := dirKeys["stillOutputDir"]; ok {
			srv.cfg.StillOutputDir = v
		}
		if v, ok := dirKeys["gifOutputDir"]; ok {
			srv.cfg.GifOutputDir = v
		}
		if v, ok := dirKeys["clipOutputDir"]; ok {
			srv.cfg.ClipOutputDir = v
		}
		if v, ok := dirKeys["tempDir"]; ok {
			srv.cfg.TempDir = v
			srv.sessionsDir = filepath.Join(v, "Sessions")
			_ = os.MkdirAll(srv.sessionsDir, 0755)
			for id, inst := range srv.sessions {
				if inst.CurrentState != nil {
					_ = atomicWriteJSON(filepath.Join(srv.sessionsDir, fmt.Sprintf("active_state_%d.json", id)), inst.CurrentState)
				}
			}
		}
		if s := strings.TrimSpace(jsonStr(body, "capturePreset", "")); s != "" {
			srv.cfg.CapturePreset = s
		}
		if s := strings.TrimSpace(jsonStr(body, "autoCapturePreset", "")); s != "" {
			srv.cfg.AutoCapturePreset = s
		}
		if s := strings.TrimSpace(jsonStr(body, "autoCaptureMode", "")); s != "" {
			srv.cfg.AutoCaptureMode = s
		}
		if _, has := body["folderStructure"]; has {
			fs := strings.TrimSpace(jsonStr(body, "folderStructure", ""))
			if !validFolderStructures[fs] {
				srv.mu.Unlock()
				writeJSON(w, 400, map[string]any{"ok": false, "error": "不正なフォルダ構成: " + fs})
				return
			}
			srv.cfg.FolderStructure = fs
			srv.cfg.OrganizeByProgram = fs != "flat"
		} else if _, has := body["organizeByProgram"]; has {
			org := jsonBool(body, "organizeByProgram", true)
			srv.cfg.OrganizeByProgram = org
			if org {
				srv.cfg.FolderStructure = "program_episode"
			} else {
				srv.cfg.FolderStructure = "flat"
			}
		}
		if _, has := body["customSubdirTemplate"]; has {
			srv.cfg.CustomSubdirTemplate = strings.TrimSpace(jsonStr(body, "customSubdirTemplate", ""))
		}
		if _, has := body["customFilenameTemplate"]; has {
			ft := strings.TrimSpace(jsonStr(body, "customFilenameTemplate", ""))
			if ft == "" {
				ft = "{date}_{time}_{ms}"
			}
			srv.cfg.CustomFilenameTemplate = ft
		}
		if _, has := body["autoCaptureIntervalMs"]; has {
			ms := jsonInt(body, "autoCaptureIntervalMs", srv.cfg.AutoCaptureIntervalMs)
			srv.cfg.AutoCaptureIntervalMs = maxInt(500, minInt(60000, ms))
		}
		if _, has := body["stillCopyClipboard"]; has {
			srv.cfg.StillCopyClipboard = jsonBool(body, "stillCopyClipboard", srv.cfg.StillCopyClipboard)
		}
		if _, has := body["autoCaptureSkipDuplicate"]; has {
			srv.cfg.AutoCaptureSkipDuplicate = jsonBool(body, "autoCaptureSkipDuplicate", srv.cfg.AutoCaptureSkipDuplicate)
		}
		if _, has := body["autoCaptureSkipBlack"]; has {
			srv.cfg.AutoCaptureSkipBlack = jsonBool(body, "autoCaptureSkipBlack", srv.cfg.AutoCaptureSkipBlack)
		}
		if _, has := body["embedSearchMetadata"]; has {
			srv.cfg.EmbedSearchMetadata = jsonBool(body, "embedSearchMetadata", srv.cfg.EmbedSearchMetadata)
		}
		if _, has := body["includeSceneInFilename"]; has {
			srv.cfg.IncludeSceneInFilename = jsonBool(body, "includeSceneInFilename", srv.cfg.IncludeSceneInFilename)
		}
		if _, has := body["ringBufferMB"]; has {
			mb := jsonInt(body, "ringBufferMB", srv.cfg.RingBufferMB)
			srv.cfg.RingBufferMB = maxInt(64, minInt(8192, mb))
		}
		if _, has := body["maxRewindMinutes"]; has {
			rm := jsonInt(body, "maxRewindMinutes", srv.cfg.MaxRewindMinutes)
			srv.cfg.MaxRewindMinutes = maxInt(1, minInt(30, rm))
		}
		if _, has := body["defaultDumpSeconds"]; has {
			ds := jsonInt(body, "defaultDumpSeconds", srv.cfg.DefaultDumpSeconds)
			srv.cfg.DefaultDumpSeconds = maxInt(5, minInt(1800, ds))
		}
		if _, has := body["quickClipSeconds"]; has {
			qs := jsonInt(body, "quickClipSeconds", srv.cfg.QuickClipSeconds)
			srv.cfg.QuickClipSeconds = maxInt(3, minInt(1800, qs))
		}
		if _, has := body["autoLocalAIMetadata"]; has {
			srv.cfg.AutoLocalAIMetadata = jsonBool(body, "autoLocalAIMetadata", srv.cfg.AutoLocalAIMetadata)
		}
		if m := strings.TrimSpace(jsonStr(body, "localAIMode", "")); m == "llama_server" || m == "openai_api" || m == "off" {
			srv.cfg.LocalAIMode = m
		}
		if _, has := body["localAIEndpoint"]; has {
			srv.cfg.LocalAIEndpoint = strings.TrimSpace(jsonStr(body, "localAIEndpoint", ""))
		}
		if m := strings.TrimSpace(jsonStr(body, "localAIModel", "")); m != "" {
			srv.cfg.LocalAIModel = m
		}
		if _, has := body["localAIIdleSec"]; has {
			isec := jsonInt(body, "localAIIdleSec", srv.cfg.LocalAIIdleSec)
			srv.cfg.LocalAIIdleSec = maxInt(30, minInt(1800, isec))
		}
		if _, has := body["suppressLogos"]; has {
			srv.cfg.SuppressLogos = jsonBool(body, "suppressLogos", srv.cfg.SuppressLogos)
		}
		if _, has := body["enableWebCharacterSearch"]; has {
			srv.cfg.EnableWebCharacterSearch = jsonBool(body, "enableWebCharacterSearch", srv.cfg.EnableWebCharacterSearch)
		}
		if rawNico := strings.TrimSpace(jsonStr(body, "nicoCommentsDir", "")); rawNico != "" {
			srv.cfg.NicoCommentsDir = filepath.Clean(rawNico)
		}
		if _, has := body["nicoJKLogDir"]; has {
			rawJK := strings.TrimSpace(jsonStr(body, "nicoJKLogDir", ""))
			if rawJK != "" {
				srv.cfg.NicoJKLogDir = filepath.Clean(rawJK)
			} else {
				srv.cfg.NicoJKLogDir = ""
			}
		}
		if _, has := body["autoFetchNicoComments"]; has {
			srv.cfg.AutoFetchNicoComments = jsonBool(body, "autoFetchNicoComments", srv.cfg.AutoFetchNicoComments)
		}
		if v := strings.TrimSpace(jsonStr(body, "subtitleFontName", "")); v != "" {
			srv.cfg.SubtitleFontName = v
		}
		if _, has := body["subtitleFontSize"]; has {
			srv.cfg.SubtitleFontSize = maxInt(20, minInt(140, jsonInt(body, "subtitleFontSize", srv.cfg.SubtitleFontSize)))
		}
		if v := strings.TrimSpace(jsonStr(body, "subtitleFontColor", "")); v != "" {
			srv.cfg.SubtitleFontColor = v
		}
		if _, has := body["subtitleBgOpacity"]; has {
			f := jsonFloat(body, "subtitleBgOpacity", srv.cfg.SubtitleBgOpacity)
			if f < 0 {
				f = 0
			} else if f > 1 {
				f = 1
			}
			srv.cfg.SubtitleBgOpacity = f
		}
		dbChanged := false
		if _, has := body["catalogDbPath"]; has {
			rawDB := strings.TrimSpace(jsonStr(body, "catalogDbPath", ""))
			if rawDB != "" {
				cleanDB := filepath.Clean(rawDB)
				okDir, _, errMsg := validateWritableDir(filepath.Dir(cleanDB))
				if !okDir {
					srv.mu.Unlock()
					writeJSON(w, 400, map[string]any{"ok": false, "error": errMsg})
					return
				}
				if !strings.EqualFold(cleanDB, filepath.Clean(srv.cfg.CatalogDBPath)) {
					srv.cfg.CatalogDBPath = cleanDB
					dbChanged = true
				}
			}
		}
		cfgCopy := srv.cfg
		srv.mu.Unlock()

		if srv.localAI != nil {
			srv.localAI.UpdateConfig(cfgCopy)
			srv.kickAIBackfill()
		}
		if srv.catalog != nil {
			srv.catalog.UpdateConfig(cfgCopy)
			if dbChanged {
				go srv.catalog.InitialScanIfNeeded(cfgCopy)
			}
		}
		_ = SaveIniConfig(baseDir, iniPath, cfgCopy)
		writeJSON(w, 200, map[string]any{"ok": true, "settings": cfgCopy})
	})

	mux.HandleFunc("/api/shutdown", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true})
		srv.triggerShutdown()
	})

	addr := fmt.Sprintf("127.0.0.1:%d", srv.port)
	httpSrv := &http.Server{
		Addr:    addr,
		Handler: mux,
	}

	logMsg("TVTClipStudio Go server listening on http://%s (standalone=%v)", addr, srv.standalone)
	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logMsg("ListenAndServe error: %v", err)
			srv.triggerShutdown()
		}
	}()

	if *openFlag {
		srv.mu.RLock()
		tmpD := srv.cfg.TempDir
		srv.mu.RUnlock()
		go OpenOrFocusStudioWindow(baseDir, srv.port, maxInt(1, *instFlag), tmpD)
	}

	<-srv.shutdownCh
	logMsg("TVTClipStudio Go server shutting down...")
	_ = httpSrv.Close()
	if srv.localAI != nil {
		srv.localAI.Stop()
	}
	if srv.catalog != nil {
		srv.catalog.Stop()
	}
}

func (s *StudioServer) unregisterClientPID(pid uint32) int {
	s.mu.Lock()
	if pid > 0 {
		delete(s.clients, pid)
	}
	rem := len(s.clients)
	standalone := s.standalone
	s.mu.Unlock()
	if !standalone && rem == 0 {
		logMsg("Last TVTest client exited (PID=%d); shutting down shared server.", pid)
		s.triggerShutdown()
	}
	return rem
}

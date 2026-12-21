package main

import (
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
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

func setLogPath(p string) {
	p = strings.TrimSpace(p)
	if p == "" {
		return
	}
	logMu.Lock()
	logPath = filepath.Clean(p)
	logMu.Unlock()
}

func resolveStudioDataDir(baseDir string, cfg StudioConfig) string {
	if p := strings.TrimSpace(cfg.CatalogDBPath); p != "" {
		dir := filepath.Dir(filepath.Clean(p))
		if dir != "" && dir != "." {
			return dir
		}
	}
	return filepath.Join(baseDir, "Data")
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

type nicoInflightCall struct {
	done chan struct{}
	res  NicoResolveResult
}

type nicoEmptyCacheEntry struct {
	at  time.Time
	res NicoResolveResult
}

type StudioServer struct {
	mu             sync.RWMutex
	cfg            StudioConfig
	port           int
	standalone     bool
	sessionsDir    string
	frameCache     *FrameCache
	subCache       *SubtitleCache
	sessions       map[int]*InstanceSession
	outputTokens   map[string]string
	tokenOrder     []string
	audioJobs      map[string]chan struct{}
	clients        map[uint32]ClientInfo
	nicoMu         sync.Mutex
	nicoInflight   map[string]*nicoInflightCall
	nicoEmptyCache map[string]nicoEmptyCacheEntry
	localAI           *LocalAIManager
	metaQueue         *MetaWriteQueue
	enhanceQueue      *EnhanceQueue
	aribDialogueQueue *ARIBDialogueQueue
	captureGate       *CapturePriorityGate
	catalog           *CatalogManager
	shutdownCh     chan struct{}
	shutdownOnce   sync.Once
	// Automatic AI metadata backfill for library items (see ai_backfill.go)
	aiBackfillKick   chan struct{}
	aiBackfillActive atomic.Bool
}

var reSnapFilenameTime = regexp.MustCompile(`^snap_(20\d{2})(\d{2})(\d{2})_(\d{2})(\d{2})(\d{2})`)

func inferCapturedAtForMedia(mediaPath string) string {
	base := filepath.Base(strings.TrimSpace(mediaPath))
	if m := reSnapFilenameTime.FindStringSubmatch(base); len(m) == 7 {
		if dt, err := time.ParseInLocation("20060102150405", m[1]+m[2]+m[3]+m[4]+m[5]+m[6], time.Local); err == nil {
			return dt.Format("2006-01-02 15:04:05")
		}
	}
	if strings.TrimSpace(mediaPath) != "" {
		if fi, err := os.Stat(mediaPath); err == nil && !fi.ModTime().IsZero() {
			return fi.ModTime().In(time.Local).Format("2006-01-02 15:04:05")
		}
	}
	return time.Now().Format("2006-01-02 15:04:05")
}

func NewStudioServer(portOverride int, standalone bool, catalogDBOverride string) *StudioServer {
	cfg := LoadIniConfig(baseDir, iniPath)
	if strings.TrimSpace(cfg.TempDir) != "" {
		setLogPath(filepath.Join(cfg.TempDir, "TVTClipStudio_server.log"))
	}
	dataDir := resolveStudioDataDir(baseDir, cfg)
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
		frameCache:     NewFrameCache(600),
		subCache:       NewSubtitleCache(16),
		sessions:       make(map[int]*InstanceSession),
		outputTokens:   make(map[string]string),
		audioJobs:      make(map[string]chan struct{}),
		clients:        make(map[uint32]ClientInfo),
		nicoInflight:   make(map[string]*nicoInflightCall),
		nicoEmptyCache: make(map[string]nicoEmptyCacheEntry),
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
		instID := max(1, job.InstanceID)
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
	LoadLogoProfilesFromDir(dataDir)
	SetCastCacheDataDir(dataDir)
	s.captureGate = NewCapturePriorityGate(1200 * time.Millisecond)
	s.metaQueue = NewMetaWriteQueue(s.localAI, 2)
	s.metaQueue.SetCaptureGate(s.captureGate)
	s.metaQueue.SetOnFinalized(s.onOutputFinalized)
	s.enhanceQueue = NewEnhanceQueue(s.metaQueue, s.localAI, func(job EnhanceJob, sizeBytes int64, elapsedSec float64) {
		if s.catalog != nil && sizeBytes > 0 {
			s.catalog.EnqueueFileStatUpdate(job.FilePath, sizeBytes, job.DT.Unix())
		}
		_, tmpStatErr := os.Stat(withTempPrefix(job.FilePath))
		inProg := tmpStatErr == nil
		diskBase := filepath.Base(job.FilePath)
		if dp := resolveExistingOutputPath(job.FilePath); dp != "" {
			diskBase = filepath.Base(dp)
		}
		s.broadcast(max(1, job.InstanceID), map[string]any{
			"type":         "still_enhanced",
			"id":           CanonicalFileID(job.FilePath),
			"path":         job.FilePath,
			"filename":     filepath.Base(job.FilePath),
			"diskFilename": diskBase,
			"inProgress":   inProg,
			"sizeBytes":    sizeBytes,
			"preset":       job.Preset,
			"elapsedSec":   math.Round(elapsedSec*100) / 100,
			"previewUrl":   s.registerOutputToken(job.FilePath),
		})
	})
	s.enhanceQueue.SetCaptureGate(s.captureGate)
	s.enhanceQueue.SetOnFinalized(s.onOutputFinalized)
	s.localAI.SetCaptureGate(s.captureGate, s.enhanceQueue.HasPending)
	s.localAI.SetOnFinalized(s.onOutputFinalized)
	s.aribDialogueQueue = NewARIBDialogueQueue(s.catalog, s.captureGate)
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

func (s *StudioServer) invalidateNicoEmptyCache(mediaPath string) {
	if strings.TrimSpace(mediaPath) == "" {
		return
	}
	key := strings.ToLower(filepath.Clean(mediaPath))
	s.nicoMu.Lock()
	delete(s.nicoEmptyCache, key)
	s.nicoMu.Unlock()
}

func (s *StudioServer) resolveNicoCommentsDetailedForSession(cfg StudioConfig, st *SessionState) NicoResolveResult {
	if st == nil || strings.TrimSpace(st.Path) == "" {
		return NicoResolveResult{}
	}
	jkID := ResolveJikkyoChannelID(st.ChannelName)
	if jkID == "" {
		jkID = ResolveJikkyoChannelID(st.EventName)
	}
	if p, c := LoadNicoCommentsForMedia(cfg, st.Path); len(c) > 0 && !shouldRefreshRecentLocalNicoCache(p, st.CapturedAt, st.Probe.Duration) {
		return NicoResolveResult{SavedPath: p, Source: "cached", Comments: c, JKID: jkID}
	}

	key := strings.ToLower(filepath.Clean(st.Path))
	s.nicoMu.Lock()
	if s.nicoInflight == nil {
		s.nicoInflight = make(map[string]*nicoInflightCall)
	}
	if s.nicoEmptyCache == nil {
		s.nicoEmptyCache = make(map[string]nicoEmptyCacheEntry)
	}
	if call, ok := s.nicoInflight[key]; ok {
		s.nicoMu.Unlock()
		<-call.done
		return call.res
	}
	if ent, ok := s.nicoEmptyCache[key]; ok && nicoNowFunc().Sub(ent.at) < 10*time.Second {
		s.nicoMu.Unlock()
		return ent.res
	}
	call := &nicoInflightCall{done: make(chan struct{})}
	s.nicoInflight[key] = call
	s.nicoMu.Unlock()

	res := AutoSaveNicoCommentsDetailed(baseDir, cfg, st.Path, st.ChannelName, st.EventName, st.CapturedAt, st.Probe.Duration)

	s.nicoMu.Lock()
	delete(s.nicoInflight, key)
	if len(res.Comments) == 0 {
		now := nicoNowFunc()
		if len(s.nicoEmptyCache) >= 64 {
			for k, v := range s.nicoEmptyCache {
				if now.Sub(v.at) >= 10*time.Second {
					delete(s.nicoEmptyCache, k)
				}
			}
			if len(s.nicoEmptyCache) >= 64 {
				s.nicoEmptyCache = make(map[string]nicoEmptyCacheEntry)
			}
		}
		s.nicoEmptyCache[key] = nicoEmptyCacheEntry{at: now, res: res}
	} else {
		delete(s.nicoEmptyCache, key)
	}
	call.res = res
	close(call.done)
	s.nicoMu.Unlock()
	return res
}

func (s *StudioServer) resolveNicoCommentsForSession(cfg StudioConfig, st *SessionState) (string, []NicoComment) {
	res := s.resolveNicoCommentsDetailedForSession(cfg, st)
	return res.SavedPath, res.Comments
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
		statPath := resolveExistingOutputPath(fp)
		if statPath == "" {
			statPath = fp
		}
		if st, err := os.Stat(statPath); err == nil {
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
	s.enqueueMetadataAndAI(res, instID, skip)
}

func (s *StudioServer) onOutputFinalized(instID int, filePath string, sizeBytes int64) {
	if strings.TrimSpace(filePath) == "" {
		return
	}
	if s.catalog != nil && sizeBytes > 0 {
		var mtUnix int64
		if st, err := os.Stat(filePath); err == nil {
			mtUnix = st.ModTime().Unix()
		}
		s.catalog.EnqueueFileStatUpdate(filePath, sizeBytes, mtUnix)
	}
	s.broadcast(max(1, instID), map[string]any{
		"type":       "file_finalized",
		"id":         CanonicalFileID(filePath),
		"path":       filePath,
		"filename":   filepath.Base(filePath),
		"sizeBytes":  sizeBytes,
		"previewUrl": s.registerOutputToken(filePath),
	})
}

func (s *StudioServer) enqueueMetadataAndAI(res map[string]any, instID int, skipAI bool) {
	if res == nil {
		return
	}
	metaJobs, _ := res["_metaJobs"].([]MetaWriteJob)
	delete(res, "_metaJobs")
	rawAI, hasAI := res["_aiJob"].(AIEnrichJob)
	delete(res, "_aiJob")
	enhJob, hasEnh := res["_enhanceJob"].(EnhanceJob)
	delete(res, "_enhanceJob")
	stagedPaths, _ := res["_stagedPaths"].([]string)
	delete(res, "_stagedPaths")

	normKey := func(p string) string {
		return strings.ToLower(filepath.Clean(stripTempPrefix(strings.TrimSpace(p))))
	}
	owned := make(map[string]bool)
	defer func() {
		for _, sp := range stagedPaths {
			if sp != "" && !owned[normKey(sp)] {
				_, _, _ = finalizeTempOutput(sp)
			}
		}
	}()
	updateStatus := func() {
		primary, _ := res["path"].(string)
		if primary == "" {
			return
		}
		if owned[normKey(primary)] {
			res["inProgress"] = true
			res["diskFilename"] = filepath.Base(withTempPrefix(primary))
		} else {
			res["inProgress"] = false
			res["diskFilename"] = filepath.Base(primary)
		}
	}

	effInst := max(1, instID)
	wantAI := !skipAI && hasAI && s.localAI != nil
	if wantAI {
		rawAI.InstanceID = effInst
		rawAI.StagedTemp = false
	}
	if hasEnh {
		enhJob.InstanceID = effInst
		var matchedMeta *MetaWriteJob
		for i := range metaJobs {
			if metaJobs[i].FilePath == enhJob.FilePath {
				mjCopy := metaJobs[i]
				mjCopy.InstanceID = effInst
				matchedMeta = &mjCopy
				break
			}
		}
		if matchedMeta == nil && enhJob.UseEmbed {
			matchedMeta = &MetaWriteJob{
				FilePath:   enhJob.FilePath,
				Ext:        enhJob.Ext,
				Channel:    enhJob.Channel,
				Event:      enhJob.Event,
				DT:         enhJob.DT,
				Width:      enhJob.DispW,
				Height:     enhJob.DispH,
				HasCrop:    enhJob.CropBox != nil,
				Preset:     enhJob.Preset,
				StagedTemp: enhJob.StagedTemp,
				InstanceID: effInst,
			}
		}
		if wantAI && matchedMeta != nil {
			aiCopy := rawAI
			aiCopy.StagedTemp = false
			matchedMeta.AIJob = &aiCopy
		}
		enhJob.MetaJob = matchedMeta
		if s.enhanceQueue != nil && s.enhanceQueue.Enqueue(enhJob) {
			if enhJob.StagedTemp {
				owned[normKey(enhJob.FilePath)] = true
			}
			res["enhanceQueued"] = true
			res["metadataQueued"] = enhJob.UseEmbed
			if wantAI && matchedMeta != nil {
				res["aiMetadataQueued"] = true
			}
			for _, mj := range metaJobs {
				if mj.FilePath == "" || mj.FilePath == enhJob.FilePath {
					continue
				}
				mj.InstanceID = effInst
				if s.metaQueue != nil && s.metaQueue.Enqueue(mj) {
					if mj.StagedTemp {
						owned[normKey(mj.FilePath)] = true
					}
					continue
				}
				if mj.StagedTemp {
					owned[normKey(mj.FilePath)] = true
				}
				go processMetaWriteJob(mj, nil, s.onOutputFinalized)
			}
			updateStatus()
			return
		}
		if enhJob.OwnsTS && enhJob.SrcTSPath != "" {
			_ = os.Remove(enhJob.SrcTSPath)
		}
		res["enhanceQueued"] = false
	}
	if len(metaJobs) > 0 {
		aiAttached := false
		if wantAI {
			for i := range metaJobs {
				if metaJobs[i].FilePath == rawAI.FilePath {
					aiCopy := rawAI
					aiCopy.StagedTemp = false
					metaJobs[i].AIJob = &aiCopy
					aiAttached = true
					break
				}
			}
			if !aiAttached {
				aiCopy := rawAI
				aiCopy.StagedTemp = false
				metaJobs[0].AIJob = &aiCopy
				aiAttached = true
			}
		}
		if s.metaQueue != nil {
			queued := false
			for _, mj := range metaJobs {
				mj.InstanceID = effInst
				if s.metaQueue.Enqueue(mj) {
					if mj.StagedTemp {
						owned[normKey(mj.FilePath)] = true
					}
					queued = true
				}
			}
			res["metadataQueued"] = queued
			if queued && aiAttached {
				res["aiMetadataQueued"] = true
			}
			updateStatus()
			return
		}
		for _, mj := range metaJobs {
			mj.InstanceID = effInst
			if mj.StagedTemp {
				owned[normKey(mj.FilePath)] = true
			}
			processMetaWriteJob(mj, s.localAI, s.onOutputFinalized)
		}
		res["metadataQueued"] = false
		if aiAttached {
			res["aiMetadataQueued"] = true
		}
		updateStatus()
		return
	}
	if wantAI && s.localAI.EnqueueEnrich(rawAI) {
		res["aiMetadataQueued"] = true
	}
	updateStatus()
}

func (s *StudioServer) triggerShutdown() {
	s.shutdownOnce.Do(func() {
		close(s.shutdownCh)
	})
}

func (s *StudioServer) activeStatePath(instanceID int) string {
	return filepath.Join(s.sessionsDir, fmt.Sprintf("active_state_%d.json", max(1, instanceID)))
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
			CapturedAt:  inferCapturedAtForMedia(resolved),
			Probe:       probe,
		}, nil
	}
	if inst.CurrentState != nil && s.resolveExistingPath(inst.CurrentState.Path) != "" {
		return inst.CurrentState, nil
	}
	return nil, nil
}

func (s *StudioServer) loadMediaWithEventText(instanceID int, path, channel, event, eventText string, serviceID, videoPID int, mode string, focusWindow bool, trimInOff, trimOutOff *float64) (*SessionState, error) {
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
		capturedAt = inferCapturedAtForMedia(preserved)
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
	event = enrichEventNameWithEpisode(event, eventText, preserved, nil, serviceID)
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
	if cfgSnap.SuppressLogos && st.ChannelName != "" && st.Probe.DisplayWidth > 0 && st.Probe.DisplayHeight > 0 && st.Probe.Duration >= 15.0 {
		if !HasVerifiedLogoMask(st.ChannelName, st.Probe.DisplayWidth, st.Probe.DisplayHeight) {
			if release, ok := TryBeginLogoProfileLearn(st.ChannelName, st.Probe.DisplayWidth, st.Probe.DisplayHeight); ok {
				go func(pr MediaProbe, ch string) {
					defer release()
					var regions []LogoRegion
					for _, m := range DetectStaticLogoMasksFromMedia(pr, "bwdif30") {
						regions = append(regions, LogoMaskToRegion(m))
					}
					if len(regions) > 0 {
						SaveLogoProfileToDir(resolveStudioDataDir(baseDir, cfgSnap), ch, pr.DisplayWidth, pr.DisplayHeight, regions)
						rg0 := regions[0]
						logMsg("[logo] Verified %d station watermark region(s) for %s (%dx%d, box=%dx%d@%d,%d, source=%s)",
							len(regions), ch, pr.DisplayWidth, pr.DisplayHeight, rg0.W, rg0.H, rg0.X, rg0.Y, rg0.Source)
					}
				}(st.Probe, st.ChannelName)
			}
		}
	}
	go func(inst int, cfgCopy StudioConfig, sess *SessionState) {
		res := s.resolveNicoCommentsDetailedForSession(cfgCopy, sess)
		if len(res.Comments) > 0 {
			logMsg("[nico] Auto-saved %d comments for %s (source=%s -> %s)", len(res.Comments), filepath.Base(sess.Path), res.Source, filepath.Base(res.SavedPath))
			s.broadcast(inst, map[string]any{
				"type":   "nico_comments_ready",
				"path":   sess.Path,
				"count":  len(res.Comments),
				"source": res.Source,
			})
		}
	}(instanceID, cfgSnap, st)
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

func (s *StudioServer) newHTTPMux() *http.ServeMux {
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
		s.mu.RLock()
		clientCount := len(s.clients)
		s.mu.RUnlock()
		writeJSON(w, 200, map[string]any{
			"ok":       true,
			"version":  "2.0-go",
			"port":     s.port,
			"clients":  clientCount,
			"instance": parseInstanceID(r, nil),
		})
	})

	mux.HandleFunc("/api/clients/register", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		pid := uint32(jsonInt(body, "pid", 0))
		instID := parseInstanceID(r, body)
		_ = s.getOrCreateInstance(instID)
		if pid > 0 {
			s.mu.Lock()
			_, exists := s.clients[pid]
			s.clients[pid] = ClientInfo{PID: pid, InstanceID: instID}
			cnt := len(s.clients)
			s.mu.Unlock()
			if !exists {
				WatchClientPID(pid, func() {
					s.unregisterClientPID(pid)
				})
			}
			logMsg("Registered TVTest client PID=%d instance=#%d (total=%d)", pid, instID, cnt)
		}
		writeJSON(w, 200, map[string]any{"ok": true, "instanceId": instID})
	})

	mux.HandleFunc("/api/clients/unregister", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		pid := uint32(jsonInt(body, "pid", 0))
		rem := s.unregisterClientPID(pid)
		writeJSON(w, 200, map[string]any{"ok": true, "remainingClients": rem})
	})

	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		instID := parseInstanceID(r, nil)
		inst := s.getOrCreateInstance(instID)
		s.mu.RLock()
		cfg := s.cfg
		st := inst.CurrentState
		autoSt := inst.AutoStatus
		s.mu.RUnlock()

		ch, ev := "", ""
		isSample := st == nil
		if st != nil {
			ch = st.ChannelName
			ev = st.EventName
			if st.Loaded && st.Path != "" {
				if st.Probe.HasSubtitles && s.subCache != nil {
					if _, savedCues := LoadSavedARIBSubtitles(cfg, st.Path); len(savedCues) == 0 {
						go func(inst int, c StudioConfig, pr MediaProbe, chName, evName string) {
							if cs, err := s.subCache.GetCues(pr); err == nil && len(cs) > 0 {
								if sp, _, sErr := SaveARIBSubtitlesForMedia(c, pr.Path, chName, evName, cs); sErr == nil {
									s.broadcast(inst, map[string]any{"type": "subtitles_ready", "path": pr.Path, "count": len(cs), "srtPath": sp, "source": "arib"})
								}
							}
						}(instID, cfg, st.Probe, st.ChannelName, st.EventName)
					}
				}
				if _, savedNico := LoadNicoCommentsForMedia(cfg, st.Path); len(savedNico) == 0 {
					go func(inst int, c StudioConfig, mediaPath, chName, evName, capAt string, dur float64) {
						if _, src, comments := AutoSaveNicoCommentsForSession(baseDir, c, mediaPath, chName, evName, capAt, dur); len(comments) > 0 {
							s.broadcast(inst, map[string]any{"type": "nico_comments_ready", "path": mediaPath, "count": len(comments), "source": src})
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
			"port":       s.port,
			"state":      stateVal,
			"snapshots":  s.listRecentSnapshots(),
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
		inst := s.getOrCreateInstance(instID)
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
		s.mu.Lock()
		inst.SSEClients[ch] = true
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			delete(inst.SSEClients, ch)
			s.mu.Unlock()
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
		st, err := s.loadMediaWithEventText(
			instID,
			jsonStr(body, "path", ""),
			jsonStr(body, "channelName", ""),
			jsonStr(body, "eventName", ""),
			jsonStr(body, "eventText", ""),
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
		inst := s.getOrCreateInstance(instID)
		target := strings.TrimSpace(jsonStr(body, "path", ""))
		if target == "" && inst.CurrentState != nil {
			target = inst.CurrentState.Path
		}
		pinned := jsonBool(body, "pinned", true)
		resolved := s.resolveExistingPath(target)
		if resolved == "" {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "Session snapshot not found"})
			return
		}
		if sc := s.readSidecar(resolved); sc != nil {
			sc.Pinned = pinned
			_ = atomicWriteJSON(s.sidecarPath(resolved), sc)
		}
		s.mu.Lock()
		if inst.CurrentState != nil && strings.EqualFold(filepath.Clean(inst.CurrentState.Path), filepath.Clean(resolved)) {
			inst.CurrentState.Pinned = pinned
			_ = atomicWriteJSON(s.activeStatePath(instID), inst.CurrentState)
		}
		s.mu.Unlock()
		writeJSON(w, 200, map[string]any{"ok": true, "pinned": pinned, "snapshots": s.listRecentSnapshots()})
	})

	s.registerCaptureRoutes(mux)
	s.registerMediaAndSubtitleRoutes(mux)
	s.registerCatalogAndAIRoutes(mux)
	return mux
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
		srv.clients[pid] = ClientInfo{PID: pid, InstanceID: max(1, *instFlag)}
		srv.mu.Unlock()
		WatchClientPID(pid, func() {
			srv.unregisterClientPID(pid)
		})
	}

	mux := srv.newHTTPMux()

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
		go OpenOrFocusStudioWindow(baseDir, srv.port, max(1, *instFlag), tmpD)
	}

	<-srv.shutdownCh
	logMsg("TVTClipStudio Go server shutting down...")
	_ = httpSrv.Close()
	if srv.frameCache != nil {
		srv.frameCache.Close()
	}
	if srv.enhanceQueue != nil {
		srv.enhanceQueue.Stop(8 * time.Second)
	}
	if srv.aribDialogueQueue != nil {
		srv.aribDialogueQueue.Stop(3 * time.Second)
	}
	if srv.metaQueue != nil {
		srv.metaQueue.Stop(5 * time.Second)
	}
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

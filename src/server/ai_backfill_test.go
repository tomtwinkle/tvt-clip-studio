package main

import (
	"testing"
	"time"
)

func TestMergeCatalogAIPatch_PreserveAndReplaceNote(t *testing.T) {
	rec := CatalogRecord{
		ID:        "id1",
		Program:   "番組A",
		Episode:   "第1話",
		Channel:   "CH",
		Dialogue:  "セリフ",
		SceneCut:  "通常カット",
		SceneNote: "ユーザーメモ",
		OCRText:   "既存OCR",
		Tags:      "既存, 共通",
	}
	ai := LocalAIAnalysis{
		Caption:    "夕暮れの教室で話す二人",
		CutType:    "表情・アップ",
		Characters: []string{"キャラA", "共通"},
		Tags:       []string{"共通", "教室", " ", "夕暮れ"},
	}

	p := mergeCatalogAIPatch(rec, ai, true)
	if !p.MarkAIEnriched {
		t.Fatal("MarkAIEnriched must be true")
	}
	if p.SceneNote != "ユーザーメモ / 夕暮れの教室で話す二人" {
		t.Errorf("preserve note: got %q", p.SceneNote)
	}
	if p.Tags != "キャラA, 共通, 既存, 教室, 夕暮れ" {
		t.Errorf("tags merge/dedupe with character priority: got %q", p.Tags)
	}
	if p.SceneCut != "表情・アップ" {
		t.Errorf("cut type upgrade from 通常カット: got %q", p.SceneCut)
	}
	if p.OCRText != "既存OCR" {
		t.Errorf("empty AI OCR must keep existing: got %q", p.OCRText)
	}
	if p.Program != rec.Program || p.Episode != rec.Episode || p.Channel != rec.Channel || p.Dialogue != rec.Dialogue {
		t.Errorf("identity fields must be kept: %+v", p)
	}

	// Idempotent: caption already contained in note is not appended again
	rec2 := rec
	rec2.SceneNote = p.SceneNote
	if got := mergeCatalogAIPatch(rec2, ai, true).SceneNote; got != p.SceneNote {
		t.Errorf("re-merge should not duplicate caption: got %q", got)
	}

	// Manual re-analysis replaces note, keeps explicit cut type, uses AI OCR
	rec3 := rec
	rec3.SceneCut = "全身"
	ai3 := ai
	ai3.OCR = "新OCR"
	p3 := mergeCatalogAIPatch(rec3, ai3, false)
	if p3.SceneNote != ai.Caption {
		t.Errorf("replace note: got %q", p3.SceneNote)
	}
	if p3.SceneCut != "全身" {
		t.Errorf("explicit cut type must be kept: got %q", p3.SceneCut)
	}
	if p3.OCRText != "新OCR" {
		t.Errorf("AI OCR should be used: got %q", p3.OCRText)
	}

	// Empty AI caption never wipes the existing note
	if got := mergeCatalogAIPatch(rec, LocalAIAnalysis{}, false).SceneNote; got != rec.SceneNote {
		t.Errorf("empty caption must keep note: got %q", got)
	}
}

func TestVideoAISeekSec(t *testing.T) {
	cases := []struct {
		dur, want float64
	}{
		{0, 0.5},
		{2.0, 0.5},
		{4.0, 1.0},
		{60, 2.0},
	}
	for _, c := range cases {
		if got := videoAISeekSec(c.dur); got != c.want {
			t.Errorf("videoAISeekSec(%v) = %v, want %v", c.dur, got, c.want)
		}
	}
}

func newTestLocalAIManager(cfg StudioConfig) *LocalAIManager {
	return &LocalAIManager{
		cfg:        cfg,
		queue:      make(chan AIEnrichJob, 4),
		stopCh:     make(chan struct{}),
		inflight:   make(map[string]bool),
		recentDone: make(map[string]time.Time),
	}
}

func TestLocalAIManager_SaveJobTracking(t *testing.T) {
	cfg := defaultConfig(t.TempDir())
	cfg.EmbedSearchMetadata = true
	cfg.AutoLocalAIMetadata = true
	cfg.LocalAIMode = "openai_api"
	cfg.LocalAIEndpoint = "http://127.0.0.1:9/v1"
	m := newTestLocalAIManager(cfg)

	path := `C:\captures\a.png`
	id := CanonicalFileID(path)
	if m.HasPendingJobs() || m.IsTrackedBySaveJob(id) {
		t.Fatal("fresh manager must be idle")
	}
	if !m.EnqueueEnrich(AIEnrichJob{FilePath: path}) {
		t.Fatal("enqueue should succeed")
	}
	if !m.HasPendingJobs() || !m.IsTrackedBySaveJob(id) {
		t.Fatal("queued job must be tracked")
	}
	<-m.queue
	m.finishJob(path)
	if m.HasPendingJobs() {
		t.Error("finished job must not be pending")
	}
	if !m.IsTrackedBySaveJob(id) {
		t.Error("recently finished job must stay hidden from backfill")
	}
	m.recentDone[id] = time.Now().Add(-recentDoneTTL - time.Second)
	if m.IsTrackedBySaveJob(id) {
		t.Error("expired recentDone entry must not be tracked")
	}
}

func TestLocalAIManager_AutoAnalyzeEnabled(t *testing.T) {
	cfg := defaultConfig(t.TempDir())
	cfg.AutoLocalAIMetadata = true
	cfg.LocalAIMode = "openai_api"
	cfg.LocalAIEndpoint = "http://127.0.0.1:9/v1"
	if !newTestLocalAIManager(cfg).AutoAnalyzeEnabled() {
		t.Error("openai_api with endpoint should be enabled")
	}
	off := cfg
	off.AutoLocalAIMetadata = false
	if newTestLocalAIManager(off).AutoAnalyzeEnabled() {
		t.Error("AutoLocalAIMetadata=false must disable")
	}
	modeOff := cfg
	modeOff.LocalAIMode = "off"
	if newTestLocalAIManager(modeOff).AutoAnalyzeEnabled() {
		t.Error("LocalAIMode=off must disable")
	}
	noEP := cfg
	noEP.LocalAIEndpoint = ""
	if newTestLocalAIManager(noEP).AutoAnalyzeEnabled() {
		t.Error("openai_api without endpoint must be unavailable")
	}
	llama := cfg
	llama.LocalAIMode = "llama_server"
	m := newTestLocalAIManager(llama)
	m.baseDir = t.TempDir()
	if resolveLlamaServerExe(m.baseDir) == "" && m.AutoAnalyzeEnabled() {
		t.Error("llama_server without exe/model must be unavailable")
	}
}

func TestKickAIBackfill_NonBlocking(t *testing.T) {
	var nilSrv *StudioServer
	nilSrv.kickAIBackfill() // must not panic

	s := &StudioServer{aiBackfillKick: make(chan struct{}, 1)}
	s.kickAIBackfill()
	s.kickAIBackfill() // second kick must not block when buffer is full
	if len(s.aiBackfillKick) != 1 {
		t.Errorf("kick buffer len = %d, want 1", len(s.aiBackfillKick))
	}
}

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func setupHTTPTestServer(t *testing.T, withLocalAI bool) (*StudioServer, http.Handler, string) {
	t.Helper()
	tmp := t.TempDir()
	origBase, origIni, origLog := baseDir, iniPath, logPath
	t.Cleanup(func() {
		baseDir, iniPath, logPath = origBase, origIni, origLog
	})

	baseDir = tmp
	iniPath = filepath.Join(tmp, "Plugins", "TVTClipStudio.ini")
	logPath = filepath.Join(tmp, "Temp", "TVTClipStudio_server.log")
	_ = os.MkdirAll(filepath.Dir(iniPath), 0755)
	_ = os.MkdirAll(filepath.Join(tmp, "Temp", "Sessions"), 0755)

	cfg := defaultConfig(tmp)
	cfg.StillCopyClipboard = false
	cfg.CatalogDBPath = filepath.Join(tmp, "Data", "catalog.duckdb")

	srv := &StudioServer{
		cfg:            cfg,
		port:           48099,
		standalone:     true,
		sessionsDir:    filepath.Join(tmp, "Temp", "Sessions"),
		frameCache:     NewFrameCache(16),
		subCache:       NewSubtitleCache(4),
		sessions:       make(map[int]*InstanceSession),
		outputTokens:   make(map[string]string),
		audioJobs:      make(map[string]chan struct{}),
		clients:        make(map[uint32]ClientInfo),
		shutdownCh:     make(chan struct{}),
		aiBackfillKick: make(chan struct{}, 1),
	}
	if withLocalAI {
		cfg.LocalAIMode = "openai_api"
		cfg.LocalAIEndpoint = "http://127.0.0.1:9/v1"
		srv.cfg = cfg
		srv.localAI = &LocalAIManager{
			baseDir:    tmp,
			cfg:        cfg,
			queue:      make(chan AIEnrichJob, 4),
			stopCh:     make(chan struct{}),
			inflight:   make(map[string]bool),
			recentDone: make(map[string]time.Time),
		}
	}
	return srv, srv.newHTTPMux(), tmp
}

func doJSONRequest(t *testing.T, h http.Handler, method, target string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	var bodyReader *bytes.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
		bodyReader = bytes.NewReader(b)
	} else {
		bodyReader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, target, bodyReader)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeRespMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode JSON body %q: %v", rec.Body.String(), err)
	}
	return m
}

func TestHTTPRoutes_StaticHealthStateAndClients(t *testing.T) {
	_, h, _ := setupHTTPTestServer(t, false)

	// GET / injects instance id and no-store header
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/?instance=2", nil))
	if rec.Code != 200 {
		t.Fatalf("GET /: status=%d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "TVT Clip Studio [#2]") || !strings.Contains(body, `content="2"`) {
		t.Errorf("GET /?instance=2 missing injected instance tag")
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store, must-revalidate" {
		t.Errorf("Cache-Control got %q, want no-store, must-revalidate", cc)
	}

	// GET /nonexistent -> 404
	rec404 := httptest.NewRecorder()
	h.ServeHTTP(rec404, httptest.NewRequest(http.MethodGet, "/nonexistent", nil))
	if rec404.Code != 404 {
		t.Errorf("GET /nonexistent: status=%d, want 404", rec404.Code)
	}

	// GET /api/preview_stream without loaded media -> 404
	recStream404 := httptest.NewRecorder()
	h.ServeHTTP(recStream404, httptest.NewRequest(http.MethodGet, "/api/preview_stream", nil))
	if recStream404.Code != http.StatusNotFound {
		t.Errorf("GET /api/preview_stream unloaded: status=%d, want 404", recStream404.Code)
	}

	// GET /static/app.js serves embedded asset with no-store
	recStatic := httptest.NewRecorder()
	h.ServeHTTP(recStatic, httptest.NewRequest(http.MethodGet, "/static/app.js", nil))
	if recStatic.Code != 200 || recStatic.Body.Len() == 0 {
		t.Errorf("GET /static/app.js failed: status=%d len=%d", recStatic.Code, recStatic.Body.Len())
	}
	if cc := recStatic.Header().Get("Cache-Control"); cc != "no-store, must-revalidate" {
		t.Errorf("/static Cache-Control got %q", cc)
	}

	// GET /api/health
	recHealth := doJSONRequest(t, h, http.MethodGet, "/api/health?instance=3", nil)
	if recHealth.Code != 200 {
		t.Fatalf("/api/health status=%d", recHealth.Code)
	}
	hm := decodeRespMap(t, recHealth)
	if ok, _ := hm["ok"].(bool); !ok || int(hm["instance"].(float64)) != 3 {
		t.Errorf("unexpected health payload: %+v", hm)
	}

	// POST /api/clients/register & unregister (pid=0 skips OS process wait)
	recReg := doJSONRequest(t, h, http.MethodPost, "/api/clients/register", map[string]any{"pid": 0, "instanceId": 4})
	if recReg.Code != 200 || int(decodeRespMap(t, recReg)["instanceId"].(float64)) != 4 {
		t.Errorf("register failed: %d %s", recReg.Code, recReg.Body.String())
	}
	recUnreg := doJSONRequest(t, h, http.MethodPost, "/api/clients/unregister", map[string]any{"pid": 0})
	if recUnreg.Code != 200 {
		t.Errorf("unregister failed: %d", recUnreg.Code)
	}

	// GET /api/state when unloaded returns sample previews & loaded: false
	recState := doJSONRequest(t, h, http.MethodGet, "/api/state?instance=1", nil)
	if recState.Code != 200 {
		t.Fatalf("/api/state status=%d", recState.Code)
	}
	sm := decodeRespMap(t, recState)
	stObj, _ := sm["state"].(map[string]any)
	if loaded, _ := stObj["loaded"].(bool); loaded {
		t.Errorf("expected loaded=false on unloaded server, got %+v", stObj)
	}
	previews, _ := sm["pathPreviews"].(map[string]any)
	for _, k := range []string{"still", "gif", "clip"} {
		if _, ok := previews[k]; !ok {
			t.Errorf("pathPreviews missing %q", k)
		}
	}
}

func TestHTTPRoutes_CaptureBytesValidationAndMeta(t *testing.T) {
	_, h, _ := setupHTTPTestServer(t, false)

	ep := "/api/capture_bytes"
	// Empty body -> 400
	req := httptest.NewRequest(http.MethodPost, ep, bytes.NewReader(nil))
	req.Header.Set("X-TVT-Meta", "!!!not-valid-base64!!!")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Errorf("%s empty body: status=%d, want 400", ep, rec.Code)
	}

	// Valid base64 header, too-small TS payload -> 400 without panic
	hdr := base64.StdEncoding.EncodeToString([]byte(`{"channelName":"CH"}`))
	req2 := httptest.NewRequest(http.MethodPost, ep, bytes.NewReader(make([]byte, 100)))
	req2.Header.Set("X-TVT-Meta", hdr)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != 400 {
		t.Errorf("%s tiny body: status=%d, want 400", ep, rec2.Code)
	}

	// Removed legacy endpoint /api/capture_subtitle_bytes should not route
	reqRem := httptest.NewRequest(http.MethodPost, "/api/capture_subtitle_bytes", bytes.NewReader(nil))
	recRem := httptest.NewRecorder()
	h.ServeHTTP(recRem, reqRem)
	if recRem.Code != http.StatusNotFound {
		t.Errorf("removed /api/capture_subtitle_bytes: status=%d, want 404", recRem.Code)
	}
}

func TestHTTPRoutes_AIStatusCatalogAndNicoComments(t *testing.T) {
	srvNil, hNil, tmpNil := setupHTTPTestServer(t, false)

	// /api/ai/status with localAI == nil
	recNilAI := doJSONRequest(t, hNil, http.MethodGet, "/api/ai/status", nil)
	if recNilAI.Code != 200 {
		t.Fatalf("/api/ai/status nil: %d", recNilAI.Code)
	}
	mNilAI := decodeRespMap(t, recNilAI)
	if mNilAI["mode"] != "off" || mNilAI["available"] != false {
		t.Errorf("unexpected nil localAI status: %+v", mNilAI)
	}

	// /api/ai/status with configured localAI reports backfillActive
	srvCfg, hCfg, _ := setupHTTPTestServer(t, true)
	srvCfg.aiBackfillActive.Store(true)
	recCfgAI := doJSONRequest(t, hCfg, http.MethodGet, "/api/ai/status", nil)
	if recCfgAI.Code != 200 {
		t.Fatalf("/api/ai/status configured: %d", recCfgAI.Code)
	}
	mCfgAI := decodeRespMap(t, recCfgAI)
	if mCfgAI["mode"] != "openai_api" || mCfgAI["backfillActive"] != true {
		t.Errorf("unexpected configured localAI status: %+v", mCfgAI)
	}

	// Catalog endpoints cleanly return 503 when catalog == nil
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/catalog/status"},
		{http.MethodPost, "/api/catalog/update"},
		{http.MethodPost, "/api/catalog/delete"},
		{http.MethodPost, "/api/ai/learn_character"},
	} {
		rec := doJSONRequest(t, hNil, tc.method, tc.path, map[string]any{"id": "x", "name": "n"})
		if rec.Code != 503 {
			t.Errorf("%s %s with nil catalog: status=%d, want 503", tc.method, tc.path, rec.Code)
		}
	}

	// Loaded session: nico_comments save + get round-trip
	tsFile := filepath.Join(tmpNil, "sample.ts")
	_ = os.WriteFile(tsFile, []byte("ts"), 0644)
	inst := srvNil.getOrCreateInstance(1)
	inst.CurrentState = &SessionState{
		Loaded:      true,
		Path:        tsFile,
		ChannelName: "サンプルCH",
		EventName:   "サンプル番組",
		CapturedAt:  "2026-12-06 10:00:00",
		Probe:       MediaProbe{Path: tsFile, Duration: 10},
	}

	// Missing content -> 400
	recNicoBad := doJSONRequest(t, hNil, http.MethodPost, "/api/nico_comments/save", map[string]any{"path": tsFile, "content": ""})
	if recNicoBad.Code != 400 {
		t.Errorf("empty nico save: status=%d, want 400", recNicoBad.Code)
	}

	xmlContent := `<packet><chat vpos="150" mail="184">ナイス</chat></packet>`
	recNicoOK := doJSONRequest(t, hNil, http.MethodPost, "/api/nico_comments/save", map[string]any{"path": tsFile, "content": xmlContent})
	if recNicoOK.Code != 200 || int(decodeRespMap(t, recNicoOK)["count"].(float64)) != 1 {
		t.Fatalf("nico save failed: %d %s", recNicoOK.Code, recNicoOK.Body.String())
	}
	recNicoGet := doJSONRequest(t, hNil, http.MethodPost, "/api/nico_comments/get", map[string]any{"path": tsFile})
	if recNicoGet.Code != 200 || int(decodeRespMap(t, recNicoGet)["count"].(float64)) != 1 {
		t.Fatalf("nico get failed: %d %s", recNicoGet.Code, recNicoGet.Body.String())
	}

	// /api/output_file unknown 404 vs registered token 200
	recOut404 := httptest.NewRecorder()
	hNil.ServeHTTP(recOut404, httptest.NewRequest(http.MethodGet, "/api/output_file?token=missing", nil))
	if recOut404.Code != 404 {
		t.Errorf("unknown output_file token: status=%d, want 404", recOut404.Code)
	}
	sampleOut := filepath.Join(tmpNil, "out.txt")
	_ = os.WriteFile(sampleOut, []byte("hello-output"), 0644)
	tokURL := srvNil.registerOutputToken(sampleOut)
	recOutOK := httptest.NewRecorder()
	hNil.ServeHTTP(recOutOK, httptest.NewRequest(http.MethodGet, tokURL, nil))
	if recOutOK.Code != 200 || recOutOK.Body.String() != "hello-output" {
		t.Errorf("valid output_file token failed: status=%d body=%q", recOutOK.Code, recOutOK.Body.String())
	}
}

func TestHTTPRoutes_SettingsPersistAndClamp(t *testing.T) {
	srv, h, tmp := setupHTTPTestServer(t, false)
	capDir := filepath.Join(tmp, "cap")
	gifDir := filepath.Join(tmp, "gif")
	clipDir := filepath.Join(tmp, "clip")
	tmpDir := filepath.Join(tmp, "worktmp")

	subDir := filepath.Join(tmp, "subs")
	nicoDir := filepath.Join(tmp, "nico")

	// Reject invalid folderStructure and invalid cKeyCaptureMode
	recBad := doJSONRequest(t, h, http.MethodPost, "/api/settings", map[string]any{
		"folderStructure": "invalid_structure",
	})
	if recBad.Code != 400 {
		t.Errorf("invalid folderStructure: status=%d, want 400", recBad.Code)
	}
	recBadCKey := doJSONRequest(t, h, http.MethodPost, "/api/settings", map[string]any{
		"cKeyCaptureMode": "invalid_mode",
	})
	if recBadCKey.Code != 400 {
		t.Errorf("invalid cKeyCaptureMode: status=%d, want 400", recBadCKey.Code)
	}
	recBadInstant := doJSONRequest(t, h, http.MethodPost, "/api/settings", map[string]any{
		"instantCaptureMode": "invalid_instant",
	})
	if recBadInstant.Code != 400 {
		t.Errorf("invalid instantCaptureMode: status=%d, want 400", recBadInstant.Code)
	}

	// Valid settings with out-of-range numeric clamps
	recOK := doJSONRequest(t, h, http.MethodPost, "/api/settings", map[string]any{
		"stillOutputDir":                capDir,
		"gifOutputDir":                  gifDir,
		"clipOutputDir":                 clipDir,
		"tempDir":                       tmpDir,
		"subtitlesDir":                  subDir,
		"nicoCommentsDir":               nicoDir,
		"stillCopyClipboard":            true,
		"suppressLogos":                 false,
		"enableWebCharacterSearch":      false,
		"autoFetchNicoComments":         false,
		"subtitleFontSize":              999,
		"subtitleBgOpacity":             2.5,
		"cKeyCaptureMode":               "nico",
		"instantCaptureMode":            "with_sub",
		"captureDelayMs":                9999,
		"quickClipSeconds":              9999,
		"autoCaptureDuplicateThreshold": 99.0,
		"autoCaptureSceneThreshold":     0.1,
		"folderStructure":               "date_program",
	})
	if recOK.Code != 200 {
		t.Fatalf("/api/settings failed: %d %s", recOK.Code, recOK.Body.String())
	}
	sm := decodeRespMap(t, recOK)
	settings, _ := sm["settings"].(map[string]any)
	if settings["cKeyCaptureMode"] != "nico" {
		t.Errorf("cKeyCaptureMode = %v, want nico", settings["cKeyCaptureMode"])
	}
	for _, nextMode := range []string{"arib", "nico_arib"} {
		recMode := doJSONRequest(t, h, http.MethodPost, "/api/settings", map[string]any{"cKeyCaptureMode": nextMode})
		if recMode.Code != 200 {
			t.Fatalf("/api/settings(%s) failed: %d %s", nextMode, recMode.Code, recMode.Body.String())
		}
		mResp, _ := decodeRespMap(t, recMode)["settings"].(map[string]any)
		if mResp["cKeyCaptureMode"] != nextMode {
			t.Errorf("cKeyCaptureMode = %v, want %s", mResp["cKeyCaptureMode"], nextMode)
		}
	}
	if settings["instantCaptureMode"] != "with_sub" {
		t.Errorf("instantCaptureMode = %v, want with_sub", settings["instantCaptureMode"])
	}
	for _, nextIM := range []string{"with_sub_nico", "single"} {
		recIM := doJSONRequest(t, h, http.MethodPost, "/api/settings", map[string]any{"instantCaptureMode": nextIM})
		if recIM.Code != 200 {
			t.Fatalf("/api/settings(instantCaptureMode=%s) failed: %d %s", nextIM, recIM.Code, recIM.Body.String())
		}
		imResp, _ := decodeRespMap(t, recIM)["settings"].(map[string]any)
		if imResp["instantCaptureMode"] != nextIM {
			t.Errorf("instantCaptureMode = %v, want %s", imResp["instantCaptureMode"], nextIM)
		}
	}
	if int(settings["subtitleFontSize"].(float64)) != 140 {
		t.Errorf("subtitleFontSize clamp max = %v, want 140", settings["subtitleFontSize"])
	}
	if settings["subtitleBgOpacity"].(float64) != 1.0 {
		t.Errorf("subtitleBgOpacity clamp max = %v, want 1.0", settings["subtitleBgOpacity"])
	}
	if int(settings["captureDelayMs"].(float64)) != 3000 || int(settings["quickClipSeconds"].(float64)) != 1800 {
		t.Errorf("captureDelayMs/quickClipSeconds clamp mismatch: %+v", settings)
	}
	if settings["autoCaptureDuplicateThreshold"].(float64) != 50.0 || settings["autoCaptureSceneThreshold"].(float64) != 1.0 {
		t.Errorf("auto-capture threshold clamp mismatch: %+v", settings)
	}
	if settings["suppressLogos"] != false || settings["enableWebCharacterSearch"] != false || settings["stillCopyClipboard"] != true || settings["autoFetchNicoComments"] != false {
		t.Errorf("boolean settings not persisted: %+v", settings)
	}

	reloaded := LoadIniConfig(tmp, iniPath)
	if reloaded.SubtitleFontSize != 140 || reloaded.SuppressLogos || reloaded.EnableWebCharacterSearch || !reloaded.StillCopyClipboard || reloaded.FolderStructure != "date_program" ||
		reloaded.CaptureDelayMs != 3000 || reloaded.QuickClipSeconds != 1800 || reloaded.AutoCaptureDuplicateThresh != 50.0 || reloaded.AutoCaptureSceneThresh != 1.0 ||
		reloaded.SubtitlesDir != filepath.Clean(subDir) || reloaded.NicoCommentsDir != filepath.Clean(nicoDir) || reloaded.AutoFetchNicoComments {
		t.Errorf("INI reload mismatch: %+v", reloaded)
	}

	// /api/shutdown closes shutdownCh idempotently
	recShut := doJSONRequest(t, h, http.MethodPost, "/api/shutdown", nil)
	if recShut.Code != 200 {
		t.Errorf("/api/shutdown status=%d", recShut.Code)
	}
	select {
	case <-srv.shutdownCh:
	default:
		t.Errorf("expected shutdownCh to be closed")
	}
}

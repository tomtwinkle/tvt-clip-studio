package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestResolveCaptureStillOptions(t *testing.T) {
	base := defaultConfig(t.TempDir())
	base.CapturePreset = "fast_deblock"
	base.AutoCapturePreset = "inherit"
	base.StillFormat = "jpg_q98"
	base.StillDeint = "bwdif30"
	base.InstantCaptureMode = "with_sub_nico"
	base.Upscale4K = true
	base.AutoCaptureUpscale = false

	p, d, f, m, up := resolveCaptureStillOptions(base, nil, true, false, false)
	if p != "fast_deblock" || d != "bwdif30" || f != "jpg_q98" || m != "with_sub_nico" || !up {
		t.Fatalf("inherit auto got (%q,%q,%q,%q,%v)", p, d, f, m, up)
	}

	// Explicit distinct AutoCapturePreset overrides CapturePreset on isAuto=true.
	distinct := base
	distinct.AutoCapturePreset = "pure"
	distinct.Upscale4K = false
	distinct.AutoCaptureUpscale = true
	p, d, f, m, up = resolveCaptureStillOptions(distinct, nil, true, false, false)
	if p != "pure" || d != "bwdif30" || f != "jpg_q98" || m != "with_sub_nico" || !up {
		t.Fatalf("distinct auto got (%q,%q,%q,%q,%v)", p, d, f, m, up)
	}

	// Explicit meta overrides take precedence; burnSub forces single mode.
	p, d, f, m, up = resolveCaptureStillOptions(base, map[string]any{
		"preset": "sharp_deblock",
		"deint":  "ivtc24",
		"format": "webp_q95",
	}, true, true, false)
	if p != "sharp_deblock" || d != "ivtc24" || f != "webp_q95" || m != "single" || !up {
		t.Fatalf("explicit meta override got (%q,%q,%q,%q,%v)", p, d, f, m, up)
	}

	// Non-auto still capture ignores AutoCapturePreset and AutoCaptureUpscale.
	p, d, f, m, up = resolveCaptureStillOptions(distinct, nil, false, false, false)
	if p != "fast_deblock" || d != "bwdif30" || f != "jpg_q98" || m != "with_sub_nico" || up {
		t.Fatalf("non-auto got (%q,%q,%q,%q,%v)", p, d, f, m, up)
	}
}

func makeSyntheticTSWithDummySubPID(t *testing.T, subPID int) []byte {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	tsPath := filepath.Join(dir, "sample.ts")
	cmd := exec.Command(ffmpegExe(), "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=1440x1080:rate=29.97:duration=4",
		"-c:v", "mpeg2video", "-b:v", "8000k", "-bf", "2",
		"-flags", "+ilme+ildct", "-top", "1",
		"-aspect", "16:9", "-f", "mpegts", tsPath,
	)
	hideCmdWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg sample TS generation failed: %v %s", err, string(out))
	}
	tsBytes, err := os.ReadFile(tsPath)
	if err != nil {
		t.Fatal(err)
	}
	if subPID > 0 {
		// Append a single valid 188-byte TS packet carrying payload for subPID so
		// tsHasPacketsForPID sees subtitle packets without altering the MPEG-2 stream.
		pkt := make([]byte, 188)
		pkt[0] = 0x47
		pkt[1] = 0x40 | byte((subPID>>8)&0x1F)
		pkt[2] = byte(subPID & 0xFF)
		pkt[3] = 0x10
		tsBytes = append(tsBytes, pkt...)
	}
	return tsBytes
}

func decodeImageFileNRGBA(t *testing.T, path string) *image.NRGBA {
	t.Helper()
	diskPath := path
	if _, err := os.Stat(diskPath); err != nil {
		diskPath = withTempPrefix(path)
	}
	raw, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatalf("read image %s: %v", path, err)
	}
	im, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("decode image %s: %v", path, err)
	}
	return toNRGBA(im)
}

func postCaptureBytes(t *testing.T, srv *StudioServer, tsBytes []byte, meta map[string]any) map[string]any {
	t.Helper()
	rawMeta, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/capture_bytes", bytes.NewReader(tsBytes))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-TVT-Meta", base64.StdEncoding.EncodeToString(rawMeta))
	rec := httptest.NewRecorder()
	srv.handleCaptureBytes(rec, req)
	if rec.Code != 200 {
		t.Fatalf("/api/capture_bytes failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response JSON: %v body=%s", err, rec.Body.String())
	}
	return out
}

func TestAutoCaptureF9_BurnsSubtitlesNicoAndRespectsStillOptions(t *testing.T) {
	const testSubPID = 0x0130
	tsBytes := makeSyntheticTSWithDummySubPID(t, testSubPID)

	// Stub ARIB extraction to return deterministic native ASS dialogue spanning the entire clip.
	var subCalls atomic.Int32
	origExtract := extractARIBSubtitlesASSFn
	origNow := nicoNowFunc
	t.Cleanup(func() {
		extractARIBSubtitlesASSFn = origExtract
		nicoNowFunc = origNow
		autoFpMu.Lock()
		delete(lastAutoFp, "Sample Show/第01話")
		autoFpMu.Unlock()
	})
	extractARIBSubtitlesASSFn = func(pr MediaProbe) (string, error) {
		subCalls.Add(1)
		return "[Script Info]\n" +
			"ScriptType: v4.00+\n" +
			"PlayResX: 1920\n" +
			"PlayResY: 1080\n" +
			"[V4+ Styles]\n" +
			"Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding\n" +
			"Style: Default,Yu Gothic UI,72,&H00FFFFFF,&H000000FF,&H00000000,&H99000000,-1,0,0,0,100,100,0,0,1,4,0,2,80,80,80,1\n" +
			"[Events]\n" +
			"Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n" +
			"Dialogue: 0,0:00:00.00,0:00:10.00,Default,,0,0,0,,{\\pos(960,940)}Sample Auto Capture Subtitle\n", nil
	}

	fixedNow := time.Date(2026, 12, 10, 21, 0, 10, 0, time.Local)
	nicoNowFunc = func() time.Time { return fixedNow }

	resetAutoFP := func() {
		autoFpMu.Lock()
		delete(lastAutoFp, "Sample Show/第01話")
		autoFpMu.Unlock()
	}

	newSrv := func(t *testing.T, applyCfg func(*StudioConfig, string)) (*StudioServer, http.Handler) {
		srv, h, tmp := setupHTTPTestServer(t, false)
		jkRoot := filepath.Join(tmp, "nicojk")
		jkChDir := filepath.Join(jkRoot, "jk211")
		if err := os.MkdirAll(jkChDir, 0755); err != nil {
			t.Fatal(err)
		}
		logLine := fmt.Sprintf("<chat date=\"%d\" mail=\"ue big\">Sample Live Comment</chat>\n", fixedNow.Unix()-2)
		if err := os.WriteFile(filepath.Join(jkChDir, fmt.Sprintf("%d.txt", fixedNow.Unix()-60)), []byte(logLine), 0644); err != nil {
			t.Fatal(err)
		}
		cfg := defaultConfig(tmp)
		cfg.StillOutputDir = filepath.Join(tmp, "out")
		cfg.TempDir = filepath.Join(tmp, "tmp")
		cfg.NicoJKLogDir = jkRoot
		cfg.AutoLocalAIMetadata = false
		cfg.EmbedSearchMetadata = true
		cfg.SuppressLogos = false
		cfg.CaptureDelayMs = 300
		cfg.AutoCaptureSkipBlack = true
		cfg.AutoCaptureSkipDuplicate = true
		cfg.AutoCaptureSceneThresh = 12.0
		applyCfg(&cfg, tmp)
		_ = os.MkdirAll(cfg.StillOutputDir, 0755)
		_ = os.MkdirAll(cfg.TempDir, 0755)
		srv.mu.Lock()
		srv.cfg = cfg
		srv.sessionsDir = filepath.Join(cfg.TempDir, "Sessions")
		srv.mu.Unlock()
		return srv, h
	}

	meta := map[string]any{
		"instanceId":  1,
		"channelName": "BS11",
		"eventName":   "Sample Show #01",
		"subtitlePid": testSubPID,
		"isAuto":      true,
		"autoMode":    "scene",
	}

	// Case A: F9 with_sub + Upscale4K=true (AutoCaptureUpscale=false) -> 4K clean + _sub PNGs.
	resetAutoFP()
	subCalls.Store(0)
	srvA, _ := newSrv(t, func(cfg *StudioConfig, _ string) {
		cfg.CapturePreset = "pure"
		cfg.AutoCapturePreset = "inherit"
		cfg.StillFormat = "png"
		cfg.StillDeint = "bwdif30"
		cfg.InstantCaptureMode = "with_sub"
		cfg.Upscale4K = true
		cfg.UpscaleScale = "4k"
		cfg.UpscaleMethod = "lanczos"
		cfg.AutoCaptureUpscale = false
	})

	resA := postCaptureBytes(t, srvA, tsBytes, meta)
	if sk, _ := resA["skipped"].(bool); sk {
		t.Fatalf("expected first F9 frame to save, got skipped=%v", resA)
	}
	if subCalls.Load() == 0 {
		t.Fatalf("expected ARIB subtitle extraction to be called for saved F9 frame")
	}
	pathsA, _ := resA["paths"].([]any)
	variantsA, _ := resA["variants"].([]any)
	if len(pathsA) != 2 || len(variantsA) != 2 || variantsA[0] != "clean" || variantsA[1] != "sub" {
		t.Fatalf("unexpected Case A variants=%v paths=%v", variantsA, pathsA)
	}
	cleanA := decodeImageFileNRGBA(t, pathsA[0].(string))
	subA := decodeImageFileNRGBA(t, pathsA[1].(string))
	if cleanA.Bounds().Dx() != 3840 || cleanA.Bounds().Dy() != 2160 {
		t.Fatalf("expected F9 clean image 3840x2160 via Upscale4K, got %dx%d", cleanA.Bounds().Dx(), cleanA.Bounds().Dy())
	}
	if subA.Bounds().Dx() != 3840 || subA.Bounds().Dy() != 2160 {
		t.Fatalf("expected F9 sub image 3840x2160 via Upscale4K, got %dx%d", subA.Bounds().Dx(), subA.Bounds().Dy())
	}
	if !imagesVisiblyDiffer(cleanA, subA) {
		t.Fatalf("expected F9 _sub image to visibly differ from clean image (subtitle burn missing)")
	}

	// Duplicate/unchanged frame in F9 scene mode must skip cleanly without invoking subtitle extraction.
	subCalls.Store(0)
	resSkip := postCaptureBytes(t, srvA, tsBytes, meta)
	if sk, _ := resSkip["skipped"].(bool); !sk || resSkip["reason"] != "no_scene_change" {
		t.Fatalf("expected unchanged F9 frame to skip with no_scene_change, got %+v", resSkip)
	}
	if subCalls.Load() != 0 {
		t.Fatalf("expected 0 subtitle extractions on skipped F9 frame, got %d", subCalls.Load())
	}

	// Case B: F9 with_sub_nico + StillFormat=jpg_q98 -> clean, sub, sub_nico JPGs all visibly distinct.
	resetAutoFP()
	subCalls.Store(0)
	srvB, _ := newSrv(t, func(cfg *StudioConfig, _ string) {
		cfg.CapturePreset = "pure"
		cfg.AutoCapturePreset = "inherit"
		cfg.StillFormat = "jpg_q98"
		cfg.StillDeint = "bwdif30"
		cfg.InstantCaptureMode = "with_sub_nico"
		cfg.Upscale4K = false
		cfg.AutoCaptureUpscale = false
	})

	resB := postCaptureBytes(t, srvB, tsBytes, meta)
	if sk, _ := resB["skipped"].(bool); sk {
		t.Fatalf("expected Case B F9 frame to save, got %+v", resB)
	}
	pathsB, _ := resB["paths"].([]any)
	variantsB, _ := resB["variants"].([]any)
	if len(pathsB) != 3 || len(variantsB) != 3 || variantsB[0] != "clean" || variantsB[1] != "sub" || variantsB[2] != "sub_nico" {
		t.Fatalf("unexpected Case B variants=%v paths=%v", variantsB, pathsB)
	}
	for i, rp := range pathsB {
		if !strings.HasSuffix(strings.ToLower(rp.(string)), ".jpg") {
			t.Fatalf("expected .jpg output for StillFormat=jpg_q98 at index %d, got %s", i, rp)
		}
	}
	cleanB := decodeImageFileNRGBA(t, pathsB[0].(string))
	subB := decodeImageFileNRGBA(t, pathsB[1].(string))
	subNicoB := decodeImageFileNRGBA(t, pathsB[2].(string))
	if cleanB.Bounds().Dx() != 1920 || cleanB.Bounds().Dy() != 1080 {
		t.Fatalf("expected 1920x1080 clean JPG, got %dx%d", cleanB.Bounds().Dx(), cleanB.Bounds().Dy())
	}
	if !imagesVisiblyDiffer(cleanB, subB) {
		t.Fatalf("expected Case B _sub JPG to differ from clean JPG")
	}
	if !imagesVisiblyDiffer(subB, subNicoB) {
		t.Fatalf("expected Case B _sub_nico JPG to differ from _sub JPG")
	}
}

func TestSettingsAPI_SyncsAutoCapturePresetAndPersistsStillOptions(t *testing.T) {
	srv, mux, tmp := setupHTTPTestServer(t, false)
	srv.mu.Lock()
	srv.cfg.CapturePreset = "anime_ai"
	srv.cfg.AutoCapturePreset = "anime_ai"
	srv.mu.Unlock()

	// Updating capturePreset while autoCapturePreset still matches the previous capturePreset syncs both.
	rec1 := doJSONRequest(t, mux, http.MethodPost, "/api/settings", map[string]any{
		"capturePreset":     "fast_deblock",
		"autoCapturePreset": "anime_ai",
		"stillFormat":       "jpg_q98",
		"stillDeint":        "bwdif60",
	})
	if rec1.Code != 200 {
		t.Fatalf("settings update 1 failed: %d %s", rec1.Code, rec1.Body.String())
	}
	reloaded1 := LoadIniConfig(tmp, iniPath)
	if reloaded1.CapturePreset != "fast_deblock" || reloaded1.AutoCapturePreset != "fast_deblock" ||
		reloaded1.StillFormat != "jpg_q98" || reloaded1.StillDeint != "bwdif60" {
		t.Fatalf("expected autoCapturePreset sync and still options persisted, got %+v", reloaded1)
	}

	// Explicitly choosing a distinct autoCapturePreset preserves it.
	rec2 := doJSONRequest(t, mux, http.MethodPost, "/api/settings", map[string]any{
		"capturePreset":     "sharp_deblock",
		"autoCapturePreset": "pure",
	})
	if rec2.Code != 200 {
		t.Fatalf("settings update 2 failed: %d %s", rec2.Code, rec2.Body.String())
	}
	reloaded2 := LoadIniConfig(tmp, iniPath)
	if reloaded2.CapturePreset != "sharp_deblock" || reloaded2.AutoCapturePreset != "pure" {
		t.Fatalf("expected distinct autoCapturePreset preserved, got %+v", reloaded2)
	}

	// Choosing inherit keeps inherit.
	rec3 := doJSONRequest(t, mux, http.MethodPost, "/api/settings", map[string]any{
		"capturePreset":     "live_ai",
		"autoCapturePreset": "inherit",
	})
	if rec3.Code != 200 {
		t.Fatalf("settings update 3 failed: %d %s", rec3.Code, rec3.Body.String())
	}
	reloaded3 := LoadIniConfig(tmp, iniPath)
	if reloaded3.CapturePreset != "live_ai" || reloaded3.AutoCapturePreset != "inherit" {
		t.Fatalf("expected inherit preserved, got %+v", reloaded3)
	}
}

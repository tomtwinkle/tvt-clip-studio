package main

import (
	"io/fs"
	"strings"
	"testing"
	"time"
)

func TestEmbeddedStaticFS(t *testing.T) {
	sub, err := fs.Sub(embeddedStaticFS, "static")
	if err != nil {
		t.Fatalf("fs.Sub: %v", err)
	}
	for _, name := range []string{"index.html", "app.js", "style.css"} {
		b, err := fs.ReadFile(sub, name)
		if err != nil || len(b) == 0 {
			t.Fatalf("missing embedded static/%s: %v", name, err)
		}
	}
	idx, _ := fs.ReadFile(sub, "index.html")
	html := string(idx)
	for _, want := range []string{
		"TVT Clip Studio",
		"標準 GIF89a 互換モード",
		"/static/app.js",
		"/static/style.css",
		`<meta name="theme-color"`,
		`id="cfgSuppressLogos"`,
		`id="cfgUpscale4K"`,
		`id="cfgUpscaleScale"`,
		`id="cfgUpscaleMethod"`,
		`id="cfgAutoCaptureUpscale"`,
		`value="inherit"`,
		`id="cfgStitchUpscale"`,
		`id="btnSaveStill"`,
		`id="btnSaveStillSub"`,
		`id="btnSaveStillNico"`,
		`id="btnSaveStillNicoSub"`,
		`id="btnExportGifSub"`,
		`id="btnExportGifNico"`,
		`id="btnExportGifNicoSub"`,
		`id="btnExportClipSub"`,
		`id="btnExportClipNico"`,
		`id="btnExportClipNicoSub"`,
		`id="btnExportStitchSub"`,
		`id="btnPreviewSub"`,
		`id="btnPreviewNico"`,
		`id="cfgInstantCaptureMode"`,
		"マウスホイール",
		`id="previewVideo"`,
		`id="hudPlayerMode"`,
		"PageUp / PageDown",
		`data-step="-1.0" title="PageUp キー`,
		`data-step="1.0" title="PageDown キー`,
		`id="opt-sec-paths"`,
		`id="opt-sec-still"`,
		`id="opt-sec-export"`,
		`id="opt-sec-subtitle"`,
		`id="opt-sec-ai"`,
		`id="opt-sec-capture"`,
		`id="opt-sec-shortcuts"`,
		`id="btnCatModeTags"`,
		`id="btnCatModeMotifs"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("embedded index.html missing expected substring %q", want)
		}
	}
	for _, removed := range []string{
		`id="stillBurnSub"`,
		`id="gifBurnSub"`,
		`id="clipBurnSub"`,
		`id="stitchSuppressLogos"`,
		`id="stillClipboard"`,
		`id="burnNicoComments"`,
		`id="btnLoadSubtitle"`,
	} {
		if strings.Contains(html, removed) {
			t.Errorf("embedded index.html still contains removed control %s", removed)
		}
	}

	cssBytes, _ := fs.ReadFile(sub, "style.css")
	css := string(cssBytes)
	for _, wantCSS := range []string{"color-scheme: dark", "prefers-reduced-motion", ":focus-visible", "tabular-nums", "visibility: hidden", "pointer-events: none"} {
		if !strings.Contains(css, wantCSS) {
			t.Errorf("embedded style.css missing expected rule %q", wantCSS)
		}
	}
	if strings.Contains(css, "linear-gradient") {
		t.Errorf("embedded style.css must not use linear-gradient")
	}

	jsBytes, _ := fs.ReadFile(sub, "app.js")
	js := string(jsBytes)
	for _, wantJS := range []string{"previewSub: true", "previewNico: true", "syncPreviewNicoBounds", "getPreviewSubTime", "getPreviewNicoTime", "translateX(-", "getInstantCaptureMode", "instantCaptureMode", "stillFormat", "stillDeint", "handleFrameWheel", "/api/preview_stream", "attachMSEPreviewStream", "MediaSource", "PageUp", "PageDown", "nicoDomPool", "cfgUpscale4K", "upscale4K", "cfgUpscaleScale", "cfgUpscaleMethod", "cfgAutoCaptureUpscale", "cfgStitchUpscale", "upscaleScale", "upscaleMethod", "autoCaptureUpscale", "stitchUpscale", "allowConcurrent", "origLabel", "createImageBitmap", "previewCacheFps", "scheduleClientPrefetch", "AbortController"} {
		if !strings.Contains(js, wantJS) {
			t.Errorf("embedded app.js missing expected token %q", wantJS)
		}
	}
	for _, removedHTML := range []string{`cfgCKeyCaptureMode`, `shortcutDescStudioC`} {
		if strings.Contains(html, removedHTML) {
			t.Errorf("embedded index.html should not contain removed token %q", removedHTML)
		}
	}
	for _, removedJS := range []string{`getCKeyCaptureMode`, `syncCKeyActionLabels`, `cKeyCaptureMode`, `shortcutDescStudioC`} {
		if strings.Contains(js, removedJS) {
			t.Errorf("embedded app.js should not contain removed token %q", removedJS)
		}
	}
}

func TestResolveOutputPreview_AndSSEHub(t *testing.T) {
	base := t.TempDir()
	cfg := defaultConfig(base)
	for _, kind := range []string{"still", "gif", "clip"} {
		prev := ResolveOutputPreview(cfg, kind, "サンプルCH", "サンプルドラマ #01「はじまり」[字]", "", "", nil, nil, "", "")
		if ok, _ := prev["ok"].(bool); !ok {
			t.Fatalf("ResolveOutputPreview(%s) failed: %+v", kind, prev)
		}
		if prog, _ := prev["program"].(string); prog != "サンプルドラマ" {
			t.Errorf("kind=%s program got %q, want サンプルドラマ", kind, prog)
		}
	}

	// SSE broadcast hub unit test (no external processes or sockets needed)
	srv := &StudioServer{
		cfg:        cfg,
		sessions:   make(map[int]*InstanceSession),
		shutdownCh: make(chan struct{}),
	}
	ch := make(chan []byte, 4)
	srv.mu.Lock()
	srv.sessions[1] = &InstanceSession{
		ID:         1,
		SSEClients: map[chan []byte]bool{ch: true},
	}
	srv.mu.Unlock()

	srv.broadcast(1, map[string]any{"type": "toast", "message": "hello"})
	select {
	case msg := <-ch:
		s := string(msg)
		if !strings.HasPrefix(s, "data: ") || !strings.Contains(s, `"message":"hello"`) {
			t.Errorf("unexpected SSE frame: %q", s)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for SSE broadcast")
	}
}

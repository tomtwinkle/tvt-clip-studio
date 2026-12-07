package main

import (
	"encoding/json"
	"image"
	"image/color"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func makeSolidTestImage(w, h int) image.Image {
	im := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			im.SetRGBA(x, y, color.RGBA{R: 120, G: 150, B: 180, A: 255})
		}
	}
	return im
}

func TestExtractJSONObject_AndMergeUniqueTags(t *testing.T) {
	raw := "<think>internal reasoning\n{ignore}</think>\n```json\n{\"caption\":\"テスト\",\"tags\":[\"a\"]}\n```\nextra trailing"
	got := extractJSONObject(raw)
	if got != `{"caption":"テスト","tags":["a"]}` {
		t.Fatalf("extractJSONObject got %q", got)
	}

	// Without code fence, with surrounding prose
	raw2 := "Result: {\"ok\": true} done."
	if g2 := extractJSONObject(raw2); g2 != `{"ok": true}` {
		t.Errorf("prose extraction got %q", g2)
	}

	// Plain text without braces passes through trimmed
	if g3 := extractJSONObject("  plain text  "); g3 != "plain text" {
		t.Errorf("no braces got %q", g3)
	}

	// mergeUniqueTags preserves first-seen order and drops blanks/duplicates
	merged := mergeUniqueTags([]string{" キャラA ", "", "タグ1"}, []string{"タグ1", "タグ2"}, []string{"キャラA", "タグ3"})
	want := "キャラA,タグ1,タグ2,タグ3"
	if strings.Join(merged, ",") != want {
		t.Errorf("mergeUniqueTags = %v, want %s", merged, want)
	}
}

func TestAnalyzeImageWithDialogue_OpenAIMockAndErrors(t *testing.T) {
	img := makeSolidTestImage(64, 64)

	// Guardrail / config failures before HTTP
	offCfg := defaultConfig(t.TempDir())
	offCfg.LocalAIMode = "off"
	if _, err := newTestLocalAIManager(offCfg).AnalyzeImageWithDialogue(img, "CH", "EP", ""); err == nil {
		t.Error("mode=off must error")
	}

	emptyEPCfg := defaultConfig(t.TempDir())
	emptyEPCfg.LocalAIMode = "openai_api"
	emptyEPCfg.LocalAIEndpoint = ""
	if _, err := newTestLocalAIManager(emptyEPCfg).AnalyzeImageWithDialogue(img, "CH", "EP", ""); err == nil {
		t.Error("empty LocalAIEndpoint must error")
	}

	okCfg := defaultConfig(t.TempDir())
	okCfg.LocalAIMode = "openai_api"
	okCfg.LocalAIEndpoint = "http://127.0.0.1:9/v1"
	okCfg.EnableWebCharacterSearch = false
	if _, err := newTestLocalAIManager(okCfg).AnalyzeImageWithDialogue(nil, "CH", "EP", ""); err == nil {
		t.Error("nil image must error")
	}

	// Mock OpenAI chat completions server
	statusCode := 200
	responseBody := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.WriteHeader(statusCode)
		_, _ = w.Write([]byte(responseBody))
	}))
	defer srv.Close()

	cfg := defaultConfig(t.TempDir())
	cfg.LocalAIMode = "openai_api"
	cfg.LocalAIEndpoint = srv.URL
	cfg.LocalAIModel = "test-vlm"
	cfg.EnableWebCharacterSearch = false
	mgr := newTestLocalAIManager(cfg)

	// 1. Valid JSON wrapped in <think> + code fence
	responseBody = `{
		"model": "/models/mock-vlm.gguf",
		"choices": [{"message": {"content": "<think>thought</think>\n` + "```json" + `\n{\"caption\":\"夕方の教室シーン\",\"cutType\":\"表情・アップ\",\"characters\":[\"キャラA\"],\"tags\":[\"教室\",\"夕方\"],\"ocr\":\"テスト字幕\"}\n` + "```" + `"}}]
	}`
	res, err := mgr.AnalyzeImageWithDialogue(img, "サンプルCH", "サンプル番組", "テストセリフ")
	if err != nil {
		t.Fatalf("AnalyzeImageWithDialogue valid: %v", err)
	}
	if res.Caption != "夕方の教室シーン" || res.CutType != "表情・アップ" || res.OCR != "テスト字幕" || res.Model != "mock-vlm.gguf" {
		t.Errorf("unexpected AI result: %+v", res)
	}
	if len(res.Tags) == 0 || res.Tags[0] != "キャラA" {
		t.Errorf("expected character name first in tags, got %+v", res.Tags)
	}

	// 2. Non-200 HTTP error
	statusCode = 500
	responseBody = "backend exploded"
	if _, err := mgr.AnalyzeImageWithDialogue(img, "CH", "EP", ""); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Errorf("expected HTTP 500 error, got %v", err)
	}

	// 3. Malformed outer response JSON & empty choices
	statusCode = 200
	responseBody = "{not-json"
	if _, err := mgr.AnalyzeImageWithDialogue(img, "CH", "EP", ""); err == nil {
		t.Error("malformed outer JSON must error")
	}
	responseBody = `{"choices":[]}`
	if _, err := mgr.AnalyzeImageWithDialogue(img, "CH", "EP", ""); err == nil {
		t.Error("empty choices must error")
	}
}

func TestDetectStationLogoWithVLM_MockFiltering(t *testing.T) {
	statusCode := 200
	contentJSON := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(statusCode)
		if statusCode != 200 {
			_, _ = w.Write([]byte("err"))
			return
		}
		b, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": contentJSON}},
			},
		})
		_, _ = w.Write(b)
	}))
	defer srv.Close()

	cfg := defaultConfig(t.TempDir())
	cfg.LocalAIMode = "openai_api"
	cfg.LocalAIEndpoint = srv.URL + "/v1"
	mgr := newTestLocalAIManager(cfg)
	img := makeSolidTestImage(1280, 720)

	// Expect only compact high-confidence top watermark to survive filters:
	// - valid logo: y:100..250 (14..36px on 144px strip), x:880..950 (~90px wide on 1280w) -> ACCEPTED
	// - low confidence (0.40) -> filtered
	// - oversized width (box x:100..600 -> 640px > 13% of 1280) -> filtered
	// - center region inside top strip (box x:480..560) -> filtered by corner ROI guard
	contentJSON = `{"logos":[
		{"label":"CH","box_2d":[100,880,250,950],"confidence":0.92},
		{"label":"LOW","box_2d":[100,40,250,110],"confidence":0.40},
		{"label":"WIDE","box_2d":[100,100,250,600],"confidence":0.95},
		{"label":"CENTER","box_2d":[800,480,900,560],"confidence":0.95}
	]}`
	regs, err := mgr.DetectStationLogoWithVLM(img, "サンプルCH")
	if err != nil {
		t.Fatalf("DetectStationLogoWithVLM: %v", err)
	}
	if len(regs) != 1 || regs[0].Source != "vlm" || regs[0].Confidence != 0.92 {
		t.Fatalf("expected 1 filtered logo region, got %+v", regs)
	}

	statusCode = 502
	if _, err := mgr.DetectStationLogoWithVLM(img, "サンプルCH"); err == nil {
		t.Error("HTTP 502 must error")
	}
}

package main

import (
	"encoding/json"
	"image"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestSakugaPureHelpers(t *testing.T) {
	if got := toBooruTagSlug("  Sample Title: Part-2!  "); got != "sample_title_part_2" {
		t.Errorf("toBooruTagSlug = %q, want sample_title_part_2", got)
	}
	if got := formatBooruArtistName("taro_yamada"); got != "Taro Yamada" {
		t.Errorf("formatBooruArtistName = %q, want Taro Yamada", got)
	}
	if !episodeMatchesSource("第04話", "Ep #4 Opening") {
		t.Error("expected 第04話 / 04 to match #4")
	}
	if !episodeMatchesSource("12", "Episode 012") {
		t.Error("expected zero-stripped 12 == 012")
	}
	if episodeMatchesSource("第05話", "Episode 12") {
		t.Error("5 must not match 12")
	}
	if episodeMatchesSource("", "Episode 12") || episodeMatchesSource("12", "") {
		t.Error("blank inputs must return false")
	}
}

func TestBuildMotionContactSheet_ErrorsAndSingleFrame(t *testing.T) {
	if _, err := BuildMotionContactSheet(nil); err == nil {
		t.Error("empty frames must return error")
	}
	sheet1, err := BuildMotionContactSheet([]image.Image{makeSolidTestImage(160, 90)})
	if err != nil || len(sheet1) == 0 {
		t.Fatalf("1-frame contact sheet failed: %v", err)
	}
}

func TestAnalyzeSakugaSheetWithVLM_Mock(t *testing.T) {
	statusCode := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(statusCode)
		if statusCode != 200 {
			_, _ = w.Write([]byte("fail"))
			return
		}
		b, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{
					"content": `{"styleSummary":"力強いアクション作画","tags":["アクション作画","煙"],"animators":[{"name":"アニメーターA","confidence":0.80,"reason":"特徴"},{"name":"アニメーターB","confidence":0.40,"reason":"低信頼"}]}`,
				}},
			},
		})
		_, _ = w.Write(b)
	}))
	defer srv.Close()

	summary, tags, anims := analyzeSakugaSheetWithVLM(
		srv.URL+"/v1", "mock-vlm", []byte("fakejpg"),
		"サンプル作品", "第01話", []string{"アニメーターA", "アニメーターB"}, nil,
	)
	if summary != "力強いアクション作画" || len(tags) != 2 || len(anims) != 1 || anims[0].Name != "アニメーターA" {
		t.Fatalf("unexpected sakuga VLM parse: summary=%q tags=%+v anims=%+v", summary, tags, anims)
	}

	statusCode = 500
	s2, t2, a2 := analyzeSakugaSheetWithVLM(srv.URL+"/v1", "mock-vlm", []byte("fakejpg"), "P", "E", nil, nil)
	if s2 != "" || t2 != nil || a2 != nil {
		t.Errorf("HTTP 500 must fall back gracefully, got %q %+v %+v", s2, t2, a2)
	}
}

func TestLoadLearnedCharacters_MissingCorruptAndNoOp(t *testing.T) {
	tmp := t.TempDir()
	SetCastCacheDir(tmp)

	if got := LoadLearnedCharacters(""); got != nil {
		t.Errorf("empty program must return nil, got %+v", got)
	}
	if got := LoadLearnedCharacters("未学習番組"); got != nil {
		t.Errorf("missing index must return nil, got %+v", got)
	}

	// Corrupt JSON index must not panic and must return nil
	p := learnedIndexPath("壊れた番組")
	_ = os.MkdirAll(filepath.Dir(p), 0755)
	_ = os.WriteFile(p, []byte("{corrupt"), 0644)
	if got := LoadLearnedCharacters("壊れた番組"); got != nil {
		t.Errorf("corrupt index must return nil, got %+v", got)
	}

	// Non-existent image or unmatched tags -> clean no-op without panic
	AutoLearnFromEditedTags("未登録番組", filepath.Join(tmp, "missing.jpg"), "", []string{"存在しない"})
}

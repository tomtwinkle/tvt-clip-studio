package main

import (
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSubtitleSRTAndLookup(t *testing.T) {
	rawSRT := strings.Join([]string{
		"1",
		"00:00:05,000 --> 00:00:08,500",
		"<b>こんにちは</b>",
		"今日の放送",
		"",
		"2",
		"00:00:12,000 --> 00:00:14,000",
		"次のシーンです",
	}, "\n")

	cues := parseSRTCues(rawSRT)
	if len(cues) != 2 {
		t.Fatalf("expected 2 cues, got %d", len(cues))
	}
	if !strings.Contains(cues[0].Text, "こんにちは") || strings.Contains(cues[0].Text, "<b>") {
		t.Errorf("unexpected cue[0] text: %q", cues[0].Text)
	}
	if got := LookupDialogueAt(cues, 6.0); !strings.Contains(got, "こんにちは") {
		t.Errorf("LookupDialogueAt(6.0): got %q", got)
	}
	// Nearest cue fallback within +-1.8s
	if got := LookupDialogueAt(cues, 11.0); !strings.Contains(got, "次のシーン") {
		t.Errorf("LookupDialogueAt nearest fallback(11.0): got %q", got)
	}
	if got := LookupDialogueRange(cues, 4.0, 15.0); !strings.Contains(got, "こんにちは") || !strings.Contains(got, "次のシーン") {
		t.Errorf("LookupDialogueRange: got %q", got)
	}
	if merged := MergeDialogueText("A\nB", "B\nC"); merged != "A\nB\nC" {
		t.Errorf("MergeDialogueText dedupe failed: %q", merged)
	}
}

func TestLocalAIHelpers(t *testing.T) {
	fenced := "<think>思考中</think>\n```json\n{\"caption\":\"笑顔の人物\",\"cutType\":\"表情・アップ\",\"tags\":[\"#笑顔\",\"風景\",\"笑顔\"],\"ocr\":\"第1話\"}\n```"
	res := parseAIAnalysisJSON(fenced)
	if res.Caption != "笑顔の人物" || res.CutType != "表情・アップ" || res.OCR != "第1話" || len(res.Tags) != 2 {
		t.Fatalf("parseAIAnalysisJSON fenced failed: %+v", res)
	}

	plain := parseAIAnalysisJSON("ただのテキスト応答")
	if plain.Caption != "ただのテキスト応答" {
		t.Errorf("parseAIAnalysisJSON plain fallback failed: %+v", plain)
	}

	tags := cleanAITags([]string{"#ABC", "ABC", "", "あいうえおかきくけこさしすせそたちつてとなにぬねのはひふ", " 有効 "})
	if len(tags) != 2 || tags[0] != "ABC" || tags[1] != "有効" {
		t.Errorf("cleanAITags failed: %v", tags)
	}

	big := image.NewRGBA(image.Rect(0, 0, 1600, 900))
	resized := resizeForVision(big, 800)
	if resized.Bounds().Dx() != 800 || resized.Bounds().Dy() != 450 {
		t.Errorf("resizeForVision failed: %v", resized.Bounds())
	}

	// resolveVLMModels prefers matching model and Q8_0 mmproj over F16
	baseDir := t.TempDir()
	vlmDir := filepath.Join(baseDir, "Tools", "models", "vlm")
	if err := os.MkdirAll(vlmDir, 0755); err != nil {
		t.Fatal(err)
	}
	mkGGUF := func(name string) string {
		p := filepath.Join(vlmDir, name)
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(32 * 1024 * 1024); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		return p
	}
	mPath := mkGGUF("Qwen3VL-4B-Instruct-Q4_K_M.gguf")
	q8MM := mkGGUF("mmproj-Qwen3VL-4B-Instruct-Q8_0.gguf")
	_ = mkGGUF("mmproj-Qwen3VL-4B-Instruct-F16.gguf")

	gotM, gotMM := resolveVLMModels(baseDir, "Qwen3VL-4B-Instruct-Q4_K_M.gguf")
	if gotM != mPath || gotMM != q8MM {
		t.Errorf("resolveVLMModels got (%q, %q), want (%q, %q)", gotM, gotMM, mPath, q8MM)
	}
}

func TestCatalogPureHelpers(t *testing.T) {
	// sqlText wraps UTF-8 via Base64 decode() so SQL quotes & Japanese text never inject/corrupt
	s := sqlText("O'Reilly 日本語'; DROP TABLE media_items;--")
	if !strings.HasPrefix(s, "decode(from_base64('") || strings.Contains(s, "DROP TABLE") {
		t.Errorf("sqlText not base64-encoded: %s", s)
	}

	if normalizeSearchText("ｻﾝﾌﾟﾙ ﾄﾞﾗﾏ　０１") == "" {
		t.Errorf("normalizeSearchText returned empty")
	}
	if CanonicalFileID(`C:\test\a.png`) != CanonicalFileID(`c:\test\a.png`) {
		t.Errorf("CanonicalFileID should be case-insensitive on Windows paths")
	}

	blob := buildSearchBlob(CatalogRecord{
		Program:  "サンプルドラマ",
		Episode:  "第01話",
		Dialogue: "おはよう",
		Tags:     "笑顔, 屋外",
	})
	if !strings.Contains(blob, "サンプルドラマ") || !strings.Contains(blob, "おはよう") {
		t.Errorf("buildSearchBlob missing terms: %q", blob)
	}

	where := buildWhereClause(CatalogQuery{
		MediaType: "still",
		Program:   "サンプルドラマ",
		Episode:   "1",
		DateFrom:  "2026-12-01",
		DateTo:    "2026-12-02",
		Dialogue:  "おはよう",
		Q:         "笑顔",
	})
	for _, want := range []string{"media_type =", "capture_date >= DATE '2026-12-01'", "capture_date <= DATE '2026-12-02'", "AND"} {
		if !strings.Contains(where, want) {
			t.Errorf("buildWhereClause missing %q in %q", want, where)
		}
	}

	// Regression: parseXMPPacketFields must unwrap <rdf:Bag><rdf:li>...</rdf:li></rdf:Bag> inside Scene
	xmp := `<x:xmpmeta><rdf:RDF><rdf:Description>` +
		`<dc:title><rdf:Alt><rdf:li>サンプルドラマ &amp; テスト</rdf:li></rdf:Alt></dc:title>` +
		`<Iptc4xmpCore:Scene><rdf:Bag><rdf:li>通常カット</rdf:li></rdf:Bag></Iptc4xmpCore:Scene>` +
		`<dc:subject><rdf:Bag><rdf:li>笑顔</rdf:li><rdf:li>屋外</rdf:li></rdf:Bag></dc:subject>` +
		`</rdf:Description></rdf:RDF></x:xmpmeta>`
	title, _, sceneCut, _, subjects := parseXMPPacketFields(xmp)
	if title != "サンプルドラマ & テスト" {
		t.Errorf("title got %q", title)
	}
	if sceneCut != "通常カット" || strings.Contains(sceneCut, "<rdf:") {
		t.Errorf("sceneCut rdf:Bag regression: got %q", sceneCut)
	}
	if len(subjects) != 2 || subjects[0] != "笑顔" {
		t.Errorf("subjects got %v", subjects)
	}

	rootDir := filepath.Join(t.TempDir(), "Capture")
	fp := filepath.Join(rootDir, "サンプルドラマ", "第01話_はじまり", "img.png")
	prog, ep := inferProgramEpisodeFromPath(fp, []string{rootDir})
	if prog != "サンプルドラマ" || ep != "第01話_はじまり" {
		t.Errorf("inferProgramEpisodeFromPath got (%q, %q)", prog, ep)
	}
	if mt := inferMediaTypeFromPathAndMeta("out_panorama.png", "png", "", ""); mt != "panorama" {
		t.Errorf("inferMediaType panorama got %q", mt)
	}
	if mt := inferMediaTypeFromPathAndMeta("clip.gif", "gif", "", ""); mt != "gif" {
		t.Errorf("inferMediaType gif got %q", mt)
	}
}

func TestBuildDialogueSpans(t *testing.T) {
	if got := BuildDialogueSpans(nil); len(got) != 0 {
		t.Fatalf("expected empty slice, got %d", len(got))
	}
	cues := []SubtitleCue{
		{Start: 1.00, End: 3.00, Text: "げきは", FontScale: 0.5, PosX: 25, PosY: 75},
		{Start: 1.05, End: 3.10, Text: "撃破だ！", FontScale: 1.0, PosX: 20, PosY: 82},
		{Start: 5.00, End: 7.00, Text: "   "},
		{Start: 8.00, End: 10.50, Text: "次の一行目\n二行目"},
	}
	spans := BuildDialogueSpans(cues)
	if len(spans) != 2 {
		t.Fatalf("got %d spans, want 2: %+v", len(spans), spans)
	}
	if !strings.Contains(spans[0].Text, "撃破（げきは）") {
		t.Errorf("expected ruby merge in span 0, got %q", spans[0].Text)
	}
	if spans[0].End != 3.10 {
		t.Errorf("expected max End 3.10, got %v", spans[0].End)
	}
	if spans[1].Text != "次の一行目 / 二行目" {
		t.Errorf("expected slash-joined lines in span 1, got %q", spans[1].Text)
	}
}

func TestBuildCrossProgramMotifs(t *testing.T) {
	rows := []map[string]any{
		{"program": "サンプル作品A", "tags": "通常カット, バラフレーム, バラのフレーム, 大根桂剥きフォルダ, 単独モチーフ"},
		{"program": "サンプル作品Ａ", "tags": "薔薇フレーム, 2026-12-06"},
		{"program": "別アニメB", "tags": "薔薇フレーム, 提供右目"},
		{"program": "別アニメC", "tags": "提供の目, 提供右目, 大根のかつらむき"},
	}
	motifs := BuildCrossProgramMotifs(rows, 2, 20)
	// Expected:
	// - 薔薇フレーム: 2 programs (サンプル作品A/Ａ merged via CanonicalProgramKey, 別アニメB), 3 items
	// - 大根桂剥き: 2 programs (サンプル作品A, 別アニメC), 2 items
	// - 通常カット / 2026-12-06 excluded; 単独モチーフ / 提供右目 only 1 or 2? Wait: 提供右目 appears in 別アニメB & 別アニメC -> 2 programs, 2 items!
	// - 提供目 only appears in 別アニメC (1 program) -> excluded!
	if len(motifs) != 3 {
		t.Fatalf("got %d motifs, want 3: %+v", len(motifs), motifs)
	}
	if motifs[0].Tag != "薔薇フレーム" || motifs[0].ProgramCount != 2 || motifs[0].ItemCount != 3 {
		t.Errorf("unexpected top motif[0]: %+v", motifs[0])
	}
	for _, m := range motifs {
		if m.Tag == "単独モチーフ" || m.Tag == "通常カット" || m.Tag == "提供目" {
			t.Errorf("unexpected excluded/single motif in result: %+v", m)
		}
	}
}

func TestARIBOpenEndedClearScreenSRTAndPTSHelpers(t *testing.T) {
	// 1. Live 6s/12s capture pattern: open-ended caption starting at 0.13s must remain visible at t=5.7s!
	assOpen := `[Script Info]
ScriptType: v4.00+
PlayResX: 960
PlayResY: 540

[Events]
Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text
Dialogue: 0,0:00:00.13,9:59:59.99,Default,,0,0,0,,{\pos(170,449)\1c&H00FFFF&}最初のセリフ`

	if got := ShiftASSToWindow(assOpen, 5.7, 5.7); !strings.Contains(got, "最初のセリフ") {
		t.Fatalf("open-ended ARIB caption must remain active at t=5.7s (must NOT clamp to 4.5s), got:\n%s", got)
	}
	openCues := ExtractARIBCuesWithColors(assOpen)
	if len(openCues) != 1 || openCues[0].End <= 5.7 {
		t.Fatalf("expected open-ended cue End > 5.7, got %+v", openCues)
	}

	// 2. Long open-ended caption terminated by next statement, plus empty Clear Screen (CS) packet!
	assClear := `[Script Info]
ScriptType: v4.00+
PlayResX: 960
PlayResY: 540

[Events]
Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text
Dialogue: 0,0:00:02.00,9:59:59.99,Default,,0,0,0,,消える予定の字幕
Dialogue: 0,0:00:03.50,9:59:59.99,Default,,0,0,0,,
Dialogue: 0,0:00:10.00,9:59:59.99,Default,,0,0,0,,次のセリフ
Dialogue: 0,0:00:16.50,9:59:59.99,Default,,0,0,0,,別のセリフ`

	if got := ShiftASSToWindow(assClear, 3.0, 3.0); !strings.Contains(got, "消える予定の字幕") {
		t.Fatalf("expected caption active at t=3.0s before CS, got:\n%s", got)
	}
	if got := ShiftASSToWindow(assClear, 3.6, 3.6); got != "" {
		t.Fatalf("expected empty output after Clear Screen at t=3.6s, got:\n%s", got)
	}
	if got := ShiftASSToWindow(assClear, 15.8, 15.8); !strings.Contains(got, "次のセリフ") {
		t.Fatalf("expected open-ended caption active at t=15.8s before next caption at 16.5s, got:\n%s", got)
	}
	if got := ShiftASSToWindow(assClear, 16.6, 16.6); !strings.Contains(got, "別のセリフ") || strings.Contains(got, "次のセリフ") {
		t.Fatalf("expected replacement caption at t=16.6s, got:\n%s", got)
	}
	cuesClear := ExtractARIBCuesWithColors(assClear)
	if len(cuesClear) != 3 {
		t.Fatalf("expected 3 non-empty cues (CS dropped), got %d: %+v", len(cuesClear), cuesClear)
	}
	if cuesClear[0].End != 3.50 {
		t.Fatalf("expected cue[0] End=3.50 from empty CS event, got %v", cuesClear[0].End)
	}

	// 3. Open-ended libaribb24 SRT (1193:02:53,229) must remain active past 4.5s and stop at next cue
	rawSRT := "1\n00:00:00,133 --> 1193:02:53,229\n長い字幕\n\n2\n00:00:08,000 --> 00:00:10,500\n次\n"
	srtCues := parseSRTCues(rawSRT)
	if len(srtCues) != 2 || srtCues[0].End != 8.0 {
		t.Fatalf("expected SRT cue[0].End=8.0, got %+v", srtCues)
	}
	if got := LookupDialogueAt(srtCues, 5.7); !strings.Contains(got, "長い字幕") {
		t.Fatalf("expected open-ended SRT cue active at 5.7s, got %q", got)
	}

	// 4. Ephemeral path & ASS sync marker helpers
	if !isEphemeralMediaPath(`C:\temp\tvtlive_12345.ts`) || !isEphemeralMediaPath(`C:\temp\tvtsub_99.ts`) {
		t.Errorf("expected tvtlive_/tvtsub_ paths to be treated as ephemeral")
	}
	if isEphemeralMediaPath(`C:\temp\Sessions\snap_20261206_215958.ts`) {
		t.Errorf("snapshot path should NOT be treated as ephemeral")
	}
	stamped := stampASSCacheMarker("[Script Info]\nScriptType: v4.00+\n")
	if !hasCurrentASSCacheMarker(stamped) {
		t.Errorf("expected stamped ASS to have current cache marker: %q", stamped)
	}

	// 5. parseShowinfoFramePTS picks exact decoded frame PTS near targetT and handles EOF fallback
	stderrSample := "[Parsed_showinfo_0 @ 000] n:0 pts:100 pts_time:0.500\n[Parsed_showinfo_0 @ 000] n:1 pts:200 pts_time:0.749\n[Parsed_showinfo_0 @ 000] n:2 pts:300 pts_time:0.782\n"
	gotPTS := parseShowinfoFramePTS(stderrSample, 4.75, 0.75, 5.50)
	if gotPTS < 5.498 || gotPTS > 5.501 {
		t.Errorf("expected 4.75 + 0.749 = 5.499, got %v", gotPTS)
	}
	stderrShort := "[Parsed_showinfo_0 @ 000] n:0 pts:100 pts_time:0.620\n"
	if gotShort := parseShowinfoFramePTS(stderrShort, 4.75, 0.75, 5.50); gotShort < 5.369 || gotShort > 5.371 {
		t.Errorf("expected fallback last frame PTS 4.75 + 0.620 = 5.370, got %v", gotShort)
	}
}

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDefaultConfigClipboardOffAndFeaturesOn(t *testing.T) {
	cfg := defaultConfig(`C:\Temp\TVT`)
	if cfg.StillCopyClipboard {
		t.Fatalf("StillCopyClipboard default must be false so clipboard is never written unless explicitly requested")
	}
	if !cfg.SuppressLogos {
		t.Fatalf("SuppressLogos default must be true")
	}
	if !cfg.EnableWebCharacterSearch {
		t.Fatalf("EnableWebCharacterSearch default must be true")
	}
	if cfg.NicoCommentsDir == "" {
		t.Fatalf("NicoCommentsDir default must not be empty")
	}
}

func TestMetadataExifUTF16LEAndJPEGDedup(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 64, 36))
	var jpgBuf bytes.Buffer
	if err := jpeg.Encode(&jpgBuf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	m1 := BuildStillMetadata("テスト局", "テスト番組 第01話", time.Date(2026, 12, 5, 0, 30, 0, 0, time.Local), 64, 36, nil, "初期メモ", []string{"ZQXFIRST"}, nil, false, "")
	m2 := BuildStillMetadata("テスト局", "テスト番組 第01話", time.Date(2026, 12, 5, 0, 30, 0, 0, time.Local), 64, 36, nil, "AI追記メモ", []string{"ZQXSECOND"}, nil, false, "")

	// Verify EXIF UserComment uses UTF-16LE matching Little Endian TIFF ('I','I')
	exif := BuildExifBytes(m2)
	if !bytes.HasPrefix(exif, []byte{'I', 'I', 0x2A, 0x00}) {
		t.Fatalf("expected Little Endian TIFF header")
	}
	wantUC := append([]byte("UNICODE\x00"), encodeUTF16LE(m2.Description)...)
	if !bytes.Contains(exif, wantUC) {
		t.Fatalf("expected UTF-16LE UserComment in EXIF bytes")
	}

	// Verify JPEG re-embedding strips prior APP1/APP13 instead of duplicating them
	first := EmbedJPEGMetadata(jpgBuf.Bytes(), m1)
	second := EmbedJPEGMetadata(first, m2)
	if bytes.Contains(second, []byte("ZQXFIRST")) {
		t.Fatalf("re-embedded JPEG still contains stale metadata ZQXFIRST")
	}
	if !bytes.Contains(second, []byte("ZQXSECOND")) {
		t.Fatalf("re-embedded JPEG missing updated metadata ZQXSECOND")
	}
	if cnt := bytes.Count(second, []byte("http://ns.adobe.com/xap/1.0/\x00")); cnt != 1 {
		t.Fatalf("expected exactly 1 XMP APP1 segment after re-embed, got %d", cnt)
	}

	// Verify PNG metadata round-trip
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	pngOut := EmbedPNGMetadata(pngBuf.Bytes(), m2)
	if !bytes.Contains(pngOut, []byte("eXIf")) || !bytes.Contains(pngOut, []byte("XML:com.adobe.xmp")) {
		t.Fatalf("PNG missing eXIf or XMP iTXt chunk")
	}
}

func TestCornerLogoDetectionAndRemoval(t *testing.T) {
	// Build 5 temporally separated frames with varying sky brightness,
	// a semi-transparent white station watermark in top-right (alpha=0.35),
	// AND a solid opaque telop banner in bottom-left (which MUST NOT be detected).
	w, h := 640, 360
	var frames []*image.NRGBA
	bgVals := []uint8{30, 75, 120, 165, 200}
	for fi, bv := range bgVals {
		f := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				f.SetNRGBA(x, y, color.NRGBA{R: bv / 2, G: bv, B: uint8(min(255, int(bv)+20)), A: 255})
			}
		}
		// Semi-transparent station watermark in top-right (x: 572..612, y: 14..30)
		for y := 14; y < 30; y++ {
			for x := 572; x < 612; x++ {
				if y == 14 || y == 29 || x == 572 || x == 611 || x == 592 {
					orig := f.NRGBAAt(x, y)
					f.SetNRGBA(x, y, color.NRGBA{
						R: uint8(float64(orig.R)*0.65 + 255*0.35),
						G: uint8(float64(orig.G)*0.65 + 255*0.35),
						B: uint8(float64(orig.B)*0.65 + 255*0.35),
						A: 255,
					})
				}
			}
		}
		// Bottom-left opaque telop (should NEVER be touched)
		if fi%2 == 0 {
			for y := 300; y < 345; y++ {
				for x := 20; x < 160; x++ {
					f.SetNRGBA(x, y, color.NRGBA{R: 255, G: 220, B: 0, A: 255})
				}
			}
		}
		frames = append(frames, f)
	}

	masks := DetectStaticLogoMasksFromFrames(frames)
	if len(masks) != 1 {
		t.Fatalf("expected exactly 1 semi-transparent top-right station logo mask, got %d", len(masks))
	}
	// Ensure bottom-left telop is completely untouched
	if masks[0].Bounds.Min.Y > h/2 {
		t.Fatalf("unexpected detection in bottom half: %v", masks[0].Bounds)
	}
	cleaned, n := RemoveLogoMasks(frames[0], masks)
	if n != 1 || cleaned == nil {
		t.Fatalf("expected RemoveLogoMasks to remove 1 mask")
	}
	// Bottom-left telop pixel must remain exact yellow (255,220,0)
	telopPx := cleaned.NRGBAAt(50, 320)
	if telopPx.R != 255 || telopPx.G != 220 || telopPx.B != 0 {
		t.Fatalf("bottom-left telop was wrongly altered: %+v", telopPx)
	}
}

func TestNicoCommentsParseSaveAndASS(t *testing.T) {
	xmlData := `<packet>
		<chat vpos="150" mail="184 ue red big">きたあああ</chat>
		<chat vpos="200" mail="184">神回</chat>
		<chat vpos="320" mail="shita yellow">ここ好き</chat>
	</packet>`
	comments := ParseNicoComments([]byte(xmlData))
	if len(comments) != 3 {
		t.Fatalf("expected 3 comments, got %d", len(comments))
	}
	if comments[0].Pos != "ue" || comments[0].Color != "#FF0000" || comments[0].Size != "big" {
		t.Fatalf("unexpected mail parsing: %+v", comments[0])
	}

	tmpDir := t.TempDir()
	cfg := defaultConfig(tmpDir)
	cfg.NicoCommentsDir = filepath.Join(tmpDir, "NicoComments")
	mediaPath := filepath.Join(tmpDir, "test_ep01.ts")
	if _, _, err := SaveNicoCommentsForMedia(cfg, mediaPath, "MX", "テスト", []byte(xmlData)); err != nil {
		t.Fatalf("SaveNicoCommentsForMedia failed: %v", err)
	}
	_, loaded := LoadNicoCommentsForMedia(cfg, mediaPath)
	if len(loaded) != 3 {
		t.Fatalf("expected 3 persisted comments, got %d", len(loaded))
	}

	ass := GenerateNicoASS(loaded, 1920, 1080, 1.0, 5.0, 0.85)
	if !strings.Contains(ass, "[Events]") || !strings.Contains(ass, "きたあああ") || !strings.Contains(ass, `\move(`) {
		t.Fatalf("unexpected ASS output:\n%s", ass)
	}
}

func TestAutoSaveNicoCommentsOnStudioOpen(t *testing.T) {
	if got := ResolveJikkyoChannelID("TOKYO MX1"); got != "jk9" {
		t.Fatalf("expected jk9, got %q", got)
	}
	if got := ResolveJikkyoChannelID("BS11イレブン"); got != "jk211" {
		t.Fatalf("expected jk211, got %q", got)
	}
	if got := ResolveJikkyoChannelID("ＮＨＫ総合１・東京"); got != "jk1" {
		t.Fatalf("expected jk1 for full-width NHK, got %q", got)
	}
	if got := ResolveJikkyoChannelID("ＡＴ－Ｘ"); got != "jk333" {
		t.Fatalf("expected jk333 for full-width AT-X, got %q", got)
	}
	if got := ResolveJikkyoChannelID("フジテレビ"); got != "jk8" {
		t.Fatalf("expected jk8 for Fuji TV, got %q", got)
	}

	tmpDir := t.TempDir()
	jkDir := filepath.Join(tmpDir, "NicoJK", "jk9")
	if err := mkdirAllTest(jkDir); err != nil {
		t.Fatal(err)
	}
	startDT := time.Date(2026, 12, 5, 0, 0, 0, 0, time.Local)
	startUnix := startDT.Unix()
	logContent := `<chat date="` + itoa64(startUnix+12) + `" date_usec="500000" mail="184">OPきた！</chat>` + "\n" +
		`<chat date="` + itoa64(startUnix+45) + `" date_usec="0" mail="184 ue yellow">作画すごい</chat>`
	if err := writeFileTest(filepath.Join(jkDir, itoa64(startUnix)+".txt"), []byte(logContent)); err != nil {
		t.Fatal(err)
	}

	cfg := defaultConfig(tmpDir)
	cfg.NicoCommentsDir = filepath.Join(tmpDir, "NicoComments")
	cfg.NicoJKLogDir = filepath.Join(tmpDir, "NicoJK")
	cfg.AutoFetchNicoComments = false
	mediaPath := filepath.Join(tmpDir, "mx_live.ts")
	capturedAt := startDT.Add(60 * time.Second).Format("2006-01-02 15:04:05")

	sp, src, comments := AutoSaveNicoCommentsForSession(tmpDir, cfg, mediaPath, "TOKYO MX", "テストアニメ", capturedAt, 60.0)
	if src != "nicojk_local" || len(comments) != 2 || sp == "" {
		t.Fatalf("expected auto-saved 2 comments from nicojk_local, got src=%q count=%d path=%q", src, len(comments), sp)
	}
	if _, loaded := LoadNicoCommentsForMedia(cfg, mediaPath); len(loaded) != 2 {
		t.Fatalf("expected persisted comments to reload cleanly, got %d", len(loaded))
	}
}

func TestInMemoryCropResizeAndFastPNG(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 200, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 200; x++ {
			src.SetNRGBA(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: 120, A: 255})
		}
	}
	cropped := cropImageInMemory(src, &CropBox{X: 20, Y: 10, W: 80, H: 40})
	if cropped.Bounds().Dx() != 80 || cropped.Bounds().Dy() != 40 {
		t.Fatalf("unexpected cropped bounds: %v", cropped.Bounds())
	}
	resized := resizeNRGBABilinear(cropped, 40, 20)
	if resized.Bounds().Dx() != 40 || resized.Bounds().Dy() != 20 {
		t.Fatalf("unexpected resized bounds: %v", resized.Bounds())
	}
	b, err := encodePNGFast(resized)
	if err != nil || len(b) < 32 {
		t.Fatalf("encodePNGFast failed: err=%v len=%d", err, len(b))
	}
}

func TestSaveAndLoadARIBSubtitles(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := defaultConfig(tmpDir)
	cfg.SubtitlesDir = filepath.Join(tmpDir, "Subtitles")
	mediaPath := filepath.Join(tmpDir, "sample_ep01.ts")
	cues := []SubtitleCue{
		{Start: 1.25, End: 4.5, Text: "これはテスト字幕です"},
		{Start: 10.0, End: 13.2, Text: "次のニュースをお伝えします"},
	}
	srtPath, jsonPath, err := SaveARIBSubtitlesForMedia(cfg, mediaPath, "テレビ朝日", "テスト番組", cues)
	if err != nil || srtPath == "" || jsonPath == "" {
		t.Fatalf("SaveARIBSubtitlesForMedia failed: err=%v srt=%q json=%q", err, srtPath, jsonPath)
	}
	if rawSRT, rErr := os.ReadFile(srtPath); rErr != nil || !strings.Contains(string(rawSRT), "これはテスト字幕です") {
		t.Fatalf("saved SRT invalid: err=%v", rErr)
	}
	_, loaded := LoadSavedARIBSubtitles(cfg, mediaPath)
	if len(loaded) != 2 || loaded[1].Text != "次のニュースをお伝えします" {
		t.Fatalf("LoadSavedARIBSubtitles mismatch: %+v", loaded)
	}
}

func TestShiftASSToWindowAndFallbackARIBASS(t *testing.T) {
	sampleASS := `[Script Info]
ScriptType: v4.00+
PlayResX: 1920
PlayResY: 1080

[Events]
Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text
Dialogue: 0,0:00:08.00,0:00:14.00,Default,,0,0,0,,表示ウィンドウ確認用の\Nテスト字幕です
Dialogue: 0,0:00:30.00,0:00:34.00,Default,,0,0,0,,別のセリフ`

	// Range mode (video/GIF)
	shifted := ShiftASSToWindow(sampleASS, 11.5, 12.5)
	if !strings.Contains(shifted, "Dialogue: 0,0:00:00.00,0:00:02.50") {
		t.Fatalf("expected active subtitle to shift to 0:00:00.00..0:00:02.50, got:\n%s", shifted)
	}
	if strings.Contains(shifted, "別のセリフ") {
		t.Fatalf("out-of-window subtitle should have been filtered out")
	}

	// Single-still instant mode: must exclude previous superseded caption and upcoming caption!
	overlapASS := `[Events]
Dialogue: 0,0:00:08.00,0:00:12.00,Default,,0,0,0,,古い前の字幕
Dialogue: 0,0:00:11.30,0:00:14.00,Default,,0,0,0,,現在の画面の字幕
Dialogue: 0,0:00:12.10,0:00:15.00,Default,,0,0,0,,次の画面の字幕`
	stillShifted := ShiftASSToWindow(overlapASS, 11.5, 11.5)
	if !strings.Contains(stillShifted, "現在の画面の字幕") || strings.Contains(stillShifted, "古い前の字幕") || strings.Contains(stillShifted, "次の画面の字幕") {
		t.Fatalf("still mode must only emit current screen subtitle, got:\n%s", stillShifted)
	}

	fb := GenerateARIBFallbackASS([]SubtitleCue{{Start: 8.0, End: 14.0, Text: "表示ウィンドウ確認用の / テスト字幕です"}}, 1920, 1080, 11.5, 11.5)
	if !strings.Contains(fb, "Dialogue: 0,0:00:00.00,0:00:02.00,ARIB") || !strings.Contains(fb, "表示ウィンドウ確認用の") {
		t.Fatalf("unexpected fallback ARIB ASS:\n%s", fb)
	}
	esc := EscapeFFmpegFilterPath(`C:\Temp\TVT\arib.ass`)
	if !strings.Contains(esc, `C\\:/Temp/TVT/arib.ass`) {
		t.Fatalf("expected double-escaped colon for FFmpeg single-quoted ass filter, got %q", esc)
	}
}

func TestApplyUserStyleToNativeASS(t *testing.T) {
	nativeASS := `[Script Info]
ScriptType: v4.00+
PlayResX: 960
PlayResY: 540

[V4+ Styles]
Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding
Style: Default,MS Gothic,36,&H00FFFFFF,&H00FFFFFF,&H00000000,&H80000000,0,0,0,0,100,100,0,0,3,2,0,2,10,10,10,1

[Events]
Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text
Dialogue: 0,0:00:00.00,0:00:04.00,Default,,0,0,0,,{\pos(420,310)\c&H00FF00&}こんにちは
Dialogue: 0,0:00:00.00,0:00:04.00,Default,,0,0,0,,{\c&H00FFFF&}おはようございます`

	cfg := defaultConfig("")
	cfg.SubtitleFontName = "Meiryo"
	cfg.SubtitleBgOpacity = 0.0
	styled := ApplyUserStyleToNativeASS(nativeASS, cfg)
	if !strings.Contains(styled, "Style: Default,Meiryo,") {
		t.Fatalf("expected Meiryo font in styled ASS:\n%s", styled)
	}
	if !strings.Contains(styled, `{\pos(420,310)\c&H00FF00&}こんにちは`) || !strings.Contains(styled, `{\c&H00FFFF&}おはようございます`) {
		t.Fatalf("ARIB per-speaker colors must be preserved verbatim:\n%s", styled)
	}
	cues := ExtractARIBCuesWithColors(nativeASS)
	if len(cues) != 2 || cues[0].Color != "#00FF00" || cues[1].Color != "#FFFF00" {
		t.Fatalf("unexpected extracted ARIB colors: %+v", cues)
	}
	if cues[0].PosX < 40 || cues[0].PosY < 50 {
		t.Fatalf("expected parsed \\pos(420,310) -> ~43.75%%, 57.4%%, got posX=%.1f posY=%.1f", cues[0].PosX, cues[0].PosY)
	}
}

func mkdirAllTest(p string) error            { return os.MkdirAll(p, 0755) }
func writeFileTest(p string, b []byte) error { return os.WriteFile(p, b, 0644) }
func itoa64(v int64) string                  { return strconv.FormatInt(v, 10) }

func TestWebCastExtractionAndAICharacterTagMerge(t *testing.T) {
	sampleWiki := `== 概要 ==
テストアニメ。

== 登場人物 ==
キャラA（声 - 声優A）
短髪の青髪の学生。
キャラB（声 - 声優B）
茶髪の少女。

== スタッフ ==
監督：テスト`

	cands := extractCastCandidatesFromWikiText(sampleWiki)
	if len(cands) < 2 {
		t.Fatalf("expected >= 2 cast candidates, got %d", len(cands))
	}
	hint := FormatCastPromptHint(ProgramCastContext{Program: "サンプル作品A", Candidates: cands})
	if !strings.Contains(hint, "キャラA") || !strings.Contains(hint, "キャラB") {
		t.Fatalf("hint missing expected character names: %s", hint)
	}

	rawAI := `{"caption":"青髪の学生が本を持っている","cutType":"表情・アップ","characters":["キャラA"],"tags":["学生","青髪"],"ocr":""}`
	parsed := parseAIAnalysisJSON(rawAI)
	if len(parsed.Characters) != 1 || parsed.Characters[0] != "キャラA" {
		t.Fatalf("expected character キャラA, got %+v", parsed.Characters)
	}
	foundInTags := false
	for _, tg := range parsed.Tags {
		if tg == "キャラA" {
			foundInTags = true
			break
		}
	}
	if !foundInTags {
		t.Fatalf("expected character name to be merged into tags, got %+v", parsed.Tags)
	}
}

func TestExtractCastCandidatesWithSubsectionsAndRanking(t *testing.T) {
	wiki := `== あらすじ ==
学園都市を舞台にした謎解き物語。

== 登場人物 ==
=== 主要人物 ===
主人公甲（しゅじんこうこう） 声 - 声優A
本作の主人公。茶髪で短髪の学生。
登場人物乙（とうじょうじんぶつおつ） 声 - 声優B
クラス委員の青年。青髪で長身の男性。

=== 教職員 ===
人物丙（じんぶつへい） 声 - 声優C
赤髪の教師。

=== 研究部 ===
人物丁（じんぶつてい） 声 - 声優D
銀髪の研究者の男性。
人物戊（じんぶつぼ） 声 - 声優E
丸眼鏡をかけた黒髪の青年で、図書委員を担当。

== 用語 ==
舞台の説明。
`
	cands := extractCastCandidatesFromWikiText(wiki)
	foundSub := false
	for _, c := range cands {
		if c.Name == "人物戊" {
			foundSub = true
		}
	}
	if !foundSub {
		t.Fatalf("expected 人物戊 to be extracted across === subsections, got %+v", cands)
	}

	ctx := ProgramCastContext{Program: "サンプル作品B", Candidates: cands}
	ranked := RankCastCandidatesForScene(
		ctx,
		"眼鏡をかけた黒髪の男性が微笑んでいる。",
		"",
		"",
		3,
	)
	if len(ranked) == 0 || ranked[0].Name != "人物戊" {
		t.Fatalf("expected 人物戊 to rank #1 for glasses+black-hair male scene, got %+v", ranked)
	}
}

func TestExtractARIBCuesWithColorsRubyFontScaleAndPos(t *testing.T) {
	ass := `[Script Info]
PlayResX: 960
PlayResY: 540

[V4+ Styles]
Style: Default,Yu Gothic UI,36,&H00FFFFFF,&H000000FF,&H00000000,&HA0000000,0,0,0,0,100,100,0,0,3,2,0,7,0,0,0,1

[Events]
Dialogue: 0,0:00:10.00,0:00:13.00,Default,,0,0,0,,{\an7\pos(465,418)\fs18\1c&H00FFFF&}げきは
Dialogue: 0,0:00:10.00,0:00:13.00,Default,,0,0,0,,{\an7\pos(335,442)\fs36\1c&H00FFFF&}１体目 撃破だ！
`
	cues := ExtractARIBCuesWithColors(ass)
	if len(cues) != 2 {
		t.Fatalf("expected 2 cues, got %d", len(cues))
	}
	if cues[0].Text != "げきは" || cues[0].FontScale != 0.5 || cues[0].Align != 7 || cues[0].PosX <= cues[1].PosX {
		t.Fatalf("unexpected ruby cue: %+v (body: %+v)", cues[0], cues[1])
	}
	if cues[1].FontScale != 1.0 || cues[1].Color != "#FFFF00" {
		t.Fatalf("unexpected body cue: %+v", cues[1])
	}
}

func TestFormatCuesAsDialogueInlineRuby(t *testing.T) {
	assCues := []SubtitleCue{
		{Start: 10.0, End: 13.0, Text: "げきは", PosX: 48.4, PosY: 77.4, FontScale: 0.5, Align: 7},
		{Start: 10.0, End: 13.0, Text: "１体目 撃破だ！", PosX: 34.9, PosY: 81.9, FontScale: 1.0, Align: 7},
	}
	gotASS := LookupDialogueAt(assCues, 11.0)
	if gotASS != "１体目 撃破（げきは）だ！" {
		t.Fatalf("ASS inline ruby mismatch: got %q", gotASS)
	}

	srtCues := []SubtitleCue{
		{Start: 10.0, End: 13.0, Text: "げきは / １体目 撃破だ！"},
	}
	gotSRT := LookupDialogueAt(srtCues, 11.0)
	if gotSRT != "１体目 撃破（げきは）だ！" {
		t.Fatalf("SRT inline ruby mismatch: got %q", gotSRT)
	}
}

func TestBuildCharacterReferenceSheet(t *testing.T) {
	tmpDir := t.TempDir()
	names := []string{"主人公甲", "登場人物乙", "人物丁", "人物戊"}
	var cands []CastCandidate
	for i, nm := range names {
		im := image.NewRGBA(image.Rect(0, 0, 120, 160))
		c := color.RGBA{R: uint8(40 + i*50), G: uint8(100 + i*25), B: uint8(180 - i*30), A: 255}
		for y := 0; y < 160; y++ {
			for x := 0; x < 120; x++ {
				im.SetRGBA(x, y, c)
			}
		}
		p := filepath.Join(tmpDir, fmt.Sprintf("p_%d.jpg", i))
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, im, &jpeg.Options{Quality: 85}); err != nil {
			t.Fatalf("encode portrait: %v", err)
		}
		if err := os.WriteFile(p, buf.Bytes(), 0644); err != nil {
			t.Fatalf("write portrait: %v", err)
		}
		cands = append(cands, CastCandidate{Name: nm, PortraitPath: p})
	}
	sheetBytes, indexed, err := BuildCharacterReferenceSheet(cands, 16)
	if err != nil {
		t.Fatalf("BuildCharacterReferenceSheet failed: %v", err)
	}
	if len(indexed) != 4 || indexed[3].Name != "人物戊" {
		t.Fatalf("unexpected indexed order: %+v", indexed)
	}
	dec, _, err := image.Decode(bytes.NewReader(sheetBytes))
	if err != nil {
		t.Fatalf("decode sheet jpeg: %v", err)
	}
	// Adaptive grid: 4 portraits -> 3x2 grid (3*144+4*6 = 456w x 2*184+3*6 = 386h)
	if dec.Bounds().Dx() != 456 || dec.Bounds().Dy() != 386 {
		t.Fatalf("unexpected 4-cell sheet bounds: got %v, want 456x386", dec.Bounds())
	}

	// 7+ portraits switch to 4-column grid: 4*144+5*6 = 606w x 2*184+3*6 = 386h
	seven := append(append([]CastCandidate{}, cands...), cands[:3]...)
	sheet7, idx7, err := BuildCharacterReferenceSheet(seven, 16)
	if err != nil {
		t.Fatalf("BuildCharacterReferenceSheet(7) failed: %v", err)
	}
	if len(idx7) != 7 {
		t.Fatalf("expected 7 indexed candidates, got %d", len(idx7))
	}
	dec7, _, err := image.Decode(bytes.NewReader(sheet7))
	if err != nil {
		t.Fatalf("decode 7-cell sheet jpeg: %v", err)
	}
	if dec7.Bounds().Dx() != 606 || dec7.Bounds().Dy() != 386 {
		t.Fatalf("unexpected 7-cell sheet bounds: got %v, want 606x386", dec7.Bounds())
	}

	// Fewer than 2 portraits returns an error
	if _, _, err := BuildCharacterReferenceSheet(cands[:1], 16); err == nil {
		t.Fatal("expected error for <2 portraits")
	}
}

func TestLearnedCharacterGalleryAndPriorityRanking(t *testing.T) {
	tmpDir := t.TempDir()
	SetCastCacheDir(tmpDir)

	im := image.NewRGBA(image.Rect(0, 0, 160, 120))
	for y := 0; y < 120; y++ {
		for x := 0; x < 160; x++ {
			im.SetRGBA(x, y, color.RGBA{R: 120, G: 80, B: 60, A: 255})
		}
	}
	imgPath := filepath.Join(tmpDir, "char_e.jpg")
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, im, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode jpg: %v", err)
	}
	if err := os.WriteFile(imgPath, buf.Bytes(), 0644); err != nil {
		t.Fatalf("write jpg: %v", err)
	}

	cand, err := SaveLearnedCharacterFromFile("サンプル作品B", "人物戊", imgPath, "丸眼鏡の黒髪男性")
	if err != nil {
		t.Fatalf("SaveLearnedCharacterFromFile failed: %v", err)
	}
	if cand.Role != "LEARNED" || cand.PortraitPath == "" {
		t.Fatalf("unexpected learned candidate: %+v", cand)
	}

	ctx := ProgramCastContext{
		Program: "サンプル作品B",
		Candidates: []CastCandidate{
			{Name: "主人公甲", Role: "MAIN", Traits: "緑髪の少女"},
			{Name: "登場人物乙", Role: "MAIN", Traits: "美形の青年"},
		},
	}
	MergeLearnedCharacters(&ctx, "サンプル作品B")
	ranked := RankCastCandidatesForScene(ctx, "眼鏡をかけた黒髪の男性", "", "", 3)
	if len(ranked) == 0 || ranked[0].Name != "人物戊" {
		t.Fatalf("expected learned 人物戊 to rank #1, got %+v", ranked)
	}
}

func TestSakugaDHashAndMotionContactSheet(t *testing.T) {
	im1 := image.NewRGBA(image.Rect(0, 0, 160, 90))
	im2 := image.NewRGBA(image.Rect(0, 0, 160, 90))
	for y := 0; y < 90; y++ {
		for x := 0; x < 160; x++ {
			v := uint8(x * 255 / 160)
			im1.SetRGBA(x, y, color.RGBA{R: v, G: v, B: v, A: 255})
			iv := uint8(255 - v)
			im2.SetRGBA(x, y, color.RGBA{R: iv, G: iv, B: iv, A: 255})
		}
	}
	h1 := ComputeDHash64(im1)
	h2 := ComputeDHash64(im2)
	if dHashHamming(h1, h1) != 0 {
		t.Fatalf("expected 0 hamming distance for identical image")
	}
	if dHashHamming(h1, h2) < 32 {
		t.Fatalf("expected large hamming distance for inverted gradients, got %d", dHashHamming(h1, h2))
	}
	sheet, err := BuildMotionContactSheet([]image.Image{im1, im2, im1, im2, im1, im2})
	if err != nil {
		t.Fatalf("BuildMotionContactSheet failed: %v", err)
	}
	dec, _, err := image.Decode(bytes.NewReader(sheet))
	if err != nil {
		t.Fatalf("decode motion sheet: %v", err)
	}
	if dec.Bounds().Dx() < 1000 || dec.Bounds().Dy() < 400 {
		t.Fatalf("unexpected 3x2 motion sheet bounds: %v", dec.Bounds())
	}
}

func stubNicoHooks(t *testing.T) {
	t.Helper()
	origKako := kakoLogBaseURL
	origNX := nxJikkyoBaseURL
	origNow := nicoNowFunc
	origClient := nicoHTTPClient
	t.Cleanup(func() {
		kakoLogBaseURL = origKako
		nxJikkyoBaseURL = origNX
		nicoNowFunc = origNow
		nicoHTTPClient = origClient
	})
}

func TestNicoChannelResolutionAndMultilineChat(t *testing.T) {
	cases := map[string]string{
		"ＢＳ１０":          "jk200",
		"ＢＳ１０スターチャンネル":  "jk201",
		"BSJapanext":    "jk263",
		"Ｊ：ＣＯＭ　ＢＳ":      "jk260",
		"ＮＨＫ　ＢＳプレミアム４Ｋ": "jk103",
		"ＮＨＫ　ＢＳ":        "jk101",
		"ＷＯＷＯＷプライム":     "jk191",
		"ＢＳアニマックス":      "jk236",
		"サンテレビ":         "jk13",
		"ＫＢＳ京都":         "jk14",
	}
	for ch, want := range cases {
		if got := ResolveJikkyoChannelID(ch); got != want {
			t.Errorf("ResolveJikkyoChannelID(%q) = %q, want %q", ch, got, want)
		}
	}

	raw := `<chat thread="1" date="1796560010" date_usec="0" mail="184">1行目` + "\n" + `2行目</chat>`
	cs := ParseNicoCommentsWindow([]byte(raw), 1796560000, 1796560030)
	if len(cs) != 1 || !strings.Contains(cs[0].Text, "2行目") {
		t.Fatalf("expected multiline chat to parse, got %+v", cs)
	}
}

func TestFetchKakoLogClampErrorRetryAndEmpty(t *testing.T) {
	stubNicoHooks(t)
	fakeNow := time.Date(2026, 12, 6, 22, 0, 0, 0, jstLocation)
	nicoNowFunc = func() time.Time { return fakeNow }

	startUnix := fakeNow.Add(-120 * time.Second).Unix()
	endUnix := fakeNow.Unix() // right up to now -> must clamp endtime to fakeNow-15

	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		q := r.URL.Query()
		gotStart, _ := strconv.ParseInt(q.Get("starttime"), 10, 64)
		gotEnd, _ := strconv.ParseInt(q.Get("endtime"), 10, 64)
		if gotStart != startUnix-5 {
			t.Errorf("starttime = %d, want %d", gotStart, startUnix-5)
		}
		if n == 1 {
			if gotEnd != fakeNow.Unix()-15 {
				t.Errorf("attempt 1 endtime = %d, want clamped %d", gotEnd, fakeNow.Unix()-15)
			}
			// Simulate server clock 60s behind fakeNow -> Date = fakeNow - 60s -> retry with fakeNow - 65s
			w.Header().Set("Date", fakeNow.Add(-60*time.Second).UTC().Format(http.TimeFormat))
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><error>取得開始時刻または取得終了時刻が不正です。</error>`))
			return
		}
		if gotEnd != fakeNow.Unix()-65 {
			t.Errorf("attempt 2 endtime = %d, want srvSafe %d", gotEnd, fakeNow.Unix()-65)
		}
		_, _ = fmt.Fprintf(w, `<packet><chat date="%d" date_usec="0" mail="184 ue">修正後の取得</chat></packet>`, startUnix+10)
	}))
	defer srv.Close()
	kakoLogBaseURL = srv.URL
	nicoHTTPClient = srv.Client()

	cs, err := FetchKakoLogNicoComments("jk9", startUnix, endUnix)
	if err != nil {
		t.Fatalf("FetchKakoLogNicoComments failed: %v", err)
	}
	if len(cs) != 1 || cs[0].Text != "修正後の取得" || atomic.LoadInt32(&calls) != 2 {
		t.Fatalf("unexpected retry result calls=%d cs=%+v", calls, cs)
	}

	// Too recent window (within last 15s) returns errKakoLogTooRecent immediately without HTTP request
	beforeCalls := atomic.LoadInt32(&calls)
	_, errRecent := FetchKakoLogNicoComments("jk9", fakeNow.Add(-8*time.Second).Unix(), fakeNow.Unix())
	if !errors.Is(errRecent, errKakoLogTooRecent) {
		t.Fatalf("expected errKakoLogTooRecent, got %v", errRecent)
	}
	if atomic.LoadInt32(&calls) != beforeCalls {
		t.Fatalf("expected zero HTTP calls for too-recent window")
	}

	// Persistent <error> returns error, whereas empty <packet></packet> returns (nil, nil)
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "jk8") {
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><error>server err</error>`))
			return
		}
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><packet></packet>`))
	}))
	defer srv2.Close()
	kakoLogBaseURL = srv2.URL
	if _, err := FetchKakoLogNicoComments("jk8", startUnix, endUnix-30); err == nil {
		t.Fatalf("expected error on persistent <error> XML")
	}
	emptyC, emptyErr := FetchKakoLogNicoComments("jk9", startUnix, endUnix-30)
	if emptyErr != nil || len(emptyC) != 0 {
		t.Fatalf("expected (nil, nil) on empty packet, got (%+v, %v)", emptyC, emptyErr)
	}
}

func TestFetchNXJikkyoThreadsAndCrossDayRollover(t *testing.T) {
	stubNicoHooks(t)
	// Window spans 03:59:50 .. 04:00:10 JST -> overlaps both PAST thread 101 and ACTIVE thread 102, ignores UPCOMING 103
	winStart := time.Date(2026, 12, 6, 3, 59, 50, 0, jstLocation).Unix()
	winEnd := time.Date(2026, 12, 6, 4, 0, 10, 0, jstLocation).Unix()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/channels/jk9/threads":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 103, "start_at": "2026-12-07T04:00:00", "end_at": "2026-12-08T04:00:00", "status": "UPCOMING"},
				{"id": 102, "start_at": "2026-12-06T04:00:00", "end_at": "2026-12-07T04:00:00", "status": "ACTIVE"},
				{"id": 101, "start_at": "2026-12-05T04:00:00", "end_at": "2026-12-06T04:00:00", "status": "PAST"},
			})
		case "/api/v1/threads/102":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 102,
				"comments": []map[string]any{
					{"date": "2026-12-06T04:00:04.250000+09:00", "mail": "ue yellow big", "content": "またいだ！"},
					{"date": "2026-12-06T04:05:00.000000+09:00", "mail": "184", "content": "範囲外"},
				},
			})
		case "/api/v1/threads/101":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 101,
				"comments": []map[string]any{
					{"date": "2026-12-06T03:59:55.500000+09:00", "mail": "184", "content": "直前のコメント"},
				},
			})
		case "/api/v1/threads/104":
			_, _ = w.Write([]byte(`{"id":104,"comments":null}`))
		case "/api/v1/channels/jk333/threads":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 104, "start_at": "2026-12-06T04:00:00", "end_at": "2026-12-07T04:00:00", "status": "ACTIVE"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	nxJikkyoBaseURL = srv.URL
	nicoHTTPClient = srv.Client()

	cs, err := FetchNXJikkyoNicoComments("jk9", winStart, winEnd)
	if err != nil {
		t.Fatalf("FetchNXJikkyoNicoComments failed: %v", err)
	}
	if len(cs) != 2 || cs[0].Text != "直前のコメント" || cs[1].Text != "またいだ！" {
		t.Fatalf("unexpected NX comments across 04:00 rollover: %+v", cs)
	}
	if cs[1].Pos != "ue" || cs[1].Color != "#FFFF00" || cs[1].Size != "big" {
		t.Fatalf("unexpected mail parsing on NX comment: %+v", cs[1])
	}

	emptyNull, errNull := FetchNXJikkyoNicoComments("jk333", winStart+300, winEnd+300)
	if errNull != nil || len(emptyNull) != 0 {
		t.Fatalf("expected (nil, nil) for comments:null, got (%+v, %v)", emptyNull, errNull)
	}
}

func TestAutoSaveNicoCommentsDetailedFallbackAndHints(t *testing.T) {
	stubNicoHooks(t)
	now := time.Date(2026, 12, 6, 22, 0, 0, 0, jstLocation)
	nicoNowFunc = func() time.Time { return now }

	tmpDir := t.TempDir()
	cfg := defaultConfig(tmpDir)
	cfg.NicoCommentsDir = filepath.Join(tmpDir, "NicoComments")
	cfg.NicoJKLogDir = filepath.Join(tmpDir, "NicoJK")
	cfg.AutoFetchNicoComments = true

	// 1. KakoLog too-recent -> NX-Jikkyo fallback succeeds & persists
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/channels/jk9/threads":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 201, "start_at": "2026-12-06T04:00:00", "end_at": "2026-12-07T04:00:00", "status": "ACTIVE"},
			})
		case "/api/v1/threads/201":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 201,
				"comments": []map[string]any{
					{"date": now.Add(-4 * time.Second).Format(time.RFC3339Nano), "mail": "184", "content": "リアルタイム取得"},
				},
			})
		case "/api/v1/channels/jk333/threads":
			_, _ = w.Write([]byte(`[]`))
		default:
			_, _ = w.Write([]byte(`<packet></packet>`))
		}
	}))
	defer srv.Close()
	kakoLogBaseURL = srv.URL
	nxJikkyoBaseURL = srv.URL
	nicoHTTPClient = srv.Client()

	mediaPath := filepath.Join(tmpDir, "snap_20261206_220000_000.ts")
	res := AutoSaveNicoCommentsDetailed(tmpDir, cfg, mediaPath, "TOKYO MX1", "テストアニメ", now.Format("2006-01-02 15:04:05"), 8.0)
	if res.Source != "nx_jikkyo_api" || len(res.Comments) != 1 || res.Comments[0].Text != "リアルタイム取得" || res.SavedPath == "" {
		t.Fatalf("expected nx_jikkyo_api fallback save, got %+v", res)
	}

	// 2. Hints: (a) local jk9 dir exists & empty window -> "この時間帯の投稿なし", NOT "logfileMode=1"
	if err := os.MkdirAll(filepath.Join(cfg.NicoJKLogDir, "jk9"), 0755); err != nil {
		t.Fatal(err)
	}
	resEmptyLocal := AutoSaveNicoCommentsDetailed(tmpDir, cfg, filepath.Join(tmpDir, "m2.ts"), "TOKYO MX1", "テストアニメ", now.Add(-1*time.Hour).Format("2006-01-02 15:04:05"), 10.0)
	if !strings.Contains(resEmptyLocal.Hint, "この時間帯の投稿なし") || strings.Contains(resEmptyLocal.Hint, "logfileMode=1") {
		t.Fatalf("unexpected hint when local jk9 dir exists: %q", resEmptyLocal.Hint)
	}

	// 3. Hints: (b) no local jk333 dir & both APIs empty -> "過去ログ/NXとも0件"
	resEmptyBoth := AutoSaveNicoCommentsDetailed(tmpDir, cfg, filepath.Join(tmpDir, "m3.ts"), "AT-X", "テストアニメ", now.Add(-1*time.Hour).Format("2006-01-02 15:04:05"), 10.0)
	if !strings.Contains(resEmptyBoth.Hint, "過去ログ/NXとも0件") {
		t.Fatalf("expected 過去ログ/NXとも0件 hint, got %q", resEmptyBoth.Hint)
	}

	// 4. Hints: (c) both APIs fail -> "取得エラー"
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	defer errSrv.Close()
	kakoLogBaseURL = errSrv.URL
	nxJikkyoBaseURL = errSrv.URL
	nicoHTTPClient = errSrv.Client()
	resAPIErr := AutoSaveNicoCommentsDetailed(tmpDir, cfg, filepath.Join(tmpDir, "m4.ts"), "AT-X", "テストアニメ", now.Add(-1*time.Hour).Format("2006-01-02 15:04:05"), 10.0)
	if !strings.Contains(resAPIErr.Hint, "取得エラー") {
		t.Fatalf("expected 取得エラー hint, got %q", resAPIErr.Hint)
	}
}

func TestInferCapturedAtForMedia(t *testing.T) {
	tmpDir := t.TempDir()
	snapPath := filepath.Join(tmpDir, "snap_20261206_215958_378_p11364.ts")
	if got := inferCapturedAtForMedia(snapPath); got != "2026-12-06 21:59:58" {
		t.Fatalf("inferCapturedAtForMedia(snap) = %q, want 2026-12-06 21:59:58", got)
	}
	recPath := filepath.Join(tmpDir, "20261205_0000_recording.ts")
	if err := os.WriteFile(recPath, []byte("ts"), 0644); err != nil {
		t.Fatal(err)
	}
	modTime := time.Date(2026, 12, 6, 1, 23, 45, 0, time.Local)
	if err := os.Chtimes(recPath, modTime, modTime); err != nil {
		t.Fatal(err)
	}
	if got := inferCapturedAtForMedia(recPath); got != "2026-12-06 01:23:45" {
		t.Fatalf("inferCapturedAtForMedia(rec ModTime) = %q, want 2026-12-06 01:23:45", got)
	}
}

func TestAutoSaveNicoComments_RefreshesRecentLocalTailCache(t *testing.T) {
	stubNicoHooks(t)
	tmpDir := t.TempDir()
	jkDir := filepath.Join(tmpDir, "NicoJK", "jk9")
	if err := mkdirAllTest(jkDir); err != nil {
		t.Fatal(err)
	}

	startDT := time.Date(2026, 12, 7, 22, 0, 0, 0, time.Local)
	startUnix := startDT.Unix()
	const durSec = 60.0
	endDT := startDT.Add(time.Duration(durSec * float64(time.Second)))
	endUnix := endDT.Unix()
	capturedAt := endDT.Format("2006-01-02 15:04:05")

	logPath := filepath.Join(jkDir, itoa64(startUnix)+".txt")
	initialLog := `<chat date="` + itoa64(startUnix+10) + `" date_usec="0" mail="184">hello</chat>` + "\n" +
		`<chat date="` + itoa64(startUnix+54) + `" date_usec="0" mail="184">nice</chat>` + "\n"
	if err := writeFileTest(logPath, []byte(initialLog)); err != nil {
		t.Fatal(err)
	}

	cfg := defaultConfig(tmpDir)
	cfg.NicoCommentsDir = filepath.Join(tmpDir, "NicoComments")
	cfg.NicoJKLogDir = filepath.Join(tmpDir, "NicoJK")
	cfg.AutoFetchNicoComments = false
	mediaPath := filepath.Join(tmpDir, "snap_20261207_220100_000.ts")

	now1 := time.Unix(endUnix+1, 0)
	nicoNowFunc = func() time.Time { return now1 }
	res1 := AutoSaveNicoCommentsDetailed(tmpDir, cfg, mediaPath, "TOKYO MX", "テストアニメ", capturedAt, durSec)
	if res1.Source != "nicojk_local" || len(res1.Comments) != 2 || res1.SavedPath == "" {
		t.Fatalf("expected initial nicojk_local save with 2 comments, got %+v", res1)
	}
	if err := os.Chtimes(res1.SavedPath, now1, now1); err != nil {
		t.Fatal(err)
	}

	// Simulate delayed NicoJK flush of trailing comment at duration - 1s
	appendedLog := initialLog + `<chat date="` + itoa64(endUnix-1) + `" date_usec="250000" mail="184">tail</chat>` + "\n"
	if err := writeFileTest(logPath, []byte(appendedLog)); err != nil {
		t.Fatal(err)
	}

	now2 := time.Unix(endUnix+6, 0)
	nicoNowFunc = func() time.Time { return now2 }

	origBaseDir := baseDir
	baseDir = tmpDir
	t.Cleanup(func() { baseDir = origBaseDir })

	srv := &StudioServer{cfg: cfg}
	st := &SessionState{
		Path:        mediaPath,
		ChannelName: "TOKYO MX",
		EventName:   "テストアニメ",
		CapturedAt:  capturedAt,
		Probe:       MediaProbe{Duration: durSec},
	}
	res2 := srv.resolveNicoCommentsDetailedForSession(cfg, st)
	if res2.Source != "nicojk_local" || len(res2.Comments) != 3 || res2.Comments[2].Text != "tail" {
		t.Fatalf("expected refreshed local tail comment, got src=%q count=%d comments=%+v", res2.Source, len(res2.Comments), res2.Comments)
	}
	if err := os.Chtimes(res2.SavedPath, now2, now2); err != nil {
		t.Fatal(err)
	}

	// Past the tail refresh window with no new comments -> returns cached and stamps mtime finalized
	now3 := time.Unix(endUnix+30, 0)
	nicoNowFunc = func() time.Time { return now3 }
	res3 := AutoSaveNicoCommentsDetailed(tmpDir, cfg, mediaPath, "TOKYO MX", "テストアニメ", capturedAt, durSec)
	if res3.Source != "cached" || len(res3.Comments) != 3 {
		t.Fatalf("expected finalized cached result with 3 comments, got src=%q count=%d", res3.Source, len(res3.Comments))
	}
	info, err := os.Stat(res3.SavedPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.ModTime().Unix() < now3.Unix() {
		t.Fatalf("expected finalized mtime >= %d, got %d", now3.Unix(), info.ModTime().Unix())
	}
	if shouldRefreshRecentLocalNicoCache(res3.SavedPath, capturedAt, durSec) {
		t.Fatalf("expected finalized cache not to trigger refresh")
	}

	// Empty/malformed capturedAt or non-local sources ("sidecar", manual without source) must not trigger refresh
	if shouldRefreshRecentLocalNicoCache(res3.SavedPath, "", durSec) {
		t.Fatalf("expected empty capturedAt not to trigger refresh")
	}
	sidecarMedia := filepath.Join(tmpDir, "sidecar_clip.ts")
	spSidecar, err := saveNicoCommentsStruct(cfg, sidecarMedia, "TOKYO MX", "テストアニメ", "sidecar", res1.Comments)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(spSidecar, now1, now1); err != nil {
		t.Fatal(err)
	}
	nicoNowFunc = func() time.Time { return now2 }
	if shouldRefreshRecentLocalNicoCache(spSidecar, capturedAt, durSec) {
		t.Fatalf("expected sidecar cache not to trigger refresh")
	}
	manualMedia := filepath.Join(tmpDir, "manual_clip.ts")
	spManual, _, err := SaveNicoCommentsForMedia(cfg, manualMedia, "TOKYO MX", "テストアニメ", []byte(`[{"timeSec":5,"text":"manual"}]`))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(spManual, now1, now1); err != nil {
		t.Fatal(err)
	}
	if shouldRefreshRecentLocalNicoCache(spManual, capturedAt, durSec) {
		t.Fatalf("expected manual cache not to trigger refresh")
	}
}

func TestLoadLiveLocalNicoCommentsAt_AlignsWithDuration(t *testing.T) {
	stubNicoHooks(t)
	tmpDir := t.TempDir()
	jkDir := filepath.Join(tmpDir, "NicoJK", "jk9")
	if err := mkdirAllTest(jkDir); err != nil {
		t.Fatal(err)
	}
	capDT := time.Date(2026, 12, 7, 23, 0, 12, 0, time.Local)
	startUnix := capDT.Add(-12 * time.Second).Unix()
	logPath := filepath.Join(jkDir, itoa64(startUnix)+".txt")
	logContent := `<chat date="` + itoa64(capDT.Add(-2*time.Second).Unix()) + `" date_usec="0" mail="184">live_tail</chat>` + "\n"
	if err := writeFileTest(logPath, []byte(logContent)); err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig(tmpDir)
	cfg.NicoJKLogDir = filepath.Join(tmpDir, "NicoJK")
	got := loadLiveLocalNicoCommentsAt(tmpDir, cfg, "TOKYO MX1", "テストアニメ", capDT, 12.0)
	if len(got) != 1 || got[0].Text != "live_tail" || got[0].TimeSec != 10.0 {
		t.Fatalf("loadLiveLocalNicoCommentsAt mismatch: %+v", got)
	}
}

func TestPlanInstantCaptureVariantsAndHelpers(t *testing.T) {
	variantCases := []struct {
		mode    string
		hasSub  bool
		hasNico bool
		want    []string
	}{
		{"single", false, false, []string{"clean"}},
		{"single", true, false, []string{"clean"}},
		{"single", false, true, []string{"clean"}},
		{"single", true, true, []string{"clean"}},
		{"with_sub", false, false, []string{"clean"}},
		{"with_sub", true, false, []string{"clean", "sub"}},
		{"with_sub", false, true, []string{"clean"}},
		{"with_sub", true, true, []string{"clean", "sub"}},
		{"with_sub_nico", true, true, []string{"clean", "sub", "sub_nico"}},
		{"with_sub_nico", true, false, []string{"clean", "sub"}},
		{"with_sub_nico", false, true, []string{"clean", "nico"}},
		{"with_sub_nico", false, false, []string{"clean"}},
	}
	for _, tc := range variantCases {
		got := planInstantCaptureVariants(tc.mode, tc.hasSub, tc.hasNico)
		if len(got) != len(tc.want) {
			t.Fatalf("planInstantCaptureVariants(%q, sub=%v, nico=%v) = %v, want %v", tc.mode, tc.hasSub, tc.hasNico, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("planInstantCaptureVariants(%q, sub=%v, nico=%v) = %v, want %v", tc.mode, tc.hasSub, tc.hasNico, got, tc.want)
			}
		}
	}

	// Active Nico comment window boundary tests
	if !hasActiveNicoCommentAt([]NicoComment{{TimeSec: 1.0, Text: "ok", Pos: "naka"}}, 5.1) {
		t.Errorf("expected scrolling comment at 1.0s to still be active at 5.1s")
	}
	if hasActiveNicoCommentAt([]NicoComment{{TimeSec: 1.0, Text: "expired", Pos: "naka"}}, 5.2) {
		t.Errorf("expected scrolling comment at 1.0s to be expired at 5.2s")
	}
	if hasActiveNicoCommentAt([]NicoComment{{TimeSec: 10.5, Text: "future", Pos: "naka"}}, 10.0) {
		t.Errorf("future comment (+0.5s) must not trigger active capture variant")
	}
	if !hasActiveNicoCommentAt([]NicoComment{{TimeSec: 2.0, Text: "top", Pos: "ue"}}, 4.9) {
		t.Errorf("expected fixed ue comment at 2.0s to be active at 4.9s")
	}
	if hasActiveNicoCommentAt([]NicoComment{{TimeSec: 2.0, Text: "top_exp", Pos: "ue"}}, 5.0) {
		t.Errorf("expected fixed ue comment at 2.0s to expire at 5.0s")
	}
	if hasActiveNicoCommentAt([]NicoComment{{TimeSec: 2.0, Text: "   ", Pos: "naka"}}, 2.5) {
		t.Errorf("blank comment text must not count as active")
	}

	// Variant path builder and collision suffix
	dir := t.TempDir()
	basePath := filepath.Join(dir, "20261207_233700_000.png")
	if got := buildVariantStillPath(basePath, "_sub"); got != filepath.Join(dir, "20261207_233700_000_sub.png") {
		t.Fatalf("variant sub path = %q", got)
	}
	if got := buildVariantStillPath(basePath, "_sub_nico"); got != filepath.Join(dir, "20261207_233700_000_sub_nico.png") {
		t.Fatalf("variant sub_nico path = %q", got)
	}
	if got := buildVariantStillPath(basePath, "_nico"); got != filepath.Join(dir, "20261207_233700_000_nico.png") {
		t.Fatalf("variant nico path = %q", got)
	}
	if err := writeFileTest(filepath.Join(dir, "20261207_233700_000_sub.png"), []byte("x")); err != nil {
		t.Fatal(err)
	}
	if got := buildVariantStillPath(basePath, "_sub"); got != filepath.Join(dir, "20261207_233700_000_sub_1.png") {
		t.Fatalf("variant sub collision path = %q", got)
	}
}

func TestBuildPreviewStreamArgs(t *testing.T) {
	w1, h1 := calcPreviewStreamDims(1920, 1080, 720)
	if w1 != 1280 || h1 != 720 {
		t.Fatalf("calcPreviewStreamDims(1920, 1080, 720) = (%d,%d), want (1280,720)", w1, h1)
	}
	w2, h2 := calcPreviewStreamDims(720, 480, 720)
	if w2 != 720 || h2 != 480 {
		t.Fatalf("calcPreviewStreamDims(720, 480, 720) = (%d,%d), want (720,480)", w2, h2)
	}
	w3, h3 := calcPreviewStreamDims(1439, 1080, 720)
	if w3%2 != 0 || h3%2 != 0 {
		t.Fatalf("calcPreviewStreamDims odd input must round to even: (%d,%d)", w3, h3)
	}

	if _, err := BuildPreviewStreamArgs(MediaProbe{}, 0, 0, "bwdif60"); err == nil {
		t.Fatalf("expected error on empty probe path")
	}

	aIdx := 1
	probeAudio := MediaProbe{
		Path:             filepath.Join(t.TempDir(), "clip.ts"),
		Duration:         120.0,
		DisplayWidth:     1920,
		DisplayHeight:    1080,
		VideoStreamIndex: 0,
		AudioStreamIndex: &aIdx,
	}
	args, err := BuildPreviewStreamArgs(probeAudio, 15.5, 4.2, "bwdif60")
	if err != nil {
		t.Fatalf("BuildPreviewStreamArgs failed: %v", err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-fflags +genpts+discardcorrupt",
		"-analyzeduration 8000000",
		"-probesize 10000000",
		"-t 4.200",
		"-map 0:1",
		"-c:a aac",
		"-ar 48000",
		"bwdif=mode=send_field:parity=auto:deint=all,scale=1280:720:flags=bilinear",
		"-c:v libx264",
		"-profile:v baseline",
		"-level:v 4.1",
		"-g 60",
		"-avoid_negative_ts make_zero",
		"frag_keyframe+empty_moov+default_base_moof",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("preview stream args missing %q:\n%s", want, joined)
		}
	}
	if gotMime := PreviewStreamMIMEType(probeAudio); gotMime != `video/mp4; codecs="avc1.42e029, mp4a.40.2"` {
		t.Errorf("PreviewStreamMIMEType(audio) = %q", gotMime)
	}

	probeNoAudio := MediaProbe{
		Path:          probeAudio.Path,
		Duration:      30.0,
		DisplayWidth:  720,
		DisplayHeight: 480,
	}
	if gotMime := PreviewStreamMIMEType(probeNoAudio); gotMime != `video/mp4; codecs="avc1.42e029"` {
		t.Errorf("PreviewStreamMIMEType(no audio) = %q", gotMime)
	}
	argsNoAud, err := BuildPreviewStreamArgs(probeNoAudio, 2.0, 0, "bwdif30")
	if err != nil {
		t.Fatalf("BuildPreviewStreamArgs(no audio) failed: %v", err)
	}
	joinedNoAud := strings.Join(argsNoAud, " ")
	if !strings.Contains(joinedNoAud, " -an ") || strings.Contains(joinedNoAud, "-c:a aac") {
		t.Errorf("expected -an and no AAC for audio-less stream: %s", joinedNoAud)
	}
	if !strings.Contains(joinedNoAud, "bwdif=mode=send_frame:parity=auto:deint=all,scale=720:480") {
		t.Errorf("expected 720x480 bwdif30 filter: %s", joinedNoAud)
	}
}

func TestCalcUpscale4KAndScalingHelpers(t *testing.T) {
	// Disabled: preserve original display dimensions
	if w, h := calcUpscale4KDims(1920, 1080, false); w != 1920 || h != 1080 {
		t.Errorf("disabled 1920x1080 -> (%d,%d), want (1920,1080)", w, h)
	}
	// Standard 16:9 HD -> 4K UHD
	if w, h := calcUpscale4KDims(1920, 1080, true); w != 3840 || h != 2160 {
		t.Errorf("1920x1080 -> (%d,%d), want (3840,2160)", w, h)
	}
	// 4:3 SD/HD (1440x1080) -> height-bound 2880x2160
	if w, h := calcUpscale4KDims(1440, 1080, true); w != 2880 || h != 2160 {
		t.Errorf("1440x1080 -> (%d,%d), want (2880,2160)", w, h)
	}
	// Already >= 4K: never downscale or inflate
	if w, h := calcUpscale4KDims(3840, 2160, true); w != 3840 || h != 2160 {
		t.Errorf("3840x2160 -> (%d,%d), want (3840,2160)", w, h)
	}
	if w, h := calcUpscale4KDims(4096, 2160, true); w != 4096 || h != 2160 {
		t.Errorf("4096x2160 -> (%d,%d), want (4096,2160)", w, h)
	}

	regs := []LogoRegion{{X: 1700, Y: 20, W: 160, H: 48}}
	scaledRegs := scaleLogoRegions(regs, 1920, 1080, 3840, 2160)
	if len(scaledRegs) != 1 || scaledRegs[0].X != 3400 || scaledRegs[0].Y != 40 || scaledRegs[0].W != 320 || scaledRegs[0].H != 96 {
		t.Fatalf("unexpected scaledRegs: %+v", scaledRegs)
	}
	cb := &CropBox{X: 100, Y: 50, W: 960, H: 540}
	scb := scaleCropBox(cb, 1920, 1080, 3840, 2160)
	if scb == nil || scb.X != 200 || scb.Y != 100 || scb.W != 1920 || scb.H != 1080 {
		t.Fatalf("unexpected scaledCrop: %+v", scb)
	}
	rects := scaleImageRects([]image.Rectangle{image.Rect(10, 20, 110, 70)}, 1920, 1080, 3840, 2160)
	if len(rects) != 1 || rects[0] != image.Rect(20, 40, 220, 140) {
		t.Fatalf("unexpected scaledRects: %+v", rects)
	}
}

func TestUpscaleDimsMethodsESRGANAndStitchPostFilter(t *testing.T) {
	// General scale math (disabled, 4k, 1.5x, 2x, 3x, 4x, proportional maxSide cap)
	dimCases := []struct {
		w, h    int
		enabled bool
		scale   string
		maxSide int
		wantW   int
		wantH   int
	}{
		{1920, 1080, false, "2x", 7680, 1920, 1080},
		{1920, 1080, true, "4k", 7680, 3840, 2160},
		{1440, 1080, true, "4k", 7680, 2880, 2160},
		{1920, 1080, true, "1.5x", 7680, 2880, 1620},
		{1920, 1080, true, "2x", 7680, 3840, 2160},
		{1920, 1080, true, "3x", 7680, 5760, 3240},
		{1920, 1080, true, "4x", 7680, 7680, 4320},
		{3840, 2160, true, "4x", 7680, 7680, 4320},
		{7680, 4320, true, "2x", 7680, 7680, 4320},
		{4000, 1000, true, "4x", 12000, 12000, 3000},
		{1920, 1080, true, "unknown", 7680, 3840, 2160},
	}
	for _, tc := range dimCases {
		gotW, gotH := calcUpscaleDimsWithMax(tc.w, tc.h, tc.enabled, tc.scale, tc.maxSide)
		if gotW != tc.wantW || gotH != tc.wantH {
			t.Errorf("calcUpscaleDimsWithMax(%d,%d,%v,%q,%d) = (%d,%d), want (%d,%d)",
				tc.w, tc.h, tc.enabled, tc.scale, tc.maxSide, gotW, gotH, tc.wantW, tc.wantH)
		}
	}
	if gotW, gotH := calcUpscaleDims(1920, 1080, true, "2x"); gotW != 3840 || gotH != 2160 {
		t.Errorf("calcUpscaleDims(2x) = (%d,%d), want (3840,2160)", gotW, gotH)
	}

	// FFmpeg scale flags and filter chain method wiring
	if f := ffmpegScaleFlagsForMethod("spline"); f != "spline+accurate_rnd+full_chroma_int" {
		t.Errorf("spline flags = %q", f)
	}
	if f := ffmpegScaleFlagsForMethod("bicubic"); f != "bicubic+accurate_rnd+full_chroma_int" {
		t.Errorf("bicubic flags = %q", f)
	}
	if f := ffmpegScaleFlagsForMethod("unknown"); f != "lanczos+accurate_rnd+full_chroma_int" {
		t.Errorf("default flags = %q", f)
	}
	chainSpline := buildStillFilterChainWithMethod("pure", "none", 3840, 2160, false, "spline")
	if !strings.Contains(chainSpline, "flags=spline+accurate_rnd+full_chroma_int") {
		t.Errorf("expected spline flag in %q", chainSpline)
	}
	chainSharp := buildStillFilterChainWithMethod("sharp_deblock", "none", 3840, 2160, false, "bicubic")
	if !strings.Contains(chainSharp, "flags=bicubic+accurate_rnd+full_chroma_int") || !strings.Contains(chainSharp, "cas=strength=0.30") {
		t.Errorf("unexpected sharp bicubic chain: %q", chainSharp)
	}
	chainAI := buildStillFilterChainWithMethod("anime_ai", "none", 1920, 1080, true, "bicubic")
	if !strings.Contains(chainAI, "flags=lanczos+accurate_rnd+full_chroma_int") {
		t.Errorf("forAI chain should keep lanczos flag: %q", chainAI)
	}

	// ESRGAN model/scale/tiling selection
	esrCases := []struct {
		preset string
		method string
		en     bool
		model  string
		scale  string
		tile   bool
	}{
		{"pure", "realesrgan_anime", true, "realesr-animevideov3-x2", "2", false},
		{"pure", "realesrgan_x4plus_anime", true, "realesrgan-x4plus-anime", "4", true},
		{"fast_deblock", "realesrgan_x4plus", true, "realesrgan-x4plus", "4", true},
		{"live_ai", "lanczos", true, "realesrgan-x4plus", "4", true},
		{"anime_ai", "realesrgan_x4plus_anime", false, "realesr-animevideov3-x2", "2", false},
		{"live_ai", "realesrgan_anime", false, "realesrgan-x4plus", "4", true},
	}
	for _, tc := range esrCases {
		m, s, tile := resolveESRGANModelAndScale(tc.preset, tc.method, tc.en)
		if m != tc.model || s != tc.scale || tile != tc.tile {
			t.Errorf("resolveESRGANModelAndScale(%q,%q,%v) = (%q,%q,%v), want (%q,%q,%v)",
				tc.preset, tc.method, tc.en, m, s, tile, tc.model, tc.scale, tc.tile)
		}
	}

	// Stitch post filter
	if vf := buildStitchPostFilter("pure", "lanczos", 1920, 1080, 1920, 1080); vf != "" {
		t.Errorf("expected empty stitch filter for no-op pure, got %q", vf)
	}
	if vf := buildStitchPostFilter("pure", "spline", 1920, 1080, 3840, 2160); vf != "scale=w=3840:h=2160:flags=spline+accurate_rnd+full_chroma_int" {
		t.Errorf("unexpected stitch scale filter: %q", vf)
	}
	if vf := buildStitchPostFilter("sharp_deblock", "bicubic", 1920, 1080, 3840, 2160); vf != "scale=w=3840:h=2160:flags=bicubic+accurate_rnd+full_chroma_int,cas=strength=0.30" {
		t.Errorf("unexpected stitch sharp+scale filter: %q", vf)
	}
	if vf := buildStitchPostFilter("sharp_deblock", "lanczos", 1920, 1080, 1920, 1080); vf != "cas=strength=0.30" {
		t.Errorf("unexpected stitch sharp-only filter: %q", vf)
	}
}

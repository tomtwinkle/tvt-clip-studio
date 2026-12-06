package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
				f.SetNRGBA(x, y, color.NRGBA{R: bv / 2, G: bv, B: minUint8(255, int(bv)+20), A: 255})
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

func minUint8(a, b int) uint8 {
	if a < b {
		return uint8(a)
	}
	return uint8(b)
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
		{Start: 10.0, End: 13.2, Text: "スイスで起きた大規模土石流"},
	}
	srtPath, jsonPath, err := SaveARIBSubtitlesForMedia(cfg, mediaPath, "テレビ朝日", "テスト番組", cues)
	if err != nil || srtPath == "" || jsonPath == "" {
		t.Fatalf("SaveARIBSubtitlesForMedia failed: err=%v srt=%q json=%q", err, srtPath, jsonPath)
	}
	if rawSRT, rErr := os.ReadFile(srtPath); rErr != nil || !strings.Contains(string(rawSRT), "これはテスト字幕です") {
		t.Fatalf("saved SRT invalid: err=%v", rErr)
	}
	_, loaded := LoadSavedARIBSubtitles(cfg, mediaPath)
	if len(loaded) != 2 || loaded[1].Text != "スイスで起きた大規模土石流" {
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
Dialogue: 0,0:00:08.00,0:00:14.00,Default,,0,0,0,,遠くの世界の話だと\Nずっと思い込んでいた〉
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

	fb := GenerateARIBFallbackASS([]SubtitleCue{{Start: 8.0, End: 14.0, Text: "遠くの世界の話だと / ずっと思い込んでいた〉"}}, 1920, 1080, 11.5, 11.5)
	if !strings.Contains(fb, "Dialogue: 0,0:00:00.00,0:00:02.00,ARIB") || !strings.Contains(fb, "遠くの世界の話だと") {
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
Dialogue: 0,0:00:00.00,0:00:04.00,Default,,0,0,0,,{\pos(420,310)\c&H00FF00&}体調 大丈夫？
Dialogue: 0,0:00:00.00,0:00:04.00,Default,,0,0,0,,{\c&H00FFFF&}体調 大丈夫ですか？`

	cfg := defaultConfig("")
	cfg.SubtitleFontName = "Meiryo"
	cfg.SubtitleBgOpacity = 0.0
	styled := ApplyUserStyleToNativeASS(nativeASS, cfg)
	if !strings.Contains(styled, "Style: Default,Meiryo,") {
		t.Fatalf("expected Meiryo font in styled ASS:\n%s", styled)
	}
	if !strings.Contains(styled, `{\pos(420,310)\c&H00FF00&}体調 大丈夫？`) || !strings.Contains(styled, `{\c&H00FFFF&}体調 大丈夫ですか？`) {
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
銀髪のツインテールの魔法使い。
キャラB（声 - 声優B）
長い紫色の髪を持つ少女。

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

	rawAI := `{"caption":"銀髪の魔法使いが杖を構えている","cutType":"表情・アップ","characters":["キャラA"],"tags":["魔法使い","銀髪"],"ocr":""}`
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
本作の主人公。そばかすのある小柄な少女で緑髪。
登場人物乙（とうじょうじんぶつおつ） 声 - 声優B
都市を管理する美形の青年。紫紺の黒髪の長身男性。

=== 上級職 ===
人物丙（じんぶつへい） 声 - 声優C
赤い髪と翡翠の目を持つ上級職。

=== 一族 ===
人物丁（じんぶつてい） 声 - 声優D
モノクルを着けた参謀の男性。
人物戊（じんぶつぼ） 声 - 声優E
人物丁の養子で主人公甲の従兄。丸眼鏡をかけた小柄な黒髪の青年で、算盤と数字を愛する文官。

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
		"眼鏡をかけた黒髪の男性キャラクターが微笑み、背景には赤い柱と女性キャラクターが見える。",
		"う〜ん。",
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

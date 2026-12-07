package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadSaveIniConfig_RoundTripAndClamps(t *testing.T) {
	baseDir := t.TempDir()
	pluginsDir := filepath.Join(baseDir, "Plugins")
	if err := os.MkdirAll(pluginsDir, 0755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}
	iniFile := filepath.Join(pluginsDir, "TVTClipStudio.ini")

	// Missing INI returns defaults
	def := LoadIniConfig(baseDir, iniFile)
	if def.RingBufferMB != 6144 || def.MaxRewindMinutes != 30 || def.DefaultDumpSeconds != 300 || def.LocalAIIdleSec != 180 {
		t.Fatalf("unexpected defaults: %+v", def)
	}
	if def.StillCopyClipboard {
		t.Errorf("StillCopyClipboard default must be false so instant capture never overwrites clipboard unexpectedly")
	}
	if !def.SuppressLogos || !def.EnableWebCharacterSearch || !def.AutoFetchNicoComments || def.SubtitleFontSize != 64 || def.SubtitleBgOpacity != 0.68 || def.CKeyCaptureMode != "nico_arib" || def.InstantCaptureMode != "single" {
		t.Errorf("unexpected new default settings: %+v", def)
	}

	// Below-minimum and above-maximum boundaries + invalid enum
	rawIni := strings.Join([]string{
		"[Settings]",
		"RingBufferMB=10",
		"MaxRewindMinutes=99",
		"DefaultDumpSeconds=1",
		"QuickClipSeconds=9999",
		"LocalAIMode=invalid_mode",
		"LocalAIIdleSec=5",
		"FolderStructure=date_program",
		"TempDir=..\\CustomTemp",
		"CatalogDBPath=..\\CustomData\\cat.duckdb",
		"SuppressLogos=0",
		"EnableWebCharacterSearch=0",
		"AutoFetchNicoComments=0",
		"AutoCaptureIntervalMs=10",
		"AutoCaptureDuplicateThreshold=99.5",
		"AutoCaptureSceneThreshold=0.1",
		"CaptureDelayMs=9999",
		"NicoCommentsDir=..\\CustomNico",
		"NicoJKLogDir=..\\CustomJK",
		"SubtitlesDir=..\\CustomSub",
		"SubtitleFontName=Meiryo UI",
		"SubtitleFontSize=999",
		"SubtitleFontColor=#FFCC00",
		"SubtitleBgOpacity=-0.5",
		"CKeyCaptureMode=invalid_ckey_mode",
		"InstantCaptureMode=invalid_instant_mode",
	}, "\r\n")
	if err := os.WriteFile(iniFile, []byte(rawIni), 0644); err != nil {
		t.Fatalf("write ini: %v", err)
	}
	clamped := LoadIniConfig(baseDir, iniFile)
	if clamped.RingBufferMB != 64 {
		t.Errorf("RingBufferMB clamp min: got %d, want 64", clamped.RingBufferMB)
	}
	if clamped.MaxRewindMinutes != 30 {
		t.Errorf("MaxRewindMinutes clamp max: got %d, want 30", clamped.MaxRewindMinutes)
	}
	if clamped.DefaultDumpSeconds != 5 {
		t.Errorf("DefaultDumpSeconds clamp min: got %d, want 5", clamped.DefaultDumpSeconds)
	}
	if clamped.QuickClipSeconds != 1800 {
		t.Errorf("QuickClipSeconds clamp max: got %d, want 1800", clamped.QuickClipSeconds)
	}
	if clamped.LocalAIMode != "llama_server" {
		t.Errorf("invalid LocalAIMode fallback: got %q, want llama_server", clamped.LocalAIMode)
	}
	if clamped.LocalAIIdleSec != 30 {
		t.Errorf("LocalAIIdleSec clamp min: got %d, want 30", clamped.LocalAIIdleSec)
	}
	if clamped.FolderStructure != "date_program" {
		t.Errorf("FolderStructure: got %q, want date_program", clamped.FolderStructure)
	}
	if clamped.TempDir != filepath.Join(baseDir, "CustomTemp") {
		t.Errorf("relative TempDir: got %q", clamped.TempDir)
	}
	if clamped.CatalogDBPath != filepath.Join(baseDir, "CustomData", "cat.duckdb") {
		t.Errorf("relative CatalogDBPath: got %q", clamped.CatalogDBPath)
	}
	if clamped.SuppressLogos || clamped.EnableWebCharacterSearch || clamped.AutoFetchNicoComments {
		t.Errorf("new bools should be 0/false: %+v", clamped)
	}
	if clamped.SubtitleFontName != "Meiryo UI" || clamped.SubtitleFontSize != 140 || clamped.SubtitleFontColor != "#FFCC00" || clamped.SubtitleBgOpacity != 0 || clamped.CKeyCaptureMode != "nico_arib" || clamped.InstantCaptureMode != "single" {
		t.Errorf("subtitle clamp/parse mismatch: %+v", clamped)
	}
	if clamped.AutoCaptureIntervalMs != 500 || clamped.AutoCaptureDuplicateThresh != 50.0 || clamped.AutoCaptureSceneThresh != 1.0 || clamped.CaptureDelayMs != 3000 {
		t.Errorf("capture clamp mismatch: %+v", clamped)
	}
	if clamped.NicoCommentsDir != filepath.Join(baseDir, "CustomNico") || clamped.SubtitlesDir != filepath.Join(baseDir, "CustomSub") {
		t.Errorf("relative nico/subtitle dirs mismatch: %+v", clamped)
	}

	// Save round-trip updates [Settings] values including newly persisted capture thresholds & delay
	clamped.RingBufferMB = 8192
	clamped.LocalAIMode = "openai_api"
	clamped.LocalAIEndpoint = "http://127.0.0.1:8080"
	clamped.IncludeSceneInFilename = true
	clamped.AutoCaptureIntervalMs = 1500
	clamped.AutoCaptureDuplicateThresh = 4.25
	clamped.AutoCaptureSceneThresh = 15.5
	clamped.CaptureDelayMs = 250
	clamped.CKeyCaptureMode = "nico"
	clamped.InstantCaptureMode = "with_sub_nico"
	if err := SaveIniConfig(baseDir, iniFile, clamped); err != nil {
		t.Fatalf("SaveIniConfig: %v", err)
	}
	reloaded := LoadIniConfig(baseDir, iniFile)
	if reloaded.RingBufferMB != 8192 || reloaded.LocalAIMode != "openai_api" || reloaded.LocalAIEndpoint != "http://127.0.0.1:8080" || !reloaded.IncludeSceneInFilename ||
		reloaded.AutoCaptureIntervalMs != 1500 || reloaded.AutoCaptureDuplicateThresh != 4.25 || reloaded.AutoCaptureSceneThresh != 15.5 || reloaded.CaptureDelayMs != 250 ||
		reloaded.CKeyCaptureMode != "nico" || reloaded.InstantCaptureMode != "with_sub_nico" {
		t.Fatalf("round-trip mismatch: %+v", reloaded)
	}

	// ResolveCKeyCaptureMode cases
	for _, tc := range []struct {
		in       string
		wantSub  bool
		wantNico bool
		wantNorm string
	}{
		{"arib", true, false, "arib"},
		{"nico", false, true, "nico"},
		{"NICO", false, true, "nico"},
		{"nico_arib", true, true, "nico_arib"},
		{"", true, true, "nico_arib"},
		{"unknown", true, true, "nico_arib"},
	} {
		gotSub, gotNico, gotNorm := ResolveCKeyCaptureMode(tc.in)
		if gotSub != tc.wantSub || gotNico != tc.wantNico || gotNorm != tc.wantNorm {
			t.Errorf("ResolveCKeyCaptureMode(%q) = (%v,%v,%q), want (%v,%v,%q)", tc.in, gotSub, gotNico, gotNorm, tc.wantSub, tc.wantNico, tc.wantNorm)
		}
	}

	// NormalizeInstantCaptureMode cases
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"single", "single"},
		{"with_sub", "with_sub"},
		{"WITH_SUB_NICO", "with_sub_nico"},
		{"", "single"},
		{"invalid", "single"},
	} {
		if got := NormalizeInstantCaptureMode(tc.in); got != tc.want {
			t.Errorf("NormalizeInstantCaptureMode(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestProgramAndEpisodeNormalization(t *testing.T) {
	if got := SanitizeFilename(`a/b\c:d*e?f"g<h>i|j`); strings.ContainsAny(got, `/\:*?"<>|`) {
		t.Fatalf("SanitizeFilename left illegal char: %q", got)
	}

	prog, ep := ParseProgramAndEpisode("サンプルドラマ #01「はじまり」[字][新]", "サンプル放送")
	if prog != "サンプルドラマ" {
		t.Errorf("program mismatch: got %q, want サンプルドラマ", prog)
	}
	if !strings.Contains(ep, "第01話") || !strings.Contains(ep, "はじまり") {
		t.Errorf("episode mismatch: got %q", ep)
	}

	// Half-width vs full-width ASCII & punctuation canonical key parity
	if CanonicalProgramKey("サンプルドラマ：２！") != CanonicalProgramKey("サンプルドラマ 2") {
		t.Errorf("CanonicalProgramKey mismatch between fullwidth ASCII and halfwidth ASCII")
	}
	if CanonicalEpisodeKey("第1話 テスト") != CanonicalEpisodeKey("第01話_テスト別") {
		t.Errorf("CanonicalEpisodeKey mismatch: %q vs %q", CanonicalEpisodeKey("第1話 テスト"), CanonicalEpisodeKey("第01話_テスト別"))
	}
}

func TestResolveOutputPathParts_AllModesAndSecurity(t *testing.T) {
	baseDir := t.TempDir()
	outRoot := filepath.Join(baseDir, "Output", "Capture")
	cfg := defaultConfig(baseDir)
	fixedNow := time.Date(2026, 12, 2, 13, 45, 9, 123000000, time.Local)

	cases := []struct {
		mode     string
		wantSub  string
		wantStem string
		subTmpl  string
		fileTmpl string
	}{
		{mode: "program_episode", wantSub: filepath.Join("サンプルドラマ", "第01話_はじまり"), wantStem: "20261202_134509_123"},
		{mode: "program", wantSub: "サンプルドラマ", wantStem: "20261202_134509_123_第01話_はじまり"},
		{mode: "date_program", wantSub: filepath.Join("2026-12-02", "サンプルドラマ"), wantStem: "20261202_134509_123_第01話_はじまり"},
		{mode: "flat", wantSub: "", wantStem: "20261202_134509_123"},
		{
			mode:     "custom",
			subTmpl:  `../../escape/{year}-{month}-{day}/{program}/{channel}`,
			fileTmpl: `{date}_{date_dash}_{time}_{ms}_{episode}_{scene}_{tag}_{event}`,
			wantSub:  filepath.Join("escape", "2026-12-02", "サンプルドラマ", "サンプルCH"),
			wantStem: "20261202_2026-12-02_134509_123_第01話_はじまり_通常カット_clip_サンプルドラマ",
		},
	}

	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			var subPtr, fnPtr *string
			if tc.subTmpl != "" {
				s := tc.subTmpl
				subPtr = &s
			}
			if tc.fileTmpl != "" {
				f := tc.fileTmpl
				fnPtr = &f
			}
			dir, stem, _, _ := ResolveOutputPathParts(outRoot, "サンプルCH", "サンプルドラマ #01「はじまり」[字]", "clip", nil, tc.mode, &cfg, subPtr, fnPtr, "通常カット", fixedNow)
			rel, err := filepath.Rel(outRoot, dir)
			if err != nil {
				t.Fatalf("dir %q escaped outRoot %q: %v", dir, outRoot, err)
			}
			if strings.HasPrefix(rel, "..") {
				t.Fatalf("path traversal not blocked: rel=%q", rel)
			}
			if tc.wantSub != "" && rel != tc.wantSub {
				t.Errorf("subdir got %q, want %q", rel, tc.wantSub)
			}
			if !strings.HasPrefix(stem, tc.wantStem[:15]) {
				t.Errorf("stem got %q, want prefix %q", stem, tc.wantStem[:15])
			}
		})
	}

	// BuildOutputPath appends _2 when file already exists
	p1, err := BuildOutputPath(outRoot, "png", "サンプルCH", "サンプルドラマ #01「はじまり」", "", nil, "flat", &cfg, "")
	if err != nil {
		t.Fatalf("BuildOutputPath 1: %v", err)
	}
	if err := os.WriteFile(p1, []byte("x"), 0644); err != nil {
		t.Fatalf("write p1: %v", err)
	}
	p2, err := BuildOutputPath(outRoot, "png", "サンプルCH", "サンプルドラマ #01「はじまり」", "", nil, "flat", &cfg, "")
	if err != nil {
		t.Fatalf("BuildOutputPath 2: %v", err)
	}
	if p1 == p2 {
		t.Errorf("collision suffix missing: both %q", p1)
	}
}

func TestNormalizeAndMergeOutputDirs(t *testing.T) {
	baseDir := t.TempDir()
	capDir := filepath.Join(baseDir, "Output", "Capture")
	d1 := filepath.Join(capDir, "サンプルドラマ 2")
	d2 := filepath.Join(capDir, "サンプルドラマ２")
	if err := os.MkdirAll(d1, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(d2, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d1, "a.png"), []byte("a"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d2, "b.png"), []byte("b"), 0644); err != nil {
		t.Fatal(err)
	}

	res := NormalizeAndMergeOutputDirs(capDir, nil)
	moved, _ := res["movedFiles"].(int)
	merged, _ := res["mergedDirs"].([]string)
	if moved < 1 || len(merged) < 1 {
		t.Fatalf("expected merged dir & moved file, got %+v", res)
	}

	// Both files must still exist under capDir
	var found int
	_ = filepath.Walk(capDir, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(path, ".png") {
			found++
		}
		return nil
	})
	if found != 2 {
		t.Errorf("expected 2 png files preserved after merge, got %d", found)
	}
}

func TestExtractLeadingEpisodeToken_AndTSFallback(t *testing.T) {
	longTitle := "テスト長いタイトルの物語が異世界で新しい旅路を目指すシリーズ作品タイトル例"
	if _, ep := ParseProgramAndEpisode(longTitle, "テストCH"); ep != "" {
		t.Fatalf("expected empty episode before merge, got %q", ep)
	}

	cases := []struct {
		name      string
		eventText string
		wantEp    string
	}{
		{name: "hash_bullet_stray_quote", eventText: "#10・テストのサブタイトル見出し」\nあらすじ本文", wantEp: "第10話"},
		{name: "fullwidth_hash_quoted", eventText: "＃１０「旅立ちの朝」\n本文", wantEp: "第10話_旅立ちの朝"},
		{name: "dai_quoted", eventText: "第04話『決戦の夜』", wantEp: "第04話_決戦の夜"},
		{name: "ep_dot", eventText: "EP.12 新しい世界へ", wantEp: "第12話"},
		{name: "range_hash", eventText: "#10-11「前後編」", wantEp: "第10-11話_前後編"},
		{name: "mid_sentence_hash_ignored", eventText: "あらすじ: 第2回大会 #10 ではない説明文", wantEp: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			merged := MergeEventNameWithEpisodeText(longTitle, tc.eventText)
			_, ep := ParseProgramAndEpisode(merged, "テストCH")
			if ep != tc.wantEp {
				t.Errorf("merged=%q => ep=%q, want %q", merged, ep, tc.wantEp)
			}
		})
	}

	already := MergeEventNameWithEpisodeText("サンプルアニメ #05", "#10「別話」")
	if already != "サンプルアニメ #05" {
		t.Errorf("existing episode must not be overwritten, got %q", already)
	}

	// Build a minimal 188-byte TS packet containing EIT table 0x4E (service 0x5C38)
	// with short_event_descriptor (0x4D) whose event_text starts with LS1 (#10) + Kanji tail.
	buildEITPkt := func(evText []byte) []byte {
		desc := append([]byte{0x4D, byte(5 + len(evText)), 'j', 'p', 'n', 0, byte(len(evText))}, evText...)
		// EIT header after length (11 bytes) + 1 event entry (12 bytes) + desc + CRC32 (4 bytes)
		secLen := 11 + 12 + len(desc) + 4
		sec := []byte{
			0x4E,
			byte(0xF0 | ((secLen >> 8) & 0x0F)), byte(secLen & 0xFF),
			0x5C, 0x38, // service_id = 23608
			0xC1, 0x00, 0x00, // flags + section_number(0) + last_section_number(0)
			0x00, 0x01, 0x00, 0x02, 0x00, 0x4E, // tsid(2) + onid(2) + seg_last(1) + last_table_id(1)
			0x00, 0x01, // event_id
			0, 0, 0, 0, 0, // start_time (5)
			0, 0, 0, // duration (3)
			byte((len(desc) >> 8) & 0x0F), byte(len(desc) & 0xFF),
		}
		sec = append(sec, desc...)
		sec = append(sec, 0, 0, 0, 0) // CRC placeholder
		var buf [376]byte
		for p := 0; p < 2; p++ {
			off := p * 188
			buf[off] = 0x47
			buf[off+1] = 0x40
			buf[off+2] = 0x12 // PID 0x0012
			buf[off+3] = 0x10
		}
		buf[4] = 0x00 // pointer_field = 0
		copy(buf[5:188], sec)
		return buf[:]
	}

	evText := []byte{0x0E, '#', '1', '0', 0x0F, 0x21, 0x26, 0x42, 0x68}
	tsPkt := buildEITPkt(evText)
	if got := ExtractLeadingEpisodeFromTSBytes(tsPkt, 23608); got != "#10" {
		t.Errorf("ExtractLeadingEpisodeFromTSBytes match got %q, want #10", got)
	}
	if got := ExtractLeadingEpisodeFromTSBytes(tsPkt, 99999); got != "" {
		t.Errorf("ExtractLeadingEpisodeFromTSBytes wrong service got %q, want empty", got)
	}

	// Full-width JIS X 0208 "第１０話" in event_text without LS1 shift
	daiText := []byte{0x42, 0x68, 0x23, 0x31, 0x23, 0x30, 0x4F, 0x43}
	if got := ExtractLeadingEpisodeFromTSBytes(buildEITPkt(daiText), 23608); got != "第10話" {
		t.Errorf("ExtractLeadingEpisodeFromTSBytes JIS got %q, want 第10話", got)
	}
}

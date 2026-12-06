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
	if !def.SuppressLogos || !def.EnableWebCharacterSearch || !def.AutoFetchNicoComments || def.SubtitleFontSize != 64 || def.SubtitleBgOpacity != 0.68 {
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
	if clamped.SubtitleFontName != "Meiryo UI" || clamped.SubtitleFontSize != 140 || clamped.SubtitleFontColor != "#FFCC00" || clamped.SubtitleBgOpacity != 0 {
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
	if err := SaveIniConfig(baseDir, iniFile, clamped); err != nil {
		t.Fatalf("SaveIniConfig: %v", err)
	}
	reloaded := LoadIniConfig(baseDir, iniFile)
	if reloaded.RingBufferMB != 8192 || reloaded.LocalAIMode != "openai_api" || reloaded.LocalAIEndpoint != "http://127.0.0.1:8080" || !reloaded.IncludeSceneInFilename ||
		reloaded.AutoCaptureIntervalMs != 1500 || reloaded.AutoCaptureDuplicateThresh != 4.25 || reloaded.AutoCaptureSceneThresh != 15.5 || reloaded.CaptureDelayMs != 250 {
		t.Fatalf("round-trip mismatch: %+v", reloaded)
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

package main

import (
	"image"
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
	if !def.SuppressLogos || def.Upscale4K || def.UpscaleScale != "4k" || def.UpscaleMethod != "lanczos" || def.AutoCaptureUpscale || def.StitchUpscale || !def.EnableWebCharacterSearch || !def.AutoFetchNicoComments || def.SubtitleFontSize != 64 || def.SubtitleBgOpacity != 0.68 || def.InstantCaptureMode != "single" || def.StillFormat != "png" || def.StillDeint != "bwdif" {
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
		"InstantCaptureMode=invalid_instant_mode",
		"StillFormat=jpg_q98",
		"StillDeint=ivtc24",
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
	if clamped.SubtitleFontName != "Meiryo UI" || clamped.SubtitleFontSize != 140 || clamped.SubtitleFontColor != "#FFCC00" || clamped.SubtitleBgOpacity != 0 || clamped.InstantCaptureMode != "single" || clamped.StillFormat != "jpg_q98" || clamped.StillDeint != "ivtc24" {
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
	clamped.InstantCaptureMode = "with_sub_nico"
	clamped.Upscale4K = true
	clamped.UpscaleScale = "x2"
	clamped.UpscaleMethod = "realesrgan-x4plus-anime"
	clamped.AutoCaptureUpscale = true
	clamped.StitchUpscale = true
	clamped.StillFormat = "webp_q95"
	clamped.StillDeint = "bwdif60"
	clamped.AutoCapturePreset = "inherit"
	if err := SaveIniConfig(baseDir, iniFile, clamped); err != nil {
		t.Fatalf("SaveIniConfig: %v", err)
	}
	reloaded := LoadIniConfig(baseDir, iniFile)
	if reloaded.RingBufferMB != 8192 || reloaded.LocalAIMode != "openai_api" || reloaded.LocalAIEndpoint != "http://127.0.0.1:8080" || !reloaded.IncludeSceneInFilename ||
		reloaded.AutoCaptureIntervalMs != 1500 || reloaded.AutoCaptureDuplicateThresh != 4.25 || reloaded.AutoCaptureSceneThresh != 15.5 || reloaded.CaptureDelayMs != 250 ||
		reloaded.InstantCaptureMode != "with_sub_nico" ||
		reloaded.StillFormat != "webp_q95" || reloaded.StillDeint != "bwdif60" || reloaded.AutoCapturePreset != "inherit" ||
		!reloaded.Upscale4K || reloaded.UpscaleScale != "2x" || reloaded.UpscaleMethod != "realesrgan_x4plus_anime" || !reloaded.AutoCaptureUpscale || !reloaded.StitchUpscale {
		t.Fatalf("round-trip mismatch: %+v", reloaded)
	}

	// Upscale scale/method normalization aliases
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"1.5", "1.5x"},
		{"x2", "2x"},
		{"3X", "3x"},
		{"4", "4x"},
		{"2160p", "4k"},
		{"unknown", "4k"},
	} {
		if got := NormalizeUpscaleScale(tc.in); got != tc.want {
			t.Errorf("NormalizeUpscaleScale(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"spline", "spline"},
		{"BICUBIC", "bicubic"},
		{"esrgan_anime", "realesrgan_anime"},
		{"anime_ai", "realesrgan_anime"},
		{"realesrgan-x4plus-anime", "realesrgan_x4plus_anime"},
		{"x4plus_anime", "realesrgan_x4plus_anime"},
		{"live_ai", "realesrgan_x4plus"},
		{"realesrgan_general", "realesrgan_x4plus"},
		{"bogus", "lanczos"},
	} {
		if got := NormalizeUpscaleMethod(tc.in); got != tc.want {
			t.Errorf("NormalizeUpscaleMethod(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if !IsRealESRGANUpscaleMethod("realesrgan_anime") || !IsRealESRGANUpscaleMethod("realesrgan_x4plus_anime") || !IsRealESRGANUpscaleMethod("realesrgan_x4plus") || IsRealESRGANUpscaleMethod("lanczos") || IsRealESRGANUpscaleMethod("spline") || IsRealESRGANUpscaleMethod("bicubic") {
		t.Errorf("IsRealESRGANUpscaleMethod returned unexpected result")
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

	// EPG noise stripping (100% fictional titles)
	normCases := []struct {
		name string
		in   string
		want string
	}{
		{name: "trailing_bracket_cast", in: "架空ドラマX【俳優A×脚本Bの政治風刺！サンプル】", want: "架空ドラマX"},
		{name: "unclosed_bracket_headline", in: "NNM【暗号資産価格が急落した背景", want: "NNM"},
		{name: "inline_bracket_news_headline", in: "sample news【新情報】駅で“緊急会見”担当者「検討を続ける」", want: "sample news"},
		{name: "leading_bracket_preserved", in: "【架空タイトル】", want: "【架空タイトル】"},
		{name: "leading_bracket_plus_trailing", in: "【架空タイトル】 サブ【出演者紹介】", want: "【架空タイトル】 サブ"},
		{name: "particle_continuation_preserved", in: "記念番組30周年【架空バラエティ！】が土曜の夜に帰ってくる", want: "記念番組30周年【架空バラエティ！】が土曜の夜に帰ってくる"},
		{name: "genre_quote_and_star", in: "ドラマ「架空食堂 season4」 ★", want: "架空食堂 season4"},
		{name: "genre_leading_prefix", in: "TVアニメ 星降る町の物語", want: "星降る町の物語"},
		{name: "angle_slot_prefix", in: "〈アニメ枠〉 星降る町の物語", want: "星降る町の物語"},
		{name: "angle_slot_suffix", in: "星降る町の物語 ＜再放送枠＞", want: "星降る町の物語"},
		{name: "broadcast_slot_prefix", in: "火アニバル 超架空ヒーロー", want: "超架空ヒーロー"},
		{name: "broadcast_slot_suffix", in: "灯台守の記録 FRIDAY ANIME NIGHT", want: "灯台守の記録"},
		{name: "edition_bracket_suffix", in: "架空学園の日常！ 【規制解除版】", want: "架空学園の日常！"},
		{name: "edition_bare_suffix", in: "架空学園の日常！ 規制解除版", want: "架空学園の日常！"},
		{name: "tokuban_suffix", in: "架空学園の日常！特番", want: "架空学園の日常！"},
		{name: "tokuban_short_kept", in: "特番", want: "特番"},
		{name: "space_headline_with_question", in: "NNM 国際会議が開幕 各国の思惑と成果は？", want: "NNM"},
		{name: "space_headline_with_exclaim", in: "架空ステーション 災害時代にどう備える!_ 各地の現場から報告", want: "架空ステーション"},
		{name: "multiword_anime_preserved", in: "架空テニス部 U-99 SAMPLE CUP 決勝メンバー決定戦", want: "架空テニス部 U-99 SAMPLE CUP 決勝メンバー決定戦"},
		{name: "space_subtitle_preserved", in: "架空ロボ戦記 湖畔の術師", want: "架空ロボ戦記 湖畔の術師"},
		{name: "inner_star_preserved", in: "マジカル★サンプル", want: "マジカル★サンプル"},
		{name: "single_clause_exclaim_preserved", in: "合唱部！ そら∞うた", want: "合唱部！ そら∞うた"},
	}
	for _, tc := range normCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeProgramName(tc.in); got != tc.want {
				t.Errorf("NormalizeProgramName(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	// Comma differences unify under CanonicalProgramKey
	k1 := CanonicalProgramKey("冒険者になってしまったので、静かな村で暮らすためにゆっくり旅をして")
	k2 := CanonicalProgramKey("冒険者になってしまったので静かな村で暮らすためにゆっくり旅をして")
	if k1 != k2 {
		t.Errorf("CanonicalProgramKey comma mismatch: %q vs %q", k1, k2)
	}

	// Distinct seasons must not match as truncation or headline extension
	if isLongTitleTruncationMatch(CanonicalProgramKey("探偵ロボットの長い事件簿記録シリーズ"), CanonicalProgramKey("探偵ロボットの長い事件簿記録シリーズSeason2")) {
		t.Errorf("Season2 must not merge as long-title truncation")
	}
	if isExistingHeadlineExtension("架空カフェの物語", "架空カフェの物語 Season2 特別放送開始") {
		t.Errorf("Season2 must not merge as headline extension")
	}

	// rePat4 must not treat parenthesized numbers inside unclosed 【...】 as episode numbers
	progUnclosed, epUnclosed := ParseProgramAndEpisode("NNM【特集(1)経済の見通し", "サンプルCH")
	if progUnclosed != "NNM" || epUnclosed != "" {
		t.Errorf("unclosed bracket with (1): got prog=%q ep=%q, want prog=NNM ep=''", progUnclosed, epUnclosed)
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

func TestNormalizeAndMergeOutputDirs_EPGVariantsAndTruncation(t *testing.T) {
	baseDir := t.TempDir()
	capDir := filepath.Join(baseDir, "Output", "Capture")
	skipDir := filepath.Join(capDir, "GIF")
	dotDir := filepath.Join(capDir, ".tmp.sync")
	shortTrunc := "冒険者になってしまったので、静かな村で暮らすためにゆっくり旅をして"
	fullTitle := "冒険者になってしまったので静かな村で暮らすためにゆっくり旅をして自由に過ごしたい"

	mkFile := func(rel string) {
		p := filepath.Join(capDir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	// Dot-dir & skipAbs dir must remain untouched
	mkFile(filepath.Join(".tmp.sync", "keep.tmp"))
	mkFile(filepath.Join("GIF", "架空学園の日常！特番", "g.gif"))
	// News show split across base, headline, and unclosed bracket
	mkFile(filepath.Join("NNM", "n1.png"))
	mkFile(filepath.Join("NNM 国際会議が開幕 各国の思惑と成果は？", "n2.png"))
	mkFile(filepath.Join("NNM【暗号資産価格が急落した背景", "n3.png"))
	// Broadcast slot prefix & suffix
	mkFile(filepath.Join("超架空ヒーロー", "h1.png"))
	mkFile(filepath.Join("火アニバル 超架空ヒーロー", "h2.png"))
	mkFile(filepath.Join("灯台守の記録", "y1.png"))
	mkFile(filepath.Join("灯台守の記録 FRIDAY ANIME NIGHT", "y2.png"))
	// Edition & tokuban variants
	mkFile(filepath.Join("架空学園の日常！", "s1.png"))
	mkFile(filepath.Join("架空学園の日常！ 【規制解除版】", "s2.png"))
	mkFile(filepath.Join("架空学園の日常！特番", "s3.png"))
	// Long-title truncation + comma diff + episode merge (第11話 + 第11話_襲撃 -> 第11話_襲撃)
	mkFile(filepath.Join(shortTrunc, "第09話", "t1.png"))
	mkFile(filepath.Join(shortTrunc, "第11話", "t2.png"))
	mkFile(filepath.Join(fullTitle, "第11話_襲撃", "t3.png"))
	// Distinct season must NOT merge
	mkFile(filepath.Join("探偵ロボットの長い事件簿記録シリーズ", "r1.png"))
	mkFile(filepath.Join("探偵ロボットの長い事件簿記録シリーズSeason2", "r2.png"))
	// Existing headline extension (base + space + >=10-rune multi-clause headline without punct)
	mkFile(filepath.Join("架空ショー", "e1.png"))
	mkFile(filepath.Join("架空ショー 特別企画 今日の注目トピックまとめ", "e2.png"))

	// Check matchExistingProgramDir before merge
	if got := matchExistingProgramDir(capDir, fullTitle); got != fullTitle {
		t.Errorf("matchExistingProgramDir exact long title got %q", got)
	}
	if got := matchExistingProgramDir(capDir, "探偵ロボットの長い事件簿記録シリーズSeason2"); got != "探偵ロボットの長い事件簿記録シリーズSeason2" {
		t.Errorf("matchExistingProgramDir season2 got %q", got)
	}
	if got := matchExistingProgramDir(capDir, "架空ショー 特別企画 別の長いサブ見出しテスト"); got != "架空ショー" {
		t.Errorf("matchExistingProgramDir headline extension got %q, want 架空ショー", got)
	}
	if got := matchExistingProgramDir(capDir, ".tmp.sync"); got != ".tmp.sync" {
		t.Errorf("matchExistingProgramDir dot dir got %q", got)
	}

	skipAbs := map[string]bool{strings.ToLower(skipDir): true}
	_ = NormalizeAndMergeOutputDirs(capDir, skipAbs)

	// Verify dot-dir and GIF untouched
	if _, err := os.Stat(filepath.Join(dotDir, "keep.tmp")); err != nil {
		t.Errorf("dot-dir should remain untouched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(skipDir, "架空学園の日常！特番", "g.gif")); err != nil {
		t.Errorf("skipAbs GIF subdir should remain untouched: %v", err)
	}

	// Verify expected top-level program dirs
	entries, err := os.ReadDir(capDir)
	if err != nil {
		t.Fatal(err)
	}
	gotDirs := make(map[string]bool)
	for _, ent := range entries {
		if ent.IsDir() {
			gotDirs[ent.Name()] = true
		}
	}
	wantDirs := []string{
		".tmp.sync",
		"GIF",
		"NNM",
		"超架空ヒーロー",
		"灯台守の記録",
		"架空学園の日常！",
		fullTitle,
		"探偵ロボットの長い事件簿記録シリーズ",
		"探偵ロボットの長い事件簿記録シリーズSeason2",
		"架空ショー",
	}
	if len(gotDirs) != len(wantDirs) {
		t.Fatalf("top-level dirs mismatch: got %v, want %v", gotDirs, wantDirs)
	}
	for _, w := range wantDirs {
		if !gotDirs[w] {
			t.Errorf("missing expected dir %q in %v", w, gotDirs)
		}
	}

	// Verify episode merge inside fullTitle
	if _, err := os.Stat(filepath.Join(capDir, fullTitle, "第11話_襲撃", "t2.png")); err != nil {
		t.Errorf("expected 第11話 merged into 第11話_襲撃: %v", err)
	}

	// Verify total file count preserved (19 files total)
	totalFiles := 0
	_ = filepath.Walk(capDir, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			totalFiles++
		}
		return nil
	})
	if totalFiles != 19 {
		t.Errorf("expected 19 files preserved, got %d", totalFiles)
	}
}

func TestSafeMoveTree_RemovesReadOnlyEmptyDir(t *testing.T) {
	baseDir := t.TempDir()
	src := filepath.Join(baseDir, "src")
	dst := filepath.Join(baseDir, "dst")
	sub := filepath.Join(src, "第01話")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "a.png"), []byte("a"), 0644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(sub, 0555)
	_ = os.Chmod(src, 0555)
	t.Cleanup(func() {
		_ = os.Chmod(sub, 0755)
		_ = os.Chmod(src, 0755)
	})

	moved := safeMoveTree(src, dst)
	if moved != 1 {
		t.Fatalf("safeMoveTree moved=%d, want 1", moved)
	}
	if _, err := os.Stat(filepath.Join(dst, "第01話", "a.png")); err != nil {
		t.Fatalf("moved file missing: %v", err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Errorf("expected empty read-only src dir removed, stat err=%v", err)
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

func TestResolveStudioDataDirAndCustomPaths(t *testing.T) {
	origLog := logPath
	castCacheMu.Lock()
	origCastDir := castCacheDir
	castCacheMu.Unlock()
	t.Cleanup(func() {
		logMu.Lock()
		logPath = origLog
		logMu.Unlock()
		castCacheMu.Lock()
		castCacheDir = origCastDir
		castCacheMu.Unlock()
	})

	fakeBase := filepath.Join(t.TempDir(), "appbase")
	customData := filepath.Join(t.TempDir(), "extdata")
	customTemp := filepath.Join(t.TempDir(), "exttemp")

	// Empty CatalogDBPath falls back to <baseDir>/Data
	if got := resolveStudioDataDir(fakeBase, StudioConfig{}); got != filepath.Join(fakeBase, "Data") {
		t.Fatalf("empty CatalogDBPath -> %q, want %q", got, filepath.Join(fakeBase, "Data"))
	}
	// Custom CatalogDBPath derives its parent directory
	customDB := filepath.Join(customData, "catalog.duckdb")
	if got := resolveStudioDataDir(fakeBase, StudioConfig{CatalogDBPath: customDB}); got != filepath.Clean(customData) {
		t.Fatalf("custom CatalogDBPath -> %q, want %q", got, filepath.Clean(customData))
	}

	// Custom data/temp helpers write exclusively under customData / customTemp, never fakeBase
	SetCastCacheDataDir(customData)
	castCacheMu.Lock()
	gotCastDir := castCacheDir
	castCacheMu.Unlock()
	if gotCastDir != filepath.Join(customData, "cast_cache") {
		t.Fatalf("castCacheDir = %q, want %q", gotCastDir, filepath.Join(customData, "cast_cache"))
	}

	mask := LogoMask{
		Bounds: image.Rect(1700, 20, 1740, 40),
		Alpha:  make([]float32, 40*20),
		GradX:  make([]int8, 40*20),
		GradY:  make([]int8, 40*20),
		Source: "temporal",
	}
	mask.Alpha[10*40+20] = 1.0
	mask.GradX[10*40+20] = 24
	mask.GradY[10*40+20] = -12
	reg := LogoMaskToRegion(mask)
	SaveLogoProfileToDir(customData, "SAMPLE CH X", 1920, 1080, []LogoRegion{reg})
	if _, err := os.Stat(filepath.Join(customData, "logo_profiles.json")); err != nil {
		t.Fatalf("expected logo_profiles.json in customData: %v", err)
	}
	logoProfileMu.Lock()
	delete(logoProfiles, logoProfileKey("SAMPLE CH X", 1920, 1080))
	logoProfileMu.Unlock()
	LoadLogoProfilesFromDir(customData)
	if regs, ok := GetCachedLogoRegions("SAMPLE CH X", 1920, 1080); !ok || len(regs) == 0 {
		t.Fatalf("LoadLogoProfilesFromDir failed to load saved profile: ok=%v len=%d", ok, len(regs))
	}

	customLog := filepath.Join(customTemp, "TVTClipStudio_server.log")
	setLogPath(customLog)
	logMsg("custom temp path test")
	if _, err := os.Stat(customLog); err != nil {
		t.Fatalf("expected server log in customTemp: %v", err)
	}

	if _, err := os.Stat(filepath.Join(fakeBase, "Data")); !os.IsNotExist(err) {
		t.Fatalf("unexpected Data dir created under fakeBase")
	}
	if _, err := os.Stat(filepath.Join(fakeBase, "Temp")); !os.IsNotExist(err) {
		t.Fatalf("unexpected Temp dir created under fakeBase")
	}
}

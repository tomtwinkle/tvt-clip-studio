package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

type StudioConfig struct {
	ServerPort                 int     `json:"serverPort"`
	RingBufferMB               int     `json:"ringBufferMB"`
	MaxRewindMinutes           int     `json:"maxRewindMinutes"`
	DefaultDumpSeconds         int     `json:"defaultDumpSeconds"`
	QuickClipSeconds           int     `json:"quickClipSeconds"`
	StillOutputDir             string  `json:"stillOutputDir"`
	GifOutputDir               string  `json:"gifOutputDir"`
	ClipOutputDir              string  `json:"clipOutputDir"`
	StillCopyClipboard         bool    `json:"stillCopyClipboard"`
	TempDir                    string  `json:"tempDir"`
	CapturePreset              string  `json:"capturePreset"`
	AutoCapturePreset          string  `json:"autoCapturePreset"`
	StillFormat                string  `json:"stillFormat"`
	StillDeint                 string  `json:"stillDeint"`
	AutoCaptureIntervalMs      int     `json:"autoCaptureIntervalMs"`
	AutoCaptureMode            string  `json:"autoCaptureMode"`
	AutoCaptureSkipDuplicate   bool    `json:"autoCaptureSkipDuplicate"`
	AutoCaptureSkipBlack       bool    `json:"autoCaptureSkipBlack"`
	AutoCaptureDuplicateThresh float64 `json:"autoCaptureDuplicateThreshold"`
	AutoCaptureSceneThresh     float64 `json:"autoCaptureSceneThreshold"`
	CaptureDelayMs             int     `json:"captureDelayMs"`
	OrganizeByProgram          bool    `json:"organizeByProgram"`
	FolderStructure            string  `json:"folderStructure"`
	CustomSubdirTemplate       string  `json:"customSubdirTemplate"`
	CustomFilenameTemplate     string  `json:"customFilenameTemplate"`
	EmbedSearchMetadata        bool    `json:"embedSearchMetadata"`
	IncludeSceneInFilename     bool    `json:"includeSceneInFilename"`
	AutoLocalAIMetadata        bool    `json:"autoLocalAIMetadata"`
	LocalAIMode                string  `json:"localAIMode"`
	LocalAIEndpoint            string  `json:"localAIEndpoint"`
	LocalAIModel               string  `json:"localAIModel"`
	LocalAIIdleSec             int     `json:"localAIIdleSec"`
	CatalogDBPath              string  `json:"catalogDbPath"`
	SuppressLogos              bool    `json:"suppressLogos"`
	Upscale4K                  bool    `json:"upscale4K"`
	UpscaleScale               string  `json:"upscaleScale"`
	UpscaleMethod              string  `json:"upscaleMethod"`
	AutoCaptureUpscale         bool    `json:"autoCaptureUpscale"`
	StitchUpscale              bool    `json:"stitchUpscale"`
	EnableWebCharacterSearch   bool    `json:"enableWebCharacterSearch"`
	NicoCommentsDir            string  `json:"nicoCommentsDir"`
	NicoJKLogDir               string  `json:"nicoJKLogDir"`
	AutoFetchNicoComments      bool    `json:"autoFetchNicoComments"`
	SubtitlesDir               string  `json:"subtitlesDir"`
	SubtitleFontName           string  `json:"subtitleFontName"`
	SubtitleFontSize           int     `json:"subtitleFontSize"`
	SubtitleFontColor          string  `json:"subtitleFontColor"`
	SubtitleBgOpacity          float64 `json:"subtitleBgOpacity"`
	InstantCaptureMode         string  `json:"instantCaptureMode"`
}

var validInstantCaptureModes = map[string]bool{
	"single":        true,
	"with_sub":      true,
	"with_sub_nico": true,
}

func NormalizeInstantCaptureMode(mode string) string {
	m := strings.ToLower(strings.TrimSpace(mode))
	if validInstantCaptureModes[m] {
		return m
	}
	return "single"
}

func NormalizeStillFormat(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "webp_lossless":
		return "webp_lossless"
	case "webp_q95":
		return "webp_q95"
	case "jpg_q98", "jpeg_q98", "jpg", "jpeg":
		return "jpg_q98"
	default:
		return "png"
	}
}

func NormalizeStillDeint(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "bwdif30":
		return "bwdif30"
	case "bwdif60":
		return "bwdif60"
	case "ivtc24":
		return "ivtc24"
	case "estdif":
		return "estdif"
	case "estdif60":
		return "estdif60"
	case "none":
		return "none"
	default:
		return "bwdif"
	}
}

func NormalizeUpscaleScale(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1.5", "1.5x", "x1.5":
		return "1.5x"
	case "2", "2x", "x2":
		return "2x"
	case "3", "3x", "x3":
		return "3x"
	case "4", "4x", "x4":
		return "4x"
	default:
		return "4k"
	}
}

func NormalizeUpscaleMethod(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "spline":
		return "spline"
	case "bicubic":
		return "bicubic"
	case "realesrgan_anime", "esrgan_anime", "anime_ai":
		return "realesrgan_anime"
	case "realesrgan_x4plus_anime", "x4plus_anime", "realesrgan-x4plus-anime":
		return "realesrgan_x4plus_anime"
	case "realesrgan_x4plus", "realesrgan_general", "realesrgan", "live_ai":
		return "realesrgan_x4plus"
	default:
		return "lanczos"
	}
}

func IsRealESRGANUpscaleMethod(raw string) bool {
	switch NormalizeUpscaleMethod(raw) {
	case "realesrgan_anime", "realesrgan_x4plus_anime", "realesrgan_x4plus":
		return true
	default:
		return false
	}
}

var validFolderStructures = map[string]bool{
	"program_episode": true,
	"flat":            true,
	"program":         true,
	"date_program":    true,
	"custom":          true,
}

func ResolveEffectiveStructure(cfg *StudioConfig, folderStructure string, organizePtr *bool) string {
	if validFolderStructures[folderStructure] {
		return folderStructure
	}
	if organizePtr != nil {
		if *organizePtr {
			return "program_episode"
		}
		return "flat"
	}
	if cfg != nil {
		fs := strings.TrimSpace(cfg.FolderStructure)
		if validFolderStructures[fs] {
			return fs
		}
		if cfg.OrganizeByProgram {
			return "program_episode"
		}
		return "flat"
	}
	return "program_episode"
}

func defaultConfig(baseDir string) StudioConfig {
	return StudioConfig{
		ServerPort:                 48099,
		RingBufferMB:               6144,
		MaxRewindMinutes:           30,
		DefaultDumpSeconds:         300,
		QuickClipSeconds:           30,
		StillOutputDir:             filepath.Join(baseDir, "Output", "Capture"),
		GifOutputDir:               filepath.Join(baseDir, "Output", "GIF"),
		ClipOutputDir:              filepath.Join(baseDir, "Output", "Clips"),
		StillCopyClipboard:         false,
		TempDir:                    filepath.Join(baseDir, "Temp"),
		CapturePreset:              "anime_ai",
		AutoCapturePreset:          "anime_ai",
		StillFormat:                "png",
		StillDeint:                 "bwdif",
		AutoCaptureIntervalMs:      2000,
		AutoCaptureMode:            "interval",
		AutoCaptureSkipDuplicate:   true,
		AutoCaptureSkipBlack:       true,
		AutoCaptureDuplicateThresh: 3.5,
		AutoCaptureSceneThresh:     12.0,
		CaptureDelayMs:             300,
		OrganizeByProgram:          true,
		FolderStructure:            "program_episode",
		CustomSubdirTemplate:       `{program}\{episode}`,
		CustomFilenameTemplate:     "{date}_{time}_{ms}",
		EmbedSearchMetadata:        true,
		IncludeSceneInFilename:     false,
		AutoLocalAIMetadata:        true,
		LocalAIMode:                "llama_server",
		LocalAIEndpoint:            "",
		LocalAIModel:               "Qwen3VL-4B-Instruct-Q4_K_M.gguf",
		LocalAIIdleSec:             180,
		CatalogDBPath:              filepath.Join(baseDir, "Data", "catalog.duckdb"),
		SuppressLogos:              true,
		Upscale4K:                  false,
		UpscaleScale:               "4k",
		UpscaleMethod:              "lanczos",
		AutoCaptureUpscale:         false,
		StitchUpscale:              false,
		EnableWebCharacterSearch:   true,
		NicoCommentsDir:            filepath.Join(baseDir, "Data", "NicoComments"),
		NicoJKLogDir:               "",
		AutoFetchNicoComments:      true,
		SubtitlesDir:               filepath.Join(baseDir, "Data", "Subtitles"),
		SubtitleFontName:           "Yu Gothic UI",
		SubtitleFontSize:           64,
		SubtitleFontColor:          "#FFFFFF",
		SubtitleBgOpacity:          0.68,
		InstantCaptureMode:         "single",
	}
}

func parseIniBool(v string, def bool) bool {
	s := strings.ToLower(strings.TrimSpace(v))
	if s == "" {
		return def
	}
	return s != "0" && s != "false" && s != "no"
}

func LoadIniConfig(baseDir, iniPath string) StudioConfig {
	cfg := defaultConfig(baseDir)
	raw, err := os.ReadFile(iniPath)
	if err != nil {
		return cfg
	}
	kv := make(map[string]string)
	inSettings := false
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	for sc.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "\xef\xbb\xbf"))
		if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			sec := strings.TrimSpace(line[1 : len(line)-1])
			inSettings = strings.EqualFold(sec, "Settings")
			continue
		}
		if !inSettings {
			continue
		}
		if idx := strings.IndexByte(line, '='); idx > 0 {
			k := strings.TrimSpace(line[:idx])
			v := strings.TrimSpace(line[idx+1:])
			kv[k] = v
		}
	}

	if v, ok := kv["ServerPort"]; ok {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.ServerPort = n
		}
	}
	if v, ok := kv["RingBufferMB"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.RingBufferMB = max(64, min(8192, n))
		}
	}
	if v, ok := kv["MaxRewindMinutes"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.MaxRewindMinutes = max(1, min(30, n))
		}
	}
	if v, ok := kv["DefaultDumpSeconds"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.DefaultDumpSeconds = max(5, min(1800, n))
		}
	}
	if v, ok := kv["QuickClipSeconds"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.QuickClipSeconds = max(3, min(1800, n))
		}
	}
	if v := kv["StillOutputDir"]; v != "" {
		cfg.StillOutputDir = v
	}
	if v := kv["GifOutputDir"]; v != "" {
		cfg.GifOutputDir = v
	}
	if v := kv["ClipOutputDir"]; v != "" {
		cfg.ClipOutputDir = v
	}
	if v, ok := kv["StillCopyClipboard"]; ok {
		cfg.StillCopyClipboard = parseIniBool(v, cfg.StillCopyClipboard)
	}
	if v := kv["CapturePreset"]; v != "" {
		cfg.CapturePreset = v
	}
	if v := kv["AutoCapturePreset"]; v != "" {
		cfg.AutoCapturePreset = v
	}
	if v, ok := kv["StillFormat"]; ok {
		cfg.StillFormat = NormalizeStillFormat(v)
	}
	if v, ok := kv["StillDeint"]; ok {
		cfg.StillDeint = NormalizeStillDeint(v)
	}
	if v, ok := kv["AutoCaptureIntervalMs"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.AutoCaptureIntervalMs = max(500, min(60000, n))
		}
	}
	if v := kv["AutoCaptureMode"]; v != "" {
		cfg.AutoCaptureMode = v
	}
	if v, ok := kv["AutoCaptureSkipDuplicate"]; ok {
		cfg.AutoCaptureSkipDuplicate = parseIniBool(v, cfg.AutoCaptureSkipDuplicate)
	}
	if v, ok := kv["AutoCaptureSkipBlack"]; ok {
		cfg.AutoCaptureSkipBlack = parseIniBool(v, cfg.AutoCaptureSkipBlack)
	}
	if v, ok := kv["AutoCaptureDuplicateThreshold"]; ok {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			cfg.AutoCaptureDuplicateThresh = max(0.1, min(50.0, f))
		}
	}
	if v, ok := kv["AutoCaptureSceneThreshold"]; ok {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			cfg.AutoCaptureSceneThresh = max(1.0, min(80.0, f))
		}
	}
	if v, ok := kv["CaptureDelayMs"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.CaptureDelayMs = max(50, min(3000, n))
		}
	}
	org := parseIniBool(kv["OrganizeByProgram"], true)
	if fs := kv["FolderStructure"]; validFolderStructures[fs] {
		cfg.FolderStructure = fs
		cfg.OrganizeByProgram = fs != "flat"
	} else {
		if org {
			cfg.FolderStructure = "program_episode"
		} else {
			cfg.FolderStructure = "flat"
		}
		cfg.OrganizeByProgram = org
	}
	if v, ok := kv["CustomSubdirTemplate"]; ok {
		cfg.CustomSubdirTemplate = v
	}
	if v := kv["CustomFilenameTemplate"]; v != "" {
		cfg.CustomFilenameTemplate = v
	}
	if v, ok := kv["EmbedSearchMetadata"]; ok {
		cfg.EmbedSearchMetadata = parseIniBool(v, true)
	}
	if v, ok := kv["IncludeSceneInFilename"]; ok {
		cfg.IncludeSceneInFilename = parseIniBool(v, false)
	}
	if v, ok := kv["AutoLocalAIMetadata"]; ok {
		cfg.AutoLocalAIMetadata = parseIniBool(v, true)
	}
	if v := strings.TrimSpace(kv["LocalAIMode"]); v == "llama_server" || v == "openai_api" || v == "off" {
		cfg.LocalAIMode = v
	}
	if v, ok := kv["LocalAIEndpoint"]; ok {
		cfg.LocalAIEndpoint = strings.TrimSpace(v)
	}
	if v := strings.TrimSpace(kv["LocalAIModel"]); v != "" {
		cfg.LocalAIModel = v
	}
	if v, ok := kv["LocalAIIdleSec"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.LocalAIIdleSec = max(30, min(1800, n))
		}
	}
	rawTemp := kv["TempDir"]
	if rawTemp == "" {
		rawTemp = `..\Temp`
	}
	if filepath.IsAbs(rawTemp) {
		cfg.TempDir = filepath.Clean(rawTemp)
	} else {
		cfg.TempDir = filepath.Clean(filepath.Join(filepath.Dir(iniPath), rawTemp))
	}
	if rawCat := strings.TrimSpace(kv["CatalogDBPath"]); rawCat != "" {
		if filepath.IsAbs(rawCat) {
			cfg.CatalogDBPath = filepath.Clean(rawCat)
		} else {
			cfg.CatalogDBPath = filepath.Clean(filepath.Join(filepath.Dir(iniPath), rawCat))
		}
	}
	if v, ok := kv["SuppressLogos"]; ok {
		cfg.SuppressLogos = parseIniBool(v, true)
	}
	if v, ok := kv["Upscale4K"]; ok {
		cfg.Upscale4K = parseIniBool(v, false)
	}
	if v, ok := kv["UpscaleScale"]; ok {
		cfg.UpscaleScale = NormalizeUpscaleScale(v)
	}
	if v, ok := kv["UpscaleMethod"]; ok {
		cfg.UpscaleMethod = NormalizeUpscaleMethod(v)
	}
	if v, ok := kv["AutoCaptureUpscale"]; ok {
		cfg.AutoCaptureUpscale = parseIniBool(v, false)
	}
	if v, ok := kv["StitchUpscale"]; ok {
		cfg.StitchUpscale = parseIniBool(v, false)
	}
	if v, ok := kv["EnableWebCharacterSearch"]; ok {
		cfg.EnableWebCharacterSearch = parseIniBool(v, true)
	}
	if rawNico := strings.TrimSpace(kv["NicoCommentsDir"]); rawNico != "" {
		if filepath.IsAbs(rawNico) {
			cfg.NicoCommentsDir = filepath.Clean(rawNico)
		} else {
			cfg.NicoCommentsDir = filepath.Clean(filepath.Join(filepath.Dir(iniPath), rawNico))
		}
	}
	if rawJK := strings.TrimSpace(kv["NicoJKLogDir"]); rawJK != "" {
		if filepath.IsAbs(rawJK) {
			cfg.NicoJKLogDir = filepath.Clean(rawJK)
		} else {
			cfg.NicoJKLogDir = filepath.Clean(filepath.Join(filepath.Dir(iniPath), rawJK))
		}
	}
	if v, ok := kv["AutoFetchNicoComments"]; ok {
		cfg.AutoFetchNicoComments = parseIniBool(v, true)
	}
	if rawSub := strings.TrimSpace(kv["SubtitlesDir"]); rawSub != "" {
		if filepath.IsAbs(rawSub) {
			cfg.SubtitlesDir = filepath.Clean(rawSub)
		} else {
			cfg.SubtitlesDir = filepath.Clean(filepath.Join(filepath.Dir(iniPath), rawSub))
		}
	}
	if v := strings.TrimSpace(kv["SubtitleFontName"]); v != "" {
		cfg.SubtitleFontName = v
	}
	if v, ok := kv["SubtitleFontSize"]; ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			cfg.SubtitleFontSize = max(20, min(140, n))
		}
	}
	if v := strings.TrimSpace(kv["SubtitleFontColor"]); v != "" {
		cfg.SubtitleFontColor = v
	}
	if v, ok := kv["SubtitleBgOpacity"]; ok {
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			if f < 0 {
				f = 0
			} else if f > 1 {
				f = 1
			}
			cfg.SubtitleBgOpacity = f
		}
	}
	if m := strings.ToLower(strings.TrimSpace(kv["InstantCaptureMode"])); validInstantCaptureModes[m] {
		cfg.InstantCaptureMode = m
	}
	return cfg
}

func SaveIniConfig(baseDir, iniPath string, cfg StudioConfig) error {
	var lines []string
	if raw, err := os.ReadFile(iniPath); err == nil {
		s := strings.ReplaceAll(string(raw), "\r\n", "\n")
		trimmed := strings.TrimRight(s, "\n")
		if strings.TrimSpace(trimmed) != "" {
			lines = strings.Split(trimmed, "\n")
		}
	}
	if len(lines) == 0 {
		lines = []string{"[Settings]"}
	}
	fs := ResolveEffectiveStructure(&cfg, "", nil)
	defaultTemp := filepath.Clean(filepath.Join(baseDir, "Temp"))
	curTemp := filepath.Clean(cfg.TempDir)
	tempVal := curTemp
	if strings.EqualFold(curTemp, defaultTemp) {
		tempVal = `..\Temp`
	}
	defaultCat := filepath.Clean(filepath.Join(baseDir, "Data", "catalog.duckdb"))
	curCat := filepath.Clean(cfg.CatalogDBPath)
	catVal := curCat
	if curCat == "" || strings.EqualFold(curCat, defaultCat) {
		catVal = `..\Data\catalog.duckdb`
	}
	orgVal := "1"
	if fs == "flat" {
		orgVal = "0"
	}
	bool01 := func(b bool) string {
		if b {
			return "1"
		}
		return "0"
	}
	orderedKeys := []string{
		"RingBufferMB", "MaxRewindMinutes", "DefaultDumpSeconds", "QuickClipSeconds",
		"StillOutputDir", "GifOutputDir", "ClipOutputDir", "TempDir",
		"StillCopyClipboard", "CapturePreset", "AutoCapturePreset", "StillFormat", "StillDeint",
		"AutoCaptureIntervalMs", "AutoCaptureMode",
		"AutoCaptureSkipDuplicate", "AutoCaptureSkipBlack",
		"AutoCaptureDuplicateThreshold", "AutoCaptureSceneThreshold", "CaptureDelayMs",
		"OrganizeByProgram", "FolderStructure",
		"CustomSubdirTemplate", "CustomFilenameTemplate",
		"EmbedSearchMetadata", "IncludeSceneInFilename",
		"AutoLocalAIMetadata", "LocalAIMode", "LocalAIEndpoint", "LocalAIModel", "LocalAIIdleSec",
		"SuppressLogos", "Upscale4K", "UpscaleScale", "UpscaleMethod", "AutoCaptureUpscale", "StitchUpscale", "EnableWebCharacterSearch", "NicoCommentsDir", "NicoJKLogDir", "AutoFetchNicoComments", "SubtitlesDir",
		"SubtitleFontName", "SubtitleFontSize", "SubtitleFontColor", "SubtitleBgOpacity", "InstantCaptureMode",
		"CatalogDBPath",
	}
	updates := map[string]string{
		"RingBufferMB":                  strconv.Itoa(max(64, min(8192, cfg.RingBufferMB))),
		"MaxRewindMinutes":              strconv.Itoa(max(1, min(30, cfg.MaxRewindMinutes))),
		"DefaultDumpSeconds":            strconv.Itoa(max(5, min(1800, cfg.DefaultDumpSeconds))),
		"QuickClipSeconds":              strconv.Itoa(max(3, min(1800, cfg.QuickClipSeconds))),
		"StillOutputDir":                cfg.StillOutputDir,
		"GifOutputDir":                  cfg.GifOutputDir,
		"ClipOutputDir":                 cfg.ClipOutputDir,
		"TempDir":                       tempVal,
		"CatalogDBPath":                 catVal,
		"StillCopyClipboard":            bool01(cfg.StillCopyClipboard),
		"CapturePreset":                 cfg.CapturePreset,
		"AutoCapturePreset":             cfg.AutoCapturePreset,
		"StillFormat":                   NormalizeStillFormat(cfg.StillFormat),
		"StillDeint":                    NormalizeStillDeint(cfg.StillDeint),
		"AutoCaptureIntervalMs":         strconv.Itoa(max(500, min(60000, cfg.AutoCaptureIntervalMs))),
		"AutoCaptureMode":               cfg.AutoCaptureMode,
		"AutoCaptureSkipDuplicate":      bool01(cfg.AutoCaptureSkipDuplicate),
		"AutoCaptureSkipBlack":          bool01(cfg.AutoCaptureSkipBlack),
		"AutoCaptureDuplicateThreshold": fmt.Sprintf("%.2f", max(0.1, min(50.0, cfg.AutoCaptureDuplicateThresh))),
		"AutoCaptureSceneThreshold":     fmt.Sprintf("%.2f", max(1.0, min(80.0, cfg.AutoCaptureSceneThresh))),
		"CaptureDelayMs":                strconv.Itoa(max(50, min(3000, cfg.CaptureDelayMs))),
		"OrganizeByProgram":             orgVal,
		"FolderStructure":               fs,
		"CustomSubdirTemplate":          cfg.CustomSubdirTemplate,
		"CustomFilenameTemplate":        cfg.CustomFilenameTemplate,
		"EmbedSearchMetadata":           bool01(cfg.EmbedSearchMetadata),
		"IncludeSceneInFilename":        bool01(cfg.IncludeSceneInFilename),
		"AutoLocalAIMetadata":           bool01(cfg.AutoLocalAIMetadata),
		"LocalAIMode":                   cfg.LocalAIMode,
		"LocalAIEndpoint":               cfg.LocalAIEndpoint,
		"LocalAIModel":                  cfg.LocalAIModel,
		"LocalAIIdleSec":                strconv.Itoa(max(30, min(1800, cfg.LocalAIIdleSec))),
		"SuppressLogos":                 bool01(cfg.SuppressLogos),
		"Upscale4K":                     bool01(cfg.Upscale4K),
		"UpscaleScale":                  NormalizeUpscaleScale(cfg.UpscaleScale),
		"UpscaleMethod":                 NormalizeUpscaleMethod(cfg.UpscaleMethod),
		"AutoCaptureUpscale":            bool01(cfg.AutoCaptureUpscale),
		"StitchUpscale":                 bool01(cfg.StitchUpscale),
		"EnableWebCharacterSearch":      bool01(cfg.EnableWebCharacterSearch),
		"NicoCommentsDir":               cfg.NicoCommentsDir,
		"NicoJKLogDir":                  cfg.NicoJKLogDir,
		"AutoFetchNicoComments":         bool01(cfg.AutoFetchNicoComments),
		"SubtitlesDir":                  cfg.SubtitlesDir,
		"SubtitleFontName":              cfg.SubtitleFontName,
		"SubtitleFontSize":              strconv.Itoa(max(20, min(140, cfg.SubtitleFontSize))),
		"SubtitleFontColor":             cfg.SubtitleFontColor,
		"SubtitleBgOpacity":             fmt.Sprintf("%.2f", cfg.SubtitleBgOpacity),
		"InstantCaptureMode":            NormalizeInstantCaptureMode(cfg.InstantCaptureMode),
	}

	seen := make(map[string]bool)
	out := make([]string, 0, len(lines)+len(orderedKeys))
	for _, line := range lines {
		st := strings.TrimSpace(line)
		if st != "" && !strings.HasPrefix(st, ";") && !strings.HasPrefix(st, "[") {
			if idx := strings.IndexByte(line, '='); idx > 0 {
				k := strings.TrimSpace(line[:idx])
				if val, ok := updates[k]; ok {
					out = append(out, k+"="+val)
					seen[k] = true
					continue
				}
			}
		}
		out = append(out, line)
	}
	for _, k := range orderedKeys {
		if !seen[k] {
			out = append(out, k+"="+updates[k])
		}
	}
	return atomicWriteFile(iniPath, []byte(strings.Join(out, "\n")+"\n"), 0644)
}

var (
	reInvalidChars    = regexp.MustCompile(`[\\/:*?"<>|\x00-\x1f]`)
	reMultiSpace      = regexp.MustCompile(`\s+`)
	reMultiUnderscore = regexp.MustCompile(`_{2,}`)
	reEpgStrip        = regexp.MustCompile(`(?i)(?:\[(?:字|新|終|再|解|二|デ|S|SS|多|無|無料|生|初|HV|映|手|双|N|B|MV|5\.1|22\.2)\]|【(?:新|終|再|字|二|解|無|無料|生|初|映|HV)】|[\x{1F100}-\x{1F2FF}])`)
	reCanonStrip          = regexp.MustCompile(`[\s\-_・･、。，．,.:：!！?？「」『』()（）\[\]【】/／\\~～〜★☆◆◇●○♪♫“”’´'"]+`)
	reAngleSlotPrefix     = regexp.MustCompile(`^(?:<[^>]{1,24}>|＜[^＞]{1,24}＞|〈[^〉]{1,24}〉|《[^》]{1,24}》|≪[^≫]{1,24}≫)\s*`)
	reAngleSlotSuffix     = regexp.MustCompile(`\s*(?:<[^>]{1,24}>|＜[^＞]{1,24}＞|〈[^〉]{1,24}〉|《[^》]{1,24}》|≪[^≫]{1,24}≫)$`)
	reGenreQuoteWrap      = regexp.MustCompile(`^(?:連続ドラマ|金曜ドラマ|日曜劇場|月9ドラマ|月曜ドラマ|火曜ドラマ|水曜ドラマ|木曜ドラマ|土曜ドラマ|夜ドラ|連ドラ|ドラマ|TVアニメ|テレビアニメ|ミニアニメ|新アニメ|アニメ|映画|シネマ)\s*[「『]([^」』]+)[」』]\s*[ 　\-ー:：・★☆◆◇▽▼♪※]*$`)
	reGenreLeadingPrefix  = regexp.MustCompile(`^(?:連続ドラマW|連続ドラマ|金曜ドラマ|日曜劇場|月9ドラマ|月曜ドラマ|火曜ドラマ|水曜ドラマ|木曜ドラマ|土曜ドラマ|夜ドラ|連ドラ|ドラマ|TVアニメ|テレビアニメ|ミニアニメ|新アニメ|アニメ)\s+`)
	reBroadcastSlotPrefix = regexp.MustCompile(`(?i)^(?:火アニバル|月アニ|火アニ|水アニ|木アニ|金アニ|土アニ|日アニ|日5|日５|土6|土６|ノイタミナ|noitaminA|アニメイズム|スーパーアニメイズム(?:\s*TURBO)?|NUMAnimation|ANiMAZiNG!{0,3}|FRIDAY\s+ANIME\s+NIGHT|アニアカ|アニメの森|アニメギルド|アニメリコ|ドラマL|ドラマ24|ドラマ25|ドラマ10|木ドラ24|火ドラ★イレブン|水ドラ25|金ドラ|土ドラ|月9|月10|水10|木10|土9|土10|日9|金曜ナイトドラマ|オシドラサタデー|ドラマプレミア23|ドラマチューズ！?|ドラマストリーム|ドラマイズム|シンドラ|日曜劇場|火曜ドラマ|金曜ドラマ|土曜ドラマ|水曜ドラマ|木曜ドラマ|月曜ドラマ|夜ドラ|大河ドラマ|連続テレビ小説)\s+`)
	reBroadcastSlotSuffix = regexp.MustCompile(`(?i)(?:\s+|[/／])\s*[\(（\[【]?(?:火アニバル|月アニ|火アニ|水アニ|木アニ|金アニ|土アニ|日アニ|日5|日５|土6|土６|ノイタミナ|noitaminA|アニメイズム|スーパーアニメイズム(?:\s*TURBO)?|NUMAnimation|ANiMAZiNG!{0,3}|FRIDAY\s+ANIME\s+NIGHT|アニアカ|アニメの森|アニメギルド|アニメリコ|ドラマL|ドラマ24|ドラマ25|ドラマ10|木ドラ24|火ドラ★イレブン|水ドラ25|金ドラ|土ドラ|月9|月10|水10|木10|土9|土10|日9|金曜ナイトドラマ|オシドラサタデー|ドラマプレミア23|ドラマチューズ！?|ドラマストリーム|ドラマイズム|シンドラ|日曜劇場|火曜ドラマ|金曜ドラマ|土曜ドラマ|水曜ドラマ|木曜ドラマ|月曜ドラマ|夜ドラ|大河ドラマ|連続テレビ小説)[\)）\]】]?$`)
	reEditionSuffix       = regexp.MustCompile(`(?i)(?:(?:\s+|[/／])\s*[\(（\[【]?(?:規制解除版|無修正版|完全版|特別編集版|ディレクターズカット版|AT-X版|地上波版|放送版|リマスター版|デジタルリマスター版|HDリマスター版|BD版|TV版|未公開版|ノーカット版)[\)）\]】]?|[\(（\[【](?:規制解除版|無修正版|完全版|特別編集版|ディレクターズカット版|AT-X版|地上波版|放送版|リマスター版|デジタルリマスター版|HDリマスター版|BD版|TV版|未公開版|ノーカット版)[\)）\]】])$`)
	reTokubanSuffix       = regexp.MustCompile(`\s*(?:直前特番|事前特番|総集編特番|スペシャル特番|特別番組|特番)$`)
	reHeadlinePunct       = regexp.MustCompile(`[?？!！…「“]`)
	reSequelMarkerPrefix  = regexp.MustCompile(`(?i)^(?:[0-9０-９]|s[0-9０-９]|sp(?:[0-9０-９]|$)|(?:season|part|cour|movie|ova|oad|special|final|episode|ep|stage|chapter|act|vol|ver|return|returns|reborn|next|plus|zero|alpha|beta|omega|neo|dx|ex|turbo|kai|gt|ii+|iv|vi{1,3}|ix)|(?:第[0-9０-９一二三四五六七八九十]|[期弐参改]|続編|新章|外伝|スピンオフ|劇場版|総集編|前編|中編|後編|完結編|特番))`)
	reEpRangeCanon    = regexp.MustCompile(`^第\s*(?P<n1>\d+(?:\.\d+)?)\s*(?:[-~～〜・、,/&]+\s*(?:\d+(?:\.\d+)?\s*[-~～〜・、,/&]+\s*)*)(?P<n2>\d+(?:\.\d+)?)\s*(?P<unit>[話回夜幕章編講戦])(?:\s*[_\s]\s*(?P<sub>.+))?$`)
	reEpLegacyMulti   = regexp.MustCompile(`^第\s*(?P<n1>\d+(?:\.\d+)?)\s*(?P<unit>[話回夜幕章編講戦])\s*(?:[_\s]*(?:[-~～〜・、,/&]+\s*)?(?:#|第)\s*)(?P<n2>\d+(?:\.\d+)?)\s*(?:[話回夜幕章編講戦])?(?:\s*[_\s]\s*(?P<sub>.+))?$`)
	reEpSingle        = regexp.MustCompile(`^第\s*(?P<n1>\d+(?:\.\d+)?)\s*(?P<unit>[話回夜幕章編講戦])(?:\s*[_\s]\s*(?P<sub>.+))?$`)
	reRangeA          = regexp.MustCompile(`^(?P<prog>.+?)\s*[#＃]\s*(?P<num>[0-9０-９]+(?:\.[0-9０-９]+)?)(?:\s*[-－~～〜・、,/&＆]\s*[#＃]?\s*[0-9０-９]+(?:\.[0-9０-９]+)?)*\s*[-－~～〜・、,/&＆]\s*(?:[#＃]\s*)?(?P<num2>[0-9０-９]+(?:\.[0-9０-９]+)?)\s*(?:[「『](?P<sub>[^」』]+)[」』]|(?P<sub2>.+))?$`)
	reRangeB          = regexp.MustCompile(`^(?P<prog>.+?)\s*第\s*(?P<num>[0-9０-９]+(?:\.[0-9０-９]+)?)\s*(?:[話回夜幕章編講戦]\s*)?(?:[-－~～〜・、,/&＆]\s*(?:第\s*)?[0-9０-９]+(?:\.[0-9０-９]+)?\s*(?:[話回夜幕章編講戦]\s*)?)*[-－~～〜・、,/&＆]\s*(?:第\s*)?(?P<num2>[0-9０-９]+(?:\.[0-9０-９]+)?)\s*(?P<unit>[話回夜幕章編講戦])\s*(?:[「『](?P<sub>[^」』]+)[」』]|(?P<sub2>.+))?$`)
	rePat1            = regexp.MustCompile(`^(?P<prog>.+?)\s*[#＃]\s*(?P<num>[0-9０-９]+(?:\.[0-9０-９]+)?)\s*(?:[「『](?P<sub>[^」』]+)[」』]|(?P<sub2>.+))?$`)
	rePat2            = regexp.MustCompile(`^(?P<prog>.+?)\s*第\s*(?P<num>[0-9０-９]+(?:\.[0-9０-９]+)?)\s*(?P<unit>[話回夜幕章編講戦])\s*(?:[「『](?P<sub>[^」』]+)[」』]|(?P<sub2>.+))?$`)
	rePat3            = regexp.MustCompile(`(?i)^(?P<prog>.+?)\s*(?:Episode|EP\.?|Ep\.?|STAGE|Story|Phase|Act|Case|Mission|Turn)\s*(?P<num>[0-9０-９]+(?:\.[0-9０-９]+)?)\s*(?:[「『](?P<sub>[^」』]+)[」』]|[:：\-\s]+(?P<sub2>.+))?$`)
	rePat4            = regexp.MustCompile(`^(?P<prog>.+?)\s*[（(]\s*(?P<num>[0-9０-９]{1,3})\s*[）)]\s*(?:[「『](?P<sub>[^」』]+)[」』]|(?P<sub2>.+))?$`)
	reHighlightSplit  = regexp.MustCompile(`[▽▼]`)
	reTemplateToken   = regexp.MustCompile(`\{([a-zA-Z0-9_]+)\}`)
)

func toHalfWidthASCII(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\u3000':
			b.WriteByte(' ')
		case r >= 0xFF01 && r <= 0xFF5E:
			b.WriteRune(r - 0xFEE0)
		case r == '～' || r == '〜':
			b.WriteRune('~')
		case r == '－' || r == '−':
			b.WriteByte('-')
		case r == '・' || r == '･':
			b.WriteRune('・')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func SanitizeFilename(name string) string {
	cleaned := reInvalidChars.ReplaceAllString(name, "_")
	cleaned = reMultiSpace.ReplaceAllString(cleaned, " ")
	cleaned = strings.TrimSpace(cleaned)
	cleaned = strings.Trim(cleaned, ".")
	runes := []rune(cleaned)
	if len(runes) > 80 {
		return string(runes[:80])
	}
	return cleaned
}

func formatEpNum(raw string) string {
	norm := strings.TrimSpace(toHalfWidthASCII(raw))
	if a, b, ok := strings.Cut(norm, "."); ok {
		if n, err := strconv.Atoi(a); err == nil {
			return fmt.Sprintf("%02d.%s", n, b)
		}
		return norm
	}
	if n, err := strconv.Atoi(norm); err == nil {
		return fmt.Sprintf("%02d", n)
	}
	return norm
}

const programOuterTrimChars = " 　-:：・★☆◆◇▽▼♪※"

var titleContinuationParticles = []string{
	"から", "まで", "より", "って",
	"が", "を", "は", "に", "の", "で", "と", "も", "へ", "や", "て",
}

func startsWithTitleContinuationParticle(s string) bool {
	for _, p := range titleContinuationParticles {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func stripEPGBracketBlocks(s string) string {
	pos := 0
	for {
		rel := strings.Index(s[pos:], "【")
		if rel < 0 {
			break
		}
		idx := pos + rel
		afterOpen := idx + len("【")
		relEnd := strings.Index(s[afterOpen:], "】")
		if relEnd < 0 {
			// Unclosed bracket: preserve index-0 title brackets, drop trailing EPG truncation.
			if idx == 0 {
				break
			}
			before := strings.TrimSpace(s[:idx])
			if len([]rune(before)) >= 2 {
				s = before
			}
			break
		}
		endIdx := afterOpen + relEnd
		afterClose := endIdx + len("】")
		if idx == 0 {
			// Leading title bracket like 【タイトル】 is preserved.
			pos = afterClose
			continue
		}
		before := strings.TrimSpace(s[:idx])
		after := strings.TrimSpace(s[afterClose:])
		if len([]rune(before)) < 2 {
			pos = afterClose
			continue
		}
		if after == "" {
			s = before
			break
		}
		if startsWithTitleContinuationParticle(after) {
			pos = afterClose
			continue
		}
		if reHeadlinePunct.MatchString(after) {
			s = before
			break
		}
		s = before + " " + after
		pos = len(before) + 1
	}
	return s
}

func stripIfRemainingRunes(s string, re *regexp.Regexp, minRunes int) string {
	cand := strings.TrimSpace(re.ReplaceAllString(s, ""))
	if cand != s && len([]rune(cand)) >= minRunes {
		return cand
	}
	return s
}

func stripEPGProgramNoise(name string) string {
	cleaned := reEpgStrip.ReplaceAllString(name, "")
	var b strings.Builder
	for _, ch := range cleaned {
		switch {
		case (ch >= 0xFF10 && ch <= 0xFF19) || (ch >= 0xFF21 && ch <= 0xFF3A) || (ch >= 0xFF41 && ch <= 0xFF5A):
			b.WriteRune(ch - 0xFEE0)
		case ch == '\u3000':
			b.WriteByte(' ')
		default:
			b.WriteRune(ch)
		}
	}
	cur := reMultiSpace.ReplaceAllString(b.String(), " ")
	cur = strings.TrimLeft(strings.Trim(cur, programOuterTrimChars), "ー")

	for iter := 0; iter < 3; iter++ {
		prev := cur
		cur = stripIfRemainingRunes(cur, reAngleSlotPrefix, 2)
		cur = stripIfRemainingRunes(cur, reAngleSlotSuffix, 2)
		if m := reGenreQuoteWrap.FindStringSubmatch(cur); m != nil {
			inner := strings.TrimSpace(m[1])
			if len([]rune(inner)) >= 2 {
				cur = inner
			}
		}
		cur = stripIfRemainingRunes(cur, reGenreLeadingPrefix, 2)
		cur = stripIfRemainingRunes(cur, reBroadcastSlotPrefix, 2)
		cur = stripIfRemainingRunes(cur, reBroadcastSlotSuffix, 2)
		cur = stripEPGBracketBlocks(cur)
		cur = stripIfRemainingRunes(cur, reEditionSuffix, 2)
		cur = stripIfRemainingRunes(cur, reTokubanSuffix, 3)
		if sp := strings.IndexByte(cur, ' '); sp > 0 {
			head := strings.TrimSpace(cur[:sp])
			tail := strings.TrimSpace(cur[sp+1:])
			if len([]rune(head)) >= 2 && len([]rune(tail)) >= 10 && strings.Contains(tail, " ") && reHeadlinePunct.MatchString(tail) {
				cur = head
			}
		}
		cur = reMultiSpace.ReplaceAllString(cur, " ")
		cur = strings.TrimLeft(strings.Trim(cur, programOuterTrimChars), "ー")
		if cur == prev {
			break
		}
	}
	return cur
}

func NormalizeProgramName(name string) string {
	return SanitizeFilename(stripEPGProgramNoise(name))
}

func canonicalKeyRaw(s string) string {
	base := strings.ToLower(toHalfWidthASCII(reEpgStrip.ReplaceAllString(s, "")))
	return reCanonStrip.ReplaceAllString(base, "")
}

func CanonicalProgramKey(name string) string {
	return canonicalKeyRaw(stripEPGProgramNoise(name))
}

func isLongTitleTruncationMatch(shortKey, longKey string) bool {
	if shortKey == "" || longKey == "" || shortKey == longKey {
		return false
	}
	shortRunes := []rune(shortKey)
	if len(shortRunes) < 16 || len([]rune(longKey)) <= len(shortRunes) {
		return false
	}
	if !strings.HasPrefix(longKey, shortKey) {
		return false
	}
	rem := longKey[len(shortKey):]
	if rem == "" || reSequelMarkerPrefix.MatchString(rem) {
		return false
	}
	return true
}

func isExistingHeadlineExtension(shortName, longName string) bool {
	sNorm := NormalizeProgramName(shortName)
	lNorm := NormalizeProgramName(longName)
	if sNorm == "" || lNorm == "" {
		return false
	}
	if len([]rune(canonicalKeyRaw(sNorm))) < 2 {
		return false
	}
	sLow := strings.ToLower(sNorm) + " "
	lLow := strings.ToLower(lNorm)
	if !strings.HasPrefix(lLow, sLow) {
		return false
	}
	tail := strings.TrimSpace(lLow[len(sLow):])
	if len([]rune(tail)) < 10 {
		return false
	}
	if reSequelMarkerPrefix.MatchString(canonicalKeyRaw(tail)) {
		return false
	}
	return reHeadlinePunct.MatchString(tail) || strings.Contains(tail, " ")
}

func matchNamed(re *regexp.Regexp, s string) map[string]string {
	m := re.FindStringSubmatch(s)
	if m == nil {
		return nil
	}
	res := make(map[string]string)
	for i, name := range re.SubexpNames() {
		if name != "" && i < len(m) {
			res[name] = m[i]
		}
	}
	return res
}

func NormalizeEpisodeDirName(epDir string) (string, string) {
	raw := strings.TrimSpace(epDir)
	if raw == "" {
		return "", ""
	}
	norm := strings.TrimSpace(toHalfWidthASCII(raw))
	for _, pat := range []*regexp.Regexp{reEpRangeCanon, reEpLegacyMulti} {
		if gd := matchNamed(pat, norm); gd != nil {
			n1 := formatEpNum(gd["n1"])
			n2 := formatEpNum(gd["n2"])
			unit := gd["unit"]
			if unit == "" {
				unit = "話"
			}
			sub := strings.Trim(gd["sub"], " _　:：-")
			canon := fmt.Sprintf("第%s-%s%s", n1, n2, unit)
			if sub != "" {
				canon += "_" + sub
			}
			return SanitizeFilename(canon), fmt.Sprintf("ep:%s-%s%s", n1, n2, unit)
		}
	}
	if gd := matchNamed(reEpSingle, norm); gd != nil {
		n1 := formatEpNum(gd["n1"])
		unit := gd["unit"]
		if unit == "" {
			unit = "話"
		}
		sub := strings.Trim(gd["sub"], " _　:：-")
		canon := fmt.Sprintf("第%s%s", n1, unit)
		if sub != "" {
			canon += "_" + sub
		}
		return SanitizeFilename(canon), fmt.Sprintf("ep:%s%s", n1, unit)
	}
	return SanitizeFilename(raw), "raw:" + CanonicalProgramKey(raw)
}

func CanonicalEpisodeKey(epDir string) string {
	_, key := NormalizeEpisodeDirName(epDir)
	return key
}

func ParseProgramAndEpisode(eventName, channelName string) (string, string) {
	raw := strings.TrimSpace(eventName)
	cleaned := reEpgStrip.ReplaceAllString(raw, "")
	cleaned = reMultiSpace.ReplaceAllString(strings.ReplaceAll(cleaned, "　", " "), " ")
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		prog := NormalizeProgramName(channelName)
		if prog == "" {
			prog = "Uncategorized"
		}
		return prog, time.Now().Format("20060102")
	}

	pats := []struct {
		re          *regexp.Regexp
		defaultUnit string
	}{
		{reRangeA, "話"},
		{reRangeB, ""},
		{rePat1, "話"},
		{rePat2, ""},
		{rePat3, "話"},
		{rePat4, "話"},
	}

	for _, item := range pats {
		gd := matchNamed(item.re, cleaned)
		if gd == nil {
			continue
		}
		if item.re == rePat4 && strings.Count(gd["prog"], "【") > strings.Count(gd["prog"], "】") {
			continue
		}
		prog := NormalizeProgramName(gd["prog"])
		if prog == "" {
			prog = "Uncategorized"
		}
		numStr := formatEpNum(gd["num"])
		if gd["num2"] != "" {
			numStr = numStr + "-" + formatEpNum(gd["num2"])
		}
		unit := gd["unit"]
		if unit == "" {
			unit = item.defaultUnit
		}
		if unit == "" {
			unit = "話"
		}
		sub := gd["sub"]
		if sub == "" {
			sub = gd["sub2"]
		}
		sub = strings.Trim(sub, " 　:：-")
		sub = strings.TrimSpace(reHighlightSplit.Split(sub, 2)[0])
		epDir := fmt.Sprintf("第%s%s", numStr, unit)
		if sub != "" {
			epDir += "_" + sub
		}
		epCanon, _ := NormalizeEpisodeDirName(epDir)
		return prog, epCanon
	}

	baseProg := reHighlightSplit.Split(cleaned, 2)[0]
	prog := NormalizeProgramName(baseProg)
	if prog == "" {
		prog = NormalizeProgramName(channelName)
	}
	if prog == "" {
		prog = "Uncategorized"
	}
	return prog, ""
}

func matchExistingSubdir(parent, targetName string, keyFn func(string) string) string {
	if targetName == "" {
		return targetName
	}
	if info, err := os.Stat(filepath.Join(parent, targetName)); err == nil && info.IsDir() {
		return targetName
	}
	tgtKey := keyFn(targetName)
	if tgtKey == "" {
		return targetName
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		return targetName
	}
	var matches []string
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		if keyFn(ent.Name()) == tgtKey {
			matches = append(matches, ent.Name())
		}
	}
	if len(matches) == 0 {
		return targetName
	}
	sort.Slice(matches, func(i, j int) bool {
		a, b := matches[i], matches[j]
		aDiff := a != targetName
		bDiff := b != targetName
		if aDiff != bDiff {
			return !aDiff
		}
		aNoUnder := !strings.Contains(a, "_")
		bNoUnder := !strings.Contains(b, "_")
		if aNoUnder != bNoUnder {
			return !aNoUnder
		}
		return len([]rune(a)) < len([]rune(b))
	})
	return matches[0]
}

func matchExistingProgramDir(parent, targetName string) string {
	if targetName == "" {
		return targetName
	}
	if info, err := os.Stat(filepath.Join(parent, targetName)); err == nil && info.IsDir() {
		return targetName
	}
	tgtKey := CanonicalProgramKey(targetName)
	if tgtKey == "" {
		return targetName
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		return targetName
	}
	var exactMatches, truncMatches, headlineMatches []string
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		name := ent.Name()
		entKey := CanonicalProgramKey(name)
		if entKey == "" {
			continue
		}
		switch {
		case entKey == tgtKey:
			exactMatches = append(exactMatches, name)
		case isLongTitleTruncationMatch(entKey, tgtKey) || isLongTitleTruncationMatch(tgtKey, entKey):
			truncMatches = append(truncMatches, name)
		case isExistingHeadlineExtension(name, targetName) || isExistingHeadlineExtension(targetName, name):
			headlineMatches = append(headlineMatches, name)
		}
	}
	if len(exactMatches) > 0 {
		sort.Slice(exactMatches, func(i, j int) bool {
			a, b := exactMatches[i], exactMatches[j]
			aNoSpace := !strings.Contains(a, " ")
			bNoSpace := !strings.Contains(b, " ")
			if aNoSpace != bNoSpace {
				return aNoSpace
			}
			aLen, bLen := len([]rune(a)), len([]rune(b))
			if aLen != bLen {
				return aLen < bLen
			}
			return a < b
		})
		return exactMatches[0]
	}
	if len(truncMatches) > 0 {
		sort.Slice(truncMatches, func(i, j int) bool {
			aLen, bLen := len([]rune(truncMatches[i])), len([]rune(truncMatches[j]))
			if aLen != bLen {
				return aLen > bLen
			}
			return truncMatches[i] < truncMatches[j]
		})
		return truncMatches[0]
	}
	if len(headlineMatches) > 0 {
		sort.Slice(headlineMatches, func(i, j int) bool {
			aLen, bLen := len([]rune(headlineMatches[i])), len([]rune(headlineMatches[j]))
			if aLen != bLen {
				return aLen < bLen
			}
			return headlineMatches[i] < headlineMatches[j]
		})
		return headlineMatches[0]
	}
	return targetName
}

func buildTemplateTokens(channel, event, tag, scene string, now time.Time) (map[string]string, string, string) {
	progDir, epDir := ParseProgramAndEpisode(event, channel)
	progClean := SanitizeFilename(progDir)
	if progClean == "" {
		progClean = "Uncategorized"
	}
	epClean := SanitizeFilename(epDir)
	chClean := SanitizeFilename(channel)
	if chClean == "" {
		chClean = "UnknownCh"
	}
	evClean := SanitizeFilename(event)
	if evClean == "" {
		evClean = progClean
	}
	tokens := map[string]string{
		"date":      now.Format("20060102"),
		"date_dash": now.Format("2006-01-02"),
		"year":      now.Format("2006"),
		"month":     now.Format("01"),
		"day":       now.Format("02"),
		"time":      now.Format("150405"),
		"ms":        fmt.Sprintf("%03d", now.Nanosecond()/1e6),
		"program":   progClean,
		"episode":   epClean,
		"channel":   chClean,
		"event":     evClean,
		"tag":       SanitizeFilename(tag),
		"scene":     SanitizeFilename(scene),
	}
	return tokens, progClean, epClean
}

func renderTokenStr(tmpl string, tokens map[string]string) string {
	return reTemplateToken.ReplaceAllStringFunc(tmpl, func(m string) string {
		key := m[1 : len(m)-1]
		return tokens[key]
	})
}

func ResolveOutputPathParts(
	outDir, channel, event, tag string,
	organizePtr *bool,
	folderStructure string,
	cfg *StudioConfig,
	customSubdirTmpl, customFilenameTmpl *string,
	scene string,
	now time.Time,
) (string, string, string, string) {
	if now.IsZero() {
		now = time.Now()
	}
	fs := ResolveEffectiveStructure(cfg, folderStructure, organizePtr)
	tokens, progDir, epDir := buildTemplateTokens(channel, event, tag, scene, now)
	stamp := tokens["date"] + "_" + tokens["time"] + "_" + tokens["ms"]
	tagClean := tokens["tag"]

	d := outDir
	var parts []string

	switch fs {
	case "program_episode":
		if progDir != "" {
			progDir = matchExistingProgramDir(d, progDir)
			d = filepath.Join(d, progDir)
		}
		if epDir != "" {
			epDir = matchExistingSubdir(d, epDir, CanonicalEpisodeKey)
			d = filepath.Join(d, epDir)
		}
		parts = []string{stamp}
		if tagClean != "" {
			parts = append(parts, tagClean)
		}
	case "flat":
		parts = []string{stamp}
		if ch := SanitizeFilename(channel); ch != "" {
			parts = append(parts, ch)
		}
		if ev := SanitizeFilename(event); ev != "" {
			parts = append(parts, ev)
		}
		if tagClean != "" {
			parts = append(parts, tagClean)
		}
	case "program":
		if progDir != "" {
			progDir = matchExistingProgramDir(d, progDir)
			d = filepath.Join(d, progDir)
		}
		parts = []string{stamp}
		if epDir != "" {
			parts = append(parts, epDir)
		}
		if tagClean != "" {
			parts = append(parts, tagClean)
		}
	case "date_program":
		d = filepath.Join(d, tokens["date_dash"])
		if progDir != "" {
			progDir = matchExistingProgramDir(d, progDir)
			d = filepath.Join(d, progDir)
		}
		parts = []string{stamp}
		if epDir != "" {
			parts = append(parts, epDir)
		}
		if tagClean != "" {
			parts = append(parts, tagClean)
		}
	case "custom":
		subTmpl := `{program}\{episode}`
		fileTmpl := "{date}_{time}_{ms}"
		if cfg != nil {
			subTmpl = cfg.CustomSubdirTemplate
			if cfg.CustomFilenameTemplate != "" {
				fileTmpl = cfg.CustomFilenameTemplate
			}
		}
		if customSubdirTmpl != nil {
			subTmpl = *customSubdirTmpl
		}
		if customFilenameTmpl != nil && *customFilenameTmpl != "" {
			fileTmpl = *customFilenameTmpl
		}
		for _, rawSeg := range strings.FieldsFunc(subTmpl, func(r rune) bool { return r == '\\' || r == '/' }) {
			rendered := strings.Trim(renderTokenStr(rawSeg, tokens), " 　._-")
			rendered = reMultiUnderscore.ReplaceAllString(rendered, "_")
			segClean := SanitizeFilename(rendered)
			if segClean != "" && segClean != "." && segClean != ".." {
				d = filepath.Join(d, segClean)
			}
		}
		rawStem := renderTokenStr(fileTmpl, tokens)
		rawStem = reMultiUnderscore.ReplaceAllString(rawStem, "_")
		rawStem = strings.Trim(rawStem, " 　._-")
		stemClean := SanitizeFilename(rawStem)
		if stemClean == "" {
			stemClean = stamp
		}
		if tagClean != "" && !strings.Contains(fileTmpl, "{tag}") {
			stemClean += "_" + tagClean
		}
		return d, stemClean, progDir, epDir
	default:
		parts = []string{stamp}
	}

	var nonEmpty []string
	for _, p := range parts {
		if p != "" {
			nonEmpty = append(nonEmpty, p)
		}
	}
	base := strings.Join(nonEmpty, "_")
	if base == "" {
		base = stamp
	}
	return d, base, progDir, epDir
}

var (
	outputPathMu        sync.Mutex
	reservedOutputPaths = make(map[string]time.Time)
)

func BuildOutputPath(
	outDir, ext, channel, event, tag string,
	organizePtr *bool,
	folderStructure string,
	cfg *StudioConfig,
	scene string,
) (string, error) {
	d, base, _, _ := ResolveOutputPathParts(outDir, channel, event, tag, organizePtr, folderStructure, cfg, nil, nil, scene, time.Now())
	if err := os.MkdirAll(d, 0755); err != nil {
		return "", err
	}
	ext = strings.TrimPrefix(ext, ".")

	outputPathMu.Lock()
	defer outputPathMu.Unlock()

	now := time.Now()
	for k, ts := range reservedOutputPaths {
		if now.Sub(ts) > 30*time.Second {
			delete(reservedOutputPaths, k)
		}
	}

	cand := filepath.Join(d, base+"."+ext)
	idx := 2
	for {
		key := strings.ToLower(cand)
		if _, reserved := reservedOutputPaths[key]; !reserved {
			_, errFinal := os.Stat(cand)
			_, errTmp := os.Stat(withTempPrefix(cand))
			if os.IsNotExist(errFinal) && os.IsNotExist(errTmp) {
				reservedOutputPaths[key] = now
				return cand, nil
			}
		}
		cand = filepath.Join(d, fmt.Sprintf("%s_%d.%s", base, idx, ext))
		idx++
	}
}

func ResolveOutputPreview(
	cfg StudioConfig,
	kind, channel, event, outDirOverride, folderStructure string,
	customSubdirTmpl, customFilenameTmpl *string,
	ext, tag string,
) map[string]any {
	outDir := strings.TrimSpace(outDirOverride)
	if outDir == "" {
		switch kind {
		case "gif":
			outDir = cfg.GifOutputDir
		case "clip":
			outDir = cfg.ClipOutputDir
		default:
			outDir = cfg.StillOutputDir
		}
	}
	useExt := strings.TrimPrefix(strings.TrimSpace(ext), ".")
	if useExt == "" {
		switch kind {
		case "gif":
			useExt = "gif"
		case "clip":
			useExt = "mp4"
		default:
			useExt = "png"
		}
	}
	fs := ResolveEffectiveStructure(&cfg, folderStructure, nil)
	dir, stem, progDir, epDir := ResolveOutputPathParts(
		outDir, channel, event, tag, nil, fs, &cfg, customSubdirTmpl, customFilenameTmpl, "", time.Now(),
	)
	fname := stem + "." + useExt
	return map[string]any{
		"ok":              true,
		"kind":            kind,
		"baseDir":         outDir,
		"dir":             dir,
		"filename":        fname,
		"fullPath":        filepath.Join(dir, fname),
		"program":         progDir,
		"episode":         epDir,
		"folderStructure": fs,
	}
}

func removeEmptyDir(dir string) {
	if os.Remove(dir) == nil {
		return
	}
	_ = os.Chmod(dir, 0755)
	_ = os.Remove(dir)
}

func safeMoveTree(srcDir, dstDir string) int {
	absSrc, _ := filepath.Abs(srcDir)
	absDst, _ := filepath.Abs(dstDir)
	if strings.EqualFold(absSrc, absDst) {
		return 0
	}
	_ = os.MkdirAll(dstDir, 0755)
	moved := 0
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return 0
	}
	for _, ent := range entries {
		sp := filepath.Join(srcDir, ent.Name())
		if ent.IsDir() {
			moved += safeMoveTree(sp, filepath.Join(dstDir, ent.Name()))
			removeEmptyDir(sp)
		} else {
			ext := filepath.Ext(ent.Name())
			stem := strings.TrimSuffix(ent.Name(), ext)
			cand := filepath.Join(dstDir, ent.Name())
			idx := 2
			for {
				if _, err := os.Stat(cand); os.IsNotExist(err) {
					break
				}
				cand = filepath.Join(dstDir, fmt.Sprintf("%s_%d%s", stem, idx, ext))
				idx++
			}
			if renameWithRetry(sp, cand) == nil {
				moved++
			}
		}
	}
	removeEmptyDir(srcDir)
	return moved
}

func NormalizeAndMergeOutputDirs(baseDir string, skipAbs map[string]bool) map[string]any {
	renamed := []string{}
	merged := []string{}
	movedFiles := 0
	info, err := os.Stat(baseDir)
	if err != nil || !info.IsDir() {
		return map[string]any{"baseDir": baseDir, "renamedDirs": renamed, "mergedDirs": merged, "movedFiles": 0}
	}
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return map[string]any{"baseDir": baseDir, "renamedDirs": renamed, "mergedDirs": merged, "movedFiles": 0}
	}
	type progGroup struct {
		key     string
		dirs    []string
		repName string
	}
	// Pass 1a: group by exact canonical program key.
	groupsByKey := make(map[string]*progGroup)
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		p := filepath.Join(baseDir, ent.Name())
		abs, _ := filepath.Abs(p)
		if skipAbs[strings.ToLower(abs)] {
			continue
		}
		k := CanonicalProgramKey(ent.Name())
		if k == "" {
			continue
		}
		g, ok := groupsByKey[k]
		if !ok {
			g = &progGroup{key: k}
			groupsByKey[k] = g
		}
		g.dirs = append(g.dirs, p)
	}
	for _, g := range groupsByKey {
		sort.Strings(g.dirs)
		bestName := filepath.Base(g.dirs[0])
		bestScore := [3]int{99, 99, 9999}
		for _, d := range g.dirs {
			orig := filepath.Base(d)
			canon := NormalizeProgramName(orig)
			if canon == "" {
				canon = orig
			}
			sc := [3]int{b2i(strings.Contains(canon, " ")), b2i(canon != orig), len([]rune(canon))}
			if lessScore(sc, bestScore) {
				bestScore = sc
				bestName = canon
			}
		}
		g.repName = bestName
	}

	// Pass 1b (truncation): merge truncated long-title groups into their full untruncated key.
	keysByLen := make([]string, 0, len(groupsByKey))
	for k := range groupsByKey {
		keysByLen = append(keysByLen, k)
	}
	sort.Slice(keysByLen, func(i, j int) bool {
		aLen, bLen := len([]rune(keysByLen[i])), len([]rune(keysByLen[j]))
		if aLen != bLen {
			return aLen < bLen
		}
		return keysByLen[i] < keysByLen[j]
	})
	for _, kShort := range keysByLen {
		gShort, ok := groupsByKey[kShort]
		if !ok {
			continue
		}
		bestLong := ""
		bestLongLen := 0
		for _, kLong := range keysByLen {
			if kLong == kShort {
				continue
			}
			if _, exists := groupsByKey[kLong]; !exists {
				continue
			}
			if isLongTitleTruncationMatch(kShort, kLong) {
				l := len([]rune(kLong))
				if l > bestLongLen || (l == bestLongLen && kLong < bestLong) {
					bestLong = kLong
					bestLongLen = l
				}
			}
		}
		if bestLong != "" {
			groupsByKey[bestLong].dirs = append(groupsByKey[bestLong].dirs, gShort.dirs...)
			delete(groupsByKey, kShort)
		}
	}

	// Pass 1b (headline extension): merge base + headline groups into the shorter base title.
	remKeys := make([]string, 0, len(groupsByKey))
	for k := range groupsByKey {
		remKeys = append(remKeys, k)
	}
	sort.Slice(remKeys, func(i, j int) bool {
		aLen, bLen := len([]rune(remKeys[i])), len([]rune(remKeys[j]))
		if aLen != bLen {
			return aLen < bLen
		}
		return remKeys[i] < remKeys[j]
	})
	for _, kShort := range remKeys {
		gShort, ok := groupsByKey[kShort]
		if !ok {
			continue
		}
		for _, kLong := range remKeys {
			if kLong == kShort {
				continue
			}
			gLong, exists := groupsByKey[kLong]
			if !exists {
				continue
			}
			if isExistingHeadlineExtension(gShort.repName, gLong.repName) {
				gShort.dirs = append(gShort.dirs, gLong.dirs...)
				delete(groupsByKey, kLong)
			}
		}
	}

	finalKeys := make([]string, 0, len(groupsByKey))
	for k := range groupsByKey {
		finalKeys = append(finalKeys, k)
	}
	sort.Strings(finalKeys)

	var mergedProgDirs []string
	for _, k := range finalKeys {
		g := groupsByKey[k]
		sort.Strings(g.dirs)
		bestName := g.repName
		targetDir := filepath.Join(baseDir, bestName)
		if len(g.dirs) > 1 || filepath.Base(g.dirs[0]) != bestName {
			for _, src := range g.dirs {
				absS, _ := filepath.Abs(src)
				absT, _ := filepath.Abs(targetDir)
				if strings.EqualFold(absS, absT) {
					continue
				}
				if st, err := os.Stat(targetDir); err == nil && st.IsDir() {
					movedFiles += safeMoveTree(src, targetDir)
					merged = append(merged, filepath.Base(src)+" -> "+bestName)
				} else if renameWithRetry(src, targetDir) == nil {
					renamed = append(renamed, filepath.Base(src)+" -> "+bestName)
				}
			}
		}
		mergedProgDirs = append(mergedProgDirs, targetDir)
	}

	for _, pdir := range mergedProgDirs {
		absP, _ := filepath.Abs(pdir)
		if skipAbs[strings.ToLower(absP)] {
			continue
		}
		subs, err := os.ReadDir(pdir)
		if err != nil {
			continue
		}
		epGroups := make(map[string][]string)
		for _, sub := range subs {
			if !sub.IsDir() || strings.HasPrefix(sub.Name(), ".") {
				continue
			}
			sp := filepath.Join(pdir, sub.Name())
			absS, _ := filepath.Abs(sp)
			if skipAbs[strings.ToLower(absS)] {
				continue
			}
			_, ek := NormalizeEpisodeDirName(sub.Name())
			if ek != "" {
				epGroups[ek] = append(epGroups[ek], sp)
			}
		}
		for _, edirs := range epGroups {
			sort.Strings(edirs)
			bestEp := filepath.Base(edirs[0])
			bestScore := [3]int{99, 99, 9999}
			for _, d := range edirs {
				orig := filepath.Base(d)
				canon, _ := NormalizeEpisodeDirName(orig)
				if canon == "" {
					canon = orig
				}
				sc := [3]int{b2i(!strings.Contains(canon, "_")), b2i(canon != orig), len([]rune(canon))}
				if lessScore(sc, bestScore) {
					bestScore = sc
					bestEp = canon
				}
			}
			targetEp := filepath.Join(pdir, bestEp)
			if len(edirs) > 1 || filepath.Base(edirs[0]) != bestEp {
				for _, src := range edirs {
					absS, _ := filepath.Abs(src)
					absT, _ := filepath.Abs(targetEp)
					if strings.EqualFold(absS, absT) {
						continue
					}
					if st, err := os.Stat(targetEp); err == nil && st.IsDir() {
						movedFiles += safeMoveTree(src, targetEp)
						merged = append(merged, filepath.Base(pdir)+`\`+filepath.Base(src)+" -> "+filepath.Base(pdir)+`\`+bestEp)
					} else if renameWithRetry(src, targetEp) == nil {
						renamed = append(renamed, filepath.Base(pdir)+`\`+filepath.Base(src)+" -> "+filepath.Base(pdir)+`\`+bestEp)
					}
				}
			}
		}
	}

	return map[string]any{
		"baseDir":     baseDir,
		"renamedDirs": renamed,
		"mergedDirs":  merged,
		"movedFiles":  movedFiles,
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func lessScore(a, b [3]int) bool {
	for i := 0; i < 3; i++ {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

func atomicWriteJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(path, b, 0644)
}

func IsNumericASCII(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

var (
	reLeadRangeA     = regexp.MustCompile(`^[#＃]\s*(?P<n1>[0-9０-９]+(?:\.[0-9０-９]+)?)\s*[-－~～〜・、,/&＆]\s*(?:[#＃]\s*)?(?P<n2>[0-9０-９]+(?:\.[0-9０-９]+)?)(?:$|[^0-9０-９.])`)
	reLeadRangeB     = regexp.MustCompile(`^第\s*(?P<n1>[0-9０-９]+(?:\.[0-9０-９]+)?)\s*(?:[話回夜幕章編講戦]\s*)?[-－~～〜・、,/&＆]\s*(?:第\s*)?(?P<n2>[0-9０-９]+(?:\.[0-9０-９]+)?)\s*(?P<unit>[話回夜幕章編講戦])`)
	reLeadSingleHash = regexp.MustCompile(`^[#＃]\s*(?P<n1>[0-9０-９]+(?:\.[0-9０-９]+)?)(?:$|[^0-9０-９.])`)
	reLeadSingleDai  = regexp.MustCompile(`^第\s*(?P<n1>[0-9０-９]+(?:\.[0-9０-９]+)?)\s*(?P<unit>[話回夜幕章編講戦])`)
	reLeadSingleEp   = regexp.MustCompile(`^(?i)(?:Episode|EP\.?|Ep\.?|STAGE|Story|Phase|Act|Case|Mission|Turn)\s*(?P<n1>[0-9０-９]+(?:\.[0-9０-９]+)?)(?:$|[^0-9０-９.])`)
	reLeadParen      = regexp.MustCompile(`^[（(]\s*(?P<n1>[0-9０-９]{1,3})\s*[）)](?:$|[\s　「『・:：\-])`)
	reLeadQuote      = regexp.MustCompile(`^[\s　・:：\-−]*(?:「([^」]{1,40})」|『([^』]{1,40})』)`)
)

// ExtractLeadingEpisodeToken extracts a leading episode marker (e.g. "#10",
// "第10話", "(10)") and an optional short quoted subtitle from EPG event_text
// when broadcasters omit episode numbers from a truncated event_name.
func ExtractLeadingEpisodeToken(eventText string) string {
	norm := strings.ReplaceAll(strings.ReplaceAll(eventText, "\r\n", "\n"), "\r", "\n")
	var firstLine string
	for _, ln := range strings.Split(norm, "\n") {
		cleaned := strings.TrimSpace(reEpgStrip.ReplaceAllString(ln, ""))
		if cleaned != "" {
			firstLine = cleaned
			break
		}
	}
	if firstLine == "" {
		return ""
	}

	var core string
	var tail string
	switch {
	case reLeadRangeA.MatchString(firstLine):
		loc := reLeadRangeA.FindStringSubmatchIndex(firstLine)
		gd := matchNamed(reLeadRangeA, firstLine)
		n1, n2 := formatEpNum(gd["n1"]), formatEpNum(gd["n2"])
		core = fmt.Sprintf("#%s-%s", n1, n2)
		if loc[5] > 0 && loc[5] <= len(firstLine) {
			tail = firstLine[loc[5]:]
		} else {
			tail = firstLine[loc[1]:]
		}
	case reLeadRangeB.MatchString(firstLine):
		loc := reLeadRangeB.FindStringSubmatchIndex(firstLine)
		gd := matchNamed(reLeadRangeB, firstLine)
		unit := gd["unit"]
		if unit == "" {
			unit = "話"
		}
		core = fmt.Sprintf("第%s-%s%s", formatEpNum(gd["n1"]), formatEpNum(gd["n2"]), unit)
		tail = firstLine[loc[1]:]
	case reLeadSingleHash.MatchString(firstLine):
		loc := reLeadSingleHash.FindStringSubmatchIndex(firstLine)
		gd := matchNamed(reLeadSingleHash, firstLine)
		core = fmt.Sprintf("#%s", formatEpNum(gd["n1"]))
		if loc[3] > 0 && loc[3] <= len(firstLine) {
			tail = firstLine[loc[3]:]
		}
	case reLeadSingleDai.MatchString(firstLine):
		loc := reLeadSingleDai.FindStringSubmatchIndex(firstLine)
		gd := matchNamed(reLeadSingleDai, firstLine)
		core = fmt.Sprintf("第%s%s", formatEpNum(gd["n1"]), gd["unit"])
		tail = firstLine[loc[1]:]
	case reLeadSingleEp.MatchString(firstLine):
		loc := reLeadSingleEp.FindStringSubmatchIndex(firstLine)
		gd := matchNamed(reLeadSingleEp, firstLine)
		core = fmt.Sprintf("EP.%s", formatEpNum(gd["n1"]))
		if loc[3] > 0 && loc[3] <= len(firstLine) {
			tail = firstLine[loc[3]:]
		}
	case reLeadParen.MatchString(firstLine):
		loc := reLeadParen.FindStringSubmatchIndex(firstLine)
		gd := matchNamed(reLeadParen, firstLine)
		core = fmt.Sprintf("(%s)", formatEpNum(gd["n1"]))
		if loc[3] > 0 && loc[3] <= len(firstLine) {
			// Skip closing ')' before checking for trailing quoted subtitle.
			afterNum := firstLine[loc[3]:]
			if idx := strings.IndexAny(afterNum, ")）"); idx >= 0 {
				tail = afterNum[idx+len(")"):]
				if strings.HasPrefix(afterNum[idx:], "）") {
					tail = afterNum[idx+len("）"):]
				}
			}
		}
	default:
		return ""
	}

	if m := reLeadQuote.FindStringSubmatch(tail); m != nil {
		sub := strings.TrimSpace(m[1])
		if sub == "" {
			sub = strings.TrimSpace(m[2])
		}
		sub = strings.TrimSpace(reHighlightSplit.Split(sub, 2)[0])
		if sub != "" && !strings.Contains(sub, "?") {
			return core + "「" + sub + "」"
		}
	}
	return core
}

// MergeEventNameWithEpisodeText appends a leading episode token from eventText
// only when eventName does not already resolve to an episode number.
func MergeEventNameWithEpisodeText(eventName, eventText string) string {
	ev := strings.TrimSpace(eventName)
	if ev == "" {
		return ""
	}
	if _, ep := ParseProgramAndEpisode(ev, ""); ep != "" {
		return ev
	}
	if tok := ExtractLeadingEpisodeToken(eventText); tok != "" {
		return ev + " " + tok
	}
	return ev
}

func decodeARIBEpisodePrefix(b []byte) string {
	const (
		csKanji = 0
		csASCII = 1
		csOther = 2
	)
	g := [4]int{csKanji, csASCII, csOther, csOther}
	gl, gr := 0, 2
	ss := -1
	var out strings.Builder
	for i := 0; i < len(b); {
		ch := b[i]
		i++
		switch ch {
		case 0x0F:
			gl = 0
			continue
		case 0x0E:
			gl = 1
			continue
		case 0x19:
			ss = 2
			continue
		case 0x1D:
			ss = 3
			continue
		case 0x20, 0xA0:
			out.WriteByte(' ')
			continue
		case 0x0D, 0x0A:
			out.WriteByte('\n')
			continue
		case 0x1B:
			if i >= len(b) {
				continue
			}
			c := b[i]
			i++
			switch c {
			case 0x6E:
				gl = 2
			case 0x6F:
				gl = 3
			case 0x7E:
				gr = 1
			case 0x7D:
				gr = 2
			case 0x7C:
				gr = 3
			case 0x28, 0x29, 0x2A, 0x2B:
				if i < len(b) {
					idx := int(c - 0x28)
					f := b[i]
					i++
					if f == 0x4A || f == 0x36 {
						g[idx] = csASCII
					} else if f == 0x42 {
						g[idx] = csKanji
					} else {
						g[idx] = csOther
					}
				}
			case 0x24:
				if i < len(b) {
					f := b[i]
					i++
					if f >= 0x28 && f <= 0x2B {
						if i < len(b) {
							i++
							g[int(f-0x28)] = csKanji
						}
					} else {
						g[0] = csKanji
					}
				}
			}
			continue
		}
		if ch < 0x20 || (ch >= 0x80 && ch < 0xA0) {
			continue
		}
		var cs int
		var code byte
		if ch < 0x80 {
			set := gl
			if ss >= 0 {
				set = ss
				ss = -1
			}
			cs = g[set]
			code = ch
		} else {
			cs = g[gr]
			code = ch & 0x7F
		}
		switch cs {
		case csKanji:
			if i >= len(b) {
				break
			}
			b2 := b[i] & 0x7F
			i++
			jis := (uint16(code) << 8) | uint16(b2)
			switch {
			case jis >= 0x2330 && jis <= 0x2339:
				out.WriteByte('0' + byte(jis-0x2330))
			case jis >= 0x2341 && jis <= 0x235A:
				out.WriteByte('A' + byte(jis-0x2341))
			case jis >= 0x2361 && jis <= 0x237A:
				out.WriteByte('a' + byte(jis-0x2361))
			case jis == 0x2121:
				out.WriteByte(' ')
			case jis == 0x2126:
				out.WriteRune('・')
			case jis == 0x2127:
				out.WriteByte(':')
			case jis == 0x215D, jis == 0x213C:
				out.WriteByte('-')
			case jis == 0x2141:
				out.WriteByte('~')
			case jis == 0x214A:
				out.WriteByte('(')
			case jis == 0x214B:
				out.WriteByte(')')
			case jis == 0x2156:
				out.WriteRune('「')
			case jis == 0x2157:
				out.WriteRune('」')
			case jis == 0x2158:
				out.WriteRune('『')
			case jis == 0x2159:
				out.WriteRune('』')
			case jis == 0x2174:
				out.WriteByte('#')
			case jis == 0x4268:
				out.WriteRune('第')
			case jis == 0x4F43:
				out.WriteRune('話')
			case jis == 0x3273:
				out.WriteRune('回')
			case jis == 0x4C6B:
				out.WriteRune('夜')
			case jis == 0x4B6B:
				out.WriteRune('幕')
			case jis == 0x3E4F:
				out.WriteRune('章')
			case jis == 0x4A54:
				out.WriteRune('編')
			case jis == 0x3956:
				out.WriteRune('講')
			case jis == 0x406F:
				out.WriteRune('戦')
			default:
				out.WriteByte('?')
			}
		case csASCII:
			if code >= 0x20 && code <= 0x7E {
				out.WriteByte(code)
			}
		default:
			out.WriteByte('?')
		}
		if out.Len() >= 96 {
			break
		}
	}
	return out.String()
}

// ExtractLeadingEpisodeFromTSBytes scans MPEG-TS EIT (PID 0x0012, table 0x4E
// present event) and returns any leading episode token in event_text when present.
func ExtractLeadingEpisodeFromTSBytes(tsBytes []byte, serviceID int) string {
	n := len(tsBytes)
	if n < 188*2 {
		return ""
	}
	syncOff := -1
	limit := min(n-188, 188*4)
	for i := 0; i <= limit; i++ {
		if tsBytes[i] == 0x47 && tsBytes[i+188] == 0x47 {
			syncOff = i
			break
		}
	}
	if syncOff < 0 {
		return ""
	}

	var sec []byte
	collecting := false
	parseSection := func(buf []byte) string {
		if len(buf) < 14 || buf[0] != 0x4E {
			return ""
		}
		slen := int(buf[1]&0x0F)<<8 | int(buf[2])
		if slen < 15 || 3+slen > len(buf) {
			return ""
		}
		svc := int(buf[3])<<8 | int(buf[4])
		if serviceID > 0 && svc != serviceID {
			return ""
		}
		if buf[6] != 0 { // section_number 0 = present event
			return ""
		}
		pos := 14
		end := 3 + slen - 4
		for pos+12 <= end {
			dlen := int(buf[pos+10]&0x0F)<<8 | int(buf[pos+11])
			dpos := pos + 12
			dend := dpos + dlen
			if dend > end {
				break
			}
			for dpos+2 <= dend {
				tag := buf[dpos]
				tl := int(buf[dpos+1])
				if dpos+2+tl > dend {
					break
				}
				d := buf[dpos+2 : dpos+2+tl]
				if tag == 0x4D && len(d) >= 5 {
					enl := int(d[3])
					txOff := 4 + enl
					if txOff < len(d) {
						txl := int(d[txOff])
						if txOff+1+txl <= len(d) && txl > 0 {
							decoded := decodeARIBEpisodePrefix(d[txOff+1 : txOff+1+txl])
							if tok := ExtractLeadingEpisodeToken(decoded); tok != "" {
								return tok
							}
						}
					}
				}
				dpos += 2 + tl
			}
			pos = dend
		}
		return ""
	}

	maxScan := min(n, 6*1024*1024)
	for off := syncOff; off+188 <= maxScan; off += 188 {
		pkt := tsBytes[off : off+188]
		if pkt[0] != 0x47 {
			continue
		}
		pid := (int(pkt[1]&0x1F) << 8) | int(pkt[2])
		if pid != 0x0012 {
			continue
		}
		pusi := (pkt[1] & 0x40) != 0
		afc := (pkt[3] >> 4) & 3
		if afc != 1 && afc != 3 {
			continue
		}
		pOff := 4
		if afc == 3 {
			adLen := int(pkt[4])
			pOff = 5 + adLen
		}
		if pOff >= 188 {
			continue
		}
		payload := pkt[pOff:]
		if pusi {
			if len(payload) < 1 {
				continue
			}
			ptr := int(payload[0])
			if 1+ptr > len(payload) {
				collecting = false
				sec = nil
				continue
			}
			if collecting {
				sec = append(sec, payload[1:1+ptr]...)
				if tok := parseSection(sec); tok != "" {
					return tok
				}
			}
			sec = append(sec[:0], payload[1+ptr:]...)
			collecting = true
			if tok := parseSection(sec); tok != "" {
				return tok
			}
		} else if collecting {
			sec = append(sec, payload...)
			if len(sec) > 8192 {
				collecting = false
				sec = nil
				continue
			}
			if tok := parseSection(sec); tok != "" {
				return tok
			}
		}
	}
	return ""
}

func ExtractLeadingEpisodeFromTSFile(tsPath string, serviceID int) string {
	clean := strings.TrimSpace(tsPath)
	if clean == "" {
		return ""
	}
	f, err := os.Open(clean)
	if err != nil {
		return ""
	}
	defer f.Close()
	buf := make([]byte, 6*1024*1024)
	n, _ := io.ReadFull(f, buf)
	if n <= 0 {
		return ""
	}
	return ExtractLeadingEpisodeFromTSBytes(buf[:n], serviceID)
}

func enrichEventNameWithEpisode(eventName, eventText, tsPath string, tsBytes []byte, serviceID int) string {
	ev := MergeEventNameWithEpisodeText(eventName, eventText)
	if ev == "" {
		return ""
	}
	if _, ep := ParseProgramAndEpisode(ev, ""); ep != "" {
		return ev
	}
	var eitTok string
	if len(tsBytes) > 0 {
		eitTok = ExtractLeadingEpisodeFromTSBytes(tsBytes, serviceID)
	} else if tsPath != "" {
		ext := strings.ToLower(filepath.Ext(tsPath))
		if ext == ".ts" || ext == ".m2ts" {
			eitTok = ExtractLeadingEpisodeFromTSFile(tsPath, serviceID)
		}
	}
	if eitTok != "" {
		return MergeEventNameWithEpisodeText(ev, eitTok)
	}
	return ev
}

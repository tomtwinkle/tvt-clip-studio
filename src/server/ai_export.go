package main

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type CropBox struct {
	X int
	Y int
	W int
	H int
}

func NormalizeCrop(crop map[string]any, dispW, dispH int) *CropBox {
	if crop == nil {
		return nil
	}
	getInt := func(k string) int {
		v, ok := crop[k]
		if !ok || v == nil {
			return 0
		}
		switch t := v.(type) {
		case float64:
			return int(math.Round(t))
		case int:
			return t
		case int64:
			return int(t)
		}
		return 0
	}
	x := maxInt(0, getInt("x"))
	y := maxInt(0, getInt("y"))
	w := getInt("w")
	h := getInt("h")
	if w < 16 || h < 16 {
		return nil
	}
	if x+w > dispW {
		w = dispW - x
	}
	if y+h > dispH {
		h = dispH - y
	}
	w = (w / 2) * 2
	h = (h / 2) * 2
	x = (x / 2) * 2
	y = (y / 2) * 2
	if w < 16 || h < 16 {
		return nil
	}
	return &CropBox{X: x, Y: y, W: w, H: h}
}

func runCmdArgs(exe string, args ...string) error {
	cmd := exec.Command(exe, args...)
	hideCmdWindow(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 350 {
			msg = msg[:350]
		}
		return fmt.Errorf("%s failed (%w): %s", filepath.Base(exe), err, msg)
	}
	return nil
}

func runFFmpeg(args ...string) error {
	full := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, args...)
	return runCmdArgs("ffmpeg", full...)
}

func vulkanExecutable(baseDir string) (string, string) {
	dir := filepath.Join(baseDir, "Tools", "realesrgan-ncnn-vulkan")
	exe := filepath.Join(dir, "realesrgan-ncnn-vulkan.exe")
	models := filepath.Join(dir, "models")
	if _, err := os.Stat(exe); err == nil {
		return exe, models
	}
	return "", ""
}

func runVulkanESRGAN(baseDir, inPNG, outPNG, preset string, dispW, dispH int) bool {
	exe, modelsDir := vulkanExecutable(baseDir)
	if exe == "" {
		return false
	}
	modelName := "realesr-animevideov3-x2"
	scale := "2"
	if preset == "live_ai" {
		modelName = "realesrgan-x4plus"
		scale = "4"
	}
	tmpUp := strings.TrimSuffix(outPNG, ".png") + "_up.png"
	defer os.Remove(tmpUp)

	args := []string{"-i", inPNG, "-o", tmpUp, "-n", modelName, "-s", scale, "-m", modelsDir, "-f", "png"}
	if preset == "live_ai" {
		args = append(args, "-t", "512")
	}
	if err := runCmdArgs(exe, args...); err != nil {
		logMsg("Vulkan ESRGAN skipped: %v", err)
		return false
	}
	// Resize cleanly back to exact dispW x dispH so crop coordinates match preview display coords
	if err := runFFmpeg("-i", tmpUp, "-vf", fmt.Sprintf("scale=%d:%d:flags=lanczos", dispW, dispH), "-c:v", "png", "-compression_level", "1", outPNG); err != nil {
		logMsg("Vulkan resize failed: %v", err)
		return false
	}
	_, stErr := os.Stat(outPNG)
	return stErr == nil
}

func buildStillFilterChain(preset, deintMode string, dispW, dispH int, forAI bool) string {
	var parts []string
	switch deintMode {
	case "ivtc24":
		parts = append(parts, "fieldmatch=order=auto:combmatch=full")
	case "estdif60":
		parts = append(parts, "estdif=mode=field:parity=auto:deint=all")
	case "estdif":
		parts = append(parts, "estdif=mode=frame:parity=auto:deint=all")
	case "bwdif60":
		parts = append(parts, "bwdif=mode=send_field:parity=auto:deint=all")
	case "none":
		// none
	default:
		parts = append(parts, "bwdif=mode=send_frame:parity=auto:deint=all")
	}

	if forAI {
		parts = append(parts,
			"deblock=filter=weak:block=8",
			"atadenoise=0a=0.015:0b=0.03:1a=0.015:1b=0.03:2a=0.015:2b=0.03:s=5",
			fmt.Sprintf("scale=w=%d:h=%d:in_color_matrix=bt709:in_range=tv:out_range=pc:flags=lanczos+accurate_rnd+full_chroma_int", dispW, dispH),
		)
	} else if preset == "pure" {
		parts = append(parts, fmt.Sprintf("scale=w=%d:h=%d:flags=lanczos+accurate_rnd+full_chroma_int:in_color_matrix=bt709:in_range=tv:out_range=pc", dispW, dispH))
	} else if preset == "sharp_deblock" {
		parts = append(parts,
			"deblock=filter=strong:block=8:alpha=0.12:beta=0.07:gamma=0.06:delta=0.05",
			"atadenoise=0a=0.02:0b=0.04:1a=0.02:1b=0.04:2a=0.02:2b=0.04:s=5",
			fmt.Sprintf("scale=w=%d:h=%d:flags=lanczos+accurate_rnd+full_chroma_int:in_color_matrix=bt709:in_range=tv:out_range=pc", dispW, dispH),
			"cas=strength=0.30",
		)
	} else {
		// fast_deblock or fallback
		parts = append(parts,
			"deblock=filter=strong:block=8:alpha=0.12:beta=0.07:gamma=0.06:delta=0.05",
			"atadenoise=0a=0.02:0b=0.04:1a=0.02:1b=0.04:2a=0.02:2b=0.04:s=5",
			fmt.Sprintf("scale=w=%d:h=%d:flags=lanczos+accurate_rnd+full_chroma_int:in_color_matrix=bt709:in_range=tv:out_range=pc", dispW, dispH),
		)
	}
	return strings.Join(parts, ",")
}

func extractFrameToPNG(probe MediaProbe, targetT, preMargin float64, filterChain, outPNG string) error {
	vSpec := ffmpegStreamSpec(probe, "video")
	preSS := math.Max(0, targetT-preMargin)
	relSS := math.Max(0, targetT-preSS)
	err := runFFmpeg(
		"-analyzeduration", "8000000", "-probesize", "10000000",
		"-ss", fmt.Sprintf("%.3f", preSS), "-i", probe.Path, "-ss", fmt.Sprintf("%.3f", relSS),
		"-map", vSpec, "-vf", filterChain+",format=rgb24", "-frames:v", "1", "-an", "-sn",
		"-c:v", "png", "-compression_level", "1", outPNG,
	)
	if err == nil {
		if st, sErr := os.Stat(outPNG); sErr == nil && st.Size() > 0 {
			return nil
		}
	}
	fallbackSS := math.Max(0, preSS-1.5)
	if fallbackSS == preSS && targetT > 0 {
		fallbackSS = 0
	}
	err2 := runFFmpeg(
		"-analyzeduration", "8000000", "-probesize", "10000000",
		"-ss", fmt.Sprintf("%.3f", fallbackSS), "-i", probe.Path,
		"-map", vSpec, "-vf", filterChain+",format=rgb24", "-frames:v", "1", "-an", "-sn",
		"-c:v", "png", "-compression_level", "1", outPNG,
	)
	if err2 != nil {
		return err2
	}
	if st, sErr := os.Stat(outPNG); sErr != nil || st.Size() == 0 {
		return fmt.Errorf("ffmpeg produced no frame for %s at %.3fs", filepath.Base(probe.Path), targetT)
	}
	return nil
}

func buildSceneFilenameTag(cfg StudioConfig, folderStructure, event, channel, sceneTok string, useSceneFn bool) string {
	if !useSceneFn {
		return ""
	}
	fs := ResolveEffectiveStructure(&cfg, folderStructure, nil)
	pTmp, eTmp := ParseProgramAndEpisode(event, channel)
	var bits []string
	if fs != "flat" {
		if pTmp != "" {
			bits = append(bits, pTmp)
		}
		if eTmp != "" {
			bits = append(bits, eTmp)
		}
	}
	if sceneTok != "" {
		bits = append(bits, sceneTok)
	}
	return strings.Join(bits, "_")
}

func formatStillExtAndArgs(fmtName string) (string, []string) {
	switch fmtName {
	case "webp_lossless":
		return "webp", []string{"-c:v", "libwebp", "-lossless", "1", "-compression_level", "4"}
	case "webp_q95":
		return "webp", []string{"-c:v", "libwebp", "-quality", "95", "-compression_level", "4"}
	case "jpg_q98":
		return "jpg", []string{"-c:v", "mjpeg", "-q:v", "1", "-huffman", "optimal"}
	default:
		return "png", []string{"-c:v", "png", "-compression_level", "1"}
	}
}

func grayFingerprintFromImage(img image.Image) []float32 {
	b := img.Bounds()
	fp := make([]float32, 64*36)
	for y := 0; y < 36; y++ {
		sy := b.Min.Y + (y*b.Dy())/36
		for x := 0; x < 64; x++ {
			sx := b.Min.X + (x*b.Dx())/64
			r32, g32, b32, _ := img.At(sx, sy).RGBA()
			lum := (0.2126*float64(r32>>8) + 0.7152*float64(g32>>8) + 0.0722*float64(b32>>8))
			fp[y*64+x] = float32(lum)
		}
	}
	return fp
}

var (
	autoFpMu   sync.Mutex
	lastAutoFp = make(map[string][]float32)
)

func ClearAutoFingerprints() {
	autoFpMu.Lock()
	lastAutoFp = make(map[string][]float32)
	autoFpMu.Unlock()
}

func CaptureFromTSBytes(
	baseDir string,
	tsBytes []byte,
	cfg StudioConfig,
	channel, event string,
	videoPID int,
	preset, deintMode, fmtName string,
	crop map[string]any,
	copyClipboard, isAuto bool,
	autoMode, outDirOverride string,
	organizePtr *bool,
	folderStructure string,
) (map[string]any, error) {
	t0 := time.Now()
	if preset == "" {
		preset = "anime_ai"
	}
	if deintMode == "" {
		deintMode = "bwdif"
	}
	if fmtName == "" {
		fmtName = "png"
	}

	_ = os.MkdirAll(cfg.TempDir, 0755)
	tf, err := os.CreateTemp(cfg.TempDir, "tvtlive_*.ts")
	if err != nil {
		return nil, err
	}
	tmpTS := tf.Name()
	_, wErr := tf.Write(tsBytes)
	_ = tf.Close()
	defer os.Remove(tmpTS)
	if wErr != nil {
		return nil, wErr
	}

	probe, err := ProbeMedia(tmpTS, 0, videoPID)
	if err != nil {
		return nil, err
	}
	dispW, dispH := probe.DisplayWidth, probe.DisplayHeight
	delaySec := float64(cfg.CaptureDelayMs) / 1000.0
	if delaySec < 0.05 {
		delaySec = 0.05
	}
	targetT := math.Max(0, probe.Duration-delaySec)
	vSpec := ffmpegStreamSpec(probe, "video")

	if isAuto {
		rawThumb, err := runFFmpegPipe(
			"-analyzeduration", "8000000", "-probesize", "10000000",
			"-ss", fmt.Sprintf("%.3f", math.Max(0, targetT-0.8)),
			"-i", tmpTS,
			"-ss", fmt.Sprintf("%.3f", math.Min(0.8, targetT)),
			"-map", vSpec,
			"-vf", "bwdif=mode=send_frame:parity=auto:deint=all,scale=64:36",
			"-frames:v", "1", "-an", "-sn",
			"-f", "image2pipe", "-vcodec", "png", "pipe:1",
		)
		if err == nil {
			if imFP, decErr := png.Decode(bytes.NewReader(rawThumb)); decErr == nil {
				fp := grayFingerprintFromImage(imFP)
				var meanSum float64
				for _, v := range fp {
					meanSum += float64(v)
				}
				meanLum := meanSum / float64(len(fp))
				if cfg.AutoCaptureSkipBlack && meanLum < 8.0 {
					return map[string]any{
						"ok":         true,
						"skipped":    true,
						"reason":     "black",
						"elapsedSec": math.Round(time.Since(t0).Seconds()*1000) / 1000,
					}, nil
				}
				progDir, epDir := ParseProgramAndEpisode(event, channel)
				fpKey := progDir + "/" + epDir
				autoFpMu.Lock()
				prevFP, hasPrev := lastAutoFp[fpKey]
				var skipReason string
				var madVal float64
				if hasPrev && len(prevFP) == len(fp) {
					var diffSum float64
					for i := range fp {
						diffSum += math.Abs(float64(fp[i] - prevFP[i]))
					}
					madVal = diffSum / float64(len(fp))
					if autoMode == "scene" {
						if madVal < cfg.AutoCaptureSceneThresh {
							skipReason = "no_scene_change"
						}
					} else if cfg.AutoCaptureSkipDuplicate {
						if madVal < cfg.AutoCaptureDuplicateThresh {
							skipReason = "duplicate"
						}
					}
				}
				if skipReason == "" {
					lastAutoFp[fpKey] = fp
				}
				autoFpMu.Unlock()
				if skipReason != "" {
					return map[string]any{
						"ok":         true,
						"skipped":    true,
						"reason":     skipReason,
						"mad":        math.Round(madVal*100) / 100,
						"elapsedSec": math.Round(time.Since(t0).Seconds()*1000) / 1000,
					}, nil
				}
			}
		}
	}

	useAI := preset == "anime_ai" || preset == "live_ai"
	cropBox := NormalizeCrop(crop, dispW, dispH)
	ext, encArgs := formatStillExtAndArgs(fmtName)

	tmpWorkDir, err := os.MkdirTemp(cfg.TempDir, "tvtcap_")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpWorkDir)

	basePNG := filepath.Join(tmpWorkDir, "base.png")
	workPNG := basePNG
	if useAI {
		// Decode at native src resolution for ESRGAN, then resize cleanly to dispW x dispH
		chainAI := buildStillFilterChain(preset, deintMode, probe.SrcWidth, probe.SrcHeight, true)
		if err := extractFrameToPNG(probe, targetT, 1.5, chainAI, basePNG); err != nil {
			return nil, err
		}
		aiPNG := filepath.Join(tmpWorkDir, "ai.png")
		if runVulkanESRGAN(baseDir, basePNG, aiPNG, preset, dispW, dispH) {
			workPNG = aiPNG
		} else {
			useAI = false
		}
	}
	if !useAI {
		chainCPU := buildStillFilterChain(preset, deintMode, dispW, dispH, false)
		if err := extractFrameToPNG(probe, targetT, 1.5, chainCPU, workPNG); err != nil {
			return nil, err
		}
	}

	finalWorkPNG := workPNG
	if cropBox != nil {
		croppedPNG := filepath.Join(tmpWorkDir, "cropped.png")
		if err := runFFmpeg("-i", workPNG, "-vf", fmt.Sprintf("crop=%d:%d:%d:%d", cropBox.W, cropBox.H, cropBox.X, cropBox.Y), "-c:v", "png", "-compression_level", "1", croppedPNG); err != nil {
			return nil, err
		}
		finalWorkPNG = croppedPNG
	}

	rawImgBytes, err := os.ReadFile(finalWorkPNG)
	if err != nil {
		return nil, err
	}
	decImg, _, err := image.Decode(bytes.NewReader(rawImgBytes))
	if err != nil {
		return nil, err
	}
	outW, outH := decImg.Bounds().Dx(), decImg.Bounds().Dy()

	useEmbed := cfg.EmbedSearchMetadata
	sceneInfo := AnalyzeStillScene(decImg, cropBox != nil, preset, false, event, "通常カット")
	var metaVal *StillMetadata
	if useEmbed {
		m := BuildStillMetadata(channel, event, time.Now().In(time.Local), outW, outH, &sceneInfo, "", nil, nil, true, "")
		metaVal = &m
	}
	fs := ResolveEffectiveStructure(&cfg, folderStructure, organizePtr)
	sceneTok := SanitizeFilename(sceneInfo.CutType)
	if metaVal != nil && metaVal.SceneFilenameTag != "" {
		sceneTok = metaVal.SceneFilenameTag
	}
	fnTag := ""
	if cfg.IncludeSceneInFilename {
		pTmp, eTmp := ParseProgramAndEpisode(event, channel)
		var bits []string
		if fs != "flat" {
			if pTmp != "" {
				bits = append(bits, pTmp)
			}
			if eTmp != "" {
				bits = append(bits, eTmp)
			}
		}
		if sceneTok != "" {
			bits = append(bits, sceneTok)
		}
		fnTag = strings.Join(bits, "_")
	}

	outDir := strings.TrimSpace(outDirOverride)
	if outDir == "" {
		outDir = cfg.StillOutputDir
	}
	outPath, err := BuildOutputPath(outDir, ext, channel, event, fnTag, organizePtr, folderStructure, &cfg, sceneTok)
	if err != nil {
		return nil, err
	}
	if ext == "png" {
		if metaVal != nil {
			rawImgBytes = EmbedPNGMetadata(rawImgBytes, *metaVal)
		}
		if err := os.WriteFile(outPath, rawImgBytes, 0644); err != nil {
			return nil, err
		}
	} else {
		convArgs := append([]string{"-i", finalWorkPNG}, encArgs...)
		convArgs = append(convArgs, outPath)
		if err := runFFmpeg(convArgs...); err != nil {
			return nil, err
		}
		if metaVal != nil {
			_ = EmbedMetadataOnFile(outPath, ext, *metaVal)
		}
	}
	if metaVal != nil {
		_ = os.Chtimes(outPath, metaVal.DT, metaVal.DT)
	}

	clipOK := false
	if copyClipboard && !isAuto {
		clipOK = CopyImageToClipboard(decImg)
	}
	stOut, _ := os.Stat(outPath)
	var sz int64
	if stOut != nil {
		sz = stOut.Size()
	}
	progDir, epDir := ParseProgramAndEpisode(event, channel)
	cutTags := []string{}
	metaText := ""
	capTimeStr := time.Now().Format("2006-01-02 15:04:05")
	if metaVal != nil {
		cutTags = metaVal.CutTags
		metaText = metaVal.Description
		capTimeStr = metaVal.DT.Format("2006-01-02 15:04:05")
	}
	res := map[string]any{
		"ok":               true,
		"skipped":          false,
		"path":             outPath,
		"folder":           filepath.Dir(outPath),
		"program":          progDir,
		"episode":          epDir,
		"filename":         filepath.Base(outPath),
		"width":            outW,
		"height":           outH,
		"sizeBytes":        sz,
		"preset":           preset,
		"clipboardCopied":  clipOK,
		"metadataEmbedded": metaVal != nil,
		"metadataText":     metaText,
		"capturedAt":       capTimeStr,
		"sceneTags":        cutTags,
		"sceneCut":         sceneInfo.CutType,
		"isAuto":           isAuto,
		"elapsedSec":       math.Round(time.Since(t0).Seconds()*1000) / 1000,
		"kind":             "image",
	}
	if metaVal != nil {
		res["_aiJob"] = AIEnrichJob{
			FilePath:       outPath,
			Ext:            ext,
			Channel:        channel,
			Event:          event,
			DT:             metaVal.DT,
			Width:          outW,
			Height:         outH,
			CutType:        sceneInfo.CutType,
			BaseVisualTags: append([]string{}, sceneInfo.VisualTags...),
			IsLive:         true,
		}
	}
	return res, nil
}

func ExportStill(
	baseDir string,
	probe MediaProbe,
	cfg StudioConfig,
	channel, event string,
	t float64,
	deint, fmtName string,
	crop map[string]any,
	burnSubtitles, copyClipboard bool,
	burstCount int,
	outDirOverride, enhancePreset, folderStructure, capturedAt, sceneNote, sceneTagsRaw string,
	sceneTagsList []string,
	embedMetadataPtr, includeScenePtr *bool,
) (map[string]any, error) {
	t0 := time.Now()
	preset := enhancePreset
	if preset == "" {
		preset = cfg.CapturePreset
	}
	if preset == "" {
		preset = "fast_deblock"
	}
	if deint == "" {
		deint = "bwdif60"
	}
	if fmtName == "" {
		fmtName = "png"
	}
	if burstCount < 1 {
		burstCount = 1
	}

	dur := math.Max(0.05, probe.Duration)
	if t < 0 {
		t = 0
	} else if t > dur-0.01 {
		t = math.Max(0, dur-0.01)
	}
	dispW, dispH := probe.DisplayWidth, probe.DisplayHeight
	cropBox := NormalizeCrop(crop, dispW, dispH)
	vSpec := ffmpegStreamSpec(probe, "video")
	sSpec := ""
	if probe.SubtitleStreamIndex != nil {
		sSpec = ffmpegStreamSpec(probe, "subtitle")
	}

	useEmbed := cfg.EmbedSearchMetadata
	if embedMetadataPtr != nil {
		useEmbed = *embedMetadataPtr
	}
	useSceneFn := cfg.IncludeSceneInFilename
	if includeScenePtr != nil {
		useSceneFn = *includeScenePtr
	}
	userTags := append([]string{}, sceneTagsList...)
	if sceneTagsRaw != "" {
		for _, tg := range splitSceneTags(sceneTagsRaw) {
			userTags = append(userTags, tg)
		}
	}

	outDir := strings.TrimSpace(outDirOverride)
	if outDir == "" {
		outDir = cfg.StillOutputDir
	}
	ext, encArgs := formatStillExtAndArgs(fmtName)
	useAI := (preset == "anime_ai" || preset == "live_ai") && burstCount <= 1 && !burnSubtitles

	var savedPaths []string
	var primaryPath string
	var outW, outH int

	if burstCount <= 1 && !burnSubtitles {
		tmpWorkDir, err := os.MkdirTemp(cfg.TempDir, "tvtstill_")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(tmpWorkDir)

		basePNG := filepath.Join(tmpWorkDir, "base.png")
		workPNG := basePNG

		if useAI {
			chainAI := buildStillFilterChain(preset, deint, probe.SrcWidth, probe.SrcHeight, true)
			if err := extractFrameToPNG(probe, t, 2.0, chainAI, basePNG); err != nil {
				return nil, err
			}
			aiPNG := filepath.Join(tmpWorkDir, "ai.png")
			if runVulkanESRGAN(baseDir, basePNG, aiPNG, preset, dispW, dispH) {
				workPNG = aiPNG
			} else {
				useAI = false
			}
		}
		if !useAI {
			chainCPU := buildStillFilterChain(preset, deint, dispW, dispH, false)
			if err := extractFrameToPNG(probe, t, 2.0, chainCPU, workPNG); err != nil {
				return nil, err
			}
		}
		if cropBox != nil {
			croppedPNG := filepath.Join(tmpWorkDir, "cropped.png")
			if err := runFFmpeg("-i", workPNG, "-vf", fmt.Sprintf("crop=%d:%d:%d:%d", cropBox.W, cropBox.H, cropBox.X, cropBox.Y), "-c:v", "png", "-compression_level", "1", croppedPNG); err != nil {
				return nil, err
			}
			workPNG = croppedPNG
		}

		rawPNG, err := os.ReadFile(workPNG)
		if err != nil {
			return nil, err
		}
		decImg, _, err := image.Decode(bytes.NewReader(rawPNG))
		if err != nil {
			return nil, err
		}
		outW, outH = decImg.Bounds().Dx(), decImg.Bounds().Dy()
		dt := ResolveCaptureDateTime(capturedAt, &t, dur)
		sceneInfo := AnalyzeStillScene(decImg, cropBox != nil, preset, false, event, "通常カット")
		var metaVal *StillMetadata
		if useEmbed {
			m := BuildStillMetadata(channel, event, dt, outW, outH, &sceneInfo, sceneNote, userTags, &t, false, "")
			metaVal = &m
		}
		sceneTok := SanitizeFilename(sceneInfo.CutType)
		if metaVal != nil && metaVal.SceneFilenameTag != "" {
			sceneTok = metaVal.SceneFilenameTag
		}
		fnTag := buildSceneFilenameTag(cfg, folderStructure, event, channel, sceneTok, useSceneFn)
		outPath, err := BuildOutputPath(outDir, ext, channel, event, fnTag, nil, folderStructure, &cfg, sceneTok)
		if err != nil {
			return nil, err
		}
		if ext == "png" {
			if metaVal != nil {
				rawPNG = EmbedPNGMetadata(rawPNG, *metaVal)
			}
			if err := os.WriteFile(outPath, rawPNG, 0644); err != nil {
				return nil, err
			}
		} else {
			convArgs := append([]string{"-i", workPNG}, encArgs...)
			convArgs = append(convArgs, outPath)
			if err := runFFmpeg(convArgs...); err != nil {
				return nil, err
			}
			if metaVal != nil {
				_ = EmbedMetadataOnFile(outPath, ext, *metaVal)
			}
		}
		if metaVal != nil {
			_ = os.Chtimes(outPath, metaVal.DT, metaVal.DT)
		}
		primaryPath = outPath
		savedPaths = []string{outPath}

		clipOK := false
		if copyClipboard {
			clipOK = CopyImageToClipboard(decImg)
		}
		stOut, _ := os.Stat(outPath)
		var sz int64
		if stOut != nil {
			sz = stOut.Size()
		}
		progDir, epDir := ParseProgramAndEpisode(event, channel)
		cutTags := []string{}
		metaText := ""
		capTimeStr := dt.Format("2006-01-02 15:04:05")
		if metaVal != nil {
			cutTags = metaVal.CutTags
			metaText = metaVal.Description
			capTimeStr = metaVal.DT.Format("2006-01-02 15:04:05")
		}
		res := map[string]any{
			"ok":               true,
			"path":             outPath,
			"paths":            savedPaths,
			"folder":           filepath.Dir(outPath),
			"program":          progDir,
			"episode":          epDir,
			"filename":         filepath.Base(outPath),
			"width":            outW,
			"height":           outH,
			"sizeBytes":        sz,
			"preset":           preset,
			"clipboardCopied":  clipOK,
			"metadataEmbedded": metaVal != nil,
			"metadataText":     metaText,
			"capturedAt":       capTimeStr,
			"sceneTags":        cutTags,
			"sceneCut":         sceneInfo.CutType,
			"elapsedSec":       math.Round(time.Since(t0).Seconds()*1000) / 1000,
			"kind":             "image",
		}
		if metaVal != nil {
			tVal := t
			res["_aiJob"] = AIEnrichJob{
				FilePath:       outPath,
				Ext:            ext,
				Channel:        channel,
				Event:          event,
				DT:             metaVal.DT,
				Width:          outW,
				Height:         outH,
				CutType:        sceneInfo.CutType,
				SceneNote:      sceneNote,
				BaseVisualTags: append([]string{}, sceneInfo.VisualTags...),
				UserTags:       append([]string{}, userTags...),
				TimeSec:        &tVal,
			}
		}
		return res, nil
	}

	// Burst or subtitle-burn FFmpeg path
	effFPS := DeintEffectiveFPS(probe.FPS, deint, true)
	preSS := math.Max(0, t-2.0)
	relSS := math.Max(0, t-preSS)
	if burstCount > 1 {
		halfDur := (float64(burstCount-1) / 2.0) / math.Max(1.0, effFPS)
		targetStart := math.Max(0, t-halfDur)
		preSS = math.Max(0, targetStart-2.0)
		relSS = math.Max(0, targetStart-preSS)
	}
	chain := buildStillFilterChain(preset, deint, dispW, dispH, false)
	var filterArgs []string
	if burnSubtitles && sSpec != "" {
		fc := fmt.Sprintf("[%s]%s[v];[%s]scale=%d:%d[s];[v][s]overlay=shortest=0:eof_action=pass", vSpec, chain, sSpec, dispW, dispH)
		if cropBox != nil {
			fc += fmt.Sprintf(",crop=%d:%d:%d:%d", cropBox.W, cropBox.H, cropBox.X, cropBox.Y)
		}
		fc += ",format=rgb24[out]"
		filterArgs = []string{"-filter_complex", fc, "-map", "[out]"}
	} else {
		vf := chain
		if cropBox != nil {
			vf += fmt.Sprintf(",crop=%d:%d:%d:%d", cropBox.W, cropBox.H, cropBox.X, cropBox.Y)
		}
		vf += ",format=rgb24"
		filterArgs = []string{"-map", vSpec, "-vf", vf}
	}

	if burstCount <= 1 {
		sceneTok := "通常カット"
		if burnSubtitles {
			sceneTok = "字幕"
		}
		if len(userTags) > 0 {
			sceneTok = userTags[0]
		}
		sceneTok = SanitizeFilename(sceneTok)
		fnTag := buildSceneFilenameTag(cfg, folderStructure, event, channel, sceneTok, useSceneFn)
		outPath, err := BuildOutputPath(outDir, ext, channel, event, fnTag, nil, folderStructure, &cfg, sceneTok)
		if err != nil {
			return nil, err
		}
		args := []string{
			"-analyzeduration", "8000000", "-probesize", "10000000",
			"-ss", fmt.Sprintf("%.3f", preSS), "-i", probe.Path, "-ss", fmt.Sprintf("%.3f", relSS),
		}
		args = append(args, filterArgs...)
		args = append(args, "-frames:v", "1", "-an", "-sn")
		args = append(args, encArgs...)
		args = append(args, outPath)
		err = runFFmpeg(args...)
		if stOut, sErr := os.Stat(outPath); err != nil || sErr != nil || stOut.Size() == 0 {
			fbSS := math.Max(0, preSS-1.5)
			if fbSS == preSS && t > 0 {
				fbSS = 0
			}
			fbArgs := []string{
				"-analyzeduration", "8000000", "-probesize", "10000000",
				"-ss", fmt.Sprintf("%.3f", fbSS), "-i", probe.Path,
			}
			fbArgs = append(fbArgs, filterArgs...)
			fbArgs = append(fbArgs, "-frames:v", "1", "-an", "-sn")
			fbArgs = append(fbArgs, encArgs...)
			fbArgs = append(fbArgs, outPath)
			if err2 := runFFmpeg(fbArgs...); err2 != nil {
				return nil, err2
			}
		}
		savedPaths = []string{outPath}
		primaryPath = outPath
	} else {
		basePath, err := BuildOutputPath(outDir, ext, channel, event, "burst", nil, folderStructure, &cfg, "")
		if err != nil {
			return nil, err
		}
		stem := strings.TrimSuffix(filepath.Base(basePath), filepath.Ext(basePath))
		pattern := filepath.Join(filepath.Dir(basePath), stem+"_%02d."+ext)
		args := []string{
			"-analyzeduration", "8000000", "-probesize", "10000000",
			"-ss", fmt.Sprintf("%.3f", preSS), "-i", probe.Path, "-ss", fmt.Sprintf("%.3f", relSS),
		}
		args = append(args, filterArgs...)
		args = append(args, "-frames:v", strconv.Itoa(burstCount), "-an", "-sn")
		args = append(args, encArgs...)
		args = append(args, pattern)
		if err := runFFmpeg(args...); err != nil {
			return nil, err
		}
		matches, _ := filepath.Glob(filepath.Join(filepath.Dir(basePath), stem+"_*."+ext))
		sort.Strings(matches)
		if len(matches) == 0 {
			return nil, errors.New("burst export produced no files")
		}
		savedPaths = matches
		primaryPath = savedPaths[len(savedPaths)/2]
	}

	dtBase := ResolveCaptureDateTime(capturedAt, &t, dur)
	metaText := ""
	var allSceneTags []string
	if useEmbed {
		for idx, sp := range savedPaths {
			raw, rErr := os.ReadFile(sp)
			if rErr != nil {
				continue
			}
			var decImg image.Image
			if im, _, dErr := image.Decode(bytes.NewReader(raw)); dErr == nil {
				decImg = im
			}
			w, h := dispW, dispH
			if decImg != nil {
				w, h = decImg.Bounds().Dx(), decImg.Bounds().Dy()
			}
			scInfo := AnalyzeStillScene(decImg, cropBox != nil, preset, burnSubtitles, event, "通常カット")
			m := BuildStillMetadata(channel, event, dtBase, w, h, &scInfo, sceneNote, userTags, &t, false, "")
			if idx == len(savedPaths)/2 || metaText == "" {
				metaText = m.Description
				allSceneTags = append([]string{}, m.CutTags...)
			}
			_ = EmbedMetadataOnFile(sp, ext, m)
		}
	}

	outW, outH = dispW, dispH
	if rawP, rErr := os.ReadFile(primaryPath); rErr == nil {
		if im, _, dErr := image.Decode(bytes.NewReader(rawP)); dErr == nil {
			outW, outH = im.Bounds().Dx(), im.Bounds().Dy()
		}
	}
	clipOK := false
	if copyClipboard {
		clipOK = CopyImageFileToClipboard(primaryPath)
	}
	stOut, _ := os.Stat(primaryPath)
	var sz int64
	if stOut != nil {
		sz = stOut.Size()
	}
	progDir, epDir := ParseProgramAndEpisode(event, channel)
	res := map[string]any{
		"ok":               true,
		"path":             primaryPath,
		"paths":            savedPaths,
		"folder":           filepath.Dir(primaryPath),
		"program":          progDir,
		"episode":          epDir,
		"filename":         filepath.Base(primaryPath),
		"width":            outW,
		"height":           outH,
		"sizeBytes":        sz,
		"clipboardCopied":  clipOK,
		"metadataEmbedded": useEmbed,
		"metadataText":     metaText,
		"capturedAt":       dtBase.Format("2006-01-02 15:04:05"),
		"sceneTags":        allSceneTags,
		"sceneCut":         "通常カット",
		"elapsedSec":       math.Round(time.Since(t0).Seconds()*1000) / 1000,
		"kind":             "image",
	}
	if useEmbed && burstCount <= 1 {
		tVal := t
		scInfo := AnalyzeStillScene(nil, cropBox != nil, preset, burnSubtitles, event, "通常カット")
		res["_aiJob"] = AIEnrichJob{
			FilePath:       primaryPath,
			Ext:            ext,
			Channel:        channel,
			Event:          event,
			DT:             dtBase,
			Width:          outW,
			Height:         outH,
			CutType:        scInfo.CutType,
			SceneNote:      sceneNote,
			BaseVisualTags: append([]string{}, scInfo.VisualTags...),
			UserTags:       append([]string{}, userTags...),
			TimeSec:        &tVal,
		}
	}
	return res, nil
}

func subsampleFrames(frames []string, srcFPS, dstFPS int) []string {
	if dstFPS >= srcFPS || len(frames) <= 2 {
		return frames
	}
	cnt := int(math.Round(float64(len(frames)) * float64(dstFPS) / float64(srcFPS)))
	if cnt < 2 {
		cnt = 2
	}
	if cnt >= len(frames) {
		return frames
	}
	out := make([]string, 0, cnt)
	lastIdx := -1
	for i := 0; i < cnt; i++ {
		idx := int(math.Round(float64(i) * float64(len(frames)-1) / float64(cnt-1)))
		if idx > lastIdx {
			out = append(out, frames[idx])
			lastIdx = idx
		}
	}
	return out
}

func enforceXGIFLimits(frames []string, fps, targetW, targetH int, boomerang bool, maxSizeMB float64, xCompat bool) ([]string, int, int, int, int, float64) {
	calcOutFrames := func(n int) int {
		if boomerang && n > 2 {
			return 2*n - 2
		}
		return n
	}
	if !xCompat || len(frames) == 0 {
		return frames, fps, targetW, targetH, calcOutFrames(len(frames)), maxSizeMB
	}

	// Standard GIF89a compatibility guardrails:
	// - Max dimensions: 1280x1080 (keep aspect ratio & even pixels)
	// - Max frames: 350 total output frames
	// - Max pixels: 300M total pixels (use 290M for safety margin)
	// - Max file size: 15 MB (use 14.8 MB target for headroom)
	// - Max rate: 50 fps
	adjW := targetW
	adjH := targetH
	if adjW > 1280 {
		adjH = maxInt(2, (int(math.Round(float64(1280)*float64(adjH)/float64(maxInt(1, adjW))))/2)*2)
		adjW = 1280
	}
	if adjH > 1080 {
		adjW = maxInt(120, (int(math.Round(float64(1080)*float64(adjW)/float64(maxInt(1, adjH))))/2)*2)
		adjH = 1080
	}

	adjFPS := minInt(50, maxInt(1, fps))
	adjFrames := subsampleFrames(frames, fps, adjFPS)
	maxIn := 350
	if boomerang {
		maxIn = 175 // 2*175 - 2 = 348 <= 350
	}
	if len(adjFrames) > maxIn {
		origN := len(adjFrames)
		sampled := make([]string, 0, maxIn)
		lastIdx := -1
		for i := 0; i < maxIn; i++ {
			idx := int(math.Round(float64(i) * float64(origN-1) / float64(maxIn-1)))
			if idx > lastIdx {
				sampled = append(sampled, adjFrames[idx])
				lastIdx = idx
			}
		}
		adjFrames = sampled
		adjFPS = maxInt(1, int(math.Round(float64(adjFPS)*float64(len(adjFrames))/float64(origN))))
	}

	totalOut := calcOutFrames(len(adjFrames))
	const maxTotalPixels int64 = 290_000_000
	if int64(adjW)*int64(adjH)*int64(totalOut) > maxTotalPixels {
		scale := math.Sqrt(float64(maxTotalPixels) / float64(int64(adjW)*int64(adjH)*int64(totalOut)))
		newW := maxInt(120, (int(float64(adjW)*scale)/2)*2)
		newH := maxInt(2, (int(math.Round(float64(newW)*float64(adjH)/float64(maxInt(1, adjW))))/2)*2)
		for int64(newW)*int64(newH)*int64(totalOut) > maxTotalPixels && newW > 120 {
			newW -= 2
			newH = maxInt(2, (int(math.Round(float64(newW)*float64(adjH)/float64(maxInt(1, adjW))))/2)*2)
		}
		adjW, adjH = newW, newH
	}

	effMaxMB := maxSizeMB
	if effMaxMB <= 0 || effMaxMB > 14.8 {
		effMaxMB = 14.8
	}
	return adjFrames, adjFPS, adjW, adjH, totalOut, effMaxMB
}

func runGifskiEncode(gifskiExe string, frames []string, fpsVal, qualityVal, widthVal int, outPath string, boomerang, useExtra bool, lossyQ, motionQ *int) (int64, error) {
	args := []string{
		"--quiet", "--no-sort",
		"-r", strconv.Itoa(maxInt(1, fpsVal)),
		"-Q", strconv.Itoa(maxInt(1, minInt(100, qualityVal))),
		"-W", strconv.Itoa(maxInt(120, widthVal)),
	}
	if useExtra {
		args = append(args, "--extra")
	}
	if lossyQ != nil {
		args = append(args, "--lossy-quality", strconv.Itoa(maxInt(1, minInt(100, *lossyQ))))
	}
	if motionQ != nil {
		args = append(args, "--motion-quality", strconv.Itoa(maxInt(1, minInt(100, *motionQ))))
	}
	if boomerang {
		args = append(args, "--bounce")
	}
	args = append(args, "-o", outPath)
	args = append(args, frames...)
	if err := runCmdArgs(gifskiExe, args...); err != nil {
		return 0, err
	}
	st, err := os.Stat(outPath)
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

type gifCompMeta struct {
	sizeBytes         int64
	originalSizeBytes int64
	compressed        bool
	fitsLimit         bool
	finalWidth        int
	finalFps          int
	finalQuality      int
}

func compressFramesToGifski(gifskiExe string, frames []string, srcFPS, quality, targetW int, outPath string, boomerang bool, compressLevel string, maxSizeMB float64) (gifCompMeta, error) {
	q0 := quality
	var lq0, mq0 *int
	extra0 := true
	switch compressLevel {
	case "high":
		q0 = minInt(quality, 80)
		lVal, mVal := minInt(quality, 68), minInt(quality, 72)
		lq0, mq0 = &lVal, &mVal
		extra0 = false
	case "balanced":
		q0 = minInt(quality, 90)
		lVal, mVal := minInt(quality, 85), minInt(quality, 88)
		lq0, mq0 = &lVal, &mVal
		extra0 = false
	}
	curW, curFPS, curQ := targetW, srcFPS, q0
	sz, err := runGifskiEncode(gifskiExe, frames, curFPS, curQ, curW, outPath, boomerang, extra0, lq0, mq0)
	if err != nil {
		return gifCompMeta{}, err
	}
	initSz := sz
	var limitBytes int64
	if maxSizeMB > 0 {
		limitBytes = int64(maxSizeMB * 1000000.0 * 0.985)
	}
	if limitBytes <= 0 || sz <= limitBytes {
		return gifCompMeta{
			sizeBytes:         sz,
			originalSizeBytes: initSz,
			compressed:        compressLevel != "none",
			fitsLimit:         limitBytes <= 0 || sz <= limitBytes,
			finalWidth:        curW,
			finalFps:          curFPS,
			finalQuality:      curQ,
		}, nil
	}

	type passCand struct{ fps, w, q, lq, mq int }
	cands := []passCand{
		{srcFPS, targetW, 80, 72, 76},
		{srcFPS, targetW, 66, 56, 62},
		{srcFPS, targetW, 54, 44, 50},
	}
	ratio := float64(sz) / float64(maxInt64(1, limitBytes))
	if ratio > 1.8 {
		cands = cands[2:]
	}
	scaleRatio := math.Min(0.82, math.Max(0.42, math.Pow(float64(limitBytes)/float64(maxInt64(1, sz)), 0.52)))
	estW := maxInt(320, (int(float64(targetW)*scaleRatio)/2)*2)
	if estW < targetW {
		cands = append(cands, passCand{srcFPS, estW, 68, 58, 64}, passCand{srcFPS, estW, 54, 42, 48})
	}
	lowW := maxInt(240, (minInt(estW, int(float64(targetW)*0.55))/2)*2)
	cands = append(cands,
		passCand{maxInt(5, minInt(srcFPS, 15)), minInt(targetW, estW), 58, 46, 54},
		passCand{maxInt(5, minInt(srcFPS, 12)), minInt(targetW, lowW), 52, 40, 46},
		passCand{maxInt(5, minInt(srcFPS, 10)), minInt(targetW, maxInt(240, ((lowW*3/4)/2)*2)), 45, 32, 38},
		passCand{maxInt(5, minInt(srcFPS, 8)), minInt(targetW, 240), 38, 25, 30},
	)
	for idx, c := range cands {
		if idx >= 7 {
			break
		}
		sub := subsampleFrames(frames, srcFPS, c.fps)
		curFPS, curW, curQ = c.fps, c.w, c.q
		lq, mq := c.lq, c.mq
		sz, err = runGifskiEncode(gifskiExe, sub, curFPS, curQ, curW, outPath, boomerang, false, &lq, &mq)
		if err != nil {
			return gifCompMeta{}, err
		}
		if sz <= limitBytes {
			break
		}
	}
	return gifCompMeta{
		sizeBytes:         sz,
		originalSizeBytes: initSz,
		compressed:        true,
		fitsLimit:         sz <= limitBytes,
		finalWidth:        curW,
		finalFps:          curFPS,
		finalQuality:      curQ,
	}, nil
}

func stageNumberedPNGs(tmpDir string, framesList []string, prefix string) (string, error) {
	for i, srcP := range framesList {
		dstP := filepath.Join(tmpDir, fmt.Sprintf("%s%06d.png", prefix, i+1))
		if err := os.Link(srcP, dstP); err != nil {
			raw, rErr := os.ReadFile(srcP)
			if rErr != nil {
				return "", rErr
			}
			if wErr := os.WriteFile(dstP, raw, 0644); wErr != nil {
				return "", wErr
			}
		}
	}
	return filepath.Join(tmpDir, prefix+"%06d.png"), nil
}

func compressFramesToFFmpegPalette(tmpDir string, frames []string, srcFPS, targetW int, outPath string, boomerang bool, compressLevel string, maxSizeMB float64) (gifCompMeta, error) {
	bnc := ""
	if boomerang {
		bnc = ",split[f1][f2];[f2]reverse[rev];[f1][rev]concat=n=2:v=1:a=0"
	}
	runPal := func(idxPass, fpsC, wC, colorsC int, ditherC string) (int64, error) {
		sub := subsampleFrames(frames, srcFPS, fpsC)
		pat, err := stageNumberedPNGs(tmpDir, sub, fmt.Sprintf("pal%d_", idxPass))
		if err != nil {
			return 0, err
		}
		fc := fmt.Sprintf("[0:v]scale=%d:-2:flags=lanczos%s,split[a][b];[a]palettegen=max_colors=%d:stats_mode=diff[pal];[b][pal]paletteuse=dither=%s:diff_mode=rectangle[out]", wC, bnc, colorsC, ditherC)
		if err := runFFmpeg("-framerate", strconv.Itoa(fpsC), "-i", pat, "-filter_complex", fc, "-map", "[out]", "-loop", "0", outPath); err != nil {
			return 0, err
		}
		st, err := os.Stat(outPath)
		if err != nil {
			return 0, err
		}
		return st.Size(), nil
	}

	curFPS, curW, curColors, curDither := srcFPS, targetW, 256, "sierra2_4a"
	switch compressLevel {
	case "high":
		curColors, curDither = 128, "bayer:bayer_scale=3"
	case "balanced":
		curColors, curDither = 192, "sierra2_4a"
	}
	sz, err := runPal(0, curFPS, curW, curColors, curDither)
	if err != nil {
		return gifCompMeta{}, err
	}
	initSz := sz
	var limitBytes int64
	if maxSizeMB > 0 {
		limitBytes = int64(maxSizeMB * 1000000.0 * 0.985)
	}
	if limitBytes <= 0 || sz <= limitBytes {
		return gifCompMeta{sz, initSz, compressLevel != "none", limitBytes <= 0 || sz <= limitBytes, curW, curFPS, curColors}, nil
	}

	scaleRatio := math.Min(0.8, math.Max(0.42, math.Pow(float64(limitBytes)/float64(maxInt64(1, sz)), 0.52)))
	estW := maxInt(320, (int(float64(targetW)*scaleRatio)/2)*2)
	lowW := maxInt(240, (minInt(estW, int(float64(targetW)*0.55))/2)*2)
	type palPass struct {
		fps, w, colors int
		dither         string
	}
	passes := []palPass{
		{srcFPS, targetW, 128, "bayer:bayer_scale=4"},
		{srcFPS, estW, 128, "bayer:bayer_scale=4"},
		{maxInt(5, minInt(srcFPS, 15)), estW, 96, "bayer:bayer_scale=5"},
		{maxInt(5, minInt(srcFPS, 12)), lowW, 64, "bayer:bayer_scale=5"},
		{maxInt(5, minInt(srcFPS, 10)), maxInt(240, ((lowW*3/4)/2)*2), 64, "none"},
		{maxInt(5, minInt(srcFPS, 8)), 240, 48, "none"},
	}
	for pIdx, p := range passes {
		curFPS, curW, curColors = p.fps, minInt(targetW, p.w), p.colors
		sz, err = runPal(pIdx+1, curFPS, curW, curColors, p.dither)
		if err != nil {
			return gifCompMeta{}, err
		}
		if sz <= limitBytes {
			break
		}
	}
	return gifCompMeta{sz, initSz, true, sz <= limitBytes, curW, curFPS, curColors}, nil
}

type GifSegment struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
}

func ExportGIF(
	baseDir string,
	probe MediaProbe,
	cfg StudioConfig,
	channel, event string,
	start, end float64,
	encoder, deint string,
	fps, width, quality int,
	speed float64,
	boomerang bool,
	crop map[string]any,
	burnSubtitles bool,
	outDirOverride, folderStructure string,
	segments []GifSegment,
	compressLevel string,
	maxSizeMB float64,
	capturedAt string,
	xCompatible bool,
) (map[string]any, error) {
	t0 := time.Now()
	if encoder == "" {
		encoder = "gifski"
	}
	if deint == "" {
		deint = "ivtc24"
	}
	dur := math.Max(0.2, probe.Duration)

	var normSegs [][2]float64
	for i, seg := range segments {
		if i >= 20 {
			break
		}
		s0 := math.Max(0, math.Min(dur-0.05, seg.Start))
		e0 := math.Max(s0+0.04, math.Min(dur, seg.End))
		normSegs = append(normSegs, [2]float64{s0, e0})
	}
	if len(normSegs) == 0 {
		s0 := math.Max(0, math.Min(dur-0.1, start))
		e0 := math.Max(s0+0.1, math.Min(dur, end))
		normSegs = [][2]float64{{s0, e0}}
	}
	start, end = normSegs[0][0], normSegs[0][1]

	fps = maxInt(5, minInt(60, fps))
	width = maxInt(120, minInt(1920, width))
	quality = maxInt(1, minInt(100, quality))
	if speed < 0.25 {
		speed = 0.25
	} else if speed > 4.0 {
		speed = 4.0
	}
	if maxSizeMB < 0 {
		maxSizeMB = 0
	}
	if compressLevel != "none" && compressLevel != "balanced" && compressLevel != "high" {
		compressLevel = "balanced"
	}

	dispW, dispH := probe.DisplayWidth, probe.DisplayHeight
	cropBox := NormalizeCrop(crop, dispW, dispH)
	var targetW, targetH int
	if cropBox != nil {
		targetW = minInt(width, cropBox.W)
		targetH = int(math.Round(float64(targetW)*float64(cropBox.H)/float64(cropBox.W)/2.0)) * 2
	} else {
		targetW = width
		targetH = int(math.Round(float64(targetW)*float64(dispH)/float64(dispW)/2.0)) * 2
	}
	targetW = (targetW / 2) * 2
	targetH = maxInt(2, targetH)

	vSpec := ffmpegStreamSpec(probe, "video")
	sSpec := ""
	if probe.SubtitleStreamIndex != nil {
		sSpec = ffmpegStreamSpec(probe, "subtitle")
	}
	deintFlt := BuildFFmpegDeintFilter(deint)
	chain := fmt.Sprintf("%s,zscale=w=%d:h=%d:f=lanczos:matrixin=709:primariesin=709:transferin=709:matrix=709:primaries=709:transfer=709", deintFlt, dispW, dispH)
	sampleFps := float64(fps) / speed
	var tailOps []string
	if cropBox != nil {
		tailOps = append(tailOps, fmt.Sprintf("crop=%d:%d:%d:%d", cropBox.W, cropBox.H, cropBox.X, cropBox.Y))
	}
	tailOps = append(tailOps, fmt.Sprintf("fps=%.6f", sampleFps), fmt.Sprintf("zscale=w=%d:h=%d:f=lanczos", targetW, targetH))
	tailStr := "," + strings.Join(tailOps, ",")

	baseFC := fmt.Sprintf("[%s]%s%s", vSpec, chain, tailStr)
	if burnSubtitles && sSpec != "" {
		baseFC = fmt.Sprintf("[%s]%s[v];[%s]scale=%d:%d[s];[v][s]overlay=shortest=0:eof_action=pass%s", vSpec, chain, sSpec, dispW, dispH, tailStr)
	}

	extractSegmentsPNGs := func(tmpDir string) ([]string, error) {
		var all []string
		for si, seg := range normSegs {
			segDur := seg[1] - seg[0]
			pSS := math.Max(0, seg[0]-2.0)
			rSS := math.Max(0, seg[0]-pSS)
			pat := filepath.Join(tmpDir, fmt.Sprintf("seg_%02d_%%05d.png", si))
			if err := runFFmpeg(
				"-analyzeduration", "8000000", "-probesize", "10000000",
				"-ss", fmt.Sprintf("%.3f", pSS), "-i", probe.Path, "-ss", fmt.Sprintf("%.3f", rSS),
				"-t", fmt.Sprintf("%.3f", segDur),
				"-filter_complex", baseFC+",format=rgb24[out]",
				"-map", "[out]", "-an", "-sn", "-c:v", "png", "-compression_level", "1", pat,
			); err != nil {
				return nil, err
			}
			m, _ := filepath.Glob(filepath.Join(tmpDir, fmt.Sprintf("seg_%02d_*.png", si)))
			sort.Strings(m)
			all = append(all, m...)
		}
		if len(all) == 0 {
			return nil, errors.New("no frames extracted for animation")
		}
		return all, nil
	}

	segPrefix := ""
	if len(normSegs) > 1 {
		segPrefix = fmt.Sprintf("%dseg_", len(normSegs))
	}
	limTag := ""
	if maxSizeMB > 0 {
		limTag = fmt.Sprintf("max%dmb_", int(math.Round(maxSizeMB)))
	}
	outDir := strings.TrimSpace(outDirOverride)
	if outDir == "" {
		outDir = cfg.GifOutputDir
	}
	gifskiExe := filepath.Join(baseDir, "Tools", "gifski.exe")
	compMeta := gifCompMeta{finalWidth: targetW, finalFps: fps, finalQuality: quality, fitsLimit: true}
	var outPath string
	var err error
	effMaxSizeMB := maxSizeMB
	outFrameCount := 0

	_ = os.MkdirAll(cfg.TempDir, 0755)
	switch encoder {
	case "gifski":
		if _, stErr := os.Stat(gifskiExe); stErr != nil {
			return nil, fmt.Errorf("gifski.exe not found at %s", gifskiExe)
		}
		tmpDir, tErr := os.MkdirTemp(cfg.TempDir, "tvtgif_")
		if tErr != nil {
			return nil, tErr
		}
		defer os.RemoveAll(tmpDir)
		frames, eErr := extractSegmentsPNGs(tmpDir)
		if eErr != nil {
			return nil, eErr
		}
		var adjFPS, adjW int
		frames, adjFPS, adjW, targetH, outFrameCount, effMaxSizeMB = enforceXGIFLimits(frames, fps, targetW, targetH, boomerang, maxSizeMB, xCompatible)
		targetW = adjW
		if effMaxSizeMB > 0 {
			limTag = fmt.Sprintf("max%dmb_", int(math.Round(effMaxSizeMB)))
		}
		outPath, err = BuildOutputPath(outDir, "gif", channel, event, fmt.Sprintf("%s%s%dfps", segPrefix, limTag, adjFPS), nil, folderStructure, &cfg, "")
		if err != nil {
			return nil, err
		}
		compMeta, err = compressFramesToGifski(gifskiExe, frames, adjFPS, quality, targetW, outPath, boomerang, compressLevel, effMaxSizeMB)
		if err != nil {
			return nil, err
		}
	case "ffmpeg_palette":
		tmpDir, tErr := os.MkdirTemp(cfg.TempDir, "tvtpal_")
		if tErr != nil {
			return nil, tErr
		}
		defer os.RemoveAll(tmpDir)
		frames, eErr := extractSegmentsPNGs(tmpDir)
		if eErr != nil {
			return nil, eErr
		}
		var adjFPS, adjW int
		frames, adjFPS, adjW, targetH, outFrameCount, effMaxSizeMB = enforceXGIFLimits(frames, fps, targetW, targetH, boomerang, maxSizeMB, xCompatible)
		targetW = adjW
		if effMaxSizeMB > 0 {
			limTag = fmt.Sprintf("max%dmb_", int(math.Round(effMaxSizeMB)))
		}
		outPath, err = BuildOutputPath(outDir, "gif", channel, event, fmt.Sprintf("pal_%s%s%dfps", segPrefix, limTag, adjFPS), nil, folderStructure, &cfg, "")
		if err != nil {
			return nil, err
		}
		compMeta, err = compressFramesToFFmpegPalette(tmpDir, frames, adjFPS, targetW, outPath, boomerang, compressLevel, effMaxSizeMB)
		if err != nil {
			return nil, err
		}
	case "webp_anim":
		outPath, err = BuildOutputPath(outDir, "webp", channel, event, fmt.Sprintf("anim_%s%s%dfps", segPrefix, limTag, fps), nil, folderStructure, &cfg, "")
		if err != nil {
			return nil, err
		}
		tmpDir, tErr := os.MkdirTemp(cfg.TempDir, "tvtwebp_")
		if tErr != nil {
			return nil, tErr
		}
		defer os.RemoveAll(tmpDir)
		frames, eErr := extractSegmentsPNGs(tmpDir)
		if eErr != nil {
			return nil, eErr
		}
		bncFmt := "[0:v]scale=%d:-2:flags=lanczos,format=yuva420p[out]"
		if boomerang {
			bncFmt = "[0:v]scale=%d:-2:flags=lanczos,split[f1][f2];[f2]reverse[rev];[f1][rev]concat=n=2:v=1:a=0,format=yuva420p[out]"
		}
		var limitBytes int64
		if maxSizeMB > 0 {
			limitBytes = int64(maxSizeMB * 1000000.0 * 0.985)
		}
		q0 := quality
		if compressLevel == "high" {
			q0 = minInt(quality, 82)
		}
		type wAttempt struct{ fps, w, q int }
		attempts := []wAttempt{{fps, targetW, q0}}
		if limitBytes > 0 {
			attempts = append(attempts,
				wAttempt{fps, targetW, 72},
				wAttempt{fps, maxInt(360, ((targetW*3/4)/2)*2), 62},
				wAttempt{maxInt(5, minInt(fps, 15)), 480, 52},
				wAttempt{maxInt(5, minInt(fps, 10)), 320, 42},
			)
		}
		curW, curFPS, curQ := targetW, fps, q0
		var initSz, finalSz int64
		for ai, at := range attempts {
			sub := subsampleFrames(frames, fps, at.fps)
			pat, sErr := stageNumberedPNGs(tmpDir, sub, fmt.Sprintf("w%d_", ai))
			if sErr != nil {
				return nil, sErr
			}
			if rErr := runFFmpeg("-framerate", strconv.Itoa(at.fps), "-i", pat, "-filter_complex", fmt.Sprintf(bncFmt, at.w), "-map", "[out]", "-c:v", "libwebp_anim", "-quality", strconv.Itoa(at.q), "-compression_level", "4", "-loop", "0", outPath); rErr != nil {
				return nil, rErr
			}
			st, _ := os.Stat(outPath)
			sz := st.Size()
			if ai == 0 {
				initSz = sz
			}
			curFPS, curW, curQ = at.fps, at.w, at.q
			finalSz = sz
			if limitBytes <= 0 || sz <= limitBytes {
				break
			}
		}
		compMeta = gifCompMeta{finalSz, initSz, finalSz < initSz || compressLevel == "high", limitBytes <= 0 || finalSz <= limitBytes, curW, curFPS, curQ}
	case "apng":
		outPath, err = BuildOutputPath(outDir, "png", channel, event, fmt.Sprintf("apng_%s%s%dfps", segPrefix, limTag, fps), nil, folderStructure, &cfg, "")
		if err != nil {
			return nil, err
		}
		tmpDir, tErr := os.MkdirTemp(cfg.TempDir, "tvtapng_")
		if tErr != nil {
			return nil, tErr
		}
		defer os.RemoveAll(tmpDir)
		frames, eErr := extractSegmentsPNGs(tmpDir)
		if eErr != nil {
			return nil, eErr
		}
		pat, sErr := stageNumberedPNGs(tmpDir, frames, "seq_")
		if sErr != nil {
			return nil, sErr
		}
		fc := "[0:v]format=rgb24[out]"
		if boomerang {
			fc = "[0:v]split[f1][f2];[f2]reverse[rev];[f1][rev]concat=n=2:v=1:a=0,format=rgb24[out]"
		}
		if err := runFFmpeg("-framerate", strconv.Itoa(fps), "-i", pat, "-filter_complex", fc, "-map", "[out]", "-f", "apng", "-plays", "0", outPath); err != nil {
			return nil, err
		}
		st, _ := os.Stat(outPath)
		compMeta.sizeBytes = st.Size()
		compMeta.originalSizeBytes = st.Size()
		if maxSizeMB > 0 {
			compMeta.fitsLimit = st.Size() <= int64(maxSizeMB*1000000.0*0.985)
		}
	default:
		return nil, fmt.Errorf("unknown encoder: %s", encoder)
	}

	finalW := compMeta.finalWidth
	finalH := int(math.Round(float64(finalW)*float64(targetH)/float64(maxInt(1, targetW))/2.0)) * 2
	outExt := strings.ToLower(strings.TrimPrefix(filepath.Ext(outPath), "."))
	dtAnim := ResolveCaptureDateTime(capturedAt, &start, dur)
	progDir, epDir := ParseProgramAndEpisode(event, channel)
	animTag := "GIFアニメ"
	if outExt == "webp" {
		animTag = "WebPアニメ"
	} else if outExt == "png" {
		animTag = "APNGアニメ"
	}
	animTags := []string{animTag}
	if burnSubtitles || strings.Contains(event, "[字]") {
		animTags = append(animTags, "字幕あり")
	}
	metaAnim := BuildStillMetadata(channel, event, dtAnim, finalW, finalH, nil, "", animTags, nil, false, fmt.Sprintf("%.2fs-%.2fs (%d区間)", start, end, len(normSegs)))
	if cfg.EmbedSearchMetadata && (outExt == "gif" || outExt == "webp" || outExt == "png") {
		if outExt == "gif" {
			_ = EmbedGIFMetadataWithOptions(outPath, metaAnim, !xCompatible)
		} else {
			_ = EmbedMetadataOnFile(outPath, outExt, metaAnim)
		}
	}
	stFinal, _ := os.Stat(outPath)
	finalSz := stFinal.Size()
	origSz := compMeta.originalSizeBytes
	if origSz == 0 {
		origSz = finalSz
	}
	effDur := float64(outFrameCount) / float64(maxInt(1, compMeta.finalFps))
	return map[string]any{
		"ok":                true,
		"path":              outPath,
		"folder":            filepath.Dir(outPath),
		"program":           progDir,
		"episode":           epDir,
		"filename":          filepath.Base(outPath),
		"width":             finalW,
		"height":            finalH,
		"durationSec":       math.Round(effDur*1000) / 1000,
		"capturedAt":        dtAnim.Format("2006-01-02 15:04:05"),
		"metadataText":      metaAnim.Description,
		"sceneTags":         metaAnim.CutTags,
		"sizeBytes":         finalSz,
		"originalSizeBytes": origSz,
		"compressed":        compMeta.compressed,
		"fitsLimit":         compMeta.fitsLimit,
		"maxSizeMB":         effMaxSizeMB,
		"xCompatible":       xCompatible,
		"frameCount":        outFrameCount,
		"finalWidth":        finalW,
		"finalFps":          compMeta.finalFps,
		"finalQuality":      compMeta.finalQuality,
		"segmentCount":      len(normSegs),
		"elapsedSec":        math.Round(time.Since(t0).Seconds()*1000) / 1000,
		"kind":              "image",
		"isAnimated":        true,
	}, nil
}

func CompressExistingGIF(baseDir, srcPath string, cfg StudioConfig, maxSizeMB float64, compressLevel string, xCompatible bool) (map[string]any, error) {
	t0 := time.Now()
	st, err := os.Stat(srcPath)
	if err != nil {
		return nil, err
	}
	origSize := st.Size()

	srcW, srcH, srcFPS := 720, 406, 20
	if p, pErr := ProbeMedia(srcPath, 0, 0); pErr == nil {
		if p.DisplayWidth > 0 {
			srcW = p.DisplayWidth
		}
		if p.DisplayHeight > 0 {
			srcH = p.DisplayHeight
		}
		if p.FPS >= 5 && p.FPS <= 50 {
			srcFPS = int(math.Round(p.FPS))
		}
	}

	tagMB := "compressed"
	if maxSizeMB > 0 {
		tagMB = fmt.Sprintf("max%dmb", int(math.Round(maxSizeMB)))
	}
	stem := strings.TrimSuffix(filepath.Base(srcPath), filepath.Ext(srcPath))
	dir := filepath.Dir(srcPath)
	outPath := filepath.Join(dir, fmt.Sprintf("%s_%s.gif", stem, tagMB))
	idx := 2
	for {
		if _, err := os.Stat(outPath); os.IsNotExist(err) {
			break
		}
		outPath = filepath.Join(dir, fmt.Sprintf("%s_%s_%d.gif", stem, tagMB, idx))
		idx++
	}

	_ = os.MkdirAll(cfg.TempDir, 0755)
	tmpDir, err := os.MkdirTemp(cfg.TempDir, "tvtgifcmp_")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	if err := runFFmpeg("-i", srcPath, "-vsync", "0", filepath.Join(tmpDir, "f_%05d.png")); err != nil {
		return nil, err
	}
	frames, _ := filepath.Glob(filepath.Join(tmpDir, "f_*.png"))
	sort.Strings(frames)
	if len(frames) == 0 {
		return nil, errors.New("could not extract frames from source GIF")
	}

	adjFrames, adjFPS, adjW, adjH, outFrames, effMaxMB := enforceXGIFLimits(frames, srcFPS, srcW, srcH, false, maxSizeMB, xCompatible)
	gifskiExe := filepath.Join(baseDir, "Tools", "gifski.exe")
	var meta gifCompMeta
	if _, err := os.Stat(gifskiExe); err == nil {
		meta, err = compressFramesToGifski(gifskiExe, adjFrames, adjFPS, 88, adjW, outPath, false, compressLevel, effMaxMB)
	} else {
		meta, err = compressFramesToFFmpegPalette(tmpDir, adjFrames, adjFPS, adjW, outPath, false, compressLevel, effMaxMB)
	}
	if err != nil {
		return nil, err
	}
	if cfg.EmbedSearchMetadata {
		_ = CopyGIFMetadataWithOptions(srcPath, outPath, !xCompatible)
	}
	finalW := meta.finalWidth
	finalH := int(math.Round(float64(finalW)*float64(adjH)/float64(maxInt(1, adjW))/2.0)) * 2
	stOut, _ := os.Stat(outPath)
	return map[string]any{
		"ok":                true,
		"path":              outPath,
		"folder":            filepath.Dir(outPath),
		"filename":          filepath.Base(outPath),
		"width":             finalW,
		"height":            finalH,
		"sizeBytes":         stOut.Size(),
		"originalSizeBytes": origSize,
		"compressed":        true,
		"fitsLimit":         meta.fitsLimit,
		"maxSizeMB":         effMaxMB,
		"xCompatible":       xCompatible,
		"frameCount":        outFrames,
		"finalWidth":        finalW,
		"finalFps":          meta.finalFps,
		"finalQuality":      meta.finalQuality,
		"elapsedSec":        math.Round(time.Since(t0).Seconds()*1000) / 1000,
		"kind":              "image",
		"isAnimated":        true,
	}, nil
}

func ExportClip(
	probe MediaProbe,
	cfg StudioConfig,
	channel, event string,
	start, end float64,
	preset string,
	crop map[string]any,
	burnSubtitles bool,
	cq int,
	outDirOverride, folderStructure string,
) (map[string]any, error) {
	return ExportClipWithMeta(probe, cfg, channel, event, start, end, preset, crop, burnSubtitles, cq, outDirOverride, folderStructure, "", "", "", nil)
}

func ExportClipWithMeta(
	probe MediaProbe,
	cfg StudioConfig,
	channel, event string,
	start, end float64,
	preset string,
	crop map[string]any,
	burnSubtitles bool,
	cq int,
	outDirOverride, folderStructure, capturedAt, dialogue, sceneNote string,
	sceneTagsList []string,
) (map[string]any, error) {
	t0 := time.Now()
	if preset == "" {
		preset = "nvenc_h264_60"
	}
	dur := math.Max(0.2, probe.Duration)
	start = math.Max(0, math.Min(dur-0.1, start))
	end = math.Max(start+0.1, math.Min(dur, end))
	clipDur := end - start
	cq = maxInt(10, minInt(35, cq))

	dispW, dispH := probe.DisplayWidth, probe.DisplayHeight
	outW, outH := dispW, dispH
	cropBox := NormalizeCrop(crop, dispW, dispH)
	outDir := strings.TrimSpace(outDirOverride)
	if outDir == "" {
		outDir = cfg.ClipOutputDir
	}
	vSpec := ffmpegStreamSpec(probe, "video")
	aSpec := ""
	if probe.AudioStreamIndex != nil || probe.AudioPID > 0 {
		aSpec = ffmpegStreamSpec(probe, "audio")
	}
	sSpec := ""
	if probe.SubtitleStreamIndex != nil || probe.SubtitlePID > 0 {
		sSpec = ffmpegStreamSpec(probe, "subtitle")
	}

	progDir, epDir := ParseProgramAndEpisode(event, channel)
	dtClip := ResolveCaptureDateTime(capturedAt, &start, dur)
	clipNote := strings.TrimSpace(sceneNote)
	if dlg := strings.TrimSpace(dialogue); dlg != "" {
		if clipNote != "" {
			clipNote += " / セリフ: " + dlg
		} else {
			clipNote = "セリフ: " + dlg
		}
	}
	metaClip := BuildStillMetadata(channel, event, dtClip, outW, outH, nil, clipNote, append([]string{"動画切り出し"}, sceneTagsList...), nil, false, fmt.Sprintf("%.2fs-%.2fs", start, end))
	var mp4MetaArgs []string
	if preset != "lossless_ts" && cfg.EmbedSearchMetadata {
		mp4MetaArgs = []string{
			"-metadata", "title=" + metaClip.Title,
			"-metadata", "comment=" + metaClip.Description,
			"-metadata", "description=" + metaClip.Description,
			"-metadata", "creation_time=" + dtClip.UTC().Format(time.RFC3339),
		}
	}
	if preset == "lossless_ts" {
		outPath, err := BuildOutputPath(outDir, "ts", channel, event, "cut", nil, folderStructure, &cfg, "")
		if err != nil {
			return nil, err
		}
		var maps []string
		if probe.ProgramID > 0 {
			maps = []string{"-map", fmt.Sprintf("0:p:%d", probe.ProgramID)}
		} else {
			maps = []string{"-map", vSpec}
			if aSpec != "" {
				maps = append(maps, "-map", aSpec)
			}
			if sSpec != "" {
				maps = append(maps, "-map", sSpec)
			}
		}
		args := []string{"-analyzeduration", "8000000", "-probesize", "10000000", "-ss", fmt.Sprintf("%.3f", start), "-t", fmt.Sprintf("%.3f", clipDur), "-i", probe.Path}
		args = append(args, maps...)
		args = append(args, "-ignore_unknown", "-c", "copy", "-mpegts_copyts", "1", outPath)
		if err := runFFmpeg(args...); err != nil {
			return nil, err
		}
		st, _ := os.Stat(outPath)
		return map[string]any{
			"ok":           true,
			"path":         outPath,
			"folder":       filepath.Dir(outPath),
			"program":      progDir,
			"episode":      epDir,
			"filename":     filepath.Base(outPath),
			"width":        dispW,
			"height":       dispH,
			"durationSec":  math.Round(clipDur*1000) / 1000,
			"capturedAt":   dtClip.Format("2006-01-02 15:04:05"),
			"metadataText": metaClip.Description,
			"sceneTags":    metaClip.CutTags,
			"sizeBytes":    st.Size(),
			"elapsedSec":   math.Round(time.Since(t0).Seconds()*1000) / 1000,
			"kind":         "ts",
		}, nil
	}

	outPath, err := BuildOutputPath(outDir, "mp4", channel, event, strings.ReplaceAll(preset, "nvenc_", ""), nil, folderStructure, &cfg, "")
	if err != nil {
		return nil, err
	}
	preSS := math.Max(0, start-2.0)
	relSS := math.Max(0, start-preSS)
	canCudaFull := (preset == "nvenc_h264_60" || preset == "nvenc_hevc_60") &&
		probe.Codec == "mpeg2video" && cropBox == nil && !(burnSubtitles && sSpec != "")
	colorTags := []string{"-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709"}
	audioArgs := []string{"-an"}
	if aSpec != "" {
		audioArgs = []string{"-map", aSpec, "-c:a", "aac", "-b:a", "256k", "-ac", "2"}
	}

	if canCudaFull {
		vcodec := "h264_nvenc"
		if preset == "nvenc_hevc_60" {
			vcodec = "hevc_nvenc"
		}
		args := []string{
			"-analyzeduration", "8000000", "-probesize", "10000000",
			"-hwaccel", "cuda", "-hwaccel_output_format", "cuda", "-c:v", "mpeg2_cuvid",
			"-ss", fmt.Sprintf("%.3f", preSS), "-i", probe.Path, "-ss", fmt.Sprintf("%.3f", relSS), "-t", fmt.Sprintf("%.3f", clipDur),
			"-map", vSpec,
			"-vf", fmt.Sprintf("bwdif_cuda=mode=send_field,scale_cuda=%d:%d:interp_algo=bicubic", dispW, dispH),
			"-c:v", vcodec, "-preset", "p5", "-tune", "hq", "-rc", "vbr", "-cq", strconv.Itoa(cq), "-b:v", "0", "-spatial-aq", "1", "-temporal-aq", "1",
		}
		args = append(args, colorTags...)
		args = append(args, audioArgs...)
		args = append(args, mp4MetaArgs...)
		args = append(args, "-movflags", "+faststart", outPath)
		if err := runFFmpeg(args...); err != nil {
			return nil, err
		}
	} else {
		deintFlt := "bwdif=mode=send_field:parity=auto:deint=all"
		vEnc := []string{"-c:v", "h264_nvenc", "-preset", "p5", "-tune", "hq", "-rc", "vbr", "-cq", strconv.Itoa(cq), "-b:v", "0", "-spatial-aq", "1", "-temporal-aq", "1"}
		pix := "nv12"
		scaleW, scaleH := dispW, dispH

		switch preset {
		case "nvenc_h264_24":
			deintFlt = "fieldmatch=order=auto:combmatch=full,decimate"
			vEnc = []string{"-c:v", "h264_nvenc", "-preset", "p5", "-tune", "hq", "-rc", "vbr", "-cq", strconv.Itoa(cq), "-b:v", "0", "-spatial-aq", "1"}
		case "nvenc_hevc_60":
			vEnc = []string{"-c:v", "hevc_nvenc", "-preset", "p5", "-tune", "hq", "-rc", "vbr", "-cq", strconv.Itoa(cq), "-b:v", "0", "-spatial-aq", "1", "-temporal-aq", "1"}
		case "x264_hq":
			vEnc = []string{"-c:v", "libx264", "-preset", "medium", "-crf", strconv.Itoa(maxInt(14, cq-1))}
			pix = "yuv420p"
		case "sns_mp4":
			deintFlt = "bwdif=mode=send_frame:parity=auto:deint=all"
			vEnc = []string{"-c:v", "h264_nvenc", "-preset", "p5", "-rc", "vbr", "-cq", strconv.Itoa(maxInt(20, cq+4)), "-b:v", "0"}
			scaleW = 1280
			scaleH = int(math.Round(1280.0*float64(dispH)/float64(dispW)/2.0)) * 2
			if aSpec != "" {
				audioArgs = []string{"-map", aSpec, "-c:a", "aac", "-b:a", "192k", "-ac", "2"}
			}
		}
		chain := fmt.Sprintf("%s,zscale=w=%d:h=%d:f=lanczos:matrixin=709:primariesin=709:transferin=709:matrix=709:primaries=709:transfer=709", deintFlt, dispW, dispH)
		fc := fmt.Sprintf("[%s]%s", vSpec, chain)
		if burnSubtitles && sSpec != "" {
			fc = fmt.Sprintf("[%s]%s[v];[%s]scale=%d:%d[s];[v][s]overlay=shortest=0:eof_action=pass", vSpec, chain, sSpec, dispW, dispH)
		}
		if cropBox != nil {
			fc += fmt.Sprintf(",crop=%d:%d:%d:%d", cropBox.W, cropBox.H, cropBox.X, cropBox.Y)
			if preset == "sns_mp4" {
				outW = minInt(scaleW, cropBox.W)
				outH = int(math.Round(float64(outW)*float64(cropBox.H)/float64(cropBox.W)/2.0)) * 2
				fc += fmt.Sprintf(",zscale=w=%d:h=%d:f=lanczos", outW, outH)
			} else {
				outW, outH = cropBox.W, cropBox.H
			}
		} else {
			outW, outH = scaleW, scaleH
			if scaleW != dispW || scaleH != dispH {
				fc += fmt.Sprintf(",zscale=w=%d:h=%d:f=lanczos", scaleW, scaleH)
			}
		}
		fc += fmt.Sprintf(",format=%s[out]", pix)
		args := []string{
			"-analyzeduration", "8000000", "-probesize", "10000000",
			"-ss", fmt.Sprintf("%.3f", preSS), "-i", probe.Path, "-ss", fmt.Sprintf("%.3f", relSS), "-t", fmt.Sprintf("%.3f", clipDur),
			"-filter_complex", fc, "-map", "[out]",
		}
		args = append(args, audioArgs...)
		args = append(args, vEnc...)
		args = append(args, colorTags...)
		args = append(args, mp4MetaArgs...)
		args = append(args, "-movflags", "+faststart", outPath)
		if err := runFFmpeg(args...); err != nil {
			return nil, err
		}
	}
	st, _ := os.Stat(outPath)
	return map[string]any{
		"ok":           true,
		"path":         outPath,
		"folder":       filepath.Dir(outPath),
		"program":      progDir,
		"episode":      epDir,
		"filename":     filepath.Base(outPath),
		"width":        outW,
		"height":       outH,
		"durationSec":  math.Round(clipDur*1000) / 1000,
		"capturedAt":   dtClip.Format("2006-01-02 15:04:05"),
		"metadataText": metaClip.Description,
		"sceneTags":    metaClip.CutTags,
		"sizeBytes":    st.Size(),
		"elapsedSec":   math.Round(time.Since(t0).Seconds()*1000) / 1000,
		"kind":         "video",
	}, nil
}

func sha1Short(s string) string {
	h := sha1.Sum([]byte(s))
	return hex.EncodeToString(h[:])[:12]
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

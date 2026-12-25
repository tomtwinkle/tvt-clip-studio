package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

func loadLiveLocalNicoCommentsAt(baseDir string, cfg StudioConfig, channel, event string, captureTime time.Time, durationSec float64) []NicoComment {
	jkID := ResolveJikkyoChannelID(channel)
	if jkID == "" {
		jkID = ResolveJikkyoChannelID(event)
	}
	if jkID == "" {
		return nil
	}
	if captureTime.IsZero() {
		captureTime = nicoNowFunc()
	}
	if durationSec <= 0 {
		durationSec = 10.0
	}
	startDT := captureTime.Add(-time.Duration(durationSec * float64(time.Second)))
	_, list := FindLocalNicoJKComments(baseDir, cfg, jkID, startDT.Unix(), captureTime.Unix())
	return list
}

func decodeTVTMetaHeader(r *http.Request) map[string]any {
	meta := map[string]any{}
	if hdr := r.Header.Get("X-TVT-Meta"); hdr != "" {
		if raw, err := base64.StdEncoding.DecodeString(hdr); err == nil {
			_ = json.Unmarshal(raw, &meta)
		}
	}
	return meta
}

func (s *StudioServer) enqueueARIBDialogueAsync(tsBytes []byte, outFiles []string, tmpDir string, svcID, vidPID, subPID int, delaySec float64) {
	if len(outFiles) == 0 || s.catalog == nil {
		return
	}
	if subPID > 0 && !tsHasPacketsForPID(tsBytes, subPID) {
		return
	}
	copied := append([]string(nil), outFiles...)
	if s.aribDialogueQueue != nil {
		s.aribDialogueQueue.Enqueue(ARIBDialogueJob{
			TSBytes:     tsBytes,
			OutFiles:    copied,
			TempDir:     tmpDir,
			ServiceID:   svcID,
			VideoPID:    vidPID,
			SubtitlePID: subPID,
			DelaySec:    delaySec,
		})
		return
	}
	go func(raw []byte, targets []string) {
		if dlg := ExtractARIBDialogueFromTSBytesForService(raw, tmpDir, svcID, vidPID, subPID, delaySec); dlg != "" {
			for _, fp := range targets {
				if fp != "" {
					s.catalog.EnqueueDialogueUpdate(fp, dlg, "arib_auto")
				}
			}
		}
	}(tsBytes, copied)
}

func (s *StudioServer) finalizeCaptureARIBDialogue(res map[string]any, tsBytes []byte, savedPaths []string, tmpDir string, svcID, vidPID, subPID int, delaySec float64) {
	aribChecked, _ := res["_aribChecked"].(bool)
	aribDlg, _ := res["_aribDialogue"].(string)
	delete(res, "_aribChecked")
	delete(res, "_aribDialogue")
	if len(savedPaths) == 0 {
		return
	}
	if sk, _ := res["skipped"].(bool); sk {
		return
	}
	if aribDlg != "" && s.catalog != nil {
		for _, fp := range savedPaths {
			if fp != "" {
				s.catalog.EnqueueDialogueUpdate(fp, aribDlg, "arib_auto")
			}
		}
		return
	}
	if !aribChecked {
		s.enqueueARIBDialogueAsync(tsBytes, savedPaths, tmpDir, svcID, vidPID, subPID, delaySec)
	}
}

func extractResultPaths(res map[string]any) []string {
	if res == nil {
		return nil
	}
	if arr, ok := res["paths"].([]string); ok && len(arr) > 0 {
		return arr
	}
	if p, ok := res["path"].(string); ok && p != "" {
		return []string{p}
	}
	return nil
}

func formatCaptureToast(prefix string, res map[string]any, paths []string) string {
	if len(paths) > 1 {
		variants, _ := res["variants"].([]string)
		if vLabel := formatVariantSummaryLabel(variants); vLabel != "" {
			return fmt.Sprintf("%s (%d枚: %s, %vs): %s", prefix, len(paths), vLabel, res["elapsedSec"], res["path"])
		}
		return fmt.Sprintf("%s (%d枚, %vs): %s", prefix, len(paths), res["elapsedSec"], res["path"])
	}
	return fmt.Sprintf("%s (%vs): %s", prefix, res["elapsedSec"], res["path"])
}

func (s *StudioServer) registerCaptureRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/instant_capture", func(w http.ResponseWriter, r *http.Request) {
		if s.captureGate != nil {
			doneCap := s.captureGate.BeginForeground()
			defer doneCap()
		}
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		tsPath := jsonStr(body, "path", "")
		tsBytes, err := os.ReadFile(tsPath)
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		s.mu.RLock()
		cfg := s.cfg
		s.mu.RUnlock()
		if _, has := body["upscale4K"]; has {
			cfg.Upscale4K = jsonBool(body, "upscale4K", cfg.Upscale4K)
		}
		if _, has := body["upscaleScale"]; has {
			cfg.UpscaleScale = NormalizeUpscaleScale(jsonStr(body, "upscaleScale", cfg.UpscaleScale))
		}
		if _, has := body["upscaleMethod"]; has {
			cfg.UpscaleMethod = NormalizeUpscaleMethod(jsonStr(body, "upscaleMethod", cfg.UpscaleMethod))
		}
		preset := jsonStr(body, "preset", "")
		if preset == "" {
			preset = cfg.CapturePreset
		}
		var orgPtr *bool
		if v, ok := body["organizeByProgram"]; ok && v != nil {
			b := jsonBool(body, "organizeByProgram", true)
			orgPtr = &b
		}
		chName := jsonStr(body, "channelName", "")
		evName := jsonStr(body, "eventName", "")
		evText := jsonStr(body, "eventText", "")
		// Never write to clipboard unless explicitly triggered by a clipboard copy button/key
		copyClip := jsonBool(body, "explicitClipboard", false)
		burnSub := jsonBool(body, "burnSubtitles", false)
		burnNicoReq := jsonBool(body, "burnNicoComments", false)
		suppressLogos := jsonBool(body, "suppressLogos", cfg.SuppressLogos)
		captureAt := nicoNowFunc()
		multiMode := "single"
		var nicoList []NicoComment
		var liveNicoAt *time.Time
		if burnNicoReq {
			_, nicoList = LoadNicoCommentsForMedia(cfg, tsPath)
			if len(nicoList) == 0 {
				t := captureAt
				liveNicoAt = &t
			}
		} else if !burnSub {
			multiMode = NormalizeInstantCaptureMode(cfg.InstantCaptureMode)
			if multiMode == "with_sub_nico" {
				t := captureAt
				liveNicoAt = &t
			}
		}
		svcID := jsonInt(body, "serviceId", 0)
		vidPID := jsonInt(body, "videoPid", 0)
		subPID := jsonInt(body, "subtitlePid", 0)
		evName = enrichEventNameWithEpisode(evName, evText, tsPath, tsBytes, svcID)
		deintMode := NormalizeStillDeint(jsonStr(body, "deint", cfg.StillDeint))
		fmtName := NormalizeStillFormat(jsonStr(body, "format", cfg.StillFormat))
		res, err := captureFromTSBytesInternal(
			baseDir, tsBytes, cfg,
			chName, evName,
			svcID, vidPID, subPID, preset, deintMode, fmtName, nil,
			burnSub, suppressLogos, copyClip, false, "interval",
			jsonStr(body, "outputDir", ""), orgPtr, jsonStr(body, "folderStructure", ""),
			nicoList, true, liveNicoAt, multiMode,
		)
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		s.enqueueCatalogFromResult(res, "still", chName, evName, "", "", "", tsPath, nil)
		savedPaths := extractResultPaths(res)
		s.finalizeCaptureARIBDialogue(res, tsBytes, savedPaths, cfg.TempDir, svcID, vidPID, subPID, float64(cfg.CaptureDelayMs)/1000.0)
		s.enqueueMetadataAndAI(res, instID, false)
		res["previewUrl"] = s.registerOutputToken(res["path"].(string))
		s.broadcast(instID, map[string]any{
			"type":    "toast",
			"source":  "instant",
			"message": formatCaptureToast("静止画保存", res, savedPaths),
			"result":  res,
		})
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/capture_bytes", s.handleCaptureBytes)

	mux.HandleFunc("/api/auto_status", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		inst := s.getOrCreateInstance(instID)
		s.mu.Lock()
		inst.AutoStatus.Active = jsonBool(body, "active", false)
		inst.AutoStatus.Mode = jsonStr(body, "mode", s.cfg.AutoCaptureMode)
		if jsonBool(body, "reset", false) {
			inst.AutoStatus.Saved = 0
			inst.AutoStatus.Skipped = 0
			ClearAutoFingerprints()
		}
		autoCopy := inst.AutoStatus
		s.mu.Unlock()
		s.broadcast(instID, map[string]any{"type": "auto_status", "autoStatus": autoCopy})
		writeJSON(w, 200, map[string]any{"ok": true, "autoStatus": autoCopy})
	})

	mux.HandleFunc("/api/quick_clip", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		p, err := ProbeMedia(jsonStr(body, "path", ""), jsonInt(body, "serviceId", 0), jsonInt(body, "videoPid", 0))
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		s.mu.RLock()
		cfg := s.cfg
		s.mu.RUnlock()
		chName := jsonStr(body, "channelName", "")
		evName := enrichEventNameWithEpisode(jsonStr(body, "eventName", ""), jsonStr(body, "eventText", ""), p.Path, nil, p.ProgramID)
		res, err := ExportClipWithMeta(p, cfg, chName, evName, 0, p.Duration, "nvenc_h264_60", nil, false, 17, jsonStr(body, "outputDir", ""), "", "", "", "クイック切り出し", []string{"動画切り出し"})
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		dlg, dSrc := s.resolveDialogueRange(p, 0, p.Duration, "")
		s.enqueueCatalogFromResult(res, "video", chName, evName, dlg, dSrc, "クイック切り出し", p.Path, nil)
		res["previewUrl"] = s.registerOutputToken(res["path"].(string))
		s.broadcast(instID, map[string]any{"type": "toast", "message": fmt.Sprintf("クイック切り出し完了: %s", res["filename"]), "result": res})
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/export/still", func(w http.ResponseWriter, r *http.Request) {
		if s.captureGate != nil {
			doneCap := s.captureGate.BeginForeground()
			defer doneCap()
		}
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := s.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		var cropMap map[string]any
		if c, ok := body["crop"].(map[string]any); ok {
			cropMap = c
		}
		var tagsList []string
		if arr, ok := body["sceneTags"].([]any); ok {
			for _, it := range arr {
				if str, ok := it.(string); ok {
					tagsList = append(tagsList, str)
				}
			}
		}
		var embedPtr, incScenePtr *bool
		if v, ok := body["embedMetadata"]; ok && v != nil {
			b := jsonBool(body, "embedMetadata", true)
			embedPtr = &b
		}
		if v, ok := body["includeSceneInFilename"]; ok && v != nil {
			b := jsonBool(body, "includeSceneInFilename", false)
			incScenePtr = &b
		}
		s.mu.RLock()
		cfg := s.cfg
		s.mu.RUnlock()
		if _, has := body["upscale4K"]; has {
			cfg.Upscale4K = jsonBool(body, "upscale4K", cfg.Upscale4K)
		}
		if _, has := body["upscaleScale"]; has {
			cfg.UpscaleScale = NormalizeUpscaleScale(jsonStr(body, "upscaleScale", cfg.UpscaleScale))
		}
		if _, has := body["upscaleMethod"]; has {
			cfg.UpscaleMethod = NormalizeUpscaleMethod(jsonStr(body, "upscaleMethod", cfg.UpscaleMethod))
		}
		tVal := jsonFloat(body, "t", 0)
		sceneNoteVal := jsonStr(body, "sceneNote", "")
		explicitDlg := jsonStr(body, "dialogue", "")
		suppressLogos := jsonBool(body, "suppressLogos", cfg.SuppressLogos)
		var nicoList []NicoComment
		if jsonBool(body, "burnNicoComments", false) {
			_, nicoList = s.resolveNicoCommentsForSession(cfg, st)
		}
		res, err := exportStillInternal(
			baseDir, st.Probe, cfg, st.ChannelName, st.EventName,
			tVal, jsonStr(body, "deint", "bwdif60"), jsonStr(body, "format", "png"),
			cropMap, jsonBool(body, "burnSubtitles", false), suppressLogos, jsonBool(body, "copyClipboard", false),
			jsonInt(body, "burstCount", 1), jsonStr(body, "outputDir", ""), jsonStr(body, "enhancePreset", ""),
			jsonStr(body, "folderStructure", ""), st.CapturedAt, sceneNoteVal,
			jsonStr(body, "sceneTags", ""), tagsList, embedPtr, incScenePtr, nicoList, true,
		)
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		dlg := strings.TrimSpace(explicitDlg)
		dSrc := ""
		if dlg != "" {
			dSrc = "manual"
			if aj, ok := res["_aiJob"].(AIEnrichJob); ok {
				aj.Dialogue = dlg
				res["_aiJob"] = aj
			}
		}
		s.enqueueCatalogFromResult(res, "still", st.ChannelName, st.EventName, dlg, dSrc, sceneNoteVal, st.Path, &tVal)
		if st.Probe.HasSubtitles && s.catalog != nil {
			if fp, _ := res["path"].(string); fp != "" {
				go func(pr MediaProbe, ts float64, ex, outFile string) {
					if resolved, rSrc := s.resolveDialogueAt(pr, ts, ex); resolved != "" && resolved != ex {
						s.catalog.EnqueueDialogueUpdate(outFile, resolved, rSrc)
					}
				}(st.Probe, tVal, dlg, fp)
			}
		}
		s.enqueueMetadataAndAI(res, instID, jsonBool(body, "skipAutoAI", false))
		res["previewUrl"] = s.registerOutputToken(res["path"].(string))
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/export/gif", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := s.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		var cropMap map[string]any
		if c, ok := body["crop"].(map[string]any); ok {
			cropMap = c
		}
		var segs []GifSegment
		if rawSegs, ok := body["segments"].([]any); ok {
			for _, it := range rawSegs {
				if sm, ok := it.(map[string]any); ok {
					segs = append(segs, GifSegment{
						Start: jsonFloat(sm, "start", 0),
						End:   jsonFloat(sm, "end", 0),
					})
				}
			}
		}
		s.mu.RLock()
		cfg := s.cfg
		s.mu.RUnlock()
		gStart := jsonFloat(body, "start", 0)
		gEnd := jsonFloat(body, "end", 3)
		explicitDlg := jsonStr(body, "dialogue", "")
		suppressLogos := jsonBool(body, "suppressLogos", cfg.SuppressLogos)
		var nicoList []NicoComment
		if jsonBool(body, "burnNicoComments", false) {
			_, nicoList = s.resolveNicoCommentsForSession(cfg, st)
		}
		res, err := exportGIFInternal(
			baseDir, st.Probe, cfg, st.ChannelName, st.EventName,
			gStart, gEnd,
			jsonStr(body, "encoder", "gifski"), jsonStr(body, "deint", "ivtc24"),
			jsonInt(body, "fps", 24), jsonInt(body, "width", 720), jsonInt(body, "quality", 95),
			jsonFloat(body, "speed", 1.0), jsonBool(body, "boomerang", false),
			cropMap, jsonBool(body, "burnSubtitles", false), suppressLogos,
			jsonStr(body, "outputDir", ""), jsonStr(body, "folderStructure", ""),
			segs, jsonStr(body, "compressLevel", "balanced"), jsonFloat(body, "maxSizeMB", 0),
			st.CapturedAt, jsonBool(body, "xCompatible", true), nicoList, true,
		)
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		rStart, rEnd := gStart, gEnd
		if len(segs) > 0 {
			rStart, rEnd = segs[0].Start, segs[len(segs)-1].End
		}
		dlg := strings.TrimSpace(explicitDlg)
		dSrc := ""
		if dlg != "" {
			dSrc = "manual"
			if aj, ok := res["_aiJob"].(AIEnrichJob); ok {
				aj.Dialogue = dlg
				res["_aiJob"] = aj
			}
		}
		s.enqueueCatalogFromResult(res, "gif", st.ChannelName, st.EventName, dlg, dSrc, "", st.Path, &rStart)
		if dlg == "" && st.Probe.HasSubtitles && s.catalog != nil {
			if fp, _ := res["path"].(string); fp != "" {
				go func(pr MediaProbe, a, b float64, outFile string) {
					if resolved, rSrc := s.resolveDialogueRange(pr, a, b, ""); resolved != "" {
						s.catalog.EnqueueDialogueUpdate(outFile, resolved, rSrc)
					}
				}(st.Probe, rStart, rEnd, fp)
			}
		}
		s.enqueueMetadataAndAI(res, instID, true)
		res["previewUrl"] = s.registerOutputToken(res["path"].(string))
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/compress_gif", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		p := strings.TrimSpace(jsonStr(body, "path", ""))
		if p == "" {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "GIF path is required"})
			return
		}
		s.mu.RLock()
		cfg := s.cfg
		s.mu.RUnlock()
		res, err := CompressExistingGIF(baseDir, p, cfg, jsonFloat(body, "maxSizeMB", 15.0), jsonStr(body, "compressLevel", "high"), jsonBool(body, "xCompatible", true))
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		var pCh, pEv, pDlg, pDSrc, pNote, pSrcPath string
		var pSrcT *float64
		if s.catalog != nil {
			if par, gErr := s.catalog.GetByID(CanonicalFileID(p)); gErr == nil && par != nil {
				pCh = par.Channel
				pEv = par.EventRaw
				pDlg = par.Dialogue
				pDSrc = par.DialogueSource
				pNote = par.SceneNote
				pSrcPath = par.SourcePath
				pSrcT = par.SourceTimeSec
			}
		}
		s.enqueueCatalogFromResult(res, "gif", pCh, pEv, pDlg, pDSrc, pNote, pSrcPath, pSrcT)
		res["previewUrl"] = s.registerOutputToken(res["path"].(string))
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/export/clip", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := s.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		var cropMap map[string]any
		if c, ok := body["crop"].(map[string]any); ok {
			cropMap = c
		}
		cStart := jsonFloat(body, "start", 0)
		cEnd := jsonFloat(body, "end", 5)
		explicitDlg := jsonStr(body, "dialogue", "")
		sceneNoteVal := jsonStr(body, "sceneNote", "")
		dlg, dSrc := s.resolveDialogueRange(st.Probe, cStart, cEnd, explicitDlg)
		s.mu.RLock()
		cfg := s.cfg
		s.mu.RUnlock()
		suppressLogos := jsonBool(body, "suppressLogos", cfg.SuppressLogos)
		var nicoList []NicoComment
		if jsonBool(body, "burnNicoComments", false) {
			_, nicoList = s.resolveNicoCommentsForSession(cfg, st)
		}
		res, err := ExportClipWithFullOptions(
			st.Probe, cfg, st.ChannelName, st.EventName,
			cStart, cEnd,
			jsonStr(body, "preset", "nvenc_h264_60"), cropMap,
			jsonBool(body, "burnSubtitles", false), suppressLogos, jsonInt(body, "cq", 17),
			jsonStr(body, "outputDir", ""), jsonStr(body, "folderStructure", ""),
			st.CapturedAt, dlg, sceneNoteVal, nil, nicoList,
		)
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		s.enqueueCatalogFromResult(res, "video", st.ChannelName, st.EventName, dlg, dSrc, sceneNoteVal, st.Path, &cStart)
		res["previewUrl"] = s.registerOutputToken(res["path"].(string))
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/detect_scroll_scenes", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := s.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		startSec := jsonFloat(body, "start", 0)
		endSec := jsonFloat(body, "end", 0)
		suppressLogos := jsonBool(body, "suppressLogos", true)
		cands, err := DetectScrollScenes(st.Probe, startSec, endSec, suppressLogos)
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{
			"ok":         true,
			"candidates": cands,
			"count":      len(cands),
		})
	})

	mux.HandleFunc("/api/export/stitch", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := s.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		var cropMap map[string]any
		if c, ok := body["crop"].(map[string]any); ok {
			cropMap = c
		}
		var tagsList []string
		for _, key := range []string{"sceneTags", "tags"} {
			if arr, ok := body[key].([]any); ok {
				for _, it := range arr {
					if str, ok := it.(string); ok {
						tagsList = append(tagsList, str)
					}
				}
			}
		}
		var embedPtr, incScenePtr *bool
		if v, ok := body["embedMetadata"]; ok && v != nil {
			b := jsonBool(body, "embedMetadata", true)
			embedPtr = &b
		}
		if v, ok := body["includeSceneInFilename"]; ok && v != nil {
			b := jsonBool(body, "includeSceneInFilename", false)
			incScenePtr = &b
		}
		preset := jsonStr(body, "enhancePreset", "")
		if preset == "" {
			preset = jsonStr(body, "preset", "")
		}
		fmtName := jsonStr(body, "format", "")
		if fmtName == "" {
			fmtName = jsonStr(body, "fmt", "png")
		}
		s.mu.RLock()
		cfg := s.cfg
		s.mu.RUnlock()
		if _, has := body["stitchUpscale"]; has {
			cfg.StitchUpscale = jsonBool(body, "stitchUpscale", cfg.StitchUpscale)
		} else if _, has := body["upscale4K"]; has {
			cfg.StitchUpscale = jsonBool(body, "upscale4K", cfg.StitchUpscale)
		}
		if _, has := body["upscaleScale"]; has {
			cfg.UpscaleScale = NormalizeUpscaleScale(jsonStr(body, "upscaleScale", cfg.UpscaleScale))
		}
		if _, has := body["upscaleMethod"]; has {
			cfg.UpscaleMethod = NormalizeUpscaleMethod(jsonStr(body, "upscaleMethod", cfg.UpscaleMethod))
		}
		sStart := jsonFloat(body, "start", 0)
		sEnd := jsonFloat(body, "end", 0)
		sceneNoteVal := jsonStr(body, "sceneNote", "")
		explicitDlg := jsonStr(body, "dialogue", "")
		res, err := exportStitchInternal(
			baseDir, st.Probe, cfg, st.ChannelName, st.EventName,
			sStart, sEnd,
			jsonFloat(body, "sampleFps", 12), jsonStr(body, "deint", "bwdif30"),
			preset, fmtName, cropMap,
			jsonBool(body, "burnSubtitles", false),
			jsonBool(body, "suppressLogos", cfg.SuppressLogos),
			jsonBool(body, "autoCrop", true),
			jsonBool(body, "copyClipboard", false),
			jsonStr(body, "outputDir", ""), jsonStr(body, "folderStructure", ""),
			st.CapturedAt, sceneNoteVal, jsonStr(body, "sceneTags", ""),
			tagsList, embedPtr, incScenePtr, false,
		)
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		dlg := strings.TrimSpace(explicitDlg)
		dSrc := ""
		if dlg != "" {
			dSrc = "manual"
			if aj, ok := res["_aiJob"].(AIEnrichJob); ok {
				aj.Dialogue = dlg
				res["_aiJob"] = aj
			}
		}
		s.enqueueCatalogFromResult(res, "panorama", st.ChannelName, st.EventName, dlg, dSrc, sceneNoteVal, st.Path, &sStart)
		if dlg == "" && st.Probe.HasSubtitles && s.catalog != nil {
			if fp, _ := res["path"].(string); fp != "" {
				go func(pr MediaProbe, a, b float64, outFile string) {
					if resolved, rSrc := s.resolveDialogueRange(pr, a, b, ""); resolved != "" {
						s.catalog.EnqueueDialogueUpdate(outFile, resolved, rSrc)
					}
				}(st.Probe, sStart, sEnd, fp)
			}
		}
		s.maybeEnqueueAI(res, instID, jsonBool(body, "skipAutoAI", false))
		res["previewUrl"] = s.registerOutputToken(res["path"].(string))
		writeJSON(w, 200, res)
	})
}

func formatVariantSummaryLabel(variants []string) string {
	var labels []string
	for _, v := range variants {
		switch v {
		case "clean":
			labels = append(labels, "通常")
		case "sub":
			labels = append(labels, "字幕")
		case "nico":
			labels = append(labels, "コメント")
		case "sub_nico":
			labels = append(labels, "字幕+コメント")
		}
	}
	return strings.Join(labels, "/")
}

func resolveCaptureStillOptions(cfg StudioConfig, meta map[string]any, isAuto, burnSub, burnNico bool) (preset, deintMode, fmtName, multiMode string, upscaleEnabled bool) {
	preset = strings.TrimSpace(jsonStr(meta, "preset", ""))
	if preset == "" {
		if isAuto && cfg.AutoCapturePreset != "" && cfg.AutoCapturePreset != "inherit" {
			preset = cfg.AutoCapturePreset
		} else {
			preset = cfg.CapturePreset
		}
	}
	if preset == "" {
		preset = "anime_ai"
	}
	deintMode = NormalizeStillDeint(jsonStr(meta, "deint", cfg.StillDeint))
	fmtName = NormalizeStillFormat(jsonStr(meta, "format", cfg.StillFormat))
	multiMode = "single"
	if !burnSub && !burnNico {
		multiMode = NormalizeInstantCaptureMode(cfg.InstantCaptureMode)
	}
	upscaleEnabled = cfg.Upscale4K || (isAuto && cfg.AutoCaptureUpscale)
	return preset, deintMode, fmtName, multiMode, upscaleEnabled
}

func (s *StudioServer) handleCaptureBytes(w http.ResponseWriter, r *http.Request) {
	if s.captureGate != nil {
		doneCap := s.captureGate.BeginForeground()
		defer doneCap()
	}
	meta := decodeTVTMetaHeader(r)
	tsBytes, err := io.ReadAll(io.LimitReader(r.Body, 96*1024*1024))
	if err != nil || len(tsBytes) < 188*10 {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "Empty or too-small TS payload"})
		return
	}
	instID := parseInstanceID(r, meta)
	inst := s.getOrCreateInstance(instID)
	s.mu.RLock()
	cfg := s.cfg
	s.mu.RUnlock()
	if _, has := meta["upscale4K"]; has {
		cfg.Upscale4K = jsonBool(meta, "upscale4K", cfg.Upscale4K)
	}
	if _, has := meta["autoCaptureUpscale"]; has {
		cfg.AutoCaptureUpscale = jsonBool(meta, "autoCaptureUpscale", cfg.AutoCaptureUpscale)
	}
	if _, has := meta["upscaleScale"]; has {
		cfg.UpscaleScale = NormalizeUpscaleScale(jsonStr(meta, "upscaleScale", cfg.UpscaleScale))
	}
	if _, has := meta["upscaleMethod"]; has {
		cfg.UpscaleMethod = NormalizeUpscaleMethod(jsonStr(meta, "upscaleMethod", cfg.UpscaleMethod))
	}
	captureAt := nicoNowFunc()

	isAuto := jsonBool(meta, "isAuto", false)
	autoMode := jsonStr(meta, "autoMode", cfg.AutoCaptureMode)
	// Pressing instant capture alone must NOT copy to clipboard; require explicitClipboard=true
	copyClip := false
	if !isAuto {
		copyClip = jsonBool(meta, "explicitClipboard", false)
	}
	burnSub := jsonBool(meta, "burnSubtitles", false)
	burnNico := jsonBool(meta, "burnNicoComments", false)
	suppressLogos := jsonBool(meta, "suppressLogos", cfg.SuppressLogos)
	var orgPtr *bool
	if v, ok := meta["organizeByProgram"]; ok && v != nil {
		b := jsonBool(meta, "organizeByProgram", true)
		orgPtr = &b
	}
	chName := jsonStr(meta, "channelName", "")
	evName := jsonStr(meta, "eventName", "")
	evText := jsonStr(meta, "eventText", "")
	svcID := jsonInt(meta, "serviceId", 0)
	vidPID := jsonInt(meta, "videoPid", 0)
	subPID := jsonInt(meta, "subtitlePid", 0)
	preset, deintMode, fmtName, multiMode, _ := resolveCaptureStillOptions(cfg, meta, isAuto, burnSub, burnNico)
	var liveNicoAt *time.Time
	if burnNico || multiMode == "with_sub_nico" {
		t := captureAt
		liveNicoAt = &t
	}
	evName = enrichEventNameWithEpisode(evName, evText, "", tsBytes, svcID)
	res, err := captureFromTSBytesInternal(
		baseDir, tsBytes, cfg,
		chName, evName,
		svcID, vidPID, subPID, preset, deintMode, fmtName, nil,
		burnSub, suppressLogos, copyClip, isAuto, autoMode,
		jsonStr(meta, "outputDir", ""), orgPtr, jsonStr(meta, "folderStructure", ""),
		nil, true, liveNicoAt, multiMode,
	)
	if err != nil {
		writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.enqueueCatalogFromResult(res, "still", chName, evName, "", "", "", "", nil)
	savedPaths := extractResultPaths(res)
	s.finalizeCaptureARIBDialogue(res, tsBytes, savedPaths, cfg.TempDir, svcID, vidPID, subPID, float64(cfg.CaptureDelayMs)/1000.0)
	s.enqueueMetadataAndAI(res, instID, false)
	if isAuto {
		s.mu.Lock()
		inst.AutoStatus.Active = true
		inst.AutoStatus.Mode = autoMode
		if sk, _ := res["skipped"].(bool); sk {
			inst.AutoStatus.Skipped++
			autoCopy := inst.AutoStatus
			s.mu.Unlock()
			s.broadcast(instID, map[string]any{"type": "auto_status", "autoStatus": autoCopy})
			writeJSON(w, 200, res)
			return
		}
		inst.AutoStatus.Saved++
		inst.AutoStatus.LastFile, _ = res["filename"].(string)
		autoCopy := inst.AutoStatus
		s.mu.Unlock()
		res["previewUrl"] = s.registerOutputToken(res["path"].(string))
		s.broadcast(instID, map[string]any{
			"type":       "auto_status",
			"source":     "auto",
			"autoStatus": autoCopy,
			"result":     res,
			"message":    formatCaptureToast("自動連写保存", res, savedPaths),
		})
		writeJSON(w, 200, res)
		return
	}
	res["previewUrl"] = s.registerOutputToken(res["path"].(string))
	toastPrefix := "即座に画像保存"
	if burnSub {
		toastPrefix = "字幕付きキャプチャ"
	}
	s.broadcast(instID, map[string]any{
		"type":    "toast",
		"source":  "instant",
		"message": formatCaptureToast(toastPrefix, res, savedPaths),
		"result":  res,
	})
	writeJSON(w, 200, res)
}

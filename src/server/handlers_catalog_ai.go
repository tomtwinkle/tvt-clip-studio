package main

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func (s *StudioServer) registerCatalogAndAIRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/ai/status", func(w http.ResponseWriter, r *http.Request) {
		if s.localAI == nil {
			writeJSON(w, 200, map[string]any{"ok": true, "available": false, "mode": "off"})
			return
		}
		st := s.localAI.Status()
		st["backfillActive"] = s.aiBackfillActive.Load()
		if s.catalog != nil {
			if n, err := s.catalog.CountAIPending(); err == nil {
				st["pendingCount"] = n
			}
		}
		writeJSON(w, 200, st)
	})

	mux.HandleFunc("/api/ai_analyze_frame", func(w http.ResponseWriter, r *http.Request) {
		if s.localAI == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "Local AI manager unavailable"})
			return
		}
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := s.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		t := jsonFloat(body, "t", 0)
		deint := jsonStr(body, "deint", "bwdif60")
		img, _, err := s.frameCache.GetFrameImage(st.Probe, t, deint)
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if cropMap, ok := body["crop"].(map[string]any); ok {
			cw, ch := st.Probe.DisplayWidth, st.Probe.DisplayHeight
			if cw <= 0 || ch <= 0 {
				cw, ch = img.Bounds().Dx(), img.Bounds().Dy()
			}
			if cb := NormalizeCrop(cropMap, cw, ch); cb != nil {
				if subIm, ok := img.(interface {
					SubImage(r image.Rectangle) image.Image
				}); ok {
					img = subIm.SubImage(image.Rect(cb.X, cb.Y, cb.X+cb.W, cb.Y+cb.H))
				}
			}
		}
		aiRes, aErr := s.localAI.AnalyzeImageWithDialogue(img, st.ChannelName, st.EventName, jsonStr(body, "dialogue", ""))
		if aErr != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": aErr.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{
			"ok":         true,
			"caption":    aiRes.Caption,
			"cutType":    aiRes.CutType,
			"tags":       aiRes.Tags,
			"characters": aiRes.Characters,
			"webSources": aiRes.WebSources,
			"ocr":        aiRes.OCR,
			"model":      aiRes.Model,
			"elapsedSec": aiRes.ElapsedSec,
		})
	})

	mux.HandleFunc("/api/ai/analyze_sakuga", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		catID := strings.TrimSpace(jsonStr(body, "id", ""))
		if catID != "" {
			if s.catalog == nil {
				writeJSON(w, 503, map[string]any{"ok": false, "error": "catalog unavailable"})
				return
			}
			rec, err := s.catalog.GetByID(catID)
			if err != nil || rec == nil {
				writeJSON(w, 404, map[string]any{"ok": false, "error": "対象ファイルが見つかりません"})
				return
			}
			var frames []image.Image
			if rec.MediaType == "video" || rec.MediaType == "gif" {
				dur := rec.DurationSec
				if dur <= 0.2 {
					dur = 2.0
				}
				for i := 0; i < 6; i++ {
					ts := dur * (float64(i) + 0.5) / 6.0
					pngBytes, pErr := runFFmpegPipe("-ss", fmt.Sprintf("%.3f", ts), "-i", rec.FilePath, "-frames:v", "1", "-f", "image2pipe", "-vcodec", "png", "-")
					if pErr == nil {
						if im, _, dErr := image.Decode(bytes.NewReader(pngBytes)); dErr == nil {
							frames = append(frames, im)
						}
					}
				}
			}
			if len(frames) == 0 {
				if raw, rErr := os.ReadFile(rec.FilePath); rErr == nil {
					if im, _, dErr := image.Decode(bytes.NewReader(raw)); dErr == nil {
						frames = append(frames, im)
					}
				}
			}
			if len(frames) == 0 {
				if pngBytes, pErr := runFFmpegPipe("-i", rec.FilePath, "-frames:v", "1", "-f", "image2pipe", "-vcodec", "png", "-"); pErr == nil {
					if im, _, dErr := image.Decode(bytes.NewReader(pngBytes)); dErr == nil {
						frames = append(frames, im)
					}
				}
			}
			evHint := rec.EventRaw
			if evHint == "" {
				evHint = strings.TrimSpace(rec.Program + " " + rec.Episode)
			}
			res, aErr := s.localAI.AnalyzeSakugaCut(frames, rec.Channel, evHint, 0, rec.DurationSec)
			if aErr != nil {
				writeJSON(w, 500, map[string]any{"ok": false, "error": aErr.Error()})
				return
			}
			var updated *CatalogRecord
			if len(res.Tags) > 0 {
				merged := mergeUniqueTags(splitSceneTags(rec.Tags), res.Tags)
				updated, _ = s.catalog.UpdateEditable(CatalogEditPatch{
					ID:        rec.ID,
					Program:   rec.Program,
					Episode:   rec.Episode,
					Channel:   rec.Channel,
					Dialogue:  rec.Dialogue,
					SceneCut:  rec.SceneCut,
					SceneNote: rec.SceneNote,
					OCRText:   rec.OCRText,
					Tags:      strings.Join(merged, ", "),
				})
			}
			writeJSON(w, 200, map[string]any{"ok": true, "sakuga": res, "item": updated})
			return
		}

		instID := parseInstanceID(r, body)
		st, err := s.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		tCur := jsonFloat(body, "t", 0)
		cStart := jsonFloat(body, "start", -1)
		cEnd := jsonFloat(body, "end", -1)
		if cStart < 0 || cEnd <= cStart || cEnd-cStart > 20.0 {
			cStart = math.Max(0, tCur-1.25)
			cEnd = math.Min(st.Probe.Duration, tCur+1.25)
		}
		if cEnd <= cStart {
			cEnd = math.Min(st.Probe.Duration, cStart+0.5)
		}
		deint := jsonStr(body, "deint", "bwdif60")
		const sampleCount = 6
		var frames []image.Image
		for i := 0; i < sampleCount; i++ {
			frac := float64(i) / float64(sampleCount-1)
			ts := cStart + (cEnd-cStart)*frac
			if im, _, fErr := s.frameCache.GetFrameImage(st.Probe, ts, deint); fErr == nil && im != nil {
				frames = append(frames, im)
			}
		}
		if len(frames) == 0 {
			writeJSON(w, 500, map[string]any{"ok": false, "error": "カットのフレーム抽出に失敗しました"})
			return
		}
		res, aErr := s.localAI.AnalyzeSakugaCut(frames, st.ChannelName, st.EventName, cStart, cEnd)
		if aErr != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": aErr.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "sakuga": res})
	})

	mux.HandleFunc("/api/ocr_frame", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := s.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		t := jsonFloat(body, "t", 0)
		deint := jsonStr(body, "deint", "bwdif60")
		pngBytes, _, err := s.frameCache.GetFramePNG(st.Probe, t, deint)
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if cropMap, ok := body["crop"].(map[string]any); ok {
			if img, _, dErr := image.Decode(bytes.NewReader(pngBytes)); dErr == nil {
				cw, ch := st.Probe.DisplayWidth, st.Probe.DisplayHeight
				if cw <= 0 || ch <= 0 {
					cw, ch = img.Bounds().Dx(), img.Bounds().Dy()
				}
				if cb := NormalizeCrop(cropMap, cw, ch); cb != nil {
					if subIm, ok := img.(interface {
						SubImage(r image.Rectangle) image.Image
					}); ok {
						cropped := subIm.SubImage(image.Rect(cb.X, cb.Y, cb.X+cb.W, cb.Y+cb.H))
						var buf bytes.Buffer
						if eErr := png.Encode(&buf, cropped); eErr == nil && buf.Len() > 0 {
							pngBytes = buf.Bytes()
						}
					}
				}
			}
		}
		s.mu.RLock()
		tmpDir := s.cfg.TempDir
		s.mu.RUnlock()
		txt := OCRImageWindowsJA(pngBytes, tmpDir)
		writeJSON(w, 200, map[string]any{"ok": true, "text": txt})
	})

	mux.HandleFunc("/api/catalog/status", func(w http.ResponseWriter, r *http.Request) {
		if s.catalog == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "catalog unavailable"})
			return
		}
		writeJSON(w, 200, s.catalog.Status())
	})

	mux.HandleFunc("/api/catalog/facets", func(w http.ResponseWriter, r *http.Request) {
		if s.catalog == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "catalog unavailable"})
			return
		}
		res, err := s.catalog.Facets(r.URL.Query().Get("program"))
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/catalog/search", func(w http.ResponseWriter, r *http.Request) {
		if s.catalog == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "catalog unavailable"})
			return
		}
		q := r.URL.Query()
		lim, _ := strconv.Atoi(q.Get("limit"))
		off, _ := strconv.Atoi(q.Get("offset"))
		res, err := s.catalog.Search(CatalogQuery{
			Q:         q.Get("q"),
			MediaType: q.Get("mediaType"),
			Program:   q.Get("program"),
			Episode:   q.Get("episode"),
			DateFrom:  q.Get("dateFrom"),
			DateTo:    q.Get("dateTo"),
			Dialogue:  q.Get("dialogue"),
			Scene:     q.Get("scene"),
			Tag:       q.Get("tag"),
			Sort:      q.Get("sort"),
			Limit:     lim,
			Offset:    off,
		})
		if err != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/catalog/item", func(w http.ResponseWriter, r *http.Request) {
		if s.catalog == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "catalog unavailable"})
			return
		}
		rec, err := s.catalog.GetByID(r.URL.Query().Get("id"))
		if err != nil {
			writeJSON(w, 404, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "item": rec})
	})

	mux.HandleFunc("/api/catalog/update", func(w http.ResponseWriter, r *http.Request) {
		if s.catalog == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "catalog unavailable"})
			return
		}
		body := readJSONBody(r)
		patch := CatalogEditPatch{
			ID:        jsonStr(body, "id", ""),
			Program:   jsonStr(body, "program", ""),
			Episode:   jsonStr(body, "episode", ""),
			Channel:   jsonStr(body, "channel", ""),
			Dialogue:  jsonStr(body, "dialogue", ""),
			SceneCut:  jsonStr(body, "sceneCut", ""),
			SceneNote: jsonStr(body, "sceneNote", ""),
			OCRText:   jsonStr(body, "ocrText", ""),
			Tags:      jsonStr(body, "tags", ""),
		}
		rec, err := s.catalog.UpdateEditable(patch)
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		go AutoLearnFromEditedTags(rec.Program, rec.FilePath, rec.SceneNote, splitSceneTags(rec.Tags))
		s.broadcast(1, map[string]any{"type": "catalog_updated", "id": rec.ID, "path": rec.FilePath})
		writeJSON(w, 200, map[string]any{"ok": true, "item": rec})
	})

	mux.HandleFunc("/api/ai/learn_character", func(w http.ResponseWriter, r *http.Request) {
		if s.catalog == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "catalog unavailable"})
			return
		}
		body := readJSONBody(r)
		id := jsonStr(body, "id", "")
		charName := strings.TrimSpace(jsonStr(body, "name", ""))
		if id == "" || charName == "" {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "id とキャラクター名が必要です"})
			return
		}
		rec, err := s.catalog.GetByID(id)
		if err != nil || rec == nil {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "対象ファイルが見つかりません"})
			return
		}
		prog := strings.TrimSpace(rec.Program)
		if prog == "" {
			prog, _ = ParseProgramAndEpisode(rec.EventRaw, rec.Channel)
		}
		cand, lErr := SaveLearnedCharacterFromFile(prog, charName, rec.FilePath, rec.SceneNote)
		if lErr != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": lErr.Error()})
			return
		}
		// Prepend learned character name into item's tags and re-embed into metadata
		mergedTags := mergeUniqueTags([]string{charName}, splitSceneTags(rec.Tags))
		updated, _ := s.catalog.UpdateEditable(CatalogEditPatch{
			ID:        rec.ID,
			Program:   rec.Program,
			Episode:   rec.Episode,
			Channel:   rec.Channel,
			Dialogue:  rec.Dialogue,
			SceneCut:  rec.SceneCut,
			SceneNote: rec.SceneNote,
			OCRText:   rec.OCRText,
			Tags:      strings.Join(mergedTags, ", "),
		})
		writeJSON(w, 200, map[string]any{"ok": true, "candidate": cand, "item": updated})
	})

	mux.HandleFunc("/api/catalog/delete", func(w http.ResponseWriter, r *http.Request) {
		if s.catalog == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "catalog unavailable"})
			return
		}
		body := readJSONBody(r)
		id := jsonStr(body, "id", "")
		if err := s.catalog.DeleteByID(id); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "id": id})
	})

	mux.HandleFunc("/api/catalog/scan", func(w http.ResponseWriter, r *http.Request) {
		if s.catalog == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "catalog unavailable"})
			return
		}
		s.mu.RLock()
		cfg := s.cfg
		s.mu.RUnlock()
		if r.URL.Query().Get("sync") == "1" {
			cnt, err := s.catalog.ScanDirectoriesSync(cfg)
			if err != nil {
				writeJSON(w, 409, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true, "started": true, "count": cnt})
			return
		}
		started := s.catalog.ScanDirectoriesAsync(cfg)
		writeJSON(w, 200, map[string]any{"ok": true, "started": started, "scanning": true})
	})

	mux.HandleFunc("/api/catalog/ai_analyze", func(w http.ResponseWriter, r *http.Request) {
		if s.catalog == nil || s.localAI == nil {
			writeJSON(w, 503, map[string]any{"ok": false, "error": "Catalog or Local AI unavailable"})
			return
		}
		body := readJSONBody(r)
		id := jsonStr(body, "id", "")
		rec, err := s.catalog.GetByID(id)
		if err != nil || rec == nil {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "Item not found"})
			return
		}
		updated, aiRes, aErr := s.analyzeCatalogRecord(*rec, false)
		if aErr != nil {
			writeJSON(w, 500, map[string]any{"ok": false, "error": aErr.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "item": updated, "ai": aiRes})
	})

	mux.HandleFunc("/api/catalog/thumb", func(w http.ResponseWriter, r *http.Request) {
		if s.catalog == nil {
			http.Error(w, "catalog unavailable", 503)
			return
		}
		rec, err := s.catalog.GetByID(r.URL.Query().Get("id"))
		if err != nil || rec == nil {
			http.NotFound(w, r)
			return
		}
		s.mu.RLock()
		tmpD := s.cfg.TempDir
		s.mu.RUnlock()
		tp, err := EnsureThumbnail(rec, tmpD)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=86400")
		http.ServeFile(w, r, tp)
	})

	mux.HandleFunc("/api/catalog/file", func(w http.ResponseWriter, r *http.Request) {
		if s.catalog == nil {
			http.Error(w, "catalog unavailable", 503)
			return
		}
		rec, err := s.catalog.GetByID(r.URL.Query().Get("id"))
		if err != nil || rec == nil {
			http.NotFound(w, r)
			return
		}
		dp := resolveExistingOutputPath(rec.FilePath)
		if dp == "" {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, dp)
	})

	mux.HandleFunc("/api/settings", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		dirKeys := map[string]string{}
		for _, dk := range []string{"stillOutputDir", "gifOutputDir", "clipOutputDir", "tempDir", "nicoCommentsDir", "subtitlesDir"} {
			if _, has := body[dk]; has {
				rawVal := strings.TrimSpace(jsonStr(body, dk, ""))
				if (dk == "nicoCommentsDir" || dk == "subtitlesDir") && rawVal == "" {
					continue
				}
				ok, norm, errMsg := validateWritableDir(rawVal)
				if !ok {
					writeJSON(w, 400, map[string]any{"ok": false, "error": errMsg})
					return
				}
				dirKeys[dk] = norm
			}
		}

		s.mu.Lock()
		if v, ok := dirKeys["stillOutputDir"]; ok {
			s.cfg.StillOutputDir = v
		}
		if v, ok := dirKeys["gifOutputDir"]; ok {
			s.cfg.GifOutputDir = v
		}
		if v, ok := dirKeys["clipOutputDir"]; ok {
			s.cfg.ClipOutputDir = v
		}
		if v, ok := dirKeys["tempDir"]; ok {
			s.cfg.TempDir = v
			setLogPath(filepath.Join(v, "TVTClipStudio_server.log"))
			s.sessionsDir = filepath.Join(v, "Sessions")
			_ = os.MkdirAll(s.sessionsDir, 0755)
			for id, inst := range s.sessions {
				if inst.CurrentState != nil {
					_ = atomicWriteJSON(filepath.Join(s.sessionsDir, fmt.Sprintf("active_state_%d.json", id)), inst.CurrentState)
				}
			}
		}
		prevCapPreset := s.cfg.CapturePreset
		presetUpdated := false
		if preset := strings.TrimSpace(jsonStr(body, "capturePreset", "")); preset != "" {
			s.cfg.CapturePreset = preset
			presetUpdated = true
		}
		autoPresetRaw := strings.TrimSpace(jsonStr(body, "autoCapturePreset", ""))
		if autoPresetRaw != "" {
			s.cfg.AutoCapturePreset = autoPresetRaw
		}
		if presetUpdated && (autoPresetRaw == "" || (autoPresetRaw == prevCapPreset && autoPresetRaw != "inherit")) {
			s.cfg.AutoCapturePreset = s.cfg.CapturePreset
		}
		if _, has := body["stillFormat"]; has {
			s.cfg.StillFormat = NormalizeStillFormat(jsonStr(body, "stillFormat", s.cfg.StillFormat))
		}
		if _, has := body["stillDeint"]; has {
			s.cfg.StillDeint = NormalizeStillDeint(jsonStr(body, "stillDeint", s.cfg.StillDeint))
		}
		if autoMode := strings.TrimSpace(jsonStr(body, "autoCaptureMode", "")); autoMode != "" {
			s.cfg.AutoCaptureMode = autoMode
		}
		if _, has := body["folderStructure"]; has {
			fsName := strings.TrimSpace(jsonStr(body, "folderStructure", ""))
			if !validFolderStructures[fsName] {
				s.mu.Unlock()
				writeJSON(w, 400, map[string]any{"ok": false, "error": "不正なフォルダ構成: " + fsName})
				return
			}
			s.cfg.FolderStructure = fsName
			s.cfg.OrganizeByProgram = fsName != "flat"
		} else if _, has := body["organizeByProgram"]; has {
			org := jsonBool(body, "organizeByProgram", true)
			s.cfg.OrganizeByProgram = org
			if org {
				s.cfg.FolderStructure = "program_episode"
			} else {
				s.cfg.FolderStructure = "flat"
			}
		}
		if _, has := body["customSubdirTemplate"]; has {
			s.cfg.CustomSubdirTemplate = strings.TrimSpace(jsonStr(body, "customSubdirTemplate", ""))
		}
		if _, has := body["customFilenameTemplate"]; has {
			ft := strings.TrimSpace(jsonStr(body, "customFilenameTemplate", ""))
			if ft == "" {
				ft = "{date}_{time}_{ms}"
			}
			s.cfg.CustomFilenameTemplate = ft
		}
		if _, has := body["autoCaptureIntervalMs"]; has {
			ms := jsonInt(body, "autoCaptureIntervalMs", s.cfg.AutoCaptureIntervalMs)
			s.cfg.AutoCaptureIntervalMs = max(500, min(60000, ms))
		}
		if _, has := body["stillCopyClipboard"]; has {
			s.cfg.StillCopyClipboard = jsonBool(body, "stillCopyClipboard", s.cfg.StillCopyClipboard)
		}
		if _, has := body["autoCaptureSkipDuplicate"]; has {
			s.cfg.AutoCaptureSkipDuplicate = jsonBool(body, "autoCaptureSkipDuplicate", s.cfg.AutoCaptureSkipDuplicate)
		}
		if _, has := body["autoCaptureSkipBlack"]; has {
			s.cfg.AutoCaptureSkipBlack = jsonBool(body, "autoCaptureSkipBlack", s.cfg.AutoCaptureSkipBlack)
		}
		if _, has := body["autoCaptureDuplicateThreshold"]; has {
			f := jsonFloat(body, "autoCaptureDuplicateThreshold", s.cfg.AutoCaptureDuplicateThresh)
			s.cfg.AutoCaptureDuplicateThresh = max(0.1, min(50.0, f))
		}
		if _, has := body["autoCaptureSceneThreshold"]; has {
			f := jsonFloat(body, "autoCaptureSceneThreshold", s.cfg.AutoCaptureSceneThresh)
			s.cfg.AutoCaptureSceneThresh = max(1.0, min(80.0, f))
		}
		if _, has := body["captureDelayMs"]; has {
			ms := jsonInt(body, "captureDelayMs", s.cfg.CaptureDelayMs)
			s.cfg.CaptureDelayMs = max(50, min(3000, ms))
		}
		if _, has := body["embedSearchMetadata"]; has {
			s.cfg.EmbedSearchMetadata = jsonBool(body, "embedSearchMetadata", s.cfg.EmbedSearchMetadata)
		}
		if _, has := body["includeSceneInFilename"]; has {
			s.cfg.IncludeSceneInFilename = jsonBool(body, "includeSceneInFilename", s.cfg.IncludeSceneInFilename)
		}
		if _, has := body["ringBufferMB"]; has {
			mb := jsonInt(body, "ringBufferMB", s.cfg.RingBufferMB)
			s.cfg.RingBufferMB = max(64, min(8192, mb))
		}
		if _, has := body["maxRewindMinutes"]; has {
			rm := jsonInt(body, "maxRewindMinutes", s.cfg.MaxRewindMinutes)
			s.cfg.MaxRewindMinutes = max(1, min(30, rm))
		}
		if _, has := body["defaultDumpSeconds"]; has {
			ds := jsonInt(body, "defaultDumpSeconds", s.cfg.DefaultDumpSeconds)
			s.cfg.DefaultDumpSeconds = max(5, min(1800, ds))
		}
		if _, has := body["quickClipSeconds"]; has {
			qs := jsonInt(body, "quickClipSeconds", s.cfg.QuickClipSeconds)
			s.cfg.QuickClipSeconds = max(3, min(1800, qs))
		}
		if _, has := body["autoLocalAIMetadata"]; has {
			s.cfg.AutoLocalAIMetadata = jsonBool(body, "autoLocalAIMetadata", s.cfg.AutoLocalAIMetadata)
		}
		if m := strings.TrimSpace(jsonStr(body, "localAIMode", "")); m == "llama_server" || m == "openai_api" || m == "off" {
			s.cfg.LocalAIMode = m
		}
		if _, has := body["localAIEndpoint"]; has {
			s.cfg.LocalAIEndpoint = strings.TrimSpace(jsonStr(body, "localAIEndpoint", ""))
		}
		if m := strings.TrimSpace(jsonStr(body, "localAIModel", "")); m != "" {
			s.cfg.LocalAIModel = m
		}
		if _, has := body["localAIIdleSec"]; has {
			isec := jsonInt(body, "localAIIdleSec", s.cfg.LocalAIIdleSec)
			s.cfg.LocalAIIdleSec = max(30, min(1800, isec))
		}
		if _, has := body["suppressLogos"]; has {
			s.cfg.SuppressLogos = jsonBool(body, "suppressLogos", s.cfg.SuppressLogos)
		}
		if _, has := body["upscale4K"]; has {
			s.cfg.Upscale4K = jsonBool(body, "upscale4K", s.cfg.Upscale4K)
		}
		if _, has := body["upscaleScale"]; has {
			s.cfg.UpscaleScale = NormalizeUpscaleScale(jsonStr(body, "upscaleScale", s.cfg.UpscaleScale))
		}
		if _, has := body["upscaleMethod"]; has {
			s.cfg.UpscaleMethod = NormalizeUpscaleMethod(jsonStr(body, "upscaleMethod", s.cfg.UpscaleMethod))
		}
		if _, has := body["autoCaptureUpscale"]; has {
			s.cfg.AutoCaptureUpscale = jsonBool(body, "autoCaptureUpscale", s.cfg.AutoCaptureUpscale)
		}
		if _, has := body["stitchUpscale"]; has {
			s.cfg.StitchUpscale = jsonBool(body, "stitchUpscale", s.cfg.StitchUpscale)
		}
		if _, has := body["enableWebCharacterSearch"]; has {
			s.cfg.EnableWebCharacterSearch = jsonBool(body, "enableWebCharacterSearch", s.cfg.EnableWebCharacterSearch)
		}
		if v, ok := dirKeys["nicoCommentsDir"]; ok {
			s.cfg.NicoCommentsDir = v
		}
		if v, ok := dirKeys["subtitlesDir"]; ok {
			s.cfg.SubtitlesDir = v
		}
		if _, has := body["nicoJKLogDir"]; has {
			rawJK := strings.TrimSpace(jsonStr(body, "nicoJKLogDir", ""))
			if rawJK != "" {
				s.cfg.NicoJKLogDir = filepath.Clean(rawJK)
			} else {
				s.cfg.NicoJKLogDir = ""
			}
		}
		if _, has := body["autoFetchNicoComments"]; has {
			s.cfg.AutoFetchNicoComments = jsonBool(body, "autoFetchNicoComments", s.cfg.AutoFetchNicoComments)
		}
		if v := strings.TrimSpace(jsonStr(body, "subtitleFontName", "")); v != "" {
			s.cfg.SubtitleFontName = v
		}
		if _, has := body["subtitleFontSize"]; has {
			s.cfg.SubtitleFontSize = max(20, min(140, jsonInt(body, "subtitleFontSize", s.cfg.SubtitleFontSize)))
		}
		if v := strings.TrimSpace(jsonStr(body, "subtitleFontColor", "")); v != "" {
			s.cfg.SubtitleFontColor = v
		}
		if _, has := body["subtitleBgOpacity"]; has {
			f := jsonFloat(body, "subtitleBgOpacity", s.cfg.SubtitleBgOpacity)
			if f < 0 {
				f = 0
			} else if f > 1 {
				f = 1
			}
			s.cfg.SubtitleBgOpacity = f
		}
		if _, has := body["instantCaptureMode"]; has {
			m := strings.ToLower(strings.TrimSpace(jsonStr(body, "instantCaptureMode", "")))
			if !validInstantCaptureModes[m] {
				s.mu.Unlock()
				writeJSON(w, 400, map[string]any{"ok": false, "error": "invalid instantCaptureMode"})
				return
			}
			s.cfg.InstantCaptureMode = m
		}
		dbChanged := false
		if _, has := body["catalogDbPath"]; has {
			rawDB := strings.TrimSpace(jsonStr(body, "catalogDbPath", ""))
			if rawDB != "" {
				cleanDB := filepath.Clean(rawDB)
				okDir, _, errMsg := validateWritableDir(filepath.Dir(cleanDB))
				if !okDir {
					s.mu.Unlock()
					writeJSON(w, 400, map[string]any{"ok": false, "error": errMsg})
					return
				}
				if !strings.EqualFold(cleanDB, filepath.Clean(s.cfg.CatalogDBPath)) {
					s.cfg.CatalogDBPath = cleanDB
					dbChanged = true
				}
			}
		}
		cfgCopy := s.cfg
		s.mu.Unlock()

		if s.localAI != nil {
			s.localAI.UpdateConfig(cfgCopy)
			s.kickAIBackfill()
		}
		if s.catalog != nil {
			s.catalog.UpdateConfig(cfgCopy)
			if dbChanged {
				dataDir := resolveStudioDataDir(baseDir, cfgCopy)
				SetCastCacheDataDir(dataDir)
				LoadLogoProfilesFromDir(dataDir)
				go s.catalog.InitialScanIfNeeded(cfgCopy)
			}
		}
		_ = SaveIniConfig(baseDir, iniPath, cfgCopy)
		writeJSON(w, 200, map[string]any{"ok": true, "settings": cfgCopy})
	})

	mux.HandleFunc("/api/shutdown", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true})
		s.triggerShutdown()
	})
}

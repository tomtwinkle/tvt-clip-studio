package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func (s *StudioServer) registerMediaAndSubtitleRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/frame", func(w http.ResponseWriter, r *http.Request) {
		instID := parseInstanceID(r, nil)
		st, err := s.resolveSessionState(instID, r.URL.Query().Get("path"))
		if err != nil || st == nil {
			http.Error(w, "No media loaded", 404)
			return
		}
		t, _ := strconv.ParseFloat(r.URL.Query().Get("t"), 64)
		deint := r.URL.Query().Get("deint")
		if deint == "" {
			deint = "bwdif60"
		}
		dir := 0
		if d, dErr := strconv.Atoi(r.URL.Query().Get("dir")); dErr == nil {
			if d < 0 {
				dir = -1
			} else if d > 0 {
				dir = 1
			}
		}
		stepSec, _ := strconv.ParseFloat(r.URL.Query().Get("step"), 64)
		opts := FrameFetchOpts{
			Dir:     dir,
			Mode:    strings.TrimSpace(r.URL.Query().Get("mode")),
			StepSec: stepSec,
		}
		if r.URL.Query().Get("prefetch") == "1" {
			s.frameCache.PrefetchAround(st.Probe, t, deint, opts)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		fmtName := r.URL.Query().Get("fmt")
		var data []byte
		var actualT float64
		ctype := "image/jpeg"
		if fmtName == "png" {
			data, actualT, err = s.frameCache.GetFramePNG(st.Probe, t, deint)
			ctype = "image/png"
		} else {
			data, actualT, err = s.frameCache.GetFrameJPEGWithOptions(r.Context(), st.Probe, t, deint, opts)
		}
		if err != nil {
			if errors.Is(err, context.Canceled) || r.Context().Err() != nil {
				return
			}
			http.Error(w, err.Error(), 500)
			return
		}
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("X-Actual-Time", fmt.Sprintf("%.4f", actualT))
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(data)
	})

	mux.HandleFunc("/api/preview_stream", func(w http.ResponseWriter, r *http.Request) {
		instID := parseInstanceID(r, nil)
		st, err := s.resolveSessionState(instID, r.URL.Query().Get("path"))
		if err != nil || st == nil {
			http.Error(w, "No media loaded", http.StatusNotFound)
			return
		}
		if _, stErr := os.Stat(st.Probe.Path); stErr != nil {
			http.Error(w, "Media file not found", http.StatusNotFound)
			return
		}
		startSec, _ := strconv.ParseFloat(r.URL.Query().Get("start"), 64)
		durSec, _ := strconv.ParseFloat(r.URL.Query().Get("dur"), 64)
		deint := strings.TrimSpace(r.URL.Query().Get("deint"))
		if deint == "" {
			deint = "bwdif60"
		}
		args, err := BuildPreviewStreamArgs(st.Probe, startSec, durSec, deint)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		cmd := exec.CommandContext(r.Context(), ffmpegExe(), args...)
		hideCmdWindow(cmd)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		reaped := false
		cleanupCmd := func() {
			if reaped {
				return
			}
			reaped = true
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
		}
		defer cleanupCmd()

		buf := make([]byte, 64*1024)
		var firstN int
		var readErr error
		for firstN == 0 && readErr == nil {
			firstN, readErr = stdout.Read(buf)
		}
		if firstN == 0 {
			errMsg := summarizeFFmpegStderr(stderr.String(), 300)
			if errMsg == "" && readErr != nil && readErr != io.EOF {
				errMsg = readErr.Error()
			}
			if errMsg == "" {
				errMsg = "preview stream produced no output"
			}
			http.Error(w, errMsg, http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("X-Preview-Mime", PreviewStreamMIMEType(st.Probe))
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		flusher, hasFlusher := w.(http.Flusher)

		if _, wErr := w.Write(buf[:firstN]); wErr != nil {
			return
		}
		if hasFlusher {
			flusher.Flush()
		}
		for {
			n, rErr := stdout.Read(buf)
			if n > 0 {
				if _, wErr := w.Write(buf[:n]); wErr != nil {
					return
				}
				if hasFlusher {
					flusher.Flush()
				}
			}
			if rErr != nil {
				break
			}
		}
		reaped = true
		_ = cmd.Wait()
	})

	mux.HandleFunc("/api/waveform", func(w http.ResponseWriter, r *http.Request) {
		instID := parseInstanceID(r, nil)
		st, err := s.resolveSessionState(instID, r.URL.Query().Get("path"))
		if err != nil || st == nil {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		_, wavePath, ch := s.ensureAudioTask(instID, st)
		if ch == nil {
			if raw, rErr := os.ReadFile(wavePath); rErr == nil {
				var wf WaveformResult
				if json.Unmarshal(raw, &wf) == nil {
					writeJSON(w, 200, map[string]any{
						"ok":        true,
						"status":    "ready",
						"hasAudio":  wf.HasAudio,
						"peaks":     wf.Peaks,
						"duration":  wf.Duration,
						"offsetSec": wf.OffsetSec,
					})
					return
				}
			}
		}
		hasAud := st.Probe.AudioStreamIndex != nil || st.Probe.AudioPID > 0
		status := "ready"
		if hasAud {
			status = "preparing"
		}
		writeJSON(w, 200, map[string]any{
			"ok":       true,
			"status":   status,
			"hasAudio": hasAud,
			"peaks":    []float64{},
			"duration": st.Probe.Duration,
		})
	})

	mux.HandleFunc("/api/audio", func(w http.ResponseWriter, r *http.Request) {
		instID := parseInstanceID(r, nil)
		st, err := s.resolveSessionState(instID, r.URL.Query().Get("path"))
		if err != nil || st == nil {
			http.Error(w, "No media loaded", 404)
			return
		}
		audioPath, _, ch := s.ensureAudioTask(instID, st)
		if ch != nil {
			select {
			case <-ch:
			case <-time.After(15 * time.Second):
				http.Error(w, "Audio preparation timed out", 503)
				return
			}
		}
		f, err := os.Open(audioPath)
		if err != nil {
			http.Error(w, "No audio track", 404)
			return
		}
		defer f.Close()
		info, _ := f.Stat()
		w.Header().Set("Content-Type", "audio/mp4")
		w.Header().Set("Cache-Control", "no-store")
		http.ServeContent(w, r, filepath.Base(audioPath), info.ModTime(), f)
	})

	mux.HandleFunc("/api/filmstrip", func(w http.ResponseWriter, r *http.Request) {
		instID := parseInstanceID(r, nil)
		st, err := s.resolveSessionState(instID, r.URL.Query().Get("path"))
		if err != nil || st == nil {
			writeJSON(w, 200, map[string]any{"thumbs": []any{}})
			return
		}
		cnt, _ := strconv.Atoi(r.URL.Query().Get("count"))
		if cnt <= 0 {
			cnt = 14
		}
		writeJSON(w, 200, map[string]any{"thumbs": GetFilmstrip(st.Probe, cnt)})
	})

	mux.HandleFunc("/api/burst_thumbs", func(w http.ResponseWriter, r *http.Request) {
		instID := parseInstanceID(r, nil)
		st, err := s.resolveSessionState(instID, r.URL.Query().Get("path"))
		if err != nil || st == nil {
			writeJSON(w, 200, map[string]any{"items": []any{}})
			return
		}
		t, _ := strconv.ParseFloat(r.URL.Query().Get("t"), 64)
		deint := r.URL.Query().Get("deint")
		if deint == "" {
			deint = "bwdif60"
		}
		cnt, _ := strconv.Atoi(r.URL.Query().Get("count"))
		if cnt <= 0 {
			cnt = 15
		}
		writeJSON(w, 200, map[string]any{"items": GetBurstThumbs(st.Probe, t, deint, cnt)})
	})

	mux.HandleFunc("/api/output_file", func(w http.ResponseWriter, r *http.Request) {
		tok := r.URL.Query().Get("token")
		s.mu.RLock()
		p := s.outputTokens[tok]
		s.mu.RUnlock()
		if p == "" {
			http.NotFound(w, r)
			return
		}
		dp := resolveExistingOutputPath(p)
		if dp == "" {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, dp)
	})

	mux.HandleFunc("/api/open_folder", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		target := jsonStr(body, "path", "")
		if dp := resolveExistingOutputPath(target); dp != "" {
			target = dp
		}
		if OpenExplorerSelect(target) {
			writeJSON(w, 200, map[string]any{"ok": true})
		} else {
			writeJSON(w, 404, map[string]any{"ok": false})
		}
	})

	mux.HandleFunc("/api/open_dir", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		p, ok, fb := OpenExplorerDir(jsonStr(body, "path", ""), jsonBool(body, "create", true))
		if ok {
			writeJSON(w, 200, map[string]any{"ok": true, "path": p, "fallback": fb})
		} else {
			writeJSON(w, 404, map[string]any{"ok": false, "error": fmt.Sprintf("Folder not found: %s", p)})
		}
	})

	mux.HandleFunc("/api/copy_file_clipboard", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		dp := resolveExistingOutputPath(jsonStr(body, "path", ""))
		if dp == "" {
			writeJSON(w, 404, map[string]any{"ok": false})
			return
		}
		ok, mode := CopyFileOrImageToClipboard(dp)
		writeJSON(w, 200, map[string]any{"ok": ok, "mode": mode})
	})

	mux.HandleFunc("/api/browse_file", func(w http.ResponseWriter, r *http.Request) {
		chosen := BrowseFileDialog(baseDir)
		writeJSON(w, 200, map[string]any{"ok": chosen != "", "path": chosen})
	})

	mux.HandleFunc("/api/browse_folder", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		s.mu.RLock()
		defDir := s.cfg.StillOutputDir
		s.mu.RUnlock()
		initDir := jsonStr(body, "initialDir", defDir)
		title := jsonStr(body, "title", "保存先フォルダを選択")
		chosen := BrowseFolderDialog(baseDir, initDir, title)
		writeJSON(w, 200, map[string]any{"ok": chosen != "", "path": chosen})
	})

	mux.HandleFunc("/api/preview_path", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		inst := s.getOrCreateInstance(instID)
		s.mu.RLock()
		cfg := s.cfg
		st := inst.CurrentState
		s.mu.RUnlock()

		var ch, ev string
		if _, has := body["channelName"]; has {
			ch = jsonStr(body, "channelName", "")
		} else if st != nil {
			ch = st.ChannelName
		}
		if _, has := body["eventName"]; has {
			ev = jsonStr(body, "eventName", "")
		} else if st != nil {
			ev = st.EventName
		}
		isSample := ev == "" && st == nil
		if isSample {
			if ch == "" {
				ch = "TV"
			}
			ev = "サンプル番組 #01 [字]"
		}
		var subTmplPtr, fileTmplPtr *string
		if _, ok := body["customSubdirTemplate"]; ok {
			v := jsonStr(body, "customSubdirTemplate", "")
			subTmplPtr = &v
		}
		if _, ok := body["customFilenameTemplate"]; ok {
			v := jsonStr(body, "customFilenameTemplate", "")
			fileTmplPtr = &v
		}
		res := ResolveOutputPreview(
			cfg, jsonStr(body, "kind", "still"), ch, ev,
			jsonStr(body, "outputDir", ""), jsonStr(body, "folderStructure", ""),
			subTmplPtr, fileTmplPtr, jsonStr(body, "ext", ""), jsonStr(body, "tag", ""),
		)
		res["isSample"] = isSample
		writeJSON(w, 200, res)
	})

	mux.HandleFunc("/api/normalize_folders", func(w http.ResponseWriter, r *http.Request) {
		s.mu.RLock()
		roots := []string{filepath.Clean(s.cfg.StillOutputDir), filepath.Clean(s.cfg.GifOutputDir), filepath.Clean(s.cfg.ClipOutputDir)}
		s.mu.RUnlock()
		seen := make(map[string]bool)
		var results []map[string]any
		renCnt, mrgCnt, movCnt := 0, 0, 0
		for _, rt := range roots {
			abs, _ := filepath.Abs(rt)
			key := strings.ToLower(abs)
			if seen[key] {
				continue
			}
			seen[key] = true
			others := make(map[string]bool)
			for _, o := range roots {
				oAbs, _ := filepath.Abs(o)
				okKey := strings.ToLower(oAbs)
				if okKey != key {
					others[okKey] = true
				}
			}
			res := NormalizeAndMergeOutputDirs(rt, others)
			results = append(results, res)
			renCnt += len(res["renamedDirs"].([]string))
			mrgCnt += len(res["mergedDirs"].([]string))
			movCnt += res["movedFiles"].(int)
		}
		s.mu.RLock()
		cfgForScan := s.cfg
		s.mu.RUnlock()
		if s.catalog != nil {
			s.catalog.ScanDirectoriesAsync(cfgForScan)
		}
		writeJSON(w, 200, map[string]any{
			"ok":           true,
			"results":      results,
			"renamedCount": renCnt,
			"mergedCount":  mrgCnt,
			"movedFiles":   movCnt,
		})
	})

	mux.HandleFunc("/api/nico_comments/save", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := s.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		var raw []byte
		if srcPath := strings.TrimSpace(jsonStr(body, "commentFilePath", "")); srcPath != "" {
			b, rErr := os.ReadFile(srcPath)
			if rErr != nil {
				writeJSON(w, 400, map[string]any{"ok": false, "error": rErr.Error()})
				return
			}
			raw = b
		} else {
			raw = []byte(jsonStr(body, "content", ""))
		}
		s.mu.RLock()
		cfg := s.cfg
		s.mu.RUnlock()
		savedPath, comments, sErr := SaveNicoCommentsForMedia(cfg, st.Path, st.ChannelName, st.EventName, raw)
		if sErr != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": sErr.Error()})
			return
		}
		s.invalidateNicoEmptyCache(st.Path)
		writeJSON(w, 200, map[string]any{
			"ok":       true,
			"path":     savedPath,
			"count":    len(comments),
			"comments": comments,
		})
	})

	mux.HandleFunc("/api/nico_comments/get", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := s.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 200, map[string]any{"ok": true, "count": 0, "comments": []NicoComment{}})
			return
		}
		s.mu.RLock()
		cfg := s.cfg
		s.mu.RUnlock()
		res := s.resolveNicoCommentsDetailedForSession(cfg, st)
		comments := res.Comments
		if comments == nil {
			comments = []NicoComment{}
		}
		writeJSON(w, 200, map[string]any{
			"ok":       true,
			"path":     res.SavedPath,
			"source":   res.Source,
			"count":    len(comments),
			"jkId":     res.JKID,
			"hint":     res.Hint,
			"comments": comments,
		})
	})

	mux.HandleFunc("/api/subtitle_cues", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := s.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 200, map[string]any{"ok": true, "hasSubtitles": false, "cues": []SubtitleCue{}, "dialogues": []DialogueSpan{}})
			return
		}
		s.mu.RLock()
		cfgSnap := s.cfg
		s.mu.RUnlock()
		if !st.Probe.HasSubtitles && st.Probe.SubtitleStreamIndex == nil && st.Probe.SubtitlePID <= 0 {
			if _, saved := LoadSavedARIBSubtitles(cfgSnap, st.Path); len(saved) > 0 {
				s.subCache.SetCues(st.Probe, saved)
				writeJSON(w, 200, map[string]any{"ok": true, "hasSubtitles": true, "cues": saved, "count": len(saved), "dialogues": BuildDialogueSpans(saved)})
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true, "hasSubtitles": false, "cues": []SubtitleCue{}, "dialogues": []DialogueSpan{}})
			return
		}
		// Prefer native libaribb24 ASS cues (preserves per-speaker ARIB colors like green/yellow/cyan/white)
		subDir := strings.TrimSpace(cfgSnap.SubtitlesDir)
		if subDir == "" {
			subDir = filepath.Join(cfgSnap.TempDir, "Subtitles")
		}
		assCachePath := filepath.Join(subDir, subtitleMediaKey(st.Path)+".ass")
		if rawASS, rErr := os.ReadFile(assCachePath); rErr == nil && len(rawASS) > 0 && hasCurrentASSCacheMarker(string(rawASS)) {
			if colorCues := ExtractARIBCuesWithColors(string(rawASS)); len(colorCues) > 0 {
				s.subCache.SetCues(st.Probe, colorCues)
				writeJSON(w, 200, map[string]any{"ok": true, "hasSubtitles": true, "cues": colorCues, "count": len(colorCues), "dialogues": BuildDialogueSpans(colorCues)})
				return
			}
		} else if exASS, aErr := ExtractARIBSubtitlesASS(st.Probe); aErr == nil && strings.Contains(exASS, "Dialogue:") {
			markedASS := stampASSCacheMarker(exASS)
			_ = atomicWriteFile(assCachePath, []byte(markedASS), 0644)
			if colorCues := ExtractARIBCuesWithColors(markedASS); len(colorCues) > 0 {
				s.subCache.SetCues(st.Probe, colorCues)
				writeJSON(w, 200, map[string]any{"ok": true, "hasSubtitles": true, "cues": colorCues, "count": len(colorCues), "dialogues": BuildDialogueSpans(colorCues)})
				return
			}
		}
		if _, saved := LoadSavedARIBSubtitles(cfgSnap, st.Path); len(saved) > 0 {
			s.subCache.SetCues(st.Probe, saved)
			writeJSON(w, 200, map[string]any{"ok": true, "hasSubtitles": true, "cues": saved, "count": len(saved), "dialogues": BuildDialogueSpans(saved)})
			return
		}
		cues, cErr := s.subCache.GetCues(st.Probe)
		if cErr != nil || cues == nil {
			cues = []SubtitleCue{}
		}
		if len(cues) > 0 {
			go func(c StudioConfig, p, ch, ev string, cs []SubtitleCue) {
				_, _, _ = SaveARIBSubtitlesForMedia(c, p, ch, ev, cs)
			}(cfgSnap, st.Path, st.ChannelName, st.EventName, cues)
		}
		writeJSON(w, 200, map[string]any{"ok": true, "hasSubtitles": true, "cues": cues, "count": len(cues), "dialogues": BuildDialogueSpans(cues)})
	})

	mux.HandleFunc("/api/subtitle_at", func(w http.ResponseWriter, r *http.Request) {
		body := readJSONBody(r)
		instID := parseInstanceID(r, body)
		st, err := s.resolveSessionState(instID, jsonStr(body, "path", ""))
		if err != nil || st == nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "No media loaded"})
			return
		}
		if !st.Probe.HasSubtitles && st.Probe.SubtitleStreamIndex == nil && st.Probe.SubtitlePID <= 0 {
			writeJSON(w, 200, map[string]any{"ok": true, "hasSubtitles": false, "dialogue": "", "cueCount": 0})
			return
		}
		cues, cErr := s.subCache.GetCues(st.Probe)
		if cErr != nil {
			writeJSON(w, 200, map[string]any{"ok": true, "hasSubtitles": true, "dialogue": "", "cueCount": 0, "error": cErr.Error()})
			return
		}
		if len(cues) > 0 {
			s.mu.RLock()
			cfgSnap := s.cfg
			s.mu.RUnlock()
			if _, existing := LoadSavedARIBSubtitles(cfgSnap, st.Path); len(existing) == 0 {
				go func(c StudioConfig, p, ch, ev string, cs []SubtitleCue) {
					_, _, _ = SaveARIBSubtitlesForMedia(c, p, ch, ev, cs)
				}(cfgSnap, st.Path, st.ChannelName, st.EventName, cues)
			}
		}
		var dlg string
		if _, hasEnd := body["end"]; hasEnd {
			dlg = LookupDialogueRange(cues, jsonFloat(body, "start", 0), jsonFloat(body, "end", 0))
		} else {
			dlg = LookupDialogueAt(cues, jsonFloat(body, "t", 0))
		}
		writeJSON(w, 200, map[string]any{
			"ok":           true,
			"hasSubtitles": true,
			"dialogue":     dlg,
			"cueCount":     len(cues),
		})
	})
}

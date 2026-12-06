package main

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Automatic AI metadata backfill.
//
// Save-time enrichment (LocalAIManager.EnqueueEnrich) only covers single still
// captures and panoramas with embedding enabled. Everything else in the library
// (burst shots, GIF/WebP animations, video clips, files captured before the LLM
// was set up, or captured with embedding disabled) used to require pressing
// "AI分析で補完". This loop picks those catalog rows (ai_enriched = FALSE) in the
// background whenever automatic AI metadata is enabled and the LLM backend is
// available, so no button press is needed.

const (
	aiBackfillStartupDelay  = 30 * time.Second
	aiBackfillIdleInterval  = 2 * time.Minute
	aiBackfillBusyRetry     = 5 * time.Second
	aiBackfillItemGap       = 1500 * time.Millisecond
	aiBackfillKickSettle    = 8 * time.Second
	aiBackfillFailureTTL    = 6 * time.Hour
	aiBackfillErrorPause    = 5 * time.Minute
	aiBackfillMaxBackendErr = 3
	aiBackfillFetchLimit    = 16
)

var errAIImageLoad = errors.New("AI解析用の画像を読み込めませんでした")

// kickAIBackfill wakes the backfill loop (non-blocking) after new catalog rows.
func (s *StudioServer) kickAIBackfill() {
	if s == nil || s.aiBackfillKick == nil {
		return
	}
	select {
	case s.aiBackfillKick <- struct{}{}:
	default:
	}
}

// broadcastAll sends an SSE payload to every connected Studio instance.
func (s *StudioServer) broadcastAll(payload any) {
	s.mu.RLock()
	ids := make([]int, 0, len(s.sessions))
	for id := range s.sessions {
		ids = append(ids, id)
	}
	s.mu.RUnlock()
	for _, id := range ids {
		s.broadcast(id, payload)
	}
}

// backfillWait sleeps for d, returning early when kicked (after a settle delay so
// the async catalog writer can flush the new rows). Returns false on shutdown.
func (s *StudioServer) backfillWait(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-s.shutdownCh:
		return false
	case <-t.C:
		return true
	case <-s.aiBackfillKick:
		settle := time.NewTimer(aiBackfillKickSettle)
		defer settle.Stop()
		select {
		case <-s.shutdownCh:
			return false
		case <-settle.C:
			return true
		}
	}
}

func (s *StudioServer) runAIBackfillLoop() {
	failed := make(map[string]time.Time)
	backendErrs := 0
	wait := aiBackfillStartupDelay
	for {
		if !s.backfillWait(wait) {
			s.aiBackfillActive.Store(false)
			return
		}
		wait = aiBackfillIdleInterval
		if s.localAI == nil || s.catalog == nil || !s.localAI.AutoAnalyzeEnabled() || s.catalog.IsScanning() {
			s.aiBackfillActive.Store(false)
			continue
		}
		if s.localAI.HasPendingJobs() {
			wait = aiBackfillBusyRetry
			continue
		}

		now := time.Now()
		exclude := make([]string, 0, len(failed))
		for id, t := range failed {
			if now.Sub(t) >= aiBackfillFailureTTL {
				delete(failed, id)
				continue
			}
			exclude = append(exclude, id)
		}
		recs, err := s.catalog.ListAIPending(aiBackfillFetchLimit, exclude)
		if err != nil {
			s.aiBackfillActive.Store(false)
			continue
		}
		var rec *CatalogRecord
		for i := range recs {
			if s.localAI.IsTrackedBySaveJob(recs[i].ID) {
				continue
			}
			rec = &recs[i]
			break
		}
		if rec == nil {
			s.aiBackfillActive.Store(false)
			if len(recs) > 0 {
				// Only rows handled by save-time jobs remain; re-check soon.
				wait = aiBackfillBusyRetry
			}
			continue
		}

		s.aiBackfillActive.Store(true)
		updated, aiRes, aErr := s.analyzeCatalogRecord(*rec, true)
		select {
		case <-s.shutdownCh:
			s.aiBackfillActive.Store(false)
			return
		default:
		}
		if aErr != nil {
			failed[rec.ID] = time.Now()
			logMsg("[local-ai] Backfill skipped %s: %v", rec.FileName, aErr)
			if !errors.Is(aErr, errAIImageLoad) {
				backendErrs++
				if backendErrs >= aiBackfillMaxBackendErr {
					backendErrs = 0
					s.aiBackfillActive.Store(false)
					wait = aiBackfillErrorPause
					continue
				}
			}
			wait = aiBackfillItemGap
			continue
		}
		backendErrs = 0
		logMsg("[local-ai] Backfill enriched %s (cut=%s, tags=%d, %.2fs)", rec.FileName, updated.SceneCut, len(aiRes.Tags), aiRes.ElapsedSec)
		s.broadcastAll(map[string]any{
			"type": "catalog_ai_enriched",
			"id":   updated.ID,
			"item": updated,
		})
		wait = aiBackfillItemGap
	}
}

// loadCatalogImageForAI decodes a representative frame of a catalog item.
func loadCatalogImageForAI(rec CatalogRecord) (image.Image, error) {
	if _, err := os.Stat(rec.FilePath); err != nil {
		return nil, fmt.Errorf("%w: %v", errAIImageLoad, err)
	}
	ext := strings.ToLower(strings.TrimPrefix(rec.Ext, "."))
	if ext == "" {
		ext = strings.ToLower(strings.TrimPrefix(filepath.Ext(rec.FilePath), "."))
	}
	if ext == "png" || ext == "jpg" || ext == "jpeg" || ext == "gif" {
		if raw, err := os.ReadFile(rec.FilePath); err == nil {
			if img, _, dErr := image.Decode(bytes.NewReader(raw)); dErr == nil && img != nil {
				return img, nil
			}
		}
	}
	args := []string{}
	if ext == "mp4" || ext == "mkv" || ext == "ts" {
		args = append(args, "-ss", fmt.Sprintf("%.3f", videoAISeekSec(rec.DurationSec)))
	}
	args = append(args, "-i", rec.FilePath, "-frames:v", "1", "-f", "image2pipe", "-vcodec", "png", "-")
	pngBytes, err := runFFmpegPipe(args...)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errAIImageLoad, err)
	}
	img, _, err := image.Decode(bytes.NewReader(pngBytes))
	if err != nil || img == nil {
		return nil, fmt.Errorf("%w: %v", errAIImageLoad, err)
	}
	return img, nil
}

// videoAISeekSec picks a representative timestamp for a video clip.
func videoAISeekSec(durationSec float64) float64 {
	if durationSec > 2.0 {
		return math.Min(2.0, durationSec*0.25)
	}
	return 0.5
}

// mergeCatalogAIPatch merges an AI analysis into a catalog record.
// preserveNote keeps an existing (user-written) scene note and appends the caption;
// otherwise the caption replaces the note (manual re-analysis).
func mergeCatalogAIPatch(rec CatalogRecord, ai LocalAIAnalysis, preserveNote bool) CatalogEditPatch {
	var tags []string
	seen := make(map[string]bool, len(ai.Characters)+len(ai.Tags)+4)
	addTag := func(t string) {
		t = strings.TrimSpace(t)
		if t != "" && !seen[t] {
			seen[t] = true
			tags = append(tags, t)
		}
	}
	for _, t := range ai.Characters {
		addTag(t)
	}
	for _, t := range splitSceneTags(rec.Tags) {
		addTag(t)
	}
	for _, t := range ai.Tags {
		addTag(t)
	}

	cut := strings.TrimSpace(rec.SceneCut)
	if (cut == "" || cut == "通常カット") && strings.TrimSpace(ai.CutType) != "" {
		cut = strings.TrimSpace(ai.CutType)
	}

	caption := strings.TrimSpace(ai.Caption)
	note := strings.TrimSpace(rec.SceneNote)
	if preserveNote {
		if caption != "" && !strings.Contains(note, caption) {
			if note == "" {
				note = caption
			} else {
				note += " / " + caption
			}
		}
	} else if caption != "" {
		note = caption
	}

	ocr := strings.TrimSpace(ai.OCR)
	if ocr == "" {
		ocr = rec.OCRText
	}

	return CatalogEditPatch{
		ID:             rec.ID,
		Program:        rec.Program,
		Episode:        rec.Episode,
		Channel:        rec.Channel,
		Dialogue:       rec.Dialogue,
		SceneCut:       cut,
		SceneNote:      note,
		OCRText:        ocr,
		Tags:           strings.Join(tags, ", "),
		MarkAIEnriched: true,
	}
}

// analyzeCatalogRecord runs the LLM on a catalog item and stores the merged result
// (flagging it ai_enriched) in DuckDB. Shared by the manual button and the backfill.
func (s *StudioServer) analyzeCatalogRecord(rec CatalogRecord, preserveNote bool) (*CatalogRecord, LocalAIAnalysis, error) {
	if s.catalog == nil || s.localAI == nil {
		return nil, LocalAIAnalysis{}, errors.New("Catalog or Local AI unavailable")
	}
	img, err := loadCatalogImageForAI(rec)
	if err != nil {
		return nil, LocalAIAnalysis{}, err
	}
	evHint := rec.EventRaw
	if evHint == "" {
		evHint = strings.TrimSpace(rec.Program + " " + rec.Episode)
	}
	aiRes, err := s.localAI.AnalyzeImageWithDialogue(img, rec.Channel, evHint, rec.Dialogue)
	if err != nil {
		return nil, LocalAIAnalysis{}, err
	}
	updated, err := s.catalog.UpdateEditable(mergeCatalogAIPatch(rec, aiRes, preserveNote))
	if err != nil {
		return nil, aiRes, err
	}
	return updated, aiRes, nil
}

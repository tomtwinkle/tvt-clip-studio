package main

import (
	"bytes"
	"image"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// MetaWriteJob represents a background still/GIF metadata embedding task that
// executes asynchronously after the output file is written to disk.
type MetaWriteJob struct {
	FilePath      string
	Ext           string
	Channel       string
	Event         string
	DT            time.Time
	Width         int
	Height        int
	HasCrop       bool
	BurnSubtitles bool
	IsLive        bool
	Preset        string
	SceneNote     string
	RangeText     string
	UserTags      []string
	TimeSec       *float64
	Prebuilt      *StillMetadata
	GIFIncludeXMP bool
	AIJob         *AIEnrichJob
	AfterWrite    func(filePath string)
}

// MetaWriteQueue runs ordered background metadata writes before forwarding any
// chained AI enrichment jobs so base metadata never overwrites AI tags.
type MetaWriteQueue struct {
	ch      chan MetaWriteJob
	localAI *LocalAIManager
	wg      sync.WaitGroup
	once    sync.Once
	mu      sync.Mutex
	closed  bool
}

func NewMetaWriteQueue(localAI *LocalAIManager, workers int) *MetaWriteQueue {
	if workers <= 0 {
		workers = 2
	}
	q := &MetaWriteQueue{
		ch:      make(chan MetaWriteJob, 256),
		localAI: localAI,
	}
	for i := 0; i < workers; i++ {
		q.wg.Add(1)
		go q.worker()
	}
	return q
}

func (q *MetaWriteQueue) Enqueue(job MetaWriteJob) bool {
	if q == nil || strings.TrimSpace(job.FilePath) == "" {
		return false
	}
	q.mu.Lock()
	closed := q.closed
	q.mu.Unlock()
	if closed {
		return false
	}
	select {
	case q.ch <- job:
		return true
	default:
		return false
	}
}

func (q *MetaWriteQueue) Stop(timeout time.Duration) {
	if q == nil {
		return
	}
	q.once.Do(func() {
		q.mu.Lock()
		q.closed = true
		close(q.ch)
		q.mu.Unlock()
	})
	if timeout <= 0 {
		q.wg.Wait()
		return
	}
	done := make(chan struct{})
	go func() {
		q.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

func (q *MetaWriteQueue) worker() {
	defer q.wg.Done()
	for job := range q.ch {
		processMetaWriteJob(job, q.localAI)
	}
}

func processMetaWriteJob(job MetaWriteJob, localAI *LocalAIManager) {
	if strings.TrimSpace(job.FilePath) == "" {
		return
	}
	ext := strings.ToLower(strings.TrimPrefix(job.Ext, "."))
	if ext == "" {
		ext = strings.ToLower(strings.TrimPrefix(filepath.Ext(job.FilePath), "."))
	}

	if job.Prebuilt != nil {
		if ext == "gif" {
			_ = EmbedGIFMetadataWithOptions(job.FilePath, *job.Prebuilt, job.GIFIncludeXMP)
		} else {
			_ = EmbedMetadataOnFile(job.FilePath, ext, *job.Prebuilt)
		}
	} else {
		raw, err := os.ReadFile(job.FilePath)
		if err != nil {
			return
		}
		var decImg image.Image
		if im, _, dErr := image.Decode(bytes.NewReader(raw)); dErr == nil {
			decImg = im
		}
		w, h := job.Width, job.Height
		if decImg != nil && (w <= 0 || h <= 0) {
			w, h = decImg.Bounds().Dx(), decImg.Bounds().Dy()
		}
		sc := AnalyzeStillScene(decImg, job.HasCrop, job.Preset, job.BurnSubtitles, job.Event, "通常カット")
		m := BuildStillMetadata(job.Channel, job.Event, job.DT, w, h, &sc, job.SceneNote, job.UserTags, job.TimeSec, job.IsLive, job.RangeText)
		if err := EmbedMetadataOnFile(job.FilePath, ext, m); err != nil {
			logMsg("[meta-queue] Embed failed for %s: %v", filepath.Base(job.FilePath), err)
		}
		if job.AIJob != nil {
			if job.AIJob.Width <= 0 || job.AIJob.Height <= 0 {
				job.AIJob.Width, job.AIJob.Height = w, h
			}
			if job.AIJob.CutType == "" || job.AIJob.CutType == "通常カット" {
				job.AIJob.CutType = sc.CutType
			}
			if len(job.AIJob.BaseVisualTags) == 0 && len(sc.VisualTags) > 0 {
				job.AIJob.BaseVisualTags = append([]string{}, sc.VisualTags...)
			}
		}
	}

	if job.AfterWrite != nil {
		job.AfterWrite(job.FilePath)
	}
	if job.AIJob != nil && localAI != nil {
		localAI.EnqueueEnrich(*job.AIJob)
	}
}

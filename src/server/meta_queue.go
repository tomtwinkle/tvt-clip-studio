package main

import (
	"bytes"
	"image"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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
	StagedTemp    bool
	InstanceID    int
}

// MetaWriteQueue runs ordered background metadata writes before forwarding any
// chained AI enrichment jobs so base metadata never overwrites AI tags.
type MetaWriteQueue struct {
	ch          chan MetaWriteJob
	localAI     *LocalAIManager
	gate        *CapturePriorityGate
	onFinalized func(instID int, filePath string, sizeBytes int64)
	drainCh     chan struct{}
	wg          sync.WaitGroup
	once        sync.Once
	mu          sync.Mutex
	closed      bool
}

func NewMetaWriteQueue(localAI *LocalAIManager, workers int) *MetaWriteQueue {
	if workers <= 0 {
		workers = 2
	}
	q := &MetaWriteQueue{
		ch:      make(chan MetaWriteJob, 256),
		localAI: localAI,
		drainCh: make(chan struct{}),
	}
	for i := 0; i < workers; i++ {
		q.wg.Add(1)
		go q.worker()
	}
	return q
}

func (q *MetaWriteQueue) SetCaptureGate(g *CapturePriorityGate) {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.gate = g
	q.mu.Unlock()
}

func (q *MetaWriteQueue) SetOnFinalized(fn func(instID int, filePath string, sizeBytes int64)) {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.onFinalized = fn
	q.mu.Unlock()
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
		close(q.drainCh)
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
		q.mu.Lock()
		for {
			select {
			case job, ok := <-q.ch:
				if !ok {
					q.mu.Unlock()
					return
				}
				if job.StagedTemp {
					_, _, _ = finalizeTempOutput(job.FilePath)
				}
			default:
				q.mu.Unlock()
				return
			}
		}
	}
}

func (q *MetaWriteQueue) worker() {
	defer q.wg.Done()
	for job := range q.ch {
		q.mu.Lock()
		gate := q.gate
		onFin := q.onFinalized
		q.mu.Unlock()
		gate.WaitUntilQuiet(q.drainCh)
		processMetaWriteJob(job, q.localAI, onFin)
	}
}

func processMetaWriteJob(job MetaWriteJob, localAI *LocalAIManager, onFinalized func(instID int, filePath string, sizeBytes int64)) {
	if strings.TrimSpace(job.FilePath) == "" {
		return
	}
	diskPath := resolveStagedOrFinalPath(job.FilePath, job.StagedTemp)
	if diskPath == "" {
		return
	}
	ext := strings.ToLower(strings.TrimPrefix(job.Ext, "."))
	if ext == "" {
		ext = strings.ToLower(strings.TrimPrefix(filepath.Ext(job.FilePath), "."))
	}

	if job.Prebuilt != nil {
		if ext == "gif" {
			_ = EmbedGIFMetadataWithOptions(diskPath, *job.Prebuilt, job.GIFIncludeXMP)
		} else {
			_ = EmbedMetadataOnFile(diskPath, ext, *job.Prebuilt)
		}
	} else {
		raw, err := os.ReadFile(diskPath)
		if err != nil {
			if job.StagedTemp {
				if renamed, sz, fErr := finalizeTempOutput(job.FilePath); fErr == nil && renamed && onFinalized != nil {
					onFinalized(max(1, job.InstanceID), job.FilePath, sz)
				}
			}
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
		if err := EmbedMetadataOnFile(diskPath, ext, m); err != nil {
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

	if job.StagedTemp {
		if renamed, sz, fErr := finalizeTempOutput(job.FilePath); fErr == nil && renamed && onFinalized != nil {
			onFinalized(max(1, job.InstanceID), job.FilePath, sz)
		}
	}
	if job.AfterWrite != nil {
		job.AfterWrite(job.FilePath)
	}
	if job.AIJob != nil && localAI != nil {
		aiCopy := *job.AIJob
		aiCopy.StagedTemp = false
		if aiCopy.InstanceID <= 0 {
			aiCopy.InstanceID = max(1, job.InstanceID)
		}
		localAI.EnqueueEnrich(aiCopy)
	}
}

// EnhanceJob represents a background ESRGAN super-resolution upgrade that replaces
// a fast initial still image atomically once GPU upscaling completes.
type EnhanceJob struct {
	BaseDir       string
	TempDir       string
	SrcTSPath     string
	OwnsTS        bool
	Probe         MediaProbe
	TargetT       float64
	Deint          string
	Preset         string
	UpscaleMethod  string
	UpscaleEnabled bool
	Ext            string
	Channel       string
	Event         string
	EncArgs       []string
	DispW         int
	DispH         int
	TargetW       int
	TargetH       int
	SuppressLogos bool
	CropBox       *CropBox
	AribASS       string
	NicoASS       string
	FilePath      string
	DT            time.Time
	UseEmbed      bool
	MetaJob       *MetaWriteJob
	InstanceID    int
	StagedTemp    bool
}

// EnhanceQueue serializes Vulkan ESRGAN upscaling on a single worker goroutine
// to avoid GPU/VRAM contention and chains metadata + AI jobs upon completion.
type EnhanceQueue struct {
	ch          chan EnhanceJob
	metaQueue   *MetaWriteQueue
	localAI     *LocalAIManager
	gate        *CapturePriorityGate
	onFinalized func(instID int, filePath string, sizeBytes int64)
	drainCh     chan struct{}
	pending     atomic.Int32
	onEnhanced  func(job EnhanceJob, sizeBytes int64, elapsedSec float64)
	extractFn           func(probe MediaProbe, targetT, preMargin float64, filterChain, outPNG string) error
	upscaleFn           func(baseDir, inPNG, preset string, dispW, dispH int) (*image.NRGBA, bool)
	upscaleWithMethodFn func(baseDir, inPNG, preset, upscaleMethod string, upscaleEnabled bool, dispW, dispH int) (*image.NRGBA, bool)
	wg         sync.WaitGroup
	once       sync.Once
	mu         sync.Mutex
	closed     bool
}

func NewEnhanceQueue(
	metaQueue *MetaWriteQueue,
	localAI *LocalAIManager,
	onEnhanced func(job EnhanceJob, sizeBytes int64, elapsedSec float64),
) *EnhanceQueue {
	q := &EnhanceQueue{
		ch:         make(chan EnhanceJob, 64),
		metaQueue:  metaQueue,
		localAI:    localAI,
		drainCh:    make(chan struct{}),
		onEnhanced: onEnhanced,
		extractFn:  extractFrameToPNG,
		upscaleFn:  nil,
	}
	q.wg.Add(1)
	go q.worker()
	return q
}

func (q *EnhanceQueue) SetCaptureGate(g *CapturePriorityGate) {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.gate = g
	q.mu.Unlock()
}

func (q *EnhanceQueue) SetOnFinalized(fn func(instID int, filePath string, sizeBytes int64)) {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.onFinalized = fn
	q.mu.Unlock()
}

func (q *EnhanceQueue) HasPending() bool {
	if q == nil {
		return false
	}
	return q.pending.Load() > 0 || len(q.ch) > 0
}

func (q *EnhanceQueue) Enqueue(job EnhanceJob) bool {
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
		q.pending.Add(1)
		return true
	default:
		return false
	}
}

func (q *EnhanceQueue) Stop(timeout time.Duration) {
	if q == nil {
		return
	}
	q.once.Do(func() {
		q.mu.Lock()
		q.closed = true
		close(q.drainCh)
		close(q.ch)
		q.mu.Unlock()
	})
	cleanup := func() {
		for job := range q.ch {
			q.pending.Add(-1)
			if job.StagedTemp {
				_, _, _ = finalizeTempOutput(job.FilePath)
			}
			if job.OwnsTS && job.SrcTSPath != "" {
				_ = os.Remove(job.SrcTSPath)
			}
		}
	}
	if timeout <= 0 {
		q.wg.Wait()
		cleanup()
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
		q.mu.Lock()
		for {
			select {
			case job, ok := <-q.ch:
				if !ok {
					q.mu.Unlock()
					return
				}
				if job.StagedTemp {
					_, _, _ = finalizeTempOutput(job.FilePath)
				}
				if job.OwnsTS && job.SrcTSPath != "" {
					_ = os.Remove(job.SrcTSPath)
				}
				q.pending.Add(-1)
			default:
				q.mu.Unlock()
				return
			}
		}
	}
}

func (q *EnhanceQueue) worker() {
	defer q.wg.Done()
	for job := range q.ch {
		q.mu.Lock()
		gate := q.gate
		q.mu.Unlock()
		gate.WaitUntilQuiet(q.drainCh)
		q.processEnhanceJob(job)
	}
}

func (q *EnhanceQueue) processEnhanceJob(job EnhanceJob) {
	defer q.pending.Add(-1)
	t0 := time.Now()
	if job.OwnsTS && job.SrcTSPath != "" {
		defer os.Remove(job.SrcTSPath)
	}
	q.mu.Lock()
	onFin := q.onFinalized
	q.mu.Unlock()
	fallbackMeta := func() {
		if job.MetaJob != nil {
			mj := *job.MetaJob
			mj.StagedTemp = job.StagedTemp
			if mj.InstanceID <= 0 {
				mj.InstanceID = max(1, job.InstanceID)
			}
			if q.metaQueue != nil && q.metaQueue.Enqueue(mj) {
				return
			}
			processMetaWriteJob(mj, q.localAI, onFin)
			return
		}
		if job.StagedTemp {
			if renamed, sz, fErr := finalizeTempOutput(job.FilePath); fErr == nil && renamed && onFin != nil {
				onFin(max(1, job.InstanceID), job.FilePath, sz)
			}
		}
	}

	if resolveStagedOrFinalPath(job.FilePath, job.StagedTemp) == "" {
		return
	}
	tmpDir, err := os.MkdirTemp(job.TempDir, "tvtesr_")
	if err != nil {
		fallbackMeta()
		return
	}
	defer os.RemoveAll(tmpDir)

	extractFn := q.extractFn
	if extractFn == nil {
		extractFn = extractFrameToPNG
	}
	basePNG := filepath.Join(tmpDir, "base.png")
	srcW, srcH := job.Probe.SrcWidth, job.Probe.SrcHeight
	if srcW <= 0 || srcH <= 0 {
		srcW, srcH = job.DispW, job.DispH
	}
	chainAI := buildStillFilterChain(job.Preset, job.Deint, srcW, srcH, true)
	if err := extractFn(job.Probe, job.TargetT, 0.75, chainAI, basePNG); err != nil {
		fallbackMeta()
		return
	}
	outTargetW, outTargetH := job.TargetW, job.TargetH
	if outTargetW <= 0 || outTargetH <= 0 {
		outTargetW, outTargetH = job.DispW, job.DispH
	}
	runUpscale := func(inPNG string) (*image.NRGBA, bool) {
		switch {
		case q.upscaleWithMethodFn != nil:
			return q.upscaleWithMethodFn(job.BaseDir, inPNG, job.Preset, job.UpscaleMethod, job.UpscaleEnabled, outTargetW, outTargetH)
		case q.upscaleFn != nil:
			return q.upscaleFn(job.BaseDir, inPNG, job.Preset, outTargetW, outTargetH)
		default:
			return runVulkanESRGANImageWithMethod(job.BaseDir, inPNG, job.Preset, job.UpscaleMethod, job.UpscaleEnabled, outTargetW, outTargetH)
		}
	}
	workImg, ok := runUpscale(basePNG)
	if !ok || workImg == nil {
		fallbackMeta()
		return
	}
	if isCorruptConcealedFrame(workImg) {
		retryT := math.Max(0, job.TargetT-0.15)
		if job.TargetT < 0.2 && job.Probe.Duration > 0.3 {
			retryT = math.Min(job.Probe.Duration-0.05, job.TargetT+0.15)
		}
		retryPNG := filepath.Join(tmpDir, "retry_base.png")
		var retryImg *image.NRGBA
		var retryOK bool
		if extractFn(job.Probe, retryT, 1.25, chainAI, retryPNG) == nil {
			retryImg, retryOK = runUpscale(retryPNG)
		}
		if !retryOK || retryImg == nil || isCorruptConcealedFrame(retryImg) {
			logMsg("[esrgan-async] Rejected concealed/corrupt upgraded frame for %s; keeping base capture", filepath.Base(job.FilePath))
			fallbackMeta()
			return
		}
		workImg = retryImg
	}

	if job.SuppressLogos {
		if regs, ok := GetCachedLogoRegions(job.Channel, job.DispW, job.DispH); ok && len(regs) > 0 {
			scaledRegs := scaleLogoRegions(regs, job.DispW, job.DispH, outTargetW, outTargetH)
			if cleaned, nRemoved := RemoveLogoRegions(workImg, scaledRegs); nRemoved > 0 && cleaned != nil {
				workImg = cleaned
			}
		}
	}

	var rawPNG []byte
	modified := true
	if job.AribASS != "" || job.NicoASS != "" {
		workImg, rawPNG, modified, _, _ = burnASSOverlaysOnStill(tmpDir, workImg, rawPNG, modified, job.AribASS, job.NicoASS)
	}
	if scaledCrop := scaleCropBox(job.CropBox, job.DispW, job.DispH, outTargetW, outTargetH); scaledCrop != nil && workImg != nil {
		workImg = cropImageInMemory(workImg, scaledCrop)
		modified = true
	}
	if modified || len(rawPNG) == 0 {
		rawPNG, err = encodePNGFast(workImg)
		if err != nil {
			fallbackMeta()
			return
		}
	}

	ext := strings.ToLower(strings.TrimPrefix(job.Ext, "."))
	if ext == "" {
		ext = strings.ToLower(strings.TrimPrefix(filepath.Ext(job.FilePath), "."))
	}
	if ext == "" {
		ext = "png"
	}
	finalSrcPNG := ""
	if ext != "png" {
		finalSrcPNG = filepath.Join(tmpDir, "final_src.png")
		if err := os.WriteFile(finalSrcPNG, rawPNG, 0644); err != nil {
			fallbackMeta()
			return
		}
	}

	outW, outH := workImg.Bounds().Dx(), workImg.Bounds().Dy()
	var sc SceneInfo
	var metaVal *StillMetadata
	if job.UseEmbed {
		burnSub := job.MetaJob != nil && job.MetaJob.BurnSubtitles
		isLive := job.MetaJob != nil && job.MetaJob.IsLive
		sceneNote := ""
		var userTags []string
		var timeSec *float64
		rangeText := ""
		if job.MetaJob != nil {
			sceneNote = job.MetaJob.SceneNote
			userTags = job.MetaJob.UserTags
			timeSec = job.MetaJob.TimeSec
			rangeText = job.MetaJob.RangeText
		}
		sc = AnalyzeStillScene(workImg, job.CropBox != nil, job.Preset, burnSub, job.Event, "通常カット")
		m := BuildStillMetadata(job.Channel, job.Event, job.DT, outW, outH, &sc, sceneNote, userTags, timeSec, isLive, rangeText)
		metaVal = &m
	}

	unlock := lockFilePath(job.FilePath)
	diskPath := resolveStagedOrFinalPath(job.FilePath, job.StagedTemp)
	if diskPath == "" {
		unlock()
		return
	}
	wErr := writeStillOutputFile(diskPath, ext, finalSrcPNG, rawPNG, job.EncArgs, metaVal)
	if wErr == nil && metaVal == nil && !job.DT.IsZero() {
		_ = os.Chtimes(diskPath, job.DT, job.DT)
	}
	sz := fileSizeOrZero(diskPath)
	unlock()
	if wErr != nil {
		logMsg("[esrgan-async] Write failed for %s: %v", filepath.Base(job.FilePath), wErr)
		fallbackMeta()
		return
	}

	if job.StagedTemp {
		if renamed, fsz, fErr := finalizeTempOutput(job.FilePath); fErr == nil {
			if fsz > 0 {
				sz = fsz
			}
			if renamed && onFin != nil {
				onFin(max(1, job.InstanceID), job.FilePath, sz)
			}
		}
	}

	elapsed := time.Since(t0).Seconds()
	logMsg("[esrgan-async] Upgraded %s (%s, %.2fs)", filepath.Base(job.FilePath), job.Preset, elapsed)
	if q.onEnhanced != nil {
		q.onEnhanced(job, sz, elapsed)
	}
	if job.MetaJob != nil {
		if job.MetaJob.AfterWrite != nil {
			job.MetaJob.AfterWrite(job.FilePath)
		}
		if job.MetaJob.AIJob != nil && q.localAI != nil {
			aiCopy := *job.MetaJob.AIJob
			if aiCopy.Width <= 0 || aiCopy.Height <= 0 {
				aiCopy.Width, aiCopy.Height = outW, outH
			}
			if aiCopy.CutType == "" || aiCopy.CutType == "通常カット" {
				aiCopy.CutType = sc.CutType
			}
			if len(aiCopy.BaseVisualTags) == 0 && len(sc.VisualTags) > 0 {
				aiCopy.BaseVisualTags = append([]string{}, sc.VisualTags...)
			}
			aiCopy.StagedTemp = false
			if aiCopy.InstanceID <= 0 {
				aiCopy.InstanceID = max(1, job.InstanceID)
			}
			q.localAI.EnqueueEnrich(aiCopy)
		}
	}
}

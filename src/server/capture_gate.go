package main

import (
	"sync"
	"sync/atomic"
	"time"
)

// CapturePriorityGate tracks active and very recent foreground still captures so
// background queues (metadata, ESRGAN, ARIB dialogue extraction, local AI, and
// library backfill) yield CPU, disk, and GPU bandwidth until capture bursts go quiet.
type CapturePriorityGate struct {
	activeForeground   atomic.Int32
	lastForegroundNano atomic.Int64
	quietWindow        time.Duration
}

func NewCapturePriorityGate(quietWindow time.Duration) *CapturePriorityGate {
	if quietWindow < 0 {
		quietWindow = 0
	}
	return &CapturePriorityGate{quietWindow: quietWindow}
}

func (g *CapturePriorityGate) BeginForeground() func() {
	if g == nil {
		return func() {}
	}
	g.activeForeground.Add(1)
	g.lastForegroundNano.Store(time.Now().UnixNano())
	var once sync.Once
	return func() {
		once.Do(func() {
			g.lastForegroundNano.Store(time.Now().UnixNano())
			g.activeForeground.Add(-1)
		})
	}
}

func (g *CapturePriorityGate) IsBusy() bool {
	if g == nil {
		return false
	}
	if g.activeForeground.Load() > 0 {
		return true
	}
	if g.quietWindow <= 0 {
		return false
	}
	last := g.lastForegroundNano.Load()
	if last <= 0 {
		return false
	}
	return time.Since(time.Unix(0, last)) < g.quietWindow
}

// WaitUntilQuiet blocks in 50ms intervals while foreground captures are active
// or inside the quiet window. Returns false immediately when drainCh closes so
// shutdown can drain pending jobs without sleeping.
func (g *CapturePriorityGate) WaitUntilQuiet(drainCh <-chan struct{}) bool {
	if g == nil {
		return true
	}
	for g.IsBusy() {
		if drainCh == nil {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		select {
		case <-drainCh:
			return false
		case <-time.After(50 * time.Millisecond):
		}
	}
	return true
}

// ARIBDialogueJob represents a deferred ARIB caption text extraction for a live
// TS payload so catalog dialogue indexing never contends with foreground saves.
type ARIBDialogueJob struct {
	TSBytes     []byte
	OutFiles    []string
	TempDir     string
	ServiceID   int
	VideoPID    int
	SubtitlePID int
	DelaySec    float64
}

// ARIBDialogueQueue serializes deferred ARIB caption scans on a single bounded
// worker goroutine instead of spawning unbounded goroutines per capture.
type ARIBDialogueQueue struct {
	ch      chan ARIBDialogueJob
	catalog *CatalogManager
	gate    *CapturePriorityGate
	drainCh chan struct{}
	wg      sync.WaitGroup
	once    sync.Once
	mu      sync.Mutex
	closed  bool
}

func NewARIBDialogueQueue(catalog *CatalogManager, gate *CapturePriorityGate) *ARIBDialogueQueue {
	q := &ARIBDialogueQueue{
		ch:      make(chan ARIBDialogueJob, 64),
		catalog: catalog,
		gate:    gate,
		drainCh: make(chan struct{}),
	}
	q.wg.Add(1)
	go q.worker()
	return q
}

func (q *ARIBDialogueQueue) Enqueue(job ARIBDialogueJob) bool {
	if q == nil || q.catalog == nil || len(job.OutFiles) == 0 || len(job.TSBytes) == 0 {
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

func (q *ARIBDialogueQueue) Stop(timeout time.Duration) {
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
	}
}

func (q *ARIBDialogueQueue) worker() {
	defer q.wg.Done()
	for job := range q.ch {
		if job.SubtitlePID > 0 && !tsHasPacketsForPID(job.TSBytes, job.SubtitlePID) {
			continue
		}
		if !q.gate.WaitUntilQuiet(q.drainCh) {
			return
		}
		if dlg := ExtractARIBDialogueFromTSBytesForService(job.TSBytes, job.TempDir, job.ServiceID, job.VideoPID, job.SubtitlePID, job.DelaySec); dlg != "" {
			for _, fp := range job.OutFiles {
				if fp != "" {
					q.catalog.EnqueueDialogueUpdate(fp, dlg, "arib_auto")
				}
			}
		}
	}
}

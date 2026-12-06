package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const minOutputFreeBytes uint64 = 64 * 1024 * 1024

var tempFileSeq atomic.Uint64

type keyedLockEntry struct {
	mu   sync.Mutex
	refs int
}

var (
	fileLockMapMu sync.Mutex
	fileLocks     = make(map[string]*keyedLockEntry)
)

// checkFreeDiskSpace verifies that the volume backing dir has at least
// max(64 MiB, requiredBytes) available before writing outputs.
func checkFreeDiskSpace(dir string, requiredBytes uint64) error {
	avail, ok := diskFreeBytes(dir)
	if !ok {
		return nil
	}
	need := max(minOutputFreeBytes, requiredBytes)
	if avail < need {
		return fmt.Errorf("空きディスク容量不足: %s (必要: %d MB, 空き: %d MB)", dir, max(uint64(1), need/(1024*1024)), avail/(1024*1024))
	}
	return nil
}

// renameWithRetry atomically replaces dst with src, retrying briefly on
// transient Windows file-sharing locks (Explorer/Defender/search indexer).
func renameWithRetry(src, dst string) error {
	var lastErr error
	for attempt := 0; attempt < 5; attempt++ {
		if err := os.Rename(src, dst); err == nil {
			return nil
		} else {
			lastErr = err
		}
		time.Sleep(time.Duration(attempt+1) * 20 * time.Millisecond)
	}
	return lastErr
}

// atomicWriteFile safely writes data to a temporary file in the same directory
// and atomically renames it over path after checking available disk space.
func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	clean := strings.TrimSpace(path)
	if clean == "" {
		return fmt.Errorf("atomicWriteFile: empty path")
	}
	dir := filepath.Dir(clean)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	if err := checkFreeDiskSpace(dir, uint64(len(data))*2); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tvttmp_*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	for written := 0; written < len(data); {
		n, wErr := f.Write(data[written:])
		if wErr != nil {
			_ = f.Close()
			return wErr
		}
		if n == 0 {
			_ = f.Close()
			return fmt.Errorf("atomicWriteFile: short write for %s", clean)
		}
		written += n
	}
	if err := f.Close(); err != nil {
		return err
	}
	_ = os.Chmod(tmp, perm)
	if err := renameWithRetry(tmp, clean); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// makeTempOutputPath returns a unique temporary file path inside dstPath's
// directory preserving dstPath's extension so FFmpeg detects container formats.
func makeTempOutputPath(dstPath string) string {
	dir := filepath.Dir(dstPath)
	ext := filepath.Ext(dstPath)
	seq := tempFileSeq.Add(1)
	return filepath.Join(dir, fmt.Sprintf(".tvttmp_%d_%d%s", os.Getpid(), seq, ext))
}

// lockFilePath acquires a reference-counted per-path mutex and returns an
// unlock callback, preventing concurrent read-modify-write metadata races.
func lockFilePath(path string) func() {
	key := strings.ToLower(filepath.Clean(strings.TrimSpace(path)))
	fileLockMapMu.Lock()
	ent, ok := fileLocks[key]
	if !ok {
		ent = &keyedLockEntry{}
		fileLocks[key] = ent
	}
	ent.refs++
	fileLockMapMu.Unlock()

	ent.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			ent.mu.Unlock()
			fileLockMapMu.Lock()
			ent.refs--
			if ent.refs <= 0 {
				delete(fileLocks, key)
			}
			fileLockMapMu.Unlock()
		})
	}
}

func fileSizeOrZero(path string) int64 {
	if st, err := os.Stat(path); err == nil && st != nil {
		return st.Size()
	}
	return 0
}

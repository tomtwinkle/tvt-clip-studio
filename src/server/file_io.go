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

const (
	minOutputFreeBytes uint64 = 64 * 1024 * 1024
	tempFilePrefix            = "tmp_"
)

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
// transient Windows file-sharing locks (Explorer/Defender/search indexer/cloud sync).
func renameWithRetry(src, dst string) error {
	var lastErr error
	for attempt := 0; attempt < 12; attempt++ {
		if err := os.Rename(src, dst); err == nil {
			return nil
		} else {
			lastErr = err
		}
		time.Sleep(time.Duration(min((attempt+1)*25, 300)) * time.Millisecond)
	}
	return lastErr
}

// withTempPrefix adds the tmp_ prefix to the basename of finalPath idempotently.
func withTempPrefix(finalPath string) string {
	clean := strings.TrimSpace(finalPath)
	if clean == "" {
		return ""
	}
	dir := filepath.Dir(clean)
	base := filepath.Base(clean)
	if base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
		return clean
	}
	if strings.HasPrefix(strings.ToLower(base), tempFilePrefix) {
		return clean
	}
	return filepath.Join(dir, tempFilePrefix+base)
}

// stripTempPrefix removes a single leading tmp_ prefix (case-insensitive) from
// the basename of path when characters remain after the prefix.
func stripTempPrefix(path string) string {
	clean := strings.TrimSpace(path)
	if clean == "" {
		return ""
	}
	dir := filepath.Dir(clean)
	base := filepath.Base(clean)
	if len(base) > len(tempFilePrefix) && strings.HasPrefix(strings.ToLower(base), tempFilePrefix) {
		stripped := base[len(tempFilePrefix):]
		if dir == "." && !strings.ContainsAny(clean, `/\`) {
			return stripped
		}
		return filepath.Join(dir, stripped)
	}
	return clean
}

// isTempFileName reports whether name represents an in-progress temp file.
func isTempFileName(name string) bool {
	low := strings.ToLower(filepath.Base(strings.TrimSpace(name)))
	return strings.HasPrefix(low, tempFilePrefix) || strings.HasPrefix(low, ".tvttmp_")
}

// resolveExistingOutputPath returns finalPath if it exists on disk, otherwise
// its tmp_-prefixed sibling if present, or empty string if neither exists.
func resolveExistingOutputPath(finalPath string) string {
	clean := stripTempPrefix(strings.TrimSpace(finalPath))
	if clean == "" {
		return ""
	}
	if _, err := os.Stat(clean); err == nil {
		return clean
	}
	tmpPath := withTempPrefix(clean)
	if tmpPath != clean {
		if _, err := os.Stat(tmpPath); err == nil {
			return tmpPath
		}
	}
	return ""
}

// resolveStagedOrFinalPath resolves either the tmp_-prefixed file or finalPath
// based on preferTemp, falling back to the alternate sibling if present.
func resolveStagedOrFinalPath(finalPath string, preferTemp bool) string {
	clean := stripTempPrefix(strings.TrimSpace(finalPath))
	if clean == "" {
		return ""
	}
	tmpPath := withTempPrefix(clean)
	if preferTemp {
		if tmpPath != clean {
			if _, err := os.Stat(tmpPath); err == nil {
				return tmpPath
			}
		}
		if _, err := os.Stat(clean); err == nil {
			return clean
		}
		return ""
	}
	return resolveExistingOutputPath(clean)
}

// finalizeTempOutput atomically renames tmp_<name> to <name> under the shared
// per-path mutex. Returns renamed=false without error if tmp_<name> is absent.
func finalizeTempOutput(finalPath string) (bool, int64, error) {
	clean := stripTempPrefix(strings.TrimSpace(finalPath))
	if clean == "" {
		return false, 0, nil
	}
	unlock := lockFilePath(clean)
	defer unlock()
	tmpPath := withTempPrefix(clean)
	if tmpPath == clean {
		return false, fileSizeOrZero(clean), nil
	}
	if _, err := os.Stat(tmpPath); err != nil {
		return false, fileSizeOrZero(clean), nil
	}
	if err := renameWithRetry(tmpPath, clean); err != nil {
		logMsg("[finalize] Rename failed for %s -> %s: %v", tmpPath, clean, err)
		return false, fileSizeOrZero(tmpPath), err
	}
	return true, fileSizeOrZero(clean), nil
}

func tempStemFromPath(path string) string {
	clean := stripTempPrefix(strings.TrimSpace(path))
	base := filepath.Base(clean)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	stem = strings.ReplaceAll(stem, "*", "_")
	stem = strings.TrimSpace(stem)
	if stem == "" || stem == "." || stem == ".." {
		return "out"
	}
	if r := []rune(stem); len(r) > 48 {
		return string(r[:48])
	}
	return stem
}

// atomicWriteFile safely writes data to a temporary file in the same directory
// and atomically renames it over path after checking available disk space.
func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	return atomicWriteFileChunks(path, perm, data)
}

// atomicWriteFileChunks safely writes multiple byte slices sequentially to a temporary
// file in the same directory and atomically renames it over path after checking free space.
func atomicWriteFileChunks(path string, perm os.FileMode, chunks ...[]byte) error {
	clean := strings.TrimSpace(path)
	if clean == "" {
		return fmt.Errorf("atomicWriteFile: empty path")
	}
	var total uint64
	for _, c := range chunks {
		total += uint64(len(c))
	}
	dir := filepath.Dir(clean)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	if err := checkFreeDiskSpace(dir, total*2); err != nil {
		return err
	}
	stem := tempStemFromPath(clean)
	ext := strings.ReplaceAll(filepath.Ext(clean), "*", "_")
	f, err := os.CreateTemp(dir, fmt.Sprintf("%s%s_*%s", tempFilePrefix, stem, ext))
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
	for _, data := range chunks {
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

// makeTempOutputPath returns a unique tmp_-prefixed temporary file path inside
// dstPath's directory preserving dstPath's extension so FFmpeg detects formats.
func makeTempOutputPath(dstPath string) string {
	dir := filepath.Dir(dstPath)
	ext := filepath.Ext(dstPath)
	stem := tempStemFromPath(dstPath)
	seq := tempFileSeq.Add(1)
	return filepath.Join(dir, fmt.Sprintf("%s%s_%d_%d%s", tempFilePrefix, stem, os.Getpid(), seq, ext))
}

// lockFilePath acquires a reference-counted per-path mutex and returns an
// unlock callback, preventing concurrent read-modify-write metadata races.
// Both tmp_<name> and <name> map to the same lock key.
func lockFilePath(path string) func() {
	key := strings.ToLower(filepath.Clean(stripTempPrefix(strings.TrimSpace(path))))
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

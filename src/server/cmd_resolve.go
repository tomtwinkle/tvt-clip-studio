package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

var resolvedToolCache sync.Map

// resolveToolExecutable resolves name via PATH and, on Windows, follows Scoop-style
// sibling .shim files directly to the underlying binary to eliminate shim spawn overhead.
func resolveToolExecutable(name string) string {
	if v, ok := resolvedToolCache.Load(name); ok {
		return v.(string)
	}
	resolved := resolveToolExecutableUncached(name)
	resolvedToolCache.Store(name, resolved)
	return resolved
}

func resolveToolExecutableUncached(name string) string {
	p, err := exec.LookPath(name)
	if err != nil {
		return name
	}
	if runtime.GOOS == "windows" {
		if target, ok := parseWindowsShimTarget(p); ok {
			return target
		}
	}
	return p
}

func parseWindowsShimTarget(exePath string) (string, bool) {
	ext := filepath.Ext(exePath)
	shimPath := strings.TrimSuffix(exePath, ext) + ".shim"
	data, err := os.ReadFile(shimPath)
	if err != nil {
		return "", false
	}
	shimDir := filepath.Dir(shimPath)
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:eq]))
		if key != "path" {
			continue
		}
		val := strings.TrimSpace(line[eq+1:])
		val = strings.Trim(val, `"`)
		if val == "" {
			return "", false
		}
		if !filepath.IsAbs(val) {
			val = filepath.Join(shimDir, val)
		}
		if st, sErr := os.Stat(val); sErr == nil && !st.IsDir() {
			return val, true
		}
		return "", false
	}
	return "", false
}

func ffmpegExe() string {
	return resolveToolExecutable("ffmpeg")
}

func ffprobeExe() string {
	return resolveToolExecutable("ffprobe")
}

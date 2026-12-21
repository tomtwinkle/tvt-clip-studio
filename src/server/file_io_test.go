package main

import (
	"fmt"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestAtomicWriteFile_LifecycleAndErrors(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "nested", "sample.dat")

	if err := atomicWriteFile("   ", []byte("x"), 0644); err == nil {
		t.Fatal("expected error for empty path")
	}

	first := []byte("first-payload")
	if err := atomicWriteFile(dst, first, 0644); err != nil {
		t.Fatalf("atomicWriteFile create: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != string(first) {
		t.Fatalf("read after create: err=%v got=%q", err, got)
	}

	second := []byte("second-longer-payload")
	if err := atomicWriteFile(dst, second, 0644); err != nil {
		t.Fatalf("atomicWriteFile overwrite: %v", err)
	}
	got2, err := os.ReadFile(dst)
	if err != nil || string(got2) != string(second) {
		t.Fatalf("read after overwrite: err=%v got=%q", err, got2)
	}

	entries, err := os.ReadDir(filepath.Dir(dst))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, ent := range entries {
		if isTempFileName(ent.Name()) {
			t.Errorf("leftover temp file found: %s", ent.Name())
		}
	}
}

func TestTempPrefixHelpers_ResolveAndFinalize(t *testing.T) {
	dir := t.TempDir()
	finalP := filepath.Join(dir, "sample.png")
	tmpP := filepath.Join(dir, "tmp_sample.png")

	if got := withTempPrefix(finalP); got != tmpP {
		t.Fatalf("withTempPrefix(%q) = %q, want %q", finalP, got, tmpP)
	}
	if got := withTempPrefix(tmpP); got != tmpP {
		t.Fatalf("withTempPrefix idempotent = %q, want %q", got, tmpP)
	}
	upperTmp := filepath.Join(dir, "TMP_sample.png")
	if got := withTempPrefix(upperTmp); got != upperTmp {
		t.Fatalf("withTempPrefix case-insensitive idempotent = %q, want %q", got, upperTmp)
	}
	if got := stripTempPrefix(tmpP); got != finalP {
		t.Fatalf("stripTempPrefix(%q) = %q, want %q", tmpP, got, finalP)
	}
	if got := stripTempPrefix(upperTmp); got != finalP {
		t.Fatalf("stripTempPrefix upper = %q, want %q", got, finalP)
	}
	if got := stripTempPrefix("tmp_"); got != "tmp_" {
		t.Fatalf("stripTempPrefix bare prefix = %q, want tmp_", got)
	}
	if !isTempFileName("tmp_a.png") || !isTempFileName("TMP_b.mp4") || !isTempFileName(".tvttmp_123") || isTempFileName("normal.png") {
		t.Fatalf("isTempFileName classification mismatch")
	}

	tmpOut := makeTempOutputPath(tmpP)
	baseOut := filepath.Base(tmpOut)
	if !strings.HasPrefix(baseOut, "tmp_") || strings.HasPrefix(baseOut, "tmp_tmp_") || filepath.Ext(baseOut) != ".png" {
		t.Fatalf("unexpected makeTempOutputPath: %q", tmpOut)
	}

	// resolveExistingOutputPath & finalizeTempOutput
	if got := resolveExistingOutputPath(finalP); got != "" {
		t.Fatalf("expected empty when missing, got %q", got)
	}
	if err := os.WriteFile(tmpP, []byte("payload"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := resolveExistingOutputPath(finalP); got != tmpP {
		t.Fatalf("expected tmp path %q, got %q", tmpP, got)
	}
	renamed, sz, err := finalizeTempOutput(finalP)
	if err != nil || !renamed || sz != 7 {
		t.Fatalf("finalizeTempOutput failed: renamed=%v sz=%d err=%v", renamed, sz, err)
	}
	if _, err := os.Stat(tmpP); !os.IsNotExist(err) {
		t.Errorf("tmp path must be gone after finalize")
	}
	if got := resolveExistingOutputPath(finalP); got != finalP {
		t.Fatalf("expected final path %q, got %q", finalP, got)
	}
	// Idempotent when already finalized
	renamed2, sz2, err2 := finalizeTempOutput(finalP)
	if err2 != nil || renamed2 || sz2 != 7 {
		t.Fatalf("second finalizeTempOutput: renamed=%v sz=%d err=%v", renamed2, sz2, err2)
	}
	// Deleted file is not resurrected
	gone := filepath.Join(dir, "gone.png")
	renamed3, sz3, err3 := finalizeTempOutput(gone)
	if err3 != nil || renamed3 || sz3 != 0 {
		t.Fatalf("deleted finalizeTempOutput: renamed=%v sz=%d err=%v", renamed3, sz3, err3)
	}
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Errorf("deleted file must not be resurrected")
	}

	// lockFilePath maps tmp_<name> and <name> to the same lock
	unlock1 := lockFilePath(finalP)
	acquired := make(chan struct{}, 1)
	go func() {
		unlock2 := lockFilePath(tmpP)
		acquired <- struct{}{}
		unlock2()
	}()
	select {
	case <-acquired:
		unlock1()
		t.Fatalf("expected lockFilePath on tmp_ path to block while final path lock is held")
	default:
	}
	unlock1()
	<-acquired

	// BuildOutputPath avoids collision when only tmp_<name>.png exists
	cfg := defaultConfig(dir)
	cfg.FolderStructure = "custom"
	cfg.CustomSubdirTemplate = ""
	cfg.CustomFilenameTemplate = "fixed_staged"
	if err := os.WriteFile(filepath.Join(dir, "tmp_fixed_staged.png"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	nextPath, err := BuildOutputPath(dir, "png", "サンプルCH", "番組", "", nil, "custom", &cfg, "")
	if err != nil {
		t.Fatalf("BuildOutputPath: %v", err)
	}
	if filepath.Base(nextPath) == "fixed_staged.png" {
		t.Fatalf("BuildOutputPath collided with staged tmp_ file: %q", nextPath)
	}
}

func TestLockFilePath_ConcurrentReadModifyWrite(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "counter.txt")
	if err := atomicWriteFile(target, []byte("0"), 0644); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	const workers = 16
	const iters = 5
	var wg sync.WaitGroup
	errs := make(chan error, workers*iters)

	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				unlock := lockFilePath(target)
				b, rErr := os.ReadFile(target)
				if rErr != nil {
					unlock()
					errs <- rErr
					return
				}
				var n int
				_, _ = fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &n)
				if wErr := atomicWriteFile(target, []byte(fmt.Sprintf("%d", n+1)), 0644); wErr != nil {
					unlock()
					errs <- wErr
					return
				}
				unlock()
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent update error: %v", err)
	}
	finalRaw, _ := os.ReadFile(target)
	var finalN int
	_, _ = fmt.Sscanf(strings.TrimSpace(string(finalRaw)), "%d", &finalN)
	if finalN != workers*iters {
		t.Fatalf("lost updates under lockFilePath: got %d, want %d", finalN, workers*iters)
	}
}

func TestBuildOutputPath_ConcurrentDistinctPaths(t *testing.T) {
	dir := t.TempDir()
	cfg := defaultConfig(dir)
	cfg.FolderStructure = "custom"
	cfg.CustomSubdirTemplate = ""
	cfg.CustomFilenameTemplate = "fixed_capture"

	const n = 20
	paths := make(chan string, n)
	errs := make(chan error, n)
	var wg sync.WaitGroup

	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := BuildOutputPath(dir, "png", "サンプルCH", "番組", "", nil, "custom", &cfg, "")
			if err != nil {
				errs <- err
				return
			}
			paths <- p
		}()
	}
	wg.Wait()
	close(errs)
	close(paths)
	for err := range errs {
		t.Fatalf("BuildOutputPath error: %v", err)
	}
	seen := make(map[string]bool)
	for p := range paths {
		if seen[p] {
			t.Fatalf("duplicate path returned concurrently: %s", p)
		}
		seen[p] = true
	}
	if len(seen) != n {
		t.Fatalf("expected %d unique paths, got %d", n, len(seen))
	}
}

func TestFileSizeOrZero_AndResizeNRGBABilinear(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "nope.bin")
	if got := fileSizeOrZero(missing); got != 0 {
		t.Errorf("missing fileSizeOrZero = %d, want 0", got)
	}
	realPath := filepath.Join(dir, "ok.bin")
	_ = atomicWriteFile(realPath, []byte("12345"), 0644)
	if got := fileSizeOrZero(realPath); got != 5 {
		t.Errorf("existing fileSizeOrZero = %d, want 5", got)
	}

	// Small uniform resize
	small := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			small.SetNRGBA(x, y, color.NRGBA{R: 40, G: 120, B: 200, A: 255})
		}
	}
	outSmall := resizeNRGBABilinear(small, 32, 32)
	c1 := outSmall.NRGBAAt(16, 16)
	if c1.R != 40 || c1.G != 120 || c1.B != 200 || c1.A != 255 {
		t.Errorf("small resize color mismatch: %+v", c1)
	}

	// Tall (>= 256) resize exercises parallel worker path
	tall := image.NewNRGBA(image.Rect(0, 0, 64, 150))
	for y := 0; y < 150; y++ {
		for x := 0; x < 64; x++ {
			tall.SetNRGBA(x, y, color.NRGBA{R: 15, G: 90, B: 180, A: 255})
		}
	}
	outTall := resizeNRGBABilinear(tall, 128, 300)
	if outTall.Bounds().Dx() != 128 || outTall.Bounds().Dy() != 300 {
		t.Fatalf("tall resize dims = %dx%d, want 128x300", outTall.Bounds().Dx(), outTall.Bounds().Dy())
	}
	c2 := outTall.NRGBAAt(64, 200)
	if c2.R != 15 || c2.G != 90 || c2.B != 180 || c2.A != 255 {
		t.Errorf("tall resize color mismatch: %+v", c2)
	}
}

func TestResolveCornerLogoBoxes_UsesChannelCache(t *testing.T) {
	logoProfileMu.Lock()
	origProfiles := logoProfiles
	logoProfiles = make(map[string]LogoProfileEntry)
	logoProfileMu.Unlock()
	t.Cleanup(func() {
		logoProfileMu.Lock()
		logoProfiles = origProfiles
		logoProfileMu.Unlock()
	})

	SaveLogoProfile(t.TempDir(), "TestTV-Cache", 1920, 1080, []LogoRegion{
		{X: 1680, Y: 40, W: 160, H: 60, Confidence: 0.9, Source: "temporal"},
	})
	boxes := ResolveCornerLogoBoxes("TestTV-Cache", MediaProbe{
		DisplayWidth:  1920,
		DisplayHeight: 1080,
		Duration:      10,
	}, "bwdif30")
	if len(boxes) != 1 || boxes[0] != image.Rect(1680, 40, 1840, 100) {
		t.Fatalf("ResolveCornerLogoBoxes returned %+v, want [1680,40..1840,100]", boxes)
	}
}

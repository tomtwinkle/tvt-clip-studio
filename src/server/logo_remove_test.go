package main

import (
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeUniformFrame(w, h int, c color.NRGBA) *image.NRGBA {
	im := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			im.SetNRGBA(x, y, c)
		}
	}
	return im
}

func TestIsLikelyOpaqueTelop_DecisionTable(t *testing.T) {
	rect := image.Rect(10, 10, 50, 30)

	// < 2 frames or empty rect -> conservative true (reject detection)
	if !isLikelyOpaqueTelop(nil, rect) {
		t.Error("nil frames must return true")
	}
	f0 := makeUniformFrame(80, 60, color.NRGBA{R: 30, G: 80, B: 180, A: 255})
	if !isLikelyOpaqueTelop([]*image.NRGBA{f0}, rect) {
		t.Error("single frame must return true")
	}
	if !isLikelyOpaqueTelop([]*image.NRGBA{f0, f0}, image.Rect(10, 10, 10, 30)) {
		t.Error("zero-width rect must return true")
	}

	// Varying blue sky with semi-transparent white watermark strokes -> NOT opaque telop (false)
	skyBGs := []uint8{40, 100, 170, 220}
	var skyFrames []*image.NRGBA
	for _, bv := range skyBGs {
		f := makeUniformFrame(80, 60, color.NRGBA{R: bv / 3, G: bv / 2, B: min(uint8(255), bv+30), A: 255})
		for y := 15; y < 22; y++ {
			for x := 15; x < 35; x++ {
				orig := f.NRGBAAt(x, y)
				f.SetNRGBA(x, y, color.NRGBA{
					R: uint8(float64(orig.R)*0.7 + 255*0.3),
					G: uint8(float64(orig.G)*0.7 + 255*0.3),
					B: uint8(float64(orig.B)*0.7 + 255*0.3),
					A: 255,
				})
			}
		}
		skyFrames = append(skyFrames, f)
	}
	if isLikelyOpaqueTelop(skyFrames, rect) {
		t.Error("semi-transparent logo over varying blue sky must return false")
	}

	// Solid opaque white banner over changing backgrounds -> true
	var whiteBannerFrames []*image.NRGBA
	for _, bv := range skyBGs {
		f := makeUniformFrame(80, 60, color.NRGBA{R: bv, G: bv, B: bv, A: 255})
		for y := 10; y < 30; y++ {
			for x := 10; x < 50; x++ {
				f.SetNRGBA(x, y, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
			}
		}
		whiteBannerFrames = append(whiteBannerFrames, f)
	}
	if !isLikelyOpaqueTelop(whiteBannerFrames, rect) {
		t.Error("solid opaque white banner must return true")
	}

	// Saturated opaque colored box even with slight compression shimmer (< 14 luma) -> true
	var yellowFrames []*image.NRGBA
	for i := range skyBGs {
		v := uint8(215 + i*2)
		f := makeUniformFrame(80, 60, color.NRGBA{R: 255, G: v, B: 0, A: 255})
		yellowFrames = append(yellowFrames, f)
	}
	if !isLikelyOpaqueTelop(yellowFrames, rect) {
		t.Error("opaque saturated box must return true")
	}
}

func TestDetectStaticLogoMasks_BoundariesAndStrokeRemoval(t *testing.T) {
	// < 3 frames or sub-minimum resolution -> nil
	small := makeUniformFrame(160, 90, color.NRGBA{R: 50, G: 50, B: 50, A: 255})
	if masks := DetectStaticLogoMasksFromFrames([]*image.NRGBA{small, small}); masks != nil {
		t.Errorf("< 3 frames must return nil, got %+v", masks)
	}
	if masks := DetectStaticLogoMasksFromFrames([]*image.NRGBA{small, small, small}); masks != nil {
		t.Errorf("160x90 must return nil, got %+v", masks)
	}

	// Frozen identical frames (sceneDiff == 0 < 5) -> nil
	fStatic := makeUniformFrame(640, 360, color.NRGBA{R: 90, G: 90, B: 90, A: 255})
	if masks := DetectStaticLogoMasksFromFrames([]*image.NRGBA{fStatic, fStatic, fStatic, fStatic}); len(masks) != 0 {
		t.Errorf("frozen scene must return 0 masks, got %d", len(masks))
	}

	// buildStrokeMaskInRegion + RemoveLogoRegions keeps exterior pixels untouched and repairs stroke
	img := makeUniformFrame(120, 80, color.NRGBA{R: 40, G: 100, B: 160, A: 255})
	box := image.Rect(60, 10, 100, 34)
	for y := 18; y < 24; y++ {
		for x := 70; x < 90; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 240, G: 240, B: 240, A: 255})
		}
	}
	mask := buildStrokeMaskInRegion(img, box)
	if mask.Bounds.Empty() || len(mask.Alpha) == 0 {
		t.Fatalf("expected non-empty stroke mask, got %+v", mask)
	}
	cleaned, n := RemoveLogoMasks(img, []LogoMask{mask})
	if n != 1 || cleaned == nil {
		t.Fatalf("RemoveLogoMasks failed: n=%d", n)
	}
	extPx := cleaned.NRGBAAt(10, 10)
	if extPx.R != 40 || extPx.G != 100 || extPx.B != 160 {
		t.Errorf("outside pixel altered: %+v", extPx)
	}
	inPx := cleaned.NRGBAAt(80, 20)
	if inPx.R >= 180 {
		t.Errorf("stroke pixel was not blended/removed: %+v", inPx)
	}

	// Delogo filter chain formatting
	if got := BuildFFmpegDelogoChain([]image.Rectangle{box}, 640, 360); !strings.Contains(got, "delogo=x=60:y=10:w=40:h=24") {
		t.Errorf("unexpected delogo chain: %q", got)
	}
}

func TestLogoProfiles_LoadSaveRoundTripAndCorrupt(t *testing.T) {
	tmp := t.TempDir()
	ch := "サンプル局_LogoTest_Unique"
	if _, ok := GetCachedLogoRegions(ch, 1920, 1080); ok {
		t.Fatal("fresh channel must not be cached")
	}

	regs := []LogoRegion{{X: 1700, Y: 20, W: 80, H: 40, Confidence: 0.9, Source: "vlm"}}
	SaveLogoProfile(tmp, ch, 1920, 1080, regs)
	got, ok := GetCachedLogoRegions(ch, 1920, 1080)
	if !ok || len(got) != 1 || got[0].X != 1700 {
		t.Fatalf("GetCachedLogoRegions mismatch: ok=%v regs=%+v", ok, got)
	}

	// Reset in-memory entry and reload from disk JSON
	logoProfileMu.Lock()
	delete(logoProfiles, logoProfileKey(ch, 1920, 1080))
	logoProfileMu.Unlock()
	LoadLogoProfiles(tmp)
	if got2, ok2 := GetCachedLogoRegions(ch, 1920, 1080); !ok2 || len(got2) != 1 {
		t.Fatalf("LoadLogoProfiles reload failed: ok=%v regs=%+v", ok2, got2)
	}

	// Corrupt JSON must not panic
	corruptDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(corruptDir, "Data"), 0755)
	_ = os.WriteFile(filepath.Join(corruptDir, "Data", "logo_profiles.json"), []byte("{bad"), 0644)
	LoadLogoProfiles(corruptDir)
}

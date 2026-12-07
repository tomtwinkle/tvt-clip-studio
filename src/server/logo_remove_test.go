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
	logoProfileMu.Lock()
	origProfiles := logoProfiles
	logoProfiles = make(map[string]LogoProfileEntry)
	logoProfileMu.Unlock()
	t.Cleanup(func() {
		logoProfileMu.Lock()
		logoProfiles = origProfiles
		logoProfileMu.Unlock()
	})

	tmp := t.TempDir()
	ch := "ＳＡＭＰＬＥ　ＴＶ１"
	if _, ok := GetCachedLogoRegions(ch, 1920, 1080); ok {
		t.Fatal("fresh channel must not be cached")
	}

	mask := LogoMask{
		Bounds: image.Rect(1700, 20, 1740, 40),
		Alpha:  make([]float32, 40*20),
		GradX:  make([]int8, 40*20),
		GradY:  make([]int8, 40*20),
		Source: "temporal",
	}
	mask.Alpha[10*40+20] = 1.0
	mask.GradX[10*40+20] = 24
	mask.GradY[10*40+20] = -12
	rg := LogoMaskToRegion(mask)
	if rg.MaskB64 == "" || rg.GradB64 == "" {
		t.Fatalf("expected encoded MaskB64/GradB64, got %+v", rg)
	}

	SaveLogoProfile(tmp, ch, 1920, 1080, []LogoRegion{rg})
	for _, query := range []string{ch, "SAMPLE TV1", "sample tv1"} {
		got, ok := GetCachedLogoRegions(query, 1920, 1080)
		if !ok || len(got) != 1 || got[0].X != 1700 {
			t.Fatalf("GetCachedLogoRegions(%q) mismatch: ok=%v regs=%+v", query, ok, got)
		}
		if !HasVerifiedLogoMask(query, 1920, 1080) {
			t.Fatalf("expected HasVerifiedLogoMask=true for %q", query)
		}
	}

	// Reset in-memory entry and reload from disk JSON
	logoProfileMu.Lock()
	logoProfiles = make(map[string]LogoProfileEntry)
	logoProfileMu.Unlock()
	LoadLogoProfiles(tmp)
	if !HasVerifiedLogoMask("SAMPLE TV1", 1920, 1080) {
		t.Fatalf("LoadLogoProfiles failed to hydrate MaskB64/GradB64")
	}

	// Legacy/poisoned entries ("vlm" or out-of-corner regions) must be purged on load
	poisonDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(poisonDir, "Data"), 0755)
	poisonJSON := `[
  {"channel":"SAMPLE CH A","width":1920,"height":1080,"regions":[{"x":1344,"y":181,"w":192,"h":20,"confidence":0.9,"source":"vlm"}]},
  {"channel":"SAMPLE CH B","width":1920,"height":1080,"regions":[{"x":960,"y":190,"w":192,"h":9,"confidence":0.9,"source":"vlm"}]},
  {"channel":"SAMPLE CH C","width":1920,"height":1080,"regions":[{"x":800,"y":300,"w":100,"h":40,"confidence":0.9,"source":"temporal"}]},
  {"channel":"SAMPLE CH D","width":1920,"height":1080,"regions":[{"x":1700,"y":20,"w":80,"h":40,"confidence":0.9,"source":"temporal"}]}
]`
	poisonFile := filepath.Join(poisonDir, "Data", "logo_profiles.json")
	_ = os.WriteFile(poisonFile, []byte(poisonJSON), 0644)

	logoProfileMu.Lock()
	logoProfiles = make(map[string]LogoProfileEntry)
	logoProfileMu.Unlock()
	LoadLogoProfiles(poisonDir)

	for _, bad := range []string{"SAMPLE CH A", "SAMPLE CH B", "SAMPLE CH C"} {
		if regs, ok := GetCachedLogoRegions(bad, 1920, 1080); ok || len(regs) > 0 {
			t.Errorf("poisoned entry %q should have been pruned, got %+v", bad, regs)
		}
	}
	if regs, ok := GetCachedLogoRegions("SAMPLE CH D", 1920, 1080); !ok || len(regs) != 1 || regs[0].X != 1700 {
		t.Errorf("valid corner entry SAMPLE CH D missing after LoadLogoProfiles: ok=%v regs=%+v", ok, regs)
	}
	rewritten, _ := os.ReadFile(poisonFile)
	if strings.Contains(string(rewritten), `"vlm"`) || strings.Contains(string(rewritten), "1344") || strings.Contains(string(rewritten), "960") {
		t.Errorf("poisoned regions were not rewritten out of disk file: %s", string(rewritten))
	}

	// Corrupt JSON must not panic
	corruptDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(corruptDir, "Data"), 0755)
	_ = os.WriteFile(filepath.Join(corruptDir, "Data", "logo_profiles.json"), []byte("{bad"), 0644)
	LoadLogoProfiles(corruptDir)
}

func TestDetectStaticLogoMasks_CMToleranceAndPresenceGating(t *testing.T) {
	w, h := 640, 360
	var frames []*image.NRGBA
	// 5 diverse program frames with faint semi-transparent corner watermark (alpha=0.25)
	for _, bv := range []uint8{30, 70, 115, 160, 200} {
		f := makeUniformFrame(w, h, color.NRGBA{R: bv / 2, G: bv, B: min(uint8(255), bv+25), A: 255})
		for y := 16; y < 32; y++ {
			for x := 562; x < 614; x++ {
				if y == 16 || y == 31 || x == 562 || x == 586 || x == 613 {
					orig := f.NRGBAAt(x, y)
					f.SetNRGBA(x, y, color.NRGBA{
						R: uint8(float64(orig.R)*0.75 + 255*0.25),
						G: uint8(float64(orig.G)*0.75 + 255*0.25),
						B: uint8(float64(orig.B)*0.75 + 255*0.25),
						A: 255,
					})
				}
			}
		}
		frames = append(frames, f)
	}
	// Plus 3 logo-OFF CM frames (dark, bright, and graphic inside the corner region)
	frames = append(frames, makeUniformFrame(w, h, color.NRGBA{R: 12, G: 12, B: 14, A: 255}))
	frames = append(frames, makeUniformFrame(w, h, color.NRGBA{R: 235, G: 235, B: 238, A: 255}))
	cmGraphic := makeUniformFrame(w, h, color.NRGBA{R: 25, G: 30, B: 35, A: 255})
	for y := 14; y < 36; y++ {
		for x := 568; x < 608; x += 6 {
			cmGraphic.SetNRGBA(x, y, color.NRGBA{R: 245, G: 240, B: 220, A: 255})
		}
	}
	frames = append(frames, cmGraphic)

	masks := DetectStaticLogoMasksFromFrames(frames)
	if len(masks) != 1 {
		t.Fatalf("expected 1 mask despite 3 CM frames, got %d", len(masks))
	}
	if len(masks[0].GradX) != masks[0].Bounds.Dx()*masks[0].Bounds.Dy() {
		t.Fatalf("expected populated GradX/GradY template")
	}

	rg := LogoMaskToRegion(masks[0])
	// 1) Program frame with active watermark -> removed, exterior untouched
	onClean, nOn := RemoveLogoRegions(frames[0], []LogoRegion{rg})
	if nOn != 1 {
		t.Fatalf("expected nRemoved=1 on active logo frame, got %d", nOn)
	}
	ext := onClean.NRGBAAt(10, 10)
	if ext.R != 15 || ext.G != 30 || ext.B != 55 {
		t.Errorf("exterior pixel modified: %+v", ext)
	}
	strokePx := onClean.NRGBAAt(586, 22)
	if strokePx.G > 42 {
		t.Errorf("expected faint watermark stroke to blend back near background G=30, got %+v", strokePx)
	}

	// 2) Logo-OFF CM graphic frame -> gated out (nRemoved == 0), zero pixels altered
	cmClean, nOff := RemoveLogoRegions(cmGraphic, []LogoRegion{rg})
	if nOff != 0 {
		t.Fatalf("expected presence gate to skip CM frame (n=0), got %d", nOff)
	}
	if got := cmClean.NRGBAAt(580, 22); got != cmGraphic.NRGBAAt(580, 22) {
		t.Errorf("CM graphic frame was altered despite presence gate: got %+v want %+v", got, cmGraphic.NRGBAAt(580, 22))
	}
}

func TestDetectStaticLogoMasks_RejectsStaticShotWithOneFade(t *testing.T) {
	w, h := 640, 360
	var frames []*image.NRGBA
	frames = append(frames, makeUniformFrame(w, h, color.NRGBA{R: 5, G: 5, B: 5, A: 255}))
	for i := 0; i < 6; i++ {
		bv := uint8(120 + i*2)
		f := makeUniformFrame(w, h, color.NRGBA{R: bv, G: bv, B: bv, A: 255})
		for y := 16; y < 32; y++ {
			for x := 562; x < 614; x++ {
				if y == 16 || y == 31 || x == 562 || x == 613 {
					f.SetNRGBA(x, y, color.NRGBA{R: 220, G: 220, B: 220, A: 255})
				}
			}
		}
		frames = append(frames, f)
	}
	if masks := DetectStaticLogoMasksFromFrames(frames); len(masks) != 0 {
		t.Fatalf("expected static scene + 1 black frame to yield 0 masks, got %d", len(masks))
	}
}

func TestInpaintMaskedLogo_AnisotropicAndTexturedBoxSafety(t *testing.T) {
	// Horizontal alternating stripes with a vertical masked 3px stroke in center:
	// anisotropic diffusion should preserve horizontal row contrast instead of blending rows vertically.
	im := image.NewNRGBA(image.Rect(0, 0, 80, 40))
	for y := 0; y < 40; y++ {
		v := uint8(40)
		if (y/4)%2 == 1 {
			v = 200
		}
		for x := 0; x < 80; x++ {
			im.SetNRGBA(x, y, color.NRGBA{R: v, G: v, B: v, A: 255})
		}
	}
	rect := image.Rect(10, 4, 50, 36)
	mw, mh := rect.Dx(), rect.Dy()
	alpha := make([]float32, mw*mh)
	for ly := 2; ly < mh-2; ly++ {
		for lx := 18; lx <= 20; lx++ {
			alpha[ly*mw+lx] = 1.0
			im.SetNRGBA(rect.Min.X+lx, rect.Min.Y+ly, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
		}
	}
	out, n := RemoveLogoMasks(im, []LogoMask{{Bounds: rect, Alpha: alpha}})
	if n != 1 {
		t.Fatalf("RemoveLogoMasks failed")
	}
	// (y/4)%2==1 => y=4..7 is bright (200), y=8..11 is dark (40)
	brightRow := out.NRGBAAt(29, 6) // inside bright stripe (y=6 -> 200)
	darkRow := out.NRGBAAt(29, 10)  // inside dark stripe (y=10 -> 40)
	if darkRow.R > 60 {
		t.Errorf("anisotropic diffusion bled bright rows into dark stripe: R=%d", darkRow.R)
	}
	if brightRow.R < 180 {
		t.Errorf("anisotropic diffusion bled dark rows into bright stripe: R=%d", brightRow.R)
	}

	// Textured high-variance box without pixel mask must not smear >65% of the rectangle
	checker := image.NewNRGBA(image.Rect(0, 0, 120, 80))
	for y := 0; y < 80; y++ {
		for x := 0; x < 120; x++ {
			if (x/2+y/2)%2 == 0 {
				checker.SetNRGBA(x, y, color.NRGBA{R: 30, G: 30, B: 30, A: 255})
			} else {
				checker.SetNRGBA(x, y, color.NRGBA{R: 220, G: 220, B: 220, A: 255})
			}
		}
	}
	if mk := buildStrokeMaskInRegion(checker, image.Rect(40, 10, 80, 30)); len(mk.Alpha) != 0 {
		t.Errorf("expected empty stroke mask on dense textured rectangle, got len=%d", len(mk.Alpha))
	}
}

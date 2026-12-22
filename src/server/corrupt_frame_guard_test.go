package main

import (
	"bytes"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"testing"
)

func makeSyntheticConcealedFrame(w, h, seamY int) *image.NRGBA {
	im := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < seamY; y++ {
		for x := 0; x < w; x++ {
			r := uint8((x*3 + y*11) & 0xFF)
			g := uint8((x*5 + y*7) & 0xFF)
			b := uint8((x*13 + y*17) & 0xFF)
			if (x/16+y/8)%2 == 0 {
				r = 255 - r
				g = g / 2
			}
			im.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: 255})
		}
	}
	// Repeat seam row vertically down the bottom with tiny +-1 noise, mimicking MPEG-2 slice concealment.
	for y := seamY; y < h; y++ {
		for x := 0; x < w; x++ {
			base := im.NRGBAAt(x, seamY-1)
			noise := 0
			if (x+y)%7 == 0 {
				noise = 1
			} else if (x+y)%11 == 0 {
				noise = -1
			}
			clamp := func(v byte) byte {
				iv := int(v) + noise
				if iv < 0 {
					return 0
				}
				if iv > 255 {
					return 255
				}
				return byte(iv)
			}
			im.SetNRGBA(x, y, color.NRGBA{R: clamp(base.R), G: clamp(base.G), B: clamp(base.B), A: 255})
		}
	}
	return im
}

func TestIsCorruptConcealedFrame(t *testing.T) {
	// 1. Vertical-streak concealed frames (1080p and smaller) must be detected.
	if !isCorruptConcealedFrame(makeSyntheticConcealedFrame(1920, 1080, 192)) {
		t.Fatal("expected 1080p synthetic concealed frame to be detected")
	}
	if !isCorruptConcealedFrame(makeSyntheticConcealedFrame(320, 180, 32)) {
		t.Fatal("expected 320x180 synthetic concealed frame to be detected")
	}

	// 2. Clean 2D textured frame must NOT trigger.
	if isCorruptConcealedFrame(makeSyntheticNRGBA(640, 360, 7)) {
		t.Fatal("clean textured frame falsely flagged as concealed")
	}

	// 3. Solid white/pastel frame must NOT trigger.
	solid := image.NewNRGBA(image.Rect(0, 0, 640, 360))
	for y := 0; y < 360; y++ {
		for x := 0; x < 640; x++ {
			solid.SetNRGBA(x, y, color.NRGBA{R: 235, G: 238, B: 242, A: 255})
		}
	}
	if isCorruptConcealedFrame(solid) {
		t.Fatal("solid pastel frame falsely flagged as concealed")
	}

	// 4. Letterboxed frame (15% black bars top & bottom around 2D scene) must NOT trigger.
	lb := makeSyntheticNRGBA(640, 360, 11)
	barH := 360 * 15 / 100
	for y := 0; y < 360; y++ {
		if y < barH || y >= 360-barH {
			for x := 0; x < 640; x++ {
				lb.SetNRGBA(x, y, color.NRGBA{R: 0, G: 0, B: 0, A: 255})
			}
		}
	}
	if isCorruptConcealedFrame(lb) {
		t.Fatal("letterboxed frame falsely flagged as concealed")
	}

	// 5. Uniform vertical stripes full-height (no sharp top boundary) must NOT trigger.
	stripes := image.NewNRGBA(image.Rect(0, 0, 640, 360))
	for y := 0; y < 360; y++ {
		for x := 0; x < 640; x++ {
			c := uint8((x * 7) & 0xFF)
			stripes.SetNRGBA(x, y, color.NRGBA{R: c, G: 255 - c, B: c / 2, A: 255})
		}
	}
	if isCorruptConcealedFrame(stripes) {
		t.Fatal("uniform full-height vertical stripes falsely flagged as concealed")
	}
}

func TestFFmpegStderrHasVideoConcealment(t *testing.T) {
	positives := []string{
		"[mpeg2video @ 0x123] ac-tex damaged at 54 18",
		"[mpeg2video @ 0x123] Warning MVs not available",
		"[mpeg2video @ 0x123] concealing 1200 DC, 1200 AC, 1200 MV errors in P frame",
		"[h264 @ 0x456] Error while decoding MB 12 18",
		"[hevc @ 0x789] slice below image",
		"[mpeg2video @ 0x123] invalid mb type in I Frame",
	}
	for _, s := range positives {
		if !ffmpegStderrHasVideoConcealment(s) {
			t.Fatalf("expected concealment hit for %q", s)
		}
	}

	negatives := []string{
		"",
		"[mpeg2video @ 0x123] Invalid frame dimensions 0x0.",
		"[NULL @ 0x456] non-existing PPS 0 referenced",
		"[Parsed_showinfo_1 @ 0x789] n:0 pts:100 pts_time:1.000",
	}
	for _, s := range negatives {
		if ffmpegStderrHasVideoConcealment(s) {
			t.Fatalf("unexpected concealment false positive for %q", s)
		}
	}
}

func TestEnhanceQueueRejectsCorruptUpgradedFrame(t *testing.T) {
	dir := t.TempDir()
	finalPath := filepath.Join(dir, "sample.png")
	stagedPath := withTempPrefix(finalPath)

	cleanImg := makeSyntheticNRGBA(320, 180, 19)
	cleanBytes, err := encodePNGFast(cleanImg)
	if err != nil {
		t.Fatalf("encodePNGFast clean failed: %v", err)
	}
	if err := os.WriteFile(stagedPath, cleanBytes, 0644); err != nil {
		t.Fatalf("write staged clean PNG failed: %v", err)
	}

	badImg := makeSyntheticConcealedFrame(320, 180, 32)
	var finalizedPath string
	q := &EnhanceQueue{
		onFinalized: func(_ int, fp string, _ int64) {
			finalizedPath = fp
		},
		extractFn: func(_ MediaProbe, _ float64, _ float64, _ string, outPNG string) error {
			return os.WriteFile(outPNG, []byte("dummy"), 0644)
		},
		upscaleWithMethodFn: func(_, _, _, _ string, _ bool, _, _ int) (*image.NRGBA, bool) {
			return badImg, true
		},
	}

	q.processEnhanceJob(EnhanceJob{
		TempDir:  dir,
		Probe:    MediaProbe{Duration: 2.0, SrcWidth: 320, SrcHeight: 180},
		TargetT:  1.5,
		DispW:    320,
		DispH:    180,
		TargetW:  320,
		TargetH:  180,
		Ext:      "png",
		FilePath: finalPath,
		StagedTemp: true,
	})

	if _, err := os.Stat(stagedPath); !os.IsNotExist(err) {
		t.Fatalf("expected staged temp file %s to be finalized", stagedPath)
	}
	gotBytes, err := os.ReadFile(finalPath)
	if err != nil {
		t.Fatalf("read finalized clean PNG failed: %v", err)
	}
	if !bytes.Equal(gotBytes, cleanBytes) {
		t.Fatalf("expected clean initial PNG to be preserved when upgraded frame is corrupt")
	}
	if finalizedPath != finalPath {
		t.Fatalf("onFinalized path = %q, want %q", finalizedPath, finalPath)
	}
}

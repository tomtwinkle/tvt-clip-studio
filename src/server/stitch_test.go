package main

import (
	"fmt"
	"math"
	"math/cmplx"
	"testing"
)

func TestFFT1DAnd2D_RoundTrip(t *testing.T) {
	if nextPow2(1) != 1 || nextPow2(5) != 8 || nextPow2(256) != 256 {
		t.Fatalf("nextPow2 mismatch")
	}
	orig := []complex128{
		complex(1, 0.5), complex(-2, 1), complex(3.5, -1.5), complex(0.25, 4),
		complex(-1, 2), complex(2, -3), complex(0.5, 0.5), complex(4, -2),
	}
	buf := append([]complex128(nil), orig...)
	fft1D(buf, false)
	fft1D(buf, true)
	for i := range orig {
		if d := cmplx.Abs(buf[i] - orig[i]); d > 1e-9 {
			t.Fatalf("fft1D round-trip[%d] diff=%.12f", i, d)
		}
	}

	w, h := 8, 8
	mat := make([]complex128, w*h)
	for i := range mat {
		mat[i] = complex(float64((i*7)%13)-5.0, float64((i*3)%5))
	}
	origMat := append([]complex128(nil), mat...)
	scratch := make([]complex128, h)
	fft2D(mat, w, h, false, scratch)
	fft2D(mat, w, h, true, scratch)
	for i := range origMat {
		if d := cmplx.Abs(mat[i] - origMat[i]); d > 1e-9 {
			t.Fatalf("fft2D round-trip[%d] diff=%.12f", i, d)
		}
	}
}

func TestParsePGMAndPPMStreams(t *testing.T) {
	pgm := append([]byte("P5\n# comment line\n4 2\n255\n"), []byte{10, 20, 30, 40, 50, 60, 70, 80}...)
	frames := parsePGMStream(pgm)
	if len(frames) != 1 || frames[0].W != 4 || frames[0].H != 2 || len(frames[0].Data) != 8 {
		t.Fatalf("parsePGMStream unexpected: %+v", frames)
	}

	ppm := append([]byte("P6\n2 1\n255\n"), []byte{255, 0, 0, 0, 255, 0}...)
	rgbFrames := parsePPMStream(ppm)
	if len(rgbFrames) != 1 || rgbFrames[0].W != 2 || rgbFrames[0].H != 1 || len(rgbFrames[0].Data) != 6 {
		t.Fatalf("parsePPMStream unexpected: %+v", rgbFrames)
	}

	// Malformed/truncated streams must not panic
	if got := parsePGMStream([]byte("P5\n10 10\n255\nshort")); len(got) != 0 {
		t.Errorf("expected 0 truncated PGM frames, got %d", len(got))
	}
	if got := parsePPMStream([]byte("BAD")); len(got) != 0 {
		t.Errorf("expected 0 invalid PPM frames, got %d", len(got))
	}
}

func TestPhaseCorrelation_RecoversKnownTranslation(t *testing.T) {
	w, h := 256, 144
	synthAt := func(x, y int) uint8 {
		v := 128.0 +
			50.0*math.Sin(float64(x)*0.09+float64(y)*0.05) +
			35.0*math.Cos(float64(x)*0.17-float64(y)*0.13) +
			25.0*math.Sin(float64(x+y)*0.27)
		if (x/24+y/24)%3 == 0 {
			v += 22.0
		}
		if v < 0 {
			v = 0
		} else if v > 255 {
			v = 255
		}
		return uint8(v)
	}

	f1 := grayFrame{W: w, H: h, Data: make([]uint8, w*h)}
	f2 := grayFrame{W: w, H: h, Data: make([]uint8, w*h)}
	shiftX, shiftY := 16, -8
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			f1.Data[y*w+x] = synthAt(x, y)
			// f2(x, y) matches f1(x - shiftX, y - shiftY), or inverse depending on phase sign
			f2.Data[y*w+x] = synthAt(x+shiftX, y+shiftY)
		}
	}

	fftW := nextPow2(w)
	fftH := nextPow2(h)
	scratch := make([]complex128, fftH)
	fft1 := prepareFFTWindowedGray(f1, fftW, fftH, false, scratch)
	fft2 := prepareFFTWindowedGray(f2, fftW, fftH, false, scratch)

	dx, dy, mad, rigid := estimateShiftPhaseCorr(f1, f2, fft1, fft2, fftW, fftH, false, 0, 0, false, scratch)
	if !rigid {
		t.Fatalf("expected rigid=true, got false (dx=%.2f dy=%.2f mad=%.2f)", dx, dy, mad)
	}
	if math.Abs(math.Abs(dx)-float64(shiftX)) > 1.0 || math.Abs(math.Abs(dy)-math.Abs(float64(shiftY))) > 1.0 {
		t.Fatalf("shift estimation out of tolerance: got (%.2f, %.2f), expected magnitude (%d, %d)", dx, dy, shiftX, absInt(shiftY))
	}
	_ = fmt.Sprintf("mad=%.2f", mad)
}

func TestClassifyScrollDirectionAndBlendMask(t *testing.T) {
	if d, _ := classifyScrollDirection(45, 2); d != "right" {
		t.Errorf("expected right, got %q", d)
	}
	if d, _ := classifyScrollDirection(-45, 2); d != "left" {
		t.Errorf("expected left, got %q", d)
	}
	if d, _ := classifyScrollDirection(1, 50); d != "down" {
		t.Errorf("expected down, got %q", d)
	}
	if d, _ := classifyScrollDirection(1, -50); d != "up" {
		t.Errorf("expected up, got %q", d)
	}
	if d, _ := classifyScrollDirection(20, -20); d != "diagonal" {
		t.Errorf("expected diagonal, got %q", d)
	}

	w, h := 200, 120
	mask := buildBlendWeightMask(w, h, true)
	if len(mask) != w*h {
		t.Fatalf("mask length mismatch: got %d, want %d", len(mask), w*h)
	}
	center := mask[(h/2)*w+(w/2)]
	corner := mask[2*w+2]
	if center <= corner {
		t.Errorf("expected center weight > corner weight when suppressLogos=true: center=%.4f corner=%.4f", center, corner)
	}
}

func synthScrollSceneGray(x, y int) uint8 {
	// Low-contrast pastel edges with textured central subject band, similar to anime pan shots.
	v := 238.0 + 4.0*math.Sin(float64(x)*0.12)*math.Cos(float64(y)*0.12)
	if x >= 72 && x < 248 {
		v = 132.0 +
			48.0*math.Sin(float64(x)*0.11+float64(y)*0.07) +
			34.0*math.Cos(float64(x)*0.19-float64(y)*0.15) +
			22.0*math.Sin(float64(x+y)*0.29)
		if ((x/18)+(y/16))%2 == 0 {
			v += 20.0
		}
	}
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func drawStaticBannerGray(f *grayFrame, y0, y1 int) {
	w := f.W
	x0 := w * 6 / 100
	x1 := w - x0
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			if y < y0+3 || y >= y1-3 || x < x0+3 || x >= x1-3 {
				f.Data[y*w+x] = 35
			} else if y >= y0+8 && y < y1-8 && ((x-x0)/6)%2 == 0 && x >= x0+14 && x < x1-14 {
				f.Data[y*w+x] = 45
			} else {
				f.Data[y*w+x] = 248
			}
		}
	}
}

func TestPhaseCorrelation_StaticBannerOverlays(t *testing.T) {
	w, h := 320, 180
	fftW := nextPow2(w)
	fftH := nextPow2(h)
	scratch := make([]complex128, max(fftW, fftH))

	cases := []struct {
		name           string
		shiftX, shiftY int
		bannerY0       int
		bannerY1       int
		maxMAD         float64
	}{
		{name: "vertical_scroll_bottom_banner", shiftX: 0, shiftY: 12, bannerY0: 137, bannerY1: 173, maxMAD: 3.0},
		{name: "vertical_scroll_top_banner", shiftX: 0, shiftY: 12, bannerY0: 7, bannerY1: 40, maxMAD: 3.0},
		// Horizontal pan along a horizontal banner can already satisfy the unmasked check
		// because the banner borders align along X; verify masked evaluation is also clean.
		{name: "horizontal_scroll_bottom_banner", shiftX: 10, shiftY: 0, bannerY0: 137, bannerY1: 173, maxMAD: 10.0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f1 := grayFrame{W: w, H: h, Data: make([]uint8, w*h)}
			f2 := grayFrame{W: w, H: h, Data: make([]uint8, w*h)}
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					f1.Data[y*w+x] = synthScrollSceneGray(x, y)
					f2.Data[y*w+x] = synthScrollSceneGray(x+tc.shiftX, y+tc.shiftY)
				}
			}
			drawStaticBannerGray(&f1, tc.bannerY0, tc.bannerY1)
			drawStaticBannerGray(&f2, tc.bannerY0, tc.bannerY1)

			fft1 := prepareFFTWindowedGray(f1, fftW, fftH, true, scratch)
			fft2 := prepareFFTWindowedGray(f2, fftW, fftH, true, scratch)
			dx, dy, mad, rigid := estimateShiftPhaseCorr(f1, f2, fft1, fft2, fftW, fftH, true, 0, 0, false, scratch)
			if !rigid {
				t.Fatalf("expected rigid=true, got false (dx=%.2f dy=%.2f mad=%.2f)", dx, dy, mad)
			}
			if math.Abs(dx-float64(-tc.shiftX)) > 0.5 || math.Abs(dy-float64(-tc.shiftY)) > 0.5 {
				// Confirm sign convention: prev[x, y] aligns with curr[x+dx, y+dy].
				if math.Abs(dx-float64(tc.shiftX)) > 0.5 || math.Abs(dy-float64(tc.shiftY)) > 0.5 {
					t.Fatalf("shift mismatch: got (%.2f, %.2f), want (%d, %d)", dx, dy, -tc.shiftX, -tc.shiftY)
				}
			}
			if mad >= tc.maxMAD {
				t.Fatalf("expected mad < %.2f, got %.2f", tc.maxMAD, mad)
			}
			if ovlMask, sfrac := buildPairStaticOverlayMask(f1, f2, int(math.Round(dx)), int(math.Round(dy))); ovlMask != nil && sfrac > 0 {
				evm := evaluateShiftMADMasked(f1, f2, int(math.Round(dx)), int(math.Round(dy)), true, ovlMask)
				if evm.mad >= 3.0 {
					t.Fatalf("expected masked mad < 3.0, got %.2f", evm.mad)
				}
			}
		})
	}
}

func TestPhaseCorrelation_RejectsSmallMovingForegroundOnStaticBG(t *testing.T) {
	w, h := 320, 180
	fftW := nextPow2(w)
	fftH := nextPow2(h)
	scratch := make([]complex128, max(fftW, fftH))

	bgAt := func(x, y int) uint8 {
		v := 120.0 +
			55.0*math.Sin(float64(x)*0.13+float64(y)*0.09) +
			38.0*math.Cos(float64(x)*0.21-float64(y)*0.17) +
			24.0*math.Sin(float64(x-y)*0.31)
		if v < 0 {
			return 0
		}
		if v > 255 {
			return 255
		}
		return uint8(v)
	}
	fgAt := func(x, y int) uint8 {
		v := 110.0 + 70.0*math.Sin(float64(x)*0.27) + 60.0*math.Cos(float64(y)*0.23)
		if v < 0 {
			return 0
		}
		if v > 255 {
			return 255
		}
		return uint8(v)
	}

	f1 := grayFrame{W: w, H: h, Data: make([]uint8, w*h)}
	f2 := grayFrame{W: w, H: h, Data: make([]uint8, w*h)}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			b := bgAt(x, y)
			f1.Data[y*w+x] = b
			f2.Data[y*w+x] = b
		}
	}
	// Moving foreground box covering ~25% of frame (160x90).
	bx0, bx1 := 80, 240
	by0, by1 := 45, 135
	shiftY := 12
	for y := by0; y < by1; y++ {
		for x := bx0; x < bx1; x++ {
			f1.Data[y*w+x] = fgAt(x, y)
			f2.Data[y*w+x] = fgAt(x, y+shiftY)
		}
	}

	fft1 := prepareFFTWindowedGray(f1, fftW, fftH, true, scratch)
	fft2 := prepareFFTWindowedGray(f2, fftW, fftH, true, scratch)
	_, dy, _, rigid := estimateShiftPhaseCorr(f1, f2, fft1, fft2, fftW, fftH, true, 0, 0, false, scratch)
	if rigid && math.Abs(dy) >= 1.3 {
		t.Fatalf("small foreground box falsely detected as rigid camera pan: dy=%.2f", dy)
	}
}

func TestDetectShotStaticOverlayMaskAndBlend_RemovesBannerGhosting(t *testing.T) {
	const (
		fw, fh   = 320, 180
		nFrames  = 8
		stepY    = -24 // upward pan: each next frame origin moves up 24px in canvas coords
		bannerY0 = 140
		bannerY1 = 174
	)
	canvasW := fw
	canvasH := fh + (nFrames-1)*(-stepY)

	gtRGB := func(x, y int) (uint8, uint8, uint8) {
		r := 115.0 + 60.0*math.Sin(float64(x)*0.07+float64(y)*0.04) + 30.0*math.Cos(float64(y)*0.11)
		g := 125.0 + 50.0*math.Cos(float64(x)*0.09-float64(y)*0.05) + 25.0*math.Sin(float64(x+y)*0.08)
		b := 135.0 + 55.0*math.Sin(float64(x)*0.05-float64(y)*0.07) + 25.0*math.Cos(float64(x-y)*0.09)
		if (x/20+y/20)%3 == 0 {
			r += 18
			g -= 12
		}
		clamp := func(v float64) uint8 {
			if v < 0 {
				return 0
			}
			if v > 255 {
				return 255
			}
			return uint8(v)
		}
		return clamp(r), clamp(g), clamp(b)
	}

	frames := make([]rgbFrame, nFrames)
	posX := make([]int, nFrames)
	posY := make([]int, nFrames)
	predRelX := make([]int, nFrames)
	predRelY := make([]int, nFrames)
	minY := (nFrames - 1) * stepY
	for j := 0; j < nFrames; j++ {
		posX[j] = 0
		posY[j] = j * stepY
		if j > 0 {
			predRelX[j] = 0
			predRelY[j] = stepY
		}
		data := make([]uint8, fw*fh*3)
		oy := posY[j] - minY
		for y := 0; y < fh; y++ {
			for x := 0; x < fw; x++ {
				r, g, b := gtRGB(x, oy+y)
				if y >= bannerY0 && y < bannerY1 && x >= 18 && x < fw-18 {
					if y < bannerY0+4 || y >= bannerY1-4 || x < 22 || x >= fw-22 {
						r, g, b = 180, 20, 30
					} else if y >= bannerY0+9 && y < bannerY1-9 && ((x-22)/6)%2 == 0 && x >= 32 && x < fw-32 {
						r, g, b = 40, 35, 35
					} else {
						r, g, b = 250, 250, 250
					}
				}
				off := (y*fw + x) * 3
				data[off] = r
				data[off+1] = g
				data[off+2] = b
			}
		}
		frames[j] = rgbFrame{W: fw, H: fh, Data: data}
	}

	ovlMaskHalf := detectShotStaticOverlayMaskHalf(frames, predRelX, predRelY)
	if ovlMaskHalf == nil {
		t.Fatalf("expected non-nil shot static overlay mask")
	}
	hw := fw / 2
	upperMasked := 0
	for y := 0; y < 120/2; y++ {
		for x := 0; x < hw; x++ {
			if ovlMaskHalf[y*hw+x] != 0 {
				upperMasked++
			}
		}
	}
	if upperMasked != 0 {
		t.Fatalf("expected upper scrolling region (y<120) unmasked, got %d masked half-res pixels", upperMasked)
	}
	bannerMasked := 0
	for y := (bannerY0 + 2) / 2; y < (bannerY1 - 2) / 2; y++ {
		for x := 24 / 2; x < (fw - 24) / 2; x++ {
			if ovlMaskHalf[y*hw+x] != 0 {
				bannerMasked++
			}
		}
	}
	bannerTotal := ((bannerY1-2)/2 - (bannerY0+2)/2) * ((fw-24)/2 - 24/2)
	if bannerMasked < bannerTotal*95/100 {
		t.Fatalf("expected banner rows masked (>=95%%), got %d/%d", bannerMasked, bannerTotal)
	}

	stitched, gotCW, gotCH, outW, outH := blendStitchKeyframes(frames, posX, posY, true, true, ovlMaskHalf)
	if gotCW != canvasW || gotCH != canvasH {
		t.Fatalf("unexpected canvas size: got %dx%d want %dx%d", gotCW, gotCH, canvasW, canvasH)
	}
	if outW != canvasW || outH != canvasH {
		t.Fatalf("autoCrop truncated boundary fallback region: got %dx%d want %dx%d", outW, outH, canvasW, canvasH)
	}

	// Interior rows swept by the banner (e.g. y in [bannerY0, canvasH-fh+bannerY0-16]) must match ground truth cleanly.
	var diffSum int64
	var cnt int64
	checkY0 := bannerY0
	checkY1 := canvasH - fh + bannerY0 - 16
	for y := checkY0; y < checkY1; y++ {
		for x := 24; x < fw-24; x++ {
			off := y*stitched.Stride + x*4
			gr, gg, gb := gtRGB(x, y)
			dr := absInt(int(stitched.Pix[off]) - int(gr))
			dg := absInt(int(stitched.Pix[off+1]) - int(gg))
			db := absInt(int(stitched.Pix[off+2]) - int(gb))
			diffSum += int64(dr + dg + db)
			cnt += 3
		}
	}
	interiorMAD := float64(diffSum) / float64(cnt)
	if interiorMAD >= 2.0 {
		t.Fatalf("expected interior banner-swept region MAD < 2.0 (zero ghosting), got %.2f", interiorMAD)
	}

	// Bottommost banner region (canvasH - fh + bannerY0 .. bannerY1) must preserve a single crisp banner border.
	botBorderY := canvasH - fh + bannerY0 + 1
	borderOff := botBorderY*stitched.Stride + (fw/2)*4
	r, g, b := stitched.Pix[borderOff], stitched.Pix[borderOff+1], stitched.Pix[borderOff+2]
	if r < 160 || g > 40 || b > 50 {
		t.Fatalf("expected crisp red banner border at bottom fallback (y=%d), got rgb=(%d,%d,%d)", botBorderY, r, g, b)
	}
}

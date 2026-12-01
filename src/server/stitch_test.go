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

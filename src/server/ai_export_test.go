package main

import (
	"image"
	"image/color"
	"strings"
	"testing"
)

func TestNormalizeCrop(t *testing.T) {
	if got := NormalizeCrop(nil, 1920, 1080); got != nil {
		t.Errorf("nil crop: got %+v, want nil", got)
	}
	if got := NormalizeCrop(map[string]any{"x": 10, "y": 10, "w": 8, "h": 100}, 1920, 1080); got != nil {
		t.Errorf("too small crop: got %+v, want nil", got)
	}
	box := NormalizeCrop(map[string]any{"x": 101.0, "y": 51.0, "w": 2000.0, "h": 1200.0}, 1920, 1080)
	if box == nil {
		t.Fatal("expected clamped box, got nil")
	}
	if box.X%2 != 0 || box.Y%2 != 0 || box.W%2 != 0 || box.H%2 != 0 {
		t.Errorf("expected even coordinates, got %+v", box)
	}
	if box.X+box.W > 1920 || box.Y+box.H > 1080 {
		t.Errorf("clamped box exceeds bounds: %+v", box)
	}
}

func TestBuildStillFilterChain(t *testing.T) {
	cases := []struct {
		preset string
		deint  string
		forAI  bool
		want   []string
	}{
		{"pure", "ivtc24", false, []string{"fieldmatch=", "scale=w=1920:h=1080"}},
		{"fast_deblock", "bwdif", false, []string{"bwdif=mode=send_frame", "deblock=filter=strong", "atadenoise="}},
		{"sharp_deblock", "estdif60", false, []string{"estdif=mode=field", "cas=strength=0.30"}},
		{"anime_ai", "bwdif60", true, []string{"bwdif=mode=send_field", "deblock=filter=weak"}},
		{"live_ai", "none", false, []string{"scale=w=1920:h=1080"}},
	}
	for _, tc := range cases {
		chain := buildStillFilterChain(tc.preset, tc.deint, 1920, 1080, tc.forAI)
		for _, sub := range tc.want {
			if !strings.Contains(chain, sub) {
				t.Errorf("preset=%s deint=%s forAI=%v: missing %q in %q", tc.preset, tc.deint, tc.forAI, sub, chain)
			}
		}
	}
}

func TestEnforceXGIFLimits_BoundariesAndDecisionTable(t *testing.T) {
	makeFrames := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "f.png"
		}
		return out
	}

	// Passthrough when xCompat == false
	f0, fps0, w0, h0, tot0, mb0 := enforceXGIFLimits(makeFrames(400), 60, 1920, 1080, false, 25.0, false)
	if len(f0) != 400 || fps0 != 60 || w0 != 1920 || h0 != 1080 || tot0 != 400 || mb0 != 25.0 {
		t.Fatalf("passthrough altered parameters: len=%d fps=%d %dx%d tot=%d mb=%.1f", len(f0), fps0, w0, h0, tot0, mb0)
	}

	// xCompat == true: clamp width > 1280 and height > 1080 (even dims), fps <= 50, frames <= 350, size <= 14.8
	f1, fps1, w1, h1, tot1, mb1 := enforceXGIFLimits(makeFrames(420), 60, 1920, 1200, false, 0, true)
	if w1 > 1280 || h1 > 1080 || w1%2 != 0 || h1%2 != 0 {
		t.Errorf("dimension clamp failed: %dx%d", w1, h1)
	}
	if fps1 > 50 || len(f1) > 350 || tot1 > 350 {
		t.Errorf("frame/fps cap failed: fps=%d len=%d tot=%d", fps1, len(f1), tot1)
	}
	if mb1 != 14.8 {
		t.Errorf("default maxSizeMB clamp got %.2f, want 14.8", mb1)
	}

	// Boomerang caps input frames at 175 so 2*N - 2 <= 350, and preserves stricter maxSizeMB=5.0
	f2, _, w2, h2, tot2, mb2 := enforceXGIFLimits(makeFrames(240), 50, 1280, 1080, true, 5.0, true)
	if len(f2) > 175 || tot2 > 350 {
		t.Errorf("boomerang cap failed: in=%d out=%d", len(f2), tot2)
	}
	if int64(w2)*int64(h2)*int64(tot2) > 290_000_000 {
		t.Errorf("total pixel budget exceeded: %d", int64(w2)*int64(h2)*int64(tot2))
	}
	if mb2 != 5.0 {
		t.Errorf("strict maxSizeMB altered: got %.2f, want 5.0", mb2)
	}
}

func TestSubsampleFramesAndFingerprint(t *testing.T) {
	if got := subsampleFrames(nil, 24, 12); len(got) != 0 {
		t.Errorf("expected empty slice, got %v", got)
	}
	in := []string{"0", "1", "2", "3", "4", "5", "6", "7", "8", "9"}
	if got := subsampleFrames(in, 24, 24); len(got) != 10 {
		t.Errorf("same fps expected 10 frames, got %d", len(got))
	}
	sub := subsampleFrames(in, 24, 12)
	if len(sub) != 5 {
		t.Errorf("half fps expected 5 frames, got %d (%v)", len(sub), sub)
	}

	dark := image.NewRGBA(image.Rect(0, 0, 64, 36))
	bright := image.NewRGBA(image.Rect(0, 0, 64, 36))
	for y := 0; y < 36; y++ {
		for x := 0; x < 64; x++ {
			dark.Set(x, y, color.RGBA{0, 0, 0, 255})
			bright.Set(x, y, color.RGBA{240, 240, 240, 255})
		}
	}
	fpD := grayFingerprintFromImage(dark)
	fpB := grayFingerprintFromImage(bright)
	if len(fpD) != 64*36 || len(fpB) != 64*36 || fpD[0] >= 1.0 || fpB[0] < 200.0 || fpD[0] == fpB[0] {
		t.Errorf("unexpected fingerprint values: lenD=%d fpD[0]=%.2f fpB[0]=%.2f", len(fpD), fpD[0], fpB[0])
	}
}

package main

import (
	"bytes"
	"image"
	"image/jpeg"
	"strings"
	"testing"
)

func TestMediaPureHelpers(t *testing.T) {
	if got := parseFraction("30000/1001", 30.0); got < 29.9 || got > 30.0 {
		t.Errorf("parseFraction 30000/1001 = %v", got)
	}
	if got := parseFraction("0/0", 29.97); got != 29.97 {
		t.Errorf("parseFraction 0/0 = %v, want 29.97", got)
	}
	if got := parseFraction("24", 0); got != 24.0 {
		t.Errorf("parseFraction 24 = %v", got)
	}
	if got := parseFraction("bad/0", 29.97); got != 29.97 {
		t.Errorf("parseFraction div0 = %v", got)
	}

	if got := parseStreamPID("0x0101"); got != 0x0101 {
		t.Errorf("parseStreamPID hex = %d", got)
	}
	if got := parseStreamPID("257"); got != 257 {
		t.Errorf("parseStreamPID dec = %d", got)
	}
	if got := parseStreamPID(""); got != 0 {
		t.Errorf("parseStreamPID empty = %d", got)
	}

	aIdx, sIdx := 2, 5
	p := MediaProbe{VideoPID: 0x101, AudioStreamIndex: &aIdx, SubtitleStreamIndex: &sIdx}
	if got := ffmpegStreamSpec(p, "video"); got != "0:i:0x101" {
		t.Errorf("video spec = %q", got)
	}
	if got := ffmpegStreamSpec(p, "audio"); got != "0:2" {
		t.Errorf("audio spec = %q", got)
	}
	if got := ffmpegStreamSpec(p, "subtitle"); got != "0:5" {
		t.Errorf("subtitle spec = %q", got)
	}
	pFallback := MediaProbe{VideoStreamIndex: 1}
	if ffmpegStreamSpec(pFallback, "video") != "0:1" || ffmpegStreamSpec(pFallback, "audio") != "0:a:0" || ffmpegStreamSpec(pFallback, "subtitle") != "0:s:0" {
		t.Errorf("unexpected fallback specs")
	}

	if DeintEffectiveFPS(29.97, "bwdif60", false) != 59.94 {
		t.Errorf("bwdif60 fps mismatch")
	}
	if DeintEffectiveFPS(30, "ivtc24", false) != 24 || DeintEffectiveFPS(30, "ivtc24", true) != 30 {
		t.Errorf("ivtc24 fps mismatch")
	}
	if BuildFFmpegDeintFilter("ivtc24") == "" || BuildPreviewDeintFilter("unknown") != "null" {
		t.Errorf("deint filter mismatch")
	}
}

func TestFrameCacheAndSplitMJPEG(t *testing.T) {
	fc := NewFrameCache(2)
	k1 := frameKey{path: "a.ts", idx: 1, deint: "bwdif60"}
	k2 := frameKey{path: "a.ts", idx: 2, deint: "bwdif60"}
	k3 := frameKey{path: "b.ts", idx: 3, deint: "bwdif60"}
	fc.PutBatch([]cachedFrame{
		{key: k1, jpg: []byte{1}, actT: 1.0},
		{key: k2, jpg: []byte{2}, actT: 2.0},
	})
	// Touch k1 so k2 is evicted when k3 arrives
	if b, act, ok := fc.Get(k1); !ok || act != 1.0 || len(b) != 1 {
		t.Fatalf("Get(k1) failed: ok=%v act=%v", ok, act)
	}
	fc.PutBatch([]cachedFrame{{key: k3, jpg: []byte{3}, actT: 3.0}})
	if _, _, ok := fc.Get(k2); ok {
		t.Error("expected LRU k2 to be evicted")
	}
	fc.ClearPath("a.ts")
	if _, _, ok := fc.Get(k1); ok {
		t.Error("ClearPath(a.ts) must remove k1")
	}
	if _, _, ok := fc.Get(k3); !ok {
		t.Error("ClearPath(a.ts) must keep k3")
	}
	fc.Clear()
	if _, _, ok := fc.Get(k3); ok {
		t.Error("Clear must empty cache")
	}

	var j1, j2 bytes.Buffer
	im := makeSolidTestImage(16, 16)
	_ = jpeg.Encode(&j1, im, nil)
	_ = jpeg.Encode(&j2, image.NewRGBA(image.Rect(0, 0, 16, 16)), nil)
	combined := append(append([]byte{0x00, 0x01}, j1.Bytes()...), j2.Bytes()...)
	parts := splitMJPEG(combined)
	if len(parts) != 2 {
		t.Fatalf("splitMJPEG got %d parts, want 2", len(parts))
	}
	for i, part := range parts {
		if _, err := jpeg.Decode(bytes.NewReader(part)); err != nil {
			t.Errorf("part %d invalid jpeg: %v", i, err)
		}
	}
}

func TestSummarizeFFmpegStderrAndMJPEGFilter(t *testing.T) {
	noisy := "[mpeg2video @ 000001] Invalid frame dimensions 0x0.\n" +
		"    Last message repeated 3 times\n" +
		"[h264 @ 000002] non-existing PPS 0 referenced\n" +
		"[h264 @ 000002] no frame!\n" +
		"[mjpeg @ 000003] Non full-range YUV is non-standard, set strict_std_compliance to at most unofficial to use it.\n" +
		"[out#0/image2pipe @ 000004] Nothing was written into output file.\n"
	got := summarizeFFmpegStderr(noisy, 200)
	if strings.Contains(got, "Invalid frame dimensions 0x0") {
		t.Errorf("expected probe noise stripped, got %q", got)
	}
	if !strings.Contains(got, "Non full-range YUV") || !strings.Contains(got, "Nothing was written") {
		t.Errorf("expected trailing fatal lines preserved, got %q", got)
	}

	onlyNoise := strings.Repeat("[mpeg2video @ 01] Invalid frame dimensions 0x0.\n", 12)
	trunc := summarizeFFmpegStderr(onlyNoise, 40)
	if !strings.HasPrefix(trunc, "...") || len([]rune(trunc)) > 43 {
		t.Errorf("expected tail truncation on long noise, got %q", trunc)
	}

	f1 := mjpegScaleFilter("bwdif=mode=send_field", 1920, 1080, "lanczos")
	if !strings.Contains(f1, "scale=1920:1080") || !strings.Contains(f1, "format=yuvj420p") {
		t.Errorf("unexpected mjpegScaleFilter(1920x1080): %q", f1)
	}
	f0 := mjpegScaleFilter("null", 0, 0, "")
	if strings.Contains(f0, "0:0") || !strings.Contains(f0, "format=yuvj420p") {
		t.Errorf("unexpected mjpegScaleFilter(0x0): %q", f0)
	}
}

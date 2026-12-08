package main

import (
	"bytes"
	"errors"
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

func TestSelectMediaProbeMultiProgram(t *testing.T) {
	makeMultiProgData := func(targetW, targetH, targetAudChannels int, includeTargetProg bool) ffprobeResult {
		prog290V := ffprobeStream{
			Index: 1, ID: "0x100e", CodecType: "video", CodecName: "mpeg2video",
			Width: 1440, Height: 1080, SampleAspectRatio: "4:3",
			AvgFrameRate: "30000/1001", StartTime: "100.0", FieldOrder: "tt",
		}
		prog290A := ffprobeStream{
			Index: 2, ID: "0x104e", CodecType: "audio", CodecName: "aac",
			Channels: 2, SampleRate: "48000", StartTime: "100.0",
		}
		prog321V := ffprobeStream{
			Index: 6, ID: "0x1004", CodecType: "video", CodecName: "mpeg2video",
			Width: 720, Height: 480, SampleAspectRatio: "16:9",
			AvgFrameRate: "30000/1001", StartTime: "100.0", FieldOrder: "tt",
		}
		prog321A := ffprobeStream{
			Index: 13, ID: "0x1044", CodecType: "audio", CodecName: "aac",
			Channels: 2, SampleRate: "48000", StartTime: "100.0",
		}
		prog333V := ffprobeStream{
			Index: 15, ID: "0x100f", CodecType: "video", CodecName: "mpeg2video",
			Width: targetW, Height: targetH, SampleAspectRatio: "4:3",
			AvgFrameRate: "30000/1001", StartTime: "100.0", FieldOrder: "tt",
		}
		prog333A := ffprobeStream{
			Index: 16, ID: "0x104f", CodecType: "audio", CodecName: "aac",
			Channels: targetAudChannels, SampleRate: "48000", StartTime: "100.0",
		}
		prog333S := ffprobeStream{
			Index: 17, ID: "0x120f", CodecType: "subtitle", CodecName: "arib_caption",
		}

		res := ffprobeResult{
			Streams: []ffprobeStream{prog290V, prog290A, prog321V, prog321A},
			Programs: []ffprobeProgram{
				{ProgramID: 290, Streams: []ffprobeStream{prog290V, prog290A}},
				{ProgramID: 321, Streams: []ffprobeStream{prog321V, prog321A}},
			},
		}
		res.Format.FormatName = "mpegts"
		res.Format.Duration = "2.5"
		res.Format.StartTime = "99.5"
		if includeTargetProg {
			res.Streams = append(res.Streams, prog333V, prog333A, prog333S)
			res.Programs = append(res.Programs, ffprobeProgram{
				ProgramID: 333,
				Streams:   []ffprobeStream{prog333V, prog333A, prog333S},
			})
		}
		return res
	}

	// 1. Multi-program TS where target service (333 / 0x100f) has 0x0 dimensions while others have valid dimensions:
	// MUST return errTargetStreamNotReady for both strict and non-strict modes, never another program.
	dataUnprobed := makeMultiProgData(0, 0, 2, true)
	for _, strict := range []bool{true, false} {
		if _, err := selectMediaProbe("sample.ts", dataUnprobed, 333, 0x100f, strict); !errors.Is(err, errTargetStreamNotReady) {
			t.Fatalf("case 1 (strict=%v): got err=%v, want errTargetStreamNotReady", strict, err)
		}
	}

	// 2. Multi-program TS where target service (333 / 0x100f) is valid (1440x1080) and has 0-channel audio:
	// MUST select 0x100f, ProgramID=333, and keep audio inside program 333 (never steal 0x104e from program 290).
	dataValidNoAudCh := makeMultiProgData(1440, 1080, 0, true)
	pr, err := selectMediaProbe("sample.ts", dataValidNoAudCh, 333, 0x100f, true)
	if err != nil {
		t.Fatalf("case 2 unexpected error: %v", err)
	}
	if pr.VideoPID != 0x100f || pr.ProgramID != 333 {
		t.Errorf("case 2 got VideoPID=0x%x ProgramID=%d, want 0x100f / 333", pr.VideoPID, pr.ProgramID)
	}
	if pr.AudioPID != 0x104f {
		t.Errorf("case 2 stole wrong AudioPID=0x%x, want 0x104f from program 333", pr.AudioPID)
	}
	if pr.SubtitlePID != 0x120f || !pr.HasSubtitles {
		t.Errorf("case 2 got SubtitlePID=0x%x HasSubtitles=%v, want 0x120f / true", pr.SubtitlePID, pr.HasSubtitles)
	}

	// Also verify when program 333 has no audio stream at all, AudioPID remains 0 instead of stealing 0x104e.
	dataValidNoAud := makeMultiProgData(1440, 1080, 2, true)
	dataValidNoAud.Programs[2].Streams = []ffprobeStream{dataValidNoAud.Streams[4], dataValidNoAud.Streams[6]}
	prNoAud, err := selectMediaProbe("sample.ts", dataValidNoAud, 333, 0x100f, true)
	if err != nil {
		t.Fatalf("case 2b unexpected error: %v", err)
	}
	if prNoAud.HasAudio || prNoAud.AudioPID != 0 {
		t.Errorf("case 2b should not steal audio from other program, got HasAudio=%v AudioPID=0x%x", prNoAud.HasAudio, prNoAud.AudioPID)
	}

	// 3. Multi-program TS with serviceID=0, videoPID=0x100f where 0x100f has 0x0 dimensions:
	// MUST return errTargetStreamNotReady instead of falling back to 0x100e.
	if _, err := selectMediaProbe("sample.ts", dataUnprobed, 0, 0x100f, true); !errors.Is(err, errTargetStreamNotReady) {
		t.Fatalf("case 3 (strict=true): got err=%v, want errTargetStreamNotReady", err)
	}
	if _, err := selectMediaProbe("sample.ts", dataUnprobed, 0, 0x100f, false); !errors.Is(err, errTargetStreamNotReady) {
		t.Fatalf("case 3 (strict=false): got err=%v, want errTargetStreamNotReady", err)
	}

	// 4. Multi-program TS where requested serviceID=333 is absent from Programs:
	// MUST return errTargetStreamNotReady instead of capturing another program.
	dataMissingSvc := makeMultiProgData(1440, 1080, 2, false)
	for _, vidPID := range []int{0, 0x100f} {
		for _, strict := range []bool{true, false} {
			if _, err := selectMediaProbe("sample.ts", dataMissingSvc, 333, vidPID, strict); !errors.Is(err, errTargetStreamNotReady) {
				t.Fatalf("case 4 (vidPID=%d, strict=%v): got err=%v, want errTargetStreamNotReady", vidPID, strict, err)
			}
		}
	}

	// 5. Single-program file with stale serviceID/videoPID:
	// strictTarget=true returns errTargetStreamNotReady; strictTarget=false falls back gracefully.
	soleV := ffprobeStream{
		Index: 0, ID: "0x100", CodecType: "video", CodecName: "h264",
		Width: 1920, Height: 1080, AvgFrameRate: "30000/1001", StartTime: "0.0",
	}
	soleA := ffprobeStream{
		Index: 1, ID: "0x101", CodecType: "audio", CodecName: "aac",
		Channels: 2, SampleRate: "48000", StartTime: "0.0",
	}
	singleProg := ffprobeResult{
		Streams:  []ffprobeStream{soleV, soleA},
		Programs: []ffprobeProgram{{ProgramID: 101, Streams: []ffprobeStream{soleV, soleA}}},
	}
	singleProg.Format.FormatName = "mpegts"
	singleProg.Format.Duration = "5.0"
	if _, err := selectMediaProbe("single.ts", singleProg, 999, 0x999, true); !errors.Is(err, errTargetStreamNotReady) {
		t.Fatalf("case 5 (strict=true): got err=%v, want errTargetStreamNotReady", err)
	}
	prSingle, err := selectMediaProbe("single.ts", singleProg, 999, 0x999, false)
	if err != nil {
		t.Fatalf("case 5 (strict=false) unexpected error: %v", err)
	}
	if prSingle.VideoPID != 0x100 || prSingle.ProgramID != 101 {
		t.Errorf("case 5 fallback got VideoPID=0x%x ProgramID=%d, want 0x100 / 101", prSingle.VideoPID, prSingle.ProgramID)
	}

	// 6. Unconstrained (serviceID=0, videoPID=0) multi-program TS picks the largest-area valid video stream (1440x1080).
	dataValid := makeMultiProgData(1440, 1080, 2, true)
	prAuto, err := selectMediaProbe("sample.ts", dataValid, 0, 0, true)
	if err != nil {
		t.Fatalf("case 6 unexpected error: %v", err)
	}
	if prAuto.DisplayWidth != 1920 || prAuto.DisplayHeight != 1080 {
		t.Errorf("case 6 got %dx%d, want 1920x1080", prAuto.DisplayWidth, prAuto.DisplayHeight)
	}
}

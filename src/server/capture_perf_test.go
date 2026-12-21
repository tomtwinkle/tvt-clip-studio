package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEncodePNGFast_OpaqueAndTransparentAndMetadata(t *testing.T) {
	// 1. Opaque NRGBA -> fast RGB24 PNG (color type 2) + pixel-exact round-trip + EmbedPNGMetadata
	nrgba := image.NewNRGBA(image.Rect(0, 0, 32, 24))
	for y := 0; y < 24; y++ {
		for x := 0; x < 32; x++ {
			nrgba.SetNRGBA(x, y, color.NRGBA{
				R: uint8((x * 7) % 256),
				G: uint8((y * 11) % 256),
				B: uint8(((x + y) * 5) % 256),
				A: 255,
			})
		}
	}
	raw, err := encodePNGFast(nrgba)
	if err != nil {
		t.Fatalf("encodePNGFast(opaque NRGBA): %v", err)
	}
	if len(raw) < 26 || raw[25] != 2 {
		t.Fatalf("expected RGB24 color type 2 in IHDR, got %v", raw[:min(26, len(raw))])
	}
	dec, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("png.Decode(fast RGB24): %v", err)
	}
	for y := 0; y < 24; y++ {
		for x := 0; x < 32; x++ {
			c1 := nrgba.NRGBAAt(x, y)
			r, g, b, a := dec.At(x, y).RGBA()
			if uint8(r>>8) != c1.R || uint8(g>>8) != c1.G || uint8(b>>8) != c1.B || uint8(a>>8) != 255 {
				t.Fatalf("pixel mismatch at (%d,%d)", x, y)
			}
		}
	}
	meta := BuildStillMetadata("SAMPLE CH", "Sample Show #01", time.Date(2026, 1, 2, 3, 4, 5, 0, time.Local), 32, 24, nil, "note", []string{"tag1"}, nil, true, "")
	withMeta := EmbedPNGMetadata(raw, meta)
	if _, err := png.Decode(bytes.NewReader(withMeta)); err != nil {
		t.Fatalf("EmbedPNGMetadata broke fast RGB24 PNG: %v", err)
	}

	// 2. Opaque RGBA -> fast RGB24 PNG
	rgba := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			rgba.SetRGBA(x, y, color.RGBA{R: uint8(x * 16), G: uint8(y * 16), B: 99, A: 255})
		}
	}
	rawRGBA, err := encodePNGFast(rgba)
	if err != nil || len(rawRGBA) < 26 || rawRGBA[25] != 2 {
		t.Fatalf("expected opaque RGBA to encode as RGB24 PNG: err=%v", err)
	}

	// 3. Non-opaque NRGBA -> fallback preserves alpha channel
	trans := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	trans.SetNRGBA(3, 4, color.NRGBA{R: 120, G: 60, B: 200, A: 128})
	rawTrans, err := encodePNGFast(trans)
	if err != nil {
		t.Fatalf("encodePNGFast(transparent): %v", err)
	}
	decT, err := png.Decode(bytes.NewReader(rawTrans))
	if err != nil {
		t.Fatalf("png.Decode(transparent): %v", err)
	}
	_, _, _, a := decT.At(3, 4).RGBA()
	if uint8(a>>8) != 128 {
		t.Fatalf("expected alpha 128 preserved, got %d", uint8(a>>8))
	}
}

func makeTestTSPacket(pid int, pusi bool, payload []byte) []byte {
	pkt := make([]byte, 188)
	for i := range pkt {
		pkt[i] = 0xFF
	}
	pkt[0] = 0x47
	b1 := byte((pid >> 8) & 0x1F)
	if pusi {
		b1 |= 0x40
	}
	pkt[1] = b1
	pkt[2] = byte(pid & 0xFF)
	pkt[3] = 0x10 // payload only
	copy(pkt[4:], payload)
	return pkt
}

func encodeTestPTS(pts int64) []byte {
	return []byte{
		byte(0x21 | ((pts >> 29) & 0x0E)),
		byte((pts >> 22) & 0xFF),
		byte(0x01 | ((pts >> 14) & 0xFE)),
		byte((pts >> 7) & 0xFF),
		byte(0x01 | ((pts << 1) & 0xFE)),
	}
}

func TestProbeTSBytesFast_AndPIDScan(t *testing.T) {
	// PAT: program 101 -> PMT PID 0x0100
	patSec := []byte{
		0x00, 0xB0, 0x0D, 0x00, 0x01, 0xC1, 0x00, 0x00,
		0x00, 101, 0xE1, 0x00,
		0x00, 0x00, 0x00, 0x00, // CRC placeholder
	}
	patPay := append([]byte{0x00}, patSec...)

	buildPMT := func(videoStreamType byte) []byte {
		es := []byte{
			videoStreamType, 0xE1, 0x01, 0xF0, 0x00, // Video PID 0x101
			0x0F, 0xE1, 0x02, 0xF0, 0x00, // AAC Audio PID 0x102
			0x06, 0xE1, 0x03, 0xF0, 0x04, // ARIB Sub PID 0x103
			0xFD, 0x02, 0x00, 0x08, // data_component_descriptor = ARIB subtitle
		}
		secLen := 9 + len(es) + 4
		sec := []byte{
			0x02, byte(0xB0 | ((secLen >> 8) & 0x0F)), byte(secLen & 0xFF),
			0x00, 101, 0xC1, 0x00, 0x00,
			0xE1, 0x01, 0xF0, 0x00,
		}
		sec = append(sec, es...)
		sec = append(sec, 0, 0, 0, 0)
		return append([]byte{0x00}, sec...)
	}

	buildSeqPES := func(pts int64) []byte {
		pes := []byte{0x00, 0x00, 0x01, 0xE0, 0x00, 0x00, 0x80, 0x80, 0x05}
		pes = append(pes, encodeTestPTS(pts)...)
		// MPEG-2 Sequence Header: 1440x1080, DAR 16:9 (3), 29.97fps (4)
		// sw=1440 (0x5A0) -> b4=0x5A, b5_hi=0x0; sh=1080 (0x438) -> b5_lo=0x4, b6=0x38
		pes = append(pes, 0x00, 0x00, 0x01, 0xB3, 0x5A, 0x04, 0x38, 0x34, 0x00, 0x00, 0x00, 0x00)
		return pes
	}
	buildAudPES := func(pts int64) []byte {
		pes := []byte{0x00, 0x00, 0x01, 0xC0, 0x00, 0x00, 0x80, 0x80, 0x05}
		pes = append(pes, encodeTestPTS(pts)...)
		return pes
	}

	startPTS := int64(90000 * 100)
	endPTS := int64(90000 * 112)
	var ts []byte
	ts = append(ts, makeTestTSPacket(0x0000, true, patPay)...)
	ts = append(ts, makeTestTSPacket(0x0100, true, buildPMT(0x02))...)
	ts = append(ts, makeTestTSPacket(0x0101, true, buildSeqPES(startPTS))...)
	ts = append(ts, makeTestTSPacket(0x0102, true, buildAudPES(startPTS-45000))...)
	ts = append(ts, makeTestTSPacket(0x0103, true, []byte{0x00, 0x00, 0x01, 0xBD})...)
	ts = append(ts, makeTestTSPacket(0x0101, true, buildSeqPES(endPTS))...)

	pr, ok := ProbeTSBytesFast(ts, "sample.ts", 101, 0x101, 0)
	if !ok {
		t.Fatalf("expected ProbeTSBytesFast to succeed for valid MPEG-2 TS")
	}
	if pr.SrcWidth != 1440 || pr.SrcHeight != 1080 || pr.DisplayWidth != 1920 || pr.DisplayHeight != 1080 {
		t.Errorf("unexpected dimensions: %+v", pr)
	}
	if pr.FPS != 29.97 || pr.Duration != 12.0 || pr.VideoPID != 0x101 || pr.AudioPID != 0x102 || pr.SubtitlePID != 0x103 || !pr.HasSubtitles {
		t.Errorf("unexpected probe fields: %+v", pr)
	}
	if !tsHasPacketsForPID(ts, 0x101) || !tsHasPacketsForPID(ts, 0x103) || tsHasPacketsForPID(ts, 0x1FF) {
		t.Errorf("tsHasPacketsForPID returned unexpected result")
	}

	// Non-MPEG2 (H.264 stream_type 0x1B) must return ok=false so caller falls back to ffprobe.
	var tsH264 []byte
	tsH264 = append(tsH264, makeTestTSPacket(0x0000, true, patPay)...)
	tsH264 = append(tsH264, makeTestTSPacket(0x0100, true, buildPMT(0x1B))...)
	tsH264 = append(tsH264, makeTestTSPacket(0x0101, true, buildSeqPES(startPTS))...)
	tsH264 = append(tsH264, makeTestTSPacket(0x0101, true, buildSeqPES(endPTS))...)
	if _, ok := ProbeTSBytesFast(tsH264, "h264.ts", 101, 0x101, 0); ok {
		t.Errorf("expected H.264 TS to return ok=false for ffprobe fallback")
	}

	// 33-bit PTS wrap math
	wrap := int64(1) << 33
	if d := tsPTSDiffSeconds(wrap-90000*2, 90000*3); d < 4.99 || d > 5.01 {
		t.Errorf("unexpected wrapped PTS diff: %.3f", d)
	}
	_ = binary.BigEndian
}

func TestHasValidASSHeader_AndBuildShiftedFromRaw(t *testing.T) {
	emptyASS := "[Script Info]\nScriptType: v4.00+\n[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n"
	if !hasValidASSHeader(emptyASS) {
		t.Fatalf("expected valid ASS header")
	}
	cfg := defaultConfig(t.TempDir())
	if got := BuildShiftedARIBASSFromRaw(emptyASS, MediaProbe{}, cfg, 1.0, 2.0, 1920, 1080); got != "" {
		t.Errorf("expected empty result for header-only ASS, got %q", got)
	}
	withDlg := emptyASS + "Dialogue: 0,0:00:05.00,0:00:09.00,Default,,0,0,0,,Sample line\n"
	shifted := BuildShiftedARIBASSFromRaw(withDlg, MediaProbe{}, cfg, 6.0, 7.0, 1920, 1080)
	if !strings.Contains(shifted, "Dialogue:") || !strings.Contains(shifted, "Sample line") {
		t.Errorf("expected shifted dialogue, got %q", shifted)
	}
}

func TestReadCachedNicoJKWindow_IncrementalAppendAndReset(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "1700000000.txt")
	base := int64(1700000000)
	line1 := fmt.Sprintf(`<chat thread="1" no="1" date="%d" date_usec="100000">first</chat>`+"\n", base+10)
	partial := fmt.Sprintf(`<chat thread="1" no="2" date="%d" date_usec="200000">sec`, base+12)
	if err := os.WriteFile(logPath, []byte(line1+partial), 0644); err != nil {
		t.Fatal(err)
	}

	got1 := readCachedNicoJKWindow(logPath, base+8, base+20)
	if len(got1) != 1 || got1[0].Text != "first" {
		t.Fatalf("initial read got %+v, want [first]", got1)
	}
	// Cache hit with unchanged size/mtime
	gotHit := readCachedNicoJKWindow(logPath, base+8, base+20)
	if len(gotHit) != 1 || gotHit[0].Text != "first" {
		t.Fatalf("cache hit got %+v, want [first]", gotHit)
	}
	// Live append completing split <chat> tag + adding third chat
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		t.Fatal(err)
	}
	rest := fmt.Sprintf("ond</chat>\n<chat thread=\"1\" no=\"3\" date=\"%d\" date_usec=\"300000\">third</chat>\n", base+15)
	if _, err := f.WriteString(rest); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	got2 := readCachedNicoJKWindow(logPath, base+8, base+20)
	if len(got2) != 3 || got2[1].Text != "second" || got2[2].Text != "third" {
		t.Fatalf("incremental append got %+v, want [first, second, third]", got2)
	}
	// Truncation/reset reloads cleanly
	lineReset := fmt.Sprintf(`<chat thread="1" no="1" date="%d" date_usec="0">reset</chat>`+"\n", base+11)
	if err := os.WriteFile(logPath, []byte(lineReset), 0644); err != nil {
		t.Fatal(err)
	}
	got3 := readCachedNicoJKWindow(logPath, base+8, base+20)
	if len(got3) != 1 || got3[0].Text != "reset" {
		t.Fatalf("reset read got %+v, want [reset]", got3)
	}
}

func TestCapturePriorityGate_YieldAndDrain(t *testing.T) {
	gate := NewCapturePriorityGate(80 * time.Millisecond)
	if gate.IsBusy() {
		t.Fatalf("fresh gate must not be busy")
	}
	end := gate.BeginForeground()
	if !gate.IsBusy() {
		t.Fatalf("gate must be busy while foreground capture is active")
	}
	drainCh := make(chan struct{})
	done := make(chan bool, 1)
	go func() {
		done <- gate.WaitUntilQuiet(drainCh)
	}()
	time.Sleep(30 * time.Millisecond)
	select {
	case <-done:
		t.Fatalf("WaitUntilQuiet returned early while gate was active")
	default:
	}
	end()
	end() // idempotent
	select {
	case ok := <-done:
		if !ok {
			t.Fatalf("expected WaitUntilQuiet to return true once quiet")
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("WaitUntilQuiet did not unblock after quietWindow")
	}

	// Verify immediate wakeup on drainCh close even during active capture
	end2 := gate.BeginForeground()
	defer end2()
	drain2 := make(chan struct{})
	close(drain2)
	t0 := time.Now()
	if gate.WaitUntilQuiet(drain2) {
		t.Fatalf("expected false when drainCh is closed")
	}
	if time.Since(t0) > 100*time.Millisecond {
		t.Fatalf("expected immediate return on closed drainCh")
	}
}

func TestConsecutiveCaptureFromTSBytes_Under1Second(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	baseDir := t.TempDir()
	tsPath := filepath.Join(baseDir, "sample12s.ts")
	cmd := exec.Command("ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=1440x1080:rate=29.97:duration=12",
		"-c:v", "mpeg2video", "-b:v", "12000k", "-maxrate", "14000k", "-bufsize", "4000k",
		"-flags", "+ilme+ildct", "-aspect", "16:9", "-f", "mpegts", tsPath,
	)
	hideCmdWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg sample TS generation failed: %v %s", err, string(out))
	}
	tsBytes, err := os.ReadFile(tsPath)
	if err != nil {
		t.Fatal(err)
	}

	cfg := defaultConfig(baseDir)
	cfg.CapturePreset = "anime_ai"
	cfg.SuppressLogos = true
	cfg.EmbedSearchMetadata = true
	cfg.AutoLocalAIMetadata = true
	cfg.CaptureDelayMs = 300

	for _, mode := range []string{"single", "with_sub_nico"} {
		t.Run(mode, func(t *testing.T) {
			cfg.InstantCaptureMode = mode
			var maxElapsed float64
			for i := 0; i < 5; i++ {
				t0 := time.Now()
				var liveAt *time.Time
				if mode == "with_sub_nico" {
					now := time.Now()
					liveAt = &now
				}
				res, cErr := captureFromTSBytesInternal(
					baseDir, tsBytes, cfg, "SAMPLE CH", "Sample Show #01",
					0, 0, 0, "anime_ai", "bwdif", "png", nil,
					false, true, false, false, "interval",
					"", nil, "", nil, true, liveAt, mode,
				)
				wall := time.Since(t0).Seconds()
				if cErr != nil {
					t.Fatalf("iter %d failed: %v", i, cErr)
				}
				if p, _ := res["path"].(string); p == "" {
					t.Fatalf("iter %d returned empty path", i)
				}
				if wall > maxElapsed {
					maxElapsed = wall
				}
				t.Logf("mode=%s iter=%d wall=%.3fs server=%.3fs", mode, i+1, wall, res["elapsedSec"])
				if wall >= 1.0 {
					t.Errorf("mode=%s iter=%d took %.3fs (>= 1.0s target)", mode, i+1, wall)
				}
			}
			t.Logf("mode=%s maxWall=%.3fs", mode, maxElapsed)
		})
	}
}

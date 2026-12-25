package main

import (
	"bytes"
	"fmt"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestMPEG2VLCTables_RoundTrip(t *testing.T) {
	// Verify all primary LUTs have valid lengths matching code strings and no corrupted entries.
	checkVLC := func(name string, lut []vlcLUTEntry, maxBits int, code string, wantVal int16) {
		var p int
		for i := 0; i < len(code); i++ {
			p = (p << 1) | int(code[i]-'0')
		}
		idx := p << (maxBits - len(code))
		got := lut[idx]
		if int(got.bits) != len(code) || got.val != wantVal {
			t.Fatalf("%s code=%s: got=(val=%d bits=%d) want=(val=%d bits=%d)", name, code, got.val, got.bits, wantVal, len(code))
		}
	}
	checkVLC("MBAI", lutMBAI[:], 11, "1", 1)
	checkVLC("MBAI", lutMBAI[:], 11, "00000011000", 33)
	checkVLC("MBAI", lutMBAI[:], 11, "00000001000", -1)
	checkVLC("MBTypeI", lutMBTypeI[:], 2, "01", int16(mbQuant|mbIntra))
	checkVLC("MBTypeP", lutMBTypeP[:], 6, "00010", int16(mbQuant|mbFwd|mbPattern))
	checkVLC("MBTypeB", lutMBTypeB[:], 6, "11", int16(mbFwd|mbBwd|mbPattern))
	checkVLC("CBP", lutCBP[:], 9, "111", 60)
	checkVLC("CBP", lutCBP[:], 9, "000000010", 39)
	checkVLC("Motion", lutMotion[:], 11, "010", 1)
	checkVLC("Motion", lutMotion[:], 11, "00000011001", -16)
	checkVLC("DCSizeLum", lutDCSizeLum[:], 9, "100", 0)
	checkVLC("DCSizeLum", lutDCSizeLum[:], 9, "111111111", 11)
	checkVLC("DCSizeChr", lutDCSizeChr[:], 10, "1111111111", 11)

	checkAC := func(name string, prim *[1024]acLUTEntry, sec [][128]acLUTEntry, code string, wantRun uint8, wantLevel int16) {
		var p int
		for i := 0; i < len(code); i++ {
			p = (p << 1) | int(code[i]-'0')
		}
		var got acLUTEntry
		if len(code) <= 10 {
			got = prim[p<<(10-len(code))]
		} else {
			pe := prim[p>>(len(code)-10)]
			if pe.bits != 0xFF {
				t.Fatalf("%s code=%s expected secondary table, got bits=%d", name, code, pe.bits)
			}
			rem := p & ((1 << (len(code) - 10)) - 1)
			got = sec[pe.run][rem<<(17-len(code))]
		}
		if int(got.bits) != len(code) || got.run != wantRun || got.level != wantLevel {
			t.Fatalf("%s code=%s: got=(run=%d lvl=%d bits=%d) want=(run=%d lvl=%d bits=%d)",
				name, code, got.run, got.level, got.bits, wantRun, wantLevel, len(code))
		}
	}
	checkAC("B14First", &lutB14FirstPrim, lutB14Sec, "1", 0, 1)
	checkAC("B14Next", &lutB14NextPrim, lutB14Sec, "10", acRunEOB, 0)
	checkAC("B14Next", &lutB14NextPrim, lutB14Sec, "000001", acRunEscape, 0)
	checkAC("B14Next", &lutB14NextPrim, lutB14Sec, "0000000000011011", 31, 1)
	checkAC("B15", &lutB15Prim, lutB15Sec, "0110", acRunEOB, 0)
	checkAC("B15", &lutB15Prim, lutB15Sec, "10", 0, 1)
	checkAC("B15", &lutB15Prim, lutB15Sec, "0000000000011011", 31, 1)
}

func refIDCT8x8Float64(in [64]int32) [64]int32 {
	var out [64]int32
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			sum := 0.0
			for v := 0; v < 8; v++ {
				cv := 1.0
				if v == 0 {
					cv = 1.0 / math.Sqrt2
				}
				cosV := math.Cos(float64((2*y+1)*v) * math.Pi / 16.0)
				for u := 0; u < 8; u++ {
					cu := 1.0
					if u == 0 {
						cu = 1.0 / math.Sqrt2
					}
					cosU := math.Cos(float64((2*x+1)*u) * math.Pi / 16.0)
					sum += cu * cv * float64(in[v*8+u]) * cosU * cosV
				}
			}
			out[y*8+x] = int32(math.Round(sum * 0.25))
		}
	}
	return out
}

func TestMPEG2IDCT_IEEE1180Accuracy(t *testing.T) {
	maxErr := int32(0)
	seed := uint32(0x12345678)
	next := func() int32 {
		seed = seed*1664525 + 1013904223
		return int32(seed>>20) - 2048
	}
	var cases [][64]int32
	// Impulse cases
	for i := 0; i < 64; i += 9 {
		var b [64]int32
		b[i] = 1024
		cases = append(cases, b)
	}
	// DC-only and sparse
	var dc [64]int32
	dc[0] = 2040
	cases = append(cases, dc)
	// Random full-range blocks (clamped like post-dequant)
	for n := 0; n < 40; n++ {
		var b [64]int32
		for i := 0; i < 64; i++ {
			if n < 20 && i > 16 {
				continue
			}
			v := next()
			if v < -512 {
				v = -512
			} else if v > 512 {
				v = 512
			}
			b[i] = v
		}
		cases = append(cases, b)
	}
	for ci, tc := range cases {
		ref := refIDCT8x8Float64(tc)
		got := tc
		mpeg2IDCT8x8(&got)
		gotScalar := tc
		for r := 0; r < 8; r++ {
			mpeg2IDCTRow((*[8]int32)(gotScalar[r*8 : r*8+8]))
		}
		mpeg2IDCTColScalar(&gotScalar)
		for i := 0; i < 64; i++ {
			if got[i] != gotScalar[i] {
				t.Fatalf("case %d idx %d: SIMD=%d != scalar=%d", ci, i, got[i], gotScalar[i])
			}
			d := got[i] - ref[i]
			if d < 0 {
				d = -d
			}
			if d > maxErr {
				maxErr = d
			}
			if d > 1 {
				t.Fatalf("case %d idx %d: IDCT err=%d (got=%d ref=%d)", ci, i, d, got[i], ref[i])
			}
		}
	}
	t.Logf("MPEG-2 IDCT verified across %d blocks: max_err=%d (SIMD==scalar bit-exact)", len(cases), maxErr)
}

func computeYUV420pPSNR(a, b []byte, w, h int) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var mseSum float64
	for i := range a {
		d := float64(int(a[i]) - int(b[i]))
		mseSum += d * d
	}
	mse := mseSum / float64(len(a))
	if mse == 0 {
		return 99.99
	}
	return 10.0 * math.Log10((255.0*255.0)/mse)
}

func flattenMPEG2Frame(f *mpeg2YUVFrame) []byte {
	dw, dh := f.dispW, f.dispH
	dcw, dch := dw/2, dh/2
	out := make([]byte, 0, dw*dh+2*dcw*dch)
	for r := 0; r < dh; r++ {
		out = append(out, f.y[r*f.w:r*f.w+dw]...)
	}
	for r := 0; r < dch; r++ {
		out = append(out, f.u[r*f.cw:r*f.cw+dcw]...)
	}
	for r := 0; r < dch; r++ {
		out = append(out, f.v[r*f.cw:r*f.cw+dcw]...)
	}
	return out
}

func TestPureGoMPEG2Decode_MatchesFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	cases := []struct {
		name string
		args []string
	}{
		{
			name: "interlaced_IPPP",
			args: []string{"-c:v", "mpeg2video", "-b:v", "10000k", "-flags", "+ilme+ildct", "-aspect", "16:9"},
		},
		{
			name: "broadcast_B2_altscan_nlq_ivlc",
			args: []string{"-c:v", "mpeg2video", "-b:v", "10000k", "-bf", "2", "-flags", "+ilme+ildct", "-alternate_scan", "1", "-non_linear_quant", "1", "-qmax", "28", "-intra_vlc", "1", "-aspect", "16:9"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tsPath := filepath.Join(dir, tc.name+".ts")
			genArgs := []string{"-y", "-hide_banner", "-loglevel", "error",
				"-f", "lavfi", "-i", "testsrc2=size=1440x1080:rate=29.97:duration=3"}
			genArgs = append(genArgs, tc.args...)
			genArgs = append(genArgs, "-f", "mpegts", tsPath)
			mk := exec.Command(ffmpegExe(), genArgs...)
			hideCmdWindow(mk)
			if out, err := mk.CombinedOutput(); err != nil {
				t.Fatalf("generate TS failed: %v %s", err, string(out))
			}
			tsBytes, err := os.ReadFile(tsPath)
			if err != nil {
				t.Fatal(err)
			}
			pr, ok := ProbeTSBytesFast(tsBytes, tsPath, 0, 0, 0)
			if !ok {
				t.Fatalf("ProbeTSBytesFast failed")
			}
			firstVidPTS := int64(math.Round(pr.StartTime * 90000.0))

			// Decode ALL frames via FFmpeg raw yuv420p so we can match exact target frame by best PSNR.
			const w, h = 1440, 1080
			const fsz = w * h * 3 / 2
			refCmd := exec.Command(ffmpegExe(), "-y", "-hide_banner", "-loglevel", "error",
				"-f", "mpegts", "-i", tsPath, "-map", "0:v:0",
				"-f", "rawvideo", "-pix_fmt", "yuv420p", "-")
			hideCmdWindow(refCmd)
			refAll, err := refCmd.Output()
			if err != nil || len(refAll) < fsz*10 {
				t.Fatalf("ffmpeg raw decode failed: err=%v len=%d", err, len(refAll))
			}
			numRef := len(refAll) / fsz

			// Test several timestamps covering I, P, and B pictures.
			for _, target := range []float64{1.20, 1.30, 1.40, 2.00} {
				_, curr, _, gotT, dErr := decodeMPEG2FrameSetFromTS(tsBytes, pr.VideoPID, firstVidPTS, target, false)
				if dErr != nil {
					t.Fatalf("target=%.2f decode failed: %v", target, dErr)
				}
				gotBuf := flattenMPEG2Frame(curr)
				putMPEG2Frame(curr)
				bestPSNR := 0.0
				bestIdx := -1
				for ri := 0; ri < numRef; ri++ {
					psnr := computeYUV420pPSNR(gotBuf, refAll[ri*fsz:(ri+1)*fsz], w, h)
					if psnr > bestPSNR {
						bestPSNR = psnr
						bestIdx = ri
					}
				}
				t.Logf("%s target=%.2f gotT=%.3f matched frame=%d PSNR=%.2f dB", tc.name, target, gotT, bestIdx, bestPSNR)
				if bestPSNR < 50.0 {
					// Also log Y-only vs U/V PSNR for quick diagnosis if failed.
					ref := refAll[bestIdx*fsz : (bestIdx+1)*fsz]
					ySz := w * h
					cSz := ySz / 4
					yP := computeYUV420pPSNR(gotBuf[:ySz], ref[:ySz], w, h)
					uP := computeYUV420pPSNR(gotBuf[ySz:ySz+cSz], ref[ySz:ySz+cSz], w/2, h/2)
					vP := computeYUV420pPSNR(gotBuf[ySz+cSz:], ref[ySz+cSz:], w/2, h/2)
					_ = bytes.Equal(nil, nil)
					t.Fatalf("PSNR too low (%.2f dB < 50.0 dB): Y=%.2f U=%.2f V=%.2f", bestPSNR, yP, uP, vP)
				}
			}
			_ = fmt.Sprintf("")
		})
	}
}

func TestPureGoBWDIF_MatchesFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	cases := []struct {
		name string
		top  string
	}{
		{name: "tff1", top: "1"},
		{name: "tff0", top: "0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tsPath := filepath.Join(dir, "bwdif_"+tc.name+".ts")
			mk := exec.Command(ffmpegExe(), "-y", "-hide_banner", "-loglevel", "error",
				"-f", "lavfi", "-i", "testsrc2=size=1440x1080:rate=59.94:duration=2",
				"-vf", "tinterlace=interleave_top",
				"-c:v", "mpeg2video", "-b:v", "10000k", "-bf", "2",
				"-flags", "+ilme+ildct", "-top", tc.top,
				"-alternate_scan", "1", "-non_linear_quant", "1", "-qmax", "28", "-intra_vlc", "1",
				"-aspect", "16:9", "-f", "mpegts", tsPath)
			if tc.top == "0" {
				mk = exec.Command(ffmpegExe(), "-y", "-hide_banner", "-loglevel", "error",
					"-f", "lavfi", "-i", "testsrc2=size=1440x1080:rate=59.94:duration=2",
					"-vf", "tinterlace=interleave_bottom",
					"-c:v", "mpeg2video", "-b:v", "10000k", "-bf", "2",
					"-flags", "+ilme+ildct", "-top", tc.top,
					"-alternate_scan", "1", "-non_linear_quant", "1", "-qmax", "28", "-intra_vlc", "1",
					"-aspect", "16:9", "-f", "mpegts", tsPath)
			}
			hideCmdWindow(mk)
			if out, err := mk.CombinedOutput(); err != nil {
				t.Fatalf("generate TS failed: %v %s", err, string(out))
			}
			tsBytes, err := os.ReadFile(tsPath)
			if err != nil {
				t.Fatal(err)
			}
			pr, ok := ProbeTSBytesFast(tsBytes, tsPath, 0, 0, 0)
			if !ok {
				t.Fatalf("ProbeTSBytesFast failed")
			}
			firstVidPTS := int64(math.Round(pr.StartTime * 90000.0))

			const w, h = 1440, 1080
			const fsz = w * h * 3 / 2
			refCmd := exec.Command(ffmpegExe(), "-y", "-hide_banner", "-loglevel", "error",
				"-f", "mpegts", "-i", tsPath, "-map", "0:v:0",
				"-vf", "bwdif=mode=send_frame:parity=auto:deint=all",
				"-f", "rawvideo", "-pix_fmt", "yuv420p", "-")
			hideCmdWindow(refCmd)
			refAll, err := refCmd.Output()
			if err != nil || len(refAll) < fsz*10 {
				t.Fatalf("ffmpeg bwdif failed: err=%v len=%d", err, len(refAll))
			}
			numRef := len(refAll) / fsz

			for _, target := range []float64{0.80, 1.00, 1.25, 1.50} {
				prev, curr, next, gotT, dErr := decodeMPEG2FrameSetFromTS(tsBytes, pr.VideoPID, firstVidPTS, target, true)
				if dErr != nil {
					t.Fatalf("target=%.2f decode failed: %v", target, dErr)
				}
				bufPtr, gotBuf := getPooledYUV420p(w, h)
				tb := time.Now()
				bwdifDeinterlaceYUV420pInto(gotBuf, prev, curr, next)
				bwdifDur := time.Since(tb)
				tff := curr.tff
				putMPEG2Frame(curr)
				if prev != curr {
					putMPEG2Frame(prev)
				}
				if next != curr && next != prev {
					putMPEG2Frame(next)
				}

				bestPSNR := 0.0
				bestIdx := -1
				for ri := 0; ri < numRef; ri++ {
					psnr := computeYUV420pPSNR(gotBuf, refAll[ri*fsz:(ri+1)*fsz], w, h)
					if psnr > bestPSNR {
						bestPSNR = psnr
						bestIdx = ri
					}
				}
				t.Logf("%s target=%.2f gotT=%.3f tff=%v matched=%d PSNR=%.2f dB bwdif=%s",
					tc.name, target, gotT, tff, bestIdx, bestPSNR, bwdifDur)
				if bestPSNR < 42.0 {
					ref := refAll[bestIdx*fsz : (bestIdx+1)*fsz]
					ySz := w * h
					cSz := ySz / 4
					yP := computeYUV420pPSNR(gotBuf[:ySz], ref[:ySz], w, h)
					uP := computeYUV420pPSNR(gotBuf[ySz:ySz+cSz], ref[ySz:ySz+cSz], w/2, h/2)
					vP := computeYUV420pPSNR(gotBuf[ySz+cSz:], ref[ySz+cSz:], w/2, h/2)
					putPooledYUV420p(bufPtr)
					t.Fatalf("bwdif PSNR too low (%.2f dB < 42.0 dB): Y=%.2f U=%.2f V=%.2f", bestPSNR, yP, uP, vP)
				}
				putPooledYUV420p(bufPtr)
			}
		})
	}
}

func TestCaptureFromTSBytes_PureGoNoFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	tsPath := filepath.Join(dir, "sample.ts")
	mk := exec.Command(ffmpegExe(), "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=1440x1080:rate=29.97:duration=4",
		"-c:v", "mpeg2video", "-b:v", "10000k", "-bf", "2",
		"-flags", "+ilme+ildct", "-top", "1",
		"-alternate_scan", "1", "-non_linear_quant", "1", "-qmax", "28", "-intra_vlc", "1",
		"-aspect", "16:9", "-f", "mpegts", tsPath)
	hideCmdWindow(mk)
	if out, err := mk.CombinedOutput(); err != nil {
		t.Fatalf("generate TS failed: %v %s", err, string(out))
	}
	tsBytes, err := os.ReadFile(tsPath)
	if err != nil {
		t.Fatal(err)
	}

	// Hide ffmpeg from PATH so captureFromTSBytesInternal MUST succeed purely in Go
	// without spawning ffmpeg.exe or writing a temp TS file.
	origPath := os.Getenv("PATH")
	origFF := os.Getenv("TVTCLIP_FFMPEG")
	origFP := os.Getenv("TVTCLIP_FFPROBE")
	t.Cleanup(func() {
		_ = os.Setenv("PATH", origPath)
		_ = os.Setenv("TVTCLIP_FFMPEG", origFF)
		_ = os.Setenv("TVTCLIP_FFPROBE", origFP)
	})
	_ = os.Setenv("PATH", dir)
	_ = os.Setenv("TVTCLIP_FFMPEG", filepath.Join(dir, "nonexistent_ffmpeg.exe"))
	_ = os.Setenv("TVTCLIP_FFPROBE", filepath.Join(dir, "nonexistent_ffprobe.exe"))

	for _, deint := range []string{"bwdif", "none"} {
		t.Run("deint_"+deint, func(t *testing.T) {
			baseDir := t.TempDir()
			cfg := defaultConfig(baseDir)
			cfg.StillOutputDir = filepath.Join(baseDir, "out")
			cfg.TempDir = filepath.Join(baseDir, "tmp")
			cfg.CapturePreset = "pure"
			cfg.SuppressLogos = false
			cfg.EmbedSearchMetadata = true
			cfg.AutoLocalAIMetadata = false
			cfg.CaptureDelayMs = 400
			cfg.Upscale4K = false
			cfg.InstantCaptureMode = "single"
			_ = os.MkdirAll(cfg.StillOutputDir, 0755)
			_ = os.MkdirAll(cfg.TempDir, 0755)

			res, cErr := captureFromTSBytesInternal(
				baseDir, tsBytes, cfg, "SAMPLE CH", "Sample Show #01",
				0, 0, 0, "pure", deint, "png", nil,
				false, false, false, false, "interval",
				"", nil, "", nil, true, nil, "single",
			)
			if cErr != nil {
				t.Fatalf("pure-Go capture failed without ffmpeg (deint=%s): %v", deint, cErr)
			}
			// Verify no temp TS/workdir files were leaked or created.
			if entries, rdErr := os.ReadDir(cfg.TempDir); rdErr == nil && len(entries) != 0 {
				t.Fatalf("expected empty TempDir for pure-Go path, got %d entries", len(entries))
			}
			outPath, _ := res["path"].(string)
			diskPath := outPath
			if _, stErr := os.Stat(diskPath); stErr != nil {
				diskPath = withTempPrefix(outPath)
			}
			raw, rErr := os.ReadFile(diskPath)
			if rErr != nil {
				t.Fatalf("read output PNG %s: %v", diskPath, rErr)
			}
			im, dErr := png.Decode(bytes.NewReader(raw))
			if dErr != nil {
				t.Fatalf("decode output PNG: %v", dErr)
			}
			if im.Bounds().Dx() != 1920 || im.Bounds().Dy() != 1080 {
				t.Fatalf("unexpected PNG dims %dx%d", im.Bounds().Dx(), im.Bounds().Dy())
			}
		})
	}
}

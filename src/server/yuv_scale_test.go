package main

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestYUV420pBT709_FlatPrimariesAndValidation(t *testing.T) {
	if _, err := convertYUV420pBT709ToNRGBAScaled(make([]byte, 10), 4, 4, 8, 8, "lanczos"); err == nil {
		t.Fatalf("expected error on truncated yuv420p input")
	}
	if _, err := convertYUV420pBT709ToNRGBAScaled(make([]byte, 9), 3, 2, 6, 4, "lanczos"); err == nil {
		t.Fatalf("expected error on odd source width")
	}

	makeSolid := func(y, u, v uint8, w, h int) []byte {
		cw, ch := w/2, h/2
		buf := make([]byte, w*h+2*cw*ch)
		for i := 0; i < w*h; i++ {
			buf[i] = y
		}
		for i := w * h; i < w*h+cw*ch; i++ {
			buf[i] = u
		}
		for i := w*h + cw*ch; i < len(buf); i++ {
			buf[i] = v
		}
		return buf
	}

	cases := []struct {
		name         string
		y, u, v      uint8
		wantR, wantG uint8
		wantB        uint8
	}{
		{"black", 16, 128, 128, 0, 0, 0},
		{"white", 235, 128, 128, 255, 255, 255},
		{"bt709_red", 63, 102, 240, 255, 0, 0},
		{"bt709_green", 173, 42, 26, 0, 255, 0},
		{"bt709_blue", 32, 240, 118, 0, 0, 255},
	}

	for _, tc := range cases {
		yuv := makeSolid(tc.y, tc.u, tc.v, 16, 16)
		for _, dims := range [][2]int{{16, 16}, {32, 24}} {
			img, err := convertYUV420pBT709ToNRGBAScaled(yuv, 16, 16, dims[0], dims[1], "lanczos")
			if err != nil {
				t.Fatalf("%s %dx%d: %v", tc.name, dims[0], dims[1], err)
			}
			off := img.PixOffset(dims[0]/2, dims[1]/2)
			r, g, b, a := img.Pix[off], img.Pix[off+1], img.Pix[off+2], img.Pix[off+3]
			if a != 255 {
				t.Fatalf("%s %dx%d: alpha=%d want 255", tc.name, dims[0], dims[1], a)
			}
			if absInt(int(r)-int(tc.wantR)) > 2 || absInt(int(g)-int(tc.wantG)) > 2 || absInt(int(b)-int(tc.wantB)) > 2 {
				t.Fatalf("%s %dx%d: got rgb=(%d,%d,%d), want (%d,%d,%d)", tc.name, dims[0], dims[1], r, g, b, tc.wantR, tc.wantG, tc.wantB)
			}
		}
	}
}

func computeNRGBAPSNR(a, b *image.NRGBA) float64 {
	w, h := a.Bounds().Dx(), a.Bounds().Dy()
	var sumSq float64
	for y := 0; y < h; y++ {
		ao := y * a.Stride
		bo := y * b.Stride
		for x := 0; x < w; x++ {
			dr := float64(a.Pix[ao+x*4]) - float64(b.Pix[bo+x*4])
			dg := float64(a.Pix[ao+x*4+1]) - float64(b.Pix[bo+x*4+1])
			db := float64(a.Pix[ao+x*4+2]) - float64(b.Pix[bo+x*4+2])
			sumSq += dr*dr + dg*dg + db*db
		}
	}
	mse := sumSq / float64(w*h*3)
	if mse <= 0 {
		return 99.0
	}
	return 10.0 * math.Log10((255.0*255.0)/mse)
}

func TestYUV420pBT709Scaled_PSNRVsFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	const srcW, srcH = 1440, 1080
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=%dx%d:rate=30:duration=1", srcW, srcH),
		"-frames:v", "1", "-f", "rawvideo", "-pix_fmt", "yuv420p", "-",
	)
	hideCmdWindow(cmd)
	yuv, err := cmd.Output()
	if err != nil {
		t.Fatalf("generate testsrc2 yuv420p: %v", err)
	}

	cases := []struct {
		dstW, dstH int
		method     string
	}{
		{3840, 2160, "lanczos"},
		{1920, 1080, "lanczos"},
		{3840, 2160, "bicubic"},
		{3840, 2160, "spline"},
	}

	for _, tc := range cases {
		t.Run(fmt.Sprintf("%s_%dx%d", tc.method, tc.dstW, tc.dstH), func(t *testing.T) {
			got, cErr := convertYUV420pBT709ToNRGBAScaled(yuv, srcW, srcH, tc.dstW, tc.dstH, tc.method)
			if cErr != nil {
				t.Fatalf("convertYUV420pBT709ToNRGBAScaled: %v", cErr)
			}
			flags := ffmpegScaleFlagsForMethod(tc.method)
			vf := fmt.Sprintf("scale=w=%d:h=%d:flags=%s:in_color_matrix=bt709:in_range=tv:out_range=pc,format=rgb24", tc.dstW, tc.dstH, flags)
			refCmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error",
				"-f", "rawvideo", "-pix_fmt", "yuv420p", "-s", fmt.Sprintf("%dx%d", srcW, srcH), "-i", "pipe:0",
				"-vf", vf, "-frames:v", "1", "-c:v", "png", "-compression_level", "1", "-f", "image2pipe", "-",
			)
			hideCmdWindow(refCmd)
			refCmd.Stdin = bytes.NewReader(yuv)
			refPNG, rErr := refCmd.Output()
			if rErr != nil {
				t.Fatalf("ffmpeg ref scale: %v", rErr)
			}
			refIm, decErr := png.Decode(bytes.NewReader(refPNG))
			if decErr != nil {
				t.Fatalf("decode ref PNG: %v", decErr)
			}
			psnr := computeNRGBAPSNR(got, toNRGBA(refIm))
			t.Logf("%s %dx%d PSNR=%.2f dB", tc.method, tc.dstW, tc.dstH, psnr)
			if psnr < 36.0 {
				t.Fatalf("PSNR too low for %s %dx%d: %.2f dB (< 36.0 dB)", tc.method, tc.dstW, tc.dstH, psnr)
			}
		})
	}
}

func BenchmarkConvertYUV420pTo4K_Lanczos(b *testing.B) {
	const srcW, srcH = 1440, 1080
	yuv := make([]byte, srcW*srcH*3/2)
	for i := range yuv {
		yuv[i] = byte((i*13 + i/7) & 0xFF)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img, err := convertYUV420pBT709ToNRGBAScaled(yuv, srcW, srcH, 3840, 2160, "lanczos")
		if err != nil || img.Bounds().Dx() != 3840 {
			b.Fatalf("unexpected result: %v", err)
		}
	}
}

func TestYUV420pSIMDMatchesScalar(t *testing.T) {
	const dstW = 131 // odd tail coverage
	makeRow := func(seed int) []int16 {
		r := make([]int16, dstW)
		for x := 0; x < dstW; x++ {
			// Exercise clamping, negatives from ringing, and high luminance.
			r[x] = int16(((x*197 + seed*43) % 4400) - 160)
		}
		return r
	}
	yr := [6][]int16{makeRow(1), makeRow(2), makeRow(3), makeRow(4), makeRow(5), makeRow(6)}
	ur := [4][]int16{makeRow(7), makeRow(8), makeRow(9), makeRow(10)}
	vr := [4][]int16{makeRow(11), makeRow(12), makeRow(13), makeRow(14)}
	yw6 := [6]int32{-120, 420, 2100, 1800, -180, 76}
	yw4 := [4]int32{-256, 2304, 2304, -256}
	cw4 := [4]int32{-192, 2240, 2240, -192}
	const (
		cY16  = 4769
		cRV16 = 7343
		cGU16 = 873
		cGV16 = 2183
		cBU16 = 8652
	)
	got6 := make([]byte, dstW*4)
	if yuvVertBT709Row6SIMD(yr[0], yr[1], yr[2], yr[3], yr[4], yr[5], ur[0], ur[1], ur[2], ur[3], vr[0], vr[1], vr[2], vr[3], yw6, cw4, got6, dstW) {
		for x := 0; x < dstW; x++ {
			y16 := (int32(yr[0][x])*yw6[0] + int32(yr[1][x])*yw6[1] + int32(yr[2][x])*yw6[2] +
				int32(yr[3][x])*yw6[3] + int32(yr[4][x])*yw6[4] + int32(yr[5][x])*yw6[5] + 2048) >> 12
			u16 := (int32(ur[0][x])*cw4[0] + int32(ur[1][x])*cw4[1] + int32(ur[2][x])*cw4[2] + int32(ur[3][x])*cw4[3] + 2048) >> 12
			v16 := (int32(vr[0][x])*cw4[0] + int32(vr[1][x])*cw4[1] + int32(vr[2][x])*cw4[2] + int32(vr[3][x])*cw4[3] + 2048) >> 12
			if y16 < 256 {
				y16 = 256
			}
			yy := (y16 - 256) * cY16
			du, dv := u16-2048, v16-2048
			want := [4]byte{
				clampByte((yy + cRV16*dv + 32768) >> 16),
				clampByte((yy - cGU16*du - cGV16*dv + 32768) >> 16),
				clampByte((yy + cBU16*du + 32768) >> 16),
				255,
			}
			for c := 0; c < 4; c++ {
				if got6[x*4+c] != want[c] {
					t.Fatalf("row6 SIMD mismatch at x=%d c=%d: got=%d want=%d", x, c, got6[x*4+c], want[c])
				}
			}
		}
	}
	got4 := make([]byte, dstW*4)
	if yuvVertBT709Row4SIMD(yr[0], yr[1], yr[2], yr[3], ur[0], ur[1], ur[2], ur[3], vr[0], vr[1], vr[2], vr[3], yw4, cw4, got4, dstW) {
		for x := 0; x < dstW; x++ {
			y16 := (int32(yr[0][x])*yw4[0] + int32(yr[1][x])*yw4[1] + int32(yr[2][x])*yw4[2] + int32(yr[3][x])*yw4[3] + 2048) >> 12
			u16 := (int32(ur[0][x])*cw4[0] + int32(ur[1][x])*cw4[1] + int32(ur[2][x])*cw4[2] + int32(ur[3][x])*cw4[3] + 2048) >> 12
			v16 := (int32(vr[0][x])*cw4[0] + int32(vr[1][x])*cw4[1] + int32(vr[2][x])*cw4[2] + int32(vr[3][x])*cw4[3] + 2048) >> 12
			if y16 < 256 {
				y16 = 256
			}
			yy := (y16 - 256) * cY16
			du, dv := u16-2048, v16-2048
			want := [4]byte{
				clampByte((yy + cRV16*dv + 32768) >> 16),
				clampByte((yy - cGU16*du - cGV16*dv + 32768) >> 16),
				clampByte((yy + cBU16*du + 32768) >> 16),
				255,
			}
			for c := 0; c < 4; c++ {
				if got4[x*4+c] != want[c] {
					t.Fatalf("row4 SIMD mismatch at x=%d c=%d: got=%d want=%d", x, c, got4[x*4+c], want[c])
				}
			}
		}
	}
}

func computeLaplacianVar(im *image.NRGBA) float64 {
	b := im.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 3 || h < 3 {
		return 0
	}
	luma := func(x, y int) float64 {
		off := im.PixOffset(b.Min.X+x, b.Min.Y+y)
		return 0.2126*float64(im.Pix[off]) + 0.7152*float64(im.Pix[off+1]) + 0.0722*float64(im.Pix[off+2])
	}
	n := float64((w - 2) * (h - 2))
	var sum, sumSq float64
	for y := 1; y < h-1; y++ {
		for x := 1; x < w-1; x++ {
			v := -4*luma(x, y) + luma(x-1, y) + luma(x+1, y) + luma(x, y-1) + luma(x, y+1)
			sum += v
			sumSq += v * v
		}
	}
	mean := sum / n
	return sumSq/n - mean*mean
}

func TestStillQuality_PresetsAndSharpening(t *testing.T) {
	preFast := buildStillPreScaleFilterChain("fast_deblock", "bwdif")
	for _, want := range []string{"bwdif=mode=send_frame", "deblock=filter=strong", "atadenoise="} {
		if !strings.Contains(preFast, want) {
			t.Fatalf("fast_deblock pre-scale chain missing %q: %s", want, preFast)
		}
	}
	probe := MediaProbe{SrcWidth: 1440, SrcHeight: 1080}
	if canUseNativeYUVPipe("sharp_deblock", probe, 3840, 2160) {
		t.Fatalf("sharp_deblock must stay on FFmpeg path to preserve cas sharpening")
	}
	aiChain := buildStillFilterChain("anime_ai", "bwdif", 1440, 1080, true)
	for _, want := range []string{"deblock=filter=weak", "atadenoise="} {
		if !strings.Contains(aiChain, want) {
			t.Fatalf("anime_ai chain missing %q: %s", want, aiChain)
		}
	}

	// Smooth high-contrast lineart (6px anti-aliased strokes like 4x ESRGAN output):
	// Lanczos-3 preserves strictly sharper edges than Bilinear without aliasing artifacts.
	makeLineart := func(w, h int) *image.NRGBA {
		im := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				off := y*im.Stride + x*4
				// Smooth periodic bars/diagonals above Nyquist so Bilinear cannot beat Lanczos via aliasing.
				p := math.Abs(float64((x*3+y*4)%192) - 96.0)
				tVal := math.Max(0, math.Min(1, (p-10.0)/10.0))
				bgR := uint8(20 + tVal*210)
				bgG := uint8(25 + tVal*200)
				bgB := uint8(35 + tVal*180)
				im.Pix[off], im.Pix[off+1], im.Pix[off+2], im.Pix[off+3] = bgR, bgG, bgB, 255
			}
		}
		return im
	}
	src := makeLineart(1440, 1080)
	gotBil := resizeNRGBABilinear(src, 960, 540)
	gotLan := resizeNRGBALanczos3(src, 960, 540)
	sharpBil := computeLaplacianVar(gotBil)
	sharpLan := computeLaplacianVar(gotLan)
	var sumBil, sumLan float64
	for y := 0; y < 540; y++ {
		for x := 0; x < 960; x++ {
			o := y*gotBil.Stride + x*4
			for c := 0; c < 3; c++ {
				sumBil += float64(gotBil.Pix[o+c])
				sumLan += float64(gotLan.Pix[o+c])
			}
		}
	}
	meanDiff := math.Abs(sumBil-sumLan) / float64(960*540*3)
	t.Logf("lineart 1440x1080->960x540: sharpBil=%.1f sharpLan=%.1f meanDiff=%.3f", sharpBil, sharpLan, meanDiff)
	if sharpLan <= sharpBil {
		t.Fatalf("expected Lanczos-3 sharper than Bilinear: %.1f <= %.1f", sharpLan, sharpBil)
	}
	if meanDiff >= 1.0 {
		t.Fatalf("unexpected color shift between Lanczos-3 and Bilinear: meanDiff=%.3f", meanDiff)
	}
	// Horizontal-only fast path (e.g. anamorphic 2x output) must also sharpen cleanly.
	srcH := makeLineart(720, 540)
	gotH := resizeNRGBALanczos3(srcH, 960, 540)
	sharpHBil := computeLaplacianVar(resizeNRGBABilinear(srcH, 960, 540))
	sharpHLan := computeLaplacianVar(gotH)
	t.Logf("lineart horiz 720x540->960x540: sharpBil=%.1f sharpLan=%.1f", sharpHBil, sharpHLan)
	if sharpHLan <= sharpHBil {
		t.Fatalf("expected horizontal-only Lanczos-3 sharper than Bilinear: %.1f <= %.1f", sharpHLan, sharpHBil)
	}

	// Verify fast_deblock native YUV pipe matches FFmpeg fast_deblock reference (PSNR >= 45 dB).
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	tsPath := filepath.Join(dir, "interlaced.ts")
	mk := exec.Command(ffmpegExe(), "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=1440x1080:rate=29.97:duration=3",
		"-c:v", "mpeg2video", "-b:v", "8000k", "-flags", "+ilme+ildct", "-aspect", "16:9",
		"-f", "mpegts", tsPath,
	)
	hideCmdWindow(mk)
	if out, err := mk.CombinedOutput(); err != nil {
		t.Fatalf("make synthetic TS failed: %v %s", err, string(out))
	}
	pr := MediaProbe{Path: tsPath, SrcWidth: 1440, SrcHeight: 1080, DisplayWidth: 1920, DisplayHeight: 1080, Duration: 3.0}
	gotFast, _, _, err := extractFrameToNRGBAYUVPipeInDirTracked(dir, pr, 1.5, 0.75, preFast, 1440, 1080, 3840, 2160, "lanczos", false, false)
	if err != nil {
		t.Fatalf("native yuv fast_deblock failed: %v", err)
	}
	refPath := filepath.Join(dir, "ref_fast.png")
	refChain := buildStillFilterChainWithMethod("fast_deblock", "bwdif", 3840, 2160, false, "lanczos")
	refCmd := exec.Command(ffmpegExe(), "-y", "-hide_banner", "-loglevel", "error",
		"-f", "mpegts", "-ss", "1.000", "-i", tsPath, "-ss", "0.500",
		"-map", "0:v:0", "-vf", refChain, "-frames:v", "1", "-an", "-sn", refPath,
	)
	hideCmdWindow(refCmd)
	if out, rErr := refCmd.CombinedOutput(); rErr != nil {
		t.Fatalf("ffmpeg ref fast_deblock failed: %v %s", rErr, string(out))
	}
	refBytes, err := os.ReadFile(refPath)
	if err != nil {
		t.Fatal(err)
	}
	refIm, err := png.Decode(bytes.NewReader(refBytes))
	if err != nil {
		t.Fatal(err)
	}
	psnr := computeNRGBAPSNR(gotFast, toNRGBA(refIm))
	t.Logf("fast_deblock 4K native YUV vs FFmpeg reference PSNR=%.2f dB", psnr)
	if psnr < 45.0 {
		t.Fatalf("fast_deblock PSNR too low: %.2f dB (< 45.0 dB)", psnr)
	}
}

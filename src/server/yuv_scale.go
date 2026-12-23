package main

import (
	"fmt"
	"image"
	"math"
	"runtime"
	"sync"
)

type resampleTap struct {
	start   int
	weights [6]int32 // 12-bit fixed-point weights (sum = 4096)
}

var yuvScaleBufPool sync.Pool

const maxPooledYUVScaleCap = 16 * 1024 * 1024

func getInt16Buf(n int) (*[]int16, []int16) {
	if p := yuvScaleBufPool.Get(); p != nil {
		bp := p.(*[]int16)
		if cap(*bp) >= n {
			return bp, (*bp)[:n]
		}
	}
	b := make([]int16, n)
	return &b, b
}

func putInt16Buf(bp *[]int16) {
	if bp != nil && cap(*bp) <= maxPooledYUVScaleCap {
		yuvScaleBufPool.Put(bp)
	}
}

func sinc(x float64) float64 {
	if x == 0 {
		return 1.0
	}
	px := math.Pi * x
	return math.Sin(px) / px
}

func kernelWeight(method string, d float64) float64 {
	ad := math.Abs(d)
	switch method {
	case "bicubic":
		// Keys / Catmull-Rom cubic (a = -0.5), support radius 2
		const a = -0.5
		if ad < 1.0 {
			return (a+2.0)*ad*ad*ad - (a+3.0)*ad*ad + 1.0
		}
		if ad < 2.0 {
			return a*ad*ad*ad - 5.0*a*ad*ad + 8.0*a*ad - 4.0*a
		}
		return 0.0
	case "spline":
		// Natural spline16-like cubic kernel, support radius 2 (sharper than B-spline)
		if ad < 1.0 {
			return ((ad - 9.0/5.0)*ad - 1.0/5.0)*ad + 1.0
		}
		if ad < 2.0 {
			t := ad - 1.0
			return ((-1.0/3.0*t + 4.0/5.0)*t - 7.0/15.0)*t
		}
		return 0.0
	default:
		// Lanczos-3, support radius 3
		if ad < 3.0 {
			return sinc(ad) * sinc(ad/3.0)
		}
		return 0.0
	}
}

func kernelTaps(method string) int {
	if method == "bicubic" || method == "spline" {
		return 4
	}
	return 6
}

func normalizeYUVScaleMethod(method string) string {
	switch NormalizeUpscaleMethod(method) {
	case "bicubic":
		return "bicubic"
	case "spline":
		return "spline"
	default:
		return "lanczos"
	}
}

type resampleTapKey struct {
	srcSize, dstSize int
	method           string
	chromaLeftSited  bool
}

var resampleTapCache sync.Map

// buildResampleTaps returns cached fixed-point 12-bit separable resampling taps (sum == 4096).
// When chromaLeftSited is true (MPEG-2 / BT.709 4:2:0 horizontal siting), the mapping
// preserves left-aligned chroma sample positions relative to luma.
func buildResampleTaps(srcSize, dstSize int, method string, chromaLeftSited bool) []resampleTap {
	key := resampleTapKey{
		srcSize:         srcSize,
		dstSize:         dstSize,
		method:          method,
		chromaLeftSited: chromaLeftSited,
	}
	if cached, ok := resampleTapCache.Load(key); ok {
		return cached.([]resampleTap)
	}
	numTaps := kernelTaps(method)
	radius := numTaps / 2
	ratio := float64(srcSize) / float64(dstSize)
	scale := 1.0
	if ratio > 1.0 {
		scale = ratio
	}
	support := float64(radius) * scale
	taps := make([]resampleTap, dstSize)
	const one = 4096

	// For downsampling with wider support, clamp to 6 taps when using lanczos/bicubic tables
	// by keeping radius fixed at the table width and normalizing weights.
	_ = support
	var raw [6]float64
	for i := 0; i < dstSize; i++ {
		var center float64
		if chromaLeftSited {
			center = (float64(i)+0.5)*ratio - 0.25
		} else {
			center = (float64(i)+0.5)*ratio - 0.5
		}
		start := int(math.Floor(center)) - radius + 1
		sum := 0.0
		for k := 0; k < numTaps; k++ {
			pos := float64(start + k)
			w := kernelWeight(method, (center-pos)/scale)
			raw[k] = w
			sum += w
		}
		if sum == 0 {
			raw[radius-1] = 1.0
			sum = 1.0
		}
		var rt resampleTap
		rt.start = start
		wSum := 0
		bestK := 0
		bestAbs := -1.0
		for k := 0; k < numTaps; k++ {
			wf := raw[k] / sum
			if math.Abs(wf) > bestAbs {
				bestAbs = math.Abs(wf)
				bestK = k
			}
			wi := int(math.Round(wf * float64(one)))
			rt.weights[k] = int32(wi)
			wSum += wi
		}
		rt.weights[bestK] += int32(one - wSum)
		taps[i] = rt
	}
	resampleTapCache.Store(key, taps)
	return taps
}

func clampByte(v int32) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v)
}

func clampI16(v, lo, hi int32) int16 {
	if v <= lo {
		return int16(lo)
	}
	if v >= hi {
		return int16(hi)
	}
	return int16(v)
}

var nrgbaPixPool sync.Pool

const maxPooledNRGBAPixCap = 36 * 1024 * 1024

// getPooledNRGBA borrows a contiguous pixel buffer sized for w*h NRGBA pixels.
// Callers must ensure no goroutine retains dst after putPooledNRGBA is called.
func getPooledNRGBA(w, h int) (*image.NRGBA, *[]byte) {
	need := w * h * 4
	if need <= 0 || need > maxPooledNRGBAPixCap {
		return image.NewNRGBA(image.Rect(0, 0, w, h)), nil
	}
	if p := nrgbaPixPool.Get(); p != nil {
		bp := p.(*[]byte)
		if cap(*bp) >= need {
			pix := (*bp)[:need]
			return &image.NRGBA{Pix: pix, Stride: w * 4, Rect: image.Rect(0, 0, w, h)}, bp
		}
	}
	b := make([]byte, need)
	bp := &b
	return &image.NRGBA{Pix: b, Stride: w * 4, Rect: image.Rect(0, 0, w, h)}, bp
}

func putPooledNRGBA(bp *[]byte) {
	if bp != nil && cap(*bp) <= maxPooledNRGBAPixCap {
		nrgbaPixPool.Put(bp)
	}
}

func convertYUV420pBT709SameSize(yuv []byte, w, h int) *image.NRGBA {
	return convertYUV420pBT709SameSizeInto(yuv, w, h, nil)
}

func convertYUV420pBT709SameSizeInto(yuv []byte, w, h int, dst *image.NRGBA) *image.NRGBA {
	cw := w / 2
	ch := h / 2
	yPlane := yuv[:w*h]
	uPlane := yuv[w*h : w*h+cw*ch]
	vPlane := yuv[w*h+cw*ch : w*h+2*cw*ch]
	if dst == nil || dst.Bounds().Dx() != w || dst.Bounds().Dy() != h || dst.Stride < w*4 || len(dst.Pix) < (h-1)*dst.Stride+w*4 {
		dst = image.NewNRGBA(image.Rect(0, 0, w, h))
	}
	pix := dst.Pix
	stride := dst.Stride

	// BT.709 TV range (Y: 16..235, Cb/Cr: 16..240) -> PC range (0..255), 16-bit fixed-point.
	const (
		cY  = 76309  // 1.16438356 * 65536
		cRV = 117489 // 1.79274107 * 65536
		cGU = 13975  // 0.21324861 * 65536
		cGV = 34925  // 0.53290933 * 65536
		cBU = 138438 // 2.11240179 * 65536
	)

	parallelYUVRows(h, 64, func(yStart, yEnd int) {
		for y := yStart; y < yEnd; y++ {
			yRow := yPlane[y*w : (y+1)*w]
			dRow := pix[y*stride : y*stride+w*4]
			cy0 := y >> 1
			cy1 := cy0
			var fy int32
			if y&1 == 0 {
				if y > 0 {
					cy0 = (y - 1) >> 1
					fy = 1
				}
			} else {
				if cy0+1 < ch {
					cy1 = cy0 + 1
					fy = 1
				}
			}
			// 3:1 vertical blend for MPEG-2 centered-vertical 4:2:0 siting
			w0y, w1y := int32(4), int32(0)
			if fy != 0 {
				w0y, w1y = 1, 3
				if y&1 == 1 {
					w0y, w1y = 3, 1
				}
			}
			uRow0 := uPlane[cy0*cw : (cy0+1)*cw]
			uRow1 := uPlane[cy1*cw : (cy1+1)*cw]
			vRow0 := vPlane[cy0*cw : (cy0+1)*cw]
			vRow1 := vPlane[cy1*cw : (cy1+1)*cw]
			_ = yRow[w-1]
			_ = dRow[w*4-1]
			for x := 0; x < w; x++ {
				cx0 := x >> 1
				var uu, vv int32
				if x&1 == 0 || cx0+1 >= cw {
					uu = (int32(uRow0[cx0])*w0y + int32(uRow1[cx0])*w1y + 2) >> 2
					vv = (int32(vRow0[cx0])*w0y + int32(vRow1[cx0])*w1y + 2) >> 2
				} else {
					u0 := int32(uRow0[cx0])*w0y + int32(uRow1[cx0])*w1y
					u1 := int32(uRow0[cx0+1])*w0y + int32(uRow1[cx0+1])*w1y
					v0 := int32(vRow0[cx0])*w0y + int32(vRow1[cx0])*w1y
					v1 := int32(vRow0[cx0+1])*w0y + int32(vRow1[cx0+1])*w1y
					uu = (u0 + u1 + 4) >> 3
					vv = (v0 + v1 + 4) >> 3
				}
				yy := (int32(yRow[x]) - 16) * cY
				if yy < 0 {
					yy = 0
				}
				du := uu - 128
				dv := vv - 128
				dp := x * 4
				dRow[dp] = clampByte((yy + cRV*dv + 32768) >> 16)
				dRow[dp+1] = clampByte((yy - cGU*du - cGV*dv + 32768) >> 16)
				dRow[dp+2] = clampByte((yy + cBU*du + 32768) >> 16)
				dRow[dp+3] = 255
			}
		}
	})
	return dst
}

func horizResamplePlaneToI16(src []byte, srcW, srcH int, taps []resampleTap, numTaps int, dst []int16, dstW int) {
	maxX := srcW - 1
	parallelYUVRows(srcH, 64, func(yStart, yEnd int) {
		for y := yStart; y < yEnd; y++ {
			sRow := src[y*srcW : (y+1)*srcW]
			dRow := dst[y*dstW : (y+1)*dstW]
			_ = dRow[dstW-1]
			if numTaps == 6 {
				for x := 0; x < dstW; x++ {
					rt := taps[x]
					st := rt.start
					var sum int32
					if st >= 0 && st+5 <= maxX {
						_ = sRow[st+5]
						sum = int32(sRow[st])*rt.weights[0] +
							int32(sRow[st+1])*rt.weights[1] +
							int32(sRow[st+2])*rt.weights[2] +
							int32(sRow[st+3])*rt.weights[3] +
							int32(sRow[st+4])*rt.weights[4] +
							int32(sRow[st+5])*rt.weights[5]
					} else {
						for k := 0; k < 6; k++ {
							ix := st + k
							if ix < 0 {
								ix = 0
							} else if ix > maxX {
								ix = maxX
							}
							sum += int32(sRow[ix]) * rt.weights[k]
						}
					}
					// Scale by 16 (4 fractional bits) from 12-bit weights: >> 8
					dRow[x] = clampI16((sum+128)>>8, 0, 4080)
				}
			} else {
				for x := 0; x < dstW; x++ {
					rt := taps[x]
					st := rt.start
					var sum int32
					if st >= 0 && st+3 <= maxX {
						_ = sRow[st+3]
						sum = int32(sRow[st])*rt.weights[0] +
							int32(sRow[st+1])*rt.weights[1] +
							int32(sRow[st+2])*rt.weights[2] +
							int32(sRow[st+3])*rt.weights[3]
					} else {
						for k := 0; k < 4; k++ {
							ix := st + k
							if ix < 0 {
								ix = 0
							} else if ix > maxX {
								ix = maxX
							}
							sum += int32(sRow[ix]) * rt.weights[k]
						}
					}
					dRow[x] = clampI16((sum+128)>>8, 0, 4080)
				}
			}
		}
	})
}

func clampRowIdx(y, maxY int) int {
	if y < 0 {
		return 0
	}
	if y > maxY {
		return maxY
	}
	return y
}

// convertYUV420pBT709ToNRGBAScaled converts a planar YUV420p frame (BT.709 TV range)
// directly to a scaled *image.NRGBA using parallel separable Lanczos-3, Bicubic, or Spline
// resampling in Pure Go (no unsafe, zero FFmpeg 4K swscale/PNG bottleneck).
func convertYUV420pBT709ToNRGBAScaled(yuv []byte, srcW, srcH, dstW, dstH int, method string) (*image.NRGBA, error) {
	return convertYUV420pBT709ToNRGBAScaledInto(yuv, srcW, srcH, dstW, dstH, method, nil)
}

func convertYUV420pBT709ToNRGBAScaledInto(yuv []byte, srcW, srcH, dstW, dstH int, method string, dst *image.NRGBA) (*image.NRGBA, error) {
	if srcW <= 0 || srcH <= 0 || srcW%2 != 0 || srcH%2 != 0 || dstW <= 0 || dstH <= 0 {
		return nil, fmt.Errorf("invalid yuv420p scale dimensions %dx%d -> %dx%d", srcW, srcH, dstW, dstH)
	}
	want := srcW * srcH * 3 / 2
	if len(yuv) != want {
		return nil, fmt.Errorf("yuv420p byte length mismatch: got %d, want %d", len(yuv), want)
	}
	if srcW == dstW && srcH == dstH {
		return convertYUV420pBT709SameSizeInto(yuv, srcW, srcH, dst), nil
	}

	norm := normalizeYUVScaleMethod(method)
	yTaps := kernelTaps(norm)
	cw := srcW / 2
	ch := srcH / 2
	yPlane := yuv[:srcW*srcH]
	uPlane := yuv[srcW*srcH : srcW*srcH+cw*ch]
	vPlane := yuv[srcW*srcH+cw*ch : want]

	yXTaps := buildResampleTaps(srcW, dstW, norm, false)
	yYTaps := buildResampleTaps(srcH, dstH, norm, false)
	cXTaps := buildResampleTaps(cw, dstW, "bicubic", false)
	cYTaps := buildResampleTaps(ch, dstH, "bicubic", false)

	tmpYP, tmpY := getInt16Buf(srcH * dstW)
	tmpUP, tmpU := getInt16Buf(ch * dstW)
	tmpVP, tmpV := getInt16Buf(ch * dstW)
	defer putInt16Buf(tmpYP)
	defer putInt16Buf(tmpUP)
	defer putInt16Buf(tmpVP)

	// Pass 1: Horizontal separable resampling of Y, U, and V planes.
	horizResamplePlaneToI16(yPlane, srcW, srcH, yXTaps, yTaps, tmpY, dstW)
	horizResamplePlaneToI16(uPlane, cw, ch, cXTaps, 4, tmpU, dstW)
	horizResamplePlaneToI16(vPlane, cw, ch, cXTaps, 4, tmpV, dstW)

	if dst == nil || dst.Bounds().Dx() != dstW || dst.Bounds().Dy() != dstH || dst.Stride < dstW*4 || len(dst.Pix) < (dstH-1)*dst.Stride+dstW*4 {
		dst = image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	}
	pix := dst.Pix
	stride := dst.Stride

	// Intermediate tmp values are scaled by 16 (4 fractional bits) and vertical taps sum to 4096 (12 bits).
	// Total shift = 16 bits -> exact value in [0..255] after (sum + 32768) >> 16.
	// BT.709 TV->PC coefficients scaled by 256 (then >> 8 after multiplying by 0..255, or >> 12 with 16x input):
	// Use 16-bit precision for color conversion from integer Y,U,V scaled by 16:
	//   (Y16 - 256) * (76309 >> 4) = (Y16 - 256) * 4769 -> shift 16
	const (
		cY16  = 4769 // 1.16438356 * 65536 / 16
		cRV16 = 7343 // 1.79274107 * 65536 / 16
		cGU16 = 873  // 0.21324861 * 65536 / 16
		cGV16 = 2183 // 0.53290933 * 65536 / 16
		cBU16 = 8652 // 2.11240179 * 65536 / 16
	)
	maxY := srcH - 1
	maxCY := ch - 1

	// Pass 2: Vertical separable resampling + BT.709 TV->PC conversion directly into dst.Pix.
	parallelYUVRows(dstH, 64, func(yStart, yEnd int) {
		for y := yStart; y < yEnd; y++ {
			yt := yYTaps[y]
			ct := cYTaps[y]
			dRow := pix[y*stride : y*stride+dstW*4]
			_ = dRow[dstW*4-1]

			ur0 := tmpU[clampRowIdx(ct.start, maxCY)*dstW : (clampRowIdx(ct.start, maxCY)+1)*dstW]
			ur1 := tmpU[clampRowIdx(ct.start+1, maxCY)*dstW : (clampRowIdx(ct.start+1, maxCY)+1)*dstW]
			ur2 := tmpU[clampRowIdx(ct.start+2, maxCY)*dstW : (clampRowIdx(ct.start+2, maxCY)+1)*dstW]
			ur3 := tmpU[clampRowIdx(ct.start+3, maxCY)*dstW : (clampRowIdx(ct.start+3, maxCY)+1)*dstW]
			vr0 := tmpV[clampRowIdx(ct.start, maxCY)*dstW : (clampRowIdx(ct.start, maxCY)+1)*dstW]
			vr1 := tmpV[clampRowIdx(ct.start+1, maxCY)*dstW : (clampRowIdx(ct.start+1, maxCY)+1)*dstW]
			vr2 := tmpV[clampRowIdx(ct.start+2, maxCY)*dstW : (clampRowIdx(ct.start+2, maxCY)+1)*dstW]
			vr3 := tmpV[clampRowIdx(ct.start+3, maxCY)*dstW : (clampRowIdx(ct.start+3, maxCY)+1)*dstW]
			cw0, cw1, cw2, cw3 := ct.weights[0], ct.weights[1], ct.weights[2], ct.weights[3]
			_ = ur0[dstW-1]
			_ = ur1[dstW-1]
			_ = ur2[dstW-1]
			_ = ur3[dstW-1]
			_ = vr0[dstW-1]
			_ = vr1[dstW-1]
			_ = vr2[dstW-1]
			_ = vr3[dstW-1]

			if yTaps == 6 {
				yr0 := tmpY[clampRowIdx(yt.start, maxY)*dstW : (clampRowIdx(yt.start, maxY)+1)*dstW]
				yr1 := tmpY[clampRowIdx(yt.start+1, maxY)*dstW : (clampRowIdx(yt.start+1, maxY)+1)*dstW]
				yr2 := tmpY[clampRowIdx(yt.start+2, maxY)*dstW : (clampRowIdx(yt.start+2, maxY)+1)*dstW]
				yr3 := tmpY[clampRowIdx(yt.start+3, maxY)*dstW : (clampRowIdx(yt.start+3, maxY)+1)*dstW]
				yr4 := tmpY[clampRowIdx(yt.start+4, maxY)*dstW : (clampRowIdx(yt.start+4, maxY)+1)*dstW]
				yr5 := tmpY[clampRowIdx(yt.start+5, maxY)*dstW : (clampRowIdx(yt.start+5, maxY)+1)*dstW]
				yw0, yw1, yw2, yw3, yw4, yw5 := yt.weights[0], yt.weights[1], yt.weights[2], yt.weights[3], yt.weights[4], yt.weights[5]
				_ = yr0[dstW-1]
				_ = yr1[dstW-1]
				_ = yr2[dstW-1]
				_ = yr3[dstW-1]
				_ = yr4[dstW-1]
				_ = yr5[dstW-1]

				if yuvVertBT709Row6SIMD(yr0, yr1, yr2, yr3, yr4, yr5, ur0, ur1, ur2, ur3, vr0, vr1, vr2, vr3, yt.weights, [4]int32(ct.weights[:4]), dRow, dstW) {
					continue
				}
				for x := 0; x < dstW; x++ {
					y16 := (int32(yr0[x])*yw0 + int32(yr1[x])*yw1 + int32(yr2[x])*yw2 +
						int32(yr3[x])*yw3 + int32(yr4[x])*yw4 + int32(yr5[x])*yw5 + 2048) >> 12
					u16 := (int32(ur0[x])*cw0 + int32(ur1[x])*cw1 + int32(ur2[x])*cw2 + int32(ur3[x])*cw3 + 2048) >> 12
					v16 := (int32(vr0[x])*cw0 + int32(vr1[x])*cw1 + int32(vr2[x])*cw2 + int32(vr3[x])*cw3 + 2048) >> 12
					if y16 < 256 {
						y16 = 256
					}
					yy := (y16 - 256) * cY16
					du := u16 - 2048
					dv := v16 - 2048
					dp := x * 4
					dRow[dp] = clampByte((yy + cRV16*dv + 32768) >> 16)
					dRow[dp+1] = clampByte((yy - cGU16*du - cGV16*dv + 32768) >> 16)
					dRow[dp+2] = clampByte((yy + cBU16*du + 32768) >> 16)
					dRow[dp+3] = 255
				}
			} else {
				yr0 := tmpY[clampRowIdx(yt.start, maxY)*dstW : (clampRowIdx(yt.start, maxY)+1)*dstW]
				yr1 := tmpY[clampRowIdx(yt.start+1, maxY)*dstW : (clampRowIdx(yt.start+1, maxY)+1)*dstW]
				yr2 := tmpY[clampRowIdx(yt.start+2, maxY)*dstW : (clampRowIdx(yt.start+2, maxY)+1)*dstW]
				yr3 := tmpY[clampRowIdx(yt.start+3, maxY)*dstW : (clampRowIdx(yt.start+3, maxY)+1)*dstW]
				yw0, yw1, yw2, yw3 := yt.weights[0], yt.weights[1], yt.weights[2], yt.weights[3]
				_ = yr0[dstW-1]
				_ = yr1[dstW-1]
				_ = yr2[dstW-1]
				_ = yr3[dstW-1]

				if yuvVertBT709Row4SIMD(yr0, yr1, yr2, yr3, ur0, ur1, ur2, ur3, vr0, vr1, vr2, vr3, [4]int32(yt.weights[:4]), [4]int32(ct.weights[:4]), dRow, dstW) {
					continue
				}
				for x := 0; x < dstW; x++ {
					y16 := (int32(yr0[x])*yw0 + int32(yr1[x])*yw1 + int32(yr2[x])*yw2 + int32(yr3[x])*yw3 + 2048) >> 12
					u16 := (int32(ur0[x])*cw0 + int32(ur1[x])*cw1 + int32(ur2[x])*cw2 + int32(ur3[x])*cw3 + 2048) >> 12
					v16 := (int32(vr0[x])*cw0 + int32(vr1[x])*cw1 + int32(vr2[x])*cw2 + int32(vr3[x])*cw3 + 2048) >> 12
					if y16 < 256 {
						y16 = 256
					}
					yy := (y16 - 256) * cY16
					du := u16 - 2048
					dv := v16 - 2048
					dp := x * 4
					dRow[dp] = clampByte((yy + cRV16*dv + 32768) >> 16)
					dRow[dp+1] = clampByte((yy - cGU16*du - cGV16*dv + 32768) >> 16)
					dRow[dp+2] = clampByte((yy + cBU16*du + 32768) >> 16)
					dRow[dp+3] = 255
				}
			}
		}
	})
	return dst, nil
}


func parallelYUVRows(h, minParallelH int, fn func(yStart, yEnd int)) {
	workers := 1
	if h >= minParallelH {
		workers = min(12, runtime.GOMAXPROCS(0))
	}
	if workers <= 1 {
		fn(0, h)
		return
	}
	chunk := (h + workers - 1) / workers
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		ys := w * chunk
		if ys >= h {
			break
		}
		ye := min(h, ys+chunk)
		wg.Add(1)
		go func(sY, eY int) {
			defer wg.Done()
			fn(sY, eY)
		}(ys, ye)
	}
	wg.Wait()
}

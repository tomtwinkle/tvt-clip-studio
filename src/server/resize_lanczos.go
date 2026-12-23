package main

import (
	"image"
	"math"
)

type dynLanczosTap struct {
	start   int
	weights []int32 // 12-bit fixed-point weights (sum == 4096)
}

func buildDynamicLanczos3Taps(srcSize, dstSize int) []dynLanczosTap {
	ratio := float64(srcSize) / float64(dstSize)
	scale := 1.0
	if ratio > 1.0 {
		scale = ratio
	}
	support := 3.0 * scale
	taps := make([]dynLanczosTap, dstSize)
	const one = 4096
	for i := 0; i < dstSize; i++ {
		center := (float64(i)+0.5)*ratio - 0.5
		start := int(math.Ceil(center - support))
		end := int(math.Floor(center + support))
		if end < start {
			end = start
		}
		n := end - start + 1
		raw := make([]float64, n)
		sum := 0.0
		for k := 0; k < n; k++ {
			pos := float64(start + k)
			w := kernelWeight("lanczos", (center-pos)/scale)
			raw[k] = w
			sum += w
		}
		if sum == 0 {
			mid := n / 2
			raw[mid] = 1.0
			sum = 1.0
		}
		weights := make([]int32, n)
		wSum := 0
		bestK := 0
		bestAbs := -1.0
		for k := 0; k < n; k++ {
			wf := raw[k] / sum
			if math.Abs(wf) > bestAbs {
				bestAbs = math.Abs(wf)
				bestK = k
			}
			wi := int(math.Round(wf * float64(one)))
			weights[k] = int32(wi)
			wSum += wi
		}
		weights[bestK] += int32(one - wSum)
		taps[i] = dynLanczosTap{start: start, weights: weights}
	}
	return taps
}

// resizeNRGBALanczos3 resizes an NRGBA image using parallel separable Lanczos-3 resampling
// with dynamic filter support for downscaling (anti-aliased, zero blur vs bilinear).
func resizeNRGBALanczos3(src *image.NRGBA, dstW, dstH int) *image.NRGBA {
	if src == nil {
		return nil
	}
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw == dstW && sh == dstH {
		return src
	}
	if sw <= 0 || sh <= 0 || dstW <= 0 || dstH <= 0 {
		return src
	}
	xTaps := buildDynamicLanczos3Taps(sw, dstW)
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	maxX := sw - 1
	maxY := sh - 1

	// Horizontal-only fast path (e.g. 2880x2160 -> 3840x2160 anamorphic ESRGAN x2 output).
	if sh == dstH {
		parallelYUVRows(sh, 32, func(yStart, yEnd int) {
			for y := yStart; y < yEnd; y++ {
				sOff := src.PixOffset(sb.Min.X, sb.Min.Y+y)
				sRow := src.Pix[sOff : sOff+sw*4]
				dRow := dst.Pix[y*dst.Stride : y*dst.Stride+dstW*4]
				_ = dRow[dstW*4-1]
				for x := 0; x < dstW; x++ {
					t := xTaps[x]
					ws := t.weights
					n := len(ws)
					st := t.start
					var sr, sg, sbv, sa int32
					if st >= 0 && st+n-1 <= maxX {
						for k := 0; k < n; k++ {
							p := (st + k) * 4
							wk := ws[k]
							sr += int32(sRow[p]) * wk
							sg += int32(sRow[p+1]) * wk
							sbv += int32(sRow[p+2]) * wk
							sa += int32(sRow[p+3]) * wk
						}
					} else {
						for k := 0; k < n; k++ {
							ix := st + k
							if ix < 0 {
								ix = 0
							} else if ix > maxX {
								ix = maxX
							}
							p := ix * 4
							wk := ws[k]
							sr += int32(sRow[p]) * wk
							sg += int32(sRow[p+1]) * wk
							sbv += int32(sRow[p+2]) * wk
							sa += int32(sRow[p+3]) * wk
						}
					}
					dp := x * 4
					dRow[dp] = clampByte((sr + 2048) >> 12)
					dRow[dp+1] = clampByte((sg + 2048) >> 12)
					dRow[dp+2] = clampByte((sbv + 2048) >> 12)
					dRow[dp+3] = clampByte((sa + 2048) >> 12)
				}
			}
		})
		return dst
	}

	// Separable 2D Lanczos-3 (horizontal into pooled int16 buffer with 4 fractional bits, then vertical).
	yTaps := buildDynamicLanczos3Taps(sh, dstH)
	rowStride := dstW * 4
	tmpP, tmp := getInt16Buf(sh * rowStride)
	defer putInt16Buf(tmpP)

	parallelYUVRows(sh, 32, func(yStart, yEnd int) {
		for y := yStart; y < yEnd; y++ {
			sOff := src.PixOffset(sb.Min.X, sb.Min.Y+y)
			sRow := src.Pix[sOff : sOff+sw*4]
			dRow := tmp[y*rowStride : (y+1)*rowStride]
			_ = dRow[rowStride-1]
			for x := 0; x < dstW; x++ {
				t := xTaps[x]
				ws := t.weights
				n := len(ws)
				st := t.start
				var sr, sg, sbv, sa int32
				if st >= 0 && st+n-1 <= maxX {
					for k := 0; k < n; k++ {
						p := (st + k) * 4
						wk := ws[k]
						sr += int32(sRow[p]) * wk
						sg += int32(sRow[p+1]) * wk
						sbv += int32(sRow[p+2]) * wk
						sa += int32(sRow[p+3]) * wk
					}
				} else {
					for k := 0; k < n; k++ {
						ix := st + k
						if ix < 0 {
							ix = 0
						} else if ix > maxX {
							ix = maxX
						}
						p := ix * 4
						wk := ws[k]
						sr += int32(sRow[p]) * wk
						sg += int32(sRow[p+1]) * wk
						sbv += int32(sRow[p+2]) * wk
						sa += int32(sRow[p+3]) * wk
					}
				}
				dp := x * 4
				dRow[dp] = clampI16((sr+128)>>8, 0, 4080)
				dRow[dp+1] = clampI16((sg+128)>>8, 0, 4080)
				dRow[dp+2] = clampI16((sbv+128)>>8, 0, 4080)
				dRow[dp+3] = clampI16((sa+128)>>8, 0, 4080)
			}
		}
	})

	parallelYUVRows(dstH, 32, func(yStart, yEnd int) {
		for y := yStart; y < yEnd; y++ {
			t := yTaps[y]
			ws := t.weights
			n := len(ws)
			st := t.start
			dRow := dst.Pix[y*dst.Stride : y*dst.Stride+rowStride]
			_ = dRow[rowStride-1]
			for x := 0; x < rowStride; x++ {
				var sum int32
				for k := 0; k < n; k++ {
					iy := clampRowIdx(st+k, maxY)
					sum += int32(tmp[iy*rowStride+x]) * ws[k]
				}
				dRow[x] = clampByte((sum + 32768) >> 16)
			}
		}
	})
	return dst
}

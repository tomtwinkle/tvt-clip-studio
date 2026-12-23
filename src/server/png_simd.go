//go:build go1.28 && goexperiment.simd && amd64

package main

import (
	"simd/archsimd"
	"sync/atomic"
)

var (
	simdNotAlphaBytes = [32]uint8{
		255, 255, 255, 0, 255, 255, 255, 0, 255, 255, 255, 0, 255, 255, 255, 0,
		255, 255, 255, 0, 255, 255, 255, 0, 255, 255, 255, 0, 255, 255, 255, 0,
	}
	simdRGBPackIdx = [32]int8{
		0, 1, 2, 4, 5, 6, 8, 9, 10, 12, 13, 14, -1, -1, -1, -1,
		0, 1, 2, 4, 5, 6, 8, 9, 10, 12, 13, 14, -1, -1, -1, -1,
	}
)

func subFilterRGB24RowsSIMD(pix []byte, stride, w, yStart, yEnd, rowBytes int, raw []byte, nonOpaque *atomic.Bool) (handled bool, ok bool) {
	if !archsimd.X86.AVX2() || w < 16 {
		return false, false
	}
	vNotAlpha := archsimd.LoadUint8x32Array(&simdNotAlphaBytes)
	vAllFF := archsimd.BroadcastUint8x32(255)
	vPackIdx := archsimd.LoadInt8x32Array(&simdRGBPackIdx)
	srcRowLen := w * 4
	dstRowLen := w * 3

	for y := yStart; y < yEnd; y++ {
		if nonOpaque.Load() {
			return true, false
		}
		src := pix[y*stride : y*stride+srcRowLen]
		dOff := y * rowBytes
		raw[dOff] = 1 // PNG filter type 1 (Sub)
		dst := raw[dOff+1 : dOff+rowBytes]
		alphaMask := uint32(0xFF000000)

		// First 4 pixels (16 bytes) via scalar to avoid reading before src[0].
		var pr, pg, pb byte
		for x, di := 0, 0; x < 16; x, di = x+4, di+3 {
			alphaMask &= uint32(src[x+3]) << 24
			r, g, b := src[x], src[x+1], src[x+2]
			dst[di] = r - pr
			dst[di+1] = g - pg
			dst[di+2] = b - pb
			pr, pg, pb = r, g, b
		}

		// Vectorized loop: 8 RGBA pixels (32B) -> 8 Sub-filtered RGB24 pixels (24B) per step.
		// Overlapping 16-byte stores avoid stack temp buffers and copy calls.
		x, di := 16, 12
		for ; x+32 <= srcRowLen && di+28 <= dstRowLen; x, di = x+32, di+24 {
			cur := archsimd.LoadUint8x32(src[x:])
			if cur.Or(vNotAlpha).Equal(vAllFF).ToBits() != 0xFFFFFFFF {
				nonOpaque.Store(true)
				return true, false
			}
			prev := archsimd.LoadUint8x32(src[x-4:])
			packed := cur.Sub(prev).PermuteOrZeroGrouped(vPackIdx)
			packed.Lo().Store(dst[di:])
			packed.Hi().Store(dst[di+12:])
		}
		if x > 16 {
			pr, pg, pb = src[x-4], src[x-3], src[x-2]
		}
		for ; x < srcRowLen; x, di = x+4, di+3 {
			alphaMask &= uint32(src[x+3]) << 24
			r, g, b := src[x], src[x+1], src[x+2]
			dst[di] = r - pr
			dst[di+1] = g - pg
			dst[di+2] = b - pb
			pr, pg, pb = r, g, b
		}
		if alphaMask != 0xFF000000 {
			nonOpaque.Store(true)
			return true, false
		}
	}
	return true, true
}

func alphaOverBandRowSIMD(dRow, oRow []byte, w int) bool {
	if !archsimd.X86.AVX2() || w < 8 {
		return false
	}
	vAlphaByte := archsimd.BroadcastUint32x8(0xFF000000)
	vZero := archsimd.BroadcastUint32x8(0)
	x := 0
	for ; x+32 <= w*4; x += 32 {
		ov := archsimd.LoadUint8x32(oRow[x:]).AsUint32x8()
		if ov.And(vAlphaByte).Equal(vZero).ToBits() == 0xFF {
			continue
		}
		for p := x; p < x+32; p += 4 {
			a := int32(oRow[p+3])
			if a == 0 {
				continue
			}
			if a == 255 {
				dRow[p] = oRow[p]
				dRow[p+1] = oRow[p+1]
				dRow[p+2] = oRow[p+2]
				dRow[p+3] = 255
				continue
			}
			ia := 255 - a
			dRow[p] = uint8((int32(oRow[p])*a + int32(dRow[p])*ia + 127) / 255)
			dRow[p+1] = uint8((int32(oRow[p+1])*a + int32(dRow[p+1])*ia + 127) / 255)
			dRow[p+2] = uint8((int32(oRow[p+2])*a + int32(dRow[p+2])*ia + 127) / 255)
			dRow[p+3] = 255
		}
	}
	for ; x < w*4; x += 4 {
		a := int32(oRow[x+3])
		if a == 0 {
			continue
		}
		if a == 255 {
			dRow[x] = oRow[x]
			dRow[x+1] = oRow[x+1]
			dRow[x+2] = oRow[x+2]
			dRow[x+3] = 255
			continue
		}
		ia := 255 - a
		dRow[x] = uint8((int32(oRow[x])*a + int32(dRow[x])*ia + 127) / 255)
		dRow[x+1] = uint8((int32(oRow[x+1])*a + int32(dRow[x+1])*ia + 127) / 255)
		dRow[x+2] = uint8((int32(oRow[x+2])*a + int32(dRow[x+2])*ia + 127) / 255)
		dRow[x+3] = 255
	}
	return true
}

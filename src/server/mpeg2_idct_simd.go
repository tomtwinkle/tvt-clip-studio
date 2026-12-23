//go:build go1.28 && goexperiment.simd && amd64

package main

import "simd/archsimd"

func mpeg2IDCTColSIMD(blk *[64]int32) bool {
	if !archsimd.X86.AVX2() {
		return false
	}
	x0 := archsimd.LoadInt32x8(blk[0:8])
	x4 := archsimd.LoadInt32x8(blk[8:16])
	x3 := archsimd.LoadInt32x8(blk[16:24])
	x7 := archsimd.LoadInt32x8(blk[24:32])
	x1 := archsimd.LoadInt32x8(blk[32:40])
	x6 := archsimd.LoadInt32x8(blk[40:48])
	x2 := archsimd.LoadInt32x8(blk[48:56])
	x5 := archsimd.LoadInt32x8(blk[56:64])

	x0 = x0.ShiftAllLeft(8).Add(archsimd.BroadcastInt32x8(8192))
	x1 = x1.ShiftAllLeft(8)

	v4 := archsimd.BroadcastInt32x8(4)
	v181 := archsimd.BroadcastInt32x8(181)
	vW7 := archsimd.BroadcastInt32x8(idctW7)
	vW1m7 := archsimd.BroadcastInt32x8(idctW1 - idctW7)
	vW1p7 := archsimd.BroadcastInt32x8(idctW1 + idctW7)
	vW3 := archsimd.BroadcastInt32x8(idctW3)
	vW3m5 := archsimd.BroadcastInt32x8(idctW3 - idctW5)
	vW3p5 := archsimd.BroadcastInt32x8(idctW3 + idctW5)
	vW6 := archsimd.BroadcastInt32x8(idctW6)
	vW2p6 := archsimd.BroadcastInt32x8(idctW2 + idctW6)
	vW2m6 := archsimd.BroadcastInt32x8(idctW2 - idctW6)

	// Stage 1
	x8 := vW7.Mul(x4.Add(x5)).Add(v4)
	nx4 := x8.Add(vW1m7.Mul(x4)).ShiftAllRight(3)
	nx5 := x8.Sub(vW1p7.Mul(x5)).ShiftAllRight(3)
	x4, x5 = nx4, nx5
	x8 = vW3.Mul(x6.Add(x7)).Add(v4)
	nx6 := x8.Sub(vW3m5.Mul(x6)).ShiftAllRight(3)
	nx7 := x8.Sub(vW3p5.Mul(x7)).ShiftAllRight(3)
	x6, x7 = nx6, nx7

	// Stage 2
	x8 = x0.Add(x1)
	x0 = x0.Sub(x1)
	x1 = vW6.Mul(x3.Add(x2)).Add(v4)
	nx2 := x1.Sub(vW2p6.Mul(x2)).ShiftAllRight(3)
	nx3 := x1.Add(vW2m6.Mul(x3)).ShiftAllRight(3)
	x2, x3 = nx2, nx3
	x1 = x4.Add(x6)
	x4 = x4.Sub(x6)
	x6 = x5.Add(x7)
	x5 = x5.Sub(x7)

	// Stage 3
	x7 = x8.Add(x3)
	x8 = x8.Sub(x3)
	x3 = x0.Add(x2)
	x0 = x0.Sub(x2)
	v8 := archsimd.BroadcastInt32x8(8)
	nx2 = v181.Mul(x4.Add(x5).ShiftAllRight(4)).Add(v8).ShiftAllRight(4)
	nx4 = v181.Mul(x4.Sub(x5).ShiftAllRight(4)).Add(v8).ShiftAllRight(4)
	x2, x4 = nx2, nx4

	// Stage 4
	x7.Add(x1).ShiftAllRight(14).Store(blk[0:8])
	x3.Add(x2).ShiftAllRight(14).Store(blk[8:16])
	x0.Add(x4).ShiftAllRight(14).Store(blk[16:24])
	x8.Add(x6).ShiftAllRight(14).Store(blk[24:32])
	x8.Sub(x6).ShiftAllRight(14).Store(blk[32:40])
	x0.Sub(x4).ShiftAllRight(14).Store(blk[40:48])
	x3.Sub(x2).ShiftAllRight(14).Store(blk[48:56])
	x7.Sub(x1).ShiftAllRight(14).Store(blk[56:64])
	return true
}

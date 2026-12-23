//go:build !go1.28 || !goexperiment.simd || !amd64

package main

func yuvVertBT709Row6SIMD(
	yr0, yr1, yr2, yr3, yr4, yr5 []int16,
	ur0, ur1, ur2, ur3 []int16,
	vr0, vr1, vr2, vr3 []int16,
	yw [6]int32, cw [4]int32,
	dRow []byte, dstW int,
) bool {
	return false
}

func yuvVertBT709Row4SIMD(
	yr0, yr1, yr2, yr3 []int16,
	ur0, ur1, ur2, ur3 []int16,
	vr0, vr1, vr2, vr3 []int16,
	yw [4]int32, cw [4]int32,
	dRow []byte, dstW int,
) bool {
	return false
}

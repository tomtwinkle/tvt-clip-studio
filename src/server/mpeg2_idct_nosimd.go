//go:build !go1.28 || !goexperiment.simd || !amd64

package main

func mpeg2IDCTColSIMD(blk *[64]int32) bool {
	return false
}

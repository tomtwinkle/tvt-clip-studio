//go:build !go1.28 || !goexperiment.simd || !amd64

package main

import "sync/atomic"

func subFilterRGB24RowsSIMD(pix []byte, stride, w, yStart, yEnd, rowBytes int, raw []byte, nonOpaque *atomic.Bool) (handled bool, ok bool) {
	return false, false
}

func alphaOverBandRowSIMD(dRow, oRow []byte, w int) bool {
	return false
}

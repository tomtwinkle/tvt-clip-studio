package main

import (
	"runtime"
	"sync"
)

// Fixed-point BBC PH-2071 (Weston 3-field) coefficients matching FFmpeg bwdif.
var (
	bwdifCoefLF = [2]int{4309, 213}
	bwdifCoefHF = [3]int{5570, 3801, 1016}
	bwdifCoefSP = [2]int{5077, 981}
)

var yuv420pBufPool sync.Pool

// getPooledYUV420p returns a contiguous tightly-packed YUV420p buffer for w x h.
func getPooledYUV420p(w, h int) (*[]byte, []byte) {
	sz := w*h + 2*(w/2)*(h/2)
	if p := yuv420pBufPool.Get(); p != nil {
		bp := p.(*[]byte)
		if cap(*bp) >= sz {
			b := (*bp)[:sz]
			return bp, b
		}
	}
	b := make([]byte, sz)
	return &b, b
}

// putPooledYUV420p returns a YUV420p buffer up to 4 MiB back to the pool.
func putPooledYUV420p(bp *[]byte) {
	if bp != nil && cap(*bp) <= 4*1024*1024 {
		yuv420pBufPool.Put(bp)
	}
}

func bwdifAbs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func bwdifClampByte(v int) byte {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return byte(v)
}

func bwdifClampDiff(interpol, d, diff int) int {
	hi := d + diff
	lo := d - diff
	if interpol > hi {
		return hi
	}
	if interpol < lo {
		return lo
	}
	return interpol
}

func bwdifRowSlice(plane []byte, stride, y, w int) []byte {
	off := y * stride
	return plane[off : off+w]
}

func bwdifFilterPlaneRow(
	dst []byte,
	prev, cur, next, prev2, next2 []byte,
	stride, w, h, y int,
) {
	if h <= 1 {
		copy(dst[:w], bwdifRowSlice(cur, stride, 0, w))
		return
	}
	if y == 0 {
		copy(dst[:w], bwdifRowSlice(cur, stride, 1, w))
		return
	}
	if y == h-1 {
		copy(dst[:w], bwdifRowSlice(cur, stride, h-2, w))
		return
	}

	curM1 := bwdifRowSlice(cur, stride, y-1, w)
	curP1 := bwdifRowSlice(cur, stride, y+1, w)
	prevM1 := bwdifRowSlice(prev, stride, y-1, w)
	prevP1 := bwdifRowSlice(prev, stride, y+1, w)
	nextM1 := bwdifRowSlice(next, stride, y-1, w)
	nextP1 := bwdifRowSlice(next, stride, y+1, w)
	prev2Y := bwdifRowSlice(prev2, stride, y, w)
	next2Y := bwdifRowSlice(next2, stride, y, w)
	dstRow := dst[:w]

	// Edge rows y == 1 or y == h-2: linear vertical spatial interpolation + temporal clamp.
	if y == 1 || y == h-2 {
		for x := 0; x < w; x++ {
			c := int(curM1[x])
			e := int(curP1[x])
			p2 := int(prev2Y[x])
			n2 := int(next2Y[x])
			d := (p2 + n2) >> 1
			td0 := bwdifAbs(p2 - n2)
			td1 := (bwdifAbs(int(prevM1[x])-c) + bwdifAbs(int(prevP1[x])-e)) >> 1
			td2 := (bwdifAbs(int(nextM1[x])-c) + bwdifAbs(int(nextP1[x])-e)) >> 1
			diff := td0 >> 1
			if td1 > diff {
				diff = td1
			}
			if td2 > diff {
				diff = td2
			}
			if diff == 0 {
				dstRow[x] = byte(d)
				continue
			}
			interpol := (c + e) >> 1
			dstRow[x] = bwdifClampByte(bwdifClampDiff(interpol, d, diff))
		}
		return
	}

	prev2M2 := bwdifRowSlice(prev2, stride, y-2, w)
	prev2P2 := bwdifRowSlice(prev2, stride, y+2, w)
	next2M2 := bwdifRowSlice(next2, stride, y-2, w)
	next2P2 := bwdifRowSlice(next2, stride, y+2, w)

	// Near-edge rows y in {2, 3, h-4, h-3}: spatial coef_sp when y>=3 && y<h-3, else (c+e)>>1.
	if y < 4 || y >= h-4 {
		useSP := y >= 3 && y < h-3
		var curM3, curP3 []byte
		if useSP {
			curM3 = bwdifRowSlice(cur, stride, y-3, w)
			curP3 = bwdifRowSlice(cur, stride, y+3, w)
		}
		for x := 0; x < w; x++ {
			c := int(curM1[x])
			e := int(curP1[x])
			p2 := int(prev2Y[x])
			n2 := int(next2Y[x])
			d := (p2 + n2) >> 1
			td0 := bwdifAbs(p2 - n2)
			td1 := (bwdifAbs(int(prevM1[x])-c) + bwdifAbs(int(prevP1[x])-e)) >> 1
			td2 := (bwdifAbs(int(nextM1[x])-c) + bwdifAbs(int(nextP1[x])-e)) >> 1
			diff := td0 >> 1
			if td1 > diff {
				diff = td1
			}
			if td2 > diff {
				diff = td2
			}
			if diff == 0 {
				dstRow[x] = byte(d)
				continue
			}
			b := ((int(prev2M2[x]) + int(next2M2[x])) >> 1) - c
			f := ((int(prev2P2[x]) + int(next2P2[x])) >> 1) - e
			dc := d - c
			de := d - e
			minBF, maxBF := b, f
			if f < b {
				minBF, maxBF = f, b
			}
			maximum := de
			if dc > maximum {
				maximum = dc
			}
			if minBF > maximum {
				maximum = minBF
			}
			minimum := de
			if dc < minimum {
				minimum = dc
			}
			if maxBF < minimum {
				minimum = maxBF
			}
			if minimum > diff {
				diff = minimum
			}
			if -maximum > diff {
				diff = -maximum
			}
			var interpol int
			if useSP {
				interpol = (bwdifCoefSP[0]*(c+e) - bwdifCoefSP[1]*(int(curM3[x])+int(curP3[x])) + (1 << 12)) >> 13
			} else {
				interpol = (c + e) >> 1
			}
			dstRow[x] = bwdifClampByte(bwdifClampDiff(interpol, d, diff))
		}
		return
	}

	// Interior rows (4 <= y < h-4): full Weston 3-field spatial-temporal filter.
	curM3 := bwdifRowSlice(cur, stride, y-3, w)
	curP3 := bwdifRowSlice(cur, stride, y+3, w)
	prev2M4 := bwdifRowSlice(prev2, stride, y-4, w)
	prev2P4 := bwdifRowSlice(prev2, stride, y+4, w)
	next2M4 := bwdifRowSlice(next2, stride, y-4, w)
	next2P4 := bwdifRowSlice(next2, stride, y+4, w)

	lf0, lf1 := bwdifCoefLF[0], bwdifCoefLF[1]
	hf0, hf1, hf2 := bwdifCoefHF[0], bwdifCoefHF[1], bwdifCoefHF[2]
	sp0, sp1 := bwdifCoefSP[0], bwdifCoefSP[1]

	for x := 0; x < w; x++ {
		c := int(curM1[x])
		e := int(curP1[x])
		p2 := int(prev2Y[x])
		n2 := int(next2Y[x])
		d := (p2 + n2) >> 1
		td0 := bwdifAbs(p2 - n2)
		td1 := (bwdifAbs(int(prevM1[x])-c) + bwdifAbs(int(prevP1[x])-e)) >> 1
		td2 := (bwdifAbs(int(nextM1[x])-c) + bwdifAbs(int(nextP1[x])-e)) >> 1
		diff := td0 >> 1
		if td1 > diff {
			diff = td1
		}
		if td2 > diff {
			diff = td2
		}
		if diff == 0 {
			dstRow[x] = byte(d)
			continue
		}
		p2m2 := int(prev2M2[x])
		n2m2 := int(next2M2[x])
		p2p2 := int(prev2P2[x])
		n2p2 := int(next2P2[x])
		b := ((p2m2 + n2m2) >> 1) - c
		f := ((p2p2 + n2p2) >> 1) - e
		dc := d - c
		de := d - e
		minBF, maxBF := b, f
		if f < b {
			minBF, maxBF = f, b
		}
		maximum := de
		if dc > maximum {
			maximum = dc
		}
		if minBF > maximum {
			maximum = minBF
		}
		minimum := de
		if dc < minimum {
			minimum = dc
		}
		if maxBF < minimum {
			minimum = maxBF
		}
		if minimum > diff {
			diff = minimum
		}
		if -maximum > diff {
			diff = -maximum
		}
		a := int(curM3[x])
		g := int(curP3[x])
		var interpol int
		if bwdifAbs(c-e) > td0 {
			hf := (hf0*(p2+n2) -
				hf1*(p2m2+n2m2+p2p2+n2p2) +
				hf2*(int(prev2M4[x])+int(next2M4[x])+int(prev2P4[x])+int(next2P4[x]))) >> 2
			interpol = (hf + lf0*(c+e) - lf1*(a+g) + (1 << 12)) >> 13
		} else {
			interpol = (sp0*(c+e) - sp1*(a+g) + (1 << 12)) >> 13
		}
		dstRow[x] = bwdifClampByte(bwdifClampDiff(interpol, d, diff))
	}
}

func bwdifFilterPlaneBand(
	dst []byte,
	prev, cur, next, prev2, next2 []byte,
	stride, w, h, y0, y1 int,
	keepParity int,
) {
	for y := y0; y < y1; y++ {
		dRow := dst[y*w : (y+1)*w]
		if (y & 1) == keepParity {
			copy(dRow, cur[y*stride:y*stride+w])
			continue
		}
		bwdifFilterPlaneRow(dRow, prev, cur, next, prev2, next2, stride, w, h, y)
	}
}

// bwdifDeinterlaceYUV420pInto executes bwdif=mode=send_frame:parity=auto:deint=all
// in parallel across Y, U, and V planes, writing tightly-packed dispW x dispH YUV420p into dst.
func bwdifDeinterlaceYUV420pInto(dst []byte, prev, curr, next *mpeg2YUVFrame) {
	dw, dh := curr.dispW, curr.dispH
	dcw, dch := dw/2, dh/2
	ySz := dw * dh
	cSz := dcw * dch
	if prev == nil || prev.w != curr.w || prev.h != curr.h {
		prev = curr
	}
	if next == nil || next.w != curr.w || next.h != curr.h {
		next = curr
	}
	// mode=send_frame:parity=auto: keep even rows for TFF, odd rows for BFF.
	keepParity := 1
	if curr.tff {
		keepParity = 0
	}
	prev2, next2 := prev, curr

	dstY := dst[:ySz]
	dstU := dst[ySz : ySz+cSz]
	dstV := dst[ySz+cSz : ySz+2*cSz]

	workers := min(12, runtime.GOMAXPROCS(0))
	if workers <= 1 || dh < 64 {
		bwdifFilterPlaneBand(dstY, prev.y, curr.y, next.y, prev2.y, next2.y, curr.w, dw, dh, 0, dh, keepParity)
		bwdifFilterPlaneBand(dstU, prev.u, curr.u, next.u, prev2.u, next2.u, curr.cw, dcw, dch, 0, dch, keepParity)
		bwdifFilterPlaneBand(dstV, prev.v, curr.v, next.v, prev2.v, next2.v, curr.cw, dcw, dch, 0, dch, keepParity)
		return
	}

	var wg sync.WaitGroup
	// Y plane split across workers (1..workers) on even-aligned row boundaries.
	yChunk := ((dh + workers - 1) / workers)
	if yChunk < 8 {
		yChunk = 8
	}
	for wi := 0; wi < workers; wi++ {
		y0 := wi * yChunk
		if y0 >= dh {
			break
		}
		y1 := min(dh, y0+yChunk)
		wg.Add(1)
		go func(a, b int) {
			defer wg.Done()
			bwdifFilterPlaneBand(dstY, prev.y, curr.y, next.y, prev2.y, next2.y, curr.w, dw, dh, a, b, keepParity)
		}(y0, y1)
	}
	// U and V planes run in parallel alongside Y.
	wg.Add(2)
	go func() {
		defer wg.Done()
		bwdifFilterPlaneBand(dstU, prev.u, curr.u, next.u, prev2.u, next2.u, curr.cw, dcw, dch, 0, dch, keepParity)
	}()
	go func() {
		defer wg.Done()
		bwdifFilterPlaneBand(dstV, prev.v, curr.v, next.v, prev2.v, next2.v, curr.cw, dcw, dch, 0, dch, keepParity)
	}()
	wg.Wait()
}

// packMPEG2FrameToYUV420pInto copies dispW x dispH YUV420p planes out of a coded-height
// MPEG-2 frame buffer (e.g. cropping 1440x1088 -> 1440x1080) without deinterlacing.
func packMPEG2FrameToYUV420pInto(dst []byte, curr *mpeg2YUVFrame) {
	dw, dh := curr.dispW, curr.dispH
	dcw, dch := dw/2, dh/2
	ySz := dw * dh
	cSz := dcw * dch
	dstY := dst[:ySz]
	dstU := dst[ySz : ySz+cSz]
	dstV := dst[ySz+cSz : ySz+2*cSz]
	if curr.w == dw && curr.cw == dcw {
		copy(dstY, curr.y[:ySz])
		copy(dstU, curr.u[:cSz])
		copy(dstV, curr.v[:cSz])
		return
	}
	for y := 0; y < dh; y++ {
		copy(dstY[y*dw:(y+1)*dw], curr.y[y*curr.w:y*curr.w+dw])
	}
	for y := 0; y < dch; y++ {
		copy(dstU[y*dcw:(y+1)*dcw], curr.u[y*curr.cw:y*curr.cw+dcw])
		copy(dstV[y*dcw:(y+1)*dcw], curr.v[y*curr.cw:y*curr.cw+dcw])
	}
}

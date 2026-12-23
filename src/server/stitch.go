package main

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ScrollCandidate describes a detected camera pan/scroll cut in the loaded media.
type ScrollCandidate struct {
	ID             int     `json:"id"`
	Start          float64 `json:"start"`
	End            float64 `json:"end"`
	Duration       float64 `json:"duration"`
	Direction      string  `json:"direction"`
	DirectionLabel string  `json:"directionLabel"`
	DX             int     `json:"dx"`
	DY             int     `json:"dy"`
	EstWidth       int     `json:"estWidth"`
	EstHeight      int     `json:"estHeight"`
	KeyframeCount  int     `json:"keyframeCount"`
	Confidence     float64 `json:"confidence"`
	Straightness   float64 `json:"straightness"`
}

// grayFrame holds a single grayscale frame decoded from FFmpeg PGM output.
type grayFrame struct {
	W    int
	H    int
	Data []uint8
}

// rgbFrame holds a single RGB24 frame decoded from FFmpeg PPM output.
type rgbFrame struct {
	W    int
	H    int
	Data []uint8 // RGBRGB... length = W*H*3
}

func nextPow2(n int) int {
	p := 1
	for p < n {
		p <<= 1
	}
	return p
}

type fftPlan struct {
	n         int
	swapPairs [][2]int
	r4Fwd     [][][3]complex128 // stages size = 16, 64, ...
	r4Inv     [][][3]complex128
	hasOddR2  bool
	lastR2Fwd []complex128
	lastR2Inv []complex128
}

var (
	fftPlanCache      sync.Map // map[int]*fftPlan
	fftComplexBufPool sync.Pool
)

const maxPooledFFTComplexCap = 2 * 1024 * 1024

func getFFTPlan(n int) *fftPlan {
	if v, ok := fftPlanCache.Load(n); ok {
		return v.(*fftPlan)
	}
	var swapPairs [][2]int
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			swapPairs = append(swapPairs, [2]int{i, j})
		}
	}
	var r4Fwd, r4Inv [][][3]complex128
	size := 4
	for size <= n {
		if size > 4 {
			q := size >> 2
			tf := make([][3]complex128, q)
			ti := make([][3]complex128, q)
			invSize := 2.0 * math.Pi / float64(size)
			for k := 0; k < q; k++ {
				ang := invSize * float64(k)
				s1, c1 := math.Sincos(ang)
				s2, c2 := math.Sincos(2.0 * ang)
				s3, c3 := math.Sincos(3.0 * ang)
				tf[k] = [3]complex128{complex(c1, -s1), complex(c2, -s2), complex(c3, -s3)}
				ti[k] = [3]complex128{complex(c1, s1), complex(c2, s2), complex(c3, s3)}
			}
			r4Fwd = append(r4Fwd, tf)
			r4Inv = append(r4Inv, ti)
		}
		if size == n {
			break
		}
		if size*4 <= n {
			size *= 4
		} else {
			break
		}
	}
	var hasOddR2 bool
	var lastR2Fwd, lastR2Inv []complex128
	if n > 2 && size < n {
		hasOddR2 = true
		half := n >> 1
		lastR2Fwd = make([]complex128, half)
		lastR2Inv = make([]complex128, half)
		invN := 2.0 * math.Pi / float64(n)
		for k := 0; k < half; k++ {
			ang := invN * float64(k)
			s, c := math.Sincos(ang)
			lastR2Fwd[k] = complex(c, -s)
			lastR2Inv[k] = complex(c, s)
		}
	}
	pl := &fftPlan{
		n:         n,
		swapPairs: swapPairs,
		r4Fwd:     r4Fwd,
		r4Inv:     r4Inv,
		hasOddR2:  hasOddR2,
		lastR2Fwd: lastR2Fwd,
		lastR2Inv: lastR2Inv,
	}
	actual, _ := fftPlanCache.LoadOrStore(n, pl)
	return actual.(*fftPlan)
}

// fft1D computes an in-place radix-4 Cooley-Tukey FFT (with optional final radix-2 stage
// for odd powers of two) using cached bit-reversal pairs and twiddle tables.
func fft1D(buf []complex128, invert bool) {
	n := len(buf)
	if n <= 1 {
		return
	}
	pl := getFFTPlan(n)
	if n&(n-1) == 0 && len(buf) >= n {
		mask := uint(n - 1)
		for _, p := range pl.swapPairs {
			i, j := uint(p[0])&mask, uint(p[1])&mask
			buf[i], buf[j] = buf[j], buf[i]
		}
	} else {
		for _, p := range pl.swapPairs {
			buf[p[0]], buf[p[1]] = buf[p[1]], buf[p[0]]
		}
	}
	if n == 2 {
		u, v := buf[0], buf[1]
		buf[0] = u + v
		buf[1] = u - v
		if invert {
			buf[0] = complex(real(buf[0])*0.5, imag(buf[0])*0.5)
			buf[1] = complex(real(buf[1])*0.5, imag(buf[1])*0.5)
		}
		return
	}

	_ = buf[n-1]
	if !invert {
		// Stage size == 4 (no twiddle multiplies)
		for i := 0; i < n; i += 4 {
			a0, a1, a2, a3 := buf[i], buf[i+1], buf[i+2], buf[i+3]
			p0, p1 := a0+a1, a0-a1
			p2, p3 := a2+a3, a2-a3
			p3r := complex(imag(p3), -real(p3))
			buf[i] = p0 + p2
			buf[i+1] = p1 + p3r
			buf[i+2] = p0 - p2
			buf[i+3] = p1 - p3r
		}
		for stage, size := 0, 16; stage < len(pl.r4Fwd); stage, size = stage+1, size<<2 {
			q := size >> 2
			q2 := q << 1
			q3 := q2 + q
			tw := pl.r4Fwd[stage]
			for start := 0; start < n; start += size {
				base := buf[start : start+size]
				b0 := base[0:q:q]
				b1 := base[q:q2:q2]
				b2 := base[q2:q3:q3]
				b3 := base[q3:size:size]
				_ = b0[q-1]
				_ = b1[q-1]
				_ = b2[q-1]
				_ = b3[q-1]
				for k, w := range tw {
					a0 := b0[k]
					t1 := b1[k] * w[1]
					t2 := b2[k] * w[0]
					t3 := b3[k] * w[2]
					p0, p1 := a0+t1, a0-t1
					p2, p3 := t2+t3, t2-t3
					p3r := complex(imag(p3), -real(p3))
					b0[k] = p0 + p2
					b1[k] = p1 + p3r
					b2[k] = p0 - p2
					b3[k] = p1 - p3r
				}
			}
		}
		if pl.hasOddR2 {
			half := n >> 1
			tw := pl.lastR2Fwd
			_ = tw[half-1]
			for k := 0; k < half; k++ {
				u := buf[k]
				v := buf[k+half] * tw[k]
				buf[k] = u + v
				buf[k+half] = u - v
			}
		}
	} else {
		for i := 0; i < n; i += 4 {
			a0, a1, a2, a3 := buf[i], buf[i+1], buf[i+2], buf[i+3]
			p0, p1 := a0+a1, a0-a1
			p2, p3 := a2+a3, a2-a3
			p3r := complex(-imag(p3), real(p3))
			buf[i] = p0 + p2
			buf[i+1] = p1 + p3r
			buf[i+2] = p0 - p2
			buf[i+3] = p1 - p3r
		}
		for stage, size := 0, 16; stage < len(pl.r4Inv); stage, size = stage+1, size<<2 {
			q := size >> 2
			q2 := q << 1
			q3 := q2 + q
			tw := pl.r4Inv[stage]
			for start := 0; start < n; start += size {
				base := buf[start : start+size]
				b0 := base[0:q:q]
				b1 := base[q:q2:q2]
				b2 := base[q2:q3:q3]
				b3 := base[q3:size:size]
				_ = b0[q-1]
				_ = b1[q-1]
				_ = b2[q-1]
				_ = b3[q-1]
				for k, w := range tw {
					a0 := b0[k]
					t1 := b1[k] * w[1]
					t2 := b2[k] * w[0]
					t3 := b3[k] * w[2]
					p0, p1 := a0+t1, a0-t1
					p2, p3 := t2+t3, t2-t3
					p3r := complex(-imag(p3), real(p3))
					b0[k] = p0 + p2
					b1[k] = p1 + p3r
					b2[k] = p0 - p2
					b3[k] = p1 - p3r
				}
			}
		}
		if pl.hasOddR2 {
			half := n >> 1
			tw := pl.lastR2Inv
			_ = tw[half-1]
			for k := 0; k < half; k++ {
				u := buf[k]
				v := buf[k+half] * tw[k]
				buf[k] = u + v
				buf[k+half] = u - v
			}
		}
		invN := 1.0 / float64(n)
		for i := range buf {
			v := buf[i]
			buf[i] = complex(real(v)*invN, imag(v)*invN)
		}
	}
}

// fft2D computes an in-place 2D FFT on row-major data of shape w x h using 2 fused
// row-FFT + 8x8 tiled-transpose passes with a padded transposed stride to avoid L1D aliasing.
func fft2D(data []complex128, w, h int, invert bool, _ []complex128) {
	if w <= 0 || h <= 0 {
		return
	}
	const tile = 8
	transStride := h + 4
	transNeed := w * transStride

	var transPtr *[]complex128
	var trans []complex128
	if p := fftComplexBufPool.Get(); p != nil {
		transPtr = p.(*[]complex128)
		if cap(*transPtr) >= transNeed {
			trans = (*transPtr)[:transNeed]
		}
	}
	if trans == nil {
		b := make([]complex128, transNeed)
		trans = b
		if cap(b) <= maxPooledFFTComplexCap {
			transPtr = &b
		}
	}
	defer func() {
		if transPtr != nil && cap(*transPtr) <= maxPooledFFTComplexCap {
			fftComplexBufPool.Put(transPtr)
		}
	}()

	usePar := w*h >= 65536 && runtime.GOMAXPROCS(0) > 1
	numTileY := (h + tile - 1) / tile
	pass1 := func(tyStart, tyEnd int) {
		for ty := tyStart; ty < tyEnd; ty++ {
			y0 := ty * tile
			y1 := min(h, y0+tile)
			for y := y0; y < y1; y++ {
				rowOff := y * w
				fft1D(data[rowOff:rowOff+w], invert)
			}
			for tx := 0; tx < w; tx += tile {
				x1 := min(w, tx+tile)
				for y := y0; y < y1; y++ {
					sRow := data[y*w : y*w+w]
					for x := tx; x < x1; x++ {
						trans[x*transStride+y] = sRow[x]
					}
				}
			}
		}
	}
	if usePar {
		parallelRows(numTileY, 1, pass1)
	} else {
		pass1(0, numTileY)
	}

	numTileX := (w + tile - 1) / tile
	pass2 := func(txStart, txEnd int) {
		for tx := txStart; tx < txEnd; tx++ {
			x0 := tx * tile
			x1 := min(w, x0+tile)
			for x := x0; x < x1; x++ {
				rowOff := x * transStride
				fft1D(trans[rowOff:rowOff+h], invert)
			}
			for ty := 0; ty < h; ty += tile {
				y1 := min(h, ty+tile)
				for x := x0; x < x1; x++ {
					sRow := trans[x*transStride : x*transStride+h]
					for y := ty; y < y1; y++ {
						data[y*w+x] = sRow[y]
					}
				}
			}
		}
	}
	if usePar {
		parallelRows(numTileX, 1, pass2)
	} else {
		pass2(0, numTileX)
	}
}

// cornerLogoFactor returns a spatial weight multiplier in [0.12, 1.0] (detect) or [0.001, 1.0] (blend)
// that attenuates the four corner regions where broadcast station watermarks typically sit.
func cornerLogoFactor(x, y, w, h int, minCornerW float64) float64 {
	lx := int(math.Round(float64(w) * 0.18))
	ly := int(math.Round(float64(h) * 0.13))
	if lx < 8 || ly < 6 {
		return 1.0
	}
	// Distance inside the corner box from its inner boundary (<= 0 means outside box).
	distX := 0
	if x < lx {
		distX = lx - x
	} else if x >= w-lx {
		distX = x - (w - lx) + 1
	}
	distY := 0
	if y < ly {
		distY = ly - y
	} else if y >= h-ly {
		distY = y - (h - ly) + 1
	}
	if distX <= 0 || distY <= 0 {
		return 1.0
	}
	ramp := min(distX, distY)
	rampMax := max(4, min(lx, ly)/3)
	if ramp >= rampMax {
		return minCornerW
	}
	t := float64(ramp) / float64(rampMax)
	return 1.0 - t*(1.0-minCornerW)
}

func buildFFTWindowWeights(w, h int, suppressLogos bool) []float64 {
	weights := make([]float64, w*h)
	hannX := make([]float64, w)
	for x := 0; x < w; x++ {
		if w > 1 {
			hannX[x] = 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(x)/float64(w-1)))
		} else {
			hannX[x] = 1.0
		}
	}
	for y := 0; y < h; y++ {
		hy := 1.0
		if h > 1 {
			hy = 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(y)/float64(h-1)))
		}
		row := y * w
		for x := 0; x < w; x++ {
			wt := hannX[x] * hy
			if suppressLogos {
				wt *= cornerLogoFactor(x, y, w, h, 0.12)
			}
			weights[row+x] = wt
		}
	}
	return weights
}

func prepareFFTWindowedGrayInto(frame grayFrame, fftW, fftH int, weights []float64, dst, colScratch []complex128) {
	w, h := frame.W, frame.H
	clear(dst)
	var sum int64
	for _, px := range frame.Data {
		sum += int64(px)
	}
	mean := float64(sum) / float64(max(1, w*h))
	for y := 0; y < h; y++ {
		srcOff := y * w
		dstOff := y * fftW
		for x := 0; x < w; x++ {
			val := (float64(frame.Data[srcOff+x]) - mean) * weights[srcOff+x]
			dst[dstOff+x] = complex(val, 0)
		}
	}
	fft2D(dst, fftW, fftH, false, colScratch)
}

func prepareFFTWindowedGray(frame grayFrame, fftW, fftH int, suppressLogos bool, colScratch []complex128) []complex128 {
	weights := buildFFTWindowWeights(frame.W, frame.H, suppressLogos)
	buf := make([]complex128, fftW*fftH)
	prepareFFTWindowedGrayInto(frame, fftW, fftH, weights, buf, colScratch)
	return buf
}

func interiorPixelMAD(a, b grayFrame) float64 {
	w, h := a.W, a.H
	if w != b.W || h != b.H || len(a.Data) == 0 {
		return 255.0
	}
	x0 := max(2, w*6/100)
	x1 := w - x0
	y0 := max(2, h*6/100)
	y1 := h - y0
	lx := w * 18 / 100
	ly := h * 13 / 100
	var diffSum int64
	var cnt int64
	for y := y0; y < y1; y++ {
		row := y * w
		inCornerY := y < ly || y >= h-ly
		for x := x0; x < x1; x++ {
			if inCornerY && (x < lx || x >= w-lx) {
				continue
			}
			d := int(a.Data[row+x]) - int(b.Data[row+x])
			if d < 0 {
				d = -d
			}
			diffSum += int64(d)
			cnt++
		}
	}
	if cnt == 0 {
		return 0
	}
	return float64(diffSum) / float64(cnt)
}

type shiftEval struct {
	mad          float64
	quadMAD      [4]float64
	quadCount    [4]int
	quadTextured [4]bool
	overlapFrac  float64
}

// evaluateShiftMAD measures interior overlap L1 error when shifting curr by (-dx, -dy) onto prev,
// i.e. comparing prev[x, y] with curr[x + dx, y + dy].
func evaluateShiftMAD(prev, curr grayFrame, dx, dy int, suppressLogos bool) shiftEval {
	w, h := prev.W, prev.H
	res := shiftEval{mad: 255.0}
	mrgX := max(2, w*5/100)
	mrgY := max(2, h*5/100)

	xStart := max(mrgX, mrgX-dx)
	xEnd := min(w-mrgX, w-mrgX-dx)
	yStart := max(mrgY, mrgY-dy)
	yEnd := min(h-mrgY, h-mrgY-dy)
	if xEnd-xStart < w*35/100 || yEnd-yStart < h*35/100 {
		return res
	}
	res.overlapFrac = float64((xEnd-xStart)*(yEnd-yStart)) / float64(w*h)

	lx := w * 18 / 100
	ly := h * 13 / 100
	midX := (xStart + xEnd) / 2
	midY := (yStart + yEnd) / 2

	var totalDiff int64
	var totalCnt int64
	var qDiff [4]int64
	var qGrad [4]int64

	pData := prev.Data
	cData := curr.Data
	for y := yStart; y < yEnd; y++ {
		cy := y + dy
		rx0, rx1 := xStart, xEnd
		if suppressLogos {
			if y < ly || y >= h-ly {
				if lx > rx0 {
					rx0 = lx
				}
				if w-lx < rx1 {
					rx1 = w - lx
				}
			}
			if cy < ly || cy >= h-ly {
				lo := lx - dx
				hi := w - lx - dx
				if lo > rx0 {
					rx0 = lo
				}
				if hi < rx1 {
					rx1 = hi
				}
			}
			if rx0 >= rx1 {
				continue
			}
		}
		pRow := y * w
		cRow := cy * w
		qTop := 0
		if y >= midY {
			qTop = 2
		}

		// Left quadrant half [rx0, leftEnd)
		leftEnd := min(rx1, midX)
		if rx0 < leftEnd {
			qi := qTop
			var qd, qg int64
			qc := leftEnd - rx0
			gradEnd := min(leftEnd, xEnd-1)
			for x := rx0; x < gradEnd; x++ {
				pv := int(pData[pRow+x])
				cv := int(cData[cRow+x+dx])
				d := pv - cv
				if d < 0 {
					d = -d
				}
				qd += int64(d)
				gx := int(pData[pRow+x+1]) - pv
				if gx < 0 {
					gx = -gx
				}
				qg += int64(gx)
			}
			if gradEnd < leftEnd {
				x := gradEnd
				pv := int(pData[pRow+x])
				cv := int(cData[cRow+x+dx])
				d := pv - cv
				if d < 0 {
					d = -d
				}
				qd += int64(d)
			}
			totalDiff += qd
			totalCnt += int64(qc)
			qDiff[qi] += qd
			qGrad[qi] += qg
			res.quadCount[qi] += qc
		}

		// Right quadrant half [rightStart, rx1)
		rightStart := max(rx0, midX)
		if rightStart < rx1 {
			qi := qTop + 1
			var qd, qg int64
			qc := rx1 - rightStart
			gradEnd := min(rx1, xEnd-1)
			for x := rightStart; x < gradEnd; x++ {
				pv := int(pData[pRow+x])
				cv := int(cData[cRow+x+dx])
				d := pv - cv
				if d < 0 {
					d = -d
				}
				qd += int64(d)
				gx := int(pData[pRow+x+1]) - pv
				if gx < 0 {
					gx = -gx
				}
				qg += int64(gx)
			}
			if gradEnd < rx1 {
				x := gradEnd
				pv := int(pData[pRow+x])
				cv := int(cData[cRow+x+dx])
				d := pv - cv
				if d < 0 {
					d = -d
				}
				qd += int64(d)
			}
			totalDiff += qd
			totalCnt += int64(qc)
			qDiff[qi] += qd
			qGrad[qi] += qg
			res.quadCount[qi] += qc
		}
	}
	if totalCnt == 0 {
		return res
	}
	res.mad = float64(totalDiff) / float64(totalCnt)
	for q := 0; q < 4; q++ {
		if res.quadCount[q] > 0 {
			res.quadMAD[q] = float64(qDiff[q]) / float64(res.quadCount[q])
			res.quadTextured[q] = (float64(qGrad[q]) / float64(res.quadCount[q])) >= 1.6
		} else {
			res.quadMAD[q] = 255.0
		}
	}
	return res
}

// evaluateShiftMADMasked evaluates shift error while excluding static overlay pixels
// (ovlMask[y*w+x] != 0) symmetrically in both prev and shifted curr coordinates.
// Quadrants are partitioned over the bounding box of active valid pixels.
func evaluateShiftMADMasked(prev, curr grayFrame, dx, dy int, suppressLogos bool, ovlMask []uint8) shiftEval {
	if len(ovlMask) != prev.W*prev.H {
		return evaluateShiftMAD(prev, curr, dx, dy, suppressLogos)
	}
	w, h := prev.W, prev.H
	res := shiftEval{mad: 255.0}
	mrgX := max(2, w*5/100)
	mrgY := max(2, h*5/100)

	xStart := max(mrgX, mrgX-dx)
	xEnd := min(w-mrgX, w-mrgX-dx)
	yStart := max(mrgY, mrgY-dy)
	yEnd := min(h-mrgY, h-mrgY-dy)
	if xEnd-xStart < w*35/100 || yEnd-yStart < h*35/100 {
		return res
	}

	lx := w * 18 / 100
	ly := h * 13 / 100
	pData := prev.Data
	cData := curr.Data

	rowRange := func(y int) (int, int) {
		rx0, rx1 := xStart, xEnd
		if suppressLogos {
			cy := y + dy
			if y < ly || y >= h-ly {
				if lx > rx0 {
					rx0 = lx
				}
				if w-lx < rx1 {
					rx1 = w - lx
				}
			}
			if cy < ly || cy >= h-ly {
				lo := lx - dx
				hi := w - lx - dx
				if lo > rx0 {
					rx0 = lo
				}
				if hi < rx1 {
					rx1 = hi
				}
			}
		}
		return rx0, rx1
	}

	// Pass 1: locate bounding box of valid active pixels and check coverage.
	vx0, vy0 := xEnd, yEnd
	vx1, vy1 := xStart, yStart
	var validCnt int64
	for y := yStart; y < yEnd; y++ {
		rx0, rx1 := rowRange(y)
		if rx0 >= rx1 {
			continue
		}
		pRow := y * w
		cRow := (y + dy) * w
		for x := rx0; x < rx1; x++ {
			if ovlMask[pRow+x] != 0 || ovlMask[cRow+x+dx] != 0 {
				continue
			}
			validCnt++
			if x < vx0 {
				vx0 = x
			}
			if x+1 > vx1 {
				vx1 = x + 1
			}
			if y < vy0 {
				vy0 = y
			}
			if y+1 > vy1 {
				vy1 = y + 1
			}
		}
	}
	overlapArea := int64(xEnd-xStart) * int64(yEnd-yStart)
	if validCnt == 0 || validCnt*100 < overlapArea*40 {
		return res
	}
	res.overlapFrac = float64(validCnt) / float64(w*h)

	midX := (vx0 + vx1) / 2
	midY := (vy0 + vy1) / 2
	var totalDiff int64
	var qDiff [4]int64
	var qGrad [4]int64

	// Pass 2: accumulate MAD and horizontal texture across the active bounding-box quadrants.
	for y := vy0; y < vy1; y++ {
		rx0, rx1 := rowRange(y)
		if rx0 < vx0 {
			rx0 = vx0
		}
		if rx1 > vx1 {
			rx1 = vx1
		}
		if rx0 >= rx1 {
			continue
		}
		pRow := y * w
		cRow := (y + dy) * w
		qTop := 0
		if y >= midY {
			qTop = 2
		}
		for x := rx0; x < rx1; x++ {
			if ovlMask[pRow+x] != 0 || ovlMask[cRow+x+dx] != 0 {
				continue
			}
			pv := int(pData[pRow+x])
			cv := int(cData[cRow+x+dx])
			d := pv - cv
			if d < 0 {
				d = -d
			}
			qi := qTop
			if x >= midX {
				qi++
			}
			totalDiff += int64(d)
			qDiff[qi] += int64(d)
			res.quadCount[qi]++
			if x+1 < xEnd {
				gx := int(pData[pRow+x+1]) - pv
				if gx < 0 {
					gx = -gx
				}
				qGrad[qi] += int64(gx)
			}
		}
	}
	res.mad = float64(totalDiff) / float64(validCnt)
	for q := 0; q < 4; q++ {
		if res.quadCount[q] > 0 {
			res.quadMAD[q] = float64(qDiff[q]) / float64(res.quadCount[q])
			res.quadTextured[q] = (float64(qGrad[q]) / float64(res.quadCount[q])) >= 1.6
		} else {
			res.quadMAD[q] = 255.0
		}
	}
	return res
}

// buildPairStaticOverlayMask detects stationary high-contrast overlay blocks (such as
// framed banners, telops, or hardcoded captions) that stay fixed at zero shift while
// disagreeing sharply under a candidate global camera shift (dx, dy).
// Returns mask where 1 marks excluded static overlay pixels and 0 marks active scene pixels.
func buildPairStaticOverlayMask(prev, curr grayFrame, dx, dy int) ([]uint8, float64) {
	w, h := prev.W, prev.H
	mrgX := max(2, w*5/100)
	mrgY := max(2, h*5/100)
	x0 := max(mrgX, mrgX-dx)
	x1 := min(w-mrgX, w-mrgX-dx)
	y0 := max(mrgY, mrgY-dy)
	y1 := min(h-mrgY, h-mrgY-dy)
	if x1-x0 < w*35/100 || y1-y0 < h*35/100 {
		return nil, 1.0
	}

	pData := prev.Data
	cData := curr.Data
	flags := make([]uint8, w*h) // bit 1: shifted diff >= 8, bit 2: shifted diff <= 5
	for y := y0; y < y1; y++ {
		pRow := y * w
		cRow := (y + dy) * w
		for x := x0; x < x1; x++ {
			pIdx := pRow + x
			cIdx := cRow + x + dx
			ov := int(pData[pIdx]) - int(cData[cIdx])
			if ov < 0 {
				ov = -ov
			}
			if ov >= 8 {
				flags[pIdx] |= 1
				flags[cIdx] |= 1
			} else if ov <= 5 {
				flags[pIdx] |= 2
				flags[cIdx] |= 2
			}
		}
	}

	bh := max(8, h/18)
	bw := max(16, w/16)
	ny := (h + bh - 1) / bh
	nx := (w + bw - 1) / bw
	sb := make([]bool, ny*nx)
	blkMove := make([]int, ny*nx)
	blkArea := make([]int, ny*nx)

	for by := 0; by < ny; by++ {
		ya := by * bh
		yb := min(h, ya+bh)
		for bx := 0; bx < nx; bx++ {
			xa := bx * bw
			xb := min(w, xa+bw)
			var ns, nm int
			for y := ya; y < yb; y++ {
				row := y * w
				for x := xa; x < xb; x++ {
					idx := row + x
					fl := flags[idx]
					if fl == 0 {
						continue
					}
					d0 := int(pData[idx]) - int(cData[idx])
					if d0 < 0 {
						d0 = -d0
					}
					if d0 <= 3 && (fl&1) != 0 {
						ns++
					}
					if d0 >= 8 && (fl&2) != 0 {
						nm++
					}
				}
			}
			area := (yb - ya) * (xb - xa)
			bIdx := by*nx + bx
			blkMove[bIdx] = nm
			blkArea[bIdx] = area
			if ns >= max(6, area/12) && ns > nm*2 {
				sb[bIdx] = true
			}
		}
	}

	// Bridge 1-block horizontal gaps inside static caption boxes.
	for by := 0; by < ny; by++ {
		row := by * nx
		for bx := 1; bx < nx-1; bx++ {
			bIdx := row + bx
			if !sb[bIdx] && sb[bIdx-1] && sb[bIdx+1] && blkMove[bIdx] <= max(4, blkArea[bIdx]/40) {
				sb[bIdx] = true
			}
		}
	}

	staticBlocks := 0
	for _, v := range sb {
		if v {
			staticBlocks++
		}
	}
	sfrac := float64(staticBlocks) / float64(ny*nx)
	if staticBlocks == 0 || sfrac > 0.35 {
		return nil, sfrac
	}

	ovlMask := make([]uint8, w*h)
	pad := max(2, h/90)
	for by := 0; by < ny; by++ {
		ya := max(0, by*bh-pad)
		yb := min(h, (by+1)*bh+pad)
		row := by * nx
		for bx := 0; bx < nx; bx++ {
			if !sb[row+bx] {
				continue
			}
			xa := max(0, bx*bw-pad)
			xb := min(w, (bx+1)*bw+pad)
			for y := ya; y < yb; y++ {
				mRow := y * w
				for x := xa; x < xb; x++ {
					ovlMask[mRow+x] = 1
				}
			}
		}
	}
	return ovlMask, sfrac
}

func sampleBilinearGray(img grayFrame, fx, fy float64) float64 {
	x0 := int(math.Floor(fx))
	y0 := int(math.Floor(fy))
	tx := fx - float64(x0)
	ty := fy - float64(y0)
	w, h := img.W, img.H
	if x0 < 0 || y0 < 0 || x0+1 >= w || y0+1 >= h {
		return 0
	}
	off := y0*w + x0
	v00 := float64(img.Data[off])
	v10 := float64(img.Data[off+1])
	v01 := float64(img.Data[off+w])
	v11 := float64(img.Data[off+w+1])
	return (v00*(1-tx)+v10*tx)*(1-ty) + (v01*(1-tx)+v11*tx)*ty
}

func refineShiftSubpixel(prev, curr grayFrame, initDX, initDY int, suppressLogos bool) (float64, float64, float64) {
	w, h := prev.W, prev.H
	mrgX := max(4, w*6/100)
	mrgY := max(4, h*6/100)
	lx := w * 18 / 100
	ly := h * 13 / 100

	bestDX := float64(initDX)
	bestDY := float64(initDY)
	bestMAD := 1e9

	evalSub := func(sdx, sdy float64) float64 {
		dxFloor := int(math.Floor(sdx))
		dyFloor := int(math.Floor(sdy))
		x0 := max(mrgX, mrgX-dxFloor)
		x1 := min(w-mrgX, w-mrgX-int(math.Ceil(sdx)))
		y0 := max(mrgY, mrgY-dyFloor)
		y1 := min(h-mrgY, h-mrgY-int(math.Ceil(sdy)))
		if x1-x0 < w*35/100 || y1-y0 < h*35/100 {
			return 1e9
		}
		// x + sdx >= mrgX >= 4 > 0 and y + sdy >= mrgY >= 4 > 0, so floor(s+0.5) matches math.Round.
		dxRound := int(math.Floor(sdx + 0.5))
		dyRound := int(math.Floor(sdy + 0.5))
		tx := sdx - float64(dxFloor)
		ty := sdy - float64(dyFloor)
		w00 := int(math.Round((1.0 - tx) * (1.0 - ty) * 1024.0))
		w10 := int(math.Round(tx * (1.0 - ty) * 1024.0))
		w01 := int(math.Round((1.0 - tx) * ty * 1024.0))
		w11 := 1024 - w00 - w10 - w01

		var sumInt int64
		var cnt int
		pData := prev.Data
		cData := curr.Data
		for y := y0; y < y1; y += 2 {
			cy := y + dyRound
			rx0, rx1 := x0, x1
			if suppressLogos {
				if y < ly || y >= h-ly {
					if lx > rx0 {
						rx0 += (lx - rx0 + 1) &^ 1
					}
					if w-lx < rx1 {
						rx1 = w - lx
					}
				}
				if cy < ly || cy >= h-ly {
					lo := lx - dxRound
					hi := w - lx - dxRound
					if lo > rx0 {
						rx0 += (lo - rx0 + 1) &^ 1
					}
					if hi < rx1 {
						rx1 = hi
					}
				}
				if rx0 >= rx1 {
					continue
				}
			}
			pRow := y * w
			cRow := (y + dyFloor) * w
			for x := rx0; x < rx1; x += 2 {
				off := cRow + x + dxFloor
				sample := w00*int(cData[off]) + w10*int(cData[off+1]) + w01*int(cData[off+w]) + w11*int(cData[off+w+1])
				d := (int(pData[pRow+x]) << 10) - sample
				if d < 0 {
					d = -d
				}
				sumInt += int64(d)
				cnt++
			}
		}
		if cnt == 0 {
			return 1e9
		}
		return float64(sumInt) / (1024.0 * float64(cnt))
	}

	// Stage 1: +-1.0 px at 0.5 px step, then +-0.5 px at 0.25 px step
	for stageIdx, step := range []float64{0.5, 0.25} {
		centerX, centerY := bestDX, bestDY
		for oy := -2; oy <= 2; oy++ {
			for ox := -2; ox <= 2; ox++ {
				if stageIdx > 0 && ox == 0 && oy == 0 {
					continue
				}
				candX := centerX + float64(ox)*step
				candY := centerY + float64(oy)*step
				m := evalSub(candX, candY)
				if m < bestMAD {
					bestMAD = m
					bestDX = candX
					bestDY = candY
				}
			}
		}
	}
	return bestDX, bestDY, bestMAD
}

func refineShiftSubpixelMasked(prev, curr grayFrame, initDX, initDY int, suppressLogos bool, ovlMask []uint8) (float64, float64, float64) {
	if len(ovlMask) != prev.W*prev.H {
		return refineShiftSubpixel(prev, curr, initDX, initDY, suppressLogos)
	}
	w, h := prev.W, prev.H
	mrgX := max(4, w*6/100)
	mrgY := max(4, h*6/100)
	lx := w * 18 / 100
	ly := h * 13 / 100

	bestDX := float64(initDX)
	bestDY := float64(initDY)
	bestMAD := 1e9

	evalSub := func(sdx, sdy float64) float64 {
		dxFloor := int(math.Floor(sdx))
		dyFloor := int(math.Floor(sdy))
		x0 := max(mrgX, mrgX-dxFloor)
		x1 := min(w-mrgX, w-mrgX-int(math.Ceil(sdx)))
		y0 := max(mrgY, mrgY-dyFloor)
		y1 := min(h-mrgY, h-mrgY-int(math.Ceil(sdy)))
		if x1-x0 < w*35/100 || y1-y0 < h*35/100 {
			return 1e9
		}
		dxRound := int(math.Floor(sdx + 0.5))
		dyRound := int(math.Floor(sdy + 0.5))
		tx := sdx - float64(dxFloor)
		ty := sdy - float64(dyFloor)
		w00 := int(math.Round((1.0 - tx) * (1.0 - ty) * 1024.0))
		w10 := int(math.Round(tx * (1.0 - ty) * 1024.0))
		w01 := int(math.Round((1.0 - tx) * ty * 1024.0))
		w11 := 1024 - w00 - w10 - w01

		var sumInt int64
		var cnt int
		pData := prev.Data
		cData := curr.Data
		for y := y0; y < y1; y += 2 {
			cy := y + dyRound
			if cy < 0 || cy >= h {
				continue
			}
			rx0, rx1 := x0, x1
			if suppressLogos {
				if y < ly || y >= h-ly {
					if lx > rx0 {
						rx0 += (lx - rx0 + 1) &^ 1
					}
					if w-lx < rx1 {
						rx1 = w - lx
					}
				}
				if cy < ly || cy >= h-ly {
					lo := lx - dxRound
					hi := w - lx - dxRound
					if lo > rx0 {
						rx0 += (lo - rx0 + 1) &^ 1
					}
					if hi < rx1 {
						rx1 = hi
					}
				}
				if rx0 >= rx1 {
					continue
				}
			}
			pRow := y * w
			cmRow := cy * w
			cRow := (y + dyFloor) * w
			for x := rx0; x < rx1; x += 2 {
				cx := x + dxRound
				if cx < 0 || cx >= w {
					continue
				}
				if ovlMask[pRow+x] != 0 || ovlMask[cmRow+cx] != 0 {
					continue
				}
				off := cRow + x + dxFloor
				sample := w00*int(cData[off]) + w10*int(cData[off+1]) + w01*int(cData[off+w]) + w11*int(cData[off+w+1])
				d := (int(pData[pRow+x]) << 10) - sample
				if d < 0 {
					d = -d
				}
				sumInt += int64(d)
				cnt++
			}
		}
		if cnt == 0 || cnt < (x1-x0)*(y1-y0)/16 {
			return 1e9
		}
		return float64(sumInt) / (1024.0 * float64(cnt))
	}

	for stageIdx, step := range []float64{0.5, 0.25} {
		centerX, centerY := bestDX, bestDY
		for oy := -2; oy <= 2; oy++ {
			for ox := -2; ox <= 2; ox++ {
				if stageIdx > 0 && ox == 0 && oy == 0 {
					continue
				}
				candX := centerX + float64(ox)*step
				candY := centerY + float64(oy)*step
				m := evalSub(candX, candY)
				if m < bestMAD {
					bestMAD = m
					bestDX = candX
					bestDY = candY
				}
			}
		}
	}
	return bestDX, bestDY, bestMAD
}

type peakCand struct {
	dx, dy int
	score  float64
}

func peakHeapPushTop(heap []peakCand, maxK int, cand peakCand) []peakCand {
	if len(heap) < maxK {
		heap = append(heap, cand)
		i := len(heap) - 1
		for i > 0 {
			parent := (i - 1) >> 1
			if heap[parent].score <= heap[i].score {
				break
			}
			heap[parent], heap[i] = heap[i], heap[parent]
			i = parent
		}
		return heap
	}
	if cand.score <= heap[0].score {
		return heap
	}
	heap[0] = cand
	n := len(heap)
	i := 0
	for {
		left := (i << 1) + 1
		if left >= n {
			break
		}
		smallest := left
		if right := left + 1; right < n && heap[right].score < heap[left].score {
			smallest = right
		}
		if heap[i].score <= heap[smallest].score {
			break
		}
		heap[i], heap[smallest] = heap[smallest], heap[i]
		i = smallest
	}
	return heap
}

// estimateShiftPhaseCorr estimates the frame-to-frame shift (dx, dy) such that
// prev[x, y] aligns with curr[x + dx, y + dy].
// Consequently, curr's world canvas origin shifts by (-dx, -dy) relative to prev.
func estimateShiftPhaseCorr(
	prev, curr grayFrame,
	prevFFT, currFFT []complex128,
	fftW, fftH int,
	suppressLogos bool,
	hintDX, hintDY int,
	hasHint bool,
	colScratch []complex128,
) (dx float64, dy float64, mad float64, rigid bool) {
	return estimateShiftPhaseCorrWithScratch(
		prev, curr, prevFFT, currFFT, fftW, fftH,
		suppressLogos, hintDX, hintDY, hasHint, colScratch, nil, nil,
	)
}

func estimateShiftPhaseCorrWithScratch(
	prev, curr grayFrame,
	prevFFT, currFFT []complex128,
	fftW, fftH int,
	suppressLogos bool,
	hintDX, hintDY int,
	hasHint bool,
	colScratch []complex128,
	surfBuf []complex128,
	peakBuf []peakCand,
) (dx float64, dy float64, mad float64, rigid bool) {
	w, h := prev.W, prev.H
	rawZeroMAD := interiorPixelMAD(prev, curr)
	if rawZeroMAD < 0.75 {
		return 0, 0, rawZeroMAD, true
	}

	need := fftW * fftH
	var surfPtr *[]complex128
	surf := surfBuf
	if len(surf) < need {
		if p := fftComplexBufPool.Get(); p != nil {
			surfPtr = p.(*[]complex128)
			if cap(*surfPtr) >= need {
				surf = (*surfPtr)[:need]
			}
		}
		if len(surf) < need {
			b := make([]complex128, need)
			surf = b
			if cap(b) <= maxPooledFFTComplexCap {
				surfPtr = &b
			}
		}
		defer func() {
			if surfPtr != nil && cap(*surfPtr) <= maxPooledFFTComplexCap {
				fftComplexBufPool.Put(surfPtr)
			}
		}()
	} else {
		surf = surf[:need]
	}
	fillCrossPower := func(iStart, iEnd int) {
		_ = currFFT[iEnd-1]
		_ = prevFFT[iEnd-1]
		_ = surf[iEnd-1]
		for i := iStart; i < iEnd; i++ {
			cv := currFFT[i]
			pv := prevFFT[i]
			cr, ci := real(cv), imag(cv)
			pr0, pi0 := real(pv), imag(pv)
			re := cr*pr0 + ci*pi0
			im := ci*pr0 - cr*pi0
			mag := math.Sqrt(re*re + im*im)
			if mag > 1e-12 {
				inv := 1.0 / mag
				surf[i] = complex(re*inv, im*inv)
			} else {
				surf[i] = 0
			}
		}
	}
	if need >= 65536 && runtime.GOMAXPROCS(0) > 1 {
		parallelRows(need, 8192, fillCrossPower)
	} else {
		fillCrossPower(0, need)
	}
	fft2D(surf, fftW, fftH, true, colScratch)

	maxDX := w * 45 / 100
	maxDY := h * 45 / 100

	const maxTopPeaks = 256
	allPeaks := peakBuf[:0]
	if cap(allPeaks) < maxTopPeaks {
		allPeaks = make([]peakCand, 0, maxTopPeaks)
	}
	for py := -maxDY; py <= maxDY; py++ {
		wy := py
		if wy < 0 {
			wy += fftH
		}
		row := surf[wy*fftW : wy*fftW+fftW]
		for px := -maxDX; px < 0; px++ {
			val := real(row[fftW+px])
			if val > 0 && (len(allPeaks) < maxTopPeaks || val > allPeaks[0].score) {
				allPeaks = peakHeapPushTop(allPeaks, maxTopPeaks, peakCand{dx: px, dy: py, score: val})
			}
		}
		for px := 0; px <= maxDX; px++ {
			val := real(row[px])
			if val > 0 && (len(allPeaks) < maxTopPeaks || val > allPeaks[0].score) {
				allPeaks = peakHeapPushTop(allPeaks, maxTopPeaks, peakCand{dx: px, dy: py, score: val})
			}
		}
	}
	sort.Slice(allPeaks, func(i, j int) bool {
		if allPeaks[i].score != allPeaks[j].score {
			return allPeaks[i].score > allPeaks[j].score
		}
		if allPeaks[i].dy != allPeaks[j].dy {
			return allPeaks[i].dy < allPeaks[j].dy
		}
		return allPeaks[i].dx < allPeaks[j].dx
	})

	type shiftCand struct {
		dx, dy int
		score  float64
		isHint bool
	}
	var candArr [5]shiftCand
	candidates := candArr[:0]
	addCand := func(cx, cy int, score float64, isHint bool) {
		if cx == 0 && cy == 0 {
			return
		}
		if cx < -maxDX || cx > maxDX || cy < -maxDY || cy > maxDY {
			return
		}
		for _, ex := range candidates {
			if ex.dx == cx && ex.dy == cy {
				return
			}
		}
		candidates = append(candidates, shiftCand{dx: cx, dy: cy, score: score, isHint: isHint})
	}
	if hasHint && (hintDX != 0 || hintDY != 0) && hintDX >= -maxDX && hintDX <= maxDX && hintDY >= -maxDY && hintDY <= maxDY {
		wx := hintDX
		if wx < 0 {
			wx += fftW
		}
		wy := hintDY
		if wy < 0 {
			wy += fftH
		}
		addCand(hintDX, hintDY, real(surf[wy*fftW+wx]), true)
	}
	pickedPeaks := 0
	for _, p := range allPeaks {
		if pickedPeaks >= 4 {
			break
		}
		if p.dx == 0 && p.dy == 0 {
			continue
		}
		tooClose := false
		for _, ex := range candidates {
			if absInt(p.dx-ex.dx) <= 3 && absInt(p.dy-ex.dy) <= 3 {
				tooClose = true
				break
			}
		}
		if tooClose {
			continue
		}
		addCand(p.dx, p.dy, p.score, false)
		pickedPeaks++
	}

	zeroEval := evaluateShiftMAD(prev, curr, 0, 0, suppressLogos)
	bestDX, bestDY := 0, 0
	bestEval := zeroEval
	var bestMask []uint8
	foundShift := false

	for _, c := range candidates {
		cx, cy := c.dx, c.dy
		ev := evaluateShiftMAD(prev, curr, cx, cy, suppressLogos)
		var candMask []uint8
		passed := false

		// Standard unmasked check: must substantially outperform zero-shift and stay sharp globally.
		if ev.mad < 16.0 && ev.mad < 0.72*zeroEval.mad {
			// 4-quadrant rigidity test (rejects zoom, cut, or partial foreground object)
			contradict := 0
			improvedTextured := 0
			validQuads := 0
			for q := 0; q < 4; q++ {
				if ev.quadCount[q] < 40 {
					continue
				}
				validQuads++
				if ev.quadMAD[q] > 18.0 || (ev.quadTextured[q] && ev.quadMAD[q] > zeroEval.quadMAD[q]*1.15+1.5) {
					contradict++
				}
				if ev.quadTextured[q] && ev.quadMAD[q] < 14.0 && ev.quadMAD[q] < 0.78*zeroEval.quadMAD[q] {
					improvedTextured++
				}
			}
			if (validQuads >= 3 && contradict == 0 && improvedTextured >= 2) ||
				(validQuads == 4 && contradict <= 1 && improvedTextured >= 3 && ev.mad < 11.0) {
				passed = true
			}
		}

		// Static-overlay fallback: retry with stationary overlay blocks masked out when
		// phase correlation strongly supports this shift.
		if !passed && !(foundShift && bestMask == nil && bestEval.mad < 3.0) && (c.score >= 0.14 || c.isHint) {
			ovlMask, staticFrac := buildPairStaticOverlayMask(prev, curr, cx, cy)
			if ovlMask != nil && staticFrac > 0 && staticFrac <= 0.35 {
				zm := evaluateShiftMADMasked(prev, curr, 0, 0, suppressLogos, ovlMask)
				evm := evaluateShiftMADMasked(prev, curr, cx, cy, suppressLogos, ovlMask)
				if zm.overlapFrac > 0 && evm.overlapFrac > 0 && zm.mad >= 3.0 && evm.mad < 9.0 && evm.mad < 0.55*zm.mad {
					contradict := 0
					improvedTextured := 0
					validQuads := 0
					for q := 0; q < 4; q++ {
						if evm.quadCount[q] < 40 {
							continue
						}
						validQuads++
						if evm.quadMAD[q] > 14.0 || (evm.quadTextured[q] && evm.quadMAD[q] > zm.quadMAD[q]*1.15+1.5) {
							contradict++
						}
						if evm.quadTextured[q] && evm.quadMAD[q] < 11.0 && evm.quadMAD[q] < 0.72*zm.quadMAD[q] {
							improvedTextured++
						}
					}
					if validQuads >= 3 && contradict == 0 && improvedTextured >= 2 {
						passed = true
						ev = evm
						candMask = ovlMask
					}
				}
			}
		}

		if passed && (!foundShift || ev.mad < bestEval.mad) {
			foundShift = true
			bestDX = cx
			bestDY = cy
			bestEval = ev
			bestMask = candMask
		}
	}

	if !foundShift {
		// Stationary scene?
		if zeroEval.mad < 15.0 {
			return 0, 0, zeroEval.mad, true
		}
		// Scene cut / unaligned change
		return 0, 0, zeroEval.mad, false
	}

	var sdx, sdy, subMAD float64
	if bestMask != nil {
		sdx, sdy, subMAD = refineShiftSubpixelMasked(prev, curr, bestDX, bestDY, suppressLogos, bestMask)
	} else {
		sdx, sdy, subMAD = refineShiftSubpixel(prev, curr, bestDX, bestDY, suppressLogos)
	}
	if subMAD > bestEval.mad+1.0 {
		return float64(bestDX), float64(bestDY), bestEval.mad, true
	}
	return sdx, sdy, subMAD, true
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func parseNetpbmHeader(data []byte, pos int, expectedMagic string) (w, h, dataStart, nextPos int, ok bool) {
	n := len(data)
	for pos < n && (data[pos] == ' ' || data[pos] == '\t' || data[pos] == '\r' || data[pos] == '\n') {
		pos++
	}
	if pos+2 > n || string(data[pos:pos+2]) != expectedMagic {
		return 0, 0, 0, n, false
	}
	pos += 2

	readInt := func() (int, bool) {
		for pos < n {
			c := data[pos]
			if c == '#' {
				for pos < n && data[pos] != '\n' {
					pos++
				}
				continue
			}
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
				pos++
				continue
			}
			break
		}
		start := pos
		for pos < n && data[pos] >= '0' && data[pos] <= '9' {
			pos++
		}
		if pos == start {
			return 0, false
		}
		v, err := strconv.Atoi(string(data[start:pos]))
		return v, err == nil
	}

	var maxv int
	if w, ok = readInt(); !ok || w <= 0 {
		return 0, 0, 0, n, false
	}
	if h, ok = readInt(); !ok || h <= 0 {
		return 0, 0, 0, n, false
	}
	if maxv, ok = readInt(); !ok || maxv <= 0 || maxv > 255 {
		return 0, 0, 0, n, false
	}
	if pos >= n {
		return 0, 0, 0, n, false
	}
	// Single whitespace byte precedes raster data in Netpbm
	pos++
	bpp := 1
	if expectedMagic == "P6" {
		bpp = 3
	}
	byteLen := w * h * bpp
	if pos+byteLen > n {
		return 0, 0, 0, n, false
	}
	return w, h, pos, pos + byteLen, true
}

func parsePGMStream(raw []byte) []grayFrame {
	var frames []grayFrame
	pos := 0
	for pos < len(raw) {
		w, h, start, next, ok := parseNetpbmHeader(raw, pos, "P5")
		if !ok {
			break
		}
		frames = append(frames, grayFrame{W: w, H: h, Data: raw[start:next:next]})
		pos = next
	}
	return frames
}

func parsePPMStream(raw []byte) []rgbFrame {
	var frames []rgbFrame
	pos := 0
	for pos < len(raw) {
		w, h, start, next, ok := parseNetpbmHeader(raw, pos, "P6")
		if !ok {
			break
		}
		frames = append(frames, rgbFrame{W: w, H: h, Data: raw[start:next:next]})
		pos = next
	}
	return frames
}

func extractGrayFramesPGM(
	probe MediaProbe,
	startSec, endSec float64,
	targetW, targetH int,
	sampleFPS float64,
	deintMode string,
	cropBox *CropBox,
) ([]grayFrame, error) {
	vSpec := ffmpegStreamSpec(probe, "video")
	dur := math.Max(0.05, probe.Duration)
	if startSec < 0 {
		startSec = 0
	}
	if endSec <= 0 || endSec > dur {
		endSec = dur
	}
	segDur := math.Max(0.05, endSec-startSec)
	preSS := 0.0
	relSS := startSec
	if startSec > 2.5 {
		preSS = startSec - 2.0
		relSS = 2.0
	}

	deintFilter := BuildFFmpegDeintFilter(deintMode)
	var parts []string
	if deintFilter != "" {
		parts = append(parts, deintFilter)
	}
	parts = append(parts,
		fmt.Sprintf("trim=start=%.3f:duration=%.3f", relSS, segDur+0.02),
		"setpts=PTS-STARTPTS",
		fmt.Sprintf("fps=%.4f", sampleFPS),
	)
	if cropBox != nil {
		parts = append(parts,
			fmt.Sprintf("scale=w=%d:h=%d:flags=bilinear:in_color_matrix=bt709:in_range=tv:out_range=pc", probe.DisplayWidth, probe.DisplayHeight),
			fmt.Sprintf("crop=%d:%d:%d:%d", cropBox.W, cropBox.H, cropBox.X, cropBox.Y),
			fmt.Sprintf("scale=w=%d:h=%d:flags=bilinear", targetW, targetH),
		)
	} else {
		parts = append(parts,
			fmt.Sprintf("scale=w=%d:h=%d:flags=bilinear:in_color_matrix=bt709:in_range=tv:out_range=pc", targetW, targetH),
		)
	}
	parts = append(parts, "format=gray")

	args := []string{
		"-analyzeduration", "8000000", "-probesize", "10000000",
		"-ss", fmt.Sprintf("%.3f", preSS),
		"-i", probe.Path,
		"-map", vSpec,
		"-vf", strings.Join(parts, ","),
		"-an", "-sn",
		"-f", "image2pipe", "-vcodec", "pgm", "-",
	}
	raw, err := runFFmpegPipe(args...)
	if err != nil {
		return nil, err
	}
	frames := parsePGMStream(raw)
	if len(frames) == 0 {
		return nil, fmt.Errorf("スクロール解析用フレームを取得できませんでした")
	}
	return frames, nil
}

func classifyScrollDirection(dx, dy float64) (string, string) {
	ax := math.Abs(dx)
	ay := math.Abs(dy)
	// dx, dy here are canvas coordinates:
	// +dx means camera panned right (canvas grew right)
	// +dy means camera panned down (canvas grew down)
	if ax >= 0.35*ay && ay >= 0.35*ax {
		return "diagonal", "斜めスクロール ↗"
	}
	if ay >= ax {
		if dy >= 0 {
			return "down", "下スクロール ↓"
		}
		return "up", "上スクロール ↑"
	}
	if dx >= 0 {
		return "right", "右スクロール →"
	}
	return "left", "左スクロール ←"
}

// DetectScrollScenes scans [startSec, endSec] (or full clip if endSec <= startSec)
// and detects rigid camera pan/scroll cuts suitable for panorama stitching.
func DetectScrollScenes(probe MediaProbe, startSec, endSec float64, suppressLogos bool) ([]ScrollCandidate, error) {
	dur := math.Max(0.05, probe.Duration)
	noExplicitRange := endSec <= startSec
	if startSec < 0 {
		startSec = 0
	}
	if noExplicitRange || endSec > dur {
		endSec = dur
	}
	// Protect memory and latency on long (up to 30-min) TS captures:
	// default to trailing 120s when full clip >120s, and cap any scan window at 300s.
	if noExplicitRange && endSec-startSec > 120.0 {
		startSec = math.Max(0, endSec-120.0)
	}
	if endSec-startSec > 300.0 {
		endSec = math.Min(dur, startSec+300.0)
	}
	if endSec-startSec < 0.45 {
		return []ScrollCandidate{}, nil
	}

	dispW := max(64, probe.DisplayWidth)
	dispH := max(64, probe.DisplayHeight)
	detW := 320
	detH := max(90, int(math.Round(float64(detW)*float64(dispH)/float64(dispW))))
	if detH%2 == 1 {
		detH++
	}
	sampleFPS := 6.0
	frames, err := extractGrayFramesPGM(probe, startSec, endSec, detW, detH, sampleFPS, "bwdif30", nil)
	if err != nil {
		return nil, err
	}
	if len(frames) < 4 {
		return []ScrollCandidate{}, nil
	}

	fftW := nextPow2(detW)
	fftH := nextPow2(detH)
	colScratch := make([]complex128, max(fftW, fftH))
	fftWeights := buildFFTWindowWeights(detW, detH, suppressLogos)
	surfScratch := make([]complex128, fftW*fftH)
	peakScratch := make([]peakCand, 0, 256)
	prevFFT := make([]complex128, fftW*fftH)
	currFFT := make([]complex128, fftW*fftH)

	type stepMotion struct {
		rigid   bool
		isDup   bool
		hasMove bool
		// Canvas delta (curr origin minus prev origin): (-shiftX, -shiftY)
		cdx, cdy float64
		mad      float64
	}

	n := len(frames)
	steps := make([]stepMotion, n)
	prevFFTValid := false
	var hintShiftX, hintShiftY int
	hasHint := false

	for i := 1; i < n; i++ {
		rawZeroMAD := interiorPixelMAD(frames[i-1], frames[i])
		if rawZeroMAD < 0.75 {
			steps[i] = stepMotion{rigid: true, isDup: true, mad: rawZeroMAD}
			prevFFTValid = false
			continue
		}
		if !prevFFTValid {
			prepareFFTWindowedGrayInto(frames[i-1], fftW, fftH, fftWeights, prevFFT, colScratch)
		}
		prepareFFTWindowedGrayInto(frames[i], fftW, fftH, fftWeights, currFFT, colScratch)
		sdx, sdy, mad, rigid := estimateShiftPhaseCorrWithScratch(
			frames[i-1], frames[i], prevFFT, currFFT, fftW, fftH,
			suppressLogos, hintShiftX, hintShiftY, hasHint, colScratch, surfScratch, peakScratch,
		)
		prevFFT, currFFT = currFFT, prevFFT
		prevFFTValid = true

		moveDist := math.Hypot(sdx, sdy)
		if !rigid {
			steps[i] = stepMotion{rigid: false, mad: mad}
			hasHint = false
			continue
		}
		if moveDist < 1.3 {
			steps[i] = stepMotion{rigid: true, isDup: true, mad: mad}
			continue
		}
		steps[i] = stepMotion{
			rigid:   true,
			hasMove: true,
			cdx:     -sdx,
			cdy:     -sdy,
			mad:     mad,
		}
		hintShiftX = int(math.Round(sdx))
		hintShiftY = int(math.Round(sdy))
		hasHint = true
	}

	scaleX := float64(dispW) / float64(detW)
	scaleY := float64(dispH) / float64(detH)
	minTravelDisp := math.Max(140.0, 0.12*float64(min(dispW, dispH)))

	type activeSeg struct {
		firstFrame int
		lastMove   int
		moveSteps  int
		holdRun    int
		sumCDX     float64
		sumCDY     float64
		pathLen    float64
		madSum     float64
		madCount   int
		lastDirX   float64
		lastDirY   float64
	}

	var candidates []ScrollCandidate
	var cur *activeSeg

	flushSeg := func() {
		if cur == nil {
			return
		}
		defer func() { cur = nil }()
		if cur.moveSteps < 3 {
			return
		}
		tStart := startSec + float64(cur.firstFrame)/sampleFPS
		tEnd := startSec + (float64(cur.lastMove)+0.9)/sampleFPS
		// Align nicely without clipping edges
		tStart = math.Max(startSec, math.Floor(tStart*100.0)/100.0)
		tEnd = math.Min(endSec, math.Ceil(tEnd*100.0)/100.0)
		segDur := tEnd - tStart
		if segDur < 0.45 {
			return
		}

		netLen := math.Hypot(cur.sumCDX, cur.sumCDY)
		straightness := 0.0
		if cur.pathLen > 0 {
			straightness = netLen / cur.pathLen
		}
		if straightness < 0.78 {
			return
		}

		dispDX := cur.sumCDX * scaleX
		dispDY := cur.sumCDY * scaleY
		dispTravel := math.Hypot(dispDX, dispDY)
		if dispTravel < minTravelDisp {
			return
		}

		dir, dirLabel := classifyScrollDirection(dispDX, dispDY)
		estW := dispW + int(math.Round(math.Abs(dispDX)))
		estH := dispH + int(math.Round(math.Abs(dispDY)))
		if estW%2 == 1 {
			estW++
		}
		if estH%2 == 1 {
			estH++
		}
		avgMAD := cur.madSum / float64(max(1, cur.madCount))
		conf := math.Min(0.99, math.Max(0.4, straightness*(1.0-avgMAD/32.0)))
		stepPx := math.Max(1.0, 0.14*float64(min(dispW, dispH)))
		estKF := max(2, min(48, int(math.Ceil(dispTravel/stepPx))+1))

		candidates = append(candidates, ScrollCandidate{
			ID:             len(candidates) + 1,
			Start:          math.Round(tStart*1000) / 1000,
			End:            math.Round(tEnd*1000) / 1000,
			Duration:       math.Round(segDur*1000) / 1000,
			Direction:      dir,
			DirectionLabel: dirLabel,
			DX:             int(math.Round(dispDX)),
			DY:             int(math.Round(dispDY)),
			EstWidth:       estW,
			EstHeight:      estH,
			KeyframeCount:  estKF,
			Confidence:     math.Round(conf*100) / 100,
			Straightness:   math.Round(straightness*100) / 100,
		})
	}

	const maxHoldSteps = 3 // tolerate up to ~0.5s duplicate frame holds inside anime pans
	for i := 1; i < n; i++ {
		st := steps[i]
		if !st.rigid {
			flushSeg()
			continue
		}
		if st.isDup {
			if cur != nil {
				cur.holdRun++
				if cur.holdRun > maxHoldSteps {
					flushSeg()
				}
			}
			continue
		}
		// st.hasMove == true
		stepLen := math.Hypot(st.cdx, st.cdy)
		dirX := st.cdx / stepLen
		dirY := st.cdy / stepLen

		if cur == nil {
			cur = &activeSeg{
				firstFrame: i - 1,
				lastMove:   i,
				moveSteps:  1,
				sumCDX:     st.cdx,
				sumCDY:     st.cdy,
				pathLen:    stepLen,
				madSum:     st.mad,
				madCount:   1,
				lastDirX:   dirX,
				lastDirY:   dirY,
			}
			continue
		}

		// Check directional consistency against overall segment direction
		netLen := math.Hypot(cur.sumCDX, cur.sumCDY)
		netDirX, netDirY := cur.sumCDX/math.Max(1e-6, netLen), cur.sumCDY/math.Max(1e-6, netLen)
		dotNet := dirX*netDirX + dirY*netDirY
		dotPrev := dirX*cur.lastDirX + dirY*cur.lastDirY
		if dotNet < 0.50 || dotPrev < 0.45 {
			// Direction changed abruptly -> finalize old pan and start new pan from i-1
			flushSeg()
			cur = &activeSeg{
				firstFrame: i - 1,
				lastMove:   i,
				moveSteps:  1,
				sumCDX:     st.cdx,
				sumCDY:     st.cdy,
				pathLen:    stepLen,
				madSum:     st.mad,
				madCount:   1,
				lastDirX:   dirX,
				lastDirY:   dirY,
			}
			continue
		}

		cur.holdRun = 0
		cur.lastMove = i
		cur.moveSteps++
		cur.sumCDX += st.cdx
		cur.sumCDY += st.cdy
		cur.pathLen += stepLen
		cur.madSum += st.mad
		cur.madCount++
		cur.lastDirX = dirX
		cur.lastDirY = dirY
	}
	flushSeg()

	if candidates == nil {
		candidates = []ScrollCandidate{}
	}
	return candidates, nil
}

func extractFullResKeyframesPPM(
	probe MediaProbe,
	startSec, endSec float64,
	sampleFPS float64,
	deintMode string,
	keyIndices []int,
	cropBox *CropBox,
	burnSubtitles bool,
	preset string,
) ([]rgbFrame, error) {
	vSpec := ffmpegStreamSpec(probe, "video")
	sSpec := ""
	if burnSubtitles && probe.SubtitleStreamIndex != nil {
		sSpec = ffmpegStreamSpec(probe, "subtitle")
	}

	dur := math.Max(0.05, probe.Duration)
	if startSec < 0 {
		startSec = 0
	}
	if endSec <= startSec || endSec > dur {
		endSec = dur
	}
	segDur := math.Max(0.05, endSec-startSec)
	preSS := 0.0
	relSS := startSec
	if startSec > 2.5 {
		preSS = startSec - 2.0
		relSS = 2.0
	}

	deintFilter := BuildFFmpegDeintFilter(deintMode)
	var eqParts []string
	for _, idx := range keyIndices {
		eqParts = append(eqParts, fmt.Sprintf("eq(n\\,%d)", idx))
	}
	selectExpr := fmt.Sprintf("select='%s'", strings.Join(eqParts, "+"))

	trimOps := []string{
		fmt.Sprintf("trim=start=%.3f:duration=%.3f", relSS, segDur+0.02),
		"setpts=PTS-STARTPTS",
		fmt.Sprintf("fps=%.4f", sampleFPS),
		selectExpr,
	}
	var tailOps []string
	if preset != "pure" {
		tailOps = append(tailOps, "deblock=filter=weak:block=8")
	}
	scaleExpr := fmt.Sprintf("scale=w=%d:h=%d:flags=lanczos+accurate_rnd+full_chroma_int:in_color_matrix=bt709:in_range=tv:out_range=pc", probe.DisplayWidth, probe.DisplayHeight)

	args := []string{
		"-analyzeduration", "8000000", "-probesize", "10000000",
		"-ss", fmt.Sprintf("%.3f", preSS),
		"-i", probe.Path,
	}

	if sSpec != "" {
		var preOverlay []string
		if deintFilter != "" {
			preOverlay = append(preOverlay, deintFilter)
		}
		preOverlay = append(preOverlay, scaleExpr)
		postOverlay := append([]string{}, trimOps...)
		postOverlay = append(postOverlay, tailOps...)
		if cropBox != nil {
			postOverlay = append(postOverlay, fmt.Sprintf("crop=%d:%d:%d:%d", cropBox.W, cropBox.H, cropBox.X, cropBox.Y))
		}
		postOverlay = append(postOverlay, "format=rgb24")
		subTarget := fmt.Sprintf("scale=w=%d:h=%d", probe.DisplayWidth, probe.DisplayHeight)
		fcParts := []string{
			fmt.Sprintf("[%s]%s[vd]", vSpec, strings.Join(preOverlay, ",")),
			fmt.Sprintf("[%s]%s[sub]", sSpec, subTarget),
			fmt.Sprintf("[vd][sub]overlay=shortest=0:eof_action=pass,%s[vout]", strings.Join(postOverlay, ",")),
		}
		args = append(args, "-filter_complex", strings.Join(fcParts, ";"), "-map", "[vout]")
	} else {
		var parts []string
		if deintFilter != "" {
			parts = append(parts, deintFilter)
		}
		parts = append(parts, trimOps...)
		parts = append(parts, tailOps...)
		parts = append(parts, scaleExpr)
		if cropBox != nil {
			parts = append(parts, fmt.Sprintf("crop=%d:%d:%d:%d", cropBox.W, cropBox.H, cropBox.X, cropBox.Y))
		}
		parts = append(parts, "format=rgb24")
		args = append(args, "-map", vSpec, "-vf", strings.Join(parts, ","))
	}

	args = append(args,
		"-vsync", "vfr",
		"-an", "-sn",
		"-f", "image2pipe", "-vcodec", "ppm", "-",
	)

	raw, err := runFFmpegPipe(args...)
	if err != nil {
		return nil, err
	}
	frames := parsePPMStream(raw)
	if len(frames) < 2 {
		return nil, fmt.Errorf("結合に必要なフル解像度キーフレームが不足しています (%dフレーム)", len(frames))
	}
	return frames, nil
}

func rgbToDownsampledGray(f rgbFrame, step int) grayFrame {
	gw := f.W / step
	gh := f.H / step
	out := make([]uint8, gw*gh)
	for gy := 0; gy < gh; gy++ {
		sy := gy * step
		sRow := sy * f.W * 3
		dRow := gy * gw
		for gx := 0; gx < gw; gx++ {
			off := sRow + gx*step*3
			y := (77*int(f.Data[off]) + 150*int(f.Data[off+1]) + 29*int(f.Data[off+2])) >> 8
			out[dRow+gx] = uint8(y)
		}
	}
	return grayFrame{W: gw, H: gh, Data: out}
}

// detectShotStaticOverlayMaskHalf builds a shot-wide half-resolution mask (1 = static overlay,
// 0 = active scene) from RGB keyframes and their predicted world displacements.
// Near-edge wide bands are extended to the frame border so thin residual strips do not carve
// stripes through framed caption banners during fallback compositing.
func detectShotStaticOverlayMaskHalf(keyFrames []rgbFrame, predRelX, predRelY []int) []uint8 {
	mCount := len(keyFrames)
	if mCount < 2 || len(predRelX) < mCount || len(predRelY) < mCount {
		return nil
	}
	fw, fh := keyFrames[0].W, keyFrames[0].H
	hw, hh := fw/2, fh/2
	if hw < 16 || hh < 16 {
		return nil
	}
	nHalf := hw * hh
	staticCnt := make([]uint16, nHalf)
	gradCnt := make([]uint16, nHalf)
	valCnt := make([]uint16, nHalf)
	disagreeCnt := make([]uint16, nHalf)
	validPairs := 0

	for j := 1; j < mCount; j++ {
		if math.Hypot(float64(predRelX[j]), float64(predRelY[j])) < 24.0 {
			continue
		}
		dx := -int(math.Round(float64(predRelX[j]) / 2.0))
		dy := -int(math.Round(float64(predRelY[j]) / 2.0))
		x0 := max(0, -dx)
		x1 := min(hw, hw-dx)
		y0 := max(0, -dy)
		y1 := min(hh, hh-dy)
		if x1 <= x0 || y1 <= y0 {
			continue
		}
		validPairs++
		pData := keyFrames[j-1].Data
		cData := keyFrames[j].Data

		for y := 0; y < hh; y++ {
			fRow := (y * 2) * fw
			hRow := y * hw
			hasBot := y+1 < hh
			fRowBot := ((y + 1) * 2) * fw
			for x := 0; x < hw; x++ {
				off := (fRow + x*2) * 3
				pr := int(pData[off])
				pg := int(pData[off+1])
				pb := int(pData[off+2])
				dr := absInt(pr - int(cData[off]))
				dg := absInt(pg - int(cData[off+1]))
				db := absInt(pb - int(cData[off+2]))
				if max(dr, max(dg, db)) <= 5 {
					staticCnt[hRow+x]++
				}
				g := 0
				if x+1 < hw {
					rOff := (fRow + (x+1)*2) * 3
					gr := absInt(pr - int(pData[rOff]))
					gg := absInt(pg - int(pData[rOff+1]))
					gb := absInt(pb - int(pData[rOff+2]))
					g = max(g, max(gr, max(gg, gb)))
				}
				if hasBot {
					bOff := (fRowBot + x*2) * 3
					br := absInt(pr - int(pData[bOff]))
					bg := absInt(pg - int(pData[bOff+1]))
					bb := absInt(pb - int(pData[bOff+2]))
					g = max(g, max(br, max(bg, bb)))
				}
				if g >= 10 {
					gradCnt[hRow+x]++
				}
			}
		}

		for y := y0; y < y1; y++ {
			pfRow := (y * 2) * fw
			cfRow := ((y + dy) * 2) * fw
			phRow := y * hw
			chRow := (y + dy) * hw
			for x := x0; x < x1; x++ {
				valCnt[phRow+x]++
				valCnt[chRow+x+dx]++
				pOff := (pfRow + x*2) * 3
				cOff := (cfRow + (x+dx)*2) * 3
				dr := absInt(int(pData[pOff]) - int(cData[cOff]))
				dg := absInt(int(pData[pOff+1]) - int(cData[cOff+1]))
				db := absInt(int(pData[pOff+2]) - int(cData[cOff+2]))
				if max(dr, max(dg, db)) >= 16 {
					disagreeCnt[phRow+x]++
					disagreeCnt[chRow+x+dx]++
				}
			}
		}
	}
	if validPairs == 0 {
		return nil
	}

	minStatic := uint16(max(1, int(math.Ceil(0.75*float64(validPairs)))))
	minGrad := minStatic
	core := make([]uint8, nHalf)
	for i := 0; i < nHalf; i++ {
		vc := valCnt[i]
		if vc > 0 && staticCnt[i] >= minStatic && gradCnt[i] >= minGrad {
			minDis := uint16(max(1, int(math.Ceil(0.35*float64(vc)))))
			if disagreeCnt[i] >= minDis {
				core[i] = 1
			}
		}
	}

	// Fill static horizontal interiors inside framed banners, requiring >=75% frozen span
	// so scattered edge anchors never bridge across a moving scene.
	filled := make([]uint8, nHalf)
	copy(filled, core)
	filledCnt := 0
	for i := 0; i < nHalf; i++ {
		if filled[i] != 0 {
			filledCnt++
		}
	}
	for y := 0; y < hh; y++ {
		row := y * hw
		xLo, xHi := -1, -1
		for x := 0; x < hw; x++ {
			if core[row+x] != 0 {
				if xLo < 0 {
					xLo = x
				}
				xHi = x
			}
		}
		if xLo >= 0 && xHi > xLo {
			spanStatic := 0
			for x := xLo; x <= xHi; x++ {
				if staticCnt[row+x] >= minStatic {
					spanStatic++
				}
			}
			spanLen := xHi - xLo + 1
			if spanStatic*4 >= spanLen*3 {
				for x := xLo; x <= xHi; x++ {
					if staticCnt[row+x] >= minStatic && filled[row+x] == 0 {
						filled[row+x] = 1
						filledCnt++
					}
				}
			}
		}
	}
	if filledCnt < nHalf/500 || filledCnt > nHalf*35/100 {
		return nil
	}

	// Separable 2D dilation of radius pad (4px at 540p -> 8px at 1080p).
	pad := max(3, hh/135)
	tmpH := make([]uint8, nHalf)
	for y := 0; y < hh; y++ {
		row := y * hw
		acc := 0
		for x := 0; x <= min(hw-1, pad); x++ {
			if filled[row+x] != 0 {
				acc++
			}
		}
		for x := 0; x < hw; x++ {
			if acc > 0 {
				tmpH[row+x] = 1
			}
			if x-pad >= 0 && filled[row+x-pad] != 0 {
				acc--
			}
			if x+pad+1 < hw && filled[row+x+pad+1] != 0 {
				acc++
			}
		}
	}
	dil := make([]uint8, nHalf)
	for x := 0; x < hw; x++ {
		acc := 0
		for y := 0; y <= min(hh-1, pad); y++ {
			if tmpH[y*hw+x] != 0 {
				acc++
			}
		}
		for y := 0; y < hh; y++ {
			if acc > 0 {
				dil[y*hw+x] = 1
			}
			if y-pad >= 0 && tmpH[(y-pad)*hw+x] != 0 {
				acc--
			}
			if y+pad+1 < hh && tmpH[(y+pad+1)*hw+x] != 0 {
				acc++
			}
		}
	}

	// Compute row and column coverage before edge extensions.
	rowSum := make([]int, hh)
	colSum := make([]int, hw)
	for y := 0; y < hh; y++ {
		row := y * hw
		rs := 0
		for x := 0; x < hw; x++ {
			if dil[row+x] != 0 {
				rs++
				colSum[x]++
			}
		}
		rowSum[y] = rs
	}

	// Near-edge wide-band extensions (bottom, top, left, right).
	botMax := -1
	for y := hh - 1; y >= 0; y-- {
		if rowSum[y] >= hw*35/100 {
			botMax = y
			break
		}
	}
	if botMax >= 0 && botMax >= hh*86/100 {
		botMin := botMax
		gap := 0
		for y := botMax - 1; y >= 0; y-- {
			if rowSum[y] >= hw*35/100 {
				botMin = y
				gap = 0
			} else {
				gap++
				if gap > 4 {
					break
				}
			}
		}
		botMin = max(0, botMin-pad)
		if hh-botMin <= hh*35/100 {
			for y := botMin; y < hh; y++ {
				row := y * hw
				for x := 0; x < hw; x++ {
					dil[row+x] = 1
				}
			}
		}
	}

	topMin := -1
	for y := 0; y < hh; y++ {
		if rowSum[y] >= hw*35/100 {
			topMin = y
			break
		}
	}
	if topMin >= 0 && topMin <= hh*14/100 {
		topMax := topMin
		gap := 0
		for y := topMin + 1; y < hh; y++ {
			if rowSum[y] >= hw*35/100 {
				topMax = y
				gap = 0
			} else {
				gap++
				if gap > 4 {
					break
				}
			}
		}
		topMax = min(hh-1, topMax+pad)
		if topMax+1 <= hh*35/100 {
			for y := 0; y <= topMax; y++ {
				row := y * hw
				for x := 0; x < hw; x++ {
					dil[row+x] = 1
				}
			}
		}
	}

	leftMin := -1
	for x := 0; x < hw; x++ {
		if colSum[x] >= hh*35/100 {
			leftMin = x
			break
		}
	}
	if leftMin >= 0 && leftMin <= hw*14/100 {
		leftMax := leftMin
		gap := 0
		for x := leftMin + 1; x < hw; x++ {
			if colSum[x] >= hh*35/100 {
				leftMax = x
				gap = 0
			} else {
				gap++
				if gap > 4 {
					break
				}
			}
		}
		leftMax = min(hw-1, leftMax+pad)
		if leftMax+1 <= hw*35/100 {
			for y := 0; y < hh; y++ {
				row := y * hw
				for x := 0; x <= leftMax; x++ {
					dil[row+x] = 1
				}
			}
		}
	}

	rightMax := -1
	for x := hw - 1; x >= 0; x-- {
		if colSum[x] >= hh*35/100 {
			rightMax = x
			break
		}
	}
	if rightMax >= 0 && rightMax >= hw*86/100 {
		rightMin := rightMax
		gap := 0
		for x := rightMax - 1; x >= 0; x-- {
			if colSum[x] >= hh*35/100 {
				rightMin = x
				gap = 0
			} else {
				gap++
				if gap > 4 {
					break
				}
			}
		}
		rightMin = max(0, rightMin-pad)
		if hw-rightMin <= hw*35/100 {
			for y := 0; y < hh; y++ {
				row := y * hw
				for x := rightMin; x < hw; x++ {
					dil[row+x] = 1
				}
			}
		}
	}

	totalMasked := 0
	for _, v := range dil {
		if v != 0 {
			totalMasked++
		}
	}
	if totalMasked == 0 || totalMasked > nHalf*38/100 {
		return nil
	}
	return dil
}

// refinePairOffset searches around predicted world displacement (predRelX, predRelY),
// where curr's world origin relative to prev is (relX, relY), so prev[x, y] aligns with curr[x - relX, y - relY].
func refinePairOffset(prev, curr rgbFrame, prevHalf, currHalf grayFrame, predRelX, predRelY int, suppressLogos bool, ovlMaskHalf []uint8) (int, int) {
	w, h := prev.W, prev.H
	// Stage 1: Half-res +-10 full-res px => +-5 half-res px
	hw, hh := prevHalf.W, prevHalf.H
	useMask := len(ovlMaskHalf) == hw*hh && hw > 0 && hh > 0
	initHalfX := int(math.Round(float64(predRelX) / 2.0))
	initHalfY := int(math.Round(float64(predRelY) / 2.0))
	bestHalfX := initHalfX
	bestHalfY := initHalfY
	bestHalfMAD := 1e9
	halfRange := 5
	for oy := -halfRange; oy <= halfRange; oy++ {
		for ox := -halfRange; ox <= halfRange; ox++ {
			candRelX := initHalfX + ox
			candRelY := initHalfY + oy
			// In evaluateShiftMAD: prev[x, y] vs curr[x + dx, y + dy]. Here curr[x - relX, y - relY] => dx = -relX
			var ev shiftEval
			if useMask {
				ev = evaluateShiftMADMasked(prevHalf, currHalf, -candRelX, -candRelY, suppressLogos, ovlMaskHalf)
			} else {
				ev = evaluateShiftMAD(prevHalf, currHalf, -candRelX, -candRelY, suppressLogos)
			}
			if ev.overlapFrac >= 0.15 && ev.mad < bestHalfMAD {
				bestHalfMAD = ev.mad
				bestHalfX = candRelX
				bestHalfY = candRelY
			}
		}
	}

	// Update base center from half-res winner
	centerX := bestHalfX * 2
	centerY := bestHalfY * 2
	// Stage 2: Full-res +-4 px on strided interior pixels (step 3x3 for speed & precision)
	bestX, bestY := centerX, centerY
	bestMAD := 1e9
	mrgX := max(8, w*4/100)
	mrgY := max(8, h*4/100)
	lx := w * 18 / 100
	ly := h * 13 / 100

	for oy := -4; oy <= 4; oy++ {
		for ox := -4; ox <= 4; ox++ {
			rx := centerX + ox
			ry := centerY + oy
			dx := -rx
			dy := -ry
			x0 := max(mrgX, mrgX-dx)
			x1 := min(w-mrgX, w-mrgX-dx)
			y0 := max(mrgY, mrgY-dy)
			y1 := min(h-mrgY, h-mrgY-dy)
			if x1-x0 < w*30/100 || y1-y0 < h*30/100 {
				continue
			}
			var sum int64
			var cnt int64
			for y := y0; y < y1; y += 3 {
				cy := y + dy
				inCornerPY := suppressLogos && (y < ly || y >= h-ly)
				inCornerCY := suppressLogos && (cy < ly || cy >= h-ly)
				pRow := y * w * 3
				cRow := cy * w * 3
				my := min(hh-1, y/2)
				cmy := min(hh-1, cy/2)
				for x := x0; x < x1; x += 3 {
					cx := x + dx
					if inCornerPY && (x < lx || x >= w-lx) {
						continue
					}
					if inCornerCY && (cx < lx || cx >= w-lx) {
						continue
					}
					if useMask {
						mx := min(hw-1, x/2)
						cmx := min(hw-1, cx/2)
						if ovlMaskHalf[my*hw+mx] != 0 || ovlMaskHalf[cmy*hw+cmx] != 0 {
							continue
						}
					}
					pOff := pRow + x*3
					cOff := cRow + cx*3
					dr := int(prev.Data[pOff]) - int(curr.Data[cOff])
					dg := int(prev.Data[pOff+1]) - int(curr.Data[cOff+1])
					db := int(prev.Data[pOff+2]) - int(curr.Data[cOff+2])
					if dr < 0 {
						dr = -dr
					}
					if dg < 0 {
						dg = -dg
					}
					if db < 0 {
						db = -db
					}
					sum += int64(dr + dg + db)
					cnt++
				}
			}
			if cnt > 0 {
				m := float64(sum) / float64(cnt)
				if m < bestMAD {
					bestMAD = m
					bestX = rx
					bestY = ry
				}
			}
		}
	}
	if hw == 0 || hh == 0 {
		return predRelX, predRelY
	}
	return bestX, bestY
}

// blendStitchKeyframes feather-blends keyframes onto a panorama canvas, suppressing
// static overlay pixels whenever clean overlapping frames exist and falling back to
// the single best-interior frame otherwise.
func blendStitchKeyframes(
	keyFrames []rgbFrame,
	posX, posY []int,
	suppressLogos, autoCrop bool,
	ovlMaskHalf []uint8,
) (*image.NRGBA, int, int, int, int) {
	mCount := len(keyFrames)
	fw, fh := keyFrames[0].W, keyFrames[0].H
	minX, minY := posX[0], posY[0]
	maxX, maxY := posX[0]+fw, posY[0]+fh
	for j := 1; j < mCount; j++ {
		if posX[j] < minX {
			minX = posX[j]
		}
		if posY[j] < minY {
			minY = posY[j]
		}
		if posX[j]+fw > maxX {
			maxX = posX[j] + fw
		}
		if posY[j]+fh > maxY {
			maxY = posY[j] + fh
		}
	}
	canvasW := maxX - minX
	canvasH := maxY - minY

	hw, hh := fw/2, fh/2
	var ovlMaskFull []uint8
	if len(ovlMaskHalf) == hw*hh && hw > 0 && hh > 0 {
		ovlMaskFull = make([]uint8, fw*fh)
		for y := 0; y < fh; y++ {
			my := min(hh-1, y/2)
			mRow := my * hw
			dRow := y * fw
			for x := 0; x < fw; x++ {
				ovlMaskFull[dRow+x] = ovlMaskHalf[mRow+min(hw-1, x/2)]
			}
		}
	}

	// Feather-blend frames onto float32 canvas in disjoint horizontal row stripes (race-free, deterministic order)
	accR := make([]float32, canvasW*canvasH)
	accG := make([]float32, canvasW*canvasH)
	accB := make([]float32, canvasW*canvasH)
	accW := make([]float32, canvasW*canvasH)
	var fbScore []int32
	var fbRGB []uint8
	if ovlMaskFull != nil {
		fbScore = make([]int32, canvasW*canvasH)
		fbRGB = make([]uint8, canvasW*canvasH*3)
	}
	blendMask := buildBlendWeightMask(fw, fh, suppressLogos)

	parallelRows(canvasH, 256, func(yStart, yEnd int) {
		for j := 0; j < mCount; j++ {
			ox := posX[j] - minX
			oy := posY[j] - minY
			ry0 := max(yStart, oy)
			ry1 := min(yEnd, oy+fh)
			if ry0 >= ry1 {
				continue
			}
			fData := keyFrames[j].Data
			for cy := ry0; cy < ry1; cy++ {
				fy := cy - oy
				cRow := cy*canvasW + ox
				fRow := fy * fw
				edgeY := min(fy+1, fh-fy)
				for x := 0; x < fw; x++ {
					fIdx := fRow + x
					fOff := fIdx * 3
					cIdx := cRow + x
					if ovlMaskFull == nil || ovlMaskFull[fIdx] == 0 {
						wVal := blendMask[fIdx]
						accR[cIdx] += float32(fData[fOff]) * wVal
						accG[cIdx] += float32(fData[fOff+1]) * wVal
						accB[cIdx] += float32(fData[fOff+2]) * wVal
						accW[cIdx] += wVal
					} else {
						sc := int32(min(min(x+1, fw-x), edgeY))
						if sc > fbScore[cIdx] {
							fbScore[cIdx] = sc
							dst := cIdx * 3
							fbRGB[dst] = fData[fOff]
							fbRGB[dst+1] = fData[fOff+1]
							fbRGB[dst+2] = fData[fOff+2]
						}
					}
				}
			}
		}
	})

	cropL, cropT, cropR, cropB := 0, 0, canvasW, canvasH
	if autoCrop {
		// Trim minor-axis frame jitter first so outer empty triangles don't eat major-axis span.
		spanX := absInt(posX[mCount-1] - posX[0])
		spanY := absInt(posY[mCount-1] - posY[0])
		if spanY >= spanX {
			safeL, safeR := 0, canvasW
			for j := 0; j < mCount; j++ {
				ox := posX[j] - minX
				if ox > safeL {
					safeL = ox
				}
				if ox+fw < safeR {
					safeR = ox + fw
				}
			}
			if safeR-safeL >= 64 && safeL < canvasW/3 && canvasW-safeR < canvasW/3 {
				cropL, cropR = safeL, safeR
			}
		} else {
			safeT, safeB := 0, canvasH
			for j := 0; j < mCount; j++ {
				oy := posY[j] - minY
				if oy > safeT {
					safeT = oy
				}
				if oy+fh < safeB {
					safeB = oy + fh
				}
			}
			if safeB-safeT >= 64 && safeT < canvasH/3 && canvasH-safeB < canvasH/3 {
				cropT, cropB = safeT, safeB
			}
		}

		rowValid := func(y int) bool {
			row := y * canvasW
			for x := cropL; x < cropR; x++ {
				idx := row + x
				if accW[idx] <= 0 && (fbScore == nil || fbScore[idx] <= 0) {
					return false
				}
			}
			return true
		}
		colValid := func(x int) bool {
			for y := cropT; y < cropB; y++ {
				idx := y*canvasW + x
				if accW[idx] <= 0 && (fbScore == nil || fbScore[idx] <= 0) {
					return false
				}
			}
			return true
		}
		maxTrimY := canvasH / 3
		maxTrimX := canvasW / 3
		for cropT < maxTrimY && cropB-cropT > 64 && !rowValid(cropT) {
			cropT++
		}
		for canvasH-cropB < maxTrimY && cropB-cropT > 64 && !rowValid(cropB-1) {
			cropB--
		}
		for cropL < maxTrimX && cropR-cropL > 64 && !colValid(cropL) {
			cropL++
		}
		for canvasW-cropR < maxTrimX && cropR-cropL > 64 && !colValid(cropR-1) {
			cropR--
		}
	}

	outW := cropR - cropL
	outH := cropB - cropT
	stitched := image.NewNRGBA(image.Rect(0, 0, outW, outH))
	parallelRows(outH, 256, func(yStart, yEnd int) {
		for y := yStart; y < yEnd; y++ {
			srcRow := (cropT + y) * canvasW
			dstRow := y * stitched.Stride
			for x := 0; x < outW; x++ {
				idx := srcRow + cropL + x
				wVal := accW[idx]
				dOff := dstRow + x*4
				if wVal > 0 {
					invW := float32(1.0) / wVal
					r := int(accR[idx]*invW + 0.5)
					g := int(accG[idx]*invW + 0.5)
					b := int(accB[idx]*invW + 0.5)
					stitched.Pix[dOff] = uint8(min(255, max(0, r)))
					stitched.Pix[dOff+1] = uint8(min(255, max(0, g)))
					stitched.Pix[dOff+2] = uint8(min(255, max(0, b)))
					stitched.Pix[dOff+3] = 255
				} else if fbScore != nil && fbScore[idx] > 0 {
					sOff := idx * 3
					stitched.Pix[dOff] = fbRGB[sOff]
					stitched.Pix[dOff+1] = fbRGB[sOff+1]
					stitched.Pix[dOff+2] = fbRGB[sOff+2]
					stitched.Pix[dOff+3] = 255
				} else {
					stitched.Pix[dOff+3] = 255
				}
			}
		}
	})
	return stitched, canvasW, canvasH, outW, outH
}

func buildBlendWeightMask(w, h int, suppressLogos bool) []float32 {
	mask := make([]float32, w*h)
	ramp := float64(min(48, min(w, h)/6))
	if ramp < 4 {
		ramp = 4
	}
	invRamp := 0.96 / ramp
	wxTable := make([]float64, w)
	for x := 0; x < w; x++ {
		dx := float64(min(x+1, w-x))
		if dx < ramp {
			wxTable[x] = 0.04 + dx*invRamp
		} else {
			wxTable[x] = 1.0
		}
	}
	wyTable := make([]float64, h)
	for y := 0; y < h; y++ {
		dy := float64(min(y+1, h-y))
		if dy < ramp {
			wyTable[y] = 0.04 + dy*invRamp
		} else {
			wyTable[y] = 1.0
		}
	}
	for y := 0; y < h; y++ {
		wy := wyTable[y]
		row := y * w
		for x := 0; x < w; x++ {
			wt := wxTable[x] * wy
			if suppressLogos {
				wt *= cornerLogoFactor(x, y, w, h, 0.001)
			}
			mask[row+x] = float32(wt)
		}
	}
	return mask
}

// ExportStitch combines a scrolling camera cut [startSec, endSec] into one seamless panorama image.
func buildStitchPostFilter(preset, upscaleMethod string, outW, outH, targetW, targetH int) string {
	var parts []string
	if targetW > 0 && targetH > 0 && (targetW != outW || targetH != outH) {
		parts = append(parts, fmt.Sprintf("scale=w=%d:h=%d:flags=%s", targetW, targetH, ffmpegScaleFlagsForMethod(upscaleMethod)))
	}
	if preset == "sharp_deblock" {
		parts = append(parts, "cas=strength=0.30")
	}
	return strings.Join(parts, ",")
}

func ExportStitch(
	baseDir string,
	probe MediaProbe,
	cfg StudioConfig,
	channel, event string,
	startSec, endSec float64,
	sampleFPS float64,
	deintMode, preset, fmtName string,
	crop map[string]any,
	burnSubtitles, suppressLogos, autoCrop, copyClipboard bool,
	outDirOverride, folderStructure, capturedAt, sceneNote, sceneTagsRaw string,
	sceneTagsList []string,
	embedMetadataPtr, includeScenePtr *bool,
) (map[string]any, error) {
	return exportStitchInternal(
		baseDir, probe, cfg, channel, event, startSec, endSec, sampleFPS,
		deintMode, preset, fmtName, crop, burnSubtitles, suppressLogos, autoCrop, copyClipboard,
		outDirOverride, folderStructure, capturedAt, sceneNote, sceneTagsRaw,
		sceneTagsList, embedMetadataPtr, includeScenePtr, false,
	)
}

func exportStitchInternal(
	baseDir string,
	probe MediaProbe,
	cfg StudioConfig,
	channel, event string,
	startSec, endSec float64,
	sampleFPS float64,
	deintMode, preset, fmtName string,
	crop map[string]any,
	burnSubtitles, suppressLogos, autoCrop, copyClipboard bool,
	outDirOverride, folderStructure, capturedAt, sceneNote, sceneTagsRaw string,
	sceneTagsList []string,
	embedMetadataPtr, includeScenePtr *bool,
	deferAI bool,
) (map[string]any, error) {
	t0 := time.Now()
	if preset == "" {
		preset = cfg.CapturePreset
	}
	if preset == "" {
		preset = "anime_ai"
	}
	if deintMode == "" {
		deintMode = "bwdif30"
	}
	if fmtName == "" {
		fmtName = "png"
	}
	if sampleFPS < 4 {
		sampleFPS = 12
	} else if sampleFPS > 30 {
		sampleFPS = 30
	}

	dur := math.Max(0.05, probe.Duration)
	if startSec < 0 {
		startSec = 0
	}
	if endSec <= startSec || endSec > dur {
		endSec = dur
	}
	if endSec-startSec < 0.25 {
		return nil, fmt.Errorf("選択範囲が短すぎます (%.2fs)", endSec-startSec)
	}

	dispW := max(64, probe.DisplayWidth)
	dispH := max(64, probe.DisplayHeight)
	cropBox := NormalizeCrop(crop, dispW, dispH)
	frameDispW, frameDispH := dispW, dispH
	if cropBox != nil {
		frameDispW, frameDispH = cropBox.W, cropBox.H
	}

	// Pass 1: Fast grayscale trajectory at ~480px width
	p1W := min(480, frameDispW)
	if p1W%2 == 1 {
		p1W++
	}
	p1H := max(64, int(math.Round(float64(p1W)*float64(frameDispH)/float64(frameDispW))))
	if p1H%2 == 1 {
		p1H++
	}
	p1Frames, err := extractGrayFramesPGM(probe, startSec, endSec, p1W, p1H, sampleFPS, deintMode, cropBox)
	if err != nil {
		return nil, err
	}
	if len(p1Frames) < 2 {
		return nil, fmt.Errorf("パノラマ結合に必要なフレーム数に満たしません")
	}

	fftW := nextPow2(p1W)
	fftH := nextPow2(p1H)
	colScratch := make([]complex128, max(fftW, fftH))
	fftWeights := buildFFTWindowWeights(p1W, p1H, suppressLogos)
	surfScratch := make([]complex128, fftW*fftH)
	peakScratch := make([]peakCand, 0, 256)
	prevFFT := make([]complex128, fftW*fftH)
	lastRawFFT := make([]complex128, fftW*fftH)
	currFFT := make([]complex128, fftW*fftH)

	nP1 := len(p1Frames)
	worldX := make([]float64, nP1)
	worldY := make([]float64, nP1)
	stepOK := make([]bool, nP1)
	stepOK[0] = true

	scaleX := float64(frameDispW) / float64(p1W)
	scaleY := float64(frameDispH) / float64(p1H)

	type rigidComp struct {
		start int
		end   int
	}
	var comps []rigidComp
	compStart := 0
	compEnd := 0
	prevIdx := 0
	prepareFFTWindowedGrayInto(p1Frames[0], fftW, fftH, fftWeights, prevFFT, colScratch)
	copy(lastRawFFT, prevFFT)
	failRun := 0
	var hintDX, hintDY int
	hasHint := false

	for i := 1; i < nP1; i++ {
		prepareFFTWindowedGrayInto(p1Frames[i], fftW, fftH, fftWeights, currFFT, colScratch)
		sdx, sdy, _, rigid := estimateShiftPhaseCorrWithScratch(
			p1Frames[prevIdx], p1Frames[i], prevFFT, currFFT, fftW, fftH,
			suppressLogos, hintDX, hintDY, hasHint, colScratch, surfScratch, peakScratch,
		)
		if rigid {
			worldX[i] = worldX[prevIdx] - sdx*scaleX
			worldY[i] = worldY[prevIdx] - sdy*scaleY
			stepOK[i] = true
			prevIdx = i
			prevFFT, currFFT = currFFT, prevFFT
			copy(lastRawFFT, prevFFT)
			compEnd = i
			failRun = 0
			if math.Hypot(sdx, sdy) >= 1.0 {
				hintDX = int(math.Round(sdx))
				hintDY = int(math.Round(sdy))
				hasHint = true
			}
			continue
		}

		failRun++
		if failRun == 1 {
			// Hold previous anchor for 1 frame in case of brief flash/occlusion
			worldX[i] = worldX[prevIdx]
			worldY[i] = worldY[prevIdx]
			lastRawFFT, currFFT = currFFT, lastRawFFT
			continue
		}

		// >= 2 consecutive rigid failures => scene cut. Close previous component and anchor a new one.
		comps = append(comps, rigidComp{start: compStart, end: compEnd})
		sdx2, sdy2, _, rigid2 := estimateShiftPhaseCorrWithScratch(
			p1Frames[i-1], p1Frames[i], lastRawFFT, currFFT, fftW, fftH,
			suppressLogos, 0, 0, false, colScratch, surfScratch, peakScratch,
		)
		hasHint = false
		if rigid2 {
			compStart = i - 1
			compEnd = i
			worldX[i-1] = 0
			worldY[i-1] = 0
			stepOK[i-1] = true
			worldX[i] = -sdx2 * scaleX
			worldY[i] = -sdy2 * scaleY
			stepOK[i] = true
			if math.Hypot(sdx2, sdy2) >= 1.0 {
				hintDX = int(math.Round(sdx2))
				hintDY = int(math.Round(sdy2))
				hasHint = true
			}
		} else {
			compStart = i
			compEnd = i
			worldX[i] = 0
			worldY[i] = 0
			stepOK[i] = true
		}
		prevIdx = i
		prevFFT, currFFT = currFFT, prevFFT
		copy(lastRawFFT, prevFFT)
		failRun = 0
	}
	comps = append(comps, rigidComp{start: compStart, end: compEnd})

	bestComp := comps[0]
	bestCompTravel := -1.0
	for _, c := range comps {
		travel := math.Hypot(worldX[c.end]-worldX[c.start], worldY[c.end]-worldY[c.start])
		if travel > bestCompTravel {
			bestCompTravel = travel
			bestComp = c
		}
	}

	// Collect valid frame indices within bestComp and trim leading/trailing static frames
	var validCompIdx []int
	for i := bestComp.start; i <= bestComp.end; i++ {
		if stepOK[i] {
			validCompIdx = append(validCompIdx, i)
		}
	}
	if len(validCompIdx) < 2 {
		return nil, fmt.Errorf("パノラマ結合に必要な連続フレームが不足しています")
	}
	vStart := 0
	vEnd := len(validCompIdx) - 1
	for vStart < vEnd && math.Hypot(worldX[validCompIdx[vStart+1]]-worldX[validCompIdx[vStart]], worldY[validCompIdx[vStart+1]]-worldY[validCompIdx[vStart]]) < 1.5 {
		vStart++
	}
	for vEnd > vStart && math.Hypot(worldX[validCompIdx[vEnd]]-worldX[validCompIdx[vEnd-1]], worldY[validCompIdx[vEnd]]-worldY[validCompIdx[vEnd-1]]) < 1.5 {
		vEnd--
	}
	if vEnd <= vStart {
		vStart = 0
		vEnd = len(validCompIdx) - 1
	}

	// Keyframe selection (~14% minDim step -> ~86% overlap, capped at 48)
	minStepPx := math.Max(48.0, 0.14*float64(min(frameDispW, frameDispH)))
	var keyIndices []int
	firstK := validCompIdx[vStart]
	lastK := validCompIdx[vEnd]
	keyIndices = append(keyIndices, firstK)
	lastKX, lastKY := worldX[firstK], worldY[firstK]
	for p := vStart + 1; p < vEnd; p++ {
		idx := validCompIdx[p]
		if math.Hypot(worldX[idx]-lastKX, worldY[idx]-lastKY) >= minStepPx {
			keyIndices = append(keyIndices, idx)
			lastKX, lastKY = worldX[idx], worldY[idx]
		}
	}
	if keyIndices[len(keyIndices)-1] != lastK {
		keyIndices = append(keyIndices, lastK)
	}
	if len(keyIndices) > 48 {
		var sampled []int
		for j := 0; j < 47; j++ {
			pos := int(math.Round(float64(j) * float64(len(keyIndices)-1) / 47.0))
			if len(sampled) == 0 || sampled[len(sampled)-1] != keyIndices[pos] {
				sampled = append(sampled, keyIndices[pos])
			}
		}
		if sampled[len(sampled)-1] != keyIndices[len(keyIndices)-1] {
			sampled = append(sampled, keyIndices[len(keyIndices)-1])
		}
		keyIndices = sampled
	}

	if len(keyIndices) < 2 {
		return nil, fmt.Errorf("スクロール移動量が小さすぎるためパノラマ結合できません")
	}

	// Pass 2: Extract full-res keyframes in a single FFmpeg pipe pass
	keyFrames, err := extractFullResKeyframesPPM(
		probe, startSec, endSec, sampleFPS, deintMode,
		keyIndices, cropBox, burnSubtitles, preset,
	)
	if err != nil {
		return nil, err
	}
	mCount := min(len(keyFrames), len(keyIndices))
	keyFrames = keyFrames[:mCount]
	keyIndices = keyIndices[:mCount]

	fw, fh := keyFrames[0].W, keyFrames[0].H
	posX := make([]int, mCount)
	posY := make([]int, mCount)
	halfFrames := make([]grayFrame, mCount)
	parallelRows(mCount, 2, func(s, e int) {
		for j := s; j < e; j++ {
			halfFrames[j] = rgbToDownsampledGray(keyFrames[j], 2)
		}
	})
	predRelX := make([]int, mCount)
	predRelY := make([]int, mCount)
	for j := 1; j < mCount; j++ {
		predRelX[j] = int(math.Round(worldX[keyIndices[j]] - worldX[keyIndices[j-1]]))
		predRelY[j] = int(math.Round(worldY[keyIndices[j]] - worldY[keyIndices[j-1]]))
	}
	ovlMaskHalf := detectShotStaticOverlayMaskHalf(keyFrames, predRelX, predRelY)

	relDX := make([]int, mCount)
	relDY := make([]int, mCount)
	if mCount > 1 {
		parallelRows(mCount-1, 2, func(s, e int) {
			for k := s; k < e; k++ {
				j := k + 1
				relDX[j], relDY[j] = refinePairOffset(keyFrames[j-1], keyFrames[j], halfFrames[j-1], halfFrames[j], predRelX[j], predRelY[j], suppressLogos, ovlMaskHalf)
			}
		})
	}
	for j := 1; j < mCount; j++ {
		posX[j] = posX[j-1] + relDX[j]
		posY[j] = posY[j-1] + relDY[j]
	}

	minX, minY := posX[0], posY[0]
	maxX, maxY := posX[0]+fw, posY[0]+fh
	for j := 1; j < mCount; j++ {
		if posX[j] < minX {
			minX = posX[j]
		}
		if posY[j] < minY {
			minY = posY[j]
		}
		if posX[j]+fw > maxX {
			maxX = posX[j] + fw
		}
		if posY[j]+fh > maxY {
			maxY = posY[j] + fh
		}
	}

	canvasW := maxX - minX
	canvasH := maxY - minY
	const maxCanvasDim = 12000
	if canvasW > maxCanvasDim || canvasH > maxCanvasDim || canvasW <= 0 || canvasH <= 0 {
		return nil, fmt.Errorf("パノラマサイズが大きすぎます (%dx%d, 上限 %dpx)", canvasW, canvasH, maxCanvasDim)
	}

	logMsg("[stitch] start=%.2f end=%.2f nP1=%d comps=%v keyIdx=%v gotPPM=%d posX=%v posY=%v canvas=%dx%d ovlMasked=%v",
		startSec, endSec, nP1, comps, keyIndices, len(keyFrames), posX, posY, canvasW, canvasH, ovlMaskHalf != nil)

	stitched, _, _, outW, outH := blendStitchKeyframes(keyFrames, posX, posY, suppressLogos, autoCrop, ovlMaskHalf)

	ext, encArgs := formatStillExtAndArgs(fmtName)
	upscaleEnabled := cfg.StitchUpscale
	upscaleScale := NormalizeUpscaleScale(cfg.UpscaleScale)
	upscaleMethod := NormalizeUpscaleMethod(cfg.UpscaleMethod)
	targetW, targetH := calcUpscaleDimsWithMax(outW, outH, upscaleEnabled, upscaleScale, 12000)
	wantAI := preset == "anime_ai" || preset == "live_ai" || (upscaleEnabled && IsRealESRGANUpscaleMethod(upscaleMethod))
	useAI := wantAI && max(outW, outH) <= 5000
	vf := buildStitchPostFilter(preset, upscaleMethod, outW, outH, targetW, targetH)

	rawPNG, err := encodePNGFast(stitched)
	if err != nil {
		return nil, err
	}
	var decImg image.Image = stitched
	workPNG := ""
	needPost := useAI || vf != ""
	var tmpWorkDir string
	if needPost || ext != "png" {
		tmpWorkDir, err = os.MkdirTemp(cfg.TempDir, "tvtstitch_")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(tmpWorkDir)
		workPNG = filepath.Join(tmpWorkDir, "stitched.png")
		if err := os.WriteFile(workPNG, rawPNG, 0644); err != nil {
			return nil, err
		}
	}
	ranExternal := false
	if useAI {
		aiPNG := filepath.Join(tmpWorkDir, "stitched_ai.png")
		if runVulkanESRGANWithMethod(baseDir, workPNG, aiPNG, preset, upscaleMethod, upscaleEnabled, targetW, targetH) {
			workPNG = aiPNG
			ranExternal = true
		} else {
			useAI = false
		}
	}
	if !useAI && vf != "" {
		postPNG := filepath.Join(tmpWorkDir, "stitched_post.png")
		if err := runFFmpeg("-i", workPNG, "-vf", vf, "-c:v", "png", "-compression_level", "1", postPNG); err == nil {
			workPNG = postPNG
			ranExternal = true
		}
	}
	if ranExternal {
		rawPNG, err = os.ReadFile(workPNG)
		if err != nil {
			return nil, err
		}
		decImg, _, err = image.Decode(bytes.NewReader(rawPNG))
		if err != nil {
			return nil, err
		}
		outW, outH = decImg.Bounds().Dx(), decImg.Bounds().Dy()
	}

	useEmbed := cfg.EmbedSearchMetadata
	if embedMetadataPtr != nil {
		useEmbed = *embedMetadataPtr
	}
	useSceneFn := cfg.IncludeSceneInFilename
	if includeScenePtr != nil {
		useSceneFn = *includeScenePtr
	}
	userTags := append([]string{}, sceneTagsList...)
	if sceneTagsRaw != "" {
		userTags = append(userTags, splitSceneTags(sceneTagsRaw)...)
	}

	dt := ResolveCaptureDateTime(capturedAt, &startSec, dur)
	rangeText := fmt.Sprintf("%.2fs-%.2fs", startSec, endSec)
	dir, _ := classifyScrollDirection(float64(posX[mCount-1]), float64(posY[mCount-1]))
	sceneInfo := AnalyzeStillScene(decImg, cropBox != nil, preset, false, event, "パノラマ結合")
	sceneInfo.CutType = "パノラマ結合"

	var metaVal *StillMetadata
	if useEmbed {
		m := BuildStillMetadata(channel, event, dt, outW, outH, &sceneInfo, sceneNote, userTags, &startSec, false, rangeText)
		metaVal = &m
	}

	sceneTok := SanitizeFilename("パノラマ結合")
	fnTag := buildSceneFilenameTag(cfg, folderStructure, event, channel, sceneTok, useSceneFn)
	outDir := strings.TrimSpace(outDirOverride)
	if outDir == "" {
		outDir = cfg.StillOutputDir
	}
	outPath, err := BuildOutputPath(outDir, ext, channel, event, fnTag, nil, folderStructure, &cfg, sceneTok)
	if err != nil {
		return nil, err
	}

	stageFinal := deferAI && metaVal != nil
	diskPath := outPath
	if stageFinal {
		diskPath = withTempPrefix(outPath)
	}
	if err := writeStillOutputFile(diskPath, ext, workPNG, rawPNG, encArgs, metaVal); err != nil {
		return nil, err
	}

	copied := false
	if copyClipboard {
		nrgba := image.NewNRGBA(decImg.Bounds())
		draw.Draw(nrgba, nrgba.Bounds(), decImg, decImg.Bounds().Min, draw.Src)
		copied = CopyImageToClipboard(nrgba)
	}

	stOut, _ := os.Stat(diskPath)
	var sz int64
	if stOut != nil {
		sz = stOut.Size()
	}
	progDir, epDir := ParseProgramAndEpisode(event, channel)
	cutTags := []string{}
	metaText := ""
	if metaVal != nil {
		cutTags = metaVal.CutTags
		metaText = metaVal.Description
	}

	res := map[string]any{
		"ok":               true,
		"kind":             "image",
		"isAnimated":       false,
		"path":             outPath,
		"paths":            []string{outPath},
		"folder":           filepath.Dir(outPath),
		"program":          progDir,
		"episode":          epDir,
		"filename":         filepath.Base(outPath),
		"width":            outW,
		"height":           outH,
		"sizeBytes":        sz,
		"preset":           preset,
		"keyframes":        mCount,
		"direction":        dir,
		"usedAI":           useAI,
		"clipboardCopied":  copied,
		"copied":           copied,
		"metadataEmbedded": metaVal != nil,
		"metadataText":     metaText,
		"capturedAt":       dt.Format("2006-01-02 15:04:05"),
		"sceneTags":        cutTags,
		"sceneCut":         "パノラマ結合",
		"elapsedSec":       math.Round(time.Since(t0).Seconds()*1000) / 1000,
	}
	if stageFinal {
		res["_stagedPaths"] = []string{outPath}
	}
	if metaVal != nil {
		tVal := startSec
		res["_aiJob"] = AIEnrichJob{
			FilePath:       outPath,
			Ext:            ext,
			Channel:        channel,
			Event:          event,
			DT:             metaVal.DT,
			Width:          outW,
			Height:         outH,
			CutType:        "パノラマ結合",
			SceneNote:      sceneNote,
			RangeText:      rangeText,
			BaseVisualTags: append([]string{}, sceneInfo.VisualTags...),
			UserTags:       append([]string{}, userTags...),
			TimeSec:        &tVal,
			StagedTemp:     stageFinal,
		}
	}
	return res, nil
}

package main

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync"
)

var errMPEG2Unsupported = errors.New("mpeg2 stream feature unsupported by pure-Go decoder")

type mpeg2YUVFrame struct {
	w, h        int // coded dimensions (multiple of 16)
	cw, ch      int // coded chroma dimensions (w/2, h/2)
	dispW, dispH int // display dimensions (e.g. 1440x1080 while coded is 1440x1088)
	y, u, v     []byte
	ptsSec      float64
	hasPTS      bool
	tff         bool
}

var mpeg2FramePool sync.Pool

func getMPEG2Frame(w, h int) *mpeg2YUVFrame {
	cw, ch := w/2, h/2
	ySz := w * h
	cSz := cw * ch
	if p := mpeg2FramePool.Get(); p != nil {
		f := p.(*mpeg2YUVFrame)
		if cap(f.y) >= ySz && cap(f.u) >= cSz && cap(f.v) >= cSz {
			f.w, f.h, f.cw, f.ch = w, h, cw, ch
			f.y = f.y[:ySz]
			f.u = f.u[:cSz]
			f.v = f.v[:cSz]
			f.hasPTS = false
			f.tff = false
			return f
		}
	}
	return &mpeg2YUVFrame{
		w: w, h: h, cw: cw, ch: ch,
		y: make([]byte, ySz),
		u: make([]byte, cSz),
		v: make([]byte, cSz),
	}
}

func putMPEG2Frame(f *mpeg2YUVFrame) {
	if f != nil && cap(f.y) <= 4*1024*1024 {
		mpeg2FramePool.Put(f)
	}
}

type mpeg2BitReader struct {
	data []byte
	pos  int
	buf  uint64
	bits int
}

func newMPEG2BitReader(data []byte) mpeg2BitReader {
	br := mpeg2BitReader{data: data}
	br.fill()
	return br
}

func (br *mpeg2BitReader) fill() {
	for br.bits <= 56 && br.pos < len(br.data) {
		br.buf |= uint64(br.data[br.pos]) << uint(56-br.bits)
		br.bits += 8
		br.pos++
	}
}

func (br *mpeg2BitReader) bitsLeft() int {
	return br.bits + (len(br.data)-br.pos)*8
}

func (br *mpeg2BitReader) peek(n int) uint32 {
	if br.bits < n {
		br.fill()
	}
	return uint32(br.buf >> uint(64-n))
}

func (br *mpeg2BitReader) drop(n int) {
	br.buf <<= uint(n)
	br.bits -= n
}

func (br *mpeg2BitReader) read(n int) uint32 {
	v := br.peek(n)
	br.drop(n)
	return v
}

func (br *mpeg2BitReader) readBit() uint32 {
	if br.bits == 0 {
		br.fill()
	}
	v := uint32(br.buf >> 63)
	br.buf <<= 1
	br.bits--
	return v
}

func (br *mpeg2BitReader) decodeVLC(lut []vlcLUTEntry, maxBits int) (int16, bool) {
	if br.bits < maxBits {
		br.fill()
	}
	code := int(br.buf >> uint(64-maxBits))
	e := lut[code]
	if e.bits == 0 || int(e.bits) > br.bitsLeft() {
		return 0, false
	}
	br.drop(int(e.bits))
	return e.val, true
}

func (br *mpeg2BitReader) decodeAC(prim *[1024]acLUTEntry, sec [][128]acLUTEntry) (run uint8, level int16, ok bool) {
	if br.bits < 17 {
		br.fill()
	}
	pIdx := int(br.buf >> 54)
	e := prim[pIdx]
	if e.bits == 0 {
		return 0, 0, false
	}
	if e.bits == 0xFF {
		sIdx := int(e.run)
		rem := int((br.buf >> 47) & 0x7F)
		e = sec[sIdx][rem]
		if e.bits == 0 || int(e.bits) > br.bitsLeft() {
			return 0, 0, false
		}
		br.drop(int(e.bits))
		return e.run, e.level, true
	}
	if int(e.bits) > br.bitsLeft() {
		return 0, 0, false
	}
	br.drop(int(e.bits))
	return e.run, e.level, true
}

type mpeg2SeqState struct {
	w, h       int
	mbW, mbH   int
	chromaFmt  int
	progSeq    bool
	frameStep  float64
	intraQM    [64]int32
	nonIntraQM [64]int32
	valid      bool
}

type mpeg2PicHeader struct {
	picType        int // 1=I, 2=P, 3=B
	tempRef        int
	fCode          [2][2]int
	intraDCPrec    int
	picStruct      int
	tff            bool
	framePredFDCT  bool
	concealMV      bool
	qScaleType     int
	intraVLCFmt    int
	altScan        int
	rff            bool
	progFrame      bool
	seq            mpeg2SeqState
	sliceRanges    []mpeg2SliceRange
	ptsSec         float64
	hasPTS         bool
	fwdRefIdx      int
	bwdRefIdx      int
	dispOrderIdx   int
	needed         bool
}

type mpeg2SliceRange struct {
	mbY   int
	start int
	end   int
}

type mpeg2SC struct {
	off  int
	code byte
}

func scanAllStartCodes(es []byte) []mpeg2SC {
	var out []mpeg2SC
	n := len(es)
	for i := 0; i+3 < n; i++ {
		if es[i] == 0x00 && es[i+1] == 0x00 && es[i+2] == 0x01 {
			c := es[i+3]
			if c == 0x00 || c == 0xB3 || c == 0xB5 || c == 0xB8 || (c >= 0x01 && c <= 0xAF) {
				out = append(out, mpeg2SC{off: i, code: c})
			}
			i += 2
		}
	}
	return out
}

func parseMPEG2QuantMatrix(br *mpeg2BitReader, dst *[64]int32) bool {
	if br.bitsLeft() < 64*8 {
		return false
	}
	for i := 0; i < 64; i++ {
		dst[mpeg2ScanZigzag[i]] = int32(br.read(8))
	}
	return true
}

func parseMPEG2Pictures(stream mpeg2ExtractedStream) ([]mpeg2PicHeader, []int, error) {
	es := stream.es
	scs := scanAllStartCodes(es)
	if len(scs) == 0 {
		return nil, nil, errMPEG2Unsupported
	}
	var seq mpeg2SeqState
	seq.intraQM = mpeg2DefaultIntraQM
	seq.nonIntraQM = mpeg2DefaultNonIntraQM

	var pics []mpeg2PicHeader
	curIdx := -1
	markIdx := 0

	for si, sc := range scs {
		nextOff := len(es)
		if si+1 < len(scs) {
			nextOff = scs[si+1].off
		}
		if sc.off+4 > nextOff {
			continue
		}
		payload := es[sc.off+4 : nextOff]
		switch sc.code {
		case 0xB3: // sequence_header
			br := newMPEG2BitReader(payload)
			if br.bitsLeft() < 64 {
				return nil, nil, errMPEG2Unsupported
			}
			w := int(br.read(12))
			h := int(br.read(12))
			br.drop(4) // aspect_ratio_information
			frCode := br.read(4)
			switch frCode {
			case 1:
				seq.frameStep = 1001.0 / 24000.0
			case 2:
				seq.frameStep = 1.0 / 24.0
			case 3:
				seq.frameStep = 1.0 / 25.0
			case 4:
				seq.frameStep = 1001.0 / 30000.0
			case 5:
				seq.frameStep = 1.0 / 30.0
			case 6:
				seq.frameStep = 1.0 / 50.0
			case 7:
				seq.frameStep = 1001.0 / 60000.0
			case 8:
				seq.frameStep = 1.0 / 60.0
			default:
				seq.frameStep = 1001.0 / 30000.0
			}
			br.drop(18 + 1 + 10 + 1) // bitrate, marker, vbv, constrained
			loadIntra := br.readBit() == 1
			if loadIntra {
				if !parseMPEG2QuantMatrix(&br, &seq.intraQM) {
					return nil, nil, errMPEG2Unsupported
				}
			} else {
				seq.intraQM = mpeg2DefaultIntraQM
			}
			if br.bitsLeft() < 1 {
				return nil, nil, errMPEG2Unsupported
			}
			loadNonIntra := br.readBit() == 1
			if loadNonIntra {
				if !parseMPEG2QuantMatrix(&br, &seq.nonIntraQM) {
					return nil, nil, errMPEG2Unsupported
				}
			} else {
				seq.nonIntraQM = mpeg2DefaultNonIntraQM
			}
			seq.w, seq.h = w, h
			seq.mbW = (w + 15) / 16
			seq.mbH = (h + 15) / 16
			seq.valid = w > 0 && h > 0
		case 0xB5: // extension_start_code
			if len(payload) == 0 {
				continue
			}
			br := newMPEG2BitReader(payload)
			extID := br.read(4)
			switch extID {
			case 1: // sequence_extension
				if br.bitsLeft() < 15 || !seq.valid {
					return nil, nil, errMPEG2Unsupported
				}
				br.drop(8) // profile_and_level
				seq.progSeq = br.readBit() == 1
				seq.chromaFmt = int(br.read(2))
				if seq.chromaFmt != 1 {
					return nil, nil, errMPEG2Unsupported
				}
				wExt := int(br.read(2))
				hExt := int(br.read(2))
				seq.w |= wExt << 12
				seq.h |= hExt << 12
				seq.mbW = (seq.w + 15) / 16
				seq.mbH = (seq.h + 15) / 16
			case 3: // quant_matrix_extension
				if curIdx >= 0 {
					target := &pics[curIdx].seq
					if br.bitsLeft() >= 1 && br.readBit() == 1 {
						if !parseMPEG2QuantMatrix(&br, &target.intraQM) {
							return nil, nil, errMPEG2Unsupported
						}
					}
					if br.bitsLeft() >= 1 && br.readBit() == 1 {
						if !parseMPEG2QuantMatrix(&br, &target.nonIntraQM) {
							return nil, nil, errMPEG2Unsupported
						}
					}
					if br.bitsLeft() >= 1 && br.readBit() == 1 {
						return nil, nil, errMPEG2Unsupported // custom chroma intra QM
					}
					if br.bitsLeft() >= 1 && br.readBit() == 1 {
						return nil, nil, errMPEG2Unsupported // custom chroma non-intra QM
					}
				}
			case 8: // picture_coding_extension
				if curIdx < 0 || br.bitsLeft() < 28 {
					return nil, nil, errMPEG2Unsupported
				}
				ph := &pics[curIdx]
				ph.fCode[0][0] = int(br.read(4))
				ph.fCode[0][1] = int(br.read(4))
				ph.fCode[1][0] = int(br.read(4))
				ph.fCode[1][1] = int(br.read(4))
				ph.intraDCPrec = int(br.read(2))
				ph.picStruct = int(br.read(2))
				ph.tff = br.readBit() == 1
				ph.framePredFDCT = br.readBit() == 1
				ph.concealMV = br.readBit() == 1
				ph.qScaleType = int(br.readBit())
				ph.intraVLCFmt = int(br.readBit())
				ph.altScan = int(br.readBit())
				ph.rff = br.readBit() == 1
				br.drop(1) // chroma_420_type
				ph.progFrame = br.readBit() == 1
				if ph.picStruct != 3 || ph.concealMV {
					return nil, nil, errMPEG2Unsupported
				}
			}
		case 0x00: // picture_header
			if !seq.valid || len(payload) < 4 {
				continue
			}
			br := newMPEG2BitReader(payload)
			tempRef := int(br.read(10))
			picType := int(br.read(3))
			if picType < 1 || picType > 3 {
				return nil, nil, errMPEG2Unsupported
			}
			ph := mpeg2PicHeader{
				picType:   picType,
				tempRef:   tempRef,
				seq:       seq,
				fwdRefIdx: -1,
				bwdRefIdx: -1,
			}
			// Match PTS mark closest to (and <=) this picture start code after the previous picture.
			bestMark := -1
			for markIdx < len(stream.ptsMarks) && stream.ptsMarks[markIdx].esOff <= sc.off {
				bestMark = markIdx
				markIdx++
			}
			if bestMark >= 0 {
				ph.ptsSec = stream.ptsMarks[bestMark].ptsSec
				ph.hasPTS = true
			}
			pics = append(pics, ph)
			curIdx = len(pics) - 1
		default:
			if curIdx >= 0 && sc.code >= 0x01 && sc.code <= 0xAF {
				mbY := int(sc.code) - 1
				pics[curIdx].sliceRanges = append(pics[curIdx].sliceRanges, mpeg2SliceRange{
					mbY:   mbY,
					start: sc.off + 4,
					end:   nextOff,
				})
			}
		}
	}

	// Build MPEG-2 display order and reference indices.
	var dispOrder []int
	prevRef := -1
	delayed := -1
	for i := range pics {
		pt := pics[i].picType
		if pt == 3 { // B-picture
			pics[i].fwdRefIdx = prevRef
			pics[i].bwdRefIdx = delayed
			if prevRef >= 0 && delayed >= 0 {
				pics[i].dispOrderIdx = len(dispOrder)
				dispOrder = append(dispOrder, i)
			}
		} else { // I or P
			if pt == 2 {
				pics[i].fwdRefIdx = delayed
			}
			if delayed >= 0 {
				pics[delayed].dispOrderIdx = len(dispOrder)
				dispOrder = append(dispOrder, delayed)
			}
			prevRef = delayed
			delayed = i
		}
	}
	if delayed >= 0 {
		pics[delayed].dispOrderIdx = len(dispOrder)
		dispOrder = append(dispOrder, delayed)
	}
	// Linearly fill missing ptsSec values along dispOrder when at least one picture has PTS.
	firstPTSDi := -1
	for di, pi := range dispOrder {
		if pics[pi].hasPTS {
			firstPTSDi = di
			break
		}
	}
	if firstPTSDi >= 0 {
		// Backward fill before firstPTSDi.
		for di := firstPTSDi - 1; di >= 0; di-- {
			nxt := &pics[dispOrder[di+1]]
			cur := &pics[dispOrder[di]]
			step := cur.seq.frameStep
			if step <= 0 {
				step = 1001.0 / 30000.0
			}
			cur.ptsSec = nxt.ptsSec - step
			cur.hasPTS = true
		}
		// Forward fill / interpolate after firstPTSDi.
		lastKnown := firstPTSDi
		for di := firstPTSDi + 1; di < len(dispOrder); di++ {
			if pics[dispOrder[di]].hasPTS {
				gap := di - lastKnown
				if gap > 1 {
					p0 := pics[dispOrder[lastKnown]].ptsSec
					p1 := pics[dispOrder[di]].ptsSec
					for k := 1; k < gap; k++ {
						c := &pics[dispOrder[lastKnown+k]]
						c.ptsSec = p0 + (p1-p0)*float64(k)/float64(gap)
						c.hasPTS = true
					}
				}
				lastKnown = di
			}
		}
		for di := lastKnown + 1; di < len(dispOrder); di++ {
			prv := &pics[dispOrder[di-1]]
			cur := &pics[dispOrder[di]]
			step := prv.seq.frameStep
			if step <= 0 {
				step = 1001.0 / 30000.0
			}
			cur.ptsSec = prv.ptsSec + step
			cur.hasPTS = true
		}
	}
	return pics, dispOrder, nil
}

func decodeMotionDelta(br *mpeg2BitReader, fCode int, pmv int32) (int32, bool) {
	if fCode < 1 || fCode > 9 {
		return 0, false
	}
	mCode, ok := br.decodeVLC(lutMotion[:], 11)
	if !ok {
		return 0, false
	}
	rSize := fCode - 1
	f := int32(1) << uint(rSize)
	var delta int32
	if rSize == 0 || mCode == 0 {
		delta = int32(mCode)
	} else {
		if br.bitsLeft() < rSize {
			return 0, false
		}
		res := int32(br.read(rSize))
		if mCode > 0 {
			delta = ((int32(mCode) - 1) << uint(rSize)) + res + 1
		} else {
			delta = -(((-int32(mCode) - 1) << uint(rSize)) + res + 1)
		}
	}
	rng := f << 4 // 16 * f
	mv := pmv + delta
	if mv < -rng {
		mv += rng << 1
	} else if mv >= rng {
		mv -= rng << 1
	}
	return mv, true
}

func mcPlaneBlock(dst []byte, dstStride int, ref []byte, refStride, refW, refH int, dstX, dstY, bw, bh int, mvX, mvY int32, fieldStep, fieldOff int, avg bool) {
	ix := dstX + int(mvX>>1)
	iy := dstY + int(mvY>>1)
	hx := (mvX & 1) != 0
	hy := (mvY & 1) != 0
	// For field MC, mvY is in half-field-pel units and references the parity given by fieldOff.
	if fieldStep == 2 {
		iy = (dstY &^ 1) + fieldOff + int(mvY>>1)*2
	}
	// Fast path: full-pel, fully in bounds.
	maxX := refW - 1
	maxY := refH - 1
	inBounds := ix >= 0 && iy >= 0 && ix+bw-1 <= maxX && iy+(bh-1)*fieldStep <= maxY
	if inBounds && hx {
		inBounds = ix+bw <= maxX
	}
	if inBounds && hy {
		inBounds = iy+bh*fieldStep <= maxY
	}
	if inBounds {
		if !hx && !hy {
			for r := 0; r < bh; r++ {
				dRow := dst[(dstY+r*fieldStep)*dstStride+dstX : (dstY+r*fieldStep)*dstStride+dstX+bw]
				sRow := ref[(iy+r*fieldStep)*refStride+ix : (iy+r*fieldStep)*refStride+ix+bw]
				if avg {
					for c := 0; c < bw; c++ {
						dRow[c] = uint8((int(dRow[c]) + int(sRow[c]) + 1) >> 1)
					}
				} else {
					copy(dRow, sRow)
				}
			}
			return
		}
		if hx && !hy {
			for r := 0; r < bh; r++ {
				dRow := dst[(dstY+r*fieldStep)*dstStride+dstX : (dstY+r*fieldStep)*dstStride+dstX+bw]
				sRow := ref[(iy+r*fieldStep)*refStride+ix : (iy+r*fieldStep)*refStride+ix+bw+1]
				if avg {
					for c := 0; c < bw; c++ {
						p := (int(sRow[c]) + int(sRow[c+1]) + 1) >> 1
						dRow[c] = uint8((int(dRow[c]) + p + 1) >> 1)
					}
				} else {
					for c := 0; c < bw; c++ {
						dRow[c] = uint8((int(sRow[c]) + int(sRow[c+1]) + 1) >> 1)
					}
				}
			}
			return
		}
		if !hx && hy {
			for r := 0; r < bh; r++ {
				dRow := dst[(dstY+r*fieldStep)*dstStride+dstX : (dstY+r*fieldStep)*dstStride+dstX+bw]
				s0 := ref[(iy+r*fieldStep)*refStride+ix : (iy+r*fieldStep)*refStride+ix+bw]
				s1 := ref[(iy+(r+1)*fieldStep)*refStride+ix : (iy+(r+1)*fieldStep)*refStride+ix+bw]
				if avg {
					for c := 0; c < bw; c++ {
						p := (int(s0[c]) + int(s1[c]) + 1) >> 1
						dRow[c] = uint8((int(dRow[c]) + p + 1) >> 1)
					}
				} else {
					for c := 0; c < bw; c++ {
						dRow[c] = uint8((int(s0[c]) + int(s1[c]) + 1) >> 1)
					}
				}
			}
			return
		}
		for r := 0; r < bh; r++ {
			dRow := dst[(dstY+r*fieldStep)*dstStride+dstX : (dstY+r*fieldStep)*dstStride+dstX+bw]
			s0 := ref[(iy+r*fieldStep)*refStride+ix : (iy+r*fieldStep)*refStride+ix+bw+1]
			s1 := ref[(iy+(r+1)*fieldStep)*refStride+ix : (iy+(r+1)*fieldStep)*refStride+ix+bw+1]
			if avg {
				for c := 0; c < bw; c++ {
					p := (int(s0[c]) + int(s0[c+1]) + int(s1[c]) + int(s1[c+1]) + 2) >> 2
					dRow[c] = uint8((int(dRow[c]) + p + 1) >> 1)
				}
			} else {
				for c := 0; c < bw; c++ {
					dRow[c] = uint8((int(s0[c]) + int(s0[c+1]) + int(s1[c]) + int(s1[c+1]) + 2) >> 2)
				}
			}
		}
		return
	}
	// Clamped boundary path.
	clampX := func(x int) int {
		if x < 0 {
			return 0
		}
		if x > maxX {
			return maxX
		}
		return x
	}
	clampY := func(y int) int {
		if y < 0 {
			return fieldOff
		}
		if y > maxY {
			return maxY - (1 - fieldOff)
		}
		return y
	}
	for r := 0; r < bh; r++ {
		dRow := dst[(dstY+r*fieldStep)*dstStride+dstX:]
		y0 := clampY(iy + r*fieldStep)
		y1 := y0
		if hy {
			y1 = clampY(iy + (r+1)*fieldStep)
		}
		for c := 0; c < bw; c++ {
			x0 := clampX(ix + c)
			var p int
			if !hx && !hy {
				p = int(ref[y0*refStride+x0])
			} else if hx && !hy {
				x1 := clampX(ix + c + 1)
				p = (int(ref[y0*refStride+x0]) + int(ref[y0*refStride+x1]) + 1) >> 1
			} else if !hx && hy {
				p = (int(ref[y0*refStride+x0]) + int(ref[y1*refStride+x0]) + 1) >> 1
			} else {
				x1 := clampX(ix + c + 1)
				p = (int(ref[y0*refStride+x0]) + int(ref[y0*refStride+x1]) + int(ref[y1*refStride+x0]) + int(ref[y1*refStride+x1]) + 2) >> 2
			}
			if avg {
				dRow[c] = uint8((int(dRow[c]) + p + 1) >> 1)
			} else {
				dRow[c] = uint8(p)
			}
		}
	}
}

// mcMacroblock copies or blends motion-compensated prediction into dst for a 16x16 MB.
// When fieldMC is true, mv[0] predicts top field (rows 0,2,4..), mv[1] predicts bottom field (rows 1,3,5..).
func mcMacroblock(
	dst, ref *mpeg2YUVFrame, mbX, mbY int,
	fieldMC bool, mv [2][2]int32, mvfs [2]int, avg bool,
) {
	px, py := mbX*16, mbY*16
	cx, cy := mbX*8, mbY*8
	if !fieldMC {
		mcPlaneBlock(dst.y, dst.w, ref.y, ref.w, ref.w, ref.h, px, py, 16, 16, mv[0][0], mv[0][1], 1, 0, avg)
		cmvx, cmvy := mv[0][0]/2, mv[0][1]/2
		mcPlaneBlock(dst.u, dst.cw, ref.u, ref.cw, ref.cw, ref.ch, cx, cy, 8, 8, cmvx, cmvy, 1, 0, avg)
		mcPlaneBlock(dst.v, dst.cw, ref.v, ref.cw, ref.cw, ref.ch, cx, cy, 8, 8, cmvx, cmvy, 1, 0, avg)
		return
	}
	// Top field (even rows of destination)
	refTop := mvfs[0]
	mcPlaneBlock(dst.y, dst.w, ref.y, ref.w, ref.w, ref.h, px, py, 16, 8, mv[0][0], mv[0][1], 2, refTop, avg)
	c0x, c0y := mv[0][0]/2, mv[0][1]/2
	mcPlaneBlock(dst.u, dst.cw, ref.u, ref.cw, ref.cw, ref.ch, cx, cy, 8, 4, c0x, c0y, 2, refTop, avg)
	mcPlaneBlock(dst.v, dst.cw, ref.v, ref.cw, ref.cw, ref.ch, cx, cy, 8, 4, c0x, c0y, 2, refTop, avg)

	// Bottom field (odd rows of destination)
	refBot := mvfs[1]
	mcPlaneBlock(dst.y, dst.w, ref.y, ref.w, ref.w, ref.h, px, py+1, 16, 8, mv[1][0], mv[1][1], 2, refBot, avg)
	c1x, c1y := mv[1][0]/2, mv[1][1]/2
	mcPlaneBlock(dst.u, dst.cw, ref.u, ref.cw, ref.cw, ref.ch, cx, cy+1, 8, 4, c1x, c1y, 2, refBot, avg)
	mcPlaneBlock(dst.v, dst.cw, ref.v, ref.cw, ref.cw, ref.ch, cx, cy+1, 8, 4, c1x, c1y, 2, refBot, avg)
}

func decodeIntraBlock(br *mpeg2BitReader, cc int, ph *mpeg2PicHeader, qScale int32, dcPred *[3]int32, scan *[64]uint8, blk *[64]int32) (int, bool) {
	*blk = [64]int32{}
	var dcSize int16
	var ok bool
	if cc == 0 {
		dcSize, ok = br.decodeVLC(lutDCSizeLum[:], 9)
	} else {
		dcSize, ok = br.decodeVLC(lutDCSizeChr[:], 10)
	}
	if !ok {
		return -1, false
	}
	var diff int32
	if dcSize > 0 {
		if br.bitsLeft() < int(dcSize) {
			return -1, false
		}
		v := int32(br.read(int(dcSize)))
		half := int32(1) << uint(dcSize-1)
		if v < half {
			diff = v - (half << 1) + 1
		} else {
			diff = v
		}
	}
	dcPred[cc] += diff
	blk[0] = dcPred[cc] << uint(3-ph.intraDCPrec)
	sum := blk[0]
	lastNZ := 0
	qm := &ph.seq.intraQM

	prim := &lutB14NextPrim
	sec := lutB14Sec
	if ph.intraVLCFmt == 1 {
		prim = &lutB15Prim
		sec = lutB15Sec
	}

	idx := 0
	for {
		run, lvlMag, aok := br.decodeAC(prim, sec)
		if !aok {
			return -1, false
		}
		if run == acRunEOB {
			break
		}
		var lvl int32
		if run == acRunEscape {
			if br.bitsLeft() < 18 {
				return -1, false
			}
			run = uint8(br.read(6))
			rawLvl := int32(br.read(12))
			if rawLvl >= 2048 {
				rawLvl -= 4096
			}
			lvl = rawLvl
		} else {
			if br.bitsLeft() < 1 {
				return -1, false
			}
			if br.readBit() == 1 {
				lvl = -int32(lvlMag)
			} else {
				lvl = int32(lvlMag)
			}
		}
		idx += int(run) + 1
		if idx >= 64 {
			return -1, false
		}
		j := scan[idx]
		val := (2 * lvl * qm[j] * qScale) / 32
		if val > 2047 {
			val = 2047
		} else if val < -2048 {
			val = -2048
		}
		blk[j] = val
		sum += val
		if val != 0 && int(j) > lastNZ {
			lastNZ = int(j)
		}
	}
	// Clamp DC (ISO 7.4.4) + mismatch control.
	if blk[0] > 2047 {
		sum += 2047 - blk[0]
		blk[0] = 2047
	} else if blk[0] < -2048 {
		sum += -2048 - blk[0]
		blk[0] = -2048
	}
	if (sum & 1) == 0 {
		blk[63] ^= 1
		lastNZ = 63
	}
	return lastNZ, true
}

func decodeNonIntraBlock(br *mpeg2BitReader, ph *mpeg2PicHeader, qScale int32, scan *[64]uint8, blk *[64]int32) (int, bool) {
	*blk = [64]int32{}
	qm := &ph.seq.nonIntraQM
	sum := int32(0)
	lastNZ := -1
	idx := -1
	first := true
	for {
		var run uint8
		var lvlMag int16
		var aok bool
		if first {
			run, lvlMag, aok = br.decodeAC(&lutB14FirstPrim, lutB14Sec)
			first = false
		} else {
			run, lvlMag, aok = br.decodeAC(&lutB14NextPrim, lutB14Sec)
		}
		if !aok {
			return -1, false
		}
		if run == acRunEOB {
			break
		}
		var lvl int32
		if run == acRunEscape {
			if br.bitsLeft() < 18 {
				return -1, false
			}
			run = uint8(br.read(6))
			rawLvl := int32(br.read(12))
			if rawLvl >= 2048 {
				rawLvl -= 4096
			}
			lvl = rawLvl
		} else {
			if br.bitsLeft() < 1 {
				return -1, false
			}
			if br.readBit() == 1 {
				lvl = -int32(lvlMag)
			} else {
				lvl = int32(lvlMag)
			}
		}
		idx += int(run) + 1
		if idx >= 64 {
			return -1, false
		}
		j := scan[idx]
		var val int32
		if lvl > 0 {
			val = ((2*lvl + 1) * qm[j] * qScale) / 32
		} else if lvl < 0 {
			val = ((2*lvl - 1) * qm[j] * qScale) / 32
		}
		if val > 2047 {
			val = 2047
		} else if val < -2048 {
			val = -2048
		}
		blk[j] = val
		sum += val
		if val != 0 && int(j) > lastNZ {
			lastNZ = int(j)
		}
	}
	if (sum & 1) == 0 {
		blk[63] ^= 1
		lastNZ = 63
	}
	return lastNZ, true
}

func decodeMPEG2Slice(es []byte, sr mpeg2SliceRange, ph *mpeg2PicHeader, dst, fwdRef, bwdRef *mpeg2YUVFrame) error {
	br := newMPEG2BitReader(es[sr.start:sr.end])
	mbW := ph.seq.mbW
	if sr.mbY < 0 || sr.mbY >= ph.seq.mbH {
		return fmt.Errorf("invalid slice mbY %d", sr.mbY)
	}
	if br.bitsLeft() < 6 {
		return fmt.Errorf("truncated slice header")
	}
	qCode := int(br.read(5))
	if qCode == 0 {
		return fmt.Errorf("invalid slice quantiser_scale_code 0")
	}
	qScale := mpeg2QuantScaleLinear[qCode]
	if ph.qScaleType == 1 {
		qScale = mpeg2QuantScaleNonLinear[qCode]
	}
	for br.readBit() == 1 {
		if br.bitsLeft() < 9 {
			return fmt.Errorf("truncated extra_bit_slice")
		}
		br.drop(8)
	}

	dcReset := int32(128) << uint(ph.intraDCPrec)
	dcPred := [3]int32{dcReset, dcReset, dcReset}
	var pmv [2][2][2]int32 // [field0/1][fwd0/bwd1][x0/y1]
	var prevMBFlags uint8
	var prevFieldMC bool
	var prevMV [2][2][2]int32
	var prevMVFS [2][2]int

	scan := &mpeg2ScanZigzag
	if ph.altScan == 1 {
		scan = &mpeg2ScanAlternate
	}
	var blk [64]int32

	mbAddr := sr.mbY*mbW - 1
	firstInSlice := true
	rowStart := sr.mbY * mbW
	rowEnd := rowStart + mbW

	for {
		if br.bitsLeft() < 1 {
			break
		}
		// Check 23-bit end-of-slice zero stuffing quickly.
		if br.bitsLeft() <= 32 && br.peek(min(23, br.bitsLeft())) == 0 {
			break
		}
		incr := 0
		for {
			v, ok := br.decodeVLC(lutMBAI[:], 11)
			if !ok {
				if firstInSlice {
					return fmt.Errorf("invalid first MBAI at row %d", sr.mbY)
				}
				// Trailing padding bits before next start code.
				return nil
			}
			if v == -1 {
				incr += 33
				continue
			}
			incr += int(v)
			break
		}
		if incr <= 0 {
			return fmt.Errorf("non-positive MBAI %d", incr)
		}

		if !firstInSlice && incr > 1 {
			// Decode skipped macroblocks between mbAddr+1 and mbAddr+incr-1.
			dcPred = [3]int32{dcReset, dcReset, dcReset}
			if ph.picType == 1 {
				return fmt.Errorf("skipped MB in I-picture at row %d", sr.mbY)
			}
			for s := 1; s < incr; s++ {
				sa := mbAddr + s
				if sa >= rowEnd {
					break
				}
				sx, sy := sa%mbW, sa/mbW
				if ph.picType == 2 { // P-picture skipped MB: zero MV from fwdRef
					pmv = [2][2][2]int32{}
					if fwdRef == nil {
						return fmt.Errorf("missing fwdRef for skipped P-MB")
					}
					mcMacroblock(dst, fwdRef, sx, sy, false, [2][2]int32{}, [2]int{}, false)
				} else { // B-picture skipped MB: reuse prev MB pred mode and pmv
					firstAvg := false
					if (prevMBFlags & mbFwd) != 0 {
						if fwdRef == nil {
							return fmt.Errorf("missing fwdRef for skipped B-MB")
						}
						mcMacroblock(dst, fwdRef, sx, sy, prevFieldMC, prevMV[0], prevMVFS[0], false)
						firstAvg = true
					}
					if (prevMBFlags & mbBwd) != 0 {
						if bwdRef == nil {
							return fmt.Errorf("missing bwdRef for skipped B-MB")
						}
						mcMacroblock(dst, bwdRef, sx, sy, prevFieldMC, prevMV[1], prevMVFS[1], firstAvg)
					}
				}
			}
		}

		mbAddr += incr
		firstInSlice = false
		if mbAddr >= rowEnd {
			break
		}
		mbX, mbY := mbAddr%mbW, mbAddr/mbW

		var mbTypeRaw int16
		var ok bool
		switch ph.picType {
		case 1:
			mbTypeRaw, ok = br.decodeVLC(lutMBTypeI[:], 2)
		case 2:
			mbTypeRaw, ok = br.decodeVLC(lutMBTypeP[:], 6)
		default:
			mbTypeRaw, ok = br.decodeVLC(lutMBTypeB[:], 6)
		}
		if !ok {
			return fmt.Errorf("invalid mb_type at (%d,%d) ptype=%d", mbX, mbY, ph.picType)
		}
		flags := uint8(mbTypeRaw)
		isIntra := (flags & mbIntra) != 0
		hasFwd := (flags & mbFwd) != 0
		hasBwd := (flags & mbBwd) != 0
		hasPat := (flags & mbPattern) != 0
		hasQuant := (flags & mbQuant) != 0

		fieldMC := false
		if (hasFwd || hasBwd) && !ph.framePredFDCT {
			if br.bitsLeft() < 2 {
				return fmt.Errorf("truncated frame_motion_type")
			}
			fmtCode := br.read(2)
			switch fmtCode {
			case 1:
				fieldMC = true
			case 2:
				fieldMC = false
			default:
				return errMPEG2Unsupported
			}
		}
		dctField := false
		if !ph.framePredFDCT && (isIntra || hasPat) {
			if br.bitsLeft() < 1 {
				return fmt.Errorf("truncated dct_type")
			}
			dctField = br.readBit() == 1
		}
		if hasQuant {
			if br.bitsLeft() < 5 {
				return fmt.Errorf("truncated quantiser_scale_code")
			}
			qc := int(br.read(5))
			if qc == 0 {
				return fmt.Errorf("invalid mb quantiser_scale_code 0")
			}
			if ph.qScaleType == 1 {
				qScale = mpeg2QuantScaleNonLinear[qc]
			} else {
				qScale = mpeg2QuantScaleLinear[qc]
			}
		}

		var curMV [2][2][2]int32 // [dir fwd0/bwd1][field0/1][x0/y1]
		var curMVFS [2][2]int
		if isIntra {
			pmv = [2][2][2]int32{}
		} else {
			dcPred = [3]int32{dcReset, dcReset, dcReset}
			if ph.picType == 2 && !hasFwd {
				pmv = [2][2][2]int32{}
			}
			decodeDir := func(dir int) error {
				if !fieldMC {
					mx, mok := decodeMotionDelta(&br, ph.fCode[dir][0], pmv[0][dir][0])
					if !mok {
						return fmt.Errorf("bad mvx dir=%d at (%d,%d)", dir, mbX, mbY)
					}
					my, mok := decodeMotionDelta(&br, ph.fCode[dir][1], pmv[0][dir][1])
					if !mok {
						return fmt.Errorf("bad mvy dir=%d at (%d,%d)", dir, mbX, mbY)
					}
					pmv[0][dir][0], pmv[0][dir][1] = mx, my
					pmv[1][dir][0], pmv[1][dir][1] = mx, my
					curMV[dir][0][0], curMV[dir][0][1] = mx, my
					curMV[dir][1][0], curMV[dir][1][1] = mx, my
				} else {
					for fi := 0; fi < 2; fi++ {
						if br.bitsLeft() < 1 {
							return fmt.Errorf("truncated mvfs")
						}
						curMVFS[dir][fi] = int(br.readBit())
						mx, mok := decodeMotionDelta(&br, ph.fCode[dir][0], pmv[fi][dir][0])
						if !mok {
							return fmt.Errorf("bad fmvx dir=%d fi=%d at (%d,%d)", dir, fi, mbX, mbY)
						}
						my, mok := decodeMotionDelta(&br, ph.fCode[dir][1], pmv[fi][dir][1]>>1)
						if !mok {
							return fmt.Errorf("bad fmvy dir=%d fi=%d at (%d,%d)", dir, fi, mbX, mbY)
						}
						pmv[fi][dir][0] = mx
						pmv[fi][dir][1] = my << 1
						curMV[dir][fi][0] = mx
						curMV[dir][fi][1] = my
					}
				}
				return nil
			}
			if hasFwd {
				if err := decodeDir(0); err != nil {
					return err
				}
			}
			if hasBwd {
				if err := decodeDir(1); err != nil {
					return err
				}
			}
			// Execute motion compensation.
			if ph.picType == 2 {
				if fwdRef == nil {
					return fmt.Errorf("missing fwdRef in P-pic")
				}
				mcMacroblock(dst, fwdRef, mbX, mbY, fieldMC, curMV[0], curMVFS[0], false)
			} else {
				firstAvg := false
				if hasFwd {
					if fwdRef == nil {
						return fmt.Errorf("missing fwdRef in B-pic")
					}
					mcMacroblock(dst, fwdRef, mbX, mbY, fieldMC, curMV[0], curMVFS[0], false)
					firstAvg = true
				}
				if hasBwd {
					if bwdRef == nil {
						return fmt.Errorf("missing bwdRef in B-pic")
					}
					mcMacroblock(dst, bwdRef, mbX, mbY, fieldMC, curMV[1], curMVFS[1], firstAvg)
				}
			}
			prevMBFlags = flags
			prevFieldMC = fieldMC
			prevMV = curMV
			prevMVFS = curMVFS
		}

		cbp := uint8(0)
		if isIntra {
			cbp = 0x3F
		} else if hasPat {
			cVal, cok := br.decodeVLC(lutCBP[:], 9)
			if !cok {
				return fmt.Errorf("invalid CBP at (%d,%d)", mbX, mbY)
			}
			cbp = uint8(cVal)
		}

		px, py := mbX*16, mbY*16
		cx, cy := mbX*8, mbY*8
		for bIdx := 0; bIdx < 6; bIdx++ {
			if (cbp & (1 << uint(5-bIdx))) == 0 {
				continue
			}
			var lastNZ int
			var bok bool
			if isIntra {
				cc := 0
				if bIdx == 4 {
					cc = 1
				} else if bIdx == 5 {
					cc = 2
				}
				lastNZ, bok = decodeIntraBlock(&br, cc, ph, qScale, &dcPred, scan, &blk)
			} else {
				lastNZ, bok = decodeNonIntraBlock(&br, ph, qScale, scan, &blk)
			}
			if !bok {
				return fmt.Errorf("invalid DCT block %d at (%d,%d) ptype=%d", bIdx, mbX, mbY, ph.picType)
			}
			var dstPlane []byte
			var stride, off int
			if bIdx < 4 {
				dstPlane = dst.y
				bx := (bIdx & 1) * 8
				if dctField {
					stride = dst.w * 2
					by := bIdx >> 1
					off = (py+by)*dst.w + px + bx
				} else {
					stride = dst.w
					by := (bIdx >> 1) * 8
					off = (py+by)*dst.w + px + bx
				}
			} else if bIdx == 4 {
				dstPlane = dst.u
				stride = dst.cw
				off = cy*dst.cw + cx
			} else {
				dstPlane = dst.v
				stride = dst.cw
				off = cy*dst.cw + cx
			}
			if isIntra {
				mpeg2IDCTPut(&blk, lastNZ, dstPlane[off:], stride)
			} else {
				mpeg2IDCTAdd(&blk, lastNZ, dstPlane[off:], stride)
			}
		}
	}
	return nil
}

func decodeMPEG2Picture(es []byte, ph *mpeg2PicHeader, fwdRef, bwdRef *mpeg2YUVFrame) (*mpeg2YUVFrame, error) {
	if ph.picStruct != 3 || ph.seq.chromaFmt != 1 || len(ph.sliceRanges) == 0 {
		return nil, errMPEG2Unsupported
	}
	// Ensure every MB row 0..mbH-1 is present before decoding.
	covered := make([]bool, ph.seq.mbH)
	for _, sr := range ph.sliceRanges {
		if sr.mbY >= 0 && sr.mbY < ph.seq.mbH {
			covered[sr.mbY] = true
		}
	}
	for y, ok := range covered {
		if !ok {
			return nil, fmt.Errorf("missing slice row %d/%d", y, ph.seq.mbH)
		}
	}
	dst := getMPEG2Frame(ph.seq.mbW*16, ph.seq.mbH*16)
	dst.dispW = ph.seq.w
	dst.dispH = ph.seq.h
	dst.ptsSec = ph.ptsSec
	dst.hasPTS = ph.hasPTS
	dst.tff = ph.tff

	workers := min(12, runtime.GOMAXPROCS(0))
	if workers > len(ph.sliceRanges) {
		workers = len(ph.sliceRanges)
	}
	if workers <= 1 {
		for _, sr := range ph.sliceRanges {
			if err := decodeMPEG2Slice(es, sr, ph, dst, fwdRef, bwdRef); err != nil {
				putMPEG2Frame(dst)
				return nil, err
			}
		}
		return dst, nil
	}

	var firstErr error
	var errOnce sync.Once
	var wg sync.WaitGroup
	chunk := (len(ph.sliceRanges) + workers - 1) / workers
	for wi := 0; wi < workers; wi++ {
		s0 := wi * chunk
		if s0 >= len(ph.sliceRanges) {
			break
		}
		s1 := min(len(ph.sliceRanges), s0+chunk)
		wg.Add(1)
		go func(a, b int) {
			defer wg.Done()
			for i := a; i < b; i++ {
				if err := decodeMPEG2Slice(es, ph.sliceRanges[i], ph, dst, fwdRef, bwdRef); err != nil {
					errOnce.Do(func() { firstErr = err })
					return
				}
			}
		}(s0, s1)
	}
	wg.Wait()
	if firstErr != nil {
		putMPEG2Frame(dst)
		return nil, firstErr
	}
	return dst, nil
}

// decodeMPEG2FrameSetFromTS decodes the target display frame (plus prev/next neighbors when
// needNeighbors is true for bwdif) purely in Go from an in-memory MPEG-TS buffer.
// Callers must return prev, curr, and next via putMPEG2Frame when done (avoiding double-put if equal).
func decodeMPEG2FrameSetFromTS(tsBytes []byte, videoPID int, firstVidPTS int64, targetSec float64, needNeighbors bool) (prev, curr, next *mpeg2YUVFrame, gotT float64, err error) {
	stream, releaseES, ok := extractMPEG2GOPForTarget(tsBytes, videoPID, firstVidPTS, targetSec)
	if !ok {
		return nil, nil, nil, targetSec, errMPEG2Unsupported
	}
	if releaseES != nil {
		defer releaseES()
	}
	pics, dispOrder, err := parseMPEG2Pictures(stream)
	if err != nil || len(dispOrder) == 0 {
		if err == nil {
			err = errMPEG2Unsupported
		}
		return nil, nil, nil, targetSec, err
	}
	// Select display frame closest to targetSec (preferring PTS match; fallback to nearest).
	bestDisp := len(dispOrder) - 1
	bestDiff := math.MaxFloat64
	for di, pi := range dispOrder {
		if !pics[pi].hasPTS {
			continue
		}
		d := math.Abs(pics[pi].ptsSec - targetSec)
		if d < bestDiff {
			bestDiff = d
			bestDisp = di
		}
	}

	targetIdx := dispOrder[bestDisp]
	prevIdx, nextIdx := targetIdx, targetIdx
	if needNeighbors {
		if bestDisp > 0 {
			prevIdx = dispOrder[bestDisp-1]
		}
		if bestDisp+1 < len(dispOrder) {
			nextIdx = dispOrder[bestDisp+1]
		}
	}

	// Mark only needed pictures and their transitive I/P references (skips unreferenced B-frames).
	var mark func(idx int)
	mark = func(idx int) {
		if idx < 0 || idx >= len(pics) || pics[idx].needed {
			return
		}
		pics[idx].needed = true
		if pics[idx].picType == 2 {
			mark(pics[idx].fwdRefIdx)
		} else if pics[idx].picType == 3 {
			mark(pics[idx].fwdRefIdx)
			mark(pics[idx].bwdRefIdx)
		}
	}
	mark(targetIdx)
	if needNeighbors {
		mark(prevIdx)
		mark(nextIdx)
	}

	decoded := make([]*mpeg2YUVFrame, len(pics))
	releaseUnused := func(keepA, keepB, keepC int) {
		for i, f := range decoded {
			if f == nil || i == keepA || i == keepB || i == keepC {
				continue
			}
			putMPEG2Frame(f)
			decoded[i] = nil
		}
	}
	for i := range pics {
		if !pics[i].needed {
			continue
		}
		var fwd, bwd *mpeg2YUVFrame
		if pics[i].fwdRefIdx >= 0 {
			fwd = decoded[pics[i].fwdRefIdx]
		}
		if pics[i].bwdRefIdx >= 0 {
			bwd = decoded[pics[i].bwdRefIdx]
		}
		f, dErr := decodeMPEG2Picture(stream.es, &pics[i], fwd, bwd)
		if dErr != nil {
			releaseUnused(-1, -1, -1)
			return nil, nil, nil, targetSec, dErr
		}
		decoded[i] = f
	}
	prev = decoded[prevIdx]
	curr = decoded[targetIdx]
	next = decoded[nextIdx]
	releaseUnused(prevIdx, targetIdx, nextIdx)
	if curr == nil {
		return nil, nil, nil, targetSec, errMPEG2Unsupported
	}
	gotT = targetSec
	if curr.hasPTS {
		gotT = curr.ptsSec
	}
	return prev, curr, next, gotT, nil
}

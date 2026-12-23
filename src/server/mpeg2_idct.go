package main

// IEEE-1180 compliant integer 8x8 2D IDCT (Chen-Wang butterfly constants).
const (
	idctW1 = 2841 // 2048 * sqrt(2) * cos(1*pi/16)
	idctW2 = 2676 // 2048 * sqrt(2) * cos(2*pi/16)
	idctW3 = 2408 // 2048 * sqrt(2) * cos(3*pi/16)
	idctW5 = 1609 // 2048 * sqrt(2) * cos(5*pi/16)
	idctW6 = 1108 // 2048 * sqrt(2) * cos(6*pi/16)
	idctW7 = 565  // 2048 * sqrt(2) * cos(7*pi/16)
)

func mpeg2IDCTRow(row *[8]int32) {
	x1 := row[4] << 11
	x2 := row[6]
	x3 := row[2]
	x4 := row[1]
	x5 := row[7]
	x6 := row[5]
	x7 := row[3]
	if (x1 | x2 | x3 | x4 | x5 | x6 | x7) == 0 {
		v := row[0] << 3
		row[0], row[1], row[2], row[3], row[4], row[5], row[6], row[7] = v, v, v, v, v, v, v, v
		return
	}
	x0 := (row[0] << 11) + 128

	// Stage 1
	x8 := idctW7 * (x4 + x5)
	x4 = x8 + (idctW1-idctW7)*x4
	x5 = x8 - (idctW1+idctW7)*x5
	x8 = idctW3 * (x6 + x7)
	x6 = x8 - (idctW3-idctW5)*x6
	x7 = x8 - (idctW3+idctW5)*x7

	// Stage 2
	x8 = x0 + x1
	x0 -= x1
	x1 = idctW6 * (x3 + x2)
	x2 = x1 - (idctW2+idctW6)*x2
	x3 = x1 + (idctW2-idctW6)*x3
	x1 = x4 + x6
	x4 -= x6
	x6 = x5 + x7
	x5 -= x7

	// Stage 3
	x7 = x8 + x3
	x8 -= x3
	x3 = x0 + x2
	x0 -= x2
	x2 = (181*((x4+x5)>>4) + 8) >> 4
	x4 = (181*((x4-x5)>>4) + 8) >> 4

	// Stage 4
	row[0] = (x7 + x1) >> 8
	row[1] = (x3 + x2) >> 8
	row[2] = (x0 + x4) >> 8
	row[3] = (x8 + x6) >> 8
	row[4] = (x8 - x6) >> 8
	row[5] = (x0 - x4) >> 8
	row[6] = (x3 - x2) >> 8
	row[7] = (x7 - x1) >> 8
}

func mpeg2IDCTColScalar(blk *[64]int32) {
	for c := 0; c < 8; c++ {
		x1 := blk[32+c] << 8
		x2 := blk[48+c]
		x3 := blk[16+c]
		x4 := blk[8+c]
		x5 := blk[56+c]
		x6 := blk[40+c]
		x7 := blk[24+c]
		if (x1 | x2 | x3 | x4 | x5 | x6 | x7) == 0 {
			v := (blk[c] + 32) >> 6
			blk[c] = v
			blk[8+c] = v
			blk[16+c] = v
			blk[24+c] = v
			blk[32+c] = v
			blk[40+c] = v
			blk[48+c] = v
			blk[56+c] = v
			continue
		}
		x0 := (blk[c] << 8) + 8192

		// Stage 1
		x8 := idctW7*(x4+x5) + 4
		x4 = (x8 + (idctW1-idctW7)*x4) >> 3
		x5 = (x8 - (idctW1+idctW7)*x5) >> 3
		x8 = idctW3*(x6+x7) + 4
		x6 = (x8 - (idctW3-idctW5)*x6) >> 3
		x7 = (x8 - (idctW3+idctW5)*x7) >> 3

		// Stage 2
		x8 = x0 + x1
		x0 -= x1
		x1 = idctW6*(x3+x2) + 4
		x2 = (x1 - (idctW2+idctW6)*x2) >> 3
		x3 = (x1 + (idctW2-idctW6)*x3) >> 3
		x1 = x4 + x6
		x4 -= x6
		x6 = x5 + x7
		x5 -= x7

		// Stage 3
		x7 = x8 + x3
		x8 -= x3
		x3 = x0 + x2
		x0 -= x2
		x2 = (181*((x4+x5)>>4) + 8) >> 4
		x4 = (181*((x4-x5)>>4) + 8) >> 4

		// Stage 4
		blk[c] = (x7 + x1) >> 14
		blk[8+c] = (x3 + x2) >> 14
		blk[16+c] = (x0 + x4) >> 14
		blk[24+c] = (x8 + x6) >> 14
		blk[32+c] = (x8 - x6) >> 14
		blk[40+c] = (x0 - x4) >> 14
		blk[48+c] = (x3 - x2) >> 14
		blk[56+c] = (x7 - x1) >> 14
	}
}

func mpeg2IDCT8x8(blk *[64]int32) {
	for r := 0; r < 8; r++ {
		mpeg2IDCTRow((*[8]int32)(blk[r*8 : r*8+8]))
	}
	if mpeg2IDCTColSIMD(blk) {
		return
	}
	mpeg2IDCTColScalar(blk)
}

func mpeg2IDCTPut(blk *[64]int32, lastNZ int, dst []byte, stride int) {
	if lastNZ == 0 {
		v := clampByte((blk[0] + 4) >> 3)
		for y := 0; y < 8; y++ {
			row := dst[y*stride : y*stride+8]
			row[0], row[1], row[2], row[3], row[4], row[5], row[6], row[7] = v, v, v, v, v, v, v, v
		}
		return
	}
	mpeg2IDCT8x8(blk)
	for y := 0; y < 8; y++ {
		dRow := dst[y*stride : y*stride+8]
		bOff := y * 8
		dRow[0] = clampByte(blk[bOff])
		dRow[1] = clampByte(blk[bOff+1])
		dRow[2] = clampByte(blk[bOff+2])
		dRow[3] = clampByte(blk[bOff+3])
		dRow[4] = clampByte(blk[bOff+4])
		dRow[5] = clampByte(blk[bOff+5])
		dRow[6] = clampByte(blk[bOff+6])
		dRow[7] = clampByte(blk[bOff+7])
	}
}

func mpeg2IDCTAdd(blk *[64]int32, lastNZ int, dst []byte, stride int) {
	if lastNZ < 0 {
		return
	}
	if lastNZ == 0 {
		dv := (blk[0] + 4) >> 3
		if dv == 0 {
			return
		}
		for y := 0; y < 8; y++ {
			dRow := dst[y*stride : y*stride+8]
			dRow[0] = clampByte(int32(dRow[0]) + dv)
			dRow[1] = clampByte(int32(dRow[1]) + dv)
			dRow[2] = clampByte(int32(dRow[2]) + dv)
			dRow[3] = clampByte(int32(dRow[3]) + dv)
			dRow[4] = clampByte(int32(dRow[4]) + dv)
			dRow[5] = clampByte(int32(dRow[5]) + dv)
			dRow[6] = clampByte(int32(dRow[6]) + dv)
			dRow[7] = clampByte(int32(dRow[7]) + dv)
		}
		return
	}
	mpeg2IDCT8x8(blk)
	for y := 0; y < 8; y++ {
		dRow := dst[y*stride : y*stride+8]
		bOff := y * 8
		dRow[0] = clampByte(int32(dRow[0]) + blk[bOff])
		dRow[1] = clampByte(int32(dRow[1]) + blk[bOff+1])
		dRow[2] = clampByte(int32(dRow[2]) + blk[bOff+2])
		dRow[3] = clampByte(int32(dRow[3]) + blk[bOff+3])
		dRow[4] = clampByte(int32(dRow[4]) + blk[bOff+4])
		dRow[5] = clampByte(int32(dRow[5]) + blk[bOff+5])
		dRow[6] = clampByte(int32(dRow[6]) + blk[bOff+6])
		dRow[7] = clampByte(int32(dRow[7]) + blk[bOff+7])
	}
}

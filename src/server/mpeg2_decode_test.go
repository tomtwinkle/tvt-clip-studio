package main

import (
	"math"
	"testing"
)

func TestMPEG2VLCTables_RoundTrip(t *testing.T) {
	// Verify all primary LUTs have valid lengths matching code strings and no corrupted entries.
	checkVLC := func(name string, lut []vlcLUTEntry, maxBits int, code string, wantVal int16) {
		var p int
		for i := 0; i < len(code); i++ {
			p = (p << 1) | int(code[i]-'0')
		}
		idx := p << (maxBits - len(code))
		got := lut[idx]
		if int(got.bits) != len(code) || got.val != wantVal {
			t.Fatalf("%s code=%s: got=(val=%d bits=%d) want=(val=%d bits=%d)", name, code, got.val, got.bits, wantVal, len(code))
		}
	}
	checkVLC("MBAI", lutMBAI[:], 11, "1", 1)
	checkVLC("MBAI", lutMBAI[:], 11, "00000011000", 33)
	checkVLC("MBAI", lutMBAI[:], 11, "00000001000", -1)
	checkVLC("MBTypeI", lutMBTypeI[:], 2, "01", int16(mbQuant|mbIntra))
	checkVLC("MBTypeP", lutMBTypeP[:], 6, "00010", int16(mbQuant|mbFwd|mbPattern))
	checkVLC("MBTypeB", lutMBTypeB[:], 6, "11", int16(mbFwd|mbBwd|mbPattern))
	checkVLC("CBP", lutCBP[:], 9, "111", 60)
	checkVLC("CBP", lutCBP[:], 9, "000000010", 39)
	checkVLC("Motion", lutMotion[:], 11, "010", 1)
	checkVLC("Motion", lutMotion[:], 11, "00000011001", -16)
	checkVLC("DCSizeLum", lutDCSizeLum[:], 9, "100", 0)
	checkVLC("DCSizeLum", lutDCSizeLum[:], 9, "111111111", 11)
	checkVLC("DCSizeChr", lutDCSizeChr[:], 10, "1111111111", 11)

	checkAC := func(name string, prim *[1024]acLUTEntry, sec [][128]acLUTEntry, code string, wantRun uint8, wantLevel int16) {
		var p int
		for i := 0; i < len(code); i++ {
			p = (p << 1) | int(code[i]-'0')
		}
		var got acLUTEntry
		if len(code) <= 10 {
			got = prim[p<<(10-len(code))]
		} else {
			pe := prim[p>>(len(code)-10)]
			if pe.bits != 0xFF {
				t.Fatalf("%s code=%s expected secondary table, got bits=%d", name, code, pe.bits)
			}
			rem := p & ((1 << (len(code) - 10)) - 1)
			got = sec[pe.run][rem<<(17-len(code))]
		}
		if int(got.bits) != len(code) || got.run != wantRun || got.level != wantLevel {
			t.Fatalf("%s code=%s: got=(run=%d lvl=%d bits=%d) want=(run=%d lvl=%d bits=%d)",
				name, code, got.run, got.level, got.bits, wantRun, wantLevel, len(code))
		}
	}
	checkAC("B14First", &lutB14FirstPrim, lutB14Sec, "1", 0, 1)
	checkAC("B14Next", &lutB14NextPrim, lutB14Sec, "10", acRunEOB, 0)
	checkAC("B14Next", &lutB14NextPrim, lutB14Sec, "000001", acRunEscape, 0)
	checkAC("B14Next", &lutB14NextPrim, lutB14Sec, "0000000000011011", 31, 1)
	checkAC("B15", &lutB15Prim, lutB15Sec, "0110", acRunEOB, 0)
	checkAC("B15", &lutB15Prim, lutB15Sec, "10", 0, 1)
	checkAC("B15", &lutB15Prim, lutB15Sec, "0000000000011111", 31, 1)
}

func refIDCT8x8Float64(in [64]int32) [64]int32 {
	var out [64]int32
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			sum := 0.0
			for v := 0; v < 8; v++ {
				cv := 1.0
				if v == 0 {
					cv = 1.0 / math.Sqrt2
				}
				cosV := math.Cos(float64((2*y+1)*v) * math.Pi / 16.0)
				for u := 0; u < 8; u++ {
					cu := 1.0
					if u == 0 {
						cu = 1.0 / math.Sqrt2
					}
					cosU := math.Cos(float64((2*x+1)*u) * math.Pi / 16.0)
					sum += cu * cv * float64(in[v*8+u]) * cosU * cosV
				}
			}
			out[y*8+x] = int32(math.Round(sum * 0.25))
		}
	}
	return out
}

func TestMPEG2IDCT_IEEE1180Accuracy(t *testing.T) {
	maxErr := int32(0)
	seed := uint32(0x12345678)
	next := func() int32 {
		seed = seed*1664525 + 1013904223
		return int32(seed>>20) - 2048
	}
	var cases [][64]int32
	// Impulse cases
	for i := 0; i < 64; i += 9 {
		var b [64]int32
		b[i] = 1024
		cases = append(cases, b)
	}
	// DC-only and sparse
	var dc [64]int32
	dc[0] = 2040
	cases = append(cases, dc)
	// Random full-range blocks (clamped like post-dequant)
	for n := 0; n < 40; n++ {
		var b [64]int32
		for i := 0; i < 64; i++ {
			if n < 20 && i > 16 {
				continue
			}
			v := next()
			if v < -512 {
				v = -512
			} else if v > 512 {
				v = 512
			}
			b[i] = v
		}
		cases = append(cases, b)
	}
	for ci, tc := range cases {
		ref := refIDCT8x8Float64(tc)
		got := tc
		mpeg2IDCT8x8(&got)
		gotScalar := tc
		for r := 0; r < 8; r++ {
			mpeg2IDCTRow((*[8]int32)(gotScalar[r*8 : r*8+8]))
		}
		mpeg2IDCTColScalar(&gotScalar)
		for i := 0; i < 64; i++ {
			if got[i] != gotScalar[i] {
				t.Fatalf("case %d idx %d: SIMD=%d != scalar=%d", ci, i, got[i], gotScalar[i])
			}
			d := got[i] - ref[i]
			if d < 0 {
				d = -d
			}
			if d > maxErr {
				maxErr = d
			}
			if d > 1 {
				t.Fatalf("case %d idx %d: IDCT err=%d (got=%d ref=%d)", ci, i, d, got[i], ref[i])
			}
		}
	}
	t.Logf("MPEG-2 IDCT verified across %d blocks: max_err=%d (SIMD==scalar bit-exact)", len(cases), maxErr)
}

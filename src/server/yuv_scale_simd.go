//go:build go1.28 && goexperiment.simd && amd64

package main

import "simd/archsimd"

func load8I16ToI32(s []int16) archsimd.Int32x8 {
	return archsimd.LoadInt16x8(s).Enlarge().ExtendToInt32()
}

func yuvVertBT709Row6SIMD(
	yr0, yr1, yr2, yr3, yr4, yr5 []int16,
	ur0, ur1, ur2, ur3 []int16,
	vr0, vr1, vr2, vr3 []int16,
	yw [6]int32, cw [4]int32,
	dRow []byte, dstW int,
) bool {
	if !archsimd.X86.AVX2() || dstW < 8 {
		return false
	}
	const (
		cY16  = 4769
		cRV16 = 7343
		cGU16 = 873
		cGV16 = 2183
		cBU16 = 8652
	)
	vyw0 := archsimd.BroadcastInt32x8(yw[0])
	vyw1 := archsimd.BroadcastInt32x8(yw[1])
	vyw2 := archsimd.BroadcastInt32x8(yw[2])
	vyw3 := archsimd.BroadcastInt32x8(yw[3])
	vyw4 := archsimd.BroadcastInt32x8(yw[4])
	vyw5 := archsimd.BroadcastInt32x8(yw[5])
	vcw0 := archsimd.BroadcastInt32x8(cw[0])
	vcw1 := archsimd.BroadcastInt32x8(cw[1])
	vcw2 := archsimd.BroadcastInt32x8(cw[2])
	vcw3 := archsimd.BroadcastInt32x8(cw[3])

	v2048 := archsimd.BroadcastInt32x8(2048)
	v256 := archsimd.BroadcastInt32x8(256)
	v32768 := archsimd.BroadcastInt32x8(32768)
	vZero := archsimd.BroadcastInt32x8(0)
	v255 := archsimd.BroadcastInt32x8(255)
	vcY16 := archsimd.BroadcastInt32x8(cY16)
	vcRV16 := archsimd.BroadcastInt32x8(cRV16)
	vcGU16 := archsimd.BroadcastInt32x8(cGU16)
	vcGV16 := archsimd.BroadcastInt32x8(cGV16)
	vcBU16 := archsimd.BroadcastInt32x8(cBU16)
	vAlphaFF := archsimd.BroadcastInt32x8(-16777216) // 0xFF000000

	x := 0
	for ; x+8 <= dstW; x += 8 {
		y16 := load8I16ToI32(yr0[x:]).Mul(vyw0).
			Add(load8I16ToI32(yr1[x:]).Mul(vyw1)).
			Add(load8I16ToI32(yr2[x:]).Mul(vyw2)).
			Add(load8I16ToI32(yr3[x:]).Mul(vyw3)).
			Add(load8I16ToI32(yr4[x:]).Mul(vyw4)).
			Add(load8I16ToI32(yr5[x:]).Mul(vyw5)).
			Add(v2048).ShiftAllRight(12).Max(v256)
		u16 := load8I16ToI32(ur0[x:]).Mul(vcw0).
			Add(load8I16ToI32(ur1[x:]).Mul(vcw1)).
			Add(load8I16ToI32(ur2[x:]).Mul(vcw2)).
			Add(load8I16ToI32(ur3[x:]).Mul(vcw3)).
			Add(v2048).ShiftAllRight(12)
		v16 := load8I16ToI32(vr0[x:]).Mul(vcw0).
			Add(load8I16ToI32(vr1[x:]).Mul(vcw1)).
			Add(load8I16ToI32(vr2[x:]).Mul(vcw2)).
			Add(load8I16ToI32(vr3[x:]).Mul(vcw3)).
			Add(v2048).ShiftAllRight(12)

		yy := y16.Sub(v256).Mul(vcY16)
		du := u16.Sub(v2048)
		dv := v16.Sub(v2048)

		r := yy.Add(dv.Mul(vcRV16)).Add(v32768).ShiftAllRight(16).Max(vZero).Min(v255)
		g := yy.Sub(du.Mul(vcGU16)).Sub(dv.Mul(vcGV16)).Add(v32768).ShiftAllRight(16).Max(vZero).Min(v255)
		b := yy.Add(du.Mul(vcBU16)).Add(v32768).ShiftAllRight(16).Max(vZero).Min(v255)

		rgba := r.Or(g.ShiftAllLeft(8)).Or(b.ShiftAllLeft(16)).Or(vAlphaFF)
		rgba.AsUint8x32().Store(dRow[x*4:])
	}
	yw0, yw1, yw2, yw3, yw4, yw5 := yw[0], yw[1], yw[2], yw[3], yw[4], yw[5]
	cw0, cw1, cw2, cw3 := cw[0], cw[1], cw[2], cw[3]
	for ; x < dstW; x++ {
		y16 := (int32(yr0[x])*yw0 + int32(yr1[x])*yw1 + int32(yr2[x])*yw2 +
			int32(yr3[x])*yw3 + int32(yr4[x])*yw4 + int32(yr5[x])*yw5 + 2048) >> 12
		u16 := (int32(ur0[x])*cw0 + int32(ur1[x])*cw1 + int32(ur2[x])*cw2 + int32(ur3[x])*cw3 + 2048) >> 12
		v16 := (int32(vr0[x])*cw0 + int32(vr1[x])*cw1 + int32(vr2[x])*cw2 + int32(vr3[x])*cw3 + 2048) >> 12
		if y16 < 256 {
			y16 = 256
		}
		yy := (y16 - 256) * cY16
		du := u16 - 2048
		dv := v16 - 2048
		dp := x * 4
		dRow[dp] = clampByte((yy + cRV16*dv + 32768) >> 16)
		dRow[dp+1] = clampByte((yy - cGU16*du - cGV16*dv + 32768) >> 16)
		dRow[dp+2] = clampByte((yy + cBU16*du + 32768) >> 16)
		dRow[dp+3] = 255
	}
	return true
}

func yuvVertBT709Row4SIMD(
	yr0, yr1, yr2, yr3 []int16,
	ur0, ur1, ur2, ur3 []int16,
	vr0, vr1, vr2, vr3 []int16,
	yw [4]int32, cw [4]int32,
	dRow []byte, dstW int,
) bool {
	if !archsimd.X86.AVX2() || dstW < 8 {
		return false
	}
	const (
		cY16  = 4769
		cRV16 = 7343
		cGU16 = 873
		cGV16 = 2183
		cBU16 = 8652
	)
	vyw0 := archsimd.BroadcastInt32x8(yw[0])
	vyw1 := archsimd.BroadcastInt32x8(yw[1])
	vyw2 := archsimd.BroadcastInt32x8(yw[2])
	vyw3 := archsimd.BroadcastInt32x8(yw[3])
	vcw0 := archsimd.BroadcastInt32x8(cw[0])
	vcw1 := archsimd.BroadcastInt32x8(cw[1])
	vcw2 := archsimd.BroadcastInt32x8(cw[2])
	vcw3 := archsimd.BroadcastInt32x8(cw[3])

	v2048 := archsimd.BroadcastInt32x8(2048)
	v256 := archsimd.BroadcastInt32x8(256)
	v32768 := archsimd.BroadcastInt32x8(32768)
	vZero := archsimd.BroadcastInt32x8(0)
	v255 := archsimd.BroadcastInt32x8(255)
	vcY16 := archsimd.BroadcastInt32x8(cY16)
	vcRV16 := archsimd.BroadcastInt32x8(cRV16)
	vcGU16 := archsimd.BroadcastInt32x8(cGU16)
	vcGV16 := archsimd.BroadcastInt32x8(cGV16)
	vcBU16 := archsimd.BroadcastInt32x8(cBU16)
	vAlphaFF := archsimd.BroadcastInt32x8(-16777216)

	x := 0
	for ; x+8 <= dstW; x += 8 {
		y16 := load8I16ToI32(yr0[x:]).Mul(vyw0).
			Add(load8I16ToI32(yr1[x:]).Mul(vyw1)).
			Add(load8I16ToI32(yr2[x:]).Mul(vyw2)).
			Add(load8I16ToI32(yr3[x:]).Mul(vyw3)).
			Add(v2048).ShiftAllRight(12).Max(v256)
		u16 := load8I16ToI32(ur0[x:]).Mul(vcw0).
			Add(load8I16ToI32(ur1[x:]).Mul(vcw1)).
			Add(load8I16ToI32(ur2[x:]).Mul(vcw2)).
			Add(load8I16ToI32(ur3[x:]).Mul(vcw3)).
			Add(v2048).ShiftAllRight(12)
		v16 := load8I16ToI32(vr0[x:]).Mul(vcw0).
			Add(load8I16ToI32(vr1[x:]).Mul(vcw1)).
			Add(load8I16ToI32(vr2[x:]).Mul(vcw2)).
			Add(load8I16ToI32(vr3[x:]).Mul(vcw3)).
			Add(v2048).ShiftAllRight(12)

		yy := y16.Sub(v256).Mul(vcY16)
		du := u16.Sub(v2048)
		dv := v16.Sub(v2048)

		r := yy.Add(dv.Mul(vcRV16)).Add(v32768).ShiftAllRight(16).Max(vZero).Min(v255)
		g := yy.Sub(du.Mul(vcGU16)).Sub(dv.Mul(vcGV16)).Add(v32768).ShiftAllRight(16).Max(vZero).Min(v255)
		b := yy.Add(du.Mul(vcBU16)).Add(v32768).ShiftAllRight(16).Max(vZero).Min(v255)

		rgba := r.Or(g.ShiftAllLeft(8)).Or(b.ShiftAllLeft(16)).Or(vAlphaFF)
		rgba.AsUint8x32().Store(dRow[x*4:])
	}
	yw0, yw1, yw2, yw3 := yw[0], yw[1], yw[2], yw[3]
	cw0, cw1, cw2, cw3 := cw[0], cw[1], cw[2], cw[3]
	for ; x < dstW; x++ {
		y16 := (int32(yr0[x])*yw0 + int32(yr1[x])*yw1 + int32(yr2[x])*yw2 + int32(yr3[x])*yw3 + 2048) >> 12
		u16 := (int32(ur0[x])*cw0 + int32(ur1[x])*cw1 + int32(ur2[x])*cw2 + int32(ur3[x])*cw3 + 2048) >> 12
		v16 := (int32(vr0[x])*cw0 + int32(vr1[x])*cw1 + int32(vr2[x])*cw2 + int32(vr3[x])*cw3 + 2048) >> 12
		if y16 < 256 {
			y16 = 256
		}
		yy := (y16 - 256) * cY16
		du := u16 - 2048
		dv := v16 - 2048
		dp := x * 4
		dRow[dp] = clampByte((yy + cRV16*dv + 32768) >> 16)
		dRow[dp+1] = clampByte((yy - cGU16*du - cGV16*dv + 32768) >> 16)
		dRow[dp+2] = clampByte((yy + cBU16*du + 32768) >> 16)
		dRow[dp+3] = 255
	}
	return true
}

package main

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// LogoRegion represents a verified broadcast station logo region (never a program telop).
type LogoRegion struct {
	X          int     `json:"x"`
	Y          int     `json:"y"`
	W          int     `json:"w"`
	H          int     `json:"h"`
	Confidence float64 `json:"confidence"`
	Source     string  `json:"source"` // "temporal", "profile"
	MaskB64    string  `json:"maskB64,omitempty"`
	GradB64    string  `json:"gradB64,omitempty"`

	alpha []float32
	gradX []int8
	gradY []int8
}

// LogoMask holds a pixel-accurate semi-transparent station watermark mask within Bounds.
type LogoMask struct {
	Bounds   image.Rectangle
	Alpha    []float32 // 0.0 (background) .. 1.0 (logo pixel), len = W*H
	GradX    []int8    // signed median dI/dx template, len = W*H
	GradY    []int8    // signed median dI/dy template, len = W*H
	LogoR    []float32
	LogoG    []float32
	LogoB    []float32
	HasColor bool
	Source   string
}

type LogoProfileEntry struct {
	Channel string       `json:"channel"`
	Width   int          `json:"width"`
	Height  int          `json:"height"`
	Regions []LogoRegion `json:"regions"`
}

var (
	logoProfileMu sync.RWMutex
	logoProfiles  = make(map[string]LogoProfileEntry)

	logoLearnMu       sync.Mutex
	logoLearnInflight = make(map[string]bool)
)

func encodeZlibBase64(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	var buf bytes.Buffer
	zw, err := zlib.NewWriterLevel(&buf, zlib.BestCompression)
	if err != nil {
		return ""
	}
	_, _ = zw.Write(data)
	_ = zw.Close()
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func decodeZlibBase64(b64 string, expectedLen int) []byte {
	if b64 == "" || expectedLen <= 0 {
		return nil
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil
	}
	zr, err := zlib.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	defer zr.Close()
	dec, err := io.ReadAll(io.LimitReader(zr, int64(expectedLen)+1))
	if err != nil || len(dec) != expectedLen {
		return nil
	}
	return dec
}

func hydrateLogoRegion(rg *LogoRegion) {
	if rg == nil || rg.W <= 0 || rg.H <= 0 || rg.W*rg.H > 512*512 {
		return
	}
	n := rg.W * rg.H
	if rg.MaskB64 != "" && len(rg.alpha) != n {
		if b := decodeZlibBase64(rg.MaskB64, n); len(b) == n {
			alpha := make([]float32, n)
			for i, v := range b {
				alpha[i] = float32(v) / 255.0
			}
			rg.alpha = alpha
		}
	}
	if rg.GradB64 != "" && len(rg.gradX) != n {
		if b := decodeZlibBase64(rg.GradB64, n*2); len(b) == n*2 {
			gx := make([]int8, n)
			gy := make([]int8, n)
			for i := 0; i < n; i++ {
				gx[i] = int8(b[2*i])
				gy[i] = int8(b[2*i+1])
			}
			rg.gradX = gx
			rg.gradY = gy
		}
	}
}

// LogoMaskToRegion converts an in-memory temporal LogoMask into a persistable LogoRegion.
func LogoMaskToRegion(m LogoMask) LogoRegion {
	w, h := m.Bounds.Dx(), m.Bounds.Dy()
	rg := LogoRegion{
		X:          m.Bounds.Min.X,
		Y:          m.Bounds.Min.Y,
		W:          w,
		H:          h,
		Confidence: 0.9,
		Source:     "temporal",
	}
	if w <= 0 || h <= 0 {
		return rg
	}
	n := w * h
	if len(m.Alpha) == n {
		ab := make([]byte, n)
		for i, a := range m.Alpha {
			v := int(math.Round(float64(a) * 255.0))
			if v < 0 {
				v = 0
			} else if v > 255 {
				v = 255
			}
			ab[i] = byte(v)
		}
		rg.MaskB64 = encodeZlibBase64(ab)
		rg.alpha = append([]float32(nil), m.Alpha...)
	}
	if len(m.GradX) == n && len(m.GradY) == n {
		gb := make([]byte, n*2)
		for i := 0; i < n; i++ {
			gb[2*i] = byte(m.GradX[i])
			gb[2*i+1] = byte(m.GradY[i])
		}
		rg.GradB64 = encodeZlibBase64(gb)
		rg.gradX = append([]int8(nil), m.GradX...)
		rg.gradY = append([]int8(nil), m.GradY...)
	}
	return rg
}

// normalizeLogoChannelKey canonicalizes broadcast channel names by folding fullwidth ASCII
// and normalizing whitespace without altering Japanese characters like katakana long vowels.
func normalizeLogoChannelKey(channel string) string {
	var b strings.Builder
	b.Grow(len(channel))
	prevSpace := false
	for _, r := range strings.TrimSpace(channel) {
		switch {
		case r >= 0xFF01 && r <= 0xFF5E:
			r -= 0xFEE0
		case r == 0x3000 || r == '\t' || r == '\r' || r == '\n':
			r = ' '
		}
		if r == ' ' {
			if !prevSpace && b.Len() > 0 {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		prevSpace = false
		b.WriteRune(r)
	}
	return strings.ToLower(strings.TrimSpace(b.String()))
}

func logoProfileKey(channel string, w, h int) string {
	return fmt.Sprintf("%s|%dx%d", normalizeLogoChannelKey(channel), w, h)
}

func TryBeginLogoProfileLearn(channel string, w, h int) (func(), bool) {
	ch := normalizeLogoChannelKey(channel)
	if ch == "" || w <= 0 || h <= 0 {
		return nil, false
	}
	key := fmt.Sprintf("%s|%dx%d", ch, w, h)
	logoLearnMu.Lock()
	if logoLearnInflight[key] {
		logoLearnMu.Unlock()
		return nil, false
	}
	logoLearnInflight[key] = true
	logoLearnMu.Unlock()
	return func() {
		logoLearnMu.Lock()
		delete(logoLearnInflight, key)
		logoLearnMu.Unlock()
	}, true
}

func isRectInStationLogoROI(r image.Rectangle, w, h int) bool {
	if r.Empty() || w < 320 || h < 180 {
		return false
	}
	for _, roi := range broadcastStationLogoROIs(w, h) {
		bound := image.Rect(max(0, roi.x0-4), max(0, roi.y0-4), min(w, roi.x1+4), min(h, roi.y1+4))
		if r.In(bound) {
			return true
		}
	}
	return false
}

func isValidStationLogoRegion(rg LogoRegion, w, h int) bool {
	if w < 320 || h < 180 {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(rg.Source), "vlm") {
		return false
	}
	maxW := int(math.Round(float64(w) * 0.145))
	maxH := int(math.Round(float64(h) * 0.095))
	if rg.W < 10 || rg.H < 8 || rg.W > maxW || rg.H > maxH {
		return false
	}
	return isRectInStationLogoROI(image.Rect(rg.X, rg.Y, rg.X+rg.W, rg.Y+rg.H), w, h)
}

func filterValidLogoRegions(regions []LogoRegion, w, h int) []LogoRegion {
	var valid []LogoRegion
	for _, rg := range regions {
		if !isValidStationLogoRegion(rg, w, h) {
			continue
		}
		hydrateLogoRegion(&rg)
		valid = append(valid, rg)
	}
	return valid
}

func LoadLogoProfiles(baseDir string) {
	LoadLogoProfilesFromDir(filepath.Join(baseDir, "Data"))
}

func LoadLogoProfilesFromDir(dataDir string) {
	if strings.TrimSpace(dataDir) == "" {
		return
	}
	p := filepath.Join(filepath.Clean(dataDir), "logo_profiles.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var list []LogoProfileEntry
	if err := json.Unmarshal(raw, &list); err != nil {
		return
	}
	var cleaned []LogoProfileEntry
	pruned := 0

	logoProfileMu.Lock()
	for _, ent := range list {
		if normalizeLogoChannelKey(ent.Channel) == "" || ent.Width <= 0 || ent.Height <= 0 {
			pruned += len(ent.Regions)
			continue
		}
		validRegs := filterValidLogoRegions(ent.Regions, ent.Width, ent.Height)
		pruned += len(ent.Regions) - len(validRegs)
		if len(validRegs) == 0 {
			continue
		}
		ent.Regions = validRegs
		logoProfiles[logoProfileKey(ent.Channel, ent.Width, ent.Height)] = ent
		cleaned = append(cleaned, ent)
	}
	logoProfileMu.Unlock()

	if pruned > 0 {
		logMsg("[logo] Pruned %d invalid/unverified logo profile region(s)", pruned)
		if b, mErr := json.MarshalIndent(cleaned, "", "  "); mErr == nil {
			_ = atomicWriteFile(p, b, 0644)
		}
	}
}

func SaveLogoProfile(baseDir, channel string, w, h int, regions []LogoRegion) {
	SaveLogoProfileToDir(filepath.Join(baseDir, "Data"), channel, w, h, regions)
}

func SaveLogoProfileToDir(dataDir, channel string, w, h int, regions []LogoRegion) {
	if strings.TrimSpace(dataDir) == "" {
		return
	}
	ch := strings.TrimSpace(channel)
	if normalizeLogoChannelKey(ch) == "" || w <= 0 || h <= 0 {
		return
	}
	validRegs := filterValidLogoRegions(regions, w, h)
	if len(validRegs) == 0 {
		return
	}
	key := logoProfileKey(ch, w, h)
	logoProfileMu.Lock()
	logoProfiles[key] = LogoProfileEntry{
		Channel: ch,
		Width:   w,
		Height:  h,
		Regions: validRegs,
	}
	list := make([]LogoProfileEntry, 0, len(logoProfiles))
	for _, v := range logoProfiles {
		list = append(list, v)
	}
	logoProfileMu.Unlock()

	dir := filepath.Clean(dataDir)
	_ = os.MkdirAll(dir, 0755)
	if b, err := json.MarshalIndent(list, "", "  "); err == nil {
		_ = atomicWriteFile(filepath.Join(dir, "logo_profiles.json"), b, 0644)
	}
}

func GetCachedLogoRegions(channel string, w, h int) ([]LogoRegion, bool) {
	if normalizeLogoChannelKey(channel) == "" || w <= 0 || h <= 0 {
		return nil, false
	}
	logoProfileMu.RLock()
	ent, ok := logoProfiles[logoProfileKey(channel, w, h)]
	logoProfileMu.RUnlock()
	if !ok {
		return nil, false
	}
	return ent.Regions, true
}

func HasVerifiedLogoMask(channel string, w, h int) bool {
	regs, ok := GetCachedLogoRegions(channel, w, h)
	if !ok || len(regs) == 0 {
		return false
	}
	for _, rg := range regs {
		if len(rg.alpha) == rg.W*rg.H && rg.W > 0 && rg.H > 0 {
			return true
		}
	}
	return false
}

type cornerROI struct {
	x0, y0, x1, y1 int
	name           string
}

// broadcastStationLogoROIs restricts automatic search strictly to top-right and top-left
// outer margins where Japanese TV station watermarks sit (never bottom corners where telops sit).
func broadcastStationLogoROIs(w, h int) []cornerROI {
	if w < 320 || h < 180 {
		return nil
	}
	mx := max(6, int(math.Round(float64(w)*0.012)))
	my := max(6, int(math.Round(float64(h)*0.012)))
	rw := max(32, int(math.Round(float64(w)*0.165)))
	rh := max(20, int(math.Round(float64(h)*0.125)))
	return []cornerROI{
		{x0: w - mx - rw, y0: my, x1: w - mx, y1: my + rh, name: "top_right"},
		{x0: mx, y0: my, x1: mx + rw, y1: my + rh, name: "top_left"},
	}
}

func parallelRows(h, minParallelH int, fn func(yStart, yEnd int)) {
	workers := 1
	if h >= minParallelH {
		workers = min(8, runtime.GOMAXPROCS(0))
	}
	if workers <= 1 {
		fn(0, h)
		return
	}
	chunk := (h + workers - 1) / workers
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		ys := w * chunk
		if ys >= h {
			break
		}
		ye := min(h, ys+chunk)
		wg.Add(1)
		go func(sY, eY int) {
			defer wg.Done()
			fn(sY, eY)
		}(ys, ye)
	}
	wg.Wait()
}

func sortFloat32Small(a []float32) {
	for i := 1; i < len(a); i++ {
		v := a[i]
		j := i - 1
		for j >= 0 && a[j] > v {
			a[j+1] = a[j]
			j--
		}
		a[j+1] = v
	}
}

// medianUpperFloat32 returns sorted[len(a)/2], matching insertion-sort median selection.
func medianUpperFloat32(a []float32) float32 {
	switch len(a) {
	case 0:
		return 0
	case 1:
		return a[0]
	case 2:
		if a[0] > a[1] {
			return a[0]
		}
		return a[1]
	case 3:
		a0, a1, a2 := a[0], a[1], a[2]
		if a0 > a1 {
			a0, a1 = a1, a0
		}
		if a1 > a2 {
			a1, a2 = a2, a1
		}
		if a0 > a1 {
			a0, a1 = a1, a0
		}
		return a1
	case 4:
		a0, a1, a2, a3 := a[0], a[1], a[2], a[3]
		if a0 > a2 {
			a0, a2 = a2, a0
		}
		if a1 > a3 {
			a1, a3 = a3, a1
		}
		if a0 > a1 {
			a0, a1 = a1, a0
		}
		if a2 > a3 {
			a2, a3 = a3, a2
		}
		if a1 > a2 {
			a1, a2 = a2, a1
		}
		return a2
	case 5:
		a0, a1, a2, a3, a4 := a[0], a[1], a[2], a[3], a[4]
		if a0 > a1 {
			a0, a1 = a1, a0
		}
		if a3 > a4 {
			a3, a4 = a4, a3
		}
		if a2 > a4 {
			a2, a4 = a4, a2
		}
		if a2 > a3 {
			a2, a3 = a3, a2
		}
		if a1 > a4 {
			a1, a4 = a4, a1
		}
		if a0 > a3 {
			a0, a3 = a3, a0
		}
		if a0 > a2 {
			a0, a2 = a2, a0
		}
		if a1 > a3 {
			a1, a3 = a3, a1
		}
		if a1 > a2 {
			a1, a2 = a2, a1
		}
		return a2
	case 6:
		a0, a1, a2, a3, a4, a5 := a[0], a[1], a[2], a[3], a[4], a[5]
		if a1 > a2 {
			a1, a2 = a2, a1
		}
		if a0 > a2 {
			a0, a2 = a2, a0
		}
		if a0 > a1 {
			a0, a1 = a1, a0
		}
		if a4 > a5 {
			a4, a5 = a5, a4
		}
		if a3 > a5 {
			a3, a5 = a5, a3
		}
		if a3 > a4 {
			a3, a4 = a4, a3
		}
		if a0 > a3 {
			a0, a3 = a3, a0
		}
		if a1 > a4 {
			a1, a4 = a4, a1
		}
		if a2 > a5 {
			a2, a5 = a5, a2
		}
		if a2 > a4 {
			a2, a4 = a4, a2
		}
		if a1 > a3 {
			a1, a3 = a3, a1
		}
		if a2 > a3 {
			a2, a3 = a3, a2
		}
		return a3
	default:
		sortFloat32Small(a)
		return a[len(a)/2]
	}
}

type rgb32 struct {
	r, g, b float32
}

type inpaintScratch struct {
	buf     []rgb32
	fixed   []bool
	freeIdx []int
}

type logoROIScratch struct {
	lum     []float32
	rawHits []bool
	medGX   []float32
	medGY   []float32
}

var (
	inpaintScratchPool sync.Pool
	logoROIScratchPool sync.Pool
)

func clampU8Int32(v int32) uint8 {
	if uint32(v) > 255 {
		if v < 0 {
			return 0
		}
		return 255
	}
	return uint8(v)
}

func toNRGBA(img image.Image) *image.NRGBA {
	if img == nil {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	if w <= 0 || h <= 0 {
		return out
	}
	switch src := img.(type) {
	case *image.NRGBA:
		if b.Min.X == src.Rect.Min.X && b.Min.Y == src.Rect.Min.Y && src.Stride == out.Stride && len(src.Pix) >= len(out.Pix) && b.Min.X == 0 && b.Min.Y == 0 {
			copy(out.Pix, src.Pix[:len(out.Pix)])
			return out
		}
		rowBytes := w * 4
		for y := 0; y < h; y++ {
			sOff := src.PixOffset(b.Min.X, b.Min.Y+y)
			dOff := y * out.Stride
			copy(out.Pix[dOff:dOff+rowBytes], src.Pix[sOff:sOff+rowBytes])
		}
		return out
	case *image.RGBA:
		parallelRows(h, 256, func(yStart, yEnd int) {
			rowBytes := w * 4
			for y := yStart; y < yEnd; y++ {
				sOff := src.PixOffset(b.Min.X, b.Min.Y+y)
				dOff := y * out.Stride
				sRow := src.Pix[sOff : sOff+rowBytes]
				dRow := out.Pix[dOff : dOff+rowBytes]
				_ = sRow[rowBytes-1]
				_ = dRow[rowBytes-1]
				for i := 0; i < rowBytes; i += 4 {
					a := sRow[i+3]
					if a == 255 {
						dRow[i] = sRow[i]
						dRow[i+1] = sRow[i+1]
						dRow[i+2] = sRow[i+2]
						dRow[i+3] = 255
					} else if a == 0 {
						dRow[i] = 0
						dRow[i+1] = 0
						dRow[i+2] = 0
						dRow[i+3] = 0
					} else {
						au := uint32(a)
						half := au / 2
						dRow[i] = uint8(min(uint32(255), (uint32(sRow[i])*255+half)/au))
						dRow[i+1] = uint8(min(uint32(255), (uint32(sRow[i+1])*255+half)/au))
						dRow[i+2] = uint8(min(uint32(255), (uint32(sRow[i+2])*255+half)/au))
						dRow[i+3] = a
					}
				}
			}
		})
		return out
	case *image.YCbCr:
		ratio := src.SubsampleRatio
		switch ratio {
		case image.YCbCrSubsampleRatio444, image.YCbCrSubsampleRatio422,
			image.YCbCrSubsampleRatio420, image.YCbCrSubsampleRatio440,
			image.YCbCrSubsampleRatio411, image.YCbCrSubsampleRatio410:
			if ratio == image.YCbCrSubsampleRatio420 && b.Min.X >= 0 && b.Min.Y >= 0 && b.Min.X%2 == 0 && b.Min.Y%2 == 0 {
				parallelRows(h, 256, func(yStart, yEnd int) {
					rowBytes := w * 4
					cCols := (w + 1) / 2
					convertSingleRow := func(y int) {
						ay := b.Min.Y + y
						yi := src.YOffset(b.Min.X, ay)
						ci := src.COffset(b.Min.X, ay)
						dOff := y * out.Stride
						yRow := src.Y[yi : yi+w]
						dRow := out.Pix[dOff : dOff+rowBytes]
						cbRow := src.Cb[ci : ci+cCols]
						crRow := src.Cr[ci : ci+cCols]
						_ = yRow[w-1]
						_ = dRow[rowBytes-1]
						_ = cbRow[cCols-1]
						_ = crRow[cCols-1]
						x := 0
						for ; x+1 < w; x += 2 {
							cx := x >> 1
							cb1 := int32(cbRow[cx]) - 128
							cr1 := int32(crRow[cx]) - 128
							rAdd := 91881 * cr1
							gAdd := -22554*cb1 - 46802*cr1
							bAdd := 116130 * cb1
							dp := x * 4
							yy0 := int32(yRow[x]) * 0x10101
							dRow[dp] = clampU8Int32((yy0 + rAdd) >> 16)
							dRow[dp+1] = clampU8Int32((yy0 + gAdd) >> 16)
							dRow[dp+2] = clampU8Int32((yy0 + bAdd) >> 16)
							dRow[dp+3] = 255
							yy1 := int32(yRow[x+1]) * 0x10101
							dRow[dp+4] = clampU8Int32((yy1 + rAdd) >> 16)
							dRow[dp+5] = clampU8Int32((yy1 + gAdd) >> 16)
							dRow[dp+6] = clampU8Int32((yy1 + bAdd) >> 16)
							dRow[dp+7] = 255
						}
						if x < w {
							cx := x >> 1
							cb1 := int32(cbRow[cx]) - 128
							cr1 := int32(crRow[cx]) - 128
							yy1 := int32(yRow[x]) * 0x10101
							dp := x * 4
							dRow[dp] = clampU8Int32((yy1 + 91881*cr1) >> 16)
							dRow[dp+1] = clampU8Int32((yy1 - 22554*cb1 - 46802*cr1) >> 16)
							dRow[dp+2] = clampU8Int32((yy1 + 116130*cb1) >> 16)
							dRow[dp+3] = 255
						}
					}
					y := yStart
					if y&1 != 0 && y < yEnd {
						convertSingleRow(y)
						y++
					}
					for ; y+1 < yEnd; y += 2 {
						ay := b.Min.Y + y
						yi0 := src.YOffset(b.Min.X, ay)
						yi1 := yi0 + src.YStride
						ci := src.COffset(b.Min.X, ay)
						dOff0 := y * out.Stride
						dOff1 := dOff0 + out.Stride
						yRow0 := src.Y[yi0 : yi0+w]
						yRow1 := src.Y[yi1 : yi1+w]
						dRow0 := out.Pix[dOff0 : dOff0+rowBytes]
						dRow1 := out.Pix[dOff1 : dOff1+rowBytes]
						cbRow := src.Cb[ci : ci+cCols]
						crRow := src.Cr[ci : ci+cCols]
						_ = yRow0[w-1]
						_ = yRow1[w-1]
						_ = dRow0[rowBytes-1]
						_ = dRow1[rowBytes-1]
						_ = cbRow[cCols-1]
						_ = crRow[cCols-1]
						x := 0
						for ; x+1 < w; x += 2 {
							cx := x >> 1
							cb1 := int32(cbRow[cx]) - 128
							cr1 := int32(crRow[cx]) - 128
							rAdd := 91881 * cr1
							gAdd := -22554*cb1 - 46802*cr1
							bAdd := 116130 * cb1
							dp := x * 4

							y00 := int32(yRow0[x]) * 0x10101
							dRow0[dp] = clampU8Int32((y00 + rAdd) >> 16)
							dRow0[dp+1] = clampU8Int32((y00 + gAdd) >> 16)
							dRow0[dp+2] = clampU8Int32((y00 + bAdd) >> 16)
							dRow0[dp+3] = 255

							y01 := int32(yRow0[x+1]) * 0x10101
							dRow0[dp+4] = clampU8Int32((y01 + rAdd) >> 16)
							dRow0[dp+5] = clampU8Int32((y01 + gAdd) >> 16)
							dRow0[dp+6] = clampU8Int32((y01 + bAdd) >> 16)
							dRow0[dp+7] = 255

							y10 := int32(yRow1[x]) * 0x10101
							dRow1[dp] = clampU8Int32((y10 + rAdd) >> 16)
							dRow1[dp+1] = clampU8Int32((y10 + gAdd) >> 16)
							dRow1[dp+2] = clampU8Int32((y10 + bAdd) >> 16)
							dRow1[dp+3] = 255

							y11 := int32(yRow1[x+1]) * 0x10101
							dRow1[dp+4] = clampU8Int32((y11 + rAdd) >> 16)
							dRow1[dp+5] = clampU8Int32((y11 + gAdd) >> 16)
							dRow1[dp+6] = clampU8Int32((y11 + bAdd) >> 16)
							dRow1[dp+7] = 255
						}
						if x < w {
							cx := x >> 1
							cb1 := int32(cbRow[cx]) - 128
							cr1 := int32(crRow[cx]) - 128
							rAdd := 91881 * cr1
							gAdd := -22554*cb1 - 46802*cr1
							bAdd := 116130 * cb1
							dp := x * 4

							y00 := int32(yRow0[x]) * 0x10101
							dRow0[dp] = clampU8Int32((y00 + rAdd) >> 16)
							dRow0[dp+1] = clampU8Int32((y00 + gAdd) >> 16)
							dRow0[dp+2] = clampU8Int32((y00 + bAdd) >> 16)
							dRow0[dp+3] = 255

							y10 := int32(yRow1[x]) * 0x10101
							dRow1[dp] = clampU8Int32((y10 + rAdd) >> 16)
							dRow1[dp+1] = clampU8Int32((y10 + gAdd) >> 16)
							dRow1[dp+2] = clampU8Int32((y10 + bAdd) >> 16)
							dRow1[dp+3] = 255
						}
					}
					if y < yEnd {
						convertSingleRow(y)
					}
				})
				return out
			}
			parallelRows(h, 256, func(yStart, yEnd int) {
				rowBytes := w * 4
				for y := yStart; y < yEnd; y++ {
					ay := b.Min.Y + y
					yi := src.YOffset(b.Min.X, ay)
					dOff := y * out.Stride
					yRow := src.Y[yi : yi+w]
					dRow := out.Pix[dOff : dOff+rowBytes]
					_ = yRow[w-1]
					_ = dRow[rowBytes-1]
					switch ratio {
					case image.YCbCrSubsampleRatio444:
						ci := src.COffset(b.Min.X, ay)
						cbRow := src.Cb[ci : ci+w]
						crRow := src.Cr[ci : ci+w]
						_ = cbRow[w-1]
						_ = crRow[w-1]
						for x := 0; x < w; x++ {
							yy1 := int32(yRow[x]) * 0x10101
							cb1 := int32(cbRow[x]) - 128
							cr1 := int32(crRow[x]) - 128
							dp := x * 4
							dRow[dp] = clampU8Int32((yy1 + 91881*cr1) >> 16)
							dRow[dp+1] = clampU8Int32((yy1 - 22554*cb1 - 46802*cr1) >> 16)
							dRow[dp+2] = clampU8Int32((yy1 + 116130*cb1) >> 16)
							dRow[dp+3] = 255
						}
					case image.YCbCrSubsampleRatio420, image.YCbCrSubsampleRatio422:
						cBase := src.COffset(b.Min.X, ay)
						minXHalf := b.Min.X / 2
						// Fast pair path when aligned to even chroma boundary
						if b.Min.X%2 == 0 {
							cCols := (w + 1) / 2
							cbRow := src.Cb[cBase : cBase+cCols]
							crRow := src.Cr[cBase : cBase+cCols]
							x := 0
							for ; x+1 < w; x += 2 {
								cx := x >> 1
								cb1 := int32(cbRow[cx]) - 128
								cr1 := int32(crRow[cx]) - 128
								rAdd := 91881 * cr1
								gAdd := -22554*cb1 - 46802*cr1
								bAdd := 116130 * cb1
								yy0 := int32(yRow[x]) * 0x10101
								dp := x * 4
								dRow[dp] = clampU8Int32((yy0 + rAdd) >> 16)
								dRow[dp+1] = clampU8Int32((yy0 + gAdd) >> 16)
								dRow[dp+2] = clampU8Int32((yy0 + bAdd) >> 16)
								dRow[dp+3] = 255
								yy1 := int32(yRow[x+1]) * 0x10101
								dRow[dp+4] = clampU8Int32((yy1 + rAdd) >> 16)
								dRow[dp+5] = clampU8Int32((yy1 + gAdd) >> 16)
								dRow[dp+6] = clampU8Int32((yy1 + bAdd) >> 16)
								dRow[dp+7] = 255
							}
							if x < w {
								cx := x >> 1
								yy1 := int32(yRow[x]) * 0x10101
								cb1 := int32(cbRow[cx]) - 128
								cr1 := int32(crRow[cx]) - 128
								dp := x * 4
								dRow[dp] = clampU8Int32((yy1 + 91881*cr1) >> 16)
								dRow[dp+1] = clampU8Int32((yy1 - 22554*cb1 - 46802*cr1) >> 16)
								dRow[dp+2] = clampU8Int32((yy1 + 116130*cb1) >> 16)
								dRow[dp+3] = 255
							}
						} else {
							for x := 0; x < w; x++ {
								ci := cBase + (b.Min.X+x)/2 - minXHalf
								yy1 := int32(yRow[x]) * 0x10101
								cb1 := int32(src.Cb[ci]) - 128
								cr1 := int32(src.Cr[ci]) - 128
								dp := x * 4
								dRow[dp] = clampU8Int32((yy1 + 91881*cr1) >> 16)
								dRow[dp+1] = clampU8Int32((yy1 - 22554*cb1 - 46802*cr1) >> 16)
								dRow[dp+2] = clampU8Int32((yy1 + 116130*cb1) >> 16)
								dRow[dp+3] = 255
							}
						}
					default:
						for x := 0; x < w; x++ {
							ci := src.COffset(b.Min.X+x, ay)
							r, g, bl := color.YCbCrToRGB(yRow[x], src.Cb[ci], src.Cr[ci])
							dp := x * 4
							dRow[dp] = r
							dRow[dp+1] = g
							dRow[dp+2] = bl
							dRow[dp+3] = 255
						}
					}
				}
			})
			return out
		}
	}
	draw.Draw(out, out.Bounds(), img, b.Min, draw.Src)
	return out
}

func pixelLuma(c color.NRGBA) float64 {
	return 0.2126*float64(c.R) + 0.7152*float64(c.G) + 0.0722*float64(c.B)
}

func imgLumaAt(img *image.NRGBA, x, y int) float64 {
	off := img.PixOffset(x, y)
	return 0.2126*float64(img.Pix[off]) + 0.7152*float64(img.Pix[off+1]) + 0.0722*float64(img.Pix[off+2])
}

// isLikelyOpaqueTelop rejects solid opaque banners (e.g., black/white title bars)
// by checking whether pixels inside the candidate box have near-zero temporal variation across
// diverse frames AND high solid-fill density.
func isLikelyOpaqueTelop(frames []*image.NRGBA, rect image.Rectangle) bool {
	if len(frames) < 2 {
		return true
	}
	w, h := rect.Dx(), rect.Dy()
	if w <= 0 || h <= 0 {
		return true
	}
	total := 0
	opaqueCount := 0
	opaqueSatCount := 0
	for y := rect.Min.Y; y < rect.Max.Y; y += 2 {
		for x := rect.Min.X; x < rect.Max.X; x += 2 {
			total++
			var minY, maxY float64 = 255, 0
			var sumSat float64
			for _, f := range frames {
				off := f.PixOffset(x, y)
				r, g, bl := f.Pix[off], f.Pix[off+1], f.Pix[off+2]
				yv := 0.2126*float64(r) + 0.7152*float64(g) + 0.0722*float64(bl)
				if yv < minY {
					minY = yv
				}
				if yv > maxY {
					maxY = yv
				}
				cmax := math.Max(float64(r), math.Max(float64(g), float64(bl)))
				cmin := math.Min(float64(r), math.Min(float64(g), float64(bl)))
				if cmax > 20 {
					sumSat += (cmax - cmin) / cmax
				}
			}
			lumaSpan := maxY - minY
			if lumaSpan < 6.0 {
				opaqueCount++
			}
			if lumaSpan < 14.0 && sumSat/float64(len(frames)) > 0.35 {
				opaqueSatCount++
			}
		}
	}
	if total == 0 {
		return true
	}
	opaqueRatio := float64(opaqueCount) / float64(total)
	opaqueSatRatio := float64(opaqueSatCount) / float64(total)
	return opaqueRatio > 0.55 || opaqueSatRatio > 0.45
}

// isLogoPresentInImage checks whether the learned signed-gradient watermark template is actively
// displayed in img inside rect (rejecting CM, logo-off, or solid-fade frames).
func isLogoPresentInImage(img *image.NRGBA, rect image.Rectangle, gradX, gradY []int8, minCos, minFrac float64) bool {
	if img == nil || rect.Empty() {
		return false
	}
	mw, mh := rect.Dx(), rect.Dy()
	if mw < 4 || mh < 4 || len(gradX) != mw*mh || len(gradY) != mw*mh {
		return false
	}
	if !rect.In(img.Bounds()) {
		return false
	}

	evalAtThresh := func(thresh float64) (dot, tNorm2, fNorm2 float64, aligned, strong int) {
		for ly := 1; ly < mh-1; ly++ {
			y := rect.Min.Y + ly
			rowOff := ly * mw
			for lx := 1; lx < mw-1; lx++ {
				mgx := float64(gradX[rowOff+lx])
				mgy := float64(gradY[rowOff+lx])
				sm := math.Sqrt(mgx*mgx + mgy*mgy)
				if sm < thresh {
					continue
				}
				strong++
				x := rect.Min.X + lx
				gx := imgLumaAt(img, x+1, y) - imgLumaAt(img, x-1, y)
				gy := imgLumaAt(img, x, y+1) - imgLumaAt(img, x, y-1)
				fm := math.Sqrt(gx*gx + gy*gy)
				if capMag := sm * 2.5; fm > capMag && fm > 0 {
					scale := capMag / fm
					gx *= scale
					gy *= scale
					fm = capMag
				}
				dp := gx*mgx + gy*mgy
				dot += dp
				tNorm2 += sm * sm
				fNorm2 += fm * fm
				if dp/sm >= 2.0 {
					aligned++
				}
			}
		}
		return dot, tNorm2, fNorm2, aligned, strong
	}

	dot, tNorm2, fNorm2, aligned, strong := evalAtThresh(7.0)
	if strong < 16 {
		dot, tNorm2, fNorm2, aligned, strong = evalAtThresh(4.5)
	}
	if strong < 8 || tNorm2 <= 1e-6 || fNorm2 <= 1e-6 {
		return false
	}
	cos := dot / math.Sqrt(tNorm2*fNorm2)
	frac := float64(aligned) / float64(strong)
	return cos >= minCos && frac >= minFrac
}

// DetectStaticLogoMasksFromFrames analyzes multiple temporally separated frames (ideally 5..12)
// to isolate ONLY persistent, semi-transparent broadcast station watermarks in top-right/top-left.
func DetectStaticLogoMasksFromFrames(frames []*image.NRGBA) []LogoMask {
	if len(frames) < 3 {
		return nil
	}
	w, h := frames[0].Bounds().Dx(), frames[0].Bounds().Dy()
	return detectStaticLogoMasksFromStrips(frames, w, h)
}

func selectDistinctROIFrames(frames []*image.NRGBA, x0, y0, x1, y1 int) []*image.NRGBA {
	sw := (x1 - x0 + 2) / 3
	sh := (y1 - y0 + 2) / 3
	nSamp := sw * sh
	if nSamp <= 0 {
		return nil
	}
	var distinct []*image.NRGBA
	var distinctLuma [][]float32
	for _, f := range frames {
		if f == nil {
			continue
		}
		fb := f.Bounds()
		if x0 < fb.Min.X || y0 < fb.Min.Y || x1 > fb.Max.X || y1 > fb.Max.Y {
			continue
		}
		cur := make([]float32, nSamp)
		pix := f.Pix
		stride := f.Stride
		si := 0
		for y := y0; y < y1; y += 3 {
			pRow := (y - fb.Min.Y) * stride
			for x := x0; x < x1; x += 3 {
				off := pRow + (x-fb.Min.X)*4
				cur[si] = float32(0.2126)*float32(pix[off]) + float32(0.7152)*float32(pix[off+1]) + float32(0.0722)*float32(pix[off+2])
				si++
			}
		}
		if len(distinct) == 0 {
			distinct = append(distinct, f)
			distinctLuma = append(distinctLuma, cur)
			continue
		}
		diverseFromAll := true
		minTotal := float64(nSamp) * 8.0
		for _, prev := range distinctLuma {
			var diffSum float32
			for k := 0; k < nSamp; k++ {
				d := cur[k] - prev[k]
				if d < 0 {
					d = -d
				}
				diffSum += d
			}
			if float64(diffSum) < minTotal {
				diverseFromAll = false
				break
			}
		}
		if diverseFromAll {
			distinct = append(distinct, f)
			distinctLuma = append(distinctLuma, cur)
		}
	}
	return distinct
}

func detectStaticLogoMasksFromStrips(frames []*image.NRGBA, fullW, fullH int) []LogoMask {
	if len(frames) < 3 || fullW < 320 || fullH < 180 {
		return nil
	}
	stripH := frames[0].Bounds().Dy()
	rois := broadcastStationLogoROIs(fullW, fullH)
	if len(rois) == 0 {
		return nil
	}
	minDistinct := 3
	if len(frames) >= 8 {
		minDistinct = 4
	}
	maxBW := int(math.Round(float64(fullW) * 0.145))
	maxBH := int(math.Round(float64(fullH) * 0.095))

	roiMasks := make([][]LogoMask, len(rois))
	processROI := func(ri int) {
		roi := rois[ri]
		x0 := max(2, roi.x0)
		y0 := max(2, roi.y0)
		x1 := min(fullW-2, roi.x1)
		y1 := min(stripH-2, roi.y1)
		rw, rh := x1-x0, y1-y0
		if rw < 20 || rh < 14 {
			return
		}

		distinct := selectDistinctROIFrames(frames, x0, y0, x1, y1)
		if len(distinct) < minDistinct {
			return
		}
		n := len(distinct)
		plane := rw * rh
		totalLum := n * plane

		var sc *logoROIScratch
		if p := logoROIScratchPool.Get(); p != nil {
			sc = p.(*logoROIScratch)
		} else {
			sc = &logoROIScratch{}
		}
		if cap(sc.lum) < totalLum {
			sc.lum = make([]float32, totalLum)
		}
		if cap(sc.rawHits) < plane {
			sc.rawHits = make([]bool, plane)
		}
		if cap(sc.medGX) < plane {
			sc.medGX = make([]float32, plane)
		}
		if cap(sc.medGY) < plane {
			sc.medGY = make([]float32, plane)
		}
		lumAll := sc.lum[:totalLum]
		rawHits := sc.rawHits[:plane]
		clear(rawHits)
		medGX := sc.medGX[:plane]
		medGY := sc.medGY[:plane]
		defer func() {
			if cap(sc.lum) <= 4*1024*1024 {
				logoROIScratchPool.Put(sc)
			}
		}()

		var roiLumasBuf [16][]float32
		roiLumas := roiLumasBuf[:0]
		if n > len(roiLumasBuf) {
			roiLumas = make([][]float32, 0, n)
		}
		for fi, f := range distinct {
			lum := lumAll[fi*plane : (fi+1)*plane]
			stride := f.Stride
			pix := f.Pix
			for ly := 0; ly < rh; ly++ {
				y := y0 + ly
				row := ly * rw
				pRow := (y-f.Rect.Min.Y)*stride + (x0-f.Rect.Min.X)*4
				for lx := 0; lx < rw; lx++ {
					off := pRow + lx*4
					lum[row+lx] = float32(0.2126)*float32(pix[off]) + float32(0.7152)*float32(pix[off+1]) + float32(0.0722)*float32(pix[off+2])
				}
			}
			roiLumas = append(roiLumas, lum)
		}

		minAligned := max(3, int(math.Ceil(float64(n)*0.58)))
		scanRows := func(rStart, rEnd int) {
			var gxsBuf, gysBuf, sgxBuf, sgyBuf [16]float32
			var gxs, gys, sgx, sgy []float32
			if n <= len(gxsBuf) {
				gxs, gys = gxsBuf[:n], gysBuf[:n]
				if n > 6 {
					sgx, sgy = sgxBuf[:n], sgyBuf[:n]
				}
			} else {
				gxs = make([]float32, n)
				gys = make([]float32, n)
				sgx = make([]float32, n)
				sgy = make([]float32, n)
			}
			for ly := rStart + 1; ly < rEnd+1; ly++ {
				row := ly * rw
				for lx := 1; lx < rw-1; lx++ {
					idx := row + lx
					var maxX2, maxY2 float32
					for fi := 0; fi < n; fi++ {
						lum := roiLumas[fi]
						gx := lum[idx+1] - lum[idx-1]
						gy := lum[idx+rw] - lum[idx-rw]
						gxs[fi] = gx
						gys[fi] = gy
						if t := gx * gx; t > maxX2 {
							maxX2 = t
						}
						if t := gy * gy; t > maxY2 {
							maxY2 = t
						}
					}
					// Exact upper bound: mgx^2 <= maxX2 and mgy^2 <= maxY2.
					if maxX2+maxY2 < 25.0 {
						continue
					}
					var mgx, mgy float32
					if n <= 6 {
						mgx = medianUpperFloat32(gxs)
						mgy = medianUpperFloat32(gys)
					} else {
						copy(sgx, gxs)
						copy(sgy, gys)
						mgx = medianUpperFloat32(sgx)
						mgy = medianUpperFloat32(sgy)
					}
					sm2 := mgx*mgx + mgy*mgy
					if sm2 < 25.0 {
						continue
					}
					sm := float32(math.Sqrt(float64(sm2)))
					minDot := sm * float32(2.5)
					if t := sm2 * float32(0.40); t > minDot {
						minDot = t
					}
					aligned := 0
					for fi := 0; fi < n; fi++ {
						if gxs[fi]*mgx+gys[fi]*mgy >= minDot {
							aligned++
						}
					}
					if aligned >= minAligned {
						rawHits[idx] = true
						medGX[idx] = mgx
						medGY[idx] = mgy
					}
				}
			}
		}
		if rh > 2 {
			parallelRows(rh-2, 32, scanRows)
		}

		type corePt struct {
			lx, ly int
			gx, gy float64
		}
		var core []corePt
		minX, minY := x1, y1
		maxX, maxY := x0-1, y0-1
		borderTouch := 0

		for ly := 2; ly < rh-2; ly++ {
			for lx := 2; lx < rw-2; lx++ {
				idx := ly*rw + lx
				if !rawHits[idx] {
					continue
				}
				nb := 0
				for dy := -2; dy <= 2; dy++ {
					dRow := (ly + dy) * rw
					for dx := -2; dx <= 2; dx++ {
						if rawHits[dRow+lx+dx] {
							nb++
						}
					}
				}
				if nb < 4 {
					continue
				}
				core = append(core, corePt{lx: lx, ly: ly, gx: float64(medGX[idx]), gy: float64(medGY[idx])})
				x, y := x0+lx, y0+ly
				if x < minX {
					minX = x
				}
				if x > maxX {
					maxX = x
				}
				if y < minY {
					minY = y
				}
				if y > maxY {
					maxY = y
				}
				if lx <= 2 || lx >= rw-3 || ly <= 2 || ly >= rh-3 {
					borderTouch++
				}
			}
		}

		if len(core) < 24 || maxX <= minX || maxY <= minY {
			return
		}
		if float64(borderTouch) > float64(len(core))*0.15 {
			return
		}
		bw := maxX - minX + 1
		bh := maxY - minY + 1
		if bw < 10 || bh < 8 || bw > maxBW || bh > maxBH {
			return
		}
		density := float64(len(core)) / float64(bw*bh)
		if density < 0.06 || density > 0.85 {
			return
		}

		candRect := image.Rect(max(2, minX-3), max(2, minY-3), min(fullW-2, maxX+4), min(stripH-2, maxY+4))
		mw, mh := candRect.Dx(), candRect.Dy()
		if mw < 10 || mh < 8 {
			return
		}
		alpha := make([]float32, mw*mh)
		gradX := make([]int8, mw*mh)
		gradY := make([]int8, mw*mh)

		for _, pt := range core {
			gx := x0 + pt.lx
			gy := y0 + pt.ly
			if gx < candRect.Min.X || gx >= candRect.Max.X || gy < candRect.Min.Y || gy >= candRect.Max.Y {
				continue
			}
			cx := gx - candRect.Min.X
			cy := gy - candRect.Min.Y
			gradX[cy*mw+cx] = int8(math.Max(-127, math.Min(127, math.Round(pt.gx))))
			gradY[cy*mw+cx] = int8(math.Max(-127, math.Min(127, math.Round(pt.gy))))
			for dy := -1; dy <= 1; dy++ {
				for dx := -1; dx <= 1; dx++ {
					nx, ny := cx+dx, cy+dy
					if nx >= 0 && nx < mw && ny >= 0 && ny < mh {
						alpha[ny*mw+nx] = 1.0
					}
				}
			}
		}

		var onFrames []*image.NRGBA
		for _, f := range distinct {
			if isLogoPresentInImage(f, candRect, gradX, gradY, 0.30, 0.50) {
				onFrames = append(onFrames, f)
			}
		}
		if len(onFrames) < max(3, int(math.Ceil(float64(n)*0.50))) {
			return
		}
		if isLikelyOpaqueTelop(onFrames, candRect) {
			return
		}

		// Verify genuine background diversity outside the candidate box across active frames
		maxPairDiff := 0.0
		for i := 0; i < len(onFrames); i++ {
			for j := i + 1; j < len(onFrames); j++ {
				var dSum float64
				cnt := 0
				for y := y0; y < y1; y += 3 {
					for x := x0; x < x1; x += 3 {
						if x >= candRect.Min.X && x < candRect.Max.X && y >= candRect.Min.Y && y < candRect.Max.Y {
							continue
						}
						dSum += math.Abs(imgLumaAt(onFrames[i], x, y) - imgLumaAt(onFrames[j], x, y))
						cnt++
					}
				}
				if cnt > 0 {
					if diff := dSum / float64(cnt); diff > maxPairDiff {
						maxPairDiff = diff
					}
				}
			}
		}
		if maxPairDiff < 18.0 {
			return
		}

		roiMasks[ri] = []LogoMask{{
			Bounds: candRect,
			Alpha:  alpha,
			GradX:  gradX,
			GradY:  gradY,
			Source: "temporal",
		}}
	}

	if len(rois) > 1 && runtime.GOMAXPROCS(0) > 1 {
		var wg sync.WaitGroup
		for ri := range rois {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				processROI(idx)
			}(ri)
		}
		wg.Wait()
	} else {
		for ri := range rois {
			processROI(ri)
		}
	}
	var masks []LogoMask
	for _, rm := range roiMasks {
		masks = append(masks, rm...)
	}
	return masks
}

// buildStrokeMaskInRegion isolates stroke pixels inside a region without a precomputed pixel mask
// using bilinear outer-border background interpolation (never smearing an entire textured region).
func buildStrokeMaskInRegion(img *image.NRGBA, rect image.Rectangle) LogoMask {
	b := img.Bounds()
	r := rect.Intersect(image.Rect(b.Min.X+2, b.Min.Y+2, b.Max.X-2, b.Max.Y-2))
	mw, mh := r.Dx(), r.Dy()
	if mw < 4 || mh < 4 {
		return LogoMask{}
	}

	readClamped := func(x, y int) color.NRGBA {
		cx := max(b.Min.X, min(b.Max.X-1, x))
		cy := max(b.Min.Y, min(b.Max.Y-1, y))
		off := img.PixOffset(cx, cy)
		return color.NRGBA{R: img.Pix[off], G: img.Pix[off+1], B: img.Pix[off+2], A: img.Pix[off+3]}
	}

	topRow := make([]color.NRGBA, mw)
	botRow := make([]color.NRGBA, mw)
	for lx := 0; lx < mw; lx++ {
		topRow[lx] = readClamped(r.Min.X+lx, r.Min.Y-1)
		botRow[lx] = readClamped(r.Min.X+lx, r.Max.Y)
	}
	leftCol := make([]color.NRGBA, mh)
	rightCol := make([]color.NRGBA, mh)
	for ly := 0; ly < mh; ly++ {
		leftCol[ly] = readClamped(r.Min.X-1, r.Min.Y+ly)
		rightCol[ly] = readClamped(r.Max.X, r.Min.Y+ly)
	}

	alpha := make([]float32, mw*mh)
	hits := 0
	for ly := 0; ly < mh; ly++ {
		ty := float64(ly+1) / float64(mh+1)
		y := r.Min.Y + ly
		lc, rc := leftCol[ly], rightCol[ly]
		for lx := 0; lx < mw; lx++ {
			tx := float64(lx+1) / float64(mw+1)
			tc, bc := topRow[lx], botRow[lx]
			estR := 0.5 * ((1-ty)*float64(tc.R) + ty*float64(bc.R) + (1-tx)*float64(lc.R) + tx*float64(rc.R))
			estG := 0.5 * ((1-ty)*float64(tc.G) + ty*float64(bc.G) + (1-tx)*float64(lc.G) + tx*float64(rc.G))
			estB := 0.5 * ((1-ty)*float64(tc.B) + ty*float64(bc.B) + (1-tx)*float64(lc.B) + tx*float64(rc.B))

			off := img.PixOffset(r.Min.X+lx, y)
			dr := float64(img.Pix[off]) - estR
			dg := float64(img.Pix[off+1]) - estG
			db := float64(img.Pix[off+2]) - estB
			dist := math.Sqrt((dr*dr + dg*dg + db*db) / 3.0)
			if dist >= 14.0 {
				hits++
				for dy := -1; dy <= 1; dy++ {
					for dx := -1; dx <= 1; dx++ {
						nx, ny := lx+dx, ly+dy
						if nx >= 0 && nx < mw && ny >= 0 && ny < mh {
							alpha[ny*mw+nx] = 1.0
						}
					}
				}
			}
		}
	}
	if hits == 0 || hits > int(float64(mw*mh)*0.65) {
		return LogoMask{}
	}
	return LogoMask{Bounds: r, Alpha: alpha, Source: "region"}
}

// inpaintMaskedLogo performs adaptive anisotropic harmonic diffusion strictly on masked logo stroke
// pixels, preserving unmasked background pixels verbatim and respecting directional edges.
func inpaintMaskedLogo(img *image.NRGBA, mask LogoMask) {
	r := mask.Bounds
	mw, mh := r.Dx(), r.Dy()
	if mw < 2 || mh < 2 || len(mask.Alpha) != mw*mh {
		return
	}
	pw, ph := mw+2, mh+2
	total := pw * ph
	var sc *inpaintScratch
	if p := inpaintScratchPool.Get(); p != nil {
		sc = p.(*inpaintScratch)
	} else {
		sc = &inpaintScratch{}
	}
	if cap(sc.buf) < total {
		sc.buf = make([]rgb32, total)
	}
	if cap(sc.fixed) < total {
		sc.fixed = make([]bool, total)
	}
	buf := sc.buf[:total]
	fixed := sc.fixed[:total]
	clear(fixed)
	freeIdx := sc.freeIdx[:0]
	if cap(freeIdx) < mw*mh/2 {
		freeIdx = make([]int, 0, mw*mh/2)
	}
	defer func() {
		sc.freeIdx = freeIdx[:0]
		if cap(sc.buf) <= 256*1024 {
			inpaintScratchPool.Put(sc)
		}
	}()

	b := img.Bounds()
	pix := img.Pix
	stride := img.Stride
	for py := 0; py < ph; py++ {
		y := min(b.Max.Y-1, max(b.Min.Y, r.Min.Y-1+py))
		yOff := (y - b.Min.Y) * stride
		row := py * pw
		borderY := py == 0 || py == ph-1
		for px := 0; px < pw; px++ {
			x := min(b.Max.X-1, max(b.Min.X, r.Min.X-1+px))
			pOff := yOff + (x-b.Min.X)*4
			idx := row + px
			buf[idx] = rgb32{
				r: float32(pix[pOff]),
				g: float32(pix[pOff+1]),
				b: float32(pix[pOff+2]),
			}
			if borderY || px == 0 || px == pw-1 {
				fixed[idx] = true
			} else if mask.Alpha[(py-1)*mw+(px-1)] < 0.2 {
				fixed[idx] = true
			}
		}
	}

	bufLuma := func(idx int) float32 {
		c := buf[idx]
		return 0.2126*c.r + 0.7152*c.g + 0.0722*c.b
	}
	var eh, ev float64
	for py := 1; py < ph-1; py++ {
		row := py * pw
		for px := 1; px < pw-1; px++ {
			idx := row + px
			if !fixed[idx] {
				freeIdx = append(freeIdx, idx)
				continue
			}
			if fixed[idx-1] && fixed[idx+1] && fixed[idx-pw] && fixed[idx+pw] {
				eh += math.Abs(float64(bufLuma(idx+1) - bufLuma(idx-1)))
				ev += math.Abs(float64(bufLuma(idx+pw) - bufLuma(idx-pw)))
			}
		}
	}
	ratio := (ev + 10.0) / (eh + ev + 20.0)
	wx := float32(math.Max(0.04, math.Min(0.46, 0.5*ratio)))
	wy := float32(0.5) - wx

	_ = buf[total-1]
	for iter := 0; iter < 48; iter++ {
		if iter&7 != 7 {
			for _, idx := range freeIdx {
				l := &buf[idx-1]
				rr := &buf[idx+1]
				u := &buf[idx-pw]
				d := &buf[idx+pw]
				cur := &buf[idx]
				cur.r = wx*(l.r+rr.r) + wy*(u.r+d.r)
				cur.g = wx*(l.g+rr.g) + wy*(u.g+d.g)
				cur.b = wx*(l.b+rr.b) + wy*(u.b+d.b)
			}
			continue
		}
		var maxDelta float32
		for _, idx := range freeIdx {
			l := &buf[idx-1]
			rr := &buf[idx+1]
			u := &buf[idx-pw]
			d := &buf[idx+pw]
			cur := &buf[idx]
			nr := wx*(l.r+rr.r) + wy*(u.r+d.r)
			ng := wx*(l.g+rr.g) + wy*(u.g+d.g)
			nb := wx*(l.b+rr.b) + wy*(u.b+d.b)
			dr := nr - cur.r
			if dr < 0 {
				dr = -dr
			}
			if dr > maxDelta {
				maxDelta = dr
			}
			dg := ng - cur.g
			if dg < 0 {
				dg = -dg
			}
			if dg > maxDelta {
				maxDelta = dg
			}
			db := nb - cur.b
			if db < 0 {
				db = -db
			}
			if db > maxDelta {
				maxDelta = db
			}
			cur.r = nr
			cur.g = ng
			cur.b = nb
		}
		if maxDelta < 0.02 {
			break
		}
	}

	for ly := 0; ly < mh; ly++ {
		y := r.Min.Y + ly
		if y < b.Min.Y || y >= b.Max.Y {
			continue
		}
		yOff := (y - b.Min.Y) * stride
		aRow := ly * mw
		bRow := (ly + 1) * pw
		for lx := 0; lx < mw; lx++ {
			a := bufFloat32ToClamped(mask.Alpha[aRow+lx])
			if a < 0.05 {
				continue
			}
			x := r.Min.X + lx
			if x < b.Min.X || x >= b.Max.X {
				continue
			}
			c := buf[bRow+lx+1]
			pOff := yOff + (x-b.Min.X)*4
			invA := float32(1.0) - a
			pix[pOff] = uint8(float32(pix[pOff])*invA + c.r*a + 0.5)
			pix[pOff+1] = uint8(float32(pix[pOff+1])*invA + c.g*a + 0.5)
			pix[pOff+2] = uint8(float32(pix[pOff+2])*invA + c.b*a + 0.5)
		}
	}
}

func bufFloat32ToClamped(a float32) float32 {
	if a < 0 {
		return 0
	}
	if a > 1 {
		return 1
	}
	return a
}

// RemoveLogoRegions removes ONLY verified station watermark strokes when active in the frame.
func RemoveLogoRegions(img image.Image, regions []LogoRegion) (*image.NRGBA, int) {
	if img == nil || len(regions) == 0 {
		return toNRGBA(img), 0
	}
	out := toNRGBA(img)
	removed := 0
	for _, rg := range regions {
		if rg.W < 4 || rg.H < 4 || strings.EqualFold(strings.TrimSpace(rg.Source), "vlm") {
			continue
		}
		if len(rg.alpha) == 0 && rg.MaskB64 != "" {
			hydrateLogoRegion(&rg)
		}
		rect := image.Rect(rg.X, rg.Y, rg.X+rg.W, rg.Y+rg.H)
		if !rect.In(out.Bounds()) {
			continue
		}
		n := rg.W * rg.H
		if len(rg.alpha) == n {
			if len(rg.gradX) == n && len(rg.gradY) == n {
				if !isLogoPresentInImage(out, rect, rg.gradX, rg.gradY, 0.25, 0.45) {
					continue
				}
			}
			inpaintMaskedLogo(out, LogoMask{
				Bounds: rect,
				Alpha:  rg.alpha,
				Source: rg.Source,
			})
			removed++
			continue
		}
		mask := buildStrokeMaskInRegion(out, rect)
		if len(mask.Alpha) > 0 {
			inpaintMaskedLogo(out, mask)
			removed++
		}
	}
	return out, removed
}

// RemoveLogoMasks applies pixel-accurate masks directly to an image.
func RemoveLogoMasks(img image.Image, masks []LogoMask) (*image.NRGBA, int) {
	if img == nil || len(masks) == 0 {
		return toNRGBA(img), 0
	}
	out := toNRGBA(img)
	for _, m := range masks {
		inpaintMaskedLogo(out, m)
	}
	return out, len(masks)
}

// RemoveCornerLogos is kept for backward compatibility: without verified multi-frame regions,
// it intentionally does NOT blindly smear single frames.
func RemoveCornerLogos(img image.Image) (*image.NRGBA, int) {
	if img == nil {
		return nil, 0
	}
	return toNRGBA(img), 0
}

// DetectCornerLogoBoxes is kept for compatibility; returns nil on a single unverified frame.
func DetectCornerLogoBoxes(img image.Image) []image.Rectangle {
	return nil
}

// BuildFFmpegDelogoChain formats verified logo boxes into an FFmpeg delogo filter chain.
func BuildFFmpegDelogoChain(boxes []image.Rectangle, w, h int) string {
	if len(boxes) == 0 || w < 32 || h < 32 {
		return ""
	}
	var parts []string
	for _, r := range boxes {
		x := max(1, min(w-4, r.Min.X))
		y := max(1, min(h-4, r.Min.Y))
		bw := min(w-1-x, r.Dx())
		bh := min(h-1-y, r.Dy())
		if bw >= 4 && bh >= 4 {
			parts = append(parts, fmt.Sprintf("delogo=x=%d:y=%d:w=%d:h=%d", x, y, bw, bh))
		}
	}
	return strings.Join(parts, ",")
}

var (
	mediaLogoBoxMu    sync.RWMutex
	mediaLogoBoxCache = make(map[string][]image.Rectangle)
)

// ResolveCornerLogoBoxes returns corner station logo bounding boxes by consulting:
// (1) persistent per-channel logo_profiles cache, (2) in-memory per-file media cache,
// and only finally multi-frame temporal detection via FFmpeg.
func ResolveCornerLogoBoxes(channel string, probe MediaProbe, deint string) []image.Rectangle {
	if regs, ok := GetCachedLogoRegions(channel, probe.DisplayWidth, probe.DisplayHeight); ok && len(regs) > 0 {
		out := make([]image.Rectangle, 0, len(regs))
		for _, rg := range regs {
			out = append(out, image.Rect(rg.X, rg.Y, rg.X+rg.W, rg.Y+rg.H))
		}
		return out
	}
	cleanPath := strings.TrimSpace(probe.Path)
	if cleanPath == "" || probe.DisplayWidth <= 0 || probe.DisplayHeight <= 0 || probe.Duration < 3.0 {
		return nil
	}
	var cacheKey string
	if st, err := os.Stat(cleanPath); err == nil && st != nil {
		cacheKey = fmt.Sprintf("%s|%d|%d|%s", strings.ToLower(filepath.Clean(cleanPath)), st.Size(), st.ModTime().UnixNano(), deint)
		mediaLogoBoxMu.RLock()
		if cached, ok := mediaLogoBoxCache[cacheKey]; ok {
			mediaLogoBoxMu.RUnlock()
			return append([]image.Rectangle{}, cached...)
		}
		mediaLogoBoxMu.RUnlock()
	}

	boxes := DetectCornerLogoBoxesFromMedia(probe, 0, deint)
	if cacheKey != "" {
		mediaLogoBoxMu.Lock()
		if len(mediaLogoBoxCache) >= 64 {
			mediaLogoBoxCache = make(map[string][]image.Rectangle)
		}
		mediaLogoBoxCache[cacheKey] = append([]image.Rectangle{}, boxes...)
		mediaLogoBoxMu.Unlock()
	}
	return boxes
}

// DetectCornerLogoBoxesFromMedia extracts corner bounding boxes of static watermarks in probe.
func DetectCornerLogoBoxesFromMedia(probe MediaProbe, t float64, deint string) []image.Rectangle {
	masks := DetectStaticLogoMasksFromMedia(probe, deint)
	if len(masks) == 0 {
		return nil
	}
	boxes := make([]image.Rectangle, 0, len(masks))
	for _, m := range masks {
		boxes = append(boxes, m.Bounds)
	}
	return boxes
}

// DetectStaticLogoMasksFromMedia extracts up to 12 temporally separated top-strip frames across
// probe.Duration in bounded parallel workers and runs multi-frame temporal watermark detection.
func DetectStaticLogoMasksFromMedia(probe MediaProbe, deint string) []LogoMask {
	if strings.TrimSpace(probe.Path) == "" || probe.DisplayWidth <= 0 || probe.DisplayHeight <= 0 || probe.Duration < 3.0 {
		return nil
	}
	vSpec := ffmpegStreamSpec(probe, "video")
	deintFlt := BuildFFmpegDeintFilter(deint)
	stripH := min(probe.DisplayHeight, max(64, int(math.Round(float64(probe.DisplayHeight)*0.16))))
	vf := fmt.Sprintf("%s,scale=%d:%d:flags=bilinear,crop=%d:%d:0:0", deintFlt, probe.DisplayWidth, probe.DisplayHeight, probe.DisplayWidth, stripH)

	const sampleCount = 12
	results := make([]*image.NRGBA, sampleCount)
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i := 0; i < sampleCount; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			frac := (float64(idx) + 0.5) / float64(sampleCount)
			ts := probe.Duration * frac
			preSS := math.Max(0, ts-0.6)
			relSS := math.Max(0, ts-preSS)
			raw, err := runFFmpegPipe(
				"-analyzeduration", "8000000", "-probesize", "10000000",
				"-ss", fmt.Sprintf("%.3f", preSS), "-i", probe.Path, "-ss", fmt.Sprintf("%.3f", relSS),
				"-map", vSpec, "-vf", vf, "-frames:v", "1", "-an", "-sn",
				"-f", "image2pipe", "-vcodec", "png", "pipe:1",
			)
			if err != nil || len(raw) == 0 {
				return
			}
			if im, _, dErr := image.Decode(bytes.NewReader(raw)); dErr == nil {
				results[idx] = toNRGBA(im)
			}
		}(i)
	}
	wg.Wait()

	var frames []*image.NRGBA
	for _, f := range results {
		if f != nil {
			frames = append(frames, f)
		}
	}
	if len(frames) < 3 {
		return nil
	}
	return detectStaticLogoMasksFromStrips(frames, probe.DisplayWidth, probe.DisplayHeight)
}

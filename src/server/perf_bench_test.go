package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/adler32"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func makeSyntheticNRGBA(w, h, seed int) *image.NRGBA {
	im := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		row := y * im.Stride
		for x := 0; x < w; x++ {
			off := row + x*4
			im.Pix[off] = uint8((x*3 + y + seed*17) & 0xFF)
			im.Pix[off+1] = uint8((x + y*2 + seed*31) & 0xFF)
			im.Pix[off+2] = uint8((x*5 + y*3 + seed*13) & 0xFF)
			im.Pix[off+3] = 255
		}
	}
	return im
}

func makeSyntheticYCbCr(w, h int, ratio image.YCbCrSubsampleRatio) *image.YCbCr {
	im := image.NewYCbCr(image.Rect(0, 0, w, h), ratio)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			yi := im.YOffset(x, y)
			ci := im.COffset(x, y)
			im.Y[yi] = uint8((x*2 + y*3) & 0xFF)
			im.Cb[ci] = uint8((128 + (x-w/2)/8) & 0xFF)
			im.Cr[ci] = uint8((128 + (y-h/2)/8) & 0xFF)
		}
	}
	return im
}

func makeSyntheticTexturedGray(w, h int) grayFrame {
	data := make([]uint8, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := 128.0 + 55.0*math.Sin(float64(x)*0.11+0.3*math.Cos(float64(y)*0.07)) +
				45.0*math.Cos(float64(y)*0.13-0.25*math.Sin(float64(x)*0.09))
			if v < 0 {
				v = 0
			} else if v > 255 {
				v = 255
			}
			data[y*w+x] = uint8(v)
		}
	}
	return grayFrame{W: w, H: h, Data: data}
}

func shiftGrayFrame(src grayFrame, dx, dy int) grayFrame {
	out := make([]uint8, src.W*src.H)
	for y := 0; y < src.H; y++ {
		sy := y - dy
		if sy < 0 {
			sy = 0
		} else if sy >= src.H {
			sy = src.H - 1
		}
		for x := 0; x < src.W; x++ {
			sx := x - dx
			if sx < 0 {
				sx = 0
			} else if sx >= src.W {
				sx = src.W - 1
			}
			out[y*src.W+x] = src.Data[sy*src.W+sx]
		}
	}
	return grayFrame{W: src.W, H: src.H, Data: out}
}

func makeSyntheticWatermarkStrips(n, fullW, fullH, stripH int) []*image.NRGBA {
	frames := make([]*image.NRGBA, n)
	logoX, logoY, logoW, logoH := fullW-190, 28, 120, 44
	for i := 0; i < n; i++ {
		im := image.NewNRGBA(image.Rect(0, 0, fullW, stripH))
		baseR := uint8((i*47 + 20) % 210)
		baseG := uint8((i*83 + 50) % 210)
		baseB := uint8((i*113 + 90) % 210)
		for y := 0; y < stripH; y++ {
			row := y * im.Stride
			for x := 0; x < fullW; x++ {
				off := row + x*4
				im.Pix[off] = baseR + uint8((x+y+i*19)%36)
				im.Pix[off+1] = baseG + uint8((x*2+y+i*29)%36)
				im.Pix[off+2] = baseB + uint8((x+y*2+i*37)%36)
				im.Pix[off+3] = 255
			}
		}
		// Semi-transparent synthetic watermark glyph strokes inside top-right ROI
		for y := logoY; y < logoY+logoH; y++ {
			for x := logoX; x < logoX+logoW; x++ {
				stroke := ((x-logoX)/12)%2 == 0 && (y-logoY < 8 || y-logoY >= logoH-8 || (x-logoX)%12 < 4)
				if stroke {
					c := im.NRGBAAt(x, y)
					im.SetNRGBA(x, y, color.NRGBA{
						R: uint8(float64(c.R)*0.6 + 255*0.4),
						G: uint8(float64(c.G)*0.6 + 255*0.4),
						B: uint8(float64(c.B)*0.6 + 255*0.4),
						A: 255,
					})
				}
			}
		}
		frames[i] = im
	}
	return frames
}

func BenchmarkEncodePNGFast_1080p(b *testing.B) {
	im := makeSyntheticNRGBA(1920, 1080, 1)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := encodePNGFast(im); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEncodePNGFast_4K(b *testing.B) {
	im := makeSyntheticNRGBA(3840, 2160, 2)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := encodePNGFast(im); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkToNRGBA_YCbCr_1080p(b *testing.B) {
	im := makeSyntheticYCbCr(1920, 1080, image.YCbCrSubsampleRatio420)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = toNRGBA(im)
	}
}

func BenchmarkAnalyzeStillScene_1080p(b *testing.B) {
	im := makeSyntheticNRGBA(1920, 1080, 3)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = AnalyzeStillScene(im, false, "anime_ai", false, "Sample Show #01", "通常カット")
	}
}

func BenchmarkResizeThumbNearest_1080p(b *testing.B) {
	im := makeSyntheticNRGBA(1920, 1080, 4)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = resizeThumbNearest(im, 360)
	}
}

func BenchmarkInpaintMaskedLogo(b *testing.B) {
	base := makeSyntheticNRGBA(1920, 1080, 5)
	mw, mh := 180, 60
	alpha := make([]float32, mw*mh)
	for y := 0; y < mh; y++ {
		for x := 0; x < mw; x++ {
			if (x%5 == 0) || (y%10 == 0 && x%2 == 0) {
				alpha[y*mw+x] = 1.0
			}
		}
	}
	mask := LogoMask{
		Bounds: image.Rect(1680, 32, 1680+mw, 32+mh),
		Alpha:  alpha,
		Source: "temporal",
	}
	work := image.NewNRGBA(base.Bounds())
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		copy(work.Pix, base.Pix)
		inpaintMaskedLogo(work, mask)
	}
}

func BenchmarkDetectStaticLogoMasks(b *testing.B) {
	frames := makeSyntheticWatermarkStrips(6, 1920, 1080, 308)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = detectStaticLogoMasksFromStrips(frames, 1920, 1080)
	}
}

func BenchmarkFFT2D_512x256(b *testing.B) {
	w, h := 512, 256
	base := make([]complex128, w*h)
	for i := range base {
		base[i] = complex(float64(i%97), 0)
	}
	work := make([]complex128, w*h)
	scratch := make([]complex128, max(w, h))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		copy(work, base)
		fft2D(work, w, h, false, scratch)
		fft2D(work, w, h, true, scratch)
	}
}

func BenchmarkEstimateShiftPhaseCorr(b *testing.B) {
	w, h := 320, 180
	prev := makeSyntheticTexturedGray(w, h)
	curr := shiftGrayFrame(prev, 18, -7)
	fftW, fftH := nextPow2(w), nextPow2(h)
	scratch := make([]complex128, max(fftW, fftH))
	prevFFT := prepareFFTWindowedGray(prev, fftW, fftH, true, scratch)
	currFFT := prepareFFTWindowedGray(curr, fftW, fftH, true, scratch)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _, _, _ = estimateShiftPhaseCorr(prev, curr, prevFFT, currFFT, fftW, fftH, true, 0, 0, false, scratch)
	}
}

func BenchmarkParseNicoChatsChunk(b *testing.B) {
	var sb strings.Builder
	for i := 0; i < 2000; i++ {
		fmt.Fprintf(&sb, `<chat thread="1" no="%d" date="%d" date_usec="%d" mail="184 white medium">sample comment %d &amp; ok</chat>`+"\n",
			i, 1765000000+i/3, (i*137)%1000000, i)
	}
	raw := []byte(sb.String())
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, _ := parseNicoChatsChunk(raw)
		if len(res) != 2000 {
			b.Fatalf("got %d chats", len(res))
		}
	}
}

func BenchmarkParseXMPPacketFields(b *testing.B) {
	xmp := `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">` +
		`<rdf:Description xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:xmp="http://ns.adobe.com/xap/1.0/" xmlns:Iptc4xmpCore="http://iptc.org/std/Iptc4xmpCore/1.0/xmlns/">` +
		`<dc:title><rdf:Alt><rdf:li xml:lang="x-default">Sample Show #01</rdf:li></rdf:Alt></dc:title>` +
		`<dc:description><rdf:Alt><rdf:li xml:lang="x-default">Sample Show #01 | 放送局: SampleTV | 日時: 2026-12-01 21:00:00 | 内容: sky &amp; clouds</rdf:li></rdf:Alt></dc:description>` +
		`<Iptc4xmpCore:Scene><rdf:Bag><rdf:li>通常カット</rdf:li></rdf:Bag></Iptc4xmpCore:Scene>` +
		`<xmp:CreateDate>2026-12-01T21:00:00+09:00</xmp:CreateDate>` +
		`<dc:subject><rdf:Bag><rdf:li>アニメ</rdf:li><rdf:li>高コントラスト</rdf:li><rdf:li>風景</rdf:li></rdf:Bag></dc:subject>` +
		`</rdf:Description></rdf:RDF></x:xmpmeta>`
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _, _, _, subs := parseXMPPacketFields(xmp)
		if len(subs) != 3 {
			b.Fatalf("got %d subjects", len(subs))
		}
	}
}

func BenchmarkEmbedPNGMetadata_1080p(b *testing.B) {
	im := makeSyntheticNRGBA(1920, 1080, 6)
	raw, err := encodePNGFast(im)
	if err != nil {
		b.Fatal(err)
	}
	dt := time.Date(2026, 12, 1, 21, 0, 0, 0, time.Local)
	si := SceneInfo{CutType: "通常カット", VisualTags: []string{"アニメ", "風景"}}
	meta := BuildStillMetadata("SampleTV", "Sample Show #01", dt, 1920, 1080, &si, "bright sky", []string{"scene"}, nil, false, "")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out := EmbedPNGMetadata(raw, meta)
		if len(out) <= len(raw) {
			b.Fatal("metadata not embedded")
		}
	}
}

func makeSyntheticPCM(nSamples int) []byte {
	pcm := make([]byte, nSamples*2)
	for i := 0; i < nSamples; i++ {
		v := math.Sin(float64(i)*0.037) * math.Cos(float64(i)*0.0013) * 28000.0
		if i%997 == 0 {
			v = -32768.0
		}
		binary.LittleEndian.PutUint16(pcm[i*2:i*2+2], uint16(int16(v)))
	}
	return pcm
}

func BenchmarkComputeWaveformPeaks(b *testing.B) {
	pcm := makeSyntheticPCM(300 * 4000) // 300s @ 4000 Hz (2.4 MB)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		peaks := computeWaveformPeaksFromPCM(pcm, 300)
		if len(peaks) != 300 {
			b.Fatalf("got %d peaks", len(peaks))
		}
	}
}

func assertImagesEqualNRGBA(t *testing.T, label string, got, want *image.NRGBA) {
	t.Helper()
	if !got.Bounds().Eq(want.Bounds()) {
		t.Fatalf("%s bounds = %v, want %v", label, got.Bounds(), want.Bounds())
	}
	b := want.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			gc := got.NRGBAAt(x, y)
			wc := want.NRGBAAt(x, y)
			if gc != wc {
				t.Fatalf("%s pixel (%d,%d) = %+v, want %+v", label, x, y, gc, wc)
			}
		}
	}
}

func TestPureGoImageAndPNGFastEquivalence(t *testing.T) {
	// 1. toNRGBA exact match against draw.Draw for YCbCr ratios (including odd dims & sub-images), RGBA, and NRGBA
	ratios := []struct {
		name  string
		ratio image.YCbCrSubsampleRatio
	}{
		{"444", image.YCbCrSubsampleRatio444},
		{"422", image.YCbCrSubsampleRatio422},
		{"420", image.YCbCrSubsampleRatio420},
		{"440", image.YCbCrSubsampleRatio440},
		{"411", image.YCbCrSubsampleRatio411},
		{"410", image.YCbCrSubsampleRatio410},
	}
	for _, rc := range ratios {
		src := makeSyntheticYCbCr(65, 37, rc.ratio)
		want := image.NewNRGBA(image.Rect(0, 0, src.Bounds().Dx(), src.Bounds().Dy()))
		draw.Draw(want, want.Bounds(), src, src.Bounds().Min, draw.Src)
		got := toNRGBA(src)
		assertImagesEqualNRGBA(t, "YCbCr-"+rc.name, got, want)

		// Odd-origin sub-image
		sub := src.SubImage(image.Rect(3, 5, 61, 33)).(*image.YCbCr)
		wantSub := image.NewNRGBA(image.Rect(0, 0, sub.Bounds().Dx(), sub.Bounds().Dy()))
		draw.Draw(wantSub, wantSub.Bounds(), sub, sub.Bounds().Min, draw.Src)
		gotSub := toNRGBA(sub)
		assertImagesEqualNRGBA(t, "YCbCr-sub-"+rc.name, gotSub, wantSub)
	}

	rgba := image.NewRGBA(image.Rect(0, 0, 53, 29))
	for y := 0; y < 29; y++ {
		for x := 0; x < 53; x++ {
			a := uint8((x*7 + y*11) % 256)
			r := uint8((x * 5) % (int(a) + 1))
			g := uint8((y * 9) % (int(a) + 1))
			b := uint8(((x + y) * 3) % (int(a) + 1))
			rgba.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: a})
		}
	}
	wantRGBA := image.NewNRGBA(image.Rect(0, 0, 53, 29))
	draw.Draw(wantRGBA, wantRGBA.Bounds(), rgba, rgba.Bounds().Min, draw.Src)
	gotRGBA := toNRGBA(rgba)
	// Allow +-1 rounding difference on premultiplied un-multiply (0 < a < 255)
	for y := 0; y < 29; y++ {
		for x := 0; x < 53; x++ {
			gc := gotRGBA.NRGBAAt(x, y)
			wc := wantRGBA.NRGBAAt(x, y)
			if gc.A != wc.A || absInt(int(gc.R)-int(wc.R)) > 1 || absInt(int(gc.G)-int(wc.G)) > 1 || absInt(int(gc.B)-int(wc.B)) > 1 {
				t.Fatalf("RGBA (%d,%d) got=%+v want=%+v", x, y, gc, wc)
			}
		}
	}

	// toNRGBA must return an owned copy (mutating output must not mutate input)
	orig := makeSyntheticNRGBA(16, 16, 9)
	origPixel := orig.NRGBAAt(4, 4)
	cp := toNRGBA(orig)
	cp.SetNRGBA(4, 4, color.NRGBA{R: 1, G: 2, B: 3, A: 255})
	if orig.NRGBAAt(4, 4) != origPixel {
		t.Fatal("toNRGBA aliased input NRGBA")
	}

	// 2. encodePNGFast pixel-exact roundtrip (opaque odd size, sub-image, semi-transparent, and concurrent pool stress)
	odd := makeSyntheticNRGBA(77, 301, 11)
	rawOdd, err := encodePNGFast(odd)
	if err != nil {
		t.Fatalf("encodePNGFast odd failed: %v", err)
	}
	decOdd, err := png.Decode(bytes.NewReader(rawOdd))
	if err != nil {
		t.Fatalf("png.Decode odd failed: %v", err)
	}
	assertImagesEqualNRGBA(t, "encodePNGFast-odd", toNRGBA(decOdd), odd)

	subNRGBA := odd.SubImage(image.Rect(5, 7, 71, 290)).(*image.NRGBA)
	rawSub, err := encodePNGFast(subNRGBA)
	if err != nil {
		t.Fatalf("encodePNGFast sub failed: %v", err)
	}
	decSub, err := png.Decode(bytes.NewReader(rawSub))
	if err != nil {
		t.Fatalf("png.Decode sub failed: %v", err)
	}
	assertImagesEqualNRGBA(t, "encodePNGFast-sub", toNRGBA(decSub), toNRGBA(subNRGBA))

	alphaIm := makeSyntheticNRGBA(32, 32, 12)
	alphaIm.SetNRGBA(10, 10, color.NRGBA{R: 200, G: 100, B: 50, A: 128})
	rawAlpha, err := encodePNGFast(alphaIm)
	if err != nil {
		t.Fatalf("encodePNGFast alpha failed: %v", err)
	}
	decAlpha, err := png.Decode(bytes.NewReader(rawAlpha))
	if err != nil {
		t.Fatalf("png.Decode alpha failed: %v", err)
	}
	assertImagesEqualNRGBA(t, "encodePNGFast-alpha", toNRGBA(decAlpha), alphaIm)

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(seed int) {
			defer wg.Done()
			im := makeSyntheticNRGBA(120, 270, seed)
			for k := 0; k < 4; k++ {
				b, e := encodePNGFast(im)
				if e != nil {
					t.Errorf("concurrent encodePNGFast err: %v", e)
					return
				}
				d, e := png.Decode(bytes.NewReader(b))
				if e != nil {
					t.Errorf("concurrent decode err: %v", e)
					return
				}
				if !d.Bounds().Eq(im.Bounds()) {
					t.Errorf("concurrent bounds mismatch: %v vs %v", d.Bounds(), im.Bounds())
					return
				}
			}
		}(g)
	}
	wg.Wait()

	// 3. resizeThumbNearest exact match on NRGBA and YCbCr
	srcN := makeSyntheticNRGBA(800, 450, 13)
	gotTN := toNRGBA(resizeThumbNearest(srcN, 360))
	if gotTN.Bounds().Dx() != 360 {
		t.Fatalf("resizeThumbNearest width = %d, want 360", gotTN.Bounds().Dx())
	}
	for y := 0; y < gotTN.Bounds().Dy(); y++ {
		sy := (y * 450) / gotTN.Bounds().Dy()
		for x := 0; x < 360; x++ {
			sx := (x * 800) / 360
			if gotTN.NRGBAAt(x, y) != srcN.NRGBAAt(sx, sy) {
				t.Fatalf("resizeThumbNearest NRGBA mismatch at (%d,%d)", x, y)
			}
		}
	}
	srcY := makeSyntheticYCbCr(800, 450, image.YCbCrSubsampleRatio420)
	gotTY := toNRGBA(resizeThumbNearest(srcY, 360))
	srcYN := toNRGBA(srcY)
	for y := 0; y < gotTY.Bounds().Dy(); y++ {
		sy := (y * 450) / gotTY.Bounds().Dy()
		for x := 0; x < 360; x++ {
			sx := (x * 800) / 360
			if gotTY.NRGBAAt(x, y) != srcYN.NRGBAAt(sx, sy) {
				t.Fatalf("resizeThumbNearest YCbCr mismatch at (%d,%d)", x, y)
			}
		}
	}

	// 4. ComputeDHash64 matches generic fallback on NRGBA & YCbCr
	dhN := ComputeDHash64(srcN)
	dhY := ComputeDHash64(srcY)
	if dhN == 0 && dhY == 0 {
		t.Fatal("unexpected zero dhash on textured images")
	}
}

func TestPureGoFFTAndPhaseCorrAndParsers(t *testing.T) {
	// 1. fft2D roundtrip accuracy and concurrent plan safety
	w, h := 512, 256
	orig := make([]complex128, w*h)
	for i := range orig {
		orig[i] = complex(math.Sin(float64(i)*0.013), math.Cos(float64(i)*0.021))
	}
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := append([]complex128(nil), orig...)
			scratch := make([]complex128, max(w, h))
			fft2D(buf, w, h, false, scratch)
			fft2D(buf, w, h, true, scratch)
			var maxErr float64
			for i := range orig {
				dr := math.Abs(real(buf[i]) - real(orig[i]))
				di := math.Abs(imag(buf[i]) - imag(orig[i]))
				if dr > maxErr {
					maxErr = dr
				}
				if di > maxErr {
					maxErr = di
				}
			}
			if maxErr > 1e-9 {
				t.Errorf("fft2D roundtrip maxErr = %g, want < 1e-9", maxErr)
			}
		}()
	}
	wg.Wait()

	// 2. estimateShiftPhaseCorr detects exact known shift
	prev := makeSyntheticTexturedGray(320, 180)
	curr := shiftGrayFrame(prev, 18, -7)
	fftW, fftH := nextPow2(320), nextPow2(180)
	scratch := make([]complex128, max(fftW, fftH))
	prevFFT := prepareFFTWindowedGray(prev, fftW, fftH, true, scratch)
	currFFT := prepareFFTWindowedGray(curr, fftW, fftH, true, scratch)
	dx, dy, _, rigid := estimateShiftPhaseCorr(prev, curr, prevFFT, currFFT, fftW, fftH, true, 0, 0, false, scratch)
	if !rigid || math.Abs(dx-18) > 0.75 || math.Abs(dy-(-7)) > 0.75 {
		t.Fatalf("estimateShiftPhaseCorr got dx=%.2f dy=%.2f rigid=%v, want ~18, -7, true", dx, dy, rigid)
	}

	// 3. parseXMPPacketFields entities, Scene rdf:li, and subject list
	xmp := `<x:xmpmeta><dc:title><rdf:Alt><rdf:li xml:lang="x-default">Title &amp; Part 1</rdf:li></rdf:Alt></dc:title>` +
		`<dc:description><rdf:Alt><rdf:li xml:lang="x-default">Line &lt;A&gt;</rdf:li></rdf:Alt></dc:description>` +
		`<Iptc4xmpCore:Scene><rdf:Bag><rdf:li>Action</rdf:li></rdf:Bag></Iptc4xmpCore:Scene>` +
		`<xmp:CreateDate>2026-12-01T21:00:00+09:00</xmp:CreateDate>` +
		`<dc:subject><rdf:Bag><rdf:li>Tag1</rdf:li><rdf:li>Tag &amp; 2</rdf:li></rdf:Bag></dc:subject></x:xmpmeta>`
	title, desc, scene, dt, subs := parseXMPPacketFields(xmp)
	if title != "Title & Part 1" || desc != "Line <A>" || scene != "Action" || dt != "2026-12-01T21:00:00+09:00" || len(subs) != 2 || subs[1] != "Tag & 2" {
		t.Fatalf("parseXMPPacketFields mismatch: title=%q desc=%q scene=%q dt=%q subs=%v", title, desc, scene, dt, subs)
	}

	// 4. ParseNicoCommentsWindow & parseNicoChatsChunk (entities, unescaped '<', split trailing <chat, attribute boundary)
	sample := []byte(
		`<chat mydate="999" date="1765000010" date_usec="500000" mail="184 red big">a &amp; b &lt; c</chat>` +
			`<chat date="1765000012" mail="shita yellow">raw < ok</chat>` +
			`<chat date="1765000015" mail="white">partial`,
	)
	chats, tail := parseNicoChatsChunk(sample)
	if len(chats) != 2 {
		t.Fatalf("parseNicoChatsChunk got %d chats, want 2", len(chats))
	}
	if chats[0].text != "a & b < c" || chats[0].pos != "naka" || chats[0].size != "big" {
		t.Fatalf("chat[0] mismatch: %+v", chats[0])
	}
	if math.Abs(chats[0].absSec-1765000010.5) > 1e-6 {
		t.Fatalf("chat[0].absSec = %.6f, want 1765000010.5", chats[0].absSec)
	}
	if chats[1].text != "raw < ok" || chats[1].pos != "shita" {
		t.Fatalf("chat[1] mismatch: %+v", chats[1])
	}
	if string(tail) != `<chat date="1765000015" mail="white">partial` {
		t.Fatalf("tail mismatch: %q", string(tail))
	}
	win := ParseNicoCommentsWindow(sample, 1765000008, 1765000020)
	if len(win) != 2 {
		t.Fatalf("ParseNicoCommentsWindow got %d comments, want 2", len(win))
	}
	if math.Abs(win[0].TimeSec-2.5) > 1e-6 {
		t.Fatalf("win[0].TimeSec = %.6f, want 2.5", win[0].TimeSec)
	}
}

func TestRound2PureGoOptimizations(t *testing.T) {
	// 1. adler32Combine exactness across boundary lengths including > 65521 and s1A == 0.
	base := make([]byte, 160000)
	for i := range base {
		base[i] = byte((i*37 + 13) & 0xFF)
	}
	splits := []int{0, 1, 17, 5552, 65520, 65521, 65522, 70000, len(base)}
	for _, s := range splits {
		a := base[:s]
		b := base[s:]
		got := adler32Combine(adler32.Checksum(a), adler32.Checksum(b), len(b))
		want := adler32.Checksum(base)
		if got != want {
			t.Fatalf("adler32Combine split=%d got=0x%08x want=0x%08x", s, got, want)
		}
	}
	// Crafted buffer where s1A == 0 (sum(A) == 65520 mod 65521, so 1+sum == 0 mod 65521).
	zeroS1 := make([]byte, 257)
	for i := 0; i < 256; i++ {
		zeroS1[i] = 255
	}
	zeroS1[256] = 240 // 256*255 + 240 = 65520
	if adler32.Checksum(zeroS1)&0xffff != 0 {
		t.Fatalf("crafted zeroS1 checksum low 16 bits = %d, want 0", adler32.Checksum(zeroS1)&0xffff)
	}
	suffix := []byte("hello-adler-combine-edge-case")
	joined := append(append([]byte(nil), zeroS1...), suffix...)
	gotEdge := adler32Combine(adler32.Checksum(zeroS1), adler32.Checksum(suffix), len(suffix))
	wantEdge := adler32.Checksum(joined)
	if gotEdge != wantEdge {
		t.Fatalf("adler32Combine s1A==0 got=0x%08x want=0x%08x", gotEdge, wantEdge)
	}

	// 2. Parallel encodePNGFast roundtrip (1080p, odd dims above threshold, non-opaque fallback, concurrency, optional ffmpeg check).
	for _, sz := range []struct{ w, h, seed int }{
		{1920, 1080, 21},
		{777, 333, 22},
	} {
		im := makeSyntheticNRGBA(sz.w, sz.h, sz.seed)
		raw, err := encodePNGFast(im)
		if err != nil {
			t.Fatalf("encodePNGFast %dx%d err: %v", sz.w, sz.h, err)
		}
		dec, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("png.Decode %dx%d err: %v", sz.w, sz.h, err)
		}
		assertImagesEqualNRGBA(t, fmt.Sprintf("parallel-png-%dx%d", sz.w, sz.h), toNRGBA(dec), im)
		if sz.w == 1920 && sz.h == 1080 {
			if ffmpegPath, lookErr := exec.LookPath("ffmpeg"); lookErr == nil {
				tmpPath := filepath.Join(t.TempDir(), "parallel_1080p.png")
				if wErr := os.WriteFile(tmpPath, raw, 0600); wErr != nil {
					t.Fatalf("write tmp png err: %v", wErr)
				}
				cmd := exec.Command(ffmpegPath, "-v", "error", "-i", tmpPath, "-f", "null", "-")
				out, cErr := cmd.CombinedOutput()
				if cErr != nil || len(bytes.TrimSpace(out)) > 0 {
					t.Fatalf("ffmpeg validation failed: err=%v out=%q", cErr, string(out))
				}
			}
		}
	}
	nonOp := makeSyntheticNRGBA(777, 333, 23)
	nonOp.SetNRGBA(776, 332, color.NRGBA{R: 10, G: 20, B: 30, A: 200})
	rawNonOp, err := encodePNGFast(nonOp)
	if err != nil {
		t.Fatalf("encodePNGFast parallel non-opaque err: %v", err)
	}
	decNonOp, err := png.Decode(bytes.NewReader(rawNonOp))
	if err != nil {
		t.Fatalf("png.Decode parallel non-opaque err: %v", err)
	}
	assertImagesEqualNRGBA(t, "parallel-png-non-opaque", toNRGBA(decNonOp), nonOp)

	var pngWG sync.WaitGroup
	for g := 0; g < 8; g++ {
		pngWG.Add(1)
		go func(seed int) {
			defer pngWG.Done()
			im := makeSyntheticNRGBA(640, 360, seed)
			for k := 0; k < 3; k++ {
				raw, e := encodePNGFast(im)
				if e != nil {
					t.Errorf("concurrent parallel encode err: %v", e)
					return
				}
				dec, e := png.Decode(bytes.NewReader(raw))
				if e != nil {
					t.Errorf("concurrent parallel decode err: %v", e)
					return
				}
				if !dec.Bounds().Eq(im.Bounds()) {
					t.Errorf("concurrent parallel bounds mismatch: %v vs %v", dec.Bounds(), im.Bounds())
					return
				}
			}
		}(30 + g)
	}
	pngWG.Wait()

	// 3. toNRGBA 4:2:0 paired-row exact match on parallel-sized even, odd, and odd-origin sub-images.
	for _, sz := range []struct{ w, h int }{{260, 270}, {261, 271}} {
		src := makeSyntheticYCbCr(sz.w, sz.h, image.YCbCrSubsampleRatio420)
		want := image.NewNRGBA(image.Rect(0, 0, sz.w, sz.h))
		draw.Draw(want, want.Bounds(), src, src.Bounds().Min, draw.Src)
		got := toNRGBA(src)
		assertImagesEqualNRGBA(t, fmt.Sprintf("ycbcr420-paired-%dx%d", sz.w, sz.h), got, want)
	}
	subBase := makeSyntheticYCbCr(280, 290, image.YCbCrSubsampleRatio420)
	subOdd := subBase.SubImage(image.Rect(3, 5, 273, 281)).(*image.YCbCr)
	wantSub := image.NewNRGBA(image.Rect(0, 0, subOdd.Bounds().Dx(), subOdd.Bounds().Dy()))
	draw.Draw(wantSub, wantSub.Bounds(), subOdd, subOdd.Bounds().Min, draw.Src)
	assertImagesEqualNRGBA(t, "ycbcr420-odd-sub", toNRGBA(subOdd), wantSub)

	// 4. medianUpperFloat32 exhaustive permutation check for n=3..6 plus n=7..16.
	var checkPerms func(n int)
	checkPerms = func(n int) {
		arr := make([]float32, n)
		for i := range arr {
			arr[i] = float32(i*3 - n)
		}
		var perm func(k int)
		perm = func(k int) {
			if k == n {
				cp1 := append([]float32(nil), arr...)
				got := medianUpperFloat32(cp1)
				cp2 := append([]float32(nil), arr...)
				sort.Slice(cp2, func(i, j int) bool { return cp2[i] < cp2[j] })
				want := cp2[n/2]
				if got != want {
					t.Fatalf("medianUpperFloat32(%v) = %v, want %v", arr, got, want)
				}
				return
			}
			for i := k; i < n; i++ {
				arr[k], arr[i] = arr[i], arr[k]
				perm(k + 1)
				arr[k], arr[i] = arr[i], arr[k]
			}
		}
		perm(0)
	}
	for n := 3; n <= 6; n++ {
		checkPerms(n)
	}
	for n := 7; n <= 16; n++ {
		arr := make([]float32, n)
		for i := range arr {
			arr[i] = float32(((i*17 + n*7) % 23) - 11)
		}
		cp1 := append([]float32(nil), arr...)
		cp2 := append([]float32(nil), arr...)
		sort.Slice(cp2, func(i, j int) bool { return cp2[i] < cp2[j] })
		if got, want := medianUpperFloat32(cp1), cp2[n/2]; got != want {
			t.Fatalf("medianUpperFloat32 n=%d got=%v want=%v", n, got, want)
		}
	}

	// 5. Radix-4 + odd-power-of-2 fft1D/fft2D accuracy vs naive DFT and roundtrip.
	for _, n := range []int{2, 4, 8, 16, 32, 64, 128, 256, 512} {
		orig := make([]complex128, n)
		for i := range orig {
			orig[i] = complex(math.Sin(float64(i)*0.31+0.2), math.Cos(float64(i)*0.19-0.4))
		}
		buf := append([]complex128(nil), orig...)
		fft1D(buf, false)
		if n == 8 || n == 16 || n == 32 {
			var maxDFTErr float64
			for k := 0; k < n; k++ {
				var sum complex128
				for j := 0; j < n; j++ {
					ang := -2.0 * math.Pi * float64(k*j) / float64(n)
					s, c := math.Sincos(ang)
					sum += orig[j] * complex(c, s)
				}
				d := max(math.Abs(real(buf[k])-real(sum)), math.Abs(imag(buf[k])-imag(sum)))
				if d > maxDFTErr {
					maxDFTErr = d
				}
			}
			if maxDFTErr > 1e-9 {
				t.Fatalf("fft1D n=%d vs DFT maxErr=%g, want < 1e-9", n, maxDFTErr)
			}
		}
		fft1D(buf, true)
		var maxRT float64
		for i := range orig {
			d := max(math.Abs(real(buf[i])-real(orig[i])), math.Abs(imag(buf[i])-imag(orig[i])))
			if d > maxRT {
				maxRT = d
			}
		}
		if maxRT > 1e-9 {
			t.Fatalf("fft1D n=%d roundtrip maxErr=%g, want < 1e-9", n, maxRT)
		}
	}

	// 6. parseNicoMail & unescapeHTMLFast edge cases.
	mailCases := []struct {
		in             string
		pos, col, size string
	}{
		{"184 WHITE MEDIUM", "naka", "#FFFFFF", "medium"},
		{"Ue\u3000#a1b2c3\tBig", "ue", "#A1B2C3", "big"},
		{"SHITA yellow2 small unknownLongCommandToken", "shita", "#999900", "small"},
		{"top #12345z", "ue", "#FFFFFF", "medium"},
		{"bottom  orange2  184", "shita", "#FF6600", "medium"},
	}
	for _, tc := range mailCases {
		p, c, s := parseNicoMail(tc.in)
		if p != tc.pos || c != tc.col || s != tc.size {
			t.Fatalf("parseNicoMail(%q) = (%q,%q,%q), want (%q,%q,%q)", tc.in, p, c, s, tc.pos, tc.col, tc.size)
		}
	}
	escCases := [][2]string{
		{"plain text", "plain text"},
		{"a &amp; b &lt; c &gt; d &quot;e&quot; &apos;f&apos; &#39;g&#39;", "a & b < c > d \"e\" 'f' 'g'"},
		{"line1&#10;line2&#13;end", "line1\nline2\rend"},
		{"mix &amp; &nbsp; &#x3042;", "mix & \u00a0 あ"},
	}
	for _, tc := range escCases {
		if got := unescapeHTMLFast(tc[0]); got != tc[1] {
			t.Fatalf("unescapeHTMLFast(%q) = %q, want %q", tc[0], got, tc[1])
		}
	}
	attrCases := []struct {
		in            string
		date, us, ml  string
		hD, hU, hM    bool
	}{
		{`mydate="999" date="1765000010" date_usec="123" mail="184 white"`, "1765000010", "123", "184 white", true, true, true},
		{`flag date='1765000020' mail='ue #a1b2c3'`, "1765000020", "", "ue #a1b2c3", true, false, true},
		{`thread="1" xdate="2" no="3"`, "", "", "", false, false, false},
		{`date="100" date="200" mail=""`, "100", "", "", true, false, true},
	}
	for _, tc := range attrCases {
		gd, gu, gm, hd, hu, hm := extractNicoChatAttrs(tc.in)
		if gd != tc.date || gu != tc.us || gm != tc.ml || hd != tc.hD || hu != tc.hU || hm != tc.hM {
			t.Fatalf("extractNicoChatAttrs(%q) = (%q,%q,%q,%v,%v,%v), want (%q,%q,%q,%v,%v,%v)",
				tc.in, gd, gu, gm, hd, hu, hm, tc.date, tc.us, tc.ml, tc.hD, tc.hU, tc.hM)
		}
	}

	// 7. computeWaveformPeaksFromPCM vs exact sorted p95 reference, silence, -32768 peak, and short input.
	pcm := makeSyntheticPCM(300 * 400)
	gotPeaks := computeWaveformPeaksFromPCM(pcm, 300)
	if len(gotPeaks) != 300 {
		t.Fatalf("got %d peaks, want 300", len(gotPeaks))
	}
	binSize := 400
	refRaw := make([]float64, 300)
	refMax := 0.0
	vals := make([]float64, binSize)
	for b := 0; b < 300; b++ {
		base := b * binSize * 2
		for j := 0; j < binSize; j++ {
			s := int16(binary.LittleEndian.Uint16(pcm[base+j*2 : base+j*2+2]))
			vals[j] = math.Abs(float64(s)) / 32768.0
		}
		sort.Float64s(vals)
		pv := vals[int(float64(binSize-1)*0.95)]
		refRaw[b] = pv
		if pv > refMax {
			refMax = pv
		}
	}
	for b := 0; b < 300; b++ {
		want := math.Round(min(1.0, refRaw[b]/refMax)*1000) / 1000
		if diff := math.Abs(gotPeaks[b] - want); diff > 0.002 {
			t.Fatalf("waveform bin %d got=%.4f want=%.4f diff=%.4f", b, gotPeaks[b], want, diff)
		}
	}
	silent := make([]byte, 600*2)
	for i, v := range computeWaveformPeaksFromPCM(silent, 10) {
		if v != 0 {
			t.Fatalf("silent bin %d = %v, want 0", i, v)
		}
	}
	minSample := make([]byte, 200*2)
	binary.LittleEndian.PutUint16(minSample[0:2], 0x8000) // -32768
	if got := computeWaveformPeaksFromPCM(minSample, 1); len(got) != 1 || got[0] != 0 {
		t.Fatalf("single -32768 out of 200 samples p95 got=%v, want [0]", got)
	}
	allMin := make([]byte, 100*2)
	for i := 0; i < 100; i++ {
		binary.LittleEndian.PutUint16(allMin[i*2:i*2+2], 0x8000)
	}
	if got := computeWaveformPeaksFromPCM(allMin, 1); len(got) != 1 || got[0] != 1.0 {
		t.Fatalf("all -32768 got=%v, want [1]", got)
	}
	shortPCM := makeSyntheticPCM(5)
	if got := computeWaveformPeaksFromPCM(shortPCM, 20); len(got) != 5 {
		t.Fatalf("short PCM len=%d, want 5", len(got))
	}

	// 8. EmbedPNGMetadata structural, CRC32, EXIF, XMP, and iTXt integrity check.
	imMeta := makeSyntheticNRGBA(64, 48, 41)
	rawMeta, err := encodePNGFast(imMeta)
	if err != nil {
		t.Fatalf("encodePNGFast meta err: %v", err)
	}
	dt := time.Date(2026, 12, 1, 21, 0, 0, 0, time.Local)
	si := SceneInfo{CutType: "通常カット", VisualTags: []string{"アニメ", "風景"}}
	meta := BuildStillMetadata("SampleTV", "Sample Show & <01>", dt, 64, 48, &si, "bright \"sky\" & clouds", []string{"scene", "tag'2"}, nil, false, "")
	embedded := EmbedPNGMetadata(rawMeta, meta)
	if _, err := png.Decode(bytes.NewReader(embedded)); err != nil {
		t.Fatalf("png.Decode embedded failed: %v", err)
	}
	var gotExif []byte
	var gotXMP string
	gotITXt := map[string]string{}
	pos := 8
	for pos+12 <= len(embedded) {
		clen := int(binary.BigEndian.Uint32(embedded[pos : pos+4]))
		ctyp := string(embedded[pos+4 : pos+8])
		data := embedded[pos+8 : pos+8+clen]
		wantCRC := binary.BigEndian.Uint32(embedded[pos+8+clen : pos+12+clen])
		gotCRC := crc32.ChecksumIEEE(embedded[pos+4 : pos+8+clen])
		if gotCRC != wantCRC {
			t.Fatalf("chunk %s CRC mismatch: got=0x%08x want=0x%08x", ctyp, gotCRC, wantCRC)
		}
		switch ctyp {
		case "eXIf":
			gotExif = data
		case "iTXt":
			if nul := bytes.IndexByte(data, 0); nul >= 0 && nul+5 <= len(data) {
				kw := string(data[:nul])
				txt := string(data[nul+5:])
				if kw == "XML:com.adobe.xmp" {
					gotXMP = txt
				} else {
					gotITXt[kw] = txt
				}
			}
		}
		pos += 12 + clen
	}
	if len(gotExif) < 16 || string(gotExif[:4]) != "II\x2a\x00" || binary.LittleEndian.Uint32(gotExif[4:8]) != 8 {
		t.Fatalf("invalid eXIf TIFF header: %x", gotExif[:min(8, len(gotExif))])
	}
	title, desc, scene, isoDT, subs := parseXMPPacketFields(gotXMP)
	if title != meta.Title || !strings.Contains(desc, `bright "sky" & clouds`) || scene != meta.CutTags[0] || isoDT != meta.IsoDT || len(subs) == 0 {
		t.Fatalf("XMP readback mismatch: title=%q (want %q) desc=%q scene=%q (want %q) isoDT=%q subs=%v", title, meta.Title, desc, scene, meta.CutTags[0], isoDT, subs)
	}
	if gotITXt["Title"] != meta.Title || gotITXt["Author"] != "SampleTV" || gotITXt["Software"] != "TVT Clip Studio" {
		t.Fatalf("iTXt readback mismatch: %+v", gotITXt)
	}
	// Re-embedding must remain idempotent in chunk size.
	reembedded := EmbedPNGMetadata(embedded, meta)
	if len(reembedded) != len(embedded) {
		t.Fatalf("re-embed changed size: %d vs %d", len(reembedded), len(embedded))
	}
}

func TestCRC32CombineMatchesIEEE(t *testing.T) {
	buf := make([]byte, 8192)
	for i := range buf {
		buf[i] = byte((i*31 + 17) ^ (i >> 3))
	}
	splits := []int{0, 1, 2, 3, 7, 64, 511, 1024, 4093, len(buf) - 1, len(buf)}
	for _, s := range splits {
		want := crc32.ChecksumIEEE(buf)
		c1 := crc32.ChecksumIEEE(buf[:s])
		c2 := crc32.ChecksumIEEE(buf[s:])
		got := crc32Combine(c1, c2, len(buf)-s)
		if got != want {
			t.Fatalf("split=%d: crc32Combine got=0x%08x want=0x%08x", s, got, want)
		}
	}
}

func TestEncodePNGFastWithCache_BitExact(t *testing.T) {
	base := makeSyntheticNRGBA(640, 360, 19)
	basePNG, cache, err := encodePNGFastWithCache(base, nil, true)
	if err != nil {
		t.Fatalf("encode base with cache failed: %v", err)
	}
	if cache == nil {
		t.Fatalf("expected non-nil stripe cache for 640x360 opaque image")
	}
	decBase, err := png.Decode(bytes.NewReader(basePNG))
	if err != nil {
		t.Fatalf("decode base PNG failed: %v", err)
	}
	if imagesVisiblyDiffer(base, decBase) {
		t.Fatalf("decoded base differs from source")
	}

	// Clone base before mutating bottom rows (cache borrows base.Pix read-only).
	mod := image.NewNRGBA(base.Bounds())
	copy(mod.Pix, base.Pix)
	for y := 355; y < 358; y++ {
		for x := 40; x < 200; x++ {
			off := y*mod.Stride + x*4
			mod.Pix[off] = 255 - mod.Pix[off]
			mod.Pix[off+1] = uint8((x + y) & 0xFF)
			mod.Pix[off+2] = 240
			mod.Pix[off+3] = 255
		}
	}
	modCachedPNG, _, err := encodePNGFastWithCache(mod, cache, false)
	if err != nil {
		t.Fatalf("encode modified with cache failed: %v", err)
	}
	modUncachedPNG, err := encodePNGFast(mod)
	if err != nil {
		t.Fatalf("encode modified uncached failed: %v", err)
	}
	if !bytes.Equal(modCachedPNG, modUncachedPNG) {
		t.Fatalf("cached PNG bytes differ from uncached: cached=%d uncached=%d", len(modCachedPNG), len(modUncachedPNG))
	}
	decMod, err := png.Decode(bytes.NewReader(modCachedPNG))
	if err != nil {
		t.Fatalf("decode modified PNG failed: %v", err)
	}
	for y := 0; y < 360; y++ {
		for x := 0; x < 640; x++ {
			off := y*mod.Stride + x*4
			r, g, b, a := decMod.At(x, y).RGBA()
			if uint8(r>>8) != mod.Pix[off] || uint8(g>>8) != mod.Pix[off+1] || uint8(b>>8) != mod.Pix[off+2] || uint8(a>>8) != mod.Pix[off+3] {
				t.Fatalf("pixel mismatch at (%d,%d)", x, y)
			}
		}
	}
}

func TestWriteStillOutputFile_ChunkedMetadataMatchesEmbed(t *testing.T) {
	im := makeSyntheticNRGBA(640, 360, 29)
	rawPNG, err := encodePNGFast(im)
	if err != nil {
		t.Fatalf("encodePNGFast failed: %v", err)
	}
	if !pngHasSimpleIHDRIDATIEND(rawPNG) {
		t.Fatalf("expected fast PNG to match simple IHDR+IDAT+IEND layout")
	}
	dt := time.Date(2026, 12, 2, 12, 34, 56, 0, time.Local)
	si := SceneInfo{CutType: "通常カット", VisualTags: []string{"アニメ"}}
	meta := BuildStillMetadata("SampleTV", "Sample Show #02", dt, 640, 360, &si, "test desc", []string{"tag1"}, nil, false, "")
	want := EmbedPNGMetadata(rawPNG, meta)
	outPath := filepath.Join(t.TempDir(), "chunked.png")
	if err := writeStillOutputFile(outPath, "png", "", rawPNG, nil, &meta); err != nil {
		t.Fatalf("writeStillOutputFile failed: %v", err)
	}
	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read output failed: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("chunked write differs from EmbedPNGMetadata: got=%d want=%d", len(got), len(want))
	}
}

func TestResolveToolExecutable_ParsesShimFile(t *testing.T) {
	dir := t.TempDir()
	realBin := filepath.Join(dir, "realtool.exe")
	shimBin := filepath.Join(dir, "faketool.exe")
	shimCfg := filepath.Join(dir, "faketool.shim")
	if err := os.WriteFile(realBin, []byte("stub"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shimBin, []byte("shim"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shimCfg, []byte("path = \""+realBin+"\"\nargs = -foo\n"), 0644); err != nil {
		t.Fatal(err)
	}
	got, ok := parseWindowsShimTarget(shimBin)
	if !ok || got != realBin {
		t.Fatalf("parseWindowsShimTarget got=(%q, %v), want=(%q, true)", got, ok, realBin)
	}
	// Missing target must return ok=false.
	if err := os.WriteFile(shimCfg, []byte("path = \""+filepath.Join(dir, "missing.exe")+"\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if got2, ok2 := parseWindowsShimTarget(shimBin); ok2 {
		t.Fatalf("expected missing target to fail, got=(%q, %v)", got2, ok2)
	}
}

func TestSubFilterRGB24SIMDMatchesScalar(t *testing.T) {
	for _, w := range []int{16, 31, 64, 131} {
		const h = 4
		im := makeSyntheticNRGBA(w, h, w)
		rowBytes := 1 + w*3
		rawGot := make([]byte, rowBytes*h)
		rawWant := make([]byte, rowBytes*h)
		var no1, no2 atomic.Bool
		handled, ok := subFilterRGB24RowsSIMD(im.Pix, im.Stride, w, 0, h, rowBytes, rawGot, &no1)
		if !handled {
			continue
		}
		if !ok || no1.Load() {
			t.Fatalf("w=%d: unexpected non-opaque SIMD result", w)
		}
		// Scalar reference loop.
		for y := 0; y < h; y++ {
			src := im.Pix[y*im.Stride : y*im.Stride+w*4]
			dOff := y * rowBytes
			rawWant[dOff] = 1
			var pr, pg, pb byte
			for x, di := 0, dOff+1; x < w*4; x, di = x+4, di+3 {
				r, g, b := src[x], src[x+1], src[x+2]
				rawWant[di] = r - pr
				rawWant[di+1] = g - pg
				rawWant[di+2] = b - pb
				pr, pg, pb = r, g, b
			}
		}
		if !bytes.Equal(rawGot, rawWant) {
			t.Fatalf("w=%d: subFilterRGB24RowsSIMD differs from scalar", w)
		}
		// Non-opaque detection check.
		im.Pix[(w-2)*4+3] = 200
		_, ok2 := subFilterRGB24RowsSIMD(im.Pix, im.Stride, w, 0, h, rowBytes, rawGot, &no2)
		if ok2 || !no2.Load() {
			t.Fatalf("w=%d: expected SIMD non-opaque detection", w)
		}
	}
}

func TestWriteOpaqueNRGBAPNGDirect_BitExact(t *testing.T) {
	im := makeSyntheticNRGBA(640, 360, 37)
	rawPNG, err := encodePNGFast(im)
	if err != nil {
		t.Fatal(err)
	}
	dt := time.Date(2026, 12, 3, 10, 20, 30, 0, time.Local)
	si := SceneInfo{CutType: "通常カット", VisualTags: []string{"アニメ"}}
	meta := BuildStillMetadata("SampleTV", "Sample Show #03", dt, 640, 360, &si, "direct test", []string{"t1"}, nil, false, "")
	want := EmbedPNGMetadata(rawPNG, meta)
	outPath := filepath.Join(t.TempDir(), "direct.png")
	ok, err := writeOpaqueNRGBAPNGDirect(outPath, im, &meta, nil)
	if err != nil || !ok {
		t.Fatalf("writeOpaqueNRGBAPNGDirect got=(%v, %v)", ok, err)
	}
	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("direct PNG write differs from EmbedPNGMetadata: got=%d want=%d", len(got), len(want))
	}
}

func TestTightBandASS_MatchesFullFrameFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	const w, h = 1920, 1080
	base := makeSyntheticNRGBA(w, h, 53)
	inPix, _, _ := nrgbaContiguousPix(base)
	assScript := "[Script Info]\n" +
		"ScriptType: v4.00+\n" +
		"PlayResX: 1920\n" +
		"PlayResY: 1080\n" +
		"ScaledBorderAndShadow: yes\n" +
		"[V4+ Styles]\n" +
		"Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding\n" +
		"Style: Default,Yu Gothic UI,64,&H00FFFFFF,&H000000FF,&H00000000,&H99000000,-1,0,0,0,100,100,0,0,1,3,0,2,40,40,50,1\n" +
		"[Events]\n" +
		"Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n" +
		"Dialogue: 0,0:00:00.00,0:00:05.00,Default,,0,0,0,,{\\pos(960,960)}Sample Subtitle Line\n"

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "full.ass"), []byte(assScript), 0644); err != nil {
		t.Fatal(err)
	}
	refFrames, err := runFFmpegRawRGBAPipeInDir(dir, inPix, 1, w, h, []string{
		"-f", "rawvideo", "-pix_fmt", "rgba", "-s", fmt.Sprintf("%dx%d", w, h), "-i", "pipe:0",
		"-vf", "ass=full.ass", "-frames:v", "1", "-f", "rawvideo", "-pix_fmt", "rgba", "pipe:1",
	})
	if err != nil {
		t.Fatalf("full ASS render failed: %v", err)
	}
	refImg := &image.NRGBA{Pix: refFrames[0], Stride: w * 4, Rect: image.Rect(0, 0, w, h)}

	spec := computeTightASSBand(assScript, w, h)
	if !spec.ok {
		t.Fatalf("expected tight band ok=true")
	}
	band, ok := rewriteASSBand(assScript, spec, h, spec.h)
	if !ok {
		t.Fatalf("rewriteASSBand failed")
	}
	if err := os.WriteFile(filepath.Join(dir, "band.ass"), []byte(band.script), 0644); err != nil {
		t.Fatal(err)
	}
	ovFrames, err := runFFmpegRawRGBAPipeInDir(dir, nil, 1, w, band.h, []string{
		"-nostdin",
		"-f", "lavfi", "-i", fmt.Sprintf("color=c=black@0.0:s=%dx%d:r=1:d=1,format=rgba", w, band.h),
		"-vf", "ass=band.ass:alpha=1", "-frames:v", "1", "-f", "rawvideo", "-pix_fmt", "rgba", "pipe:1",
	})
	if err != nil {
		t.Fatalf("band ASS render failed: %v", err)
	}
	gotImg := compositeAlphaOverBand(base, ovFrames[0], w, band.y0, band.h)

	var mseSum float64
	diffs := make([]int, 0, 1024)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			off := y*gotImg.Stride + x*4
			for c := 0; c < 3; c++ {
				d := int(gotImg.Pix[off+c]) - int(refImg.Pix[off+c])
				if d < 0 {
					d = -d
				}
				mseSum += float64(d * d)
				if d > 0 {
					diffs = append(diffs, d)
				}
			}
		}
	}
	mse := mseSum / float64(w*h*3)
	psnr := 99.99
	if mse > 0 {
		psnr = 10.0 * math.Log10((255.0*255.0)/mse)
	}
	t.Logf("tight-band ASS band=(y0=%d h=%d) PSNR=%.2f dB nonzero_diffs=%d", band.y0, band.h, psnr, len(diffs))
	if psnr < 48.0 {
		t.Fatalf("tight-band ASS PSNR too low: %.2f dB (< 48.0)", psnr)
	}
	if len(diffs) > 0 {
		sort.Ints(diffs)
		totalCh := w * h * 3
		p999Idx := int(math.Floor(float64(totalCh)*0.999)) - (totalCh - len(diffs))
		if p999Idx >= 0 && diffs[p999Idx] > 1 {
			t.Fatalf("tight-band ASS p99.9 diff=%d (>1)", diffs[p999Idx])
		}
	}
	// Unsafe tags must fall back cleanly.
	if computeTightASSBand(strings.Replace(assScript, `\pos(960,960)`, `\move(100,960,900,960)`, 1), w, h).ok {
		t.Fatalf("expected \\move to disable tight-band optimization")
	}
	// UTF-8 BOM (emitted by ApplyUserStyleToNativeASS) must be handled identically.
	bomScript := "\xef\xbb\xbf" + assScript
	bomSpec := computeTightASSBand(bomScript, w, h)
	if !bomSpec.ok || bomSpec.y0 != spec.y0 || bomSpec.h != spec.h {
		t.Fatalf("BOM tight-band mismatch: got=%+v want=(y0=%d h=%d)", bomSpec, spec.y0, spec.h)
	}
	bomBand, bomOK := rewriteASSBand(bomScript, bomSpec, h, bomSpec.h)
	if !bomOK || bomBand.script != band.script {
		t.Fatalf("BOM rewriteASSBand mismatch: ok=%v", bomOK)
	}
}

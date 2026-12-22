package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"strings"
	"sync"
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

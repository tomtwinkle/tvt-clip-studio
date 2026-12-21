package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func makeTestPatternImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{
				R: uint8((x * 5) % 256),
				G: uint8((y * 7) % 256),
				B: uint8(((x + y) * 3) % 256),
				A: 255,
			})
		}
	}
	return img
}

func TestBuildStillMetadata_EscapingAndScene(t *testing.T) {
	img := makeTestPatternImage(160, 90)
	sc := AnalyzeStillScene(img, true, "anime_ai", true, "サンプルドラマ #01 <テスト> & \"引用\"", "通常カット")
	if sc.CutType != "通常カット" || len(sc.VisualTags) == 0 {
		t.Fatalf("AnalyzeStillScene unexpected: %+v", sc)
	}
	dt := time.Date(2026, 12, 2, 10, 20, 30, 0, time.Local)
	tSec := 12.5
	m := BuildStillMetadata("サンプルCH", "サンプルドラマ #01 <テスト> & \"引用\"", dt, 160, 90, &sc, "メモ <tag>", []string{"笑顔"}, &tSec, true, "")
	if m.Program != "サンプルドラマ" {
		t.Errorf("program mismatch: %q", m.Program)
	}
	xmp := string(BuildXMPBytes(m))
	if strings.Contains(xmp, "<テスト>") || !strings.Contains(xmp, "&lt;テスト&gt;") {
		t.Errorf("XMP XML escaping failed: %s", xmp)
	}
}

func TestEmbedPNGMetadata_RoundTripAndIdempotent(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, makeTestPatternImage(64, 36)); err != nil {
		t.Fatal(err)
	}
	dt := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	sc := SceneInfo{CutType: "表情・アップ", VisualTags: []string{"日中・屋外"}}
	m := BuildStillMetadata("サンプルCH", "サンプルドラマ #01「はじまり」[字]", dt, 64, 36, &sc, "会話シーン", []string{"主人公"}, nil, false, "")

	out1 := EmbedPNGMetadata(buf.Bytes(), m)
	if _, err := png.Decode(bytes.NewReader(out1)); err != nil {
		t.Fatalf("first embedded PNG invalid: %v", err)
	}
	out2 := EmbedPNGMetadata(out1, m)
	if _, err := png.Decode(bytes.NewReader(out2)); err != nil {
		t.Fatalf("re-embedded PNG invalid: %v", err)
	}
	if bytes.Count(out2, []byte("XML:com.adobe.xmp")) != 1 {
		t.Errorf("expected exactly 1 XMP chunk after re-embed, got %d", bytes.Count(out2, []byte("XML:com.adobe.xmp")))
	}

	pngPath := filepath.Join(t.TempDir(), "test.png")
	if err := os.WriteFile(pngPath, out2, 0644); err != nil {
		t.Fatal(err)
	}
	var rec CatalogRecord
	extractPNGMeta(pngPath, &rec)
	if rec.Channel != "サンプルCH" || !strings.Contains(rec.EventRaw, "サンプルドラマ") || rec.SceneNote != "会話シーン" || rec.SceneCut == "" {
		t.Errorf("extractPNGMeta failed: %+v", rec)
	}
	st, _ := os.Stat(pngPath)
	diskRec := extractRecordFromDiskFile(pngPath, st, []string{filepath.Dir(pngPath)})
	if diskRec.Program != "サンプルドラマ" || !strings.Contains(diskRec.Episode, "第01話") {
		t.Errorf("extractRecordFromDiskFile failed: %+v", diskRec)
	}
}

func TestEmbedJPEGMetadata_RoundTrip(t *testing.T) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, makeTestPatternImage(64, 36), &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	dt := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	sc := SceneInfo{CutType: "風景", VisualTags: []string{"高コントラスト"}}
	m := BuildStillMetadata("サンプルCH", "サンプルドラマ #02", dt, 64, 36, &sc, "街並み", nil, nil, false, "")

	out := EmbedJPEGMetadata(buf.Bytes(), m)
	if _, err := jpeg.Decode(bytes.NewReader(out)); err != nil {
		t.Fatalf("embedded JPEG invalid: %v", err)
	}
	jpgPath := filepath.Join(t.TempDir(), "test.jpg")
	if err := os.WriteFile(jpgPath, out, 0644); err != nil {
		t.Fatal(err)
	}
	var rec CatalogRecord
	extractJPEGMeta(jpgPath, &rec)
	if rec.Channel != "サンプルCH" || rec.EventRaw != "サンプルドラマ #02" || rec.SceneCut != "風景" || rec.SceneNote != "街並み" {
		t.Errorf("extractJPEGMeta failed: %+v", rec)
	}

	// Re-embedding JPEG metadata strips prior Exif/XMP/IPTC segments instead of duplicating them
	m2 := BuildStillMetadata("サンプルCH", "サンプルドラマ #02", dt, 64, 36, &sc, "AI追記後の説明", []string{"キャラA"}, nil, false, "")
	out2 := EmbedJPEGMetadata(out, m2)
	if _, err := jpeg.Decode(bytes.NewReader(out2)); err != nil {
		t.Fatalf("re-embedded JPEG invalid: %v", err)
	}
	if cnt := bytes.Count(out2, []byte("Exif\x00\x00")); cnt != 1 {
		t.Errorf("expected exactly 1 Exif APP1 segment after re-embed, got %d", cnt)
	}
	if cnt := bytes.Count(out2, []byte("http://ns.adobe.com/xap/1.0/\x00")); cnt != 1 {
		t.Errorf("expected exactly 1 XMP APP1 segment after re-embed, got %d", cnt)
	}
	if cnt := bytes.Count(out2, []byte("Photoshop 3.0\x00")); cnt != 1 {
		t.Errorf("expected exactly 1 Photoshop APP13 segment after re-embed, got %d", cnt)
	}
	var rec2 CatalogRecord
	extractJPEGMeta(func() string {
		p := filepath.Join(t.TempDir(), "reembed.jpg")
		_ = os.WriteFile(p, out2, 0644)
		return p
	}(), &rec2)
	if rec2.SceneNote != "AI追記後の説明" {
		t.Errorf("re-embedded JPEG note got %q", rec2.SceneNote)
	}
}

func TestEmbedWebPMetadata_RoundTripAndReembed(t *testing.T) {
	// Minimal lossless RIFF/WEBP container (16x16 VP8L payload)
	var riff bytes.Buffer
	riff.WriteString("RIFF")
	riff.Write([]byte{0, 0, 0, 0})
	riff.WriteString("WEBP")
	riff.WriteString("VP8L")
	vp8lPayload := []byte{0x2F, 0x0F, 0x3C, 0x00, 0x00, 0x00, 0x00, 0x00}
	var lsz [4]byte
	binary.LittleEndian.PutUint32(lsz[:], uint32(len(vp8lPayload)))
	riff.Write(lsz[:])
	riff.Write(vp8lPayload)
	raw := riff.Bytes()
	binary.LittleEndian.PutUint32(raw[4:8], uint32(len(raw)-8))

	dt := time.Date(2026, 12, 6, 12, 0, 0, 0, time.Local)
	sc := SceneInfo{CutType: "通常カット"}
	m := BuildStillMetadata("サンプルCH", "サンプル番組", dt, 16, 16, &sc, "WebP説明", []string{"タグA"}, nil, false, "")
	out := EmbedWebPMetadata(raw, m)
	if string(out[0:4]) != "RIFF" || string(out[8:12]) != "WEBP" {
		t.Fatalf("invalid RIFF/WEBP header")
	}
	if !bytes.Contains(out, []byte("VP8X")) || !bytes.Contains(out, []byte("EXIF")) || !bytes.Contains(out, []byte("XMP ")) {
		t.Fatalf("WebP missing VP8X/EXIF/XMP chunks")
	}
	if !bytes.Contains(out, []byte("WebP説明")) {
		t.Errorf("WebP missing description payload")
	}
	out2 := EmbedWebPMetadata(out, m)
	if bytes.Count(out2, []byte("EXIF")) != 1 || bytes.Count(out2, []byte("XMP ")) != 1 {
		t.Errorf("WebP re-embed duplicated EXIF/XMP chunks")
	}
}

func writeSyntheticGIF(t *testing.T, path string) {
	t.Helper()
	pal := color.Palette{color.Black, color.White, color.RGBA{200, 40, 40, 255}}
	f1 := image.NewPaletted(image.Rect(0, 0, 32, 32), pal)
	f2 := image.NewPaletted(image.Rect(0, 0, 32, 32), pal)
	f2.SetColorIndex(10, 10, 2)
	g := gif.GIF{
		Image: []*image.Paletted{f1, f2},
		Delay: []int{5, 5},
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &g); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestEmbedAndCopyGIFMetadata_StandardVsXMP(t *testing.T) {
	dir := t.TempDir()
	gifStd := filepath.Join(dir, "std.gif")
	gifXMP := filepath.Join(dir, "xmp.gif")
	gifStripped := filepath.Join(dir, "stripped.gif")
	writeSyntheticGIF(t, gifStd)
	writeSyntheticGIF(t, gifXMP)
	writeSyntheticGIF(t, gifStripped)

	dt := time.Date(2026, 12, 2, 11, 0, 0, 0, time.Local)
	sc := SceneInfo{CutType: "アニメGIF", VisualTags: []string{"ループ"}}
	m := BuildStillMetadata("サンプルCH", "サンプルドラマ #03", dt, 32, 32, &sc, "動きシーン", []string{"走り"}, nil, false, "0.00s - 1.00s")

	// includeXMP=false -> Comment Extension only, NO XMP DataXMP trailer
	if err := EmbedGIFMetadataWithOptions(gifStd, m, false); err != nil {
		t.Fatalf("EmbedGIFMetadataWithOptions std: %v", err)
	}
	rawStd, _ := os.ReadFile(gifStd)
	if !bytes.Contains(rawStd, []byte{0x21, 0xFE}) {
		t.Errorf("missing GIF89a Comment Extension in std.gif")
	}
	if bytes.Contains(rawStd, []byte("XMP DataXMP")) {
		t.Errorf("std.gif must not contain XMP DataXMP block")
	}
	if _, err := gif.DecodeAll(bytes.NewReader(rawStd)); err != nil {
		t.Fatalf("std.gif failed decode: %v", err)
	}
	var rec CatalogRecord
	extractGIFMeta(gifStd, &rec)
	if rec.Channel != "サンプルCH" || rec.EventRaw != "サンプルドラマ #03" || rec.SceneNote != "動きシーン" {
		t.Errorf("extractGIFMeta failed: %+v", rec)
	}

	// includeXMP=true -> includes XMP DataXMP block
	if err := EmbedGIFMetadataWithOptions(gifXMP, m, true); err != nil {
		t.Fatalf("EmbedGIFMetadataWithOptions xmp: %v", err)
	}
	rawXMP, _ := os.ReadFile(gifXMP)
	if !bytes.Contains(rawXMP, []byte("XMP DataXMP")) {
		t.Errorf("xmp.gif expected XMP DataXMP block")
	}

	// CopyGIFMetadataWithOptions(..., false) preserves Comment but strips XMP
	if err := CopyGIFMetadataWithOptions(gifXMP, gifStripped, false); err != nil {
		t.Fatalf("CopyGIFMetadataWithOptions: %v", err)
	}
	rawStripped, _ := os.ReadFile(gifStripped)
	if !bytes.Contains(rawStripped, []byte{0x21, 0xFE}) {
		t.Errorf("stripped.gif missing Comment Extension")
	}
	if bytes.Contains(rawStripped, []byte("XMP DataXMP")) {
		t.Errorf("stripped.gif should have stripped XMP DataXMP")
	}
}

func TestMetaWriteQueue_AsyncEmbedAndOrdering(t *testing.T) {
	dir := t.TempDir()
	pngPath := filepath.Join(dir, "sample.png")
	jpgPath := filepath.Join(dir, "sample.jpg")

	im := makeTestPatternImage(32, 32)
	var pbuf, jbuf bytes.Buffer
	if err := png.Encode(&pbuf, im); err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(&jbuf, im, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pngPath, pbuf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jpgPath, jbuf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}

	dt := time.Date(2026, 12, 3, 21, 15, 0, 0, time.Local)
	q := NewMetaWriteQueue(nil, 2)
	var afterSawTitle bool
	if !q.Enqueue(MetaWriteJob{
		FilePath:  pngPath,
		Ext:       "png",
		Channel:   "サンプルCH",
		Event:     "サンプルアニメ #04「夜明け」",
		DT:        dt,
		Preset:    "fast_deblock",
		SceneNote: "テストシーン",
		UserTags:  []string{"テストタグ"},
		AfterWrite: func(fp string) {
			raw, err := os.ReadFile(fp)
			if err == nil && bytes.Contains(raw, []byte("サンプルアニメ")) && bytes.Contains(raw, []byte("第04話")) {
				afterSawTitle = true
			}
		},
	}) {
		t.Fatal("failed to enqueue png job")
	}
	if !q.Enqueue(MetaWriteJob{
		FilePath: jpgPath,
		Ext:      "jpg",
		Channel:  "サンプルCH",
		Event:    "サンプルアニメ #04「夜明け」",
		DT:       dt,
		Preset:   "pure",
	}) {
		t.Fatal("failed to enqueue jpg job")
	}
	q.Stop(5 * time.Second)
	if q.Enqueue(MetaWriteJob{FilePath: pngPath, Ext: "png"}) {
		t.Error("expected Enqueue after Stop to return false")
	}
	if !afterSawTitle {
		t.Error("expected PNG metadata to be written on disk before AfterWrite hook ran")
	}

	st, err := os.Stat(pngPath)
	if err != nil {
		t.Fatal(err)
	}
	if st.ModTime().Unix() != dt.Unix() {
		t.Errorf("png mtime = %v, want %v", st.ModTime(), dt)
	}
	rawJ, err := os.ReadFile(jpgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(rawJ, []byte("TVT Clip Studio")) {
		t.Error("expected JPEG metadata written asynchronously")
	}
}

func TestEnhanceQueue_AsyncUpgradeFallbackAndDeletedFile(t *testing.T) {
	dir := t.TempDir()
	imSmall := makeTestPatternImage(16, 16)
	var pbuf bytes.Buffer
	if err := png.Encode(&pbuf, imSmall); err != nil {
		t.Fatal(err)
	}
	dt := time.Date(2026, 12, 4, 22, 10, 0, 0, time.Local)

	// (a) Happy path: upgrades 16x16 placeholder to 32x32, embeds metadata, preserves Chtimes, deletes OwnsTS, fires onEnhanced
	outA := filepath.Join(dir, "a.png")
	tsA := filepath.Join(dir, "temp_a.ts")
	_ = os.WriteFile(outA, pbuf.Bytes(), 0644)
	_ = os.WriteFile(tsA, []byte("dummyts"), 0644)

	mq := NewMetaWriteQueue(nil, 1)
	var enhCount int
	var enhPath string
	var afterSawTitle bool
	eq := NewEnhanceQueue(mq, nil, func(job EnhanceJob, sz int64, _ float64) {
		if sz > 0 {
			enhCount++
			enhPath = job.FilePath
		}
	})
	eq.extractFn = func(_ MediaProbe, _, _ float64, _ string, outPNG string) error {
		return os.WriteFile(outPNG, pbuf.Bytes(), 0644)
	}
	eq.upscaleFn = func(_, _, _ string, _, _ int) (*image.NRGBA, bool) {
		return toNRGBA(makeTestPatternImage(32, 32)), true
	}

	if !eq.Enqueue(EnhanceJob{
		TempDir:   dir,
		SrcTSPath: tsA,
		OwnsTS:    true,
		Probe:     MediaProbe{SrcWidth: 16, SrcHeight: 16, DisplayWidth: 32, DisplayHeight: 32},
		Preset:    "anime_ai",
		Ext:       "png",
		DispW:     32,
		DispH:     32,
		Channel:   "サンプルCH",
		Event:     "サンプル作品A #02",
		FilePath:  outA,
		DT:        dt,
		UseEmbed:  true,
		MetaJob: &MetaWriteJob{
			FilePath: outA,
			Ext:      "png",
			Channel:  "サンプルCH",
			Event:    "サンプル作品A #02",
			DT:       dt,
			Preset:   "anime_ai",
			AfterWrite: func(fp string) {
				if raw, err := os.ReadFile(fp); err == nil && bytes.Contains(raw, []byte("第02話")) {
					afterSawTitle = true
				}
			},
		},
	}) {
		t.Fatal("enqueue A failed")
	}

	// Only enqueue outA on eq so enhCount==1 and enhPath==outA deterministically
	eq.Stop(5 * time.Second)
	mq.Stop(5 * time.Second)

	if enhCount != 1 || enhPath != outA || !afterSawTitle {
		t.Errorf("upgrade A failed: count=%d path=%q after=%v", enhCount, enhPath, afterSawTitle)
	}
	if _, err := os.Stat(tsA); !os.IsNotExist(err) {
		t.Errorf("owned temp TS A must be removed after enhance")
	}
	if decA, err := os.Open(outA); err == nil {
		imA, _, _ := image.Decode(decA)
		_ = decA.Close()
		if imA == nil || imA.Bounds().Dx() != 32 {
			t.Errorf("expected outA upgraded to 32x32, got %v", imA)
		}
	}

	// Test fallback & deleted-file guard deterministically on a fresh queue whose upscaleFn returns false
	mq2 := NewMetaWriteQueue(nil, 1)
	eq2 := NewEnhanceQueue(mq2, nil, nil)
	eq2.extractFn = func(_ MediaProbe, _, _ float64, _ string, outPNG string) error {
		return os.WriteFile(outPNG, pbuf.Bytes(), 0644)
	}
	eq2.upscaleFn = func(_, _, _ string, _, _ int) (*image.NRGBA, bool) {
		return nil, false
	}
	outC := filepath.Join(dir, "c.png")
	tsC := filepath.Join(dir, "temp_c.ts")
	_ = os.WriteFile(outC, pbuf.Bytes(), 0644)
	_ = os.WriteFile(tsC, []byte("dummyts"), 0644)
	eq2.Enqueue(EnhanceJob{
		TempDir:   dir,
		SrcTSPath: tsC,
		OwnsTS:    true,
		Probe:     MediaProbe{SrcWidth: 16, SrcHeight: 16},
		Preset:    "anime_ai",
		Ext:       "png",
		DispW:     16,
		DispH:     16,
		FilePath:  outC,
		DT:        dt,
		UseEmbed:  true,
		MetaJob: &MetaWriteJob{
			FilePath: outC,
			Ext:      "png",
			Channel:  "サンプルCH",
			Event:    "サンプル作品B #03",
			DT:       dt,
			Preset:   "anime_ai",
		},
	})
	deletedOut := filepath.Join(dir, "deleted.png")
	tsDel := filepath.Join(dir, "temp_del.ts")
	_ = os.WriteFile(tsDel, []byte("dummyts"), 0644)
	eq2.Enqueue(EnhanceJob{
		TempDir:   dir,
		SrcTSPath: tsDel,
		OwnsTS:    true,
		FilePath:  deletedOut,
		DT:        dt,
	})
	eq2.Stop(5 * time.Second)
	mq2.Stop(5 * time.Second)

	rawC, _ := os.ReadFile(outC)
	if !bytes.Contains(rawC, []byte("第03話")) {
		t.Errorf("expected fallback metadata embedded on outC after upscale failure")
	}
	if _, err := os.Stat(tsC); !os.IsNotExist(err) {
		t.Errorf("owned temp TS C must be removed on fallback")
	}
	if _, err := os.Stat(deletedOut); !os.IsNotExist(err) {
		t.Errorf("deleted output file must NOT be resurrected")
	}
	if _, err := os.Stat(tsDel); !os.IsNotExist(err) {
		t.Errorf("owned temp TS for deleted file must be removed")
	}
}

func TestEnhanceQueue_ForwardsUpscaleMethodAndEnabled(t *testing.T) {
	dir := t.TempDir()
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	var pbuf bytes.Buffer
	if err := png.Encode(&pbuf, img); err != nil {
		t.Fatalf("png encode failed: %v", err)
	}
	outPath := filepath.Join(dir, "up_method.png")
	if err := os.WriteFile(outPath, pbuf.Bytes(), 0644); err != nil {
		t.Fatalf("write out failed: %v", err)
	}

	var gotMethod string
	var gotEnabled bool
	var gotW, gotH int
	called := make(chan struct{}, 1)

	eq := NewEnhanceQueue(nil, nil, func(_ EnhanceJob, _ int64, _ float64) {
		select {
		case called <- struct{}{}:
		default:
		}
	})
	eq.extractFn = func(_ MediaProbe, _, _ float64, _ string, outPNG string) error {
		return os.WriteFile(outPNG, pbuf.Bytes(), 0644)
	}
	eq.upscaleWithMethodFn = func(_, _, _, upscaleMethod string, upscaleEnabled bool, dispW, dispH int) (*image.NRGBA, bool) {
		gotMethod = upscaleMethod
		gotEnabled = upscaleEnabled
		gotW, gotH = dispW, dispH
		return image.NewNRGBA(image.Rect(0, 0, dispW, dispH)), true
	}

	if !eq.Enqueue(EnhanceJob{
		TempDir:        dir,
		Probe:          MediaProbe{SrcWidth: 16, SrcHeight: 16},
		Preset:         "pure",
		UpscaleMethod:  "realesrgan_x4plus_anime",
		UpscaleEnabled: true,
		Ext:            "png",
		DispW:          16,
		DispH:          16,
		TargetW:        32,
		TargetH:        32,
		FilePath:       outPath,
		DT:             time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}) {
		t.Fatal("failed to enqueue enhance job")
	}
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for enhance job completion")
	}
	eq.Stop(5 * time.Second)

	if gotMethod != "realesrgan_x4plus_anime" || !gotEnabled || gotW != 32 || gotH != 32 {
		t.Fatalf("unexpected upscaleWithMethod args: method=%q enabled=%v size=%dx%d", gotMethod, gotEnabled, gotW, gotH)
	}
}

func TestStagedTempLifecycle_MetaEnhanceAndLocalAI(t *testing.T) {
	dir := t.TempDir()
	imSmall := makeTestPatternImage(16, 16)
	var pbuf bytes.Buffer
	if err := png.Encode(&pbuf, imSmall); err != nil {
		t.Fatal(err)
	}
	dt := time.Date(2026, 12, 5, 19, 30, 0, 0, time.Local)

	// (a) MetaWriteQueue with StagedTemp: true and no AI job finalizes tmp_m.png -> m.png
	mFinal := filepath.Join(dir, "m.png")
	mTmp := withTempPrefix(mFinal)
	_ = os.WriteFile(mTmp, pbuf.Bytes(), 0644)
	var mFinalized int
	mq := NewMetaWriteQueue(nil, 1)
	mq.SetOnFinalized(func(_ int, fp string, sz int64) {
		if fp == mFinal && sz > 0 {
			mFinalized++
		}
	})
	if !mq.Enqueue(MetaWriteJob{
		FilePath:   mFinal,
		Ext:        "png",
		Channel:    "サンプルCH",
		Event:      "サンプル作品M #01",
		DT:         dt,
		Preset:     "pure",
		StagedTemp: true,
	}) {
		t.Fatal("enqueue meta staged failed")
	}
	mq.Stop(5 * time.Second)
	if mFinalized != 1 {
		t.Errorf("(a) expected mFinalized=1, got %d", mFinalized)
	}
	if _, err := os.Stat(mTmp); !os.IsNotExist(err) {
		t.Errorf("(a) tmp_m.png must be removed after finalize")
	}
	if raw, err := os.ReadFile(mFinal); err != nil || !bytes.Contains(raw, []byte("第01話")) {
		t.Errorf("(a) m.png missing metadata after finalize: err=%v", err)
	}

	// (b) EnhanceQueue with StagedTemp: true upgrades and finalizes tmp_e.png -> e.png
	eFinal := filepath.Join(dir, "e.png")
	eTmp := withTempPrefix(eFinal)
	_ = os.WriteFile(eTmp, pbuf.Bytes(), 0644)
	var eFinalized int
	eq := NewEnhanceQueue(nil, nil, nil)
	eq.SetOnFinalized(func(_ int, fp string, sz int64) {
		if fp == eFinal && sz > 0 {
			eFinalized++
		}
	})
	eq.extractFn = func(_ MediaProbe, _, _ float64, _ string, outPNG string) error {
		return os.WriteFile(outPNG, pbuf.Bytes(), 0644)
	}
	eq.upscaleFn = func(_, _, _ string, _, _ int) (*image.NRGBA, bool) {
		return toNRGBA(makeTestPatternImage(32, 32)), true
	}
	if !eq.Enqueue(EnhanceJob{
		TempDir:    dir,
		Probe:      MediaProbe{SrcWidth: 16, SrcHeight: 16, DisplayWidth: 32, DisplayHeight: 32},
		Preset:     "anime_ai",
		Ext:        "png",
		DispW:      32,
		DispH:      32,
		Channel:    "サンプルCH",
		Event:      "サンプル作品E #02",
		FilePath:   eFinal,
		DT:         dt,
		UseEmbed:   true,
		StagedTemp: true,
	}) {
		t.Fatal("enqueue enhance staged failed")
	}
	eq.Stop(5 * time.Second)
	if eFinalized != 1 {
		t.Errorf("(b) expected eFinalized=1, got %d", eFinalized)
	}
	if _, err := os.Stat(eTmp); !os.IsNotExist(err) {
		t.Errorf("(b) tmp_e.png must be removed after finalize")
	}
	if f, err := os.Open(eFinal); err == nil {
		im, _, _ := image.Decode(f)
		_ = f.Close()
		if im == nil || im.Bounds().Dx() != 32 {
			t.Errorf("(b) e.png not upgraded to 32x32: %v", im)
		}
	} else {
		t.Errorf("(b) e.png missing: %v", err)
	}

	// (c) EnhanceQueue fallback with StagedTemp: true hands off to MetaWriteQueue and finalizes tmp_f.png -> f.png
	fFinal := filepath.Join(dir, "f.png")
	fTmp := withTempPrefix(fFinal)
	_ = os.WriteFile(fTmp, pbuf.Bytes(), 0644)
	var fFinalized int
	mqFB := NewMetaWriteQueue(nil, 1)
	mqFB.SetOnFinalized(func(_ int, fp string, sz int64) {
		if fp == fFinal && sz > 0 {
			fFinalized++
		}
	})
	eqFB := NewEnhanceQueue(mqFB, nil, nil)
	eqFB.extractFn = func(_ MediaProbe, _, _ float64, _ string, outPNG string) error {
		return os.WriteFile(outPNG, pbuf.Bytes(), 0644)
	}
	eqFB.upscaleFn = func(_, _, _ string, _, _ int) (*image.NRGBA, bool) {
		return nil, false
	}
	if !eqFB.Enqueue(EnhanceJob{
		TempDir:    dir,
		Probe:      MediaProbe{SrcWidth: 16, SrcHeight: 16},
		Preset:     "anime_ai",
		Ext:        "png",
		DispW:      16,
		DispH:      16,
		FilePath:   fFinal,
		DT:         dt,
		UseEmbed:   true,
		StagedTemp: true,
		MetaJob: &MetaWriteJob{
			FilePath:   fFinal,
			Ext:        "png",
			Channel:    "サンプルCH",
			Event:      "サンプル作品F #03",
			DT:         dt,
			Preset:     "anime_ai",
			StagedTemp: true,
		},
	}) {
		t.Fatal("enqueue enhance fallback failed")
	}
	eqFB.Stop(5 * time.Second)
	mqFB.Stop(5 * time.Second)
	if fFinalized != 1 {
		t.Errorf("(c) expected fFinalized=1, got %d", fFinalized)
	}
	if _, err := os.Stat(fTmp); !os.IsNotExist(err) {
		t.Errorf("(c) tmp_f.png must be removed after fallback finalize")
	}
	if raw, err := os.ReadFile(fFinal); err != nil || !bytes.Contains(raw, []byte("第03話")) {
		t.Errorf("(c) f.png missing metadata after fallback: err=%v", err)
	}

	// (d) LocalAIManager with StagedTemp: true where inference fails still finalizes tmp_ai_err.png -> ai_err.png
	aiCfg := defaultConfig(dir)
	aiCfg.EmbedSearchMetadata = true
	aiCfg.AutoLocalAIMetadata = true
	aiCfg.LocalAIMode = "openai_api"
	aiCfg.LocalAIEndpoint = "http://127.0.0.1:9/v1"
	aiErrFinal := filepath.Join(dir, "ai_err.png")
	aiErrTmp := withTempPrefix(aiErrFinal)
	_ = os.WriteFile(aiErrTmp, pbuf.Bytes(), 0644)
	var aiErrFinalized atomic.Int32
	doneAI := make(chan struct{}, 1)
	aiMgr := NewLocalAIManager(dir, aiCfg, nil)
	aiMgr.SetOnFinalized(func(_ int, fp string, sz int64) {
		if fp == aiErrFinal && sz > 0 {
			aiErrFinalized.Add(1)
			select {
			case doneAI <- struct{}{}:
			default:
			}
		}
	})
	if !aiMgr.EnqueueEnrich(AIEnrichJob{FilePath: aiErrFinal, Ext: "png", StagedTemp: true}) {
		t.Fatal("(d) enqueue AI error job failed")
	}
	select {
	case <-doneAI:
	case <-time.After(10 * time.Second):
		t.Errorf("(d) timed out waiting for enrichFile error finalize")
	}
	aiMgr.Stop()
	if aiErrFinalized.Load() != 1 {
		t.Errorf("(d) expected aiErrFinalized=1, got %d", aiErrFinalized.Load())
	}
	if _, err := os.Stat(aiErrTmp); !os.IsNotExist(err) {
		t.Errorf("(d) tmp_ai_err.png must be finalized on error")
	}
	if _, err := os.Stat(aiErrFinal); err != nil {
		t.Errorf("(d) ai_err.png missing: %v", err)
	}

	// (e) LocalAIManager.Stop() drain finalizes queued StagedTemp: true jobs
	drainFinal := filepath.Join(dir, "drain.png")
	drainTmp := withTempPrefix(drainFinal)
	_ = os.WriteFile(drainTmp, pbuf.Bytes(), 0644)
	aiDrain := newTestLocalAIManager(aiCfg)
	if !aiDrain.EnqueueEnrich(AIEnrichJob{FilePath: drainFinal, Ext: "png", StagedTemp: true}) {
		t.Fatal("(e) enqueue drain job failed")
	}
	aiDrain.Stop()
	if _, err := os.Stat(drainTmp); !os.IsNotExist(err) {
		t.Errorf("(e) tmp_drain.png must be finalized on Stop drain")
	}
	if _, err := os.Stat(drainFinal); err != nil {
		t.Errorf("(e) drain.png missing: %v", err)
	}

	// (f) Deleted tmp_ file guard: neither MetaWriteQueue nor EnhanceQueue resurrects tmp_gone.png
	goneFinal := filepath.Join(dir, "gone.png")
	goneTmp := withTempPrefix(goneFinal)
	mqGone := NewMetaWriteQueue(nil, 1)
	eqGone := NewEnhanceQueue(mqGone, nil, nil)
	mqGone.Enqueue(MetaWriteJob{FilePath: goneFinal, Ext: "png", StagedTemp: true})
	eqGone.Enqueue(EnhanceJob{FilePath: goneFinal, Ext: "png", StagedTemp: true})
	eqGone.Stop(5 * time.Second)
	mqGone.Stop(5 * time.Second)
	if _, err := os.Stat(goneFinal); !os.IsNotExist(err) {
		t.Errorf("(f) deleted gone.png must not be resurrected")
	}
	if _, err := os.Stat(goneTmp); !os.IsNotExist(err) {
		t.Errorf("(f) deleted tmp_gone.png must not be resurrected")
	}

	// (g) EnhanceQueue and MetaWriteQueue finalize tmp_ BEFORE handing off to LocalAIManager
	// so slow/queued VLM tagging never keeps output files prefixed with tmp_.
	gEnhFinal := filepath.Join(dir, "g_enh.png")
	gEnhTmp := withTempPrefix(gEnhFinal)
	gMetaFinal := filepath.Join(dir, "g_meta.png")
	gMetaTmp := withTempPrefix(gMetaFinal)
	_ = os.WriteFile(gEnhTmp, pbuf.Bytes(), 0644)
	_ = os.WriteFile(gMetaTmp, pbuf.Bytes(), 0644)

	aiUnstarted := newTestLocalAIManager(aiCfg)
	var gEnhFin, gMetaFin atomic.Int32
	mqG := NewMetaWriteQueue(aiUnstarted, 1)
	mqG.SetOnFinalized(func(_ int, fp string, sz int64) {
		if fp == gMetaFinal && sz > 0 {
			gMetaFin.Add(1)
		}
	})
	eqG := NewEnhanceQueue(mqG, aiUnstarted, nil)
	eqG.SetOnFinalized(func(_ int, fp string, sz int64) {
		if fp == gEnhFinal && sz > 0 {
			gEnhFin.Add(1)
		}
	})
	eqG.extractFn = func(_ MediaProbe, _, _ float64, _ string, outPNG string) error {
		return os.WriteFile(outPNG, pbuf.Bytes(), 0644)
	}
	eqG.upscaleFn = func(_, _, _ string, _, _ int) (*image.NRGBA, bool) {
		return toNRGBA(makeTestPatternImage(32, 32)), true
	}

	if !eqG.Enqueue(EnhanceJob{
		TempDir:    dir,
		Probe:      MediaProbe{SrcWidth: 16, SrcHeight: 16, DisplayWidth: 32, DisplayHeight: 32},
		Preset:     "anime_ai",
		Ext:        "png",
		DispW:      32,
		DispH:      32,
		Channel:    "サンプルCH",
		Event:      "サンプル作品G #01",
		FilePath:   gEnhFinal,
		DT:         dt,
		UseEmbed:   true,
		StagedTemp: true,
		MetaJob: &MetaWriteJob{
			FilePath:   gEnhFinal,
			Ext:        "png",
			Channel:    "サンプルCH",
			Event:      "サンプル作品G #01",
			DT:         dt,
			Preset:     "anime_ai",
			StagedTemp: true,
			AIJob: &AIEnrichJob{
				FilePath:   gEnhFinal,
				Ext:        "png",
				StagedTemp: true,
			},
		},
	}) {
		t.Fatal("(g) enqueue enhance failed")
	}
	if !mqG.Enqueue(MetaWriteJob{
		FilePath:   gMetaFinal,
		Ext:        "png",
		Channel:    "サンプルCH",
		Event:      "サンプル作品G #02",
		DT:         dt,
		Preset:     "pure",
		StagedTemp: true,
		AIJob: &AIEnrichJob{
			FilePath:   gMetaFinal,
			Ext:        "png",
			StagedTemp: true,
		},
	}) {
		t.Fatal("(g) enqueue meta failed")
	}

	eqG.Stop(5 * time.Second)
	mqG.Stop(5 * time.Second)

	if gEnhFin.Load() != 1 || gMetaFin.Load() != 1 {
		t.Errorf("(g) expected both finalized before AI ran: enh=%d meta=%d", gEnhFin.Load(), gMetaFin.Load())
	}
	for _, p := range []string{gEnhTmp, gMetaTmp} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("(g) staged tmp file still exists while AI job queued: %s", p)
		}
	}
	for _, p := range []string{gEnhFinal, gMetaFinal} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("(g) final file missing while AI job queued: %s (%v)", p, err)
		}
	}
	seenAI := make(map[string]bool)
	for i := 0; i < 2; i++ {
		select {
		case aj := <-aiUnstarted.queue:
			if aj.StagedTemp {
				t.Errorf("(g) AI job %s must have StagedTemp=false", aj.FilePath)
			}
			seenAI[aj.FilePath] = true
		default:
			t.Fatalf("(g) expected 2 AI jobs queued in LocalAIManager, got %d", i)
		}
	}
	if !seenAI[gEnhFinal] || !seenAI[gMetaFinal] {
		t.Errorf("(g) missing expected AI jobs: %+v", seenAI)
	}
}

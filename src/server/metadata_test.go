package main

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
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

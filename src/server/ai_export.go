package main

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/adler32"
	"hash/crc32"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const defaultCmdTimeout = 5 * time.Minute

type CropBox struct {
	X int
	Y int
	W int
	H int
}

func NormalizeCrop(crop map[string]any, dispW, dispH int) *CropBox {
	if crop == nil {
		return nil
	}
	getInt := func(k string) int {
		v, ok := crop[k]
		if !ok || v == nil {
			return 0
		}
		switch t := v.(type) {
		case float64:
			return int(math.Round(t))
		case int:
			return t
		case int64:
			return int(t)
		}
		return 0
	}
	x := max(0, getInt("x"))
	y := max(0, getInt("y"))
	w := getInt("w")
	h := getInt("h")
	if w < 16 || h < 16 {
		return nil
	}
	if x+w > dispW {
		w = dispW - x
	}
	if y+h > dispH {
		h = dispH - y
	}
	w = (w / 2) * 2
	h = (h / 2) * 2
	x = (x / 2) * 2
	y = (y / 2) * 2
	if w < 16 || h < 16 {
		return nil
	}
	return &CropBox{X: x, Y: y, W: w, H: h}
}

func runCmdArgs(exe string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), defaultCmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	hideCmdWindow(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("%s timed out after %v", filepath.Base(exe), defaultCmdTimeout)
		}
		msg := summarizeFFmpegStderr(stderr.String(), 400)
		return fmt.Errorf("%s failed (%w): %s", filepath.Base(exe), err, msg)
	}
	return nil
}

func runFFmpeg(args ...string) error {
	full := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, args...)
	return runCmdArgs(ffmpegExe(), full...)
}

func findSystemJapaneseFont(preferred string) string {
	low := strings.ToLower(strings.TrimSpace(preferred))
	var pref []string
	switch {
	case strings.Contains(low, "meiryo") || strings.Contains(low, "メイリオ"):
		pref = []string{`C:\Windows\Fonts\meiryob.ttc`, `C:\Windows\Fonts\meiryo.ttc`}
	case strings.Contains(low, "yu") || strings.Contains(low, "游"):
		pref = []string{`C:\Windows\Fonts\YuGothB.ttc`, `C:\Windows\Fonts\YuGothM.ttc`}
	case strings.Contains(low, "biz"):
		pref = []string{`C:\Windows\Fonts\BIZ-UDGothicB.ttc`, `C:\Windows\Fonts\BIZ-UDGothicR.ttc`}
	case strings.Contains(low, "mincho") || strings.Contains(low, "明朝"):
		pref = []string{`C:\Windows\Fonts\msmincho.ttc`}
	case strings.Contains(low, "gothic") || strings.Contains(low, "ゴシック"):
		pref = []string{`C:\Windows\Fonts\msgothic.ttc`}
	}
	defaults := []string{
		`C:\Windows\Fonts\YuGothB.ttc`,
		`C:\Windows\Fonts\meiryob.ttc`,
		`C:\Windows\Fonts\meiryo.ttc`,
		`C:\Windows\Fonts\YuGothM.ttc`,
		`C:\Windows\Fonts\msgothic.ttc`,
		`C:\Windows\Fonts\msmincho.ttc`,
		`/usr/share/fonts/opentype/noto/NotoSansCJK-Bold.ttc`,
		`/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc`,
	}
	for _, c := range append(pref, defaults...) {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

func imagesVisiblyDiffer(a, b image.Image) bool {
	if a == nil || b == nil {
		return false
	}
	ab, bb := a.Bounds(), b.Bounds()
	if ab.Dx() != bb.Dx() || ab.Dy() != bb.Dy() {
		return true
	}
	w, h := ab.Dx(), ab.Dy()
	diffCnt := 0
	step := max(1, min(w, h)/120)
	var aPix, bPix []byte
	var aStride, bStride int
	switch ia := a.(type) {
	case *image.NRGBA:
		aPix, aStride = ia.Pix, ia.Stride
	case *image.RGBA:
		aPix, aStride = ia.Pix, ia.Stride
	}
	switch ib := b.(type) {
	case *image.NRGBA:
		bPix, bStride = ib.Pix, ib.Stride
	case *image.RGBA:
		bPix, bStride = ib.Pix, ib.Stride
	}
	if aPix != nil && bPix != nil {
		aMinX, aMinY := ab.Min.X, ab.Min.Y
		bMinX, bMinY := bb.Min.X, bb.Min.Y
		if na, ok := a.(*image.NRGBA); ok {
			aMinX -= na.Rect.Min.X
			aMinY -= na.Rect.Min.Y
		} else if ra, ok := a.(*image.RGBA); ok {
			aMinX -= ra.Rect.Min.X
			aMinY -= ra.Rect.Min.Y
		}
		if nb, ok := b.(*image.NRGBA); ok {
			bMinX -= nb.Rect.Min.X
			bMinY -= nb.Rect.Min.Y
		} else if rb, ok := b.(*image.RGBA); ok {
			bMinX -= rb.Rect.Min.X
			bMinY -= rb.Rect.Min.Y
		}
		for y := 0; y < h; y += step {
			aRow := (aMinY+y)*aStride + aMinX*4
			bRow := (bMinY+y)*bStride + bMinX*4
			for x := 0; x < w; x += step {
				ao := aRow + x*4
				bo := bRow + x*4
				dr := int(aPix[ao]) - int(bPix[bo])
				dg := int(aPix[ao+1]) - int(bPix[bo+1])
				db := int(aPix[ao+2]) - int(bPix[bo+2])
				if dr < 0 {
					dr = -dr
				}
				if dg < 0 {
					dg = -dg
				}
				if db < 0 {
					db = -db
				}
				if dr+dg+db > 24 {
					diffCnt++
					if diffCnt >= 15 {
						return true
					}
				}
			}
		}
		return false
	}
	for y := 0; y < h; y += step {
		for x := 0; x < w; x += step {
			r1, g1, b1, _ := a.At(ab.Min.X+x, ab.Min.Y+y).RGBA()
			r2, g2, b2, _ := b.At(bb.Min.X+x, bb.Min.Y+y).RGBA()
			dr := int(r1>>8) - int(r2>>8)
			dg := int(g1>>8) - int(g2>>8)
			db := int(b1>>8) - int(b2>>8)
			if dr < 0 {
				dr = -dr
			}
			if dg < 0 {
				dg = -dg
			}
			if db < 0 {
				db = -db
			}
			if dr+dg+db > 24 {
				diffCnt++
				if diffCnt >= 15 {
					return true
				}
			}
		}
	}
	return false
}

func burnSubtitleTextWithDrawtext(tmpDir, inPNG, outPNG, text string, dispH int, cfg StudioConfig) error {
	clean := strings.TrimSpace(strings.ReplaceAll(text, " / ", "\n"))
	if clean == "" {
		return errors.New("empty subtitle text")
	}
	fontSrc := findSystemJapaneseFont(cfg.SubtitleFontName)
	fontOpt := ""
	if fontSrc != "" {
		if fb, err := os.ReadFile(fontSrc); err == nil && len(fb) > 0 {
			fn := "subfont" + filepath.Ext(fontSrc)
			if os.WriteFile(filepath.Join(tmpDir, fn), fb, 0644) == nil {
				fontOpt = "fontfile=" + fn + ":"
			}
		}
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "arib_txt.txt"), []byte(clean), 0644); err != nil {
		return err
	}
	baseFS := cfg.SubtitleFontSize
	if baseFS < 20 || baseFS > 140 {
		baseFS = 64
	}
	fs := max(20, int(math.Round(float64(baseFS)*float64(dispH)/1080.0)))
	marginBottom := max(28, int(math.Round(float64(dispH)*0.055)))
	colHex := strings.TrimPrefix(strings.TrimSpace(cfg.SubtitleFontColor), "#")
	if len(colHex) != 6 {
		colHex = "FFFFFF"
	}
	boxOpt := ""
	if cfg.SubtitleBgOpacity > 0.01 {
		boxOpt = fmt.Sprintf(":box=1:boxcolor=black@%.2f:boxborderw=14", cfg.SubtitleBgOpacity)
	}
	vf := fmt.Sprintf("drawtext=%stextfile=arib_txt.txt:fontsize=%d:fontcolor=0x%s:borderw=3:bordercolor=black%s:x=(w-text_w)/2:y=h-text_h-%d:line_spacing=10", fontOpt, fs, colHex, boxOpt, marginBottom)
	return runFFmpegInDir(tmpDir, "-i", inPNG, "-vf", vf, "-frames:v", "1", "-update", "1", "-c:v", "png", "-compression_level", "1", outPNG)
}

func runFFmpegInDir(dir string, args ...string) error {
	full := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, args...)
	ctx, cancel := context.WithTimeout(context.Background(), defaultCmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpegExe(), full...)
	if dir != "" {
		cmd.Dir = dir
	}
	hideCmdWindow(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("ffmpeg timed out after %v", defaultCmdTimeout)
		}
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 350 {
			msg = msg[:350]
		}
		return fmt.Errorf("ffmpeg failed (%w): %s", err, msg)
	}
	return nil
}

func vulkanExecutable(baseDir string) (string, string) {
	dir := filepath.Join(baseDir, "Tools", "realesrgan-ncnn-vulkan")
	exe := filepath.Join(dir, "realesrgan-ncnn-vulkan.exe")
	models := filepath.Join(dir, "models")
	if _, err := os.Stat(exe); err == nil {
		return exe, models
	}
	return "", ""
}

const (
	maxPooledPNGRawCap    = 32 * 1024 * 1024
	maxPooledPNGStripeCap = 4 * 1024 * 1024
)

var (
	fastPNGZlibPool = sync.Pool{
		New: func() any {
			zw, err := zlib.NewWriterLevel(nil, zlib.HuffmanOnly)
			if err != nil {
				return nil
			}
			return zw
		},
	}
	fastPNGFlatePool = sync.Pool{
		New: func() any {
			fw, err := flate.NewWriter(io.Discard, flate.HuffmanOnly)
			if err != nil {
				return nil
			}
			return fw
		},
	}
	fastPNGStripeBufPool sync.Pool
	fastPNGRawPool       sync.Pool
)

// adler32Combine merges Adler-32 checksums of contiguous byte slices A and B given len(B) (RFC 1950).
func adler32Combine(adler1, adler2 uint32, len2 int) uint32 {
	const mod uint64 = 65521
	if len2 <= 0 {
		return adler1
	}
	rem := uint64(len2) % mod
	s1A := uint64(adler1 & 0xffff)
	s2A := uint64((adler1 >> 16) & 0xffff)
	s1B := uint64(adler2 & 0xffff)
	s2B := uint64((adler2 >> 16) & 0xffff)
	s1 := (s1A + s1B + mod - 1) % mod
	s2 := (s2A + s2B + rem*((s1A+mod-1)%mod)) % mod
	return uint32((s2 << 16) | s1)
}

// gf2MatrixTimes / gf2MatrixSquare / crc32Combine merge IEEE CRC-32 checksums of contiguous
// byte slices A and B given len(B) in O(log len(B)) time (standard zlib GF(2) operator method).
func gf2MatrixTimes(mat *[32]uint32, vec uint32) uint32 {
	var sum uint32
	i := 0
	for vec != 0 {
		if vec&1 != 0 {
			sum ^= mat[i]
		}
		vec >>= 1
		i++
	}
	return sum
}

func gf2MatrixSquare(square, mat *[32]uint32) {
	for n := 0; n < 32; n++ {
		square[n] = gf2MatrixTimes(mat, mat[n])
	}
}

func crc32Combine(crc1, crc2 uint32, len2 int) uint32 {
	if len2 <= 0 {
		return crc1
	}
	var even [32]uint32
	var odd [32]uint32
	odd[0] = 0xedb88320
	row := uint32(1)
	for n := 1; n < 32; n++ {
		odd[n] = row
		row <<= 1
	}
	gf2MatrixSquare(&even, &odd)
	gf2MatrixSquare(&odd, &even)
	l := uint64(len2)
	for {
		gf2MatrixSquare(&even, &odd)
		if l&1 != 0 {
			crc1 = gf2MatrixTimes(&even, crc1)
		}
		l >>= 1
		if l == 0 {
			break
		}
		gf2MatrixSquare(&odd, &even)
		if l&1 != 0 {
			crc1 = gf2MatrixTimes(&odd, crc1)
		}
		l >>= 1
		if l == 0 {
			break
		}
	}
	return crc1 ^ crc2
}

// fastPNGStripeCache stores per-stripe compressed DEFLATE payloads, Adler-32, and CRC-32
// values from an opaque base NRGBA image so variant encodes (e.g. subtitle overlays) skip
// unchanged stripes completely. basePix is borrowed read-only and must not be mutated while
// the cache is active; stripes alias the returned PNG buffer (immutable after return).
type fastPNGStripeCache struct {
	w, h, workers int
	basePix       []byte
	baseStride    int
	stripes       [][]byte
	adlers        []uint32
	crcs          []uint32
	rawLens       []int
}

func appendPNGChunk(dst []byte, typ string, data []byte) []byte {
	var hdr [8]byte
	binary.BigEndian.PutUint32(hdr[0:4], uint32(len(data)))
	copy(hdr[4:8], typ)
	dst = append(dst, hdr[:]...)
	if len(data) > 0 {
		dst = append(dst, data...)
	}
	crc := crc32.ChecksumIEEE(hdr[4:8])
	if len(data) > 0 {
		crc = crc32.Update(crc, crc32.IEEETable, data)
	}
	var cbuf [4]byte
	binary.BigEndian.PutUint32(cbuf[:], crc)
	return append(dst, cbuf[:]...)
}

func writePNGChunk(buf *bytes.Buffer, typ string, data []byte) {
	var hdr [8]byte
	binary.BigEndian.PutUint32(hdr[0:4], uint32(len(data)))
	copy(hdr[4:8], typ)
	buf.Write(hdr[:])
	if len(data) > 0 {
		buf.Write(data)
	}
	crc := crc32.ChecksumIEEE(hdr[4:8])
	if len(data) > 0 {
		crc = crc32.Update(crc, crc32.IEEETable, data)
	}
	var cbuf [4]byte
	binary.BigEndian.PutUint32(cbuf[:], crc)
	buf.Write(cbuf[:])
}

func subFilterRGB24Rows(pix []byte, stride, w, yStart, yEnd, rowBytes int, raw []byte, nonOpaque *atomic.Bool) bool {
	if handled, ok := subFilterRGB24RowsSIMD(pix, stride, w, yStart, yEnd, rowBytes, raw, nonOpaque); handled {
		return ok
	}
	srcRowLen := w * 4
	for y := yStart; y < yEnd; y++ {
		if nonOpaque.Load() {
			return false
		}
		src := pix[y*stride : y*stride+srcRowLen]
		dOff := y * rowBytes
		raw[dOff] = 1 // PNG filter type 1 (Sub)
		dst := raw[dOff+1 : dOff+rowBytes]
		_ = src[srcRowLen-1]
		_ = dst[w*3-1]
		alphaMask := uint32(0xFF000000)
		var pr, pg, pb byte
		x, di := 0, 0
		for ; x+16 <= srcRowLen; x, di = x+16, di+12 {
			s := src[x : x+16]
			d := dst[di : di+12]
			_ = s[15]
			_ = d[11]
			p0 := binary.LittleEndian.Uint32(s[0:4])
			p1 := binary.LittleEndian.Uint32(s[4:8])
			p2 := binary.LittleEndian.Uint32(s[8:12])
			p3 := binary.LittleEndian.Uint32(s[12:16])
			alphaMask &= p0 & p1 & p2 & p3

			r0, g0, b0 := byte(p0), byte(p0>>8), byte(p0>>16)
			r1, g1, b1 := byte(p1), byte(p1>>8), byte(p1>>16)
			r2, g2, b2 := byte(p2), byte(p2>>8), byte(p2>>16)
			r3, g3, b3 := byte(p3), byte(p3>>8), byte(p3>>16)

			dr0, dg0, db0 := r0-pr, g0-pg, b0-pb
			dr1, dg1, db1 := r1-r0, g1-g0, b1-b0
			dr2, dg2, db2 := r2-r1, g2-g1, b2-b1
			dr3, dg3, db3 := r3-r2, g3-g2, b3-b2
			pr, pg, pb = r3, g3, b3

			binary.LittleEndian.PutUint32(d[0:4], uint32(dr0)|uint32(dg0)<<8|uint32(db0)<<16|uint32(dr1)<<24)
			binary.LittleEndian.PutUint32(d[4:8], uint32(dg1)|uint32(db1)<<8|uint32(dr2)<<16|uint32(dg2)<<24)
			binary.LittleEndian.PutUint32(d[8:12], uint32(db2)|uint32(dr3)<<8|uint32(dg3)<<16|uint32(db3)<<24)
		}
		for ; x < srcRowLen; x, di = x+4, di+3 {
			alphaMask &= uint32(src[x+3]) << 24
			r, g, b := src[x], src[x+1], src[x+2]
			dst[di] = r - pr
			dst[di+1] = g - pg
			dst[di+2] = b - pb
			pr, pg, pb = r, g, b
		}
		if alphaMask != 0xFF000000 {
			nonOpaque.Store(true)
			return false
		}
	}
	return true
}

func encodeOpaqueRGB24PNG(pix []byte, stride, w, h int) ([]byte, bool, error) {
	data, _, ok, err := encodeOpaqueRGB24PNGWithCache(pix, stride, w, h, nil, false)
	return data, ok, err
}

func stripesPixelsEqual(pixA []byte, strideA int, pixB []byte, strideB int, w, ys, ye int) bool {
	rowBytes := w * 4
	for y := ys; y < ye; y++ {
		oa := y * strideA
		ob := y * strideB
		if !bytes.Equal(pixA[oa:oa+rowBytes], pixB[ob:ob+rowBytes]) {
			return false
		}
	}
	return true
}

func writeOpaqueNRGBAPNGDirect(outPath string, img *image.NRGBA, metaVal *StillMetadata, cache *fastPNGStripeCache) (bool, error) {
	_, ok, err := writeOpaqueNRGBAPNGDirectSized(outPath, img, metaVal, cache)
	return ok, err
}

func writeOpaqueNRGBAPNGDirectSized(outPath string, img *image.NRGBA, metaVal *StillMetadata, cache *fastPNGStripeCache) (int64, bool, error) {
	if img == nil {
		return 0, false, nil
	}
	b := img.Bounds()
	off := img.PixOffset(b.Min.X, b.Min.Y)
	var written int64
	_, _, ok, err := encodeOpaqueRGB24PNGInternal(img.Pix[off:], img.Stride, b.Dx(), b.Dy(), cache, false, outPath, metaVal, &written)
	return written, ok, err
}

func encodeOpaqueRGB24PNGWithCache(pix []byte, stride, w, h int, cache *fastPNGStripeCache, saveCache bool) ([]byte, *fastPNGStripeCache, bool, error) {
	return encodeOpaqueRGB24PNGInternal(pix, stride, w, h, cache, saveCache, "", nil, nil)
}

func encodeOpaqueRGB24PNGInternal(pix []byte, stride, w, h int, cache *fastPNGStripeCache, saveCache bool, directOutPath string, metaVal *StillMetadata, writtenOut *int64) ([]byte, *fastPNGStripeCache, bool, error) {
	if w <= 0 || h <= 0 || stride < w*4 || len(pix) < (h-1)*stride+w*4 {
		return nil, nil, false, nil
	}
	rowBytes := 1 + w*3
	need := rowBytes * h

	var rawPtr *[]byte
	var raw []byte
	if p := fastPNGRawPool.Get(); p != nil {
		rawPtr = p.(*[]byte)
		if cap(*rawPtr) >= need {
			raw = (*rawPtr)[:need]
		}
	}
	if raw == nil {
		buf := make([]byte, need)
		raw = buf
		if cap(buf) <= maxPooledPNGRawCap {
			rawPtr = &buf
		}
	}
	defer func() {
		if rawPtr != nil && cap(*rawPtr) <= maxPooledPNGRawCap {
			fastPNGRawPool.Put(rawPtr)
		}
	}()

	var nonOpaque atomic.Bool
	if need >= 256*1024 && h >= 128 && runtime.GOMAXPROCS(0) > 1 {
		workers := min(12, runtime.GOMAXPROCS(0))
		if maxByRows := h / 16; maxByRows < workers {
			workers = maxByRows
		}
		if workers >= 2 {
			const maxStripeWorkers = 12
			var stripeBufs [maxStripeWorkers]*bytes.Buffer
			var stripeBytes [maxStripeWorkers][]byte
			var adlers [maxStripeWorkers]uint32
			var crcs [maxStripeWorkers]uint32
			var stripeLens [maxStripeWorkers]int
			var stripeErrs [maxStripeWorkers]error
			defer func() {
				for wi := 0; wi < workers; wi++ {
					if sb := stripeBufs[wi]; sb != nil && sb.Cap() <= maxPooledPNGStripeCap {
						sb.Reset()
						fastPNGStripeBufPool.Put(sb)
					}
				}
			}()
			canReuse := cache != nil && cache.w == w && cache.h == h && cache.workers == workers &&
				len(cache.stripes) == workers && len(cache.basePix) >= (h-1)*cache.baseStride+w*4

			var wg sync.WaitGroup
			wg.Add(workers)
			for wi := 0; wi < workers; wi++ {
				yStart := (wi * h) / workers
				yEnd := ((wi + 1) * h) / workers
				go func(idx, ys, ye int) {
					defer wg.Done()
					if canReuse && stripesPixelsEqual(pix, stride, cache.basePix, cache.baseStride, w, ys, ye) {
						stripeBytes[idx] = cache.stripes[idx]
						adlers[idx] = cache.adlers[idx]
						crcs[idx] = cache.crcs[idx]
						stripeLens[idx] = cache.rawLens[idx]
						return
					}
					if !subFilterRGB24Rows(pix, stride, w, ys, ye, rowBytes, raw, &nonOpaque) {
						return
					}
					if nonOpaque.Load() {
						return
					}
					stripeRaw := raw[ys*rowBytes : ye*rowBytes]
					adlers[idx] = adler32.Checksum(stripeRaw)
					stripeLens[idx] = len(stripeRaw)

					var sb *bytes.Buffer
					if p := fastPNGStripeBufPool.Get(); p != nil {
						sb = p.(*bytes.Buffer)
						sb.Reset()
					} else {
						sb = &bytes.Buffer{}
					}
					if wantCap := max(4096, len(stripeRaw)/2); sb.Cap() < wantCap {
						sb.Grow(wantCap)
					}
					stripeBufs[idx] = sb

					var fw *flate.Writer
					if p := fastPNGFlatePool.Get(); p != nil {
						fw = p.(*flate.Writer)
						fw.Reset(sb)
					} else {
						var err error
						fw, err = flate.NewWriter(sb, flate.HuffmanOnly)
						if err != nil {
							stripeErrs[idx] = err
							return
						}
					}
					if _, err := fw.Write(stripeRaw); err != nil {
						stripeErrs[idx] = err
						fw.Reset(io.Discard)
						return
					}
					if idx < workers-1 {
						if err := fw.Flush(); err != nil {
							stripeErrs[idx] = err
							fw.Reset(io.Discard)
							return
						}
					} else {
						if err := fw.Close(); err != nil {
							stripeErrs[idx] = err
							fw.Reset(io.Discard)
							return
						}
					}
					fw.Reset(io.Discard)
					fastPNGFlatePool.Put(fw)
					bs := sb.Bytes()
					stripeBytes[idx] = bs
					crcs[idx] = crc32.ChecksumIEEE(bs)
				}(wi, yStart, yEnd)
			}
			wg.Wait()

			if nonOpaque.Load() {
				return nil, nil, false, nil
			}
			for wi := 0; wi < workers; wi++ {
				if stripeErrs[wi] != nil {
					return nil, nil, false, stripeErrs[wi]
				}
			}

			adler := adlers[0]
			payloadSum := len(stripeBytes[0])
			for wi := 1; wi < workers; wi++ {
				adler = adler32Combine(adler, adlers[wi], stripeLens[wi])
				payloadSum += len(stripeBytes[wi])
			}
			idatLen := 2 + payloadSum + 4
			if directOutPath != "" {
				var hdr [33]byte
				copy(hdr[0:8], []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A})
				binary.BigEndian.PutUint32(hdr[8:12], 13)
				copy(hdr[12:16], "IHDR")
				binary.BigEndian.PutUint32(hdr[16:20], uint32(w))
				binary.BigEndian.PutUint32(hdr[20:24], uint32(h))
				hdr[24] = 8
				hdr[25] = 2
				binary.BigEndian.PutUint32(hdr[29:33], crc32.ChecksumIEEE(hdr[12:29]))

				var idatHdr [10]byte
				binary.BigEndian.PutUint32(idatHdr[0:4], uint32(idatLen))
				copy(idatHdr[4:8], "IDAT")
				idatHdr[8] = 0x78
				idatHdr[9] = 0x01
				crc := crc32.ChecksumIEEE(idatHdr[4:10])
				chunks := make([][]byte, 0, workers+4)
				chunks = append(chunks, hdr[:])
				if metaVal != nil {
					chunks = append(chunks, buildPNGMetadataChunks(*metaVal))
				}
				chunks = append(chunks, idatHdr[:])
				for wi := 0; wi < workers; wi++ {
					bs := stripeBytes[wi]
					chunks = append(chunks, bs)
					crc = crc32Combine(crc, crcs[wi], len(bs))
				}
				var trailer [20]byte
				binary.BigEndian.PutUint32(trailer[0:4], adler)
				crc = crc32.Update(crc, crc32.IEEETable, trailer[0:4])
				binary.BigEndian.PutUint32(trailer[4:8], crc)
				copy(trailer[8:20], []byte{0, 0, 0, 0, 'I', 'E', 'N', 'D', 0xAE, 0x42, 0x60, 0x82})
				chunks = append(chunks, trailer[:])
				if wErr := atomicWriteFileChunks(directOutPath, 0644, chunks...); wErr != nil {
					return nil, nil, true, wErr
				}
				if writtenOut != nil {
					var total int64
					for _, c := range chunks {
						total += int64(len(c))
					}
					*writtenOut = total
				}
				if metaVal != nil {
					_ = os.Chtimes(directOutPath, metaVal.DT, metaVal.DT)
				}
				return nil, nil, true, nil
			}
			out := make([]byte, 0, 8+25+12+idatLen+12)
			out = append(out, 137, 80, 78, 71, 13, 10, 26, 10)
			var ihdr [13]byte
			binary.BigEndian.PutUint32(ihdr[0:4], uint32(w))
			binary.BigEndian.PutUint32(ihdr[4:8], uint32(h))
			ihdr[8] = 8 // bit depth
			ihdr[9] = 2 // truecolor RGB (24-bit)
			out = appendPNGChunk(out, "IHDR", ihdr[:])

			idatLenOff := len(out)
			out = append(out, 0, 0, 0, 0, 'I', 'D', 'A', 'T', 0x78, 0x01)
			idatTypeOff := idatLenOff + 4
			binary.BigEndian.PutUint32(out[idatLenOff:idatTypeOff], uint32(idatLen))
			crc := crc32.ChecksumIEEE(out[idatTypeOff:])
			var stripeOffsets [maxStripeWorkers][2]int
			for wi := 0; wi < workers; wi++ {
				bs := stripeBytes[wi]
				st := len(out)
				out = append(out, bs...)
				stripeOffsets[wi] = [2]int{st, len(out)}
				crc = crc32Combine(crc, crcs[wi], len(bs))
			}
			var trailer [8]byte
			binary.BigEndian.PutUint32(trailer[0:4], adler)
			out = append(out, trailer[0:4]...)
			crc = crc32.Update(crc, crc32.IEEETable, trailer[0:4])
			binary.BigEndian.PutUint32(trailer[4:8], crc)
			out = append(out, trailer[4:8]...)
			out = append(out, 0, 0, 0, 0, 'I', 'E', 'N', 'D', 0xAE, 0x42, 0x60, 0x82)

			var outCache *fastPNGStripeCache
			if saveCache {
				outCache = &fastPNGStripeCache{
					w:          w,
					h:          h,
					workers:    workers,
					basePix:    pix,
					baseStride: stride,
					stripes:    make([][]byte, workers),
					adlers:     make([]uint32, workers),
					crcs:       make([]uint32, workers),
					rawLens:    make([]int, workers),
				}
				for wi := 0; wi < workers; wi++ {
					outCache.stripes[wi] = out[stripeOffsets[wi][0]:stripeOffsets[wi][1]]
					outCache.adlers[wi] = adlers[wi]
					outCache.crcs[wi] = crcs[wi]
					outCache.rawLens[wi] = stripeLens[wi]
				}
			}
			return out, outCache, true, nil
		}
	}

	parallelRows(h, 256, func(yStart, yEnd int) {
		subFilterRGB24Rows(pix, stride, w, yStart, yEnd, rowBytes, raw, &nonOpaque)
	})
	if nonOpaque.Load() {
		return nil, nil, false, nil
	}

	var idat bytes.Buffer
	idat.Grow(max(4096, need/2))
	var zw *zlib.Writer
	if p := fastPNGZlibPool.Get(); p != nil {
		zw = p.(*zlib.Writer)
		zw.Reset(&idat)
	} else {
		var err error
		zw, err = zlib.NewWriterLevel(&idat, zlib.HuffmanOnly)
		if err != nil {
			return nil, nil, false, err
		}
	}
	if _, err := zw.Write(raw); err != nil {
		_ = zw.Close()
		return nil, nil, false, err
	}
	if err := zw.Close(); err != nil {
		return nil, nil, false, err
	}
	fastPNGZlibPool.Put(zw)

	var out bytes.Buffer
	out.Grow(64 + idat.Len())
	out.Write([]byte{137, 80, 78, 71, 13, 10, 26, 10})
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], uint32(w))
	binary.BigEndian.PutUint32(ihdr[4:8], uint32(h))
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // truecolor RGB (24-bit)
	writePNGChunk(&out, "IHDR", ihdr[:])
	writePNGChunk(&out, "IDAT", idat.Bytes())
	writePNGChunk(&out, "IEND", nil)
	return out.Bytes(), nil, true, nil
}

func encodePNGFastWithCache(img *image.NRGBA, cache *fastPNGStripeCache, saveCache bool) ([]byte, *fastPNGStripeCache, error) {
	if img != nil {
		b := img.Bounds()
		off := img.PixOffset(b.Min.X, b.Min.Y)
		if data, outCache, ok, err := encodeOpaqueRGB24PNGWithCache(img.Pix[off:], img.Stride, b.Dx(), b.Dy(), cache, saveCache); err != nil {
			return nil, nil, err
		} else if ok {
			return data, outCache, nil
		}
	}
	data, err := encodePNGFast(img)
	return data, nil, err
}

func encodePNGFast(img image.Image) ([]byte, error) {
	if img != nil {
		switch src := img.(type) {
		case *image.NRGBA:
			b := src.Bounds()
			off := src.PixOffset(b.Min.X, b.Min.Y)
			if data, ok, err := encodeOpaqueRGB24PNG(src.Pix[off:], src.Stride, b.Dx(), b.Dy()); err != nil {
				return nil, err
			} else if ok {
				return data, nil
			}
		case *image.RGBA:
			b := src.Bounds()
			off := src.PixOffset(b.Min.X, b.Min.Y)
			if data, ok, err := encodeOpaqueRGB24PNG(src.Pix[off:], src.Stride, b.Dx(), b.Dy()); err != nil {
				return nil, err
			} else if ok {
				return data, nil
			}
		}
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func cropImageInMemory(img image.Image, cb *CropBox) *image.NRGBA {
	if img == nil {
		return nil
	}
	src := toNRGBA(img)
	if cb == nil {
		return src
	}
	b := src.Bounds()
	x0 := max(b.Min.X, b.Min.X+cb.X)
	y0 := max(b.Min.Y, b.Min.Y+cb.Y)
	x1 := min(b.Max.X, x0+cb.W)
	y1 := min(b.Max.Y, y0+cb.H)
	if x1 <= x0 || y1 <= y0 {
		return src
	}
	out := image.NewNRGBA(image.Rect(0, 0, x1-x0, y1-y0))
	for y := y0; y < y1; y++ {
		sOff := src.PixOffset(x0, y)
		dOff := out.PixOffset(0, y-y0)
		copy(out.Pix[dOff:dOff+(x1-x0)*4], src.Pix[sOff:sOff+(x1-x0)*4])
	}
	return out
}

// resizeNRGBABilinear fast-resizes an NRGBA image using precomputed 12-bit fixed-point
// X weights and parallel row processing (no per-pixel float math or second FFmpeg spawn).
func resizeNRGBABilinear(src *image.NRGBA, dstW, dstH int) *image.NRGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw == dstW && sh == dstH {
		return src
	}
	if sw <= 0 || sh <= 0 || dstW <= 0 || dstH <= 0 {
		return src
	}
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	xRatio := float64(sw) / float64(dstW)
	yRatio := float64(sh) / float64(dstH)

	type xTap struct {
		off0 int
		off1 int
		fx   int32
		ifx  int32
	}
	xTaps := make([]xTap, dstW)
	const shift = 12
	const one = 1 << shift
	for x := 0; x < dstW; x++ {
		sx := (float64(x)+0.5)*xRatio - 0.5
		if sx < 0 {
			sx = 0
		}
		x0 := int(sx)
		if x0 >= sw {
			x0 = sw - 1
		}
		x1 := min(sw-1, x0+1)
		fx := int32(math.Round((sx - float64(x0)) * float64(one)))
		fx = max(int32(0), min(int32(one), fx))
		xTaps[x] = xTap{off0: x0 * 4, off1: x1 * 4, fx: fx, ifx: one - fx}
	}

	processRows := func(yStart, yEnd int) {
		if sh == dstH {
			const half1 = int32(1) << (shift - 1)
			for y := yStart; y < yEnd; y++ {
				row0 := y * src.Stride
				dRow := y * dst.Stride
				sLine := src.Pix[row0 : row0+sw*4]
				dLine := dst.Pix[dRow : dRow+dstW*4]
				_ = dLine[dstW*4-1]
				for x := 0; x < dstW; x++ {
					xt := xTaps[x]
					fx := xt.fx
					ifx := xt.ifx
					p0 := xt.off0
					p1 := xt.off1
					dp := x * 4
					dLine[dp] = uint8((int32(sLine[p0])*ifx + int32(sLine[p1])*fx + half1) >> shift)
					dLine[dp+1] = uint8((int32(sLine[p0+1])*ifx + int32(sLine[p1+1])*fx + half1) >> shift)
					dLine[dp+2] = uint8((int32(sLine[p0+2])*ifx + int32(sLine[p1+2])*fx + half1) >> shift)
					dLine[dp+3] = 255
				}
			}
			return
		}
		const half = int32(1) << (shift*2 - 1)
		for y := yStart; y < yEnd; y++ {
			sy := (float64(y)+0.5)*yRatio - 0.5
			if sy < 0 {
				sy = 0
			}
			y0 := int(sy)
			if y0 >= sh {
				y0 = sh - 1
			}
			y1 := min(sh-1, y0+1)
			fy := int32(math.Round((sy - float64(y0)) * float64(one)))
			fy = max(int32(0), min(int32(one), fy))
			ify := one - fy
			row0 := y0 * src.Stride
			row1 := y1 * src.Stride
			dRow := y * dst.Stride
			sLine0 := src.Pix[row0 : row0+sw*4]
			sLine1 := src.Pix[row1 : row1+sw*4]
			dLine := dst.Pix[dRow : dRow+dstW*4]
			_ = dLine[dstW*4-1]
			for x := 0; x < dstW; x++ {
				xt := xTaps[x]
				w00 := xt.ifx * ify
				w10 := xt.fx * ify
				w01 := xt.ifx * fy
				w11 := xt.fx * fy
				p0 := xt.off0
				p1 := xt.off1
				dp := x * 4
				dLine[dp] = uint8((int32(sLine0[p0])*w00 + int32(sLine0[p1])*w10 + int32(sLine1[p0])*w01 + int32(sLine1[p1])*w11 + half) >> (shift * 2))
				dLine[dp+1] = uint8((int32(sLine0[p0+1])*w00 + int32(sLine0[p1+1])*w10 + int32(sLine1[p0+1])*w01 + int32(sLine1[p1+1])*w11 + half) >> (shift * 2))
				dLine[dp+2] = uint8((int32(sLine0[p0+2])*w00 + int32(sLine0[p1+2])*w10 + int32(sLine1[p0+2])*w01 + int32(sLine1[p1+2])*w11 + half) >> (shift * 2))
				dLine[dp+3] = 255
			}
		}
	}

	workers := 1
	if dstH >= 256 {
		workers = min(8, runtime.GOMAXPROCS(0))
	}
	if workers <= 1 {
		processRows(0, dstH)
		return dst
	}
	var wg sync.WaitGroup
	chunk := (dstH + workers - 1) / workers
	for w := 0; w < workers; w++ {
		ys := w * chunk
		if ys >= dstH {
			break
		}
		ye := min(dstH, ys+chunk)
		wg.Add(1)
		go func(sY, eY int) {
			defer wg.Done()
			processRows(sY, eY)
		}(ys, ye)
	}
	wg.Wait()
	return dst
}

func burnActiveASSOrDrawtextOnStill(
	tmpWorkDir string,
	workImg *image.NRGBA,
	rawPNG []byte,
	modified bool,
	aribASS, nicoASS string,
	burnSubtitles bool,
	dispH int,
	cfg StudioConfig,
) (*image.NRGBA, []byte, bool) {
	if workImg == nil || (aribASS == "" && nicoASS == "") {
		return workImg, rawPNG, modified
	}
	var aribBurned, nicoBurned bool
	workImg, rawPNG, modified, aribBurned, nicoBurned = burnASSOverlaysOnStill(tmpWorkDir, workImg, rawPNG, modified, aribASS, nicoASS)
	if burnSubtitles && aribASS != "" && !aribBurned && workImg != nil {
		subTxt := strings.TrimSpace(FormatCuesAsDialogue(ExtractARIBCuesWithColors(aribASS)))
		if subTxt != "" {
			dtIn := filepath.Join(tmpWorkDir, "arib_dt_in.png")
			dtOut := filepath.Join(tmpWorkDir, "arib_dt.png")
			inBytes := rawPNG
			if modified || len(inBytes) == 0 {
				inBytes, _ = encodePNGFast(workImg)
			}
			if len(inBytes) > 0 && os.WriteFile(dtIn, inBytes, 0644) == nil {
				if dtErr := burnSubtitleTextWithDrawtext(tmpWorkDir, dtIn, dtOut, subTxt, dispH, cfg); dtErr == nil {
					if sb, rErr := os.ReadFile(dtOut); rErr == nil {
						if sim, _, dErr := image.Decode(bytes.NewReader(sb)); dErr == nil && imagesVisiblyDiffer(workImg, sim) {
							workImg = toNRGBA(sim)
							rawPNG = sb
							modified = false
						}
					}
				} else {
					logMsg("[arib-burn] drawtext fallback failed: %v", dtErr)
				}
			}
		}
		if nicoASS != "" && !nicoBurned && workImg != nil {
			workImg, rawPNG, modified, _, _ = burnASSOverlaysOnStill(tmpWorkDir, workImg, rawPNG, modified, "", nicoASS)
		}
	}
	return workImg, rawPNG, modified
}

func nrgbaContiguousPix(img *image.NRGBA) ([]byte, int, int) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	rowBytes := w * 4
	if img.Stride == rowBytes && b.Min.X == img.Rect.Min.X && b.Min.Y == img.Rect.Min.Y && len(img.Pix) >= rowBytes*h {
		return img.Pix[:rowBytes*h], w, h
	}
	out := make([]byte, rowBytes*h)
	for y := 0; y < h; y++ {
		srcOff := img.PixOffset(b.Min.X, b.Min.Y+y)
		copy(out[y*rowBytes:(y+1)*rowBytes], img.Pix[srcOff:srcOff+rowBytes])
	}
	return out, w, h
}

func runFFmpegRawRGBAPipeInDir(dir string, stdinData []byte, outFrames, outW, outH int, extraArgs []string) ([][]byte, error) {
	frameBytes := outW * outH * 4
	if outFrames <= 0 || frameBytes <= 0 {
		return nil, fmt.Errorf("invalid rawvideo output dimensions (%dx%d x%d)", outW, outH, outFrames)
	}
	full := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, extraArgs...)
	ctx, cancel := context.WithTimeout(context.Background(), defaultCmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpegExe(), full...)
	if dir != "" {
		cmd.Dir = dir
	}
	hideCmdWindow(cmd)

	var stdin io.WriteCloser
	var err error
	if len(stdinData) > 0 {
		stdin, err = cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		if stdin != nil {
			_ = stdin.Close()
		}
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		if stdin != nil {
			_ = stdin.Close()
		}
		return nil, err
	}

	var writeDone chan struct{}
	if stdin != nil {
		writeDone = make(chan struct{})
		go func() {
			defer close(writeDone)
			_, _ = stdin.Write(stdinData)
			_ = stdin.Close()
		}()
	}

	frames := make([][]byte, outFrames)
	var readErr error
	for i := 0; i < outFrames; i++ {
		buf := make([]byte, frameBytes)
		if _, rErr := io.ReadFull(stdout, buf); rErr != nil {
			readErr = rErr
			break
		}
		frames[i] = buf
	}
	if readErr != nil {
		_, _ = io.Copy(io.Discard, stdout)
	}
	if writeDone != nil {
		<-writeDone
	}
	waitErr := cmd.Wait()
	if waitErr != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("ffmpeg timed out after %v", defaultCmdTimeout)
		}
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 350 {
			msg = msg[:350]
		}
		return nil, fmt.Errorf("ffmpeg failed (%w): %s", waitErr, msg)
	}
	if readErr != nil {
		return nil, fmt.Errorf("ffmpeg rawvideo read failed: %w", readErr)
	}
	return frames, nil
}

// burnASSOverlaysOnStill burns ARIB and/or Nico ASS subtitle filters onto a still image
// in a single FFmpeg invocation using raw RGBA pipes (no intermediate PNG encode/decode).
func burnASSOverlaysOnStill(
	tmpWorkDir string,
	workImg *image.NRGBA,
	rawPNG []byte,
	modified bool,
	aribASS, nicoASS string,
) (*image.NRGBA, []byte, bool, bool, bool) {
	if workImg == nil || (aribASS == "" && nicoASS == "") {
		return workImg, rawPNG, modified, false, false
	}
	var filters []string
	if aribASS != "" {
		if os.WriteFile(filepath.Join(tmpWorkDir, "arib.ass"), []byte(aribASS), 0644) == nil {
			filters = append(filters, "ass=arib.ass")
		}
	}
	hasNico := false
	if nicoASS != "" {
		if os.WriteFile(filepath.Join(tmpWorkDir, "nico.ass"), []byte(nicoASS), 0644) == nil {
			filters = append(filters, "ass=nico.ass")
			hasNico = true
		}
	}
	if len(filters) == 0 {
		return workImg, rawPNG, modified, false, false
	}
	inPix, w, h := nrgbaContiguousPix(workImg)
	outFrames, err := runFFmpegRawRGBAPipeInDir(
		tmpWorkDir, inPix, 1, w, h,
		[]string{
			"-f", "rawvideo", "-pix_fmt", "rgba", "-s", fmt.Sprintf("%dx%d", w, h), "-i", "pipe:0",
			"-vf", strings.Join(filters, ","),
			"-frames:v", "1", "-f", "rawvideo", "-pix_fmt", "rgba", "pipe:1",
		},
	)
	if err != nil {
		logMsg("[ass-burn] still overlay burn failed (%s): %v", strings.Join(filters, ","), err)
		return workImg, rawPNG, modified, false, false
	}
	sim := &image.NRGBA{Pix: outFrames[0], Stride: w * 4, Rect: image.Rect(0, 0, w, h)}
	changed := imagesVisiblyDiffer(workImg, sim)
	if !changed && !hasNico {
		return workImg, rawPNG, modified, false, false
	}
	return sim, nil, true, aribASS != "" && changed, hasNico
}

func resolveESRGANModelAndScale(preset, upscaleMethod string, upscaleEnabled bool) (modelName, scale string, useTile bool) {
	if upscaleEnabled && IsRealESRGANUpscaleMethod(upscaleMethod) {
		switch NormalizeUpscaleMethod(upscaleMethod) {
		case "realesrgan_x4plus_anime":
			return "realesrgan-x4plus-anime", "4", true
		case "realesrgan_x4plus":
			return "realesrgan-x4plus", "4", true
		default:
			return "realesr-animevideov3-x2", "2", false
		}
	}
	if preset == "live_ai" {
		return "realesrgan-x4plus", "4", true
	}
	return "realesr-animevideov3-x2", "2", false
}

func runVulkanESRGANImageWithMethod(baseDir, inPNG, preset, upscaleMethod string, upscaleEnabled bool, dispW, dispH int) (*image.NRGBA, bool) {
	exe, modelsDir := vulkanExecutable(baseDir)
	if exe == "" {
		return nil, false
	}
	modelName, scale, useTile := resolveESRGANModelAndScale(preset, upscaleMethod, upscaleEnabled)
	tmpUp := strings.TrimSuffix(inPNG, ".png") + "_up.png"
	defer os.Remove(tmpUp)

	args := []string{"-i", inPNG, "-o", tmpUp, "-n", modelName, "-s", scale, "-m", modelsDir, "-f", "png"}
	if useTile {
		args = append(args, "-t", "512")
	}
	if err := runCmdArgs(exe, args...); err != nil {
		logMsg("Vulkan ESRGAN skipped: %v", err)
		return nil, false
	}
	rawUp, err := os.ReadFile(tmpUp)
	if err != nil {
		return nil, false
	}
	imUp, _, err := image.Decode(bytes.NewReader(rawUp))
	if err != nil {
		return nil, false
	}
	up := toNRGBA(imUp)
	if up.Bounds().Dx() == dispW && up.Bounds().Dy() == dispH {
		return up, true
	}
	return resizeNRGBALanczos3(up, dispW, dispH), true
}

func runVulkanESRGANImage(baseDir, inPNG, preset string, dispW, dispH int) (*image.NRGBA, bool) {
	return runVulkanESRGANImageWithMethod(baseDir, inPNG, preset, "", false, dispW, dispH)
}

func calcUpscaleDimsWithMax(w, h int, enabled bool, scale string, maxSide int) (int, int) {
	if !enabled || w <= 0 || h <= 0 {
		return w, h
	}
	clampEven := func(v, maxV int) int {
		e := (v + 1) &^ 1
		if e < 2 {
			return 2
		}
		if e > maxV {
			return maxV &^ 1
		}
		return e
	}
	normScale := NormalizeUpscaleScale(scale)
	if normScale == "4k" {
		if w >= 3840 || h >= 2160 {
			return w, h
		}
		if int64(w)*2160 >= int64(h)*3840 {
			outW := 3840
			outH := clampEven(int(math.Round(float64(h)*3840.0/float64(w))), 2160)
			return outW, outH
		}
		outH := 2160
		outW := clampEven(int(math.Round(float64(w)*2160.0/float64(h))), 3840)
		return outW, outH
	}
	var mult float64
	switch normScale {
	case "1.5x":
		mult = 1.5
	case "2x":
		mult = 2.0
	case "3x":
		mult = 3.0
	case "4x":
		mult = 4.0
	default:
		return w, h
	}
	if maxSide <= 0 {
		maxSide = 7680
	}
	if w >= maxSide || h >= maxSide {
		return w, h
	}
	rw := float64(w) * mult
	rh := float64(h) * mult
	if rw > float64(maxSide) || rh > float64(maxSide) {
		f := float64(maxSide) / math.Max(rw, rh)
		rw *= f
		rh *= f
	}
	maxEven := maxSide &^ 1
	outW := max(2, min(maxEven, int(math.Round(rw/2.0))*2))
	outH := max(2, min(maxEven, int(math.Round(rh/2.0))*2))
	return outW, outH
}

func calcUpscaleDims(w, h int, enabled bool, scale string) (int, int) {
	return calcUpscaleDimsWithMax(w, h, enabled, scale, 7680)
}

func calcUpscale4KDims(w, h int, upscale4K bool) (int, int) {
	return calcUpscaleDims(w, h, upscale4K, "4k")
}

func scaleLogoRegions(regs []LogoRegion, srcW, srcH, dstW, dstH int) []LogoRegion {
	if len(regs) == 0 || srcW <= 0 || srcH <= 0 || (srcW == dstW && srcH == dstH) {
		return append([]LogoRegion(nil), regs...)
	}
	sx := float64(dstW) / float64(srcW)
	sy := float64(dstH) / float64(srcH)
	out := make([]LogoRegion, len(regs))
	for i, r := range regs {
		cp := r
		cp.X = max(0, min(dstW-2, int(math.Round(float64(r.X)*sx))))
		cp.Y = max(0, min(dstH-2, int(math.Round(float64(r.Y)*sy))))
		cp.W = max(2, min(dstW-cp.X, int(math.Round(float64(r.W)*sx))))
		cp.H = max(2, min(dstH-cp.Y, int(math.Round(float64(r.H)*sy))))
		out[i] = cp
	}
	return out
}

func scaleImageRects(rects []image.Rectangle, srcW, srcH, dstW, dstH int) []image.Rectangle {
	if len(rects) == 0 || srcW <= 0 || srcH <= 0 || (srcW == dstW && srcH == dstH) {
		return append([]image.Rectangle(nil), rects...)
	}
	sx := float64(dstW) / float64(srcW)
	sy := float64(dstH) / float64(srcH)
	out := make([]image.Rectangle, 0, len(rects))
	for _, r := range rects {
		x0 := max(0, min(dstW-2, int(math.Round(float64(r.Min.X)*sx))))
		y0 := max(0, min(dstH-2, int(math.Round(float64(r.Min.Y)*sy))))
		x1 := max(x0+2, min(dstW, int(math.Round(float64(r.Max.X)*sx))))
		y1 := max(y0+2, min(dstH, int(math.Round(float64(r.Max.Y)*sy))))
		out = append(out, image.Rect(x0, y0, x1, y1))
	}
	return out
}

func scaleCropBox(cb *CropBox, srcW, srcH, dstW, dstH int) *CropBox {
	if cb == nil {
		return nil
	}
	cp := *cb
	if srcW <= 0 || srcH <= 0 || (srcW == dstW && srcH == dstH) {
		return &cp
	}
	sx := float64(dstW) / float64(srcW)
	sy := float64(dstH) / float64(srcH)
	x := max(0, min(dstW-2, int(math.Round(float64(cp.X)*sx)) &^ 1))
	y := max(0, min(dstH-2, int(math.Round(float64(cp.Y)*sy)) &^ 1))
	w := max(2, min(dstW-x, int(math.Round(float64(cp.W)*sx)) &^ 1))
	h := max(2, min(dstH-y, int(math.Round(float64(cp.H)*sy)) &^ 1))
	return &CropBox{X: x, Y: y, W: w, H: h}
}

func runVulkanESRGANWithMethod(baseDir, inPNG, outPNG, preset, upscaleMethod string, upscaleEnabled bool, dispW, dispH int) bool {
	resized, ok := runVulkanESRGANImageWithMethod(baseDir, inPNG, preset, upscaleMethod, upscaleEnabled, dispW, dispH)
	if !ok || resized == nil {
		return false
	}
	pngBytes, err := encodePNGFast(resized)
	if err != nil {
		return false
	}
	return os.WriteFile(outPNG, pngBytes, 0644) == nil
}

func runVulkanESRGAN(baseDir, inPNG, outPNG, preset string, dispW, dispH int) bool {
	return runVulkanESRGANWithMethod(baseDir, inPNG, outPNG, preset, "", false, dispW, dispH)
}

func ffmpegScaleFlagsForMethod(method string) string {
	switch NormalizeUpscaleMethod(method) {
	case "spline":
		return "spline+accurate_rnd+full_chroma_int"
	case "bicubic":
		return "bicubic+accurate_rnd+full_chroma_int"
	default:
		return "lanczos+accurate_rnd+full_chroma_int"
	}
}

func buildStillFilterChainWithMethod(preset, deintMode string, dispW, dispH int, forAI bool, upscaleMethod string) string {
	var parts []string
	switch deintMode {
	case "ivtc24":
		parts = append(parts, "fieldmatch=order=auto:combmatch=full")
	case "estdif60":
		parts = append(parts, "estdif=mode=field:parity=auto:deint=all")
	case "estdif":
		parts = append(parts, "estdif=mode=frame:parity=auto:deint=all")
	case "bwdif60":
		parts = append(parts, "bwdif=mode=send_field:parity=auto:deint=all")
	case "none":
		// none
	default:
		parts = append(parts, "bwdif=mode=send_frame:parity=auto:deint=all")
	}

	if forAI {
		parts = append(parts,
			"deblock=filter=weak:block=8",
			"atadenoise=0a=0.015:0b=0.03:1a=0.015:1b=0.03:2a=0.015:2b=0.03:s=5",
			fmt.Sprintf("scale=w=%d:h=%d:in_color_matrix=bt709:in_range=tv:out_range=pc:flags=lanczos+accurate_rnd+full_chroma_int", dispW, dispH),
		)
	} else {
		scaleFlags := ffmpegScaleFlagsForMethod(upscaleMethod)
		if preset == "pure" {
			parts = append(parts, fmt.Sprintf("scale=w=%d:h=%d:flags=%s:in_color_matrix=bt709:in_range=tv:out_range=pc", dispW, dispH, scaleFlags))
		} else if preset == "sharp_deblock" {
			parts = append(parts,
				"deblock=filter=strong:block=8:alpha=0.12:beta=0.07:gamma=0.06:delta=0.05",
				"atadenoise=0a=0.02:0b=0.04:1a=0.02:1b=0.04:2a=0.02:2b=0.04:s=5",
				fmt.Sprintf("scale=w=%d:h=%d:flags=%s:in_color_matrix=bt709:in_range=tv:out_range=pc", dispW, dispH, scaleFlags),
				"cas=strength=0.30",
			)
		} else {
			// fast_deblock or fallback
			parts = append(parts,
				"deblock=filter=strong:block=8:alpha=0.12:beta=0.07:gamma=0.06:delta=0.05",
				"atadenoise=0a=0.02:0b=0.04:1a=0.02:1b=0.04:2a=0.02:2b=0.04:s=5",
				fmt.Sprintf("scale=w=%d:h=%d:flags=%s:in_color_matrix=bt709:in_range=tv:out_range=pc", dispW, dispH, scaleFlags),
			)
		}
	}
	return strings.Join(parts, ",")
}

func buildStillFilterChain(preset, deintMode string, dispW, dispH int, forAI bool) string {
	return buildStillFilterChainWithMethod(preset, deintMode, dispW, dispH, forAI, "lanczos")
}

func buildStillPreScaleFilterChain(preset, deintMode string) string {
	var parts []string
	switch deintMode {
	case "ivtc24":
		parts = append(parts, "fieldmatch=order=auto:combmatch=full")
	case "estdif60":
		parts = append(parts, "estdif=mode=field:parity=auto:deint=all")
	case "estdif":
		parts = append(parts, "estdif=mode=frame:parity=auto:deint=all")
	case "bwdif60":
		parts = append(parts, "bwdif=mode=send_field:parity=auto:deint=all")
	case "none":
		// none
	default:
		parts = append(parts, "bwdif=mode=send_frame:parity=auto:deint=all")
	}
	if preset != "pure" {
		parts = append(parts,
			"deblock=filter=strong:block=8:alpha=0.12:beta=0.07:gamma=0.06:delta=0.05",
			"atadenoise=0a=0.02:0b=0.04:1a=0.02:1b=0.04:2a=0.02:2b=0.04:s=5",
		)
	}
	return strings.Join(parts, ",")
}

func canUseNativeYUVPipe(preset string, probe MediaProbe, dstW, dstH int) bool {
	return (preset == "pure" || preset == "fast_deblock") &&
		probe.SrcWidth > 0 && probe.SrcHeight > 0 &&
		probe.SrcWidth%2 == 0 && probe.SrcHeight%2 == 0 &&
		dstW > 0 && dstH > 0
}

var errYUVPipeMismatch = errors.New("yuv420p raw pipe size mismatch")

func runFFmpegRawPipeCaptureStderrInDir(dir, logLevel string, expectedBytes int, args ...string) ([]byte, string, error) {
	if logLevel == "" {
		logLevel = "warning"
	}
	full := append([]string{"-y", "-hide_banner", "-loglevel", logLevel}, args...)
	ctx, cancel := context.WithTimeout(context.Background(), defaultCmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpegExe(), full...)
	if dir != "" {
		cmd.Dir = dir
	}
	hideCmdWindow(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, "", err
	}
	buf := make([]byte, expectedBytes)
	_, readErr := io.ReadFull(stdout, buf)
	var extra [1]byte
	extraN := 0
	if readErr == nil {
		extraN, _ = stdout.Read(extra[:])
		if extraN > 0 {
			_, _ = io.Copy(io.Discard, stdout)
		}
	} else {
		_, _ = io.Copy(io.Discard, stdout)
	}
	waitErr := cmd.Wait()
	if waitErr != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, stderr.String(), fmt.Errorf("ffmpeg timed out after %v", defaultCmdTimeout)
		}
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 350 {
			msg = msg[:350]
		}
		return nil, stderr.String(), fmt.Errorf("ffmpeg failed (%w): %s", waitErr, msg)
	}
	if readErr != nil || extraN > 0 {
		return nil, stderr.String(), errYUVPipeMismatch
	}
	return buf, stderr.String(), nil
}

var reShowinfoPTS = regexp.MustCompile(`\bpts_time:\s*(-?[0-9]+(?:\.[0-9]+)?)`)

func parseShowinfoFramePTS(stderrText string, usedPreSS, relSS, targetT float64) float64 {
	var parsed []float64
	for _, m := range reShowinfoPTS.FindAllStringSubmatch(stderrText, -1) {
		if len(m) >= 2 {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil {
				parsed = append(parsed, v)
			}
		}
	}
	if len(parsed) == 0 {
		return targetT
	}
	chosen := parsed[len(parsed)-1]
	for _, v := range parsed {
		if v >= relSS-0.005 {
			chosen = v
			break
		}
	}
	if chosen < 0 || chosen > (targetT-usedPreSS)+4.0 {
		return targetT
	}
	return usedPreSS + chosen
}

func runFFmpegCaptureStderrInDir(dir, logLevel string, args ...string) (string, error) {
	if logLevel == "" {
		logLevel = "warning"
	}
	full := append([]string{"-y", "-hide_banner", "-loglevel", logLevel}, args...)
	ctx, cancel := context.WithTimeout(context.Background(), defaultCmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpegExe(), full...)
	if dir != "" {
		cmd.Dir = dir
	}
	hideCmdWindow(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return stderr.String(), fmt.Errorf("ffmpeg timed out after %v", defaultCmdTimeout)
		}
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 350 {
			msg = msg[:350]
		}
		return stderr.String(), fmt.Errorf("ffmpeg failed (%w): %s", err, msg)
	}
	return stderr.String(), nil
}

func runFFmpegCaptureStderr(args ...string) (string, error) {
	return runFFmpegCaptureStderrInDir("", "info", args...)
}

func ffmpegStderrHasVideoConcealment(stderrText string) bool {
	if stderrText == "" {
		return false
	}
	for _, line := range strings.Split(stderrText, "\n") {
		low := strings.ToLower(line)
		if strings.Contains(low, "concealing ") ||
			strings.Contains(low, "ac-tex damaged") ||
			strings.Contains(low, "invalid mb type") ||
			strings.Contains(low, "end mismatch") ||
			strings.Contains(low, "slice below image") ||
			strings.Contains(low, "warning mvs not available") ||
			strings.Contains(low, "corrupt decoded frame") ||
			strings.Contains(low, "error while decoding mb") {
			return true
		}
	}
	return false
}

func buildCleanRetryOffsets(targetT, dur float64) []float64 {
	maxT := math.Max(0, dur-0.05)
	raw := []float64{targetT - 0.12, targetT - 0.28, targetT + 0.12}
	var out []float64
	for _, cand := range raw {
		if cand < 0 {
			cand = 0
		}
		if dur > 0.05 && cand > maxT {
			cand = maxT
		}
		if math.Abs(cand-targetT) < 0.005 {
			continue
		}
		dup := false
		for _, prev := range out {
			if math.Abs(cand-prev) < 0.005 {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, cand)
		}
	}
	return out
}

// isCorruptConcealedFrame detects broadcast MPEG-2/H.264 vertical error-concealment streaking
// (sharp upper rows abruptly transitioning into vertically flat, horizontally textured smearing).
func isCorruptConcealedFrame(img image.Image) bool {
	if img == nil {
		return false
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 64 || h < 64 {
		return false
	}
	xMin := b.Min.X + (w*5)/100
	xMax := b.Min.X + (w*95)/100 - 1
	if xMax <= xMin {
		return false
	}
	nCols := min(120, max(16, (w*9)/10))
	var xsBuf [120]int
	xs := xsBuf[:nCols]
	for c := 0; c < nCols; c++ {
		xs[c] = xMin + (c*(xMax-xMin))/(nCols-1)
	}

	nrgba, isNRGBA := img.(*image.NRGBA)
	rgba, isRGBA := img.(*image.RGBA)
	sampleRow := func(y int, dst []int) {
		ay := b.Min.Y + y
		switch {
		case isNRGBA:
			rowOff := (ay - nrgba.Rect.Min.Y) * nrgba.Stride
			pix := nrgba.Pix
			for c, ax := range xs {
				off := rowOff + (ax-nrgba.Rect.Min.X)*4
				dst[c*3] = int(pix[off])
				dst[c*3+1] = int(pix[off+1])
				dst[c*3+2] = int(pix[off+2])
			}
		case isRGBA:
			rowOff := (ay - rgba.Rect.Min.Y) * rgba.Stride
			pix := rgba.Pix
			for c, ax := range xs {
				off := rowOff + (ax-rgba.Rect.Min.X)*4
				dst[c*3] = int(pix[off])
				dst[c*3+1] = int(pix[off+1])
				dst[c*3+2] = int(pix[off+2])
			}
		default:
			for c, ax := range xs {
				r, g, bl, _ := img.At(ax, ay).RGBA()
				dst[c*3] = int(r >> 8)
				dst[c*3+1] = int(g >> 8)
				dst[c*3+2] = int(bl >> 8)
			}
		}
	}

	var prevBuf, curBuf [120 * 3]int
	prev := prevBuf[:nCols*3]
	cur := curBuf[:nCols*3]
	rowDiff := make([]float64, h-1)
	invDen := 1.0 / float64(nCols*3)
	sampleRow(0, prev)
	for y := 1; y < h; y++ {
		sampleRow(y, cur)
		sum := 0
		for i := range cur {
			d := cur[i] - prev[i]
			if d < 0 {
				d = -d
			}
			sum += d
		}
		rowDiff[y-1] = float64(sum) * invDen
		prev, cur = cur, prev
	}

	yLimit := (h * 8) / 100
	y := h - 3
	for y > yLimit && rowDiff[y] < 1.1 {
		y--
	}
	tailStart := y + 1
	tailLen := (h - 2) - tailStart
	if float64(tailLen)/float64(h) < 0.25 || tailLen <= 6 {
		return false
	}

	var tailSum float64
	tailCnt := 0
	for i := tailStart + 2; i < h-2; i++ {
		tailSum += rowDiff[i]
		tailCnt++
	}
	if tailCnt == 0 {
		return false
	}
	tailDiff := tailSum / float64(tailCnt)
	if tailDiff >= 0.75 {
		return false
	}

	topFrom := max(2, tailStart-max(48, h/12))
	var topSum float64
	topCnt := 0
	for i := topFrom; i < tailStart; i++ {
		topSum += rowDiff[i]
		topCnt++
	}
	if topCnt == 0 {
		return false
	}
	topDiff := topSum / float64(topCnt)
	if topDiff < 1.5 || topDiff < tailDiff*3.5 {
		return false
	}

	midY := tailStart + tailLen/2
	sampleRow(midY, cur)
	var mean float64
	for _, v := range cur {
		mean += float64(v)
	}
	mean *= invDen
	var varSum float64
	for _, v := range cur {
		d := float64(v) - mean
		varSum += d * d
	}
	horizStd := math.Sqrt(varSum * invDen)
	if horizStd < 14.0 {
		return false
	}

	topProbeY := tailStart + max(4, tailLen/10)
	botProbeY := h - 6
	sampleRow(topProbeY, prev)
	sampleRow(botProbeY, cur)
	driftSum := 0
	for i := range cur {
		d := prev[i] - cur[i]
		if d < 0 {
			d = -d
		}
		driftSum += d
	}
	vertDrift := float64(driftSum) * invDen
	return vertDrift < 12.0
}

type frameExtractAttempt struct {
	analyzeUs       string
	probeSz         string
	preSS           float64
	relSS           float64
	discardCorrupt  bool
	strictErrDetect bool
}

func extractFrameToPNGCoreInDirTracked(workDir string, probe MediaProbe, targetT, preMargin float64, filterChain, outPNG string, withPTS, allowConcealRetry bool) (float64, bool, error) {
	vSpec := ffmpegStreamSpec(probe, "video")
	fastPreMargin := math.Min(preMargin, 0.5)
	fastPreSS := math.Max(0, targetT-fastPreMargin)
	fastRelSS := math.Max(0, targetT-fastPreSS)
	preSS := math.Max(0, targetT-preMargin)
	relSS := math.Max(0, targetT-preSS)
	fallbackSS := math.Max(0, preSS-1.5)
	if fallbackSS == preSS && targetT > 0 {
		fallbackSS = 0
	}
	vf := filterChain + ",format=rgb24"
	if withPTS {
		vf = filterChain + ",showinfo,format=rgb24"
	}
	logLevel := "warning"
	if withPTS {
		logLevel = "info"
	}

	attempts := []frameExtractAttempt{
		{analyzeUs: "500000", probeSz: "1000000", preSS: fastPreSS, relSS: fastRelSS, discardCorrupt: true, strictErrDetect: true},
		{analyzeUs: "2000000", probeSz: "3000000", preSS: preSS, relSS: relSS, discardCorrupt: true, strictErrDetect: true},
		{analyzeUs: "8000000", probeSz: "10000000", preSS: preSS, relSS: relSS, discardCorrupt: true, strictErrDetect: false},
		{analyzeUs: "8000000", probeSz: "10000000", preSS: fallbackSS, relSS: -1, discardCorrupt: false, strictErrDetect: false},
	}
	if fallbackSS > 0 {
		fallbackSS2 := math.Max(0, preSS-4.5)
		if fallbackSS2 == fallbackSS {
			fallbackSS2 = 0
		}
		attempts = append(attempts, frameExtractAttempt{
			analyzeUs: "8000000", probeSz: "10000000", preSS: fallbackSS2, relSS: -1, discardCorrupt: false, strictErrDetect: false,
		})
	}

	var lastFallbackErr error
	var concealedBackup []byte
	backupT := targetT
	for idx, att := range attempts {
		var args []string
		if att.discardCorrupt {
			args = append(args, "-fflags", "+discardcorrupt")
		}
		if att.strictErrDetect {
			args = append(args, "-err_detect", "+crccheck+bitstream+buffer+explode")
		}
		args = append(args,
			"-analyzeduration", att.analyzeUs, "-probesize", att.probeSz,
			"-ss", fmt.Sprintf("%.3f", att.preSS), "-i", probe.Path,
		)
		relOffset := 0.0
		if att.relSS >= 0 {
			args = append(args, "-ss", fmt.Sprintf("%.3f", att.relSS))
			relOffset = att.relSS
		}
		args = append(args, "-map", vSpec, "-vf", vf, "-frames:v", "1", "-an", "-sn", "-c:v", "png", "-compression_level", "1", outPNG)

		stderrText, err := runFFmpegCaptureStderrInDir(workDir, logLevel, args...)
		if idx >= 3 && err != nil {
			lastFallbackErr = err
		}
		if err == nil {
			if st, sErr := os.Stat(outPNG); sErr == nil && st.Size() > 0 {
				gotT := targetT
				if withPTS {
					gotT = parseShowinfoFramePTS(stderrText, att.preSS, relOffset, targetT)
				}
				if !ffmpegStderrHasVideoConcealment(stderrText) {
					return gotT, false, nil
				}
				if !allowConcealRetry {
					return gotT, true, nil
				}
				if len(concealedBackup) == 0 {
					if bk, rErr := os.ReadFile(outPNG); rErr == nil {
						concealedBackup = bk
						backupT = gotT
					}
				}
				_ = os.Remove(outPNG)
				logMsg("[extract-guard] Video decoder concealment detected at t=%.3fs; retrying cleaner offset", targetT)
				retryMargin := math.Max(preMargin, 1.25)
				for _, rt := range buildCleanRetryOffsets(targetT, probe.Duration) {
					rT, rConcealed, rErr := extractFrameToPNGCoreInDirTracked(workDir, probe, rt, retryMargin, filterChain, outPNG, withPTS, false)
					if rErr == nil && !rConcealed {
						if rst, rsErr := os.Stat(outPNG); rsErr == nil && rst.Size() > 0 {
							return rT, false, nil
						}
					}
					_ = os.Remove(outPNG)
				}
				if len(concealedBackup) > 0 && os.WriteFile(outPNG, concealedBackup, 0644) == nil {
					return backupT, true, nil
				}
			}
		}
	}
	if len(concealedBackup) > 0 && os.WriteFile(outPNG, concealedBackup, 0644) == nil {
		return backupT, true, nil
	}
	if lastFallbackErr != nil {
		return targetT, false, lastFallbackErr
	}
	return targetT, false, fmt.Errorf("ffmpeg produced no frame for %s at %.3fs", filepath.Base(probe.Path), targetT)
}

func extractFrameToPNGCoreInDir(workDir string, probe MediaProbe, targetT, preMargin float64, filterChain, outPNG string, withPTS bool) (float64, error) {
	gotT, _, err := extractFrameToPNGCoreInDirTracked(workDir, probe, targetT, preMargin, filterChain, outPNG, withPTS, true)
	return gotT, err
}

func extractFrameToNRGBAYUVPipeInDirTracked(
	workDir string,
	probe MediaProbe,
	targetT, preMargin float64,
	preFilterChain string,
	srcW, srcH, dstW, dstH int,
	upscaleMethod string,
	withPTS, allowConcealRetry bool,
) (*image.NRGBA, float64, bool, error) {
	return extractFrameToNRGBAYUVPipeInDirTrackedInto(workDir, probe, targetT, preMargin, preFilterChain, srcW, srcH, dstW, dstH, upscaleMethod, withPTS, allowConcealRetry, nil)
}

func extractFrameToNRGBAYUVPipeInDirTrackedInto(
	workDir string,
	probe MediaProbe,
	targetT, preMargin float64,
	preFilterChain string,
	srcW, srcH, dstW, dstH int,
	upscaleMethod string,
	withPTS, allowConcealRetry bool,
	dst *image.NRGBA,
) (*image.NRGBA, float64, bool, error) {
	if srcW <= 0 || srcH <= 0 || srcW%2 != 0 || srcH%2 != 0 || dstW <= 0 || dstH <= 0 {
		return nil, targetT, false, errYUVPipeMismatch
	}
	vSpec := ffmpegStreamSpec(probe, "video")
	expectedBytes := srcW * srcH * 3 / 2
	fastPreMargin := math.Min(preMargin, 0.25)
	fastPreSS := math.Max(0, targetT-fastPreMargin)
	fastRelSS := math.Max(0, targetT-fastPreSS)
	medPreMargin := math.Min(preMargin, 0.5)
	medPreSS := math.Max(0, targetT-medPreMargin)
	medRelSS := math.Max(0, targetT-medPreSS)
	preSS := math.Max(0, targetT-preMargin)
	relSS := math.Max(0, targetT-preSS)
	fallbackSS := math.Max(0, preSS-1.5)
	if fallbackSS == preSS && targetT > 0 {
		fallbackSS = 0
	}

	vf := preFilterChain
	if withPTS {
		if vf != "" {
			vf += ",showinfo"
		} else {
			vf = "showinfo"
		}
	}
	logLevel := "warning"
	if withPTS {
		logLevel = "info"
	}
	extLow := strings.ToLower(filepath.Ext(probe.Path))
	isTS := extLow == ".ts" || extLow == ".m2ts"

	attempts := []frameExtractAttempt{
		{analyzeUs: "50000", probeSz: "131072", preSS: fastPreSS, relSS: fastRelSS, discardCorrupt: true, strictErrDetect: true},
		{analyzeUs: "250000", probeSz: "524288", preSS: medPreSS, relSS: medRelSS, discardCorrupt: true, strictErrDetect: true},
		{analyzeUs: "2000000", probeSz: "3000000", preSS: preSS, relSS: relSS, discardCorrupt: true, strictErrDetect: true},
		{analyzeUs: "8000000", probeSz: "10000000", preSS: preSS, relSS: relSS, discardCorrupt: true, strictErrDetect: false},
		{analyzeUs: "8000000", probeSz: "10000000", preSS: fallbackSS, relSS: -1, discardCorrupt: false, strictErrDetect: false},
	}
	if fallbackSS > 0 {
		fallbackSS2 := math.Max(0, preSS-4.5)
		if fallbackSS2 == fallbackSS {
			fallbackSS2 = 0
		}
		attempts = append(attempts, frameExtractAttempt{
			analyzeUs: "8000000", probeSz: "10000000", preSS: fallbackSS2, relSS: -1, discardCorrupt: false, strictErrDetect: false,
		})
	}

	var lastErr error
	var backupImg *image.NRGBA
	backupT := targetT
	for _, att := range attempts {
		args := []string{"-nostdin"}
		if att.discardCorrupt {
			args = append(args, "-fflags", "+discardcorrupt+fastseek")
		}
		if att.strictErrDetect {
			args = append(args, "-err_detect", "+crccheck+bitstream+buffer+explode")
		}
		if isTS {
			args = append(args, "-f", "mpegts")
		}
		args = append(args,
			"-analyzeduration", att.analyzeUs, "-probesize", att.probeSz,
			"-ss", fmt.Sprintf("%.3f", att.preSS), "-i", probe.Path,
		)
		relOffset := 0.0
		if att.relSS >= 0 {
			args = append(args, "-ss", fmt.Sprintf("%.3f", att.relSS))
			relOffset = att.relSS
		}
		args = append(args, "-map", vSpec)
		if vf != "" {
			args = append(args, "-vf", vf)
		}
		args = append(args, "-frames:v", "1", "-an", "-sn", "-dn", "-f", "rawvideo", "-pix_fmt", "yuv420p", "-")

		yuv, stderrText, err := runFFmpegRawPipeCaptureStderrInDir(workDir, logLevel, expectedBytes, args...)
		if err != nil {
			lastErr = err
			if errors.Is(err, errYUVPipeMismatch) {
				return nil, targetT, false, err
			}
			continue
		}
		img, scErr := convertYUV420pBT709ToNRGBAScaledInto(yuv, srcW, srcH, dstW, dstH, upscaleMethod, dst)
		if scErr != nil {
			return nil, targetT, false, scErr
		}
		gotT := targetT
		if withPTS {
			gotT = parseShowinfoFramePTS(stderrText, att.preSS, relOffset, targetT)
		}
		if !ffmpegStderrHasVideoConcealment(stderrText) {
			return img, gotT, false, nil
		}
		if !allowConcealRetry {
			return img, gotT, true, nil
		}
		if backupImg == nil {
			backupImg = img
			backupT = gotT
		}
		logMsg("[extract-guard] Video decoder concealment detected at t=%.3fs; retrying cleaner offset", targetT)
		retryMargin := math.Max(preMargin, 1.25)
		for _, rt := range buildCleanRetryOffsets(targetT, probe.Duration) {
			rImg, rT, rConcealed, rErr := extractFrameToNRGBAYUVPipeInDirTracked(workDir, probe, rt, retryMargin, preFilterChain, srcW, srcH, dstW, dstH, upscaleMethod, withPTS, false)
			if rErr == nil && rImg != nil && !rConcealed {
				return rImg, rT, false, nil
			}
		}
		if backupImg != nil {
			return backupImg, backupT, true, nil
		}
	}
	if backupImg != nil {
		return backupImg, backupT, true, nil
	}
	if lastErr != nil {
		return nil, targetT, false, lastErr
	}
	return nil, targetT, false, fmt.Errorf("ffmpeg yuv pipe produced no frame for %s at %.3fs", filepath.Base(probe.Path), targetT)
}

func retryCleanStillFrameYUVPipe(
	workDir string,
	probe MediaProbe,
	targetT float64,
	preFilterChain string,
	srcW, srcH, dstW, dstH int,
	upscaleMethod string,
	withPTS bool,
) (*image.NRGBA, float64, bool) {
	for _, rt := range buildCleanRetryOffsets(targetT, probe.Duration) {
		cand, rT, _, rErr := extractFrameToNRGBAYUVPipeInDirTracked(workDir, probe, rt, 1.25, preFilterChain, srcW, srcH, dstW, dstH, upscaleMethod, withPTS, false)
		if rErr != nil || cand == nil {
			continue
		}
		if !isCorruptConcealedFrame(cand) {
			return cand, rT, true
		}
	}
	return nil, targetT, false
}

func canUsePureGoMPEG2(preset, deintMode string, probe MediaProbe, dstW, dstH int) bool {
	return probe.Codec == "mpeg2video" &&
		probe.VideoPID > 0 &&
		probe.StartTime >= 0 &&
		preset == "pure" &&
		(deintMode == "bwdif" || deintMode == "bwdif30" || deintMode == "bwdif60" || deintMode == "none") &&
		canUseNativeYUVPipe(preset, probe, dstW, dstH)
}

func releaseMPEG2FrameSet(prev, curr, next *mpeg2YUVFrame) {
	if curr != nil {
		putMPEG2Frame(curr)
	}
	if prev != nil && prev != curr {
		putMPEG2Frame(prev)
	}
	if next != nil && next != curr && next != prev {
		putMPEG2Frame(next)
	}
}

func decodeStillFramePureGoMPEG2Into(
	tsBytes []byte,
	probe MediaProbe,
	targetT float64,
	deintMode string,
	dstW, dstH int,
	scaleMethod string,
	dstBuf *image.NRGBA,
) (*image.NRGBA, float64, error) {
	firstVidPTS := int64(math.Round(probe.StartTime * 90000.0))
	vidOffset := 0.0
	if probe.FormatStartTime > 0.001 && probe.StartTime > probe.FormatStartTime && probe.StartTime-probe.FormatStartTime < 30.0 {
		vidOffset = probe.StartTime - probe.FormatStartTime
	}
	vidTargetT := math.Max(0, targetT-vidOffset)
	needNeighbors := deintMode != "none"
	prev, curr, next, gotT, err := decodeMPEG2FrameSetFromTS(tsBytes, probe.VideoPID, firstVidPTS, vidTargetT, needNeighbors)
	if err != nil {
		return nil, targetT, err
	}
	if curr.dispW != probe.SrcWidth || curr.dispH != probe.SrcHeight {
		releaseMPEG2FrameSet(prev, curr, next)
		return nil, targetT, errMPEG2Unsupported
	}
	yuvPtr, yuv := getPooledYUV420p(curr.dispW, curr.dispH)
	if needNeighbors {
		bwdifDeinterlaceYUV420pInto(yuv, prev, curr, next)
	} else {
		packMPEG2FrameToYUV420pInto(yuv, curr)
	}
	releaseMPEG2FrameSet(prev, curr, next)
	img, scErr := convertYUV420pBT709ToNRGBAScaledInto(yuv, probe.SrcWidth, probe.SrcHeight, dstW, dstH, scaleMethod, dstBuf)
	putPooledYUV420p(yuvPtr)
	if scErr != nil {
		return nil, targetT, scErr
	}
	return img, gotT + vidOffset, nil
}

func retryCleanStillFramePureGoMPEG2(
	tsBytes []byte,
	probe MediaProbe,
	targetT float64,
	deintMode string,
	dstW, dstH int,
	scaleMethod string,
) (*image.NRGBA, float64, bool) {
	for _, rt := range buildCleanRetryOffsets(targetT, probe.Duration) {
		cand, rT, rErr := decodeStillFramePureGoMPEG2Into(tsBytes, probe, rt, deintMode, dstW, dstH, scaleMethod, nil)
		if rErr != nil || cand == nil {
			continue
		}
		if !isCorruptConcealedFrame(cand) {
			return cand, rT, true
		}
	}
	return nil, targetT, false
}

func retryCleanStillFrame(workDir string, probe MediaProbe, targetT float64, filterChain string, withPTS bool) (*image.NRGBA, []byte, float64, bool) {
	retryPNG := filepath.Join(workDir, "retry_clean.png")
	defer os.Remove(retryPNG)
	for _, rt := range buildCleanRetryOffsets(targetT, probe.Duration) {
		rT, _, rErr := extractFrameToPNGCoreInDirTracked(workDir, probe, rt, 1.25, filterChain, retryPNG, withPTS, false)
		if rErr != nil {
			continue
		}
		rb, rdErr := os.ReadFile(retryPNG)
		if rdErr != nil || len(rb) == 0 {
			continue
		}
		im, _, dErr := image.Decode(bytes.NewReader(rb))
		if dErr != nil {
			continue
		}
		cand := toNRGBA(im)
		if !isCorruptConcealedFrame(cand) {
			return cand, rb, rT, true
		}
	}
	return nil, nil, targetT, false
}

func extractFrameToPNGCore(probe MediaProbe, targetT, preMargin float64, filterChain, outPNG string, withPTS bool) (float64, error) {
	return extractFrameToPNGCoreInDir("", probe, targetT, preMargin, filterChain, outPNG, withPTS)
}

func extractFrameToPNGWithPTS(probe MediaProbe, targetT, preMargin float64, filterChain, outPNG string) (float64, error) {
	return extractFrameToPNGCore(probe, targetT, preMargin, filterChain, outPNG, true)
}

func extractFrameToPNG(probe MediaProbe, targetT, preMargin float64, filterChain, outPNG string) error {
	_, err := extractFrameToPNGCore(probe, targetT, preMargin, filterChain, outPNG, false)
	return err
}

func buildSceneFilenameTag(cfg StudioConfig, folderStructure, event, channel, sceneTok string, useSceneFn bool) string {
	if !useSceneFn {
		return ""
	}
	fs := ResolveEffectiveStructure(&cfg, folderStructure, nil)
	pTmp, eTmp := ParseProgramAndEpisode(event, channel)
	var bits []string
	if fs != "flat" {
		if pTmp != "" {
			bits = append(bits, pTmp)
		}
		if eTmp != "" {
			bits = append(bits, eTmp)
		}
	}
	if sceneTok != "" {
		bits = append(bits, sceneTok)
	}
	return strings.Join(bits, "_")
}

func formatStillExtAndArgs(fmtName string) (string, []string) {
	switch fmtName {
	case "webp_lossless":
		return "webp", []string{"-c:v", "libwebp", "-lossless", "1", "-compression_level", "4"}
	case "webp_q95":
		return "webp", []string{"-c:v", "libwebp", "-quality", "95", "-compression_level", "4"}
	case "jpg_q98":
		return "jpg", []string{"-c:v", "mjpeg", "-pix_fmt", "yuvj420p", "-strict", "unofficial", "-q:v", "1", "-huffman", "optimal"}
	default:
		return "png", []string{"-c:v", "png", "-compression_level", "1"}
	}
}

func grayFingerprintFromImage(img image.Image) []float32 {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	fp := make([]float32, 64*36)
	if w <= 0 || h <= 0 {
		return fp
	}
	switch src := img.(type) {
	case *image.NRGBA:
		for y := 0; y < 36; y++ {
			sy := b.Min.Y + (y*h)/36
			row := y * 64
			for x := 0; x < 64; x++ {
				sx := b.Min.X + (x*w)/64
				off := src.PixOffset(sx, sy)
				fp[row+x] = float32(0.2126*float64(src.Pix[off]) + 0.7152*float64(src.Pix[off+1]) + 0.0722*float64(src.Pix[off+2]))
			}
		}
		return fp
	case *image.RGBA:
		for y := 0; y < 36; y++ {
			sy := b.Min.Y + (y*h)/36
			row := y * 64
			for x := 0; x < 64; x++ {
				sx := b.Min.X + (x*w)/64
				off := src.PixOffset(sx, sy)
				fp[row+x] = float32(0.2126*float64(src.Pix[off]) + 0.7152*float64(src.Pix[off+1]) + 0.0722*float64(src.Pix[off+2]))
			}
		}
		return fp
	}
	for y := 0; y < 36; y++ {
		sy := b.Min.Y + (y*h)/36
		for x := 0; x < 64; x++ {
			sx := b.Min.X + (x*w)/64
			r32, g32, b32, _ := img.At(sx, sy).RGBA()
			lum := (0.2126*float64(r32>>8) + 0.7152*float64(g32>>8) + 0.0722*float64(b32>>8))
			fp[y*64+x] = float32(lum)
		}
	}
	return fp
}

var (
	autoFpMu   sync.Mutex
	lastAutoFp = make(map[string][]float32)
)

func ClearAutoFingerprints() {
	autoFpMu.Lock()
	lastAutoFp = make(map[string][]float32)
	autoFpMu.Unlock()
}

func CaptureFromTSBytes(
	baseDir string,
	tsBytes []byte,
	cfg StudioConfig,
	channel, event string,
	videoPID int,
	preset, deintMode, fmtName string,
	crop map[string]any,
	copyClipboard, isAuto bool,
	autoMode, outDirOverride string,
	organizePtr *bool,
	folderStructure string,
) (map[string]any, error) {
	return CaptureFromTSBytesWithOptions(
		baseDir, tsBytes, cfg, channel, event, 0, videoPID, 0,
		preset, deintMode, fmtName, crop,
		false, cfg.SuppressLogos, copyClipboard, isAuto,
		autoMode, outDirOverride, organizePtr, folderStructure, nil,
	)
}

func CaptureFromTSBytesWithOptions(
	baseDir string,
	tsBytes []byte,
	cfg StudioConfig,
	channel, event string,
	serviceID, videoPID, subtitlePID int,
	preset, deintMode, fmtName string,
	crop map[string]any,
	burnSubtitles, suppressLogos, copyClipboard, isAuto bool,
	autoMode, outDirOverride string,
	organizePtr *bool,
	folderStructure string,
	nicoComments []NicoComment,
) (map[string]any, error) {
	return captureFromTSBytesInternal(
		baseDir, tsBytes, cfg, channel, event, serviceID, videoPID, subtitlePID,
		preset, deintMode, fmtName, crop, burnSubtitles, suppressLogos, copyClipboard, isAuto,
		autoMode, outDirOverride, organizePtr, folderStructure, nicoComments, false, nil, "single",
	)
}

func planInstantCaptureVariants(mode string, hasSub, hasNico bool) []string {
	switch NormalizeInstantCaptureMode(mode) {
	case "with_sub":
		if hasSub {
			return []string{"clean", "sub"}
		}
		return []string{"clean"}
	case "with_sub_nico":
		if hasSub && hasNico {
			return []string{"clean", "sub", "sub_nico"}
		}
		if hasSub {
			return []string{"clean", "sub"}
		}
		if hasNico {
			return []string{"clean", "nico"}
		}
		return []string{"clean"}
	default:
		return []string{"clean"}
	}
}

func hasActiveNicoCommentAt(comments []NicoComment, tSec float64) bool {
	for _, c := range comments {
		if strings.TrimSpace(c.Text) == "" {
			continue
		}
		dur := 4.2
		if c.Pos == "ue" || c.Pos == "shita" {
			dur = 3.0
		}
		if c.TimeSec <= tSec+0.01 && c.TimeSec+dur > tSec {
			return true
		}
	}
	return false
}

func buildVariantStillPath(basePath, suffix string) string {
	ext := filepath.Ext(basePath)
	stem := strings.TrimSuffix(basePath, ext)
	cand := stem + suffix + ext
	if _, err := os.Stat(cand); os.IsNotExist(err) {
		return cand
	}
	for i := 1; i < 1000; i++ {
		alt := fmt.Sprintf("%s%s_%d%s", stem, suffix, i, ext)
		if _, err := os.Stat(alt); os.IsNotExist(err) {
			return alt
		}
	}
	return fmt.Sprintf("%s%s_%d%s", stem, suffix, time.Now().UnixNano(), ext)
}

func pngDimensions(raw []byte) (int, int, bool) {
	if len(raw) < 24 || string(raw[1:4]) != "PNG" || string(raw[12:16]) != "IHDR" {
		return 0, 0, false
	}
	w := int(binary.BigEndian.Uint32(raw[16:20]))
	h := int(binary.BigEndian.Uint32(raw[20:24]))
	if w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}

func customTemplateUsesScene(cfg *StudioConfig, folderStructure string, organizePtr *bool) bool {
	fs := ResolveEffectiveStructure(cfg, folderStructure, organizePtr)
	if fs != "custom" || cfg == nil {
		return false
	}
	return strings.Contains(cfg.CustomSubdirTemplate+cfg.CustomFilenameTemplate, "{scene}")
}

var extractARIBSubtitlesASSFn = ExtractARIBSubtitlesASS

func captureFromTSBytesInternal(
	baseDir string,
	tsBytes []byte,
	cfg StudioConfig,
	channel, event string,
	serviceID, videoPID, subtitlePID int,
	preset, deintMode, fmtName string,
	crop map[string]any,
	burnSubtitles, suppressLogos, copyClipboard, isAuto bool,
	autoMode, outDirOverride string,
	organizePtr *bool,
	folderStructure string,
	nicoComments []NicoComment,
	deferMeta bool,
	liveNicoCaptureAt *time.Time,
	extraVariantsMode string,
) (map[string]any, error) {
	multiMode := NormalizeInstantCaptureMode(extraVariantsMode)
	if burnSubtitles || len(nicoComments) > 0 {
		multiMode = "single"
	}
	wantExtraSub := multiMode == "with_sub" || multiMode == "with_sub_nico"
	t0 := time.Now()
	if preset == "" {
		preset = "anime_ai"
	}
	if deintMode == "" {
		deintMode = "bwdif"
	}
	if fmtName == "" {
		fmtName = "png"
	}

	var tmpTS string
	keepTmpTS := false
	defer func() {
		if tmpTS != "" && !keepTmpTS {
			_ = os.Remove(tmpTS)
		}
	}()
	var probe MediaProbe
	ensureTmpTS := func() (string, error) {
		if tmpTS != "" {
			return tmpTS, nil
		}
		_ = os.MkdirAll(cfg.TempDir, 0755)
		tf, cErr := os.CreateTemp(cfg.TempDir, "tvtlive_*.ts")
		if cErr != nil {
			return "", cErr
		}
		name := tf.Name()
		_, wErr := tf.Write(tsBytes)
		_ = tf.Close()
		if wErr != nil {
			_ = os.Remove(name)
			return "", wErr
		}
		tmpTS = name
		probe.Path = name
		return tmpTS, nil
	}

	var fastOK bool
	var err error
	if probe, fastOK = ProbeTSBytesFast(tsBytes, "", serviceID, videoPID, subtitlePID); !fastOK {
		tsPath, tsErr := ensureTmpTS()
		if tsErr != nil {
			return nil, tsErr
		}
		if burnSubtitles || wantExtraSub {
			probe, err = ProbeMedia(tsPath, serviceID, videoPID)
		} else {
			probe, err = ProbeMediaFast(tsPath, serviceID, videoPID)
		}
		if err != nil {
			return nil, err
		}
	}
	dispW, dispH := probe.DisplayWidth, probe.DisplayHeight
	delaySec := float64(cfg.CaptureDelayMs) / 1000.0
	if delaySec < 0.05 {
		delaySec = 0.05
	}
	targetT := math.Max(0, probe.Duration-delaySec)
	needAutoFP := isAuto && (cfg.AutoCaptureSkipBlack || cfg.AutoCaptureSkipDuplicate || autoMode == "scene")

	if subtitlePID > 0 && (!probe.HasSubtitles || probe.SubtitlePID == 0) {
		probe.HasSubtitles = true
		probe.SubtitlePID = subtitlePID
		probe.SubtitleStreamIndex = nil
	}
	sSpec := ""
	if probe.HasSubtitles || probe.SubtitleStreamIndex != nil || probe.SubtitlePID > 0 {
		sSpec = ffmpegStreamSpec(probe, "subtitle")
	}
	if multiMode == "single" && len(nicoComments) == 0 && liveNicoCaptureAt != nil {
		nicoComments = loadLiveLocalNicoCommentsAt(baseDir, cfg, channel, event, *liveNicoCaptureAt, probe.Duration)
	}
	hasNico := len(nicoComments) > 0
	upscaleEnabled := cfg.Upscale4K || (isAuto && cfg.AutoCaptureUpscale)
	upscaleScale := NormalizeUpscaleScale(cfg.UpscaleScale)
	upscaleMethod := NormalizeUpscaleMethod(cfg.UpscaleMethod)
	cpuScaleMethod := "lanczos"
	if upscaleEnabled {
		cpuScaleMethod = upscaleMethod
	}
	wantAI := preset == "anime_ai" || preset == "live_ai" || (upscaleEnabled && IsRealESRGANUpscaleMethod(upscaleMethod))
	useAI := wantAI && !burnSubtitles && !hasNico
	if useAI {
		if exe, _ := vulkanExecutable(baseDir); exe == "" {
			useAI = false
		}
	}
	asyncEnhance := deferMeta && useAI && !copyClipboard
	cropBox := NormalizeCrop(crop, dispW, dispH)
	targetW, targetH := calcUpscaleDims(dispW, dispH, upscaleEnabled, upscaleScale)
	scaledCrop := scaleCropBox(cropBox, dispW, dispH, targetW, targetH)
	ext, encArgs := formatStillExtAndArgs(fmtName)

	var tmpWorkDir string
	defer func() {
		if tmpWorkDir != "" {
			_ = os.RemoveAll(tmpWorkDir)
		}
	}()
	ensureTmpWorkDir := func() (string, error) {
		if tmpWorkDir != "" {
			return tmpWorkDir, nil
		}
		d, mkErr := os.MkdirTemp(cfg.TempDir, "tvtcap_")
		if mkErr != nil {
			return "", mkErr
		}
		tmpWorkDir = d
		return tmpWorkDir, nil
	}

	// Pre-fetch ARIB subtitles and live NicoJK comments in parallel with frame extraction.
	// For auto-capture with black/duplicate/scene fingerprinting, defer extraction until after
	// the frame passes skip checks so skipped frames stay zero-disk and sub-50ms.
	var preWg sync.WaitGroup
	var preRawASS string
	var preRawASSChecked bool
	var preLiveNico []NicoComment
	var preLiveNicoReady bool
	if !needAutoFP {
		if (burnSubtitles || wantExtraSub) && sSpec != "" {
			if probe.SubtitlePID > 0 && !tsHasPacketsForPID(tsBytes, probe.SubtitlePID) {
				preRawASSChecked = true
			} else {
				if _, tsErr := ensureTmpTS(); tsErr != nil {
					return nil, tsErr
				}
				preRawASSChecked = true
				preWg.Add(1)
				go func(pr MediaProbe) {
					defer preWg.Done()
					if ex, aErr := extractARIBSubtitlesASSFn(pr); aErr == nil {
						preRawASS = ex
					}
				}(probe)
			}
		}
		if multiMode == "with_sub_nico" && liveNicoCaptureAt != nil {
			capT := *liveNicoCaptureAt
			preWg.Add(1)
			go func(ct time.Time, dur float64) {
				defer preWg.Done()
				preLiveNico = loadLiveLocalNicoCommentsAt(baseDir, cfg, channel, event, ct, dur)
				preLiveNicoReady = true
			}(capT, probe.Duration)
		}
	}

	var workImg *image.NRGBA
	var pooledPix *[]byte
	var cleanWg sync.WaitGroup
	cleanStarted := false
	defer func() {
		if cleanStarted {
			cleanWg.Wait()
		}
		if pooledPix != nil {
			putPooledNRGBA(pooledPix)
		}
	}()
	var rawPNG []byte
	modified := false
	actualSubT := targetT
	extractedT := targetT
	if burnSubtitles && sSpec != "" {
		chainCPU := buildStillFilterChainWithMethod(preset, deintMode, targetW, targetH, false, cpuScaleMethod)
		yuvOK := false
		if canUsePureGoMPEG2(preset, deintMode, probe, targetW, targetH) {
			var dstBuf *image.NRGBA
			if !copyClipboard {
				dstBuf, pooledPix = getPooledNRGBA(targetW, targetH)
			}
			if pImg, pT, pErr := decodeStillFramePureGoMPEG2Into(tsBytes, probe, targetT, deintMode, targetW, targetH, cpuScaleMethod, dstBuf); pErr == nil && pImg != nil {
				if isCorruptConcealedFrame(pImg) {
					if cImg, cT, ok := retryCleanStillFramePureGoMPEG2(tsBytes, probe, targetT, deintMode, targetW, targetH, cpuScaleMethod); ok {
						if pooledPix != nil {
							putPooledNRGBA(pooledPix)
							pooledPix = nil
						}
						logMsg("[capture-guard] Replaced concealed live frame (t=%.3fs -> %.3fs)", pT, cT)
						workImg, rawPNG, modified, actualSubT, extractedT = cImg, nil, true, cT, cT
						yuvOK = true
					} else if pooledPix != nil {
						putPooledNRGBA(pooledPix)
						pooledPix = nil
					}
				} else {
					workImg, rawPNG, modified, actualSubT, extractedT = pImg, nil, true, pT, pT
					yuvOK = true
				}
			} else if pooledPix != nil {
				putPooledNRGBA(pooledPix)
				pooledPix = nil
			}
		}
		if !yuvOK && canUseNativeYUVPipe(preset, probe, targetW, targetH) {
			if _, tsErr := ensureTmpTS(); tsErr != nil {
				preWg.Wait()
				return nil, tsErr
			}
			preChain := buildStillPreScaleFilterChain(preset, deintMode)
			var dstBuf *image.NRGBA
			if !copyClipboard {
				dstBuf, pooledPix = getPooledNRGBA(targetW, targetH)
			}
			if yImg, yT, _, yErr := extractFrameToNRGBAYUVPipeInDirTrackedInto("", probe, targetT, 0.75, preChain, probe.SrcWidth, probe.SrcHeight, targetW, targetH, cpuScaleMethod, true, true, dstBuf); yErr == nil && yImg != nil {
				workImg, rawPNG, modified, actualSubT, extractedT = yImg, nil, true, yT, yT
				yuvOK = true
				if isCorruptConcealedFrame(workImg) {
					if cImg, cT, ok := retryCleanStillFrameYUVPipe("", probe, targetT, preChain, probe.SrcWidth, probe.SrcHeight, targetW, targetH, cpuScaleMethod, true); ok {
						logMsg("[capture-guard] Replaced concealed live frame (t=%.3fs -> %.3fs)", actualSubT, cT)
						workImg, rawPNG, modified, actualSubT, extractedT = cImg, nil, true, cT, cT
					}
				}
			} else if pooledPix != nil {
				putPooledNRGBA(pooledPix)
				pooledPix = nil
			}
		}
		if !yuvOK {
			if _, tsErr := ensureTmpTS(); tsErr != nil {
				preWg.Wait()
				return nil, tsErr
			}
			wd, wdErr := ensureTmpWorkDir()
			if wdErr != nil {
				preWg.Wait()
				return nil, wdErr
			}
			basePNG := filepath.Join(wd, "base.png")
			var exErr error
			actualSubT, exErr = extractFrameToPNGWithPTS(probe, targetT, 0.75, chainCPU, basePNG)
			if exErr != nil {
				preWg.Wait()
				return nil, exErr
			}
			extractedT = actualSubT
			rb, rErr := os.ReadFile(basePNG)
			if rErr != nil {
				preWg.Wait()
				return nil, rErr
			}
			im, _, dErr := image.Decode(bytes.NewReader(rb))
			if dErr != nil {
				preWg.Wait()
				return nil, dErr
			}
			workImg = toNRGBA(im)
			rawPNG = rb
			if isCorruptConcealedFrame(workImg) {
				if cImg, cPNG, cT, ok := retryCleanStillFrame(wd, probe, targetT, chainCPU, true); ok {
					logMsg("[capture-guard] Replaced concealed live frame (t=%.3fs -> %.3fs)", actualSubT, cT)
					workImg, rawPNG, actualSubT, extractedT = cImg, cPNG, cT, cT
				}
			}
		}
	} else {
		syncAI := useAI && !asyncEnhance && !needAutoFP
		if syncAI {
			if _, tsErr := ensureTmpTS(); tsErr != nil {
				preWg.Wait()
				return nil, tsErr
			}
			wd, wdErr := ensureTmpWorkDir()
			if wdErr != nil {
				preWg.Wait()
				return nil, wdErr
			}
			basePNG := filepath.Join(wd, "base.png")
			// Decode at native src resolution for ESRGAN, then resize cleanly to targetW x targetH
			chainAI := buildStillFilterChain(preset, deintMode, probe.SrcWidth, probe.SrcHeight, true)
			gotT, exErr := extractFrameToPNGCoreInDir(wd, probe, targetT, 0.75, chainAI, basePNG, false)
			if exErr != nil {
				preWg.Wait()
				return nil, exErr
			}
			extractedT = gotT
			if aiImg, ok := runVulkanESRGANImageWithMethod(baseDir, basePNG, preset, upscaleMethod, upscaleEnabled, targetW, targetH); ok && aiImg != nil {
				if isCorruptConcealedFrame(aiImg) {
					retryPNG := filepath.Join(wd, "retry_ai.png")
					replaced := false
					for _, rt := range buildCleanRetryOffsets(targetT, probe.Duration) {
						rT, _, rErr := extractFrameToPNGCoreInDirTracked(wd, probe, rt, 1.25, chainAI, retryPNG, false, false)
						if rErr != nil {
							continue
						}
						if rAI, rOK := runVulkanESRGANImageWithMethod(baseDir, retryPNG, preset, upscaleMethod, upscaleEnabled, targetW, targetH); rOK && rAI != nil && !isCorruptConcealedFrame(rAI) {
							logMsg("[capture-guard] Replaced concealed live frame (t=%.3fs -> %.3fs)", extractedT, rT)
							workImg, modified, extractedT, actualSubT = rAI, true, rT, rT
							replaced = true
							break
						}
					}
					_ = os.Remove(retryPNG)
					if !replaced {
						syncAI = false
						useAI = false
					}
				} else {
					workImg = aiImg
					modified = true
				}
			} else {
				syncAI = false
				useAI = false
			}
		}
		if !syncAI {
			cpuPreset := preset
			if asyncEnhance {
				cpuPreset = "pure"
			}
			withPTS := wantExtraSub && sSpec != ""
			yuvOK := false
			if canUsePureGoMPEG2(cpuPreset, deintMode, probe, targetW, targetH) {
				var dstBuf *image.NRGBA
				if !copyClipboard {
					dstBuf, pooledPix = getPooledNRGBA(targetW, targetH)
				}
				if pImg, pT, pErr := decodeStillFramePureGoMPEG2Into(tsBytes, probe, targetT, deintMode, targetW, targetH, cpuScaleMethod, dstBuf); pErr == nil && pImg != nil {
					if isCorruptConcealedFrame(pImg) {
						if cImg, cT, ok := retryCleanStillFramePureGoMPEG2(tsBytes, probe, targetT, deintMode, targetW, targetH, cpuScaleMethod); ok {
							if pooledPix != nil {
								putPooledNRGBA(pooledPix)
								pooledPix = nil
							}
							logMsg("[capture-guard] Replaced concealed live frame (t=%.3fs -> %.3fs)", pT, cT)
							workImg, rawPNG, modified, extractedT, actualSubT = cImg, nil, true, cT, cT
							yuvOK = true
						} else if pooledPix != nil {
							putPooledNRGBA(pooledPix)
							pooledPix = nil
						}
					} else {
						workImg, rawPNG, modified, extractedT, actualSubT = pImg, nil, true, pT, pT
						yuvOK = true
					}
				} else if pooledPix != nil {
					putPooledNRGBA(pooledPix)
					pooledPix = nil
				}
			}
			if !yuvOK && canUseNativeYUVPipe(cpuPreset, probe, targetW, targetH) {
				if _, tsErr := ensureTmpTS(); tsErr != nil {
					preWg.Wait()
					return nil, tsErr
				}
				preChain := buildStillPreScaleFilterChain(cpuPreset, deintMode)
				var dstBuf *image.NRGBA
				if !copyClipboard {
					dstBuf, pooledPix = getPooledNRGBA(targetW, targetH)
				}
				if yImg, yT, _, yErr := extractFrameToNRGBAYUVPipeInDirTrackedInto("", probe, targetT, 0.75, preChain, probe.SrcWidth, probe.SrcHeight, targetW, targetH, cpuScaleMethod, withPTS, true, dstBuf); yErr == nil && yImg != nil {
					workImg, rawPNG, modified, extractedT, actualSubT = yImg, nil, true, yT, yT
					yuvOK = true
					if isCorruptConcealedFrame(workImg) {
						if cImg, cT, ok := retryCleanStillFrameYUVPipe("", probe, targetT, preChain, probe.SrcWidth, probe.SrcHeight, targetW, targetH, cpuScaleMethod, withPTS); ok {
							logMsg("[capture-guard] Replaced concealed live frame (t=%.3fs -> %.3fs)", extractedT, cT)
							workImg, rawPNG, modified, extractedT, actualSubT = cImg, nil, true, cT, cT
						}
					}
				} else if pooledPix != nil {
					putPooledNRGBA(pooledPix)
					pooledPix = nil
				}
			}
			if !yuvOK {
				if _, tsErr := ensureTmpTS(); tsErr != nil {
					preWg.Wait()
					return nil, tsErr
				}
				wd, wdErr := ensureTmpWorkDir()
				if wdErr != nil {
					preWg.Wait()
					return nil, wdErr
				}
				basePNG := filepath.Join(wd, "base.png")
				chainCPU := buildStillFilterChainWithMethod(cpuPreset, deintMode, targetW, targetH, false, cpuScaleMethod)
				if withPTS {
					var exErr error
					actualSubT, exErr = extractFrameToPNGWithPTS(probe, targetT, 0.75, chainCPU, basePNG)
					if exErr != nil {
						preWg.Wait()
						return nil, exErr
					}
					extractedT = actualSubT
				} else {
					gotT, exErr := extractFrameToPNGCoreInDir(wd, probe, targetT, 0.75, chainCPU, basePNG, false)
					if exErr != nil {
						preWg.Wait()
						return nil, exErr
					}
					extractedT = gotT
					actualSubT = gotT
				}
				rb, rErr := os.ReadFile(basePNG)
				if rErr != nil {
					preWg.Wait()
					return nil, rErr
				}
				rawPNG = rb
				needDecode := needAutoFP || burnSubtitles || wantExtraSub || hasNico || cropBox != nil || copyClipboard || ext != "png" ||
					!deferMeta || cfg.IncludeSceneInFilename || customTemplateUsesScene(&cfg, folderStructure, organizePtr)
				if !needDecode && suppressLogos {
					if regs, ok := GetCachedLogoRegions(channel, dispW, dispH); ok && len(regs) > 0 {
						needDecode = true
					}
				}
				if needDecode {
					im, _, dErr := image.Decode(bytes.NewReader(rb))
					if dErr != nil {
						preWg.Wait()
						return nil, dErr
					}
					workImg = toNRGBA(im)
					if isCorruptConcealedFrame(workImg) {
						if cImg, cPNG, cT, ok := retryCleanStillFrame(wd, probe, targetT, chainCPU, withPTS); ok {
							logMsg("[capture-guard] Replaced concealed live frame (t=%.3fs -> %.3fs)", extractedT, cT)
							workImg, rawPNG, extractedT, actualSubT, modified = cImg, cPNG, cT, cT, false
						}
					}
				}
			}
		}
	}
	preWg.Wait()

	if needAutoFP && workImg != nil {
		fp := grayFingerprintFromImage(workImg)
		var meanSum float64
		for _, v := range fp {
			meanSum += float64(v)
		}
		meanLum := meanSum / float64(len(fp))
		if cfg.AutoCaptureSkipBlack && meanLum < 8.0 {
			return map[string]any{
				"ok":         true,
				"skipped":    true,
				"reason":     "black",
				"elapsedSec": math.Round(time.Since(t0).Seconds()*1000) / 1000,
			}, nil
		}
		progDir, epDir := ParseProgramAndEpisode(event, channel)
		fpKey := progDir + "/" + epDir
		autoFpMu.Lock()
		prevFP, hasPrev := lastAutoFp[fpKey]
		var skipReason string
		var madVal float64
		if hasPrev && len(prevFP) == len(fp) {
			var diffSum float64
			for i := range fp {
				diffSum += math.Abs(float64(fp[i] - prevFP[i]))
			}
			madVal = diffSum / float64(len(fp))
			if autoMode == "scene" {
				if madVal < cfg.AutoCaptureSceneThresh {
					skipReason = "no_scene_change"
				}
			} else if cfg.AutoCaptureSkipDuplicate {
				if madVal < cfg.AutoCaptureDuplicateThresh {
					skipReason = "duplicate"
				}
			}
		}
		if skipReason == "" {
			lastAutoFp[fpKey] = fp
		}
		autoFpMu.Unlock()
		if skipReason != "" {
			return map[string]any{
				"ok":         true,
				"skipped":    true,
				"reason":     skipReason,
				"mad":        math.Round(madVal*100) / 100,
				"elapsedSec": math.Round(time.Since(t0).Seconds()*1000) / 1000,
			}, nil
		}
	}

	if needAutoFP {
		var postWg sync.WaitGroup
		if (burnSubtitles || wantExtraSub) && sSpec != "" && !preRawASSChecked {
			if probe.SubtitlePID > 0 && !tsHasPacketsForPID(tsBytes, probe.SubtitlePID) {
				preRawASSChecked = true
			} else {
				if _, tsErr := ensureTmpTS(); tsErr != nil {
					return nil, tsErr
				}
				preRawASSChecked = true
				postWg.Add(1)
				go func(pr MediaProbe) {
					defer postWg.Done()
					if ex, aErr := extractARIBSubtitlesASSFn(pr); aErr == nil {
						preRawASS = ex
					}
				}(probe)
			}
		}
		if multiMode == "with_sub_nico" && liveNicoCaptureAt != nil && !preLiveNicoReady {
			capT := *liveNicoCaptureAt
			postWg.Add(1)
			go func(ct time.Time, dur float64) {
				defer postWg.Done()
				preLiveNico = loadLiveLocalNicoCommentsAt(baseDir, cfg, channel, event, ct, dur)
				preLiveNicoReady = true
			}(capT, probe.Duration)
		}
		postWg.Wait()
	}

	if suppressLogos && workImg != nil {
		if regs, ok := GetCachedLogoRegions(channel, dispW, dispH); ok && len(regs) > 0 {
			scaledRegs := scaleLogoRegions(regs, dispW, dispH, targetW, targetH)
			if cleaned, nRemoved := RemoveLogoRegions(workImg, scaledRegs); nRemoved > 0 && cleaned != nil {
				workImg = cleaned
				modified = true
			}
		}
	}

	var baseCleanImg *image.NRGBA
	var baseCleanPNG []byte
	baseCleanMod := false
	if wantExtraSub && workImg != nil {
		baseCleanImg = workImg
		baseCleanPNG = rawPNG
		baseCleanMod = modified
	}

	aribASS := ""
	if burnSubtitles && sSpec != "" {
		if preRawASSChecked {
			aribASS = BuildShiftedARIBASSFromRaw(preRawASS, probe, cfg, actualSubT, actualSubT, targetW, targetH)
		} else {
			if _, tsErr := ensureTmpTS(); tsErr != nil {
				return nil, tsErr
			}
			aribASS = BuildShiftedARIBASS(probe, cfg, actualSubT, actualSubT, targetW, targetH)
		}
	}
	nicoASS := ""
	if hasNico {
		nicoASS = GenerateNicoASS(nicoComments, targetW, targetH, actualSubT, actualSubT+1.0, 0.85)
	}
	if aribASS != "" || nicoASS != "" {
		wd, wdErr := ensureTmpWorkDir()
		if wdErr != nil {
			return nil, wdErr
		}
		workImg, rawPNG, modified = burnActiveASSOrDrawtextOnStill(wd, workImg, rawPNG, modified, aribASS, nicoASS, burnSubtitles, targetH, cfg)
	}

	if scaledCrop != nil && workImg != nil {
		workImg = cropImageInMemory(workImg, scaledCrop)
		modified = true
	}

	var decImg image.Image
	outW, outH := targetW, targetH
	if workImg != nil {
		decImg = image.Image(workImg)
		outW, outH = decImg.Bounds().Dx(), decImg.Bounds().Dy()
	} else if pw, ph, ok := pngDimensions(rawPNG); ok {
		outW, outH = pw, ph
	}

	useEmbed := cfg.EmbedSearchMetadata
	syncPNGMeta := ext == "png" && useEmbed && decImg != nil && !asyncEnhance
	needSceneBeforeWrite := !deferMeta || syncPNGMeta || cfg.IncludeSceneInFilename || customTemplateUsesScene(&cfg, folderStructure, organizePtr)
	var sceneInfo SceneInfo
	var metaVal *StillMetadata
	dtCap := time.Now().In(time.Local)
	if needSceneBeforeWrite {
		sceneInfo = AnalyzeStillScene(decImg, cropBox != nil, preset, burnSubtitles, event, "通常カット")
		if useEmbed {
			m := BuildStillMetadata(channel, event, dtCap, outW, outH, &sceneInfo, "", nil, nil, true, "")
			metaVal = &m
		}
	} else {
		sceneInfo = AnalyzeStillScene(nil, cropBox != nil, preset, burnSubtitles, event, "通常カット")
	}
	fs := ResolveEffectiveStructure(&cfg, folderStructure, organizePtr)
	sceneTok := SanitizeFilename(sceneInfo.CutType)
	if metaVal != nil && metaVal.SceneFilenameTag != "" {
		sceneTok = metaVal.SceneFilenameTag
	}
	fnTag := ""
	if cfg.IncludeSceneInFilename {
		pTmp, eTmp := ParseProgramAndEpisode(event, channel)
		var bits []string
		if fs != "flat" {
			if pTmp != "" {
				bits = append(bits, pTmp)
			}
			if eTmp != "" {
				bits = append(bits, eTmp)
			}
		}
		if sceneTok != "" {
			bits = append(bits, sceneTok)
		}
		fnTag = strings.Join(bits, "_")
	}

	outDir := strings.TrimSpace(outDirOverride)
	if outDir == "" {
		outDir = cfg.StillOutputDir
	}
	outPath, err := BuildOutputPath(outDir, ext, channel, event, fnTag, organizePtr, folderStructure, &cfg, sceneTok)
	if err != nil {
		return nil, err
	}
	var syncMeta *StillMetadata
	if !deferMeta || needSceneBeforeWrite {
		syncMeta = metaVal
	}
	queuedMeta := useEmbed && syncMeta == nil
	stagePrimary := asyncEnhance || queuedMeta
	diskPath := outPath
	if stagePrimary {
		diskPath = withTempPrefix(outPath)
	}
	canOverlapClean := wantExtraSub && baseCleanImg != nil && ext == "png" && !burnSubtitles && !hasNico && scaledCrop == nil && !asyncEnhance
	var cleanCacheCh chan *fastPNGStripeCache
	var cleanWriteErr error
	var sz int64
	if canOverlapClean {
		cleanCacheCh = make(chan *fastPNGStripeCache, 1)
		cleanImg := workImg
		cleanRaw := rawPNG
		cleanMod := modified
		cleanPath := diskPath
		cleanMeta := syncMeta
		cacheCh := cleanCacheCh
		cleanStarted = true
		cleanWg.Add(1)
		go func() {
			defer cleanWg.Done()
			sentCache := false
			sendCache := func(c *fastPNGStripeCache) {
				if !sentCache {
					sentCache = true
					cacheCh <- c
					close(cacheCh)
				}
			}
			defer sendCache(nil)
			data := cleanRaw
			if cleanMod || len(data) == 0 {
				var c *fastPNGStripeCache
				var eErr error
				data, c, eErr = encodePNGFastWithCache(cleanImg, nil, true)
				if eErr != nil {
					cleanWriteErr = eErr
					return
				}
				sendCache(c)
			} else {
				sendCache(nil)
			}
			if wErr := writeStillOutputFile(cleanPath, ext, "", data, encArgs, cleanMeta); wErr != nil {
				cleanWriteErr = wErr
				return
			}
			if cleanMeta == nil && useEmbed {
				_ = os.Chtimes(cleanPath, dtCap, dtCap)
			}
			if stOut, _ := os.Stat(cleanPath); stOut != nil {
				sz = stOut.Size()
			}
		}()
	} else {
		wroteDirect := false
		if ext == "png" && workImg != nil && (modified || len(rawPNG) == 0) {
			written, dOK, dErr := writeOpaqueNRGBAPNGDirectSized(diskPath, workImg, syncMeta, nil)
			if dErr != nil {
				return nil, dErr
			}
			if dOK {
				wroteDirect = true
				sz = written
				if syncMeta == nil && useEmbed {
					_ = os.Chtimes(diskPath, dtCap, dtCap)
				}
			}
		}
		if !wroteDirect {
			if modified || len(rawPNG) == 0 {
				rawPNG, err = encodePNGFast(workImg)
				if err != nil {
					return nil, err
				}
			}
			finalWorkPNG := ""
			if ext != "png" {
				wd, wdErr := ensureTmpWorkDir()
				if wdErr != nil {
					return nil, wdErr
				}
				finalWorkPNG = filepath.Join(wd, "final_src.png")
				if err := os.WriteFile(finalWorkPNG, rawPNG, 0644); err != nil {
					return nil, err
				}
			}
			if err := writeStillOutputFile(diskPath, ext, finalWorkPNG, rawPNG, encArgs, syncMeta); err != nil {
				return nil, err
			}
			if syncMeta == nil && useEmbed {
				_ = os.Chtimes(diskPath, dtCap, dtCap)
			}
			if stOut, _ := os.Stat(diskPath); stOut != nil {
				sz = stOut.Size()
			}
		}
	}

	clipOK := false
	if copyClipboard && !isAuto && decImg != nil {
		clipOK = CopyImageToClipboard(decImg)
	}
	progDir, epDir := ParseProgramAndEpisode(event, channel)
	cutTags := append([]string{}, sceneInfo.VisualTags...)
	metaText := ""
	capTimeStr := dtCap.Format("2006-01-02 15:04:05")
	if syncMeta != nil {
		cutTags = syncMeta.CutTags
		metaText = syncMeta.Description
		capTimeStr = syncMeta.DT.Format("2006-01-02 15:04:05")
	}
	var stagedPaths []string
	if stagePrimary {
		stagedPaths = append(stagedPaths, outPath)
	}
	res := map[string]any{
		"ok":               true,
		"skipped":          false,
		"path":             outPath,
		"folder":           filepath.Dir(outPath),
		"program":          progDir,
		"episode":          epDir,
		"filename":         filepath.Base(outPath),
		"width":            outW,
		"height":           outH,
		"sizeBytes":        sz,
		"preset":           preset,
		"clipboardCopied":  clipOK,
		"metadataEmbedded": useEmbed,
		"metadataQueued":   queuedMeta,
		"enhanceQueued":    asyncEnhance,
		"metadataText":     metaText,
		"capturedAt":       capTimeStr,
		"sceneTags":        cutTags,
		"sceneCut":         sceneInfo.CutType,
		"isAuto":           isAuto,
		"elapsedSec":       math.Round(time.Since(t0).Seconds()*1000) / 1000,
		"kind":             "image",
	}
	if len(stagedPaths) > 0 {
		res["_stagedPaths"] = stagedPaths
	}
	if useEmbed {
		aiJob := AIEnrichJob{
			FilePath:       outPath,
			Ext:            ext,
			Channel:        channel,
			Event:          event,
			DT:             dtCap,
			Width:          outW,
			Height:         outH,
			CutType:        sceneInfo.CutType,
			BaseVisualTags: append([]string{}, sceneInfo.VisualTags...),
			IsLive:         true,
			StagedTemp:     false,
		}
		if queuedMeta {
			res["_metaJobs"] = []MetaWriteJob{{
				FilePath:      outPath,
				Ext:           ext,
				Channel:       channel,
				Event:         event,
				DT:            dtCap,
				Width:         outW,
				Height:        outH,
				HasCrop:       cropBox != nil,
				BurnSubtitles: burnSubtitles,
				IsLive:        true,
				Preset:        preset,
				StagedTemp:    stagePrimary,
			}}
		}
		res["_aiJob"] = aiJob
	}
	if preRawASSChecked {
		res["_aribChecked"] = true
		if strings.Contains(preRawASS, "Dialogue:") {
			cues := ExtractARIBCuesWithColors(preRawASS)
			dlg := strings.TrimSpace(LookupDialogueAt(cues, actualSubT))
			if dlg == "" {
				dlg = LookupDialogueRange(cues, mathMax0(actualSubT-1.5), actualSubT+0.3)
			}
			if dlg != "" {
				res["_aribDialogue"] = dlg
			}
		}
	}
	if wantExtraSub && baseCleanImg != nil {
		if !preRawASSChecked && sSpec != "" {
			if _, tsErr := ensureTmpTS(); tsErr != nil {
				if canOverlapClean {
					cleanWg.Wait()
					cleanStarted = false
				}
				return nil, tsErr
			}
		}
		varWd, varWdErr := ensureTmpWorkDir()
		if varWdErr != nil {
			if canOverlapClean {
				cleanWg.Wait()
				cleanStarted = false
			}
			return nil, varWdErr
		}
		writeInstantCaptureVariants(instantCaptureVariantReq{
			baseDir:           baseDir,
			tmpWorkDir:        varWd,
			outPath:           outPath,
			ext:               ext,
			channel:           channel,
			event:             event,
			preset:            preset,
			dispW:             targetW,
			dispH:             targetH,
			actualSubT:        actualSubT,
			multiMode:         multiMode,
			sSpec:             sSpec,
			cfg:               cfg,
			probe:             probe,
			encArgs:           encArgs,
			cropBox:           scaledCrop,
			dtCap:             dtCap,
			useEmbed:          useEmbed,
			queuedMeta:        queuedMeta,
			liveNicoCaptureAt: liveNicoCaptureAt,
			preRawASS:         preRawASS,
			preRawASSChecked:  preRawASSChecked,
			preLiveNico:       preLiveNico,
			preLiveNicoReady:  preLiveNicoReady,
			baseCleanImg:      baseCleanImg,
			baseCleanPNG:      baseCleanPNG,
			baseCleanMod:      baseCleanMod,
			baseStripeCacheCh: cleanCacheCh,
			res:               res,
		})
	}
	if canOverlapClean {
		cleanWg.Wait()
		cleanStarted = false
		if cleanWriteErr != nil {
			return nil, cleanWriteErr
		}
		res["sizeBytes"] = sz
		res["elapsedSec"] = math.Round(time.Since(t0).Seconds()*1000) / 1000
	}

	if asyncEnhance {
		if _, tsErr := ensureTmpTS(); tsErr != nil {
			return nil, tsErr
		}
		keepTmpTS = true
		enhT := extractedT
		if wantExtraSub {
			enhT = actualSubT
		}
		res["_enhanceJob"] = EnhanceJob{
			BaseDir:       baseDir,
			TempDir:       cfg.TempDir,
			SrcTSPath:     tmpTS,
			OwnsTS:        true,
			Probe:         probe,
			TargetT:       enhT,
			Deint:         deintMode,
			Preset:         preset,
			UpscaleMethod:  upscaleMethod,
			UpscaleEnabled: upscaleEnabled,
			Ext:            ext,
			Channel:        channel,
			Event:          event,
			EncArgs:        append([]string{}, encArgs...),
			DispW:          dispW,
			DispH:          dispH,
			TargetW:        targetW,
			TargetH:        targetH,
			SuppressLogos:  suppressLogos,
			CropBox:        cropBox,
			FilePath:       outPath,
			DT:            dtCap,
			UseEmbed:      useEmbed,
			StagedTemp:    stagePrimary,
		}
	}
	return res, nil
}

type instantCaptureVariantReq struct {
	baseDir, tmpWorkDir, outPath, ext, channel, event, preset string
	dispW, dispH                                              int
	actualSubT                                                float64
	multiMode, sSpec                                          string
	cfg                                                       StudioConfig
	probe                                                     MediaProbe
	encArgs                                                   []string
	cropBox                                                   *CropBox
	dtCap                                                     time.Time
	useEmbed, queuedMeta                                      bool
	liveNicoCaptureAt                                         *time.Time
	preRawASS                                                 string
	preRawASSChecked                                          bool
	preLiveNico                                               []NicoComment
	preLiveNicoReady                                          bool
	baseCleanImg                                              *image.NRGBA
	baseCleanPNG                                              []byte
	baseCleanMod                                              bool
	baseStripeCacheCh                                         <-chan *fastPNGStripeCache
	res                                                       map[string]any
}

func writeInstantCaptureVariants(req instantCaptureVariantReq) {
	vAribASS := ""
	if req.sSpec != "" {
		if req.preRawASSChecked {
			vAribASS = BuildShiftedARIBASSFromRaw(req.preRawASS, req.probe, req.cfg, req.actualSubT, req.actualSubT, req.dispW, req.dispH)
		} else {
			vAribASS = BuildShiftedARIBASS(req.probe, req.cfg, req.actualSubT, req.actualSubT, req.dispW, req.dispH)
		}
	}
	vNicoASS := ""
	if req.multiMode == "with_sub_nico" {
		var liveNicoList []NicoComment
		if req.preLiveNicoReady {
			liveNicoList = req.preLiveNico
		} else {
			capT := nicoNowFunc()
			if req.liveNicoCaptureAt != nil && !req.liveNicoCaptureAt.IsZero() {
				capT = *req.liveNicoCaptureAt
			}
			liveNicoList = loadLiveLocalNicoCommentsAt(req.baseDir, req.cfg, req.channel, req.event, capT, req.probe.Duration)
		}
		if hasActiveNicoCommentAt(liveNicoList, req.actualSubT) {
			vNicoASS = GenerateNicoASS(liveNicoList, req.dispW, req.dispH, req.actualSubT, req.actualSubT+1.0, 0.85)
		}
	}

	var subImg *image.NRGBA
	var subPNG []byte
	var subMod bool
	hasSub := false
	var nicoImg *image.NRGBA
	var nicoPNG []byte
	var nicoMod bool
	hasNicoVar := false
	cropAlreadyApplied := false

	// Fast path A: render ARIB + Nico on tight transparent bands (zero 33MB stdin, ~2.5x faster).
	var pooledBandSub, pooledBandNico *[]byte
	defer func() {
		if pooledBandSub != nil {
			putPooledNRGBA(pooledBandSub)
		}
		if pooledBandNico != nil {
			putPooledNRGBA(pooledBandNico)
		}
	}()
	if req.multiMode == "with_sub_nico" && vAribASS != "" && vNicoASS != "" && req.baseCleanImg != nil && req.cropBox == nil {
		bw, bh := req.baseCleanImg.Bounds().Dx(), req.baseCleanImg.Bounds().Dy()
		specA := computeTightASSBand(vAribASS, bw, bh)
		specN := computeTightASSBand(vNicoASS, bw, bh)
		if specA.ok && specN.ok && specA.scaleY == specN.scaleY {
			targetH := max(specA.h, specN.h)
			bandA, okA := rewriteASSBand(vAribASS, specA, bh, targetH)
			bandN, okN := rewriteASSBand(vNicoASS, specN, bh, targetH)
			if okA && okN && bandA.h == bandN.h {
				vBandDir := filepath.Join(req.tmpWorkDir, "v_band")
				if os.MkdirAll(vBandDir, 0755) == nil &&
					os.WriteFile(filepath.Join(vBandDir, "arib_band.ass"), []byte(bandA.script), 0644) == nil &&
					os.WriteFile(filepath.Join(vBandDir, "nico_band.ass"), []byte(bandN.script), 0644) == nil {
					fc := "[0:v]split=2[a][b];[a]ass=arib_band.ass:alpha=1[s1];[b]ass=nico_band.ass:alpha=1[s2];[s1][s2]concat=n=2:v=1:a=0[out]"
					outFrames, fErr := runFFmpegRawRGBAPipeInDir(
						vBandDir, nil, 2, bw, bandA.h,
						[]string{
							"-nostdin",
							"-f", "lavfi", "-i", fmt.Sprintf("color=c=black@0.0:s=%dx%d:r=1:d=1,format=rgba", bw, bandA.h),
							"-filter_complex", fc,
							"-map", "[out]", "-frames:v", "2", "-f", "rawvideo", "-pix_fmt", "rgba", "pipe:1",
						},
					)
					if fErr == nil && len(outFrames) == 2 {
						dstSub, bpSub := getPooledNRGBA(bw, bh)
						sIm := compositeAlphaOverBandInto(req.baseCleanImg, dstSub, outFrames[0], bw, bandA.y0, bandA.h)
						if imagesVisiblyDiffer(req.baseCleanImg, sIm) {
							pooledBandSub = bpSub
							hasSub = true
							subImg, subPNG, subMod = sIm, nil, true
							dstNico, bpNico := getPooledNRGBA(bw, bh)
							snIm := compositeAlphaOverBandInto(sIm, dstNico, outFrames[1], bw, bandN.y0, bandN.h)
							if imagesVisiblyDiffer(sIm, snIm) {
								pooledBandNico = bpNico
								hasNicoVar = true
								nicoImg, nicoPNG, nicoMod = snIm, nil, true
							} else if bpNico != nil {
								putPooledNRGBA(bpNico)
							}
						} else if bpSub != nil {
							putPooledNRGBA(bpSub)
						}
					} else if fErr != nil {
						logMsg("[multi-cap] band ASS render failed: %v", fErr)
					}
				}
			}
		}
	}

	// Fast path B: burn ARIB + Nico variants in a single FFmpeg split=2 + concat=n=2 raw RGBA pipe
	// (no intermediate PNG encode, disk write, or single-threaded PNG decode).
	if !hasSub && req.multiMode == "with_sub_nico" && vAribASS != "" && vNicoASS != "" && req.baseCleanImg != nil {
		vBothDir := filepath.Join(req.tmpWorkDir, "v_both")
		if os.MkdirAll(vBothDir, 0755) == nil &&
			os.WriteFile(filepath.Join(vBothDir, "arib.ass"), []byte(vAribASS), 0644) == nil &&
			os.WriteFile(filepath.Join(vBothDir, "nico.ass"), []byte(vNicoASS), 0644) == nil {
			inPix, inW, inH := nrgbaContiguousPix(req.baseCleanImg)
			outW, outH := inW, inH
			fc := "[0:v]ass=arib.ass,split=2[sub][tmp];[tmp]ass=nico.ass[sn];[sub][sn]concat=n=2:v=1:a=0[out]"
			if req.cropBox != nil {
				cb := req.cropBox
				outW, outH = cb.W, cb.H
				fc = fmt.Sprintf("[0:v]ass=arib.ass,split=2[sub0][tmp];[sub0]crop=%d:%d:%d:%d[sub];[tmp]ass=nico.ass,crop=%d:%d:%d:%d[sn];[sub][sn]concat=n=2:v=1:a=0[out]",
					cb.W, cb.H, cb.X, cb.Y, cb.W, cb.H, cb.X, cb.Y)
			}
			outFrames, fErr := runFFmpegRawRGBAPipeInDir(
				vBothDir, inPix, 2, outW, outH,
				[]string{
					"-f", "rawvideo", "-pix_fmt", "rgba", "-s", fmt.Sprintf("%dx%d", inW, inH), "-i", "pipe:0",
					"-filter_complex", fc,
					"-map", "[out]", "-frames:v", "2", "-f", "rawvideo", "-pix_fmt", "rgba", "pipe:1",
				},
			)
			if fErr == nil && len(outFrames) == 2 {
				sIm := &image.NRGBA{Pix: outFrames[0], Stride: outW * 4, Rect: image.Rect(0, 0, outW, outH)}
				snIm := &image.NRGBA{Pix: outFrames[1], Stride: outW * 4, Rect: image.Rect(0, 0, outW, outH)}
				baseCmp := req.baseCleanImg
				if req.cropBox != nil {
					baseCmp = cropImageInMemory(req.baseCleanImg, req.cropBox)
				}
				if imagesVisiblyDiffer(baseCmp, sIm) {
					hasSub = true
					subImg, subPNG, subMod = sIm, nil, true
					cropAlreadyApplied = req.cropBox != nil
					if imagesVisiblyDiffer(sIm, snIm) {
						hasNicoVar = true
						nicoImg, nicoPNG, nicoMod = snIm, nil, true
					}
				}
			} else if fErr != nil {
				logMsg("[multi-cap] rawvideo split burn failed: %v", fErr)
			}
		}
	}

	if !hasSub && vAribASS != "" {
		vSubDir := filepath.Join(req.tmpWorkDir, "v_sub")
		if os.MkdirAll(vSubDir, 0755) == nil {
			candImg, candPNG, candMod := burnActiveASSOrDrawtextOnStill(vSubDir, req.baseCleanImg, req.baseCleanPNG, req.baseCleanMod, vAribASS, "", true, req.dispH, req.cfg)
			if candImg != nil && imagesVisiblyDiffer(req.baseCleanImg, candImg) {
				hasSub = true
				subImg, subPNG, subMod = candImg, candPNG, candMod
			}
		}
	}
	if !hasNicoVar && vNicoASS != "" {
		srcImg, srcPNG, srcMod := req.baseCleanImg, req.baseCleanPNG, req.baseCleanMod
		if hasSub {
			srcImg, srcPNG, srcMod = subImg, subPNG, subMod
		}
		vNicoDir := filepath.Join(req.tmpWorkDir, "v_nico")
		if os.MkdirAll(vNicoDir, 0755) == nil {
			candImg, candPNG, candMod, _, _ := burnASSOverlaysOnStill(vNicoDir, srcImg, srcPNG, srcMod, "", vNicoASS)
			if candImg != nil && imagesVisiblyDiffer(srcImg, candImg) {
				hasNicoVar = true
				nicoImg, nicoPNG, nicoMod = candImg, candPNG, candMod
			}
		}
	}

	planned := planInstantCaptureVariants(req.multiMode, hasSub, hasNicoVar)
	type preparedVar struct {
		name string
		img  *image.NRGBA
		png  []byte
		mod  bool
		err  error
	}
	var preps []preparedVar
	for _, vName := range planned {
		if vName == "clean" {
			continue
		}
		vImg, vPNG, vMod := nicoImg, nicoPNG, nicoMod
		if vName == "sub" {
			vImg, vPNG, vMod = subImg, subPNG, subMod
		}
		if vImg == nil {
			continue
		}
		if req.cropBox != nil && !cropAlreadyApplied {
			vImg = cropImageInMemory(vImg, req.cropBox)
			vMod = true
		}
		preps = append(preps, preparedVar{name: vName, img: vImg, png: vPNG, mod: vMod})
	}
	var encIdxs []int
	for i := range preps {
		if preps[i].mod || len(preps[i].png) == 0 {
			encIdxs = append(encIdxs, i)
		}
	}
	var baseCache *fastPNGStripeCache
	if req.cropBox == nil && req.baseStripeCacheCh != nil && len(encIdxs) > 0 {
		baseCache = <-req.baseStripeCacheCh
	}
	type varWriteOutcome struct {
		ok        bool
		vPath     string
		vName     string
		needQueue bool
		metaJob   MetaWriteJob
	}
	outcomes := make([]varWriteOutcome, len(preps))
	var directCache *fastPNGStripeCache
	writeOne := func(idx int) {
		pv := preps[idx]
		vName, vImg, vPNG := pv.name, pv.img, pv.png
		if pv.err != nil {
			logMsg("[multi-cap] encode PNG failed for %s: %v", vName, pv.err)
			return
		}
		vBurnSub := vName == "sub" || vName == "sub_nico"
		vw, vh := vImg.Bounds().Dx(), vImg.Bounds().Dy()
		syncVarMeta := req.useEmbed && (!req.queuedMeta || req.ext == "png")
		var vSyncMeta *StillMetadata
		if syncVarMeta {
			vScene := AnalyzeStillScene(image.Image(vImg), req.cropBox != nil, req.preset, vBurnSub, req.event, "通常カット")
			m := BuildStillMetadata(req.channel, req.event, req.dtCap, vw, vh, &vScene, "", nil, nil, true, "")
			vSyncMeta = &m
		}
		vPath := buildVariantStillPath(req.outPath, "_"+vName)
		stageVar := req.queuedMeta && vSyncMeta == nil
		vDiskPath := vPath
		if stageVar {
			vDiskPath = withTempPrefix(vPath)
		}
		wroteDirect := false
		if req.ext == "png" && len(vPNG) == 0 && vImg != nil {
			c := directCache
			dOK, dErr := writeOpaqueNRGBAPNGDirect(vDiskPath, vImg, vSyncMeta, c)
			if dErr != nil {
				logMsg("[multi-cap] direct write failed for %s (%s): %v", vName, vPath, dErr)
				return
			}
			wroteDirect = dOK
			if !wroteDirect {
				var eErr error
				vPNG, eErr = encodePNGFast(vImg)
				if eErr != nil {
					logMsg("[multi-cap] encode PNG failed for %s: %v", vName, eErr)
					return
				}
			}
		}
		if !wroteDirect {
			vFinalPNG := ""
			if req.ext != "png" {
				vFinalPNG = filepath.Join(req.tmpWorkDir, "final_"+vName+".png")
				if wErr := os.WriteFile(vFinalPNG, vPNG, 0644); wErr != nil {
					logMsg("[multi-cap] write temp PNG failed for %s: %v", vName, wErr)
					return
				}
			}
			if wErr := writeStillOutputFile(vDiskPath, req.ext, vFinalPNG, vPNG, req.encArgs, vSyncMeta); wErr != nil {
				logMsg("[multi-cap] write failed for %s (%s): %v", vName, vPath, wErr)
				return
			}
		}
		if vSyncMeta == nil && req.useEmbed {
			_ = os.Chtimes(vDiskPath, req.dtCap, req.dtCap)
		}
		oc := varWriteOutcome{ok: true, vPath: vPath, vName: vName}
		if req.queuedMeta && vSyncMeta == nil {
			oc.needQueue = true
			oc.metaJob = MetaWriteJob{
				FilePath:      vPath,
				Ext:           req.ext,
				Channel:       req.channel,
				Event:         req.event,
				DT:            req.dtCap,
				Width:         vw,
				Height:        vh,
				HasCrop:       req.cropBox != nil,
				BurnSubtitles: vBurnSub,
				IsLive:        true,
				Preset:        req.preset,
				StagedTemp:    stageVar,
			}
		}
		outcomes[idx] = oc
	}
	if req.ext == "png" && baseCache != nil && len(preps) >= 2 {
		directCache = baseCache
		var wWg sync.WaitGroup
		for i := range preps {
			wWg.Add(1)
			go func(idx int) {
				defer wWg.Done()
				writeOne(idx)
			}(i)
		}
		wWg.Wait()
	} else if req.ext == "png" && baseCache == nil && len(encIdxs) == 2 && len(preps) == 2 {
		i0, i1 := encIdxs[0], encIdxs[1]
		var subCache *fastPNGStripeCache
		preps[i0].png, subCache, preps[i0].err = encodePNGFastWithCache(preps[i0].img, nil, true)
		directCache = subCache
		var wWg sync.WaitGroup
		wWg.Add(1)
		go func(idx int) {
			defer wWg.Done()
			writeOne(idx)
		}(i0)
		writeOne(i1)
		wWg.Wait()
	} else if baseCache == nil && len(encIdxs) == 2 && len(preps) == 2 {
		i0, i1 := encIdxs[0], encIdxs[1]
		var subCache *fastPNGStripeCache
		preps[i0].png, subCache, preps[i0].err = encodePNGFastWithCache(preps[i0].img, nil, true)
		var wWg sync.WaitGroup
		wWg.Add(1)
		go func(idx int) {
			defer wWg.Done()
			writeOne(idx)
		}(i0)
		preps[i1].png, _, preps[i1].err = encodePNGFastWithCache(preps[i1].img, subCache, false)
		writeOne(i1)
		wWg.Wait()
	} else {
		if len(encIdxs) >= 2 {
			var encWg sync.WaitGroup
			for _, idx := range encIdxs {
				encWg.Add(1)
				go func(pi int) {
					defer encWg.Done()
					if baseCache != nil {
						preps[pi].png, _, preps[pi].err = encodePNGFastWithCache(preps[pi].img, baseCache, false)
					} else {
						preps[pi].png, preps[pi].err = encodePNGFast(preps[pi].img)
					}
				}(idx)
			}
			encWg.Wait()
		} else if len(encIdxs) == 1 {
			pi := encIdxs[0]
			if baseCache != nil {
				preps[pi].png, _, preps[pi].err = encodePNGFastWithCache(preps[pi].img, baseCache, false)
			} else {
				preps[pi].png, preps[pi].err = encodePNGFast(preps[pi].img)
			}
		}
		if len(preps) >= 2 {
			var wWg sync.WaitGroup
			for i := range preps {
				wWg.Add(1)
				go func(idx int) {
					defer wWg.Done()
					writeOne(idx)
				}(i)
			}
			wWg.Wait()
		} else if len(preps) == 1 {
			writeOne(0)
		}
	}

	savedPaths := []string{req.outPath}
	savedVariants := []string{"clean"}
	for _, oc := range outcomes {
		if !oc.ok {
			continue
		}
		savedPaths = append(savedPaths, oc.vPath)
		savedVariants = append(savedVariants, oc.vName)
		if oc.needQueue {
			existingJobs, _ := req.res["_metaJobs"].([]MetaWriteJob)
			req.res["_metaJobs"] = append(existingJobs, oc.metaJob)
			existingStaged, _ := req.res["_stagedPaths"].([]string)
			req.res["_stagedPaths"] = append(existingStaged, oc.vPath)
		}
	}
	req.res["paths"] = savedPaths
	req.res["variants"] = savedVariants
	req.res["count"] = len(savedPaths)
}

func ExportStill(
	baseDir string,
	probe MediaProbe,
	cfg StudioConfig,
	channel, event string,
	t float64,
	deint, fmtName string,
	crop map[string]any,
	burnSubtitles, copyClipboard bool,
	burstCount int,
	outDirOverride, enhancePreset, folderStructure, capturedAt, sceneNote, sceneTagsRaw string,
	sceneTagsList []string,
	embedMetadataPtr, includeScenePtr *bool,
) (map[string]any, error) {
	return ExportStillWithOptions(
		baseDir, probe, cfg, channel, event, t, deint, fmtName, crop,
		burnSubtitles, cfg.SuppressLogos, copyClipboard, burstCount,
		outDirOverride, enhancePreset, folderStructure, capturedAt, sceneNote, sceneTagsRaw,
		sceneTagsList, embedMetadataPtr, includeScenePtr, nil,
	)
}

func ExportStillWithOptions(
	baseDir string,
	probe MediaProbe,
	cfg StudioConfig,
	channel, event string,
	t float64,
	deint, fmtName string,
	crop map[string]any,
	burnSubtitles, suppressLogos, copyClipboard bool,
	burstCount int,
	outDirOverride, enhancePreset, folderStructure, capturedAt, sceneNote, sceneTagsRaw string,
	sceneTagsList []string,
	embedMetadataPtr, includeScenePtr *bool,
	nicoComments []NicoComment,
) (map[string]any, error) {
	return exportStillInternal(
		baseDir, probe, cfg, channel, event, t, deint, fmtName, crop,
		burnSubtitles, suppressLogos, copyClipboard, burstCount,
		outDirOverride, enhancePreset, folderStructure, capturedAt, sceneNote, sceneTagsRaw,
		sceneTagsList, embedMetadataPtr, includeScenePtr, nicoComments, false,
	)
}

func exportStillInternal(
	baseDir string,
	probe MediaProbe,
	cfg StudioConfig,
	channel, event string,
	t float64,
	deint, fmtName string,
	crop map[string]any,
	burnSubtitles, suppressLogos, copyClipboard bool,
	burstCount int,
	outDirOverride, enhancePreset, folderStructure, capturedAt, sceneNote, sceneTagsRaw string,
	sceneTagsList []string,
	embedMetadataPtr, includeScenePtr *bool,
	nicoComments []NicoComment,
	deferMeta bool,
) (map[string]any, error) {
	t0 := time.Now()
	preset := enhancePreset
	if preset == "" {
		preset = cfg.CapturePreset
	}
	if preset == "" {
		preset = "fast_deblock"
	}
	if deint == "" {
		deint = "bwdif60"
	}
	if fmtName == "" {
		fmtName = "png"
	}
	if burstCount < 1 {
		burstCount = 1
	}

	dur := math.Max(0.05, probe.Duration)
	if t < 0 {
		t = 0
	} else if t > dur-0.01 {
		t = math.Max(0, dur-0.01)
	}
	dispW, dispH := probe.DisplayWidth, probe.DisplayHeight
	cropBox := NormalizeCrop(crop, dispW, dispH)
	upscaleEnabled := cfg.Upscale4K
	upscaleScale := NormalizeUpscaleScale(cfg.UpscaleScale)
	upscaleMethod := NormalizeUpscaleMethod(cfg.UpscaleMethod)
	cpuScaleMethod := "lanczos"
	if upscaleEnabled {
		cpuScaleMethod = upscaleMethod
	}
	targetW, targetH := calcUpscaleDims(dispW, dispH, upscaleEnabled, upscaleScale)
	scaledCrop := scaleCropBox(cropBox, dispW, dispH, targetW, targetH)
	vSpec := ffmpegStreamSpec(probe, "video")
	sSpec := ""
	if probe.SubtitleStreamIndex != nil {
		sSpec = ffmpegStreamSpec(probe, "subtitle")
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
		for _, tg := range splitSceneTags(sceneTagsRaw) {
			userTags = append(userTags, tg)
		}
	}

	outDir := strings.TrimSpace(outDirOverride)
	if outDir == "" {
		outDir = cfg.StillOutputDir
	}
	ext, encArgs := formatStillExtAndArgs(fmtName)
	wantAI := preset == "anime_ai" || preset == "live_ai" || (upscaleEnabled && IsRealESRGANUpscaleMethod(upscaleMethod))
	useAI := wantAI && burstCount <= 1
	if useAI {
		if exe, _ := vulkanExecutable(baseDir); exe == "" {
			useAI = false
		}
	}
	asyncEnhance := deferMeta && useAI && !copyClipboard

	var savedPaths []string
	var primaryPath string
	var outW, outH int

	hasNico := len(nicoComments) > 0
	if burstCount <= 1 {
		tmpWorkDir, err := os.MkdirTemp(cfg.TempDir, "tvtstill_")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(tmpWorkDir)

		basePNG := filepath.Join(tmpWorkDir, "base.png")
		var workImg *image.NRGBA
		var rawPNG []byte
		actualSubT := t

		syncAI := useAI && !asyncEnhance
		if syncAI {
			chainAI := buildStillFilterChain(preset, deint, probe.SrcWidth, probe.SrcHeight, true)
			if burnSubtitles {
				var exErr error
				actualSubT, exErr = extractFrameToPNGWithPTS(probe, t, 0.75, chainAI, basePNG)
				if exErr != nil {
					return nil, exErr
				}
			} else if err := extractFrameToPNG(probe, t, 0.75, chainAI, basePNG); err != nil {
				return nil, err
			}
			if aiImg, ok := runVulkanESRGANImageWithMethod(baseDir, basePNG, preset, upscaleMethod, upscaleEnabled, targetW, targetH); ok && aiImg != nil {
				if isCorruptConcealedFrame(aiImg) {
					retryPNG := filepath.Join(tmpWorkDir, "retry_ai.png")
					replaced := false
					for _, rt := range buildCleanRetryOffsets(t, probe.Duration) {
						rT, _, rErr := extractFrameToPNGCoreInDirTracked(tmpWorkDir, probe, rt, 1.25, chainAI, retryPNG, burnSubtitles, false)
						if rErr != nil {
							continue
						}
						if rAI, rOK := runVulkanESRGANImageWithMethod(baseDir, retryPNG, preset, upscaleMethod, upscaleEnabled, targetW, targetH); rOK && rAI != nil && !isCorruptConcealedFrame(rAI) {
							logMsg("[export-guard] Replaced concealed still frame (t=%.3fs -> %.3fs)", actualSubT, rT)
							workImg, actualSubT = rAI, rT
							replaced = true
							break
						}
					}
					_ = os.Remove(retryPNG)
					if !replaced {
						syncAI = false
						useAI = false
						actualSubT = t
					}
				} else {
					workImg = aiImg
				}
			} else {
				syncAI = false
				useAI = false
				actualSubT = t
			}
		}
		burnedAndCroppedSinglePass := false
		aribASS := ""
		nicoASS := ""
		if !syncAI {
			cpuPreset := preset
			if asyncEnhance {
				cpuPreset = "pure"
			}
			chainCPU := buildStillFilterChainWithMethod(cpuPreset, deint, targetW, targetH, false, cpuScaleMethod)
			hasCachedLogo := false
			if suppressLogos {
				if regs, ok := GetCachedLogoRegions(channel, dispW, dispH); ok && len(regs) > 0 {
					hasCachedLogo = true
				}
			}
			// Fast single-pass Studio extract + ASS overlay + crop when no logo mask needs in-memory inpainting.
			if (burnSubtitles || hasNico) && !hasCachedLogo {
				var spFilters []string
				if burnSubtitles {
					aribASS = BuildShiftedARIBASS(probe, cfg, t, t, targetW, targetH)
					if aribASS != "" && os.WriteFile(filepath.Join(tmpWorkDir, "sp_arib.ass"), []byte(aribASS), 0644) == nil {
						spFilters = append(spFilters, "ass=sp_arib.ass")
					}
				}
				if hasNico {
					nicoASS = GenerateNicoASS(nicoComments, targetW, targetH, t, t+1.0, 0.85)
					if nicoASS != "" && os.WriteFile(filepath.Join(tmpWorkDir, "sp_nico.ass"), []byte(nicoASS), 0644) == nil {
						spFilters = append(spFilters, "ass=sp_nico.ass")
					}
				}
				if len(spFilters) > 0 {
					spChain := chainCPU + "," + strings.Join(spFilters, ",")
					if scaledCrop != nil {
						spChain += fmt.Sprintf(",crop=%d:%d:%d:%d", scaledCrop.W, scaledCrop.H, scaledCrop.X, scaledCrop.Y)
					}
					if _, spErr := extractFrameToPNGCoreInDir(tmpWorkDir, probe, t, 0.75, spChain, basePNG, false); spErr == nil {
						burnedAndCroppedSinglePass = true
					}
				}
			}
			yuvOK := false
			if !burnedAndCroppedSinglePass && canUseNativeYUVPipe(cpuPreset, probe, targetW, targetH) {
				preChain := buildStillPreScaleFilterChain(cpuPreset, deint)
				if yImg, yT, _, yErr := extractFrameToNRGBAYUVPipeInDirTracked(tmpWorkDir, probe, t, 0.75, preChain, probe.SrcWidth, probe.SrcHeight, targetW, targetH, cpuScaleMethod, burnSubtitles, true); yErr == nil && yImg != nil {
					workImg, rawPNG, actualSubT = yImg, nil, yT
					yuvOK = true
					if isCorruptConcealedFrame(workImg) {
						if cImg, cT, ok := retryCleanStillFrameYUVPipe(tmpWorkDir, probe, t, preChain, probe.SrcWidth, probe.SrcHeight, targetW, targetH, cpuScaleMethod, burnSubtitles); ok {
							logMsg("[export-guard] Replaced concealed still frame (t=%.3fs -> %.3fs)", actualSubT, cT)
							workImg, rawPNG, actualSubT = cImg, nil, cT
						}
					}
				}
			}
			if !yuvOK {
				if !burnedAndCroppedSinglePass {
					if burnSubtitles {
						var exErr error
						actualSubT, exErr = extractFrameToPNGWithPTS(probe, t, 0.75, chainCPU, basePNG)
						if exErr != nil {
							return nil, exErr
						}
					} else if err := extractFrameToPNG(probe, t, 0.75, chainCPU, basePNG); err != nil {
						return nil, err
					}
				}
				rb, rErr := os.ReadFile(basePNG)
				if rErr != nil {
					return nil, rErr
				}
				rawPNG = rb
				needDecode := (!burnedAndCroppedSinglePass && (burnSubtitles || hasNico || cropBox != nil)) || copyClipboard || ext != "png" ||
					!deferMeta || useSceneFn || customTemplateUsesScene(&cfg, folderStructure, nil) || hasCachedLogo
				if needDecode {
					im, _, dErr := image.Decode(bytes.NewReader(rb))
					if dErr != nil {
						return nil, dErr
					}
					workImg = toNRGBA(im)
					if isCorruptConcealedFrame(workImg) {
						retryChain := chainCPU
						if burnedAndCroppedSinglePass {
							var spFilters []string
							if aribASS != "" {
								spFilters = append(spFilters, "ass=sp_arib.ass")
							}
							if nicoASS != "" {
								spFilters = append(spFilters, "ass=sp_nico.ass")
							}
							if len(spFilters) > 0 {
								retryChain = chainCPU + "," + strings.Join(spFilters, ",")
								if scaledCrop != nil {
									retryChain += fmt.Sprintf(",crop=%d:%d:%d:%d", scaledCrop.W, scaledCrop.H, scaledCrop.X, scaledCrop.Y)
								}
							}
						}
						if cImg, cPNG, cT, ok := retryCleanStillFrame(tmpWorkDir, probe, t, retryChain, burnSubtitles && !burnedAndCroppedSinglePass); ok {
							logMsg("[export-guard] Replaced concealed still frame (t=%.3fs -> %.3fs)", actualSubT, cT)
							workImg, rawPNG, actualSubT = cImg, cPNG, cT
						}
					}
				}
			}
		}

		modified := workImg != nil && len(rawPNG) == 0
		if suppressLogos && workImg != nil {
			if regs, ok := GetCachedLogoRegions(channel, dispW, dispH); ok && len(regs) > 0 {
				scaledRegs := scaleLogoRegions(regs, dispW, dispH, targetW, targetH)
				if cleaned, nRemoved := RemoveLogoRegions(workImg, scaledRegs); nRemoved > 0 && cleaned != nil {
					workImg = cleaned
					modified = true
				}
			}
		}
		if !burnedAndCroppedSinglePass {
			if burnSubtitles {
				aribASS = BuildShiftedARIBASS(probe, cfg, actualSubT, actualSubT, targetW, targetH)
			}
			if hasNico {
				nicoASS = GenerateNicoASS(nicoComments, targetW, targetH, actualSubT, actualSubT+1.0, 0.85)
			}
			workImg, rawPNG, modified = burnActiveASSOrDrawtextOnStill(tmpWorkDir, workImg, rawPNG, modified, aribASS, nicoASS, burnSubtitles, targetH, cfg)
			if scaledCrop != nil && workImg != nil {
				workImg = cropImageInMemory(workImg, scaledCrop)
				modified = true
			}
		}

		var decImg image.Image
		outW, outH = targetW, targetH
		if workImg != nil {
			decImg = image.Image(workImg)
			outW, outH = decImg.Bounds().Dx(), decImg.Bounds().Dy()
		} else if pw, ph, ok := pngDimensions(rawPNG); ok {
			outW, outH = pw, ph
		}
		dt := ResolveCaptureDateTime(capturedAt, &t, dur)
		syncPNGMeta := ext == "png" && useEmbed && decImg != nil && !asyncEnhance
		needSceneBeforeWrite := !deferMeta || syncPNGMeta || useSceneFn || customTemplateUsesScene(&cfg, folderStructure, nil)
		var sceneInfo SceneInfo
		var metaVal *StillMetadata
		if needSceneBeforeWrite {
			sceneInfo = AnalyzeStillScene(decImg, cropBox != nil, preset, burnSubtitles, event, "通常カット")
			if useEmbed {
				m := BuildStillMetadata(channel, event, dt, outW, outH, &sceneInfo, sceneNote, userTags, &t, false, "")
				metaVal = &m
			}
		} else {
			sceneInfo = AnalyzeStillScene(nil, cropBox != nil, preset, burnSubtitles, event, "通常カット")
		}
		sceneTok := SanitizeFilename(sceneInfo.CutType)
		if metaVal != nil && metaVal.SceneFilenameTag != "" {
			sceneTok = metaVal.SceneFilenameTag
		}
		fnTag := buildSceneFilenameTag(cfg, folderStructure, event, channel, sceneTok, useSceneFn)
		outPath, err := BuildOutputPath(outDir, ext, channel, event, fnTag, nil, folderStructure, &cfg, sceneTok)
		if err != nil {
			return nil, err
		}
		if modified || len(rawPNG) == 0 {
			rawPNG, err = encodePNGFast(workImg)
			if err != nil {
				return nil, err
			}
		}
		srcPNG := ""
		if ext != "png" {
			srcPNG = filepath.Join(tmpWorkDir, "final_src.png")
			if err := os.WriteFile(srcPNG, rawPNG, 0644); err != nil {
				return nil, err
			}
		}
		var syncMeta *StillMetadata
		if !deferMeta || needSceneBeforeWrite {
			syncMeta = metaVal
		}
		queuedMeta := useEmbed && syncMeta == nil
		stagePrimary := asyncEnhance || queuedMeta
		diskPath := outPath
		if stagePrimary {
			diskPath = withTempPrefix(outPath)
		}
		if err := writeStillOutputFile(diskPath, ext, srcPNG, rawPNG, encArgs, syncMeta); err != nil {
			return nil, err
		}
		if syncMeta == nil && useEmbed {
			_ = os.Chtimes(diskPath, dt, dt)
		}
		primaryPath = outPath
		savedPaths = []string{outPath}

		clipOK := false
		if copyClipboard && decImg != nil {
			clipOK = CopyImageToClipboard(decImg)
		}
		stOut, _ := os.Stat(diskPath)
		var sz int64
		if stOut != nil {
			sz = stOut.Size()
		}
		progDir, epDir := ParseProgramAndEpisode(event, channel)
		cutTags := append([]string{}, sceneInfo.VisualTags...)
		metaText := ""
		capTimeStr := dt.Format("2006-01-02 15:04:05")
		if syncMeta != nil {
			cutTags = syncMeta.CutTags
			metaText = syncMeta.Description
			capTimeStr = syncMeta.DT.Format("2006-01-02 15:04:05")
		}
		res := map[string]any{
			"ok":               true,
			"path":             outPath,
			"paths":            savedPaths,
			"folder":           filepath.Dir(outPath),
			"program":          progDir,
			"episode":          epDir,
			"filename":         filepath.Base(outPath),
			"width":            outW,
			"height":           outH,
			"sizeBytes":        sz,
			"preset":           preset,
			"clipboardCopied":  clipOK,
			"metadataEmbedded": useEmbed,
			"metadataQueued":   queuedMeta,
			"enhanceQueued":    asyncEnhance,
			"metadataText":     metaText,
			"capturedAt":       capTimeStr,
			"sceneTags":        cutTags,
			"sceneCut":         sceneInfo.CutType,
			"elapsedSec":       math.Round(time.Since(t0).Seconds()*1000) / 1000,
			"kind":             "image",
		}
		if stagePrimary {
			res["_stagedPaths"] = []string{outPath}
		}
		if useEmbed {
			tVal := t
			aiJob := AIEnrichJob{
				FilePath:       outPath,
				Ext:            ext,
				Channel:        channel,
				Event:          event,
				DT:             dt,
				Width:          outW,
				Height:         outH,
				CutType:        sceneInfo.CutType,
				SceneNote:      sceneNote,
				BaseVisualTags: append([]string{}, sceneInfo.VisualTags...),
				UserTags:       append([]string{}, userTags...),
				TimeSec:        &tVal,
				StagedTemp:     false,
			}
			if queuedMeta {
				res["_metaJobs"] = []MetaWriteJob{{
					FilePath:      outPath,
					Ext:           ext,
					Channel:       channel,
					Event:         event,
					DT:            dt,
					Width:         outW,
					Height:        outH,
					HasCrop:       cropBox != nil,
					BurnSubtitles: burnSubtitles,
					Preset:        preset,
					SceneNote:     sceneNote,
					UserTags:      append([]string{}, userTags...),
					TimeSec:       &tVal,
					StagedTemp:    stagePrimary,
				}}
			}
			res["_aiJob"] = aiJob
		}
		if asyncEnhance {
			res["_enhanceJob"] = EnhanceJob{
				BaseDir:       baseDir,
				TempDir:       cfg.TempDir,
				SrcTSPath:     probe.Path,
				OwnsTS:        false,
				Probe:         probe,
				TargetT:       t,
				Deint:         deint,
				Preset:         preset,
				UpscaleMethod:  upscaleMethod,
				UpscaleEnabled: upscaleEnabled,
				Ext:            ext,
				Channel:        channel,
				Event:          event,
				EncArgs:        append([]string{}, encArgs...),
				DispW:          dispW,
				DispH:          dispH,
				TargetW:        targetW,
				TargetH:        targetH,
				SuppressLogos:  suppressLogos,
				CropBox:        cropBox,
				AribASS:        aribASS,
				NicoASS:       nicoASS,
				FilePath:      outPath,
				DT:            dt,
				UseEmbed:      useEmbed,
				StagedTemp:    stagePrimary,
			}
		}
		return res, nil
	}

	// Burst or subtitle-burn FFmpeg path
	effFPS := DeintEffectiveFPS(probe.FPS, deint, true)
	preSS := math.Max(0, t-2.0)
	relSS := math.Max(0, t-preSS)
	if burstCount > 1 {
		halfDur := (float64(burstCount-1) / 2.0) / math.Max(1.0, effFPS)
		targetStart := math.Max(0, t-halfDur)
		preSS = math.Max(0, targetStart-2.0)
		relSS = math.Max(0, targetStart-preSS)
	}
	chain := buildStillFilterChainWithMethod(preset, deint, targetW, targetH, false, cpuScaleMethod)
	if suppressLogos {
		if boxes := ResolveCornerLogoBoxes(channel, probe, deint); len(boxes) > 0 {
			scaledBoxes := scaleImageRects(boxes, dispW, dispH, targetW, targetH)
			if dChain := BuildFFmpegDelogoChain(scaledBoxes, targetW, targetH); dChain != "" {
				chain += "," + dChain
			}
		}
	}
	nicoAssFilter := ""
	if hasNico {
		_ = os.MkdirAll(cfg.TempDir, 0755)
		if tmpNicoDir, tErr := os.MkdirTemp(cfg.TempDir, "tvtnico_"); tErr == nil {
			defer os.RemoveAll(tmpNicoDir)
			assTxt := GenerateNicoASS(nicoComments, targetW, targetH, preSS+relSS, preSS+relSS+3.0, 0.85)
			if assTxt != "" {
				assPath := filepath.Join(tmpNicoDir, "nico.ass")
				if os.WriteFile(assPath, []byte(assTxt), 0644) == nil {
					nicoAssFilter = fmt.Sprintf(",ass='%s'", EscapeFFmpegFilterPath(assPath))
				}
			}
		}
	}
	var filterArgs []string
	if burnSubtitles && sSpec != "" {
		fc := fmt.Sprintf("[%s]%s[v];[%s]scale=%d:%d[s];[v][s]overlay=shortest=0:eof_action=pass%s", vSpec, chain, sSpec, targetW, targetH, nicoAssFilter)
		if scaledCrop != nil {
			fc += fmt.Sprintf(",crop=%d:%d:%d:%d", scaledCrop.W, scaledCrop.H, scaledCrop.X, scaledCrop.Y)
		}
		fc += ",format=rgb24[out]"
		filterArgs = []string{"-filter_complex", fc, "-map", "[out]"}
	} else {
		vf := chain + nicoAssFilter
		if scaledCrop != nil {
			vf += fmt.Sprintf(",crop=%d:%d:%d:%d", scaledCrop.W, scaledCrop.H, scaledCrop.X, scaledCrop.Y)
		}
		vf += ",format=rgb24"
		filterArgs = []string{"-map", vSpec, "-vf", vf}
	}

	if burstCount <= 1 {
		sceneTok := "通常カット"
		if burnSubtitles {
			sceneTok = "字幕"
		}
		if len(userTags) > 0 {
			sceneTok = userTags[0]
		}
		sceneTok = SanitizeFilename(sceneTok)
		fnTag := buildSceneFilenameTag(cfg, folderStructure, event, channel, sceneTok, useSceneFn)
		outPath, err := BuildOutputPath(outDir, ext, channel, event, fnTag, nil, folderStructure, &cfg, sceneTok)
		if err != nil {
			return nil, err
		}
		tmpOut := makeTempOutputPath(outPath)
		cleanSingleTmp := true
		defer func() {
			if cleanSingleTmp {
				_ = os.Remove(tmpOut)
			}
		}()
		args := []string{
			"-analyzeduration", "8000000", "-probesize", "10000000",
			"-ss", fmt.Sprintf("%.3f", preSS), "-i", probe.Path, "-ss", fmt.Sprintf("%.3f", relSS),
		}
		args = append(args, filterArgs...)
		args = append(args, "-frames:v", "1", "-an", "-sn")
		args = append(args, encArgs...)
		args = append(args, tmpOut)
		err = runFFmpeg(args...)
		if stOut, sErr := os.Stat(tmpOut); err != nil || sErr != nil || stOut.Size() == 0 {
			_ = os.Remove(tmpOut)
			fbSS := math.Max(0, preSS-1.5)
			if fbSS == preSS && t > 0 {
				fbSS = 0
			}
			fbArgs := []string{
				"-analyzeduration", "8000000", "-probesize", "10000000",
				"-ss", fmt.Sprintf("%.3f", fbSS), "-i", probe.Path,
			}
			fbArgs = append(fbArgs, filterArgs...)
			fbArgs = append(fbArgs, "-frames:v", "1", "-an", "-sn")
			fbArgs = append(fbArgs, encArgs...)
			fbArgs = append(fbArgs, tmpOut)
			if err2 := runFFmpeg(fbArgs...); err2 != nil {
				return nil, err2
			}
		}
		if err := renameWithRetry(tmpOut, withTempPrefix(outPath)); err != nil {
			return nil, err
		}
		cleanSingleTmp = false
		savedPaths = []string{outPath}
		primaryPath = outPath
	} else {
		basePath, err := BuildOutputPath(outDir, ext, channel, event, "burst", nil, folderStructure, &cfg, "")
		if err != nil {
			return nil, err
		}
		stem := strings.TrimSuffix(filepath.Base(basePath), filepath.Ext(basePath))
		pattern := filepath.Join(filepath.Dir(basePath), tempFilePrefix+stem+"_%02d."+ext)
		args := []string{
			"-analyzeduration", "8000000", "-probesize", "10000000",
			"-ss", fmt.Sprintf("%.3f", preSS), "-i", probe.Path, "-ss", fmt.Sprintf("%.3f", relSS),
		}
		args = append(args, filterArgs...)
		args = append(args, "-frames:v", strconv.Itoa(burstCount), "-an", "-sn")
		args = append(args, encArgs...)
		args = append(args, pattern)
		if err := runFFmpeg(args...); err != nil {
			return nil, err
		}
		tmpMatches, _ := filepath.Glob(filepath.Join(filepath.Dir(basePath), tempFilePrefix+stem+"_*."+ext))
		sort.Strings(tmpMatches)
		if len(tmpMatches) == 0 {
			return nil, errors.New("burst export produced no files")
		}
		savedPaths = make([]string, 0, len(tmpMatches))
		for _, m := range tmpMatches {
			savedPaths = append(savedPaths, stripTempPrefix(m))
		}
		primaryPath = savedPaths[len(savedPaths)/2]
	}

	dtBase := ResolveCaptureDateTime(capturedAt, &t, dur)
	metaText := ""
	var allSceneTags []string
	outW, outH = dispW, dispH
	if cropBox != nil {
		outW, outH = cropBox.W, cropBox.H
	}
	var queuedMetaJobs []MetaWriteJob
	queuedMeta := false
	if useEmbed && deferMeta {
		queuedMeta = true
		if ext == "png" {
			if primaryDisk := resolveExistingOutputPath(primaryPath); primaryDisk != "" {
				if rawP, rErr := os.ReadFile(primaryDisk); rErr == nil {
					if pw, ph, ok := pngDimensions(rawP); ok {
						outW, outH = pw, ph
					}
				}
			}
		}
		scBase := AnalyzeStillScene(nil, cropBox != nil, preset, burnSubtitles, event, "通常カット")
		allSceneTags = append([]string{}, scBase.VisualTags...)
		tVal := t
		for _, sp := range savedPaths {
			spDisk := resolveStagedOrFinalPath(sp, true)
			if spDisk != "" {
				_ = os.Chtimes(spDisk, dtBase, dtBase)
			}
			queuedMetaJobs = append(queuedMetaJobs, MetaWriteJob{
				FilePath:      sp,
				Ext:           ext,
				Channel:       channel,
				Event:         event,
				DT:            dtBase,
				Width:         outW,
				Height:        outH,
				HasCrop:       cropBox != nil,
				BurnSubtitles: burnSubtitles,
				Preset:        preset,
				SceneNote:     sceneNote,
				UserTags:      append([]string{}, userTags...),
				TimeSec:       &tVal,
				StagedTemp:    true,
			})
		}
	} else if useEmbed {
		for idx, sp := range savedPaths {
			spDisk := resolveStagedOrFinalPath(sp, true)
			if spDisk == "" {
				continue
			}
			raw, rErr := os.ReadFile(spDisk)
			if rErr != nil {
				_, _, _ = finalizeTempOutput(sp)
				continue
			}
			var decImg image.Image
			if im, _, dErr := image.Decode(bytes.NewReader(raw)); dErr == nil {
				decImg = im
			}
			w, h := dispW, dispH
			if decImg != nil {
				w, h = decImg.Bounds().Dx(), decImg.Bounds().Dy()
			}
			scInfo := AnalyzeStillScene(decImg, cropBox != nil, preset, burnSubtitles, event, "通常カット")
			m := BuildStillMetadata(channel, event, dtBase, w, h, &scInfo, sceneNote, userTags, &t, false, "")
			if idx == len(savedPaths)/2 || metaText == "" {
				metaText = m.Description
				allSceneTags = append([]string{}, m.CutTags...)
				outW, outH = w, h
			}
			var embedded []byte
			switch ext {
			case "png":
				embedded = EmbedPNGMetadata(raw, m)
			case "jpg", "jpeg":
				embedded = EmbedJPEGMetadata(raw, m)
			case "webp":
				embedded = EmbedWebPMetadata(raw, m)
			}
			if len(embedded) > 0 {
				if atomicWriteFile(spDisk, embedded, 0644) == nil {
					_ = os.Chtimes(spDisk, m.DT, m.DT)
				}
			} else {
				_ = EmbedMetadataOnFile(spDisk, ext, m)
			}
			_, _, _ = finalizeTempOutput(sp)
		}
	} else {
		if primaryDisk := resolveStagedOrFinalPath(primaryPath, true); primaryDisk != "" {
			if rawP, rErr := os.ReadFile(primaryDisk); rErr == nil {
				if im, _, dErr := image.Decode(bytes.NewReader(rawP)); dErr == nil {
					outW, outH = im.Bounds().Dx(), im.Bounds().Dy()
				}
			}
		}
		for _, sp := range savedPaths {
			_, _, _ = finalizeTempOutput(sp)
		}
	}
	primaryDisk := resolveExistingOutputPath(primaryPath)
	clipOK := false
	if copyClipboard && primaryDisk != "" {
		clipOK = CopyImageFileToClipboard(primaryDisk)
	}
	progDir, epDir := ParseProgramAndEpisode(event, channel)
	res := map[string]any{
		"ok":               true,
		"path":             primaryPath,
		"paths":            savedPaths,
		"folder":           filepath.Dir(primaryPath),
		"program":          progDir,
		"episode":          epDir,
		"filename":         filepath.Base(primaryPath),
		"width":            outW,
		"height":           outH,
		"sizeBytes":        fileSizeOrZero(primaryDisk),
		"clipboardCopied":  clipOK,
		"metadataEmbedded": useEmbed,
		"metadataQueued":   queuedMeta,
		"enhanceQueued":    asyncEnhance,
		"metadataText":     metaText,
		"capturedAt":       dtBase.Format("2006-01-02 15:04:05"),
		"sceneTags":        allSceneTags,
		"sceneCut":         "通常カット",
		"elapsedSec":       math.Round(time.Since(t0).Seconds()*1000) / 1000,
		"kind":             "image",
	}
	if queuedMeta {
		res["_stagedPaths"] = append([]string(nil), savedPaths...)
	}
	if len(queuedMetaJobs) > 0 {
		res["_metaJobs"] = queuedMetaJobs
	}
	if useEmbed && burstCount <= 1 {
		tVal := t
		scInfo := AnalyzeStillScene(nil, cropBox != nil, preset, burnSubtitles, event, "通常カット")
		res["_aiJob"] = AIEnrichJob{
			FilePath:       primaryPath,
			Ext:            ext,
			Channel:        channel,
			Event:          event,
			DT:             dtBase,
			Width:          outW,
			Height:         outH,
			CutType:        scInfo.CutType,
			SceneNote:      sceneNote,
			BaseVisualTags: append([]string{}, scInfo.VisualTags...),
			UserTags:       append([]string{}, userTags...),
			TimeSec:        &tVal,
			StagedTemp:     false,
		}
	}
	return res, nil
}

func subsampleFrames(frames []string, srcFPS, dstFPS int) []string {
	if dstFPS >= srcFPS || len(frames) <= 2 {
		return frames
	}
	cnt := int(math.Round(float64(len(frames)) * float64(dstFPS) / float64(srcFPS)))
	if cnt < 2 {
		cnt = 2
	}
	if cnt >= len(frames) {
		return frames
	}
	out := make([]string, 0, cnt)
	lastIdx := -1
	for i := 0; i < cnt; i++ {
		idx := int(math.Round(float64(i) * float64(len(frames)-1) / float64(cnt-1)))
		if idx > lastIdx {
			out = append(out, frames[idx])
			lastIdx = idx
		}
	}
	return out
}

func enforceXGIFLimits(frames []string, fps, targetW, targetH int, boomerang bool, maxSizeMB float64, xCompat bool) ([]string, int, int, int, int, float64) {
	calcOutFrames := func(n int) int {
		if boomerang && n > 2 {
			return 2*n - 2
		}
		return n
	}
	if !xCompat || len(frames) == 0 {
		return frames, fps, targetW, targetH, calcOutFrames(len(frames)), maxSizeMB
	}

	// Standard animated GIF compatibility rules:
	// - Max dimensions: 1280x1080 (keep aspect ratio & even pixels)
	// - Max frames: 350 total output frames
	// - Max pixels: 300M total pixels (use 290M for safety margin)
	// - Max file size: 15 MB (use 14.8 MB target for headroom)
	// - Max rate: 50 fps
	adjW := targetW
	adjH := targetH
	if adjW > 1280 {
		adjH = max(2, (int(math.Round(float64(1280)*float64(adjH)/float64(max(1, adjW))))/2)*2)
		adjW = 1280
	}
	if adjH > 1080 {
		adjW = max(120, (int(math.Round(float64(1080)*float64(adjW)/float64(max(1, adjH))))/2)*2)
		adjH = 1080
	}

	adjFPS := min(50, max(1, fps))
	adjFrames := subsampleFrames(frames, fps, adjFPS)
	maxIn := 350
	if boomerang {
		maxIn = 175 // 2*175 - 2 = 348 <= 350
	}
	if len(adjFrames) > maxIn {
		origN := len(adjFrames)
		sampled := make([]string, 0, maxIn)
		lastIdx := -1
		for i := 0; i < maxIn; i++ {
			idx := int(math.Round(float64(i) * float64(origN-1) / float64(maxIn-1)))
			if idx > lastIdx {
				sampled = append(sampled, adjFrames[idx])
				lastIdx = idx
			}
		}
		adjFrames = sampled
		adjFPS = max(1, int(math.Round(float64(adjFPS)*float64(len(adjFrames))/float64(origN))))
	}

	totalOut := calcOutFrames(len(adjFrames))
	const maxTotalPixels int64 = 290_000_000
	if int64(adjW)*int64(adjH)*int64(totalOut) > maxTotalPixels {
		scale := math.Sqrt(float64(maxTotalPixels) / float64(int64(adjW)*int64(adjH)*int64(totalOut)))
		newW := max(120, (int(float64(adjW)*scale)/2)*2)
		newH := max(2, (int(math.Round(float64(newW)*float64(adjH)/float64(max(1, adjW))))/2)*2)
		for int64(newW)*int64(newH)*int64(totalOut) > maxTotalPixels && newW > 120 {
			newW -= 2
			newH = max(2, (int(math.Round(float64(newW)*float64(adjH)/float64(max(1, adjW))))/2)*2)
		}
		adjW, adjH = newW, newH
	}

	effMaxMB := maxSizeMB
	if effMaxMB <= 0 || effMaxMB > 14.8 {
		effMaxMB = 14.8
	}
	return adjFrames, adjFPS, adjW, adjH, totalOut, effMaxMB
}

func runGifskiEncode(gifskiExe string, frames []string, fpsVal, qualityVal, widthVal int, outPath string, boomerang, useExtra bool, lossyQ, motionQ *int) (int64, error) {
	args := []string{
		"--quiet", "--no-sort",
		"-r", strconv.Itoa(max(1, fpsVal)),
		"-Q", strconv.Itoa(max(1, min(100, qualityVal))),
		"-W", strconv.Itoa(max(120, widthVal)),
	}
	if useExtra {
		args = append(args, "--extra")
	}
	if lossyQ != nil {
		args = append(args, "--lossy-quality", strconv.Itoa(max(1, min(100, *lossyQ))))
	}
	if motionQ != nil {
		args = append(args, "--motion-quality", strconv.Itoa(max(1, min(100, *motionQ))))
	}
	if boomerang {
		args = append(args, "--bounce")
	}
	args = append(args, "-o", outPath)
	args = append(args, frames...)
	if err := runCmdArgs(gifskiExe, args...); err != nil {
		return 0, err
	}
	return fileSizeOrZero(outPath), nil
}

type gifCompMeta struct {
	sizeBytes         int64
	originalSizeBytes int64
	compressed        bool
	fitsLimit         bool
	finalWidth        int
	finalFps          int
	finalQuality      int
}

func compressFramesToGifski(gifskiExe string, frames []string, srcFPS, quality, targetW int, outPath string, boomerang bool, compressLevel string, maxSizeMB float64) (gifCompMeta, error) {
	if err := checkFreeDiskSpace(filepath.Dir(outPath), minOutputFreeBytes); err != nil {
		return gifCompMeta{}, err
	}
	tmpOut := makeTempOutputPath(outPath)
	cleanTmp := true
	defer func() {
		if cleanTmp {
			_ = os.Remove(tmpOut)
		}
	}()
	q0 := quality
	var lq0, mq0 *int
	extra0 := true
	switch compressLevel {
	case "high":
		q0 = min(quality, 80)
		lVal, mVal := min(quality, 68), min(quality, 72)
		lq0, mq0 = &lVal, &mVal
		extra0 = false
	case "balanced":
		q0 = min(quality, 90)
		lVal, mVal := min(quality, 85), min(quality, 88)
		lq0, mq0 = &lVal, &mVal
		extra0 = false
	}
	curW, curFPS, curQ := targetW, srcFPS, q0
	sz, err := runGifskiEncode(gifskiExe, frames, curFPS, curQ, curW, tmpOut, boomerang, extra0, lq0, mq0)
	if err != nil {
		return gifCompMeta{}, err
	}
	initSz := sz
	var limitBytes int64
	if maxSizeMB > 0 {
		limitBytes = int64(maxSizeMB * 1000000.0 * 0.985)
	}
	if limitBytes <= 0 || sz <= limitBytes {
		if sz == 0 {
			return gifCompMeta{}, fmt.Errorf("gifski produced empty file: %s", filepath.Base(outPath))
		}
		if err := renameWithRetry(tmpOut, outPath); err != nil {
			return gifCompMeta{}, err
		}
		cleanTmp = false
		return gifCompMeta{
			sizeBytes:         sz,
			originalSizeBytes: initSz,
			compressed:        compressLevel != "none",
			fitsLimit:         limitBytes <= 0 || sz <= limitBytes,
			finalWidth:        curW,
			finalFps:          curFPS,
			finalQuality:      curQ,
		}, nil
	}

	type passCand struct{ fps, w, q, lq, mq int }
	cands := []passCand{
		{srcFPS, targetW, 80, 72, 76},
		{srcFPS, targetW, 66, 56, 62},
		{srcFPS, targetW, 54, 44, 50},
	}
	ratio := float64(sz) / float64(max(1, limitBytes))
	if ratio > 1.8 {
		cands = cands[2:]
	}
	scaleRatio := math.Min(0.82, math.Max(0.42, math.Pow(float64(limitBytes)/float64(max(1, sz)), 0.52)))
	estW := max(320, (int(float64(targetW)*scaleRatio)/2)*2)
	if estW < targetW {
		cands = append(cands, passCand{srcFPS, estW, 68, 58, 64}, passCand{srcFPS, estW, 54, 42, 48})
	}
	lowW := max(240, (min(estW, int(float64(targetW)*0.55))/2)*2)
	cands = append(cands,
		passCand{max(5, min(srcFPS, 15)), min(targetW, estW), 58, 46, 54},
		passCand{max(5, min(srcFPS, 12)), min(targetW, lowW), 52, 40, 46},
		passCand{max(5, min(srcFPS, 10)), min(targetW, max(240, ((lowW*3/4)/2)*2)), 45, 32, 38},
		passCand{max(5, min(srcFPS, 8)), min(targetW, 240), 38, 25, 30},
	)
	for idx, c := range cands {
		if idx >= 7 {
			break
		}
		sub := subsampleFrames(frames, srcFPS, c.fps)
		curFPS, curW, curQ = c.fps, c.w, c.q
		lq, mq := c.lq, c.mq
		sz, err = runGifskiEncode(gifskiExe, sub, curFPS, curQ, curW, tmpOut, boomerang, false, &lq, &mq)
		if err != nil {
			return gifCompMeta{}, err
		}
		if sz <= limitBytes {
			break
		}
	}
	if sz == 0 {
		return gifCompMeta{}, fmt.Errorf("gifski produced empty file: %s", filepath.Base(outPath))
	}
	if err := renameWithRetry(tmpOut, outPath); err != nil {
		return gifCompMeta{}, err
	}
	cleanTmp = false
	return gifCompMeta{
		sizeBytes:         sz,
		originalSizeBytes: initSz,
		compressed:        true,
		fitsLimit:         sz <= limitBytes,
		finalWidth:        curW,
		finalFps:          curFPS,
		finalQuality:      curQ,
	}, nil
}

func stageNumberedPNGs(tmpDir string, framesList []string, prefix string) (string, error) {
	for i, srcP := range framesList {
		dstP := filepath.Join(tmpDir, fmt.Sprintf("%s%06d.png", prefix, i+1))
		if err := os.Link(srcP, dstP); err != nil {
			raw, rErr := os.ReadFile(srcP)
			if rErr != nil {
				return "", rErr
			}
			if wErr := os.WriteFile(dstP, raw, 0644); wErr != nil {
				return "", wErr
			}
		}
	}
	return filepath.Join(tmpDir, prefix+"%06d.png"), nil
}

func compressFramesToFFmpegPalette(tmpDir string, frames []string, srcFPS, targetW int, outPath string, boomerang bool, compressLevel string, maxSizeMB float64) (gifCompMeta, error) {
	if err := checkFreeDiskSpace(filepath.Dir(outPath), minOutputFreeBytes); err != nil {
		return gifCompMeta{}, err
	}
	tmpOut := makeTempOutputPath(outPath)
	cleanTmp := true
	defer func() {
		if cleanTmp {
			_ = os.Remove(tmpOut)
		}
	}()
	bnc := ""
	if boomerang {
		bnc = ",split[f1][f2];[f2]reverse[rev];[f1][rev]concat=n=2:v=1:a=0"
	}
	runPal := func(idxPass, fpsC, wC, colorsC int, ditherC string) (int64, error) {
		sub := subsampleFrames(frames, srcFPS, fpsC)
		pat, err := stageNumberedPNGs(tmpDir, sub, fmt.Sprintf("pal%d_", idxPass))
		if err != nil {
			return 0, err
		}
		fc := fmt.Sprintf("[0:v]scale=%d:-2:flags=lanczos%s,split[a][b];[a]palettegen=max_colors=%d:stats_mode=diff[pal];[b][pal]paletteuse=dither=%s:diff_mode=rectangle[out]", wC, bnc, colorsC, ditherC)
		if err := runFFmpeg("-framerate", strconv.Itoa(fpsC), "-i", pat, "-filter_complex", fc, "-map", "[out]", "-loop", "0", tmpOut); err != nil {
			return 0, err
		}
		sz := fileSizeOrZero(tmpOut)
		if sz == 0 {
			return 0, fmt.Errorf("ffmpeg palette produced empty output for %s", filepath.Base(outPath))
		}
		return sz, nil
	}

	curFPS, curW, curColors, curDither := srcFPS, targetW, 256, "sierra2_4a"
	switch compressLevel {
	case "high":
		curColors, curDither = 128, "bayer:bayer_scale=3"
	case "balanced":
		curColors, curDither = 192, "sierra2_4a"
	}
	sz, err := runPal(0, curFPS, curW, curColors, curDither)
	if err != nil {
		return gifCompMeta{}, err
	}
	initSz := sz
	var limitBytes int64
	if maxSizeMB > 0 {
		limitBytes = int64(maxSizeMB * 1000000.0 * 0.985)
	}
	if limitBytes <= 0 || sz <= limitBytes {
		if err := renameWithRetry(tmpOut, outPath); err != nil {
			return gifCompMeta{}, err
		}
		cleanTmp = false
		return gifCompMeta{sz, initSz, compressLevel != "none", limitBytes <= 0 || sz <= limitBytes, curW, curFPS, curColors}, nil
	}

	scaleRatio := math.Min(0.8, math.Max(0.42, math.Pow(float64(limitBytes)/float64(max(1, sz)), 0.52)))
	estW := max(320, (int(float64(targetW)*scaleRatio)/2)*2)
	lowW := max(240, (min(estW, int(float64(targetW)*0.55))/2)*2)
	type palPass struct {
		fps, w, colors int
		dither         string
	}
	passes := []palPass{
		{srcFPS, targetW, 128, "bayer:bayer_scale=4"},
		{srcFPS, estW, 128, "bayer:bayer_scale=4"},
		{max(5, min(srcFPS, 15)), estW, 96, "bayer:bayer_scale=5"},
		{max(5, min(srcFPS, 12)), lowW, 64, "bayer:bayer_scale=5"},
		{max(5, min(srcFPS, 10)), max(240, ((lowW*3/4)/2)*2), 64, "none"},
		{max(5, min(srcFPS, 8)), 240, 48, "none"},
	}
	for pIdx, p := range passes {
		curFPS, curW, curColors = p.fps, min(targetW, p.w), p.colors
		sz, err = runPal(pIdx+1, curFPS, curW, curColors, p.dither)
		if err != nil {
			return gifCompMeta{}, err
		}
		if sz <= limitBytes {
			break
		}
	}
	if err := renameWithRetry(tmpOut, outPath); err != nil {
		return gifCompMeta{}, err
	}
	cleanTmp = false
	return gifCompMeta{sz, initSz, true, sz <= limitBytes, curW, curFPS, curColors}, nil
}

type GifSegment struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
}

func ExportGIF(
	baseDir string,
	probe MediaProbe,
	cfg StudioConfig,
	channel, event string,
	start, end float64,
	encoder, deint string,
	fps, width, quality int,
	speed float64,
	boomerang bool,
	crop map[string]any,
	burnSubtitles bool,
	outDirOverride, folderStructure string,
	segments []GifSegment,
	compressLevel string,
	maxSizeMB float64,
	capturedAt string,
	xCompatible bool,
) (map[string]any, error) {
	return ExportGIFWithOptions(
		baseDir, probe, cfg, channel, event, start, end,
		encoder, deint, fps, width, quality, speed, boomerang,
		crop, burnSubtitles, cfg.SuppressLogos,
		outDirOverride, folderStructure, segments, compressLevel, maxSizeMB,
		capturedAt, xCompatible, nil,
	)
}

func ExportGIFWithOptions(
	baseDir string,
	probe MediaProbe,
	cfg StudioConfig,
	channel, event string,
	start, end float64,
	encoder, deint string,
	fps, width, quality int,
	speed float64,
	boomerang bool,
	crop map[string]any,
	burnSubtitles, suppressLogos bool,
	outDirOverride, folderStructure string,
	segments []GifSegment,
	compressLevel string,
	maxSizeMB float64,
	capturedAt string,
	xCompatible bool,
	nicoComments []NicoComment,
) (map[string]any, error) {
	return exportGIFInternal(
		baseDir, probe, cfg, channel, event, start, end,
		encoder, deint, fps, width, quality, speed, boomerang, crop,
		burnSubtitles, suppressLogos, outDirOverride, folderStructure,
		segments, compressLevel, maxSizeMB, capturedAt, xCompatible, nicoComments, false,
	)
}

func exportGIFInternal(
	baseDir string,
	probe MediaProbe,
	cfg StudioConfig,
	channel, event string,
	start, end float64,
	encoder, deint string,
	fps, width, quality int,
	speed float64,
	boomerang bool,
	crop map[string]any,
	burnSubtitles, suppressLogos bool,
	outDirOverride, folderStructure string,
	segments []GifSegment,
	compressLevel string,
	maxSizeMB float64,
	capturedAt string,
	xCompatible bool,
	nicoComments []NicoComment,
	deferMeta bool,
) (map[string]any, error) {
	t0 := time.Now()
	if encoder == "" {
		encoder = "gifski"
	}
	if deint == "" {
		deint = "ivtc24"
	}
	dur := math.Max(0.2, probe.Duration)

	var normSegs [][2]float64
	for i, seg := range segments {
		if i >= 20 {
			break
		}
		s0 := math.Max(0, math.Min(dur-0.05, seg.Start))
		e0 := math.Max(s0+0.04, math.Min(dur, seg.End))
		normSegs = append(normSegs, [2]float64{s0, e0})
	}
	if len(normSegs) == 0 {
		s0 := math.Max(0, math.Min(dur-0.1, start))
		e0 := math.Max(s0+0.1, math.Min(dur, end))
		normSegs = [][2]float64{{s0, e0}}
	}
	start, end = normSegs[0][0], normSegs[0][1]

	fps = max(5, min(60, fps))
	width = max(120, min(1920, width))
	quality = max(1, min(100, quality))
	if speed < 0.25 {
		speed = 0.25
	} else if speed > 4.0 {
		speed = 4.0
	}
	if maxSizeMB < 0 {
		maxSizeMB = 0
	}
	if compressLevel != "none" && compressLevel != "balanced" && compressLevel != "high" {
		compressLevel = "balanced"
	}

	dispW, dispH := probe.DisplayWidth, probe.DisplayHeight
	cropBox := NormalizeCrop(crop, dispW, dispH)
	var targetW, targetH int
	if cropBox != nil {
		targetW = min(width, cropBox.W)
		targetH = int(math.Round(float64(targetW)*float64(cropBox.H)/float64(cropBox.W)/2.0)) * 2
	} else {
		targetW = width
		targetH = int(math.Round(float64(targetW)*float64(dispH)/float64(dispW)/2.0)) * 2
	}
	targetW = (targetW / 2) * 2
	targetH = max(2, targetH)

	vSpec := ffmpegStreamSpec(probe, "video")
	deintFlt := BuildFFmpegDeintFilter(deint)
	chain := fmt.Sprintf("%s,zscale=w=%d:h=%d:f=lanczos:matrixin=709:primariesin=709:transferin=709:matrix=709:primaries=709:transfer=709", deintFlt, dispW, dispH)
	if suppressLogos {
		if boxes := ResolveCornerLogoBoxes(channel, probe, deint); len(boxes) > 0 {
			if dChain := BuildFFmpegDelogoChain(boxes, dispW, dispH); dChain != "" {
				chain += "," + dChain
			}
		}
	}
	sampleFps := float64(fps) / speed
	var tailOps []string
	if cropBox != nil {
		tailOps = append(tailOps, fmt.Sprintf("crop=%d:%d:%d:%d", cropBox.W, cropBox.H, cropBox.X, cropBox.Y))
	}
	tailOps = append(tailOps, fmt.Sprintf("fps=%.6f", sampleFps), fmt.Sprintf("zscale=w=%d:h=%d:f=lanczos", targetW, targetH))
	tailStr := "," + strings.Join(tailOps, ",")

	extractSegmentsPNGs := func(tmpDir string) ([]string, error) {
		var all []string
		for si, seg := range normSegs {
			segDur := seg[1] - seg[0]
			pSS := math.Max(0, seg[0]-2.0)
			rSS := math.Max(0, seg[0]-pSS)
			nicoFlt := ""
			if len(nicoComments) > 0 {
				if assTxt := GenerateNicoASS(nicoComments, dispW, dispH, pSS, seg[1], 0.85); assTxt != "" {
					fn := fmt.Sprintf("nico_%02d.ass", si)
					if os.WriteFile(filepath.Join(tmpDir, fn), []byte(assTxt), 0644) == nil {
						nicoFlt = ",ass=" + fn
					}
				}
			}
			aribFlt := ""
			if burnSubtitles {
				if aribASS := BuildShiftedARIBASS(probe, cfg, pSS, seg[1], dispW, dispH); aribASS != "" {
					fn := fmt.Sprintf("arib_%02d.ass", si)
					if os.WriteFile(filepath.Join(tmpDir, fn), []byte(aribASS), 0644) == nil {
						aribFlt = ",ass=" + fn
					}
				}
			}
			segFC := fmt.Sprintf("[%s]%s%s%s%s", vSpec, chain, aribFlt, nicoFlt, tailStr)
			pat := filepath.Join(tmpDir, fmt.Sprintf("seg_%02d_%%05d.png", si))
			if err := runFFmpegInDir(tmpDir,
				"-analyzeduration", "8000000", "-probesize", "10000000",
				"-ss", fmt.Sprintf("%.3f", pSS), "-i", probe.Path, "-ss", fmt.Sprintf("%.3f", rSS),
				"-t", fmt.Sprintf("%.3f", segDur),
				"-filter_complex", segFC+",format=rgb24[out]",
				"-map", "[out]", "-an", "-sn", "-c:v", "png", "-compression_level", "1", pat,
			); err != nil {
				return nil, err
			}
			m, _ := filepath.Glob(filepath.Join(tmpDir, fmt.Sprintf("seg_%02d_*.png", si)))
			sort.Strings(m)
			all = append(all, m...)
		}
		if len(all) == 0 {
			return nil, errors.New("no frames extracted for animation")
		}
		return all, nil
	}

	segPrefix := ""
	if len(normSegs) > 1 {
		segPrefix = fmt.Sprintf("%dseg_", len(normSegs))
	}
	limTag := ""
	if maxSizeMB > 0 {
		limTag = fmt.Sprintf("max%dmb_", int(math.Round(maxSizeMB)))
	}
	outDir := strings.TrimSpace(outDirOverride)
	if outDir == "" {
		outDir = cfg.GifOutputDir
	}
	gifskiExe := filepath.Join(baseDir, "Tools", "gifski.exe")
	compMeta := gifCompMeta{finalWidth: targetW, finalFps: fps, finalQuality: quality, fitsLimit: true}
	var outPath string
	var err error
	effMaxSizeMB := maxSizeMB
	outFrameCount := 0

	_ = os.MkdirAll(cfg.TempDir, 0755)
	switch encoder {
	case "gifski":
		if _, stErr := os.Stat(gifskiExe); stErr != nil {
			return nil, fmt.Errorf("gifski.exe not found at %s", gifskiExe)
		}
		tmpDir, tErr := os.MkdirTemp(cfg.TempDir, "tvtgif_")
		if tErr != nil {
			return nil, tErr
		}
		defer os.RemoveAll(tmpDir)
		frames, eErr := extractSegmentsPNGs(tmpDir)
		if eErr != nil {
			return nil, eErr
		}
		var adjFPS, adjW int
		frames, adjFPS, adjW, targetH, outFrameCount, effMaxSizeMB = enforceXGIFLimits(frames, fps, targetW, targetH, boomerang, maxSizeMB, xCompatible)
		targetW = adjW
		if effMaxSizeMB > 0 {
			limTag = fmt.Sprintf("max%dmb_", int(math.Round(effMaxSizeMB)))
		}
		outPath, err = BuildOutputPath(outDir, "gif", channel, event, fmt.Sprintf("%s%s%dfps", segPrefix, limTag, adjFPS), nil, folderStructure, &cfg, "")
		if err != nil {
			return nil, err
		}
		writeTarget := outPath
		if cfg.EmbedSearchMetadata {
			writeTarget = withTempPrefix(outPath)
		}
		compMeta, err = compressFramesToGifski(gifskiExe, frames, adjFPS, quality, targetW, writeTarget, boomerang, compressLevel, effMaxSizeMB)
		if err != nil {
			return nil, err
		}
	case "ffmpeg_palette":
		tmpDir, tErr := os.MkdirTemp(cfg.TempDir, "tvtpal_")
		if tErr != nil {
			return nil, tErr
		}
		defer os.RemoveAll(tmpDir)
		frames, eErr := extractSegmentsPNGs(tmpDir)
		if eErr != nil {
			return nil, eErr
		}
		var adjFPS, adjW int
		frames, adjFPS, adjW, targetH, outFrameCount, effMaxSizeMB = enforceXGIFLimits(frames, fps, targetW, targetH, boomerang, maxSizeMB, xCompatible)
		targetW = adjW
		if effMaxSizeMB > 0 {
			limTag = fmt.Sprintf("max%dmb_", int(math.Round(effMaxSizeMB)))
		}
		outPath, err = BuildOutputPath(outDir, "gif", channel, event, fmt.Sprintf("pal_%s%s%dfps", segPrefix, limTag, adjFPS), nil, folderStructure, &cfg, "")
		if err != nil {
			return nil, err
		}
		writeTarget := outPath
		if cfg.EmbedSearchMetadata {
			writeTarget = withTempPrefix(outPath)
		}
		compMeta, err = compressFramesToFFmpegPalette(tmpDir, frames, adjFPS, targetW, writeTarget, boomerang, compressLevel, effMaxSizeMB)
		if err != nil {
			return nil, err
		}
	case "webp_anim":
		outPath, err = BuildOutputPath(outDir, "webp", channel, event, fmt.Sprintf("anim_%s%s%dfps", segPrefix, limTag, fps), nil, folderStructure, &cfg, "")
		if err != nil {
			return nil, err
		}
		writeTarget := outPath
		if cfg.EmbedSearchMetadata {
			writeTarget = withTempPrefix(outPath)
		}
		if err := checkFreeDiskSpace(filepath.Dir(outPath), minOutputFreeBytes); err != nil {
			return nil, err
		}
		tmpOut := makeTempOutputPath(outPath)
		cleanWebpTmp := true
		defer func() {
			if cleanWebpTmp {
				_ = os.Remove(tmpOut)
			}
		}()
		tmpDir, tErr := os.MkdirTemp(cfg.TempDir, "tvtwebp_")
		if tErr != nil {
			return nil, tErr
		}
		defer os.RemoveAll(tmpDir)
		frames, eErr := extractSegmentsPNGs(tmpDir)
		if eErr != nil {
			return nil, eErr
		}
		bncFmt := "[0:v]scale=%d:-2:flags=lanczos,format=yuva420p[out]"
		if boomerang {
			bncFmt = "[0:v]scale=%d:-2:flags=lanczos,split[f1][f2];[f2]reverse[rev];[f1][rev]concat=n=2:v=1:a=0,format=yuva420p[out]"
		}
		var limitBytes int64
		if maxSizeMB > 0 {
			limitBytes = int64(maxSizeMB * 1000000.0 * 0.985)
		}
		q0 := quality
		if compressLevel == "high" {
			q0 = min(quality, 82)
		}
		type wAttempt struct{ fps, w, q int }
		attempts := []wAttempt{{fps, targetW, q0}}
		if limitBytes > 0 {
			attempts = append(attempts,
				wAttempt{fps, targetW, 72},
				wAttempt{fps, max(360, ((targetW*3/4)/2)*2), 62},
				wAttempt{max(5, min(fps, 15)), 480, 52},
				wAttempt{max(5, min(fps, 10)), 320, 42},
			)
		}
		curW, curFPS, curQ := targetW, fps, q0
		var initSz, finalSz int64
		for ai, at := range attempts {
			sub := subsampleFrames(frames, fps, at.fps)
			pat, sErr := stageNumberedPNGs(tmpDir, sub, fmt.Sprintf("w%d_", ai))
			if sErr != nil {
				return nil, sErr
			}
			if rErr := runFFmpeg("-framerate", strconv.Itoa(at.fps), "-i", pat, "-filter_complex", fmt.Sprintf(bncFmt, at.w), "-map", "[out]", "-c:v", "libwebp_anim", "-quality", strconv.Itoa(at.q), "-compression_level", "4", "-loop", "0", tmpOut); rErr != nil {
				return nil, rErr
			}
			sz := fileSizeOrZero(tmpOut)
			if ai == 0 {
				initSz = sz
			}
			curFPS, curW, curQ = at.fps, at.w, at.q
			finalSz = sz
			if limitBytes <= 0 || sz <= limitBytes {
				break
			}
		}
		if finalSz == 0 {
			return nil, fmt.Errorf("webp animation produced empty file: %s", filepath.Base(outPath))
		}
		if err := renameWithRetry(tmpOut, writeTarget); err != nil {
			return nil, err
		}
		cleanWebpTmp = false
		compMeta = gifCompMeta{finalSz, initSz, finalSz < initSz || compressLevel == "high", limitBytes <= 0 || finalSz <= limitBytes, curW, curFPS, curQ}
	case "apng":
		outPath, err = BuildOutputPath(outDir, "png", channel, event, fmt.Sprintf("apng_%s%s%dfps", segPrefix, limTag, fps), nil, folderStructure, &cfg, "")
		if err != nil {
			return nil, err
		}
		writeTarget := outPath
		if cfg.EmbedSearchMetadata {
			writeTarget = withTempPrefix(outPath)
		}
		if err := checkFreeDiskSpace(filepath.Dir(outPath), minOutputFreeBytes); err != nil {
			return nil, err
		}
		tmpOut := makeTempOutputPath(outPath)
		cleanApngTmp := true
		defer func() {
			if cleanApngTmp {
				_ = os.Remove(tmpOut)
			}
		}()
		tmpDir, tErr := os.MkdirTemp(cfg.TempDir, "tvtapng_")
		if tErr != nil {
			return nil, tErr
		}
		defer os.RemoveAll(tmpDir)
		frames, eErr := extractSegmentsPNGs(tmpDir)
		if eErr != nil {
			return nil, eErr
		}
		pat, sErr := stageNumberedPNGs(tmpDir, frames, "seq_")
		if sErr != nil {
			return nil, sErr
		}
		fc := "[0:v]format=rgb24[out]"
		if boomerang {
			fc = "[0:v]split[f1][f2];[f2]reverse[rev];[f1][rev]concat=n=2:v=1:a=0,format=rgb24[out]"
		}
		if err := runFFmpeg("-framerate", strconv.Itoa(fps), "-i", pat, "-filter_complex", fc, "-map", "[out]", "-f", "apng", "-plays", "0", tmpOut); err != nil {
			return nil, err
		}
		apngSz := fileSizeOrZero(tmpOut)
		if apngSz == 0 {
			return nil, fmt.Errorf("apng produced empty file: %s", filepath.Base(outPath))
		}
		if err := renameWithRetry(tmpOut, writeTarget); err != nil {
			return nil, err
		}
		cleanApngTmp = false
		compMeta.sizeBytes = apngSz
		compMeta.originalSizeBytes = apngSz
		if maxSizeMB > 0 {
			compMeta.fitsLimit = apngSz <= int64(maxSizeMB*1000000.0*0.985)
		}
	default:
		return nil, fmt.Errorf("unknown encoder: %s", encoder)
	}

	finalW := compMeta.finalWidth
	finalH := int(math.Round(float64(finalW)*float64(targetH)/float64(max(1, targetW))/2.0)) * 2
	outExt := strings.ToLower(strings.TrimPrefix(filepath.Ext(outPath), "."))
	dtAnim := ResolveCaptureDateTime(capturedAt, &start, dur)
	progDir, epDir := ParseProgramAndEpisode(event, channel)
	animTag := "GIFアニメ"
	if outExt == "webp" {
		animTag = "WebPアニメ"
	} else if outExt == "png" {
		animTag = "APNGアニメ"
	}
	animTags := []string{animTag}
	if burnSubtitles || strings.Contains(event, "[字]") {
		animTags = append(animTags, "字幕あり")
	}
	metaAnim := BuildStillMetadata(channel, event, dtAnim, finalW, finalH, nil, "", animTags, nil, false, fmt.Sprintf("%.2fs-%.2fs (%d区間)", start, end, len(normSegs)))
	var animMetaJobs []MetaWriteJob
	animMetaQueued := false
	needMeta := cfg.EmbedSearchMetadata && (outExt == "gif" || outExt == "webp" || outExt == "png")
	if needMeta {
		writeTarget := withTempPrefix(outPath)
		if deferMeta {
			mCopy := metaAnim
			animMetaJobs = []MetaWriteJob{{
				FilePath:      outPath,
				Ext:           outExt,
				Prebuilt:      &mCopy,
				GIFIncludeXMP: !xCompatible,
				StagedTemp:    true,
			}}
			animMetaQueued = true
		} else {
			if outExt == "gif" {
				_ = EmbedGIFMetadataWithOptions(writeTarget, metaAnim, !xCompatible)
			} else {
				_ = EmbedMetadataOnFile(writeTarget, outExt, metaAnim)
			}
			_, _, _ = finalizeTempOutput(outPath)
		}
	}
	finalSz := fileSizeOrZero(resolveExistingOutputPath(outPath))
	origSz := compMeta.originalSizeBytes
	if origSz == 0 {
		origSz = finalSz
	}
	effDur := float64(outFrameCount) / float64(max(1, compMeta.finalFps))
	res := map[string]any{
		"ok":                true,
		"path":              outPath,
		"folder":            filepath.Dir(outPath),
		"program":           progDir,
		"episode":           epDir,
		"filename":          filepath.Base(outPath),
		"width":             finalW,
		"height":            finalH,
		"durationSec":       math.Round(effDur*1000) / 1000,
		"capturedAt":        dtAnim.Format("2006-01-02 15:04:05"),
		"metadataQueued":    animMetaQueued,
		"metadataText":      metaAnim.Description,
		"sceneTags":         metaAnim.CutTags,
		"sizeBytes":         finalSz,
		"originalSizeBytes": origSz,
		"compressed":        compMeta.compressed,
		"fitsLimit":         compMeta.fitsLimit,
		"maxSizeMB":         effMaxSizeMB,
		"xCompatible":       xCompatible,
		"frameCount":        outFrameCount,
		"finalWidth":        finalW,
		"finalFps":          compMeta.finalFps,
		"finalQuality":      compMeta.finalQuality,
		"segmentCount":      len(normSegs),
		"elapsedSec":        math.Round(time.Since(t0).Seconds()*1000) / 1000,
		"kind":              "image",
		"isAnimated":        true,
	}
	if len(animMetaJobs) > 0 {
		res["_metaJobs"] = animMetaJobs
		res["_stagedPaths"] = []string{outPath}
	}
	return res, nil
}

func CompressExistingGIF(baseDir, srcPath string, cfg StudioConfig, maxSizeMB float64, compressLevel string, xCompatible bool) (map[string]any, error) {
	t0 := time.Now()
	srcDisk := resolveExistingOutputPath(srcPath)
	if srcDisk == "" {
		_, err := os.Stat(srcPath)
		return nil, err
	}
	st, err := os.Stat(srcDisk)
	if err != nil {
		return nil, err
	}
	origSize := st.Size()

	srcW, srcH, srcFPS := 720, 406, 20
	if p, pErr := ProbeMedia(srcDisk, 0, 0); pErr == nil {
		if p.DisplayWidth > 0 {
			srcW = p.DisplayWidth
		}
		if p.DisplayHeight > 0 {
			srcH = p.DisplayHeight
		}
		if p.FPS >= 5 && p.FPS <= 50 {
			srcFPS = int(math.Round(p.FPS))
		}
	}

	tagMB := "compressed"
	if maxSizeMB > 0 {
		tagMB = fmt.Sprintf("max%dmb", int(math.Round(maxSizeMB)))
	}
	cleanSrc := stripTempPrefix(srcPath)
	stem := strings.TrimSuffix(filepath.Base(cleanSrc), filepath.Ext(cleanSrc))
	dir := filepath.Dir(cleanSrc)
	outPath := filepath.Join(dir, fmt.Sprintf("%s_%s.gif", stem, tagMB))
	idx := 2
	for {
		_, errFinal := os.Stat(outPath)
		_, errTmp := os.Stat(withTempPrefix(outPath))
		if os.IsNotExist(errFinal) && os.IsNotExist(errTmp) {
			break
		}
		outPath = filepath.Join(dir, fmt.Sprintf("%s_%s_%d.gif", stem, tagMB, idx))
		idx++
	}

	_ = os.MkdirAll(cfg.TempDir, 0755)
	tmpDir, err := os.MkdirTemp(cfg.TempDir, "tvtgifcmp_")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	if err := runFFmpeg("-i", srcDisk, "-vsync", "0", filepath.Join(tmpDir, "f_%05d.png")); err != nil {
		return nil, err
	}
	frames, _ := filepath.Glob(filepath.Join(tmpDir, "f_*.png"))
	sort.Strings(frames)
	if len(frames) == 0 {
		return nil, errors.New("could not extract frames from source GIF")
	}

	adjFrames, adjFPS, adjW, adjH, outFrames, effMaxMB := enforceXGIFLimits(frames, srcFPS, srcW, srcH, false, maxSizeMB, xCompatible)
	gifskiExe := filepath.Join(baseDir, "Tools", "gifski.exe")
	writeTarget := outPath
	if cfg.EmbedSearchMetadata {
		writeTarget = withTempPrefix(outPath)
	}
	var meta gifCompMeta
	if _, err := os.Stat(gifskiExe); err == nil {
		meta, err = compressFramesToGifski(gifskiExe, adjFrames, adjFPS, 88, adjW, writeTarget, false, compressLevel, effMaxMB)
	} else {
		meta, err = compressFramesToFFmpegPalette(tmpDir, adjFrames, adjFPS, adjW, writeTarget, false, compressLevel, effMaxMB)
	}
	if err != nil {
		return nil, err
	}
	if cfg.EmbedSearchMetadata {
		_ = CopyGIFMetadataWithOptions(srcDisk, writeTarget, !xCompatible)
		_, _, _ = finalizeTempOutput(outPath)
	}
	finalW := meta.finalWidth
	finalH := int(math.Round(float64(finalW)*float64(adjH)/float64(max(1, adjW))/2.0)) * 2
	return map[string]any{
		"ok":                true,
		"path":              outPath,
		"folder":            filepath.Dir(outPath),
		"filename":          filepath.Base(outPath),
		"width":             finalW,
		"height":            finalH,
		"sizeBytes":         fileSizeOrZero(resolveExistingOutputPath(outPath)),
		"originalSizeBytes": origSize,
		"compressed":        true,
		"fitsLimit":         meta.fitsLimit,
		"maxSizeMB":         effMaxMB,
		"xCompatible":       xCompatible,
		"frameCount":        outFrames,
		"finalWidth":        finalW,
		"finalFps":          meta.finalFps,
		"finalQuality":      meta.finalQuality,
		"elapsedSec":        math.Round(time.Since(t0).Seconds()*1000) / 1000,
		"kind":              "image",
		"isAnimated":        true,
	}, nil
}

func ExportClip(
	probe MediaProbe,
	cfg StudioConfig,
	channel, event string,
	start, end float64,
	preset string,
	crop map[string]any,
	burnSubtitles bool,
	cq int,
	outDirOverride, folderStructure string,
) (map[string]any, error) {
	return ExportClipWithMeta(probe, cfg, channel, event, start, end, preset, crop, burnSubtitles, cq, outDirOverride, folderStructure, "", "", "", nil)
}

func ExportClipWithMeta(
	probe MediaProbe,
	cfg StudioConfig,
	channel, event string,
	start, end float64,
	preset string,
	crop map[string]any,
	burnSubtitles bool,
	cq int,
	outDirOverride, folderStructure, capturedAt, dialogue, sceneNote string,
	sceneTagsList []string,
) (map[string]any, error) {
	return ExportClipWithFullOptions(
		probe, cfg, channel, event, start, end, preset, crop,
		burnSubtitles, cfg.SuppressLogos, cq, outDirOverride, folderStructure,
		capturedAt, dialogue, sceneNote, sceneTagsList, nil,
	)
}

func ExportClipWithFullOptions(
	probe MediaProbe,
	cfg StudioConfig,
	channel, event string,
	start, end float64,
	preset string,
	crop map[string]any,
	burnSubtitles, suppressLogos bool,
	cq int,
	outDirOverride, folderStructure, capturedAt, dialogue, sceneNote string,
	sceneTagsList []string,
	nicoComments []NicoComment,
) (map[string]any, error) {
	t0 := time.Now()
	if preset == "" {
		preset = "nvenc_h264_60"
	}
	dur := math.Max(0.2, probe.Duration)
	start = math.Max(0, math.Min(dur-0.1, start))
	end = math.Max(start+0.1, math.Min(dur, end))
	clipDur := end - start
	cq = max(10, min(35, cq))

	dispW, dispH := probe.DisplayWidth, probe.DisplayHeight
	outW, outH := dispW, dispH
	cropBox := NormalizeCrop(crop, dispW, dispH)
	outDir := strings.TrimSpace(outDirOverride)
	if outDir == "" {
		outDir = cfg.ClipOutputDir
	}
	vSpec := ffmpegStreamSpec(probe, "video")
	aSpec := ""
	if probe.AudioStreamIndex != nil || probe.AudioPID > 0 {
		aSpec = ffmpegStreamSpec(probe, "audio")
	}
	sSpec := ""
	if probe.SubtitleStreamIndex != nil || probe.SubtitlePID > 0 {
		sSpec = ffmpegStreamSpec(probe, "subtitle")
	}

	progDir, epDir := ParseProgramAndEpisode(event, channel)
	dtClip := ResolveCaptureDateTime(capturedAt, &start, dur)
	clipNote := strings.TrimSpace(sceneNote)
	if dlg := strings.TrimSpace(dialogue); dlg != "" {
		if clipNote != "" {
			clipNote += " / セリフ: " + dlg
		} else {
			clipNote = "セリフ: " + dlg
		}
	}
	metaClip := BuildStillMetadata(channel, event, dtClip, outW, outH, nil, clipNote, append([]string{"動画切り出し"}, sceneTagsList...), nil, false, fmt.Sprintf("%.2fs-%.2fs", start, end))
	var mp4MetaArgs []string
	if preset != "lossless_ts" && cfg.EmbedSearchMetadata {
		mp4MetaArgs = []string{
			"-metadata", "title=" + metaClip.Title,
			"-metadata", "comment=" + metaClip.Description,
			"-metadata", "description=" + metaClip.Description,
			"-metadata", "creation_time=" + dtClip.UTC().Format(time.RFC3339),
		}
	}
	if preset == "lossless_ts" {
		outPath, err := BuildOutputPath(outDir, "ts", channel, event, "cut", nil, folderStructure, &cfg, "")
		if err != nil {
			return nil, err
		}
		if err := checkFreeDiskSpace(filepath.Dir(outPath), minOutputFreeBytes); err != nil {
			return nil, err
		}
		tmpOut := makeTempOutputPath(outPath)
		cleanTSTmp := true
		defer func() {
			if cleanTSTmp {
				_ = os.Remove(tmpOut)
			}
		}()
		var maps []string
		if probe.ProgramID > 0 {
			maps = []string{"-map", fmt.Sprintf("0:p:%d", probe.ProgramID)}
		} else {
			maps = []string{"-map", vSpec}
			if aSpec != "" {
				maps = append(maps, "-map", aSpec)
			}
			if sSpec != "" {
				maps = append(maps, "-map", sSpec)
			}
		}
		args := []string{"-analyzeduration", "8000000", "-probesize", "10000000", "-ss", fmt.Sprintf("%.3f", start), "-t", fmt.Sprintf("%.3f", clipDur), "-i", probe.Path}
		args = append(args, maps...)
		args = append(args, "-ignore_unknown", "-c", "copy", "-mpegts_copyts", "1", tmpOut)
		if err := runFFmpeg(args...); err != nil {
			return nil, err
		}
		tsSz := fileSizeOrZero(tmpOut)
		if tsSz == 0 {
			return nil, fmt.Errorf("ffmpeg produced empty TS output for %s", filepath.Base(outPath))
		}
		if err := renameWithRetry(tmpOut, outPath); err != nil {
			return nil, err
		}
		cleanTSTmp = false
		return map[string]any{
			"ok":           true,
			"path":         outPath,
			"folder":       filepath.Dir(outPath),
			"program":      progDir,
			"episode":      epDir,
			"filename":     filepath.Base(outPath),
			"width":        dispW,
			"height":       dispH,
			"durationSec":  math.Round(clipDur*1000) / 1000,
			"capturedAt":   dtClip.Format("2006-01-02 15:04:05"),
			"metadataText": metaClip.Description,
			"sceneTags":    metaClip.CutTags,
			"sizeBytes":    tsSz,
			"elapsedSec":   math.Round(time.Since(t0).Seconds()*1000) / 1000,
			"kind":         "ts",
		}, nil
	}

	outPath, err := BuildOutputPath(outDir, "mp4", channel, event, strings.ReplaceAll(preset, "nvenc_", ""), nil, folderStructure, &cfg, "")
	if err != nil {
		return nil, err
	}
	if err := checkFreeDiskSpace(filepath.Dir(outPath), minOutputFreeBytes); err != nil {
		return nil, err
	}
	tmpOut := makeTempOutputPath(outPath)
	cleanMP4Tmp := true
	defer func() {
		if cleanMP4Tmp {
			_ = os.Remove(tmpOut)
		}
	}()
	preSS := math.Max(0, start-2.0)
	relSS := math.Max(0, start-preSS)
	hasNico := len(nicoComments) > 0
	var logoBoxes []image.Rectangle
	if suppressLogos {
		logoBoxes = ResolveCornerLogoBoxes(channel, probe, "bwdif30")
	}
	canCudaFull := (preset == "nvenc_h264_60" || preset == "nvenc_hevc_60") &&
		probe.Codec == "mpeg2video" && cropBox == nil && !(burnSubtitles && sSpec != "") && len(logoBoxes) == 0 && !hasNico
	colorTags := []string{"-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709"}
	audioArgs := []string{"-an"}
	if aSpec != "" {
		audioArgs = []string{"-map", aSpec, "-c:a", "aac", "-b:a", "256k", "-ac", "2"}
	}

	if canCudaFull {
		vcodec := "h264_nvenc"
		if preset == "nvenc_hevc_60" {
			vcodec = "hevc_nvenc"
		}
		args := []string{
			"-analyzeduration", "8000000", "-probesize", "10000000",
			"-hwaccel", "cuda", "-hwaccel_output_format", "cuda", "-c:v", "mpeg2_cuvid",
			"-ss", fmt.Sprintf("%.3f", preSS), "-i", probe.Path, "-ss", fmt.Sprintf("%.3f", relSS), "-t", fmt.Sprintf("%.3f", clipDur),
			"-map", vSpec,
			"-vf", fmt.Sprintf("bwdif_cuda=mode=send_field,scale_cuda=%d:%d:interp_algo=bicubic", dispW, dispH),
			"-c:v", vcodec, "-preset", "p5", "-tune", "hq", "-rc", "vbr", "-cq", strconv.Itoa(cq), "-b:v", "0", "-spatial-aq", "1", "-temporal-aq", "1",
		}
		args = append(args, colorTags...)
		args = append(args, audioArgs...)
		args = append(args, mp4MetaArgs...)
		args = append(args, "-movflags", "+faststart", tmpOut)
		if err := runFFmpeg(args...); err != nil {
			return nil, err
		}
	} else {
		deintFlt := "bwdif=mode=send_field:parity=auto:deint=all"
		vEnc := []string{"-c:v", "h264_nvenc", "-preset", "p5", "-tune", "hq", "-rc", "vbr", "-cq", strconv.Itoa(cq), "-b:v", "0", "-spatial-aq", "1", "-temporal-aq", "1"}
		pix := "nv12"
		scaleW, scaleH := dispW, dispH

		switch preset {
		case "nvenc_h264_24":
			deintFlt = "fieldmatch=order=auto:combmatch=full,decimate"
			vEnc = []string{"-c:v", "h264_nvenc", "-preset", "p5", "-tune", "hq", "-rc", "vbr", "-cq", strconv.Itoa(cq), "-b:v", "0", "-spatial-aq", "1"}
		case "nvenc_hevc_60":
			vEnc = []string{"-c:v", "hevc_nvenc", "-preset", "p5", "-tune", "hq", "-rc", "vbr", "-cq", strconv.Itoa(cq), "-b:v", "0", "-spatial-aq", "1", "-temporal-aq", "1"}
		case "x264_hq":
			vEnc = []string{"-c:v", "libx264", "-preset", "medium", "-crf", strconv.Itoa(max(14, cq-1))}
			pix = "yuv420p"
		case "sns_mp4":
			deintFlt = "bwdif=mode=send_frame:parity=auto:deint=all"
			vEnc = []string{"-c:v", "h264_nvenc", "-preset", "p5", "-rc", "vbr", "-cq", strconv.Itoa(max(20, cq+4)), "-b:v", "0"}
			scaleW = 1280
			scaleH = int(math.Round(1280.0*float64(dispH)/float64(dispW)/2.0)) * 2
			if aSpec != "" {
				audioArgs = []string{"-map", aSpec, "-c:a", "aac", "-b:a", "192k", "-ac", "2"}
			}
		}
		chain := fmt.Sprintf("%s,zscale=w=%d:h=%d:f=lanczos:matrixin=709:primariesin=709:transferin=709:matrix=709:primaries=709:transfer=709", deintFlt, dispW, dispH)
		if suppressLogos && len(logoBoxes) > 0 {
			if dChain := BuildFFmpegDelogoChain(logoBoxes, dispW, dispH); dChain != "" {
				chain += "," + dChain
			}
		}
		clipSubDir := ""
		if hasNico || burnSubtitles {
			_ = os.MkdirAll(cfg.TempDir, 0755)
			if d, tErr := os.MkdirTemp(cfg.TempDir, "tvtclipsub_"); tErr == nil {
				clipSubDir = d
				defer os.RemoveAll(clipSubDir)
			}
		}
		nicoFlt := ""
		if hasNico && clipSubDir != "" {
			if assTxt := GenerateNicoASS(nicoComments, dispW, dispH, preSS, end, 0.85); assTxt != "" {
				if os.WriteFile(filepath.Join(clipSubDir, "nico.ass"), []byte(assTxt), 0644) == nil {
					nicoFlt = ",ass=nico.ass"
				}
			}
		}
		aribFlt := ""
		if burnSubtitles && clipSubDir != "" {
			if aribASS := BuildShiftedARIBASS(probe, cfg, preSS, end, dispW, dispH); aribASS != "" {
				if os.WriteFile(filepath.Join(clipSubDir, "arib.ass"), []byte(aribASS), 0644) == nil {
					aribFlt = ",ass=arib.ass"
				}
			}
		}
		fc := fmt.Sprintf("[%s]%s%s%s", vSpec, chain, aribFlt, nicoFlt)
		if cropBox != nil {
			fc += fmt.Sprintf(",crop=%d:%d:%d:%d", cropBox.W, cropBox.H, cropBox.X, cropBox.Y)
			if preset == "sns_mp4" {
				outW = min(scaleW, cropBox.W)
				outH = int(math.Round(float64(outW)*float64(cropBox.H)/float64(cropBox.W)/2.0)) * 2
				fc += fmt.Sprintf(",zscale=w=%d:h=%d:f=lanczos", outW, outH)
			} else {
				outW, outH = cropBox.W, cropBox.H
			}
		} else {
			outW, outH = scaleW, scaleH
			if scaleW != dispW || scaleH != dispH {
				fc += fmt.Sprintf(",zscale=w=%d:h=%d:f=lanczos", scaleW, scaleH)
			}
		}
		fc += fmt.Sprintf(",format=%s[out]", pix)
		args := []string{
			"-analyzeduration", "8000000", "-probesize", "10000000",
			"-ss", fmt.Sprintf("%.3f", preSS), "-i", probe.Path, "-ss", fmt.Sprintf("%.3f", relSS), "-t", fmt.Sprintf("%.3f", clipDur),
			"-filter_complex", fc, "-map", "[out]",
		}
		args = append(args, audioArgs...)
		args = append(args, vEnc...)
		args = append(args, colorTags...)
		args = append(args, mp4MetaArgs...)
		args = append(args, "-movflags", "+faststart", tmpOut)
		if err := runFFmpegInDir(clipSubDir, args...); err != nil {
			return nil, err
		}
	}
	mp4Sz := fileSizeOrZero(tmpOut)
	if mp4Sz == 0 {
		return nil, fmt.Errorf("ffmpeg produced empty MP4 output for %s", filepath.Base(outPath))
	}
	if err := renameWithRetry(tmpOut, outPath); err != nil {
		return nil, err
	}
	cleanMP4Tmp = false
	return map[string]any{
		"ok":           true,
		"path":         outPath,
		"folder":       filepath.Dir(outPath),
		"program":      progDir,
		"episode":      epDir,
		"filename":     filepath.Base(outPath),
		"width":        outW,
		"height":       outH,
		"durationSec":  math.Round(clipDur*1000) / 1000,
		"capturedAt":   dtClip.Format("2006-01-02 15:04:05"),
		"metadataText": metaClip.Description,
		"sceneTags":    metaClip.CutTags,
		"sizeBytes":    mp4Sz,
		"elapsedSec":   math.Round(time.Since(t0).Seconds()*1000) / 1000,
		"kind":         "video",
	}, nil
}

func sha1Short(s string) string {
	h := sha1.Sum([]byte(s))
	return hex.EncodeToString(h[:])[:12]
}

// writeStillOutputFile writes a still image (PNG directly in-memory, non-PNG via FFmpeg
// transcode from srcPNGPath), embeds search metadata when metaVal != nil, and syncs mtime.
func writeStillOutputFile(outPath, ext, srcPNGPath string, rawPNG []byte, encArgs []string, metaVal *StillMetadata) error {
	if ext == "png" {
		if len(rawPNG) == 0 {
			return fmt.Errorf("empty PNG data for %s", filepath.Base(outPath))
		}
		if metaVal != nil {
			if pngHasSimpleIHDRIDATIEND(rawPNG) {
				if err := atomicWriteFileChunks(outPath, 0644, rawPNG[:33], buildPNGMetadataChunks(*metaVal), rawPNG[33:]); err != nil {
					return err
				}
			} else {
				if err := atomicWriteFile(outPath, EmbedPNGMetadata(rawPNG, *metaVal), 0644); err != nil {
					return err
				}
			}
		} else if err := atomicWriteFile(outPath, rawPNG, 0644); err != nil {
			return err
		}
	} else {
		dir := filepath.Dir(outPath)
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
		if err := checkFreeDiskSpace(dir, minOutputFreeBytes); err != nil {
			return err
		}
		tmpOut := makeTempOutputPath(outPath)
		cleanTmp := true
		defer func() {
			if cleanTmp {
				_ = os.Remove(tmpOut)
			}
		}()
		convArgs := append([]string{"-i", srcPNGPath}, encArgs...)
		convArgs = append(convArgs, tmpOut)
		if err := runFFmpeg(convArgs...); err != nil {
			return err
		}
		if fileSizeOrZero(tmpOut) == 0 {
			return fmt.Errorf("ffmpeg produced empty output for %s", filepath.Base(outPath))
		}
		if metaVal != nil {
			_ = EmbedMetadataOnFile(tmpOut, ext, *metaVal)
		}
		if err := renameWithRetry(tmpOut, outPath); err != nil {
			return err
		}
		cleanTmp = false
	}
	if metaVal != nil {
		_ = os.Chtimes(outPath, metaVal.DT, metaVal.DT)
	}
	return nil
}

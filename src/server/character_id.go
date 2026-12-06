package main

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// 5x7 crisp bitmap digits (0-9) for Pure Go numbered badge rendering on character reference sheets.
var bitmapDigits5x7 = [10][7]string{
	{"01110", "10001", "10011", "10101", "11001", "10001", "01110"}, // 0
	{"00100", "01100", "00100", "00100", "00100", "00100", "01110"}, // 1
	{"01110", "10001", "00001", "00110", "01000", "10000", "11111"}, // 2
	{"11110", "00001", "00001", "01110", "00001", "00001", "11110"}, // 3
	{"00010", "00110", "01010", "10010", "11111", "00010", "00010"}, // 4
	{"11111", "10000", "11110", "00001", "00001", "10001", "01110"}, // 5
	{"01110", "10000", "11110", "10001", "10001", "10001", "01110"}, // 6
	{"11111", "00001", "00010", "00100", "01000", "01000", "01000"}, // 7
	{"01110", "10001", "10001", "01110", "10001", "10001", "01110"}, // 8
	{"01110", "10001", "10001", "01111", "00001", "00010", "01100"}, // 9
}

func drawNumberBadge(dst *image.RGBA, x0, y0, num int) {
	s := fmt.Sprintf("%d", num)
	scale := 3
	digitW := 5 * scale
	digitH := 7 * scale
	gap := 3
	padX, padY := 6, 5
	boxW := len(s)*digitW + (len(s)-1)*gap + padX*2
	boxH := digitH + padY*2

	// High-contrast dark background with yellow border
	bg := color.RGBA{R: 12, G: 16, B: 24, A: 235}
	border := color.RGBA{R: 255, G: 224, B: 64, A: 255}
	fg := color.RGBA{R: 255, G: 235, B: 90, A: 255}

	rect := image.Rect(x0, y0, x0+boxW, y0+boxH).Intersect(dst.Bounds())
	draw.Draw(dst, rect, &image.Uniform{C: bg}, image.Point{}, draw.Src)
	for x := rect.Min.X; x < rect.Max.X; x++ {
		dst.SetRGBA(x, rect.Min.Y, border)
		if rect.Max.Y-1 > rect.Min.Y {
			dst.SetRGBA(x, rect.Max.Y-1, border)
		}
	}
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		dst.SetRGBA(rect.Min.X, y, border)
		if rect.Max.X-1 > rect.Min.X {
			dst.SetRGBA(rect.Max.X-1, y, border)
		}
	}

	curX := x0 + padX
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			continue
		}
		glyph := bitmapDigits5x7[ch-'0']
		for row := 0; row < 7; row++ {
			for col := 0; col < 5; col++ {
				if glyph[row][col] == '1' {
					for dy := 0; dy < scale; dy++ {
						for dx := 0; dx < scale; dx++ {
							px, py := curX+col*scale+dx, y0+padY+row*scale+dy
							if image.Pt(px, py).In(dst.Bounds()) {
								dst.SetRGBA(px, py, fg)
							}
						}
					}
				}
			}
		}
		curX += digitW + gap
	}
}

// resizePortraitCover scales and top-biased center-crops a character portrait to dstW x dstH
// so faces, hairstyles, and glasses remain prominently framed.
func resizePortraitCover(src image.Image, dstW, dstH int) *image.RGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw <= 0 || sh <= 0 || dstW <= 0 || dstH <= 0 {
		return image.NewRGBA(image.Rect(0, 0, maxInt(1, dstW), maxInt(1, dstH)))
	}
	srcAspect := float64(sw) / float64(sh)
	dstAspect := float64(dstW) / float64(dstH)

	var cropX, cropY, cropW, cropH float64
	if srcAspect > dstAspect {
		cropH = float64(sh)
		cropW = cropH * dstAspect
		cropX = (float64(sw) - cropW) * 0.5
		cropY = 0
	} else {
		cropW = float64(sw)
		cropH = cropW / dstAspect
		cropX = 0
		// Top-biased vertical crop (18% from top) to preserve head/face/hair/headwear
		cropY = (float64(sh) - cropH) * 0.18
	}

	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	for y := 0; y < dstH; y++ {
		sy := sb.Min.Y + int(cropY+(float64(y)+0.5)*cropH/float64(dstH))
		if sy < sb.Min.Y {
			sy = sb.Min.Y
		} else if sy >= sb.Max.Y {
			sy = sb.Max.Y - 1
		}
		for x := 0; x < dstW; x++ {
			sx := sb.Min.X + int(cropX+(float64(x)+0.5)*cropW/float64(dstW))
			if sx < sb.Min.X {
				sx = sb.Min.X
			} else if sx >= sb.Max.X {
				sx = sb.Max.X - 1
			}
			dst.Set(x, y, src.At(sx, sy))
		}
	}
	return dst
}

func portraitCacheDir() string {
	castCacheMu.Lock()
	base := castCacheDir
	castCacheMu.Unlock()
	if base == "" {
		base = filepath.Join(os.TempDir(), "tvt_cast_cache")
	}
	dir := filepath.Join(base, "portraits")
	_ = os.MkdirAll(dir, 0755)
	return dir
}

func portraitLocalPath(imageURL string) string {
	sum := sha1.Sum([]byte(strings.TrimSpace(imageURL)))
	return filepath.Join(portraitCacheDir(), hex.EncodeToString(sum[:10])+".jpg")
}

// EnsureCandidatePortraits downloads and caches official character portrait thumbnails (max 16)
// concurrently in Pure Go so repeated frames of the same show require zero network traffic.
func EnsureCandidatePortraits(cands []CastCandidate, maxPortraits int) []CastCandidate {
	if len(cands) == 0 {
		return nil
	}
	if maxPortraits <= 0 {
		maxPortraits = 16
	}
	out := make([]CastCandidate, len(cands))
	copy(out, cands)

	client := &http.Client{Timeout: 6 * time.Second}
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	fetched := 0

	for i := range out {
		if fetched >= maxPortraits {
			break
		}
		if out[i].PortraitPath != "" {
			if st, err := os.Stat(out[i].PortraitPath); err == nil && st.Size() > 500 {
				fetched++
				continue
			}
		}
		u := strings.TrimSpace(out[i].ImageURL)
		if u == "" || (!strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://")) {
			continue
		}
		localPath := portraitLocalPath(u)
		if st, err := os.Stat(localPath); err == nil && st.Size() > 500 {
			out[i].PortraitPath = localPath
			fetched++
			continue
		}
		fetched++
		wg.Add(1)
		go func(idx int, imgURL, dstPath string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			req, err := http.NewRequest("GET", imgURL, nil)
			if err != nil {
				return
			}
			req.Header.Set("User-Agent", "TVTClipStudio/1.0 (local-metadata-tagger)")
			resp, err := client.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				return
			}
			raw, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
			if err != nil || len(raw) < 256 {
				return
			}
			im, _, err := image.Decode(bytes.NewReader(raw))
			if err != nil {
				return
			}
			thumb := resizePortraitCover(im, 144, 184)
			var buf bytes.Buffer
			if err := jpeg.Encode(&buf, thumb, &jpeg.Options{Quality: 84}); err != nil {
				return
			}
			tmp := dstPath + ".tmp"
			if os.WriteFile(tmp, buf.Bytes(), 0644) == nil {
				if os.Rename(tmp, dstPath) == nil {
					out[idx].PortraitPath = dstPath
				} else {
					_ = os.Remove(tmp)
				}
			}
		}(i, u, localPath)
	}
	wg.Wait()
	return out
}

// BuildCharacterReferenceSheet composes an adaptive 2-to-4 column numbered portrait
// contact sheet JPEG (144x184px cells with 6px gaps) from cached candidate portraits
// for 2-image visual-to-visual VLM character matching.
func BuildCharacterReferenceSheet(cands []CastCandidate, maxCells int) ([]byte, []CastCandidate, error) {
	if maxCells <= 0 {
		maxCells = 16
	}
	type cellEntry struct {
		cand CastCandidate
		img  image.Image
	}
	var cells []cellEntry
	for _, c := range cands {
		if len(cells) >= maxCells {
			break
		}
		if c.PortraitPath == "" {
			continue
		}
		raw, err := os.ReadFile(c.PortraitPath)
		if err != nil {
			continue
		}
		im, _, err := image.Decode(bytes.NewReader(raw))
		if err != nil {
			continue
		}
		cells = append(cells, cellEntry{cand: c, img: im})
	}
	if len(cells) < 2 {
		return nil, nil, fmt.Errorf("not enough cached portraits (%d)", len(cells))
	}

	cols := 4
	if len(cells) <= 3 {
		cols = len(cells)
	} else if len(cells) <= 6 {
		cols = 3
	}
	rows := (len(cells) + cols - 1) / cols
	cellW, cellH := 144, 184
	gap := 6
	sheetW := cols*cellW + (cols+1)*gap
	sheetH := rows*cellH + (rows+1)*gap

	sheet := image.NewRGBA(image.Rect(0, 0, sheetW, sheetH))
	draw.Draw(sheet, sheet.Bounds(), &image.Uniform{C: color.RGBA{R: 18, G: 20, B: 26, A: 255}}, image.Point{}, draw.Src)

	indexed := make([]CastCandidate, 0, len(cells))
	for i, ce := range cells {
		r := i / cols
		c := i % cols
		x0 := gap + c*(cellW+gap)
		y0 := gap + r*(cellH+gap)
		thumb := resizePortraitCover(ce.img, cellW, cellH)
		draw.Draw(sheet, image.Rect(x0, y0, x0+cellW, y0+cellH), thumb, image.Point{}, draw.Src)
		drawNumberBadge(sheet, x0+4, y0+4, i+1)
		indexed = append(indexed, ce.cand)
	}

	var out bytes.Buffer
	if err := jpeg.Encode(&out, sheet, &jpeg.Options{Quality: 85}); err != nil {
		return nil, nil, err
	}
	return out.Bytes(), indexed, nil
}

var learnedMu sync.Mutex

func learnedGalleryDir() string {
	castCacheMu.Lock()
	base := castCacheDir
	castCacheMu.Unlock()
	if base == "" {
		base = filepath.Join(os.TempDir(), "tvt_cast_cache")
	}
	dir := filepath.Join(base, "learned")
	_ = os.MkdirAll(dir, 0755)
	return dir
}

func learnedProgramHash(program string) string {
	q := strings.ToLower(cleanProgramQuery(program, ""))
	if q == "" {
		q = "default"
	}
	sum := sha1.Sum([]byte(q))
	return hex.EncodeToString(sum[:8])
}

func learnedIndexPath(program string) string {
	return filepath.Join(learnedGalleryDir(), learnedProgramHash(program)+".json")
}

// LoadLearnedCharacters loads user-confirmed local character reference portraits for a program.
func LoadLearnedCharacters(program string) []CastCandidate {
	if strings.TrimSpace(program) == "" {
		return nil
	}
	learnedMu.Lock()
	defer learnedMu.Unlock()
	raw, err := os.ReadFile(learnedIndexPath(program))
	if err != nil {
		return nil
	}
	var list []CastCandidate
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil
	}
	var valid []CastCandidate
	for _, c := range list {
		if c.Name == "" || c.PortraitPath == "" {
			continue
		}
		if st, err := os.Stat(c.PortraitPath); err == nil && st.Size() > 500 {
			c.Role = "LEARNED"
			valid = append(valid, c)
		}
	}
	return valid
}

// SaveLearnedCharacterFromFile crops and saves a local reference portrait for charName under program.
func SaveLearnedCharacterFromFile(program, charName, imagePath, traits string) (CastCandidate, error) {
	prog := cleanProgramQuery(program, "")
	name := strings.TrimSpace(charName)
	if prog == "" || name == "" {
		return CastCandidate{}, fmt.Errorf("番組名またはキャラクター名が空です")
	}
	raw, err := os.ReadFile(imagePath)
	if err != nil {
		return CastCandidate{}, err
	}
	im, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		// WebP or video fallback via FFmpeg
		pngBytes, pErr := runFFmpegPipe("-i", imagePath, "-frames:v", "1", "-f", "image2pipe", "-vcodec", "png", "-")
		if pErr != nil {
			return CastCandidate{}, err
		}
		im, _, err = image.Decode(bytes.NewReader(pngBytes))
		if err != nil {
			return CastCandidate{}, err
		}
	}
	thumb := resizePortraitCover(im, 144, 184)
	var jpgBuf bytes.Buffer
	if err := jpeg.Encode(&jpgBuf, thumb, &jpeg.Options{Quality: 86}); err != nil {
		return CastCandidate{}, err
	}

	learnedMu.Lock()
	defer learnedMu.Unlock()

	pHash := learnedProgramHash(prog)
	cSum := sha1.Sum([]byte(normalizeCastKey(name)))
	portraitPath := filepath.Join(learnedGalleryDir(), pHash+"_"+hex.EncodeToString(cSum[:6])+".jpg")
	tmpPath := portraitPath + ".tmp"
	if err := os.WriteFile(tmpPath, jpgBuf.Bytes(), 0644); err != nil {
		return CastCandidate{}, err
	}
	if err := os.Rename(tmpPath, portraitPath); err != nil {
		_ = os.Remove(tmpPath)
		return CastCandidate{}, err
	}

	idxPath := learnedIndexPath(prog)
	var list []CastCandidate
	if oldRaw, rErr := os.ReadFile(idxPath); rErr == nil {
		_ = json.Unmarshal(oldRaw, &list)
	}
	cand := CastCandidate{
		Name:         name,
		Role:         "LEARNED",
		Traits:       strings.TrimSpace(traits),
		VisualTags:   extractVisualTraitKeys(name + " " + traits),
		PortraitPath: portraitPath,
	}
	updated := false
	nk := normalizeCastKey(name)
	for i := range list {
		if normalizeCastKey(list[i].Name) == nk {
			if cand.Traits == "" {
				cand.Traits = list[i].Traits
			}
			list[i] = cand
			updated = true
			break
		}
	}
	if !updated {
		list = append([]CastCandidate{cand}, list...)
	}
	if b, mErr := json.MarshalIndent(list, "", "  "); mErr == nil {
		_ = os.WriteFile(idxPath, b, 0644)
	}
	logMsg("[char-learn] Saved learned portrait for %q (%s) -> %s", name, prog, filepath.Base(portraitPath))
	return cand, nil
}

// MergeLearnedCharacters injects locally learned character portraits into a ProgramCastContext,
// prioritizing learned portraits over missing/generic external portraits.
func MergeLearnedCharacters(ctx *ProgramCastContext, program string) {
	if ctx == nil {
		return
	}
	learned := LoadLearnedCharacters(program)
	if len(learned) == 0 {
		return
	}
	if ctx.Program == "" {
		ctx.Program = cleanProgramQuery(program, "")
	}
	idxByNorm := make(map[string]int, len(ctx.Candidates))
	for i, c := range ctx.Candidates {
		idxByNorm[normalizeCastKey(c.Name)] = i
	}
	for _, lc := range learned {
		lk := normalizeCastKey(lc.Name)
		if idx, ok := idxByNorm[lk]; ok {
			ctx.Candidates[idx].PortraitPath = lc.PortraitPath
			ctx.Candidates[idx].Role = "LEARNED"
			if ctx.Candidates[idx].Traits == "" && lc.Traits != "" {
				ctx.Candidates[idx].Traits = lc.Traits
			}
		} else {
			idxByNorm[lk] = len(ctx.Candidates)
			ctx.Candidates = append([]CastCandidate{lc}, ctx.Candidates...)
		}
	}
}

// AutoLearnFromEditedTags checks manually saved Library tags against known cast candidates for
// the program and automatically caches the image as a learned portrait when a match has no learned portrait yet.
func AutoLearnFromEditedTags(program, imagePath, sceneNote string, tags []string) {
	if strings.TrimSpace(program) == "" || strings.TrimSpace(imagePath) == "" || len(tags) == 0 {
		return
	}
	ctx := SearchProgramCastContext(program, "")
	if len(ctx.Candidates) == 0 {
		return
	}
	existingLearned := make(map[string]bool)
	for _, lc := range LoadLearnedCharacters(program) {
		existingLearned[normalizeCastKey(lc.Name)] = true
	}
	knownCast := make(map[string]CastCandidate, len(ctx.Candidates))
	for _, c := range ctx.Candidates {
		knownCast[normalizeCastKey(c.Name)] = c
	}
	for _, tg := range tags {
		tk := normalizeCastKey(tg)
		if tk == "" || existingLearned[tk] {
			continue
		}
		if kc, ok := knownCast[tk]; ok {
			traits := kc.Traits
			if traits == "" {
				traits = sceneNote
			}
			_, _ = SaveLearnedCharacterFromFile(program, kc.Name, imagePath, traits)
			existingLearned[tk] = true
		}
	}
}

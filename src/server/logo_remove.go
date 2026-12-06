package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/png"
	"math"
	"os"
	"path/filepath"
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
	Source     string  `json:"source"` // "temporal", "vlm", "profile"
}

// LogoMask holds a pixel-accurate semi-transparent station watermark mask within Bounds.
type LogoMask struct {
	Bounds   image.Rectangle
	Alpha    []float32 // 0.0 (background) .. 1.0 (logo pixel), len = W*H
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
)

func logoProfileKey(channel string, w, h int) string {
	ch := strings.ToLower(strings.TrimSpace(channel))
	return fmt.Sprintf("%s|%dx%d", ch, w, h)
}

func LoadLogoProfiles(baseDir string) {
	p := filepath.Join(baseDir, "Data", "logo_profiles.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var list []LogoProfileEntry
	if err := json.Unmarshal(raw, &list); err != nil {
		return
	}
	logoProfileMu.Lock()
	for _, ent := range list {
		if ent.Channel != "" && ent.Width > 0 && ent.Height > 0 {
			logoProfiles[logoProfileKey(ent.Channel, ent.Width, ent.Height)] = ent
		}
	}
	logoProfileMu.Unlock()
}

func SaveLogoProfile(baseDir, channel string, w, h int, regions []LogoRegion) {
	ch := strings.TrimSpace(channel)
	if ch == "" || w <= 0 || h <= 0 {
		return
	}
	key := logoProfileKey(ch, w, h)
	logoProfileMu.Lock()
	logoProfiles[key] = LogoProfileEntry{
		Channel: ch,
		Width:   w,
		Height:  h,
		Regions: regions,
	}
	list := make([]LogoProfileEntry, 0, len(logoProfiles))
	for _, v := range logoProfiles {
		list = append(list, v)
	}
	logoProfileMu.Unlock()

	dir := filepath.Join(baseDir, "Data")
	if b, err := json.MarshalIndent(list, "", "  "); err == nil {
		_ = atomicWriteFile(filepath.Join(dir, "logo_profiles.json"), b, 0644)
	}
}

func GetCachedLogoRegions(channel string, w, h int) ([]LogoRegion, bool) {
	if strings.TrimSpace(channel) == "" || w <= 0 || h <= 0 {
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
	mx := max(8, int(math.Round(float64(w)*0.015)))
	my := max(6, int(math.Round(float64(h)*0.015)))
	// Compact upper corner zones (13% width x 9% height) to avoid program title telops
	rw := max(32, int(math.Round(float64(w)*0.13)))
	rh := max(20, int(math.Round(float64(h)*0.095)))
	return []cornerROI{
		{x0: w - mx - rw, y0: my, x1: w - mx, y1: my + rh, name: "top_right"},
		{x0: mx, y0: my, x1: mx + rw, y1: my + rh, name: "top_left"},
	}
}

func toNRGBA(img image.Image) *image.NRGBA {
	if n, ok := img.(*image.NRGBA); ok {
		out := image.NewNRGBA(image.Rect(0, 0, n.Bounds().Dx(), n.Bounds().Dy()))
		draw.Draw(out, out.Bounds(), n, n.Bounds().Min, draw.Src)
		return out
	}
	b := img.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Bounds(), img, b.Min, draw.Src)
	return out
}

func pixelLuma(c color.NRGBA) float64 {
	return 0.2126*float64(c.R) + 0.7152*float64(c.G) + 0.0722*float64(c.B)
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
				c := f.NRGBAAt(x, y)
				yv := pixelLuma(c)
				if yv < minY {
					minY = yv
				}
				if yv > maxY {
					maxY = yv
				}
				cmax := math.Max(float64(c.R), math.Max(float64(c.G), float64(c.B)))
				cmin := math.Min(float64(c.R), math.Min(float64(c.G), float64(c.B)))
				if cmax > 20 {
					sumSat += (cmax - cmin) / cmax
				}
			}
			lumaSpan := maxY - minY
			// Opaque telop pixels barely vary at all even when background changes behind them
			if lumaSpan < 6.0 {
				opaqueCount++
			}
			// Only treat high saturation as a colored opaque telop when it stays temporally flat;
			// semi-transparent logos over colorful skies vary widely across frames.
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
	// Solid opaque banner (>55% completely static opaque pixels) or static heavily colored telop box
	return opaqueRatio > 0.55 || opaqueSatRatio > 0.45
}

// DetectStaticLogoMasksFromFrames analyzes multiple temporally separated frames (ideally 5..10)
// to isolate ONLY persistent, semi-transparent broadcast station watermarks in top-right/top-left.
// Transient or opaque program telops are strictly rejected.
func DetectStaticLogoMasksFromFrames(frames []*image.NRGBA) []LogoMask {
	if len(frames) < 3 {
		return nil
	}
	w, h := frames[0].Bounds().Dx(), frames[0].Bounds().Dy()
	rois := broadcastStationLogoROIs(w, h)
	if len(rois) == 0 {
		return nil
	}

	var masks []LogoMask
	for _, roi := range rois {
		x0 := max(2, roi.x0)
		y0 := max(2, roi.y0)
		x1 := min(w-2, roi.x1)
		y1 := min(h-2, roi.y1)
		rw, rh := x1-x0, y1-y0
		if rw < 20 || rh < 14 {
			continue
		}

		// Verify frames actually have scene diversity in this ROI (otherwise static scene cannot separate logo)
		var sceneDiffSum float64
		for i := 1; i < len(frames); i++ {
			var d float64
			cnt := 0
			for y := y0; y < y1; y += 3 {
				for x := x0; x < x1; x += 3 {
					d += math.Abs(pixelLuma(frames[i].NRGBAAt(x, y)) - pixelLuma(frames[0].NRGBAAt(x, y)))
					cnt++
				}
			}
			if cnt > 0 {
				sceneDiffSum += d / float64(cnt)
			}
		}
		if sceneDiffSum/float64(len(frames)-1) < 5.0 {
			// Scene is completely frozen across samples; skip to avoid false positive on frozen telop
			continue
		}

		// Compute persistent edge magnitude across ALL frames (minimum / low-percentile Sobel gradient).
		// Moving background and changing telops drop to near-zero; fixed station logos stay positive.
		persist := make([]float64, rw*rh)
		minX, minY := x1, y1
		maxX, maxY := x0-1, y0-1
		hitCount := 0
		borderTouch := 0

		for ly := 1; ly < rh-1; ly++ {
			y := y0 + ly
			for lx := 1; lx < rw-1; lx++ {
				x := x0 + lx
				var minGrad float64 = 1e9
				var sumGrad float64
				consistentFrames := 0
				for _, f := range frames {
					gL := pixelLuma(f.NRGBAAt(x-1, y))
					gR := pixelLuma(f.NRGBAAt(x+1, y))
					gU := pixelLuma(f.NRGBAAt(x, y-1))
					gD := pixelLuma(f.NRGBAAt(x, y+1))
					g := math.Abs(gR-gL) + math.Abs(gD-gU)
					if g < minGrad {
						minGrad = g
					}
					sumGrad += g
					if g >= 12.0 {
						consistentFrames++
					}
				}
				// Must appear in >= 80% of frames with persistent edge
				if consistentFrames*5 >= len(frames)*4 && minGrad >= 8.0 {
					persist[ly*rw+lx] = sumGrad / float64(len(frames))
					hitCount++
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
		}

		if hitCount < 24 || maxX <= minX || maxY <= minY {
			continue
		}
		// Reject telops that touch or bleed past the ROI boundary
		if float64(borderTouch) > float64(hitCount)*0.15 {
			continue
		}
		bw := maxX - minX + 1
		bh := maxY - minY + 1
		// Reject oversized banners
		if bw > int(float64(w)*0.115) || bh > int(float64(h)*0.075) || bw < 10 || bh < 8 {
			continue
		}
		candRect := image.Rect(max(2, minX-2), max(2, minY-2), min(w-2, maxX+3), min(h-2, maxY+3))
		if isLikelyOpaqueTelop(frames, candRect) {
			continue
		}

		// Build tight pixel-accurate mask (dilated 1px around detected logo strokes only!)
		mw, mh := candRect.Dx(), candRect.Dy()
		alpha := make([]float32, mw*mh)
		for y := candRect.Min.Y; y < candRect.Max.Y; y++ {
			for x := candRect.Min.X; x < candRect.Max.X; x++ {
				lx, ly := x-x0, y-y0
				if lx >= 0 && lx < rw && ly >= 0 && ly < rh && persist[ly*rw+lx] > 0 {
					for dy := -1; dy <= 1; dy++ {
						for dx := -1; dx <= 1; dx++ {
							nx, ny := (x-candRect.Min.X)+dx, (y-candRect.Min.Y)+dy
							if nx >= 0 && nx < mw && ny >= 0 && ny < mh {
								wgt := float32(0.7)
								if dx == 0 && dy == 0 {
									wgt = 1.0
								}
								if wgt > alpha[ny*mw+nx] {
									alpha[ny*mw+nx] = wgt
								}
							}
						}
					}
				}
			}
		}

		masks = append(masks, LogoMask{
			Bounds: candRect,
			Alpha:  alpha,
			Source: "temporal",
		})
	}
	return masks
}

// buildStrokeMaskInRegion isolates ONLY the actual watermark glyph/stroke pixels inside a
// VLM-verified or profile-verified logo bounding box, leaving surrounding clean background untouched.
func buildStrokeMaskInRegion(img *image.NRGBA, rect image.Rectangle) LogoMask {
	b := img.Bounds()
	r := rect.Intersect(image.Rect(b.Min.X+2, b.Min.Y+2, b.Max.X-2, b.Max.Y-2))
	mw, mh := r.Dx(), r.Dy()
	if mw < 4 || mh < 4 {
		return LogoMask{}
	}
	// Estimate local background from 2px ring outside rect
	var sumR, sumG, sumB, cnt float64
	for y := r.Min.Y - 2; y < r.Max.Y+2; y++ {
		for x := r.Min.X - 2; x < r.Max.X+2; x++ {
			if x >= r.Min.X && x < r.Max.X && y >= r.Min.Y && y < r.Max.Y {
				continue
			}
			if x < b.Min.X || x >= b.Max.X || y < b.Min.Y || y >= b.Max.Y {
				continue
			}
			c := img.NRGBAAt(x, y)
			sumR += float64(c.R)
			sumG += float64(c.G)
			sumB += float64(c.B)
			cnt++
		}
	}
	meanR, meanG, meanB := sumR/math.Max(1, cnt), sumG/math.Max(1, cnt), sumB/math.Max(1, cnt)

	alpha := make([]float32, mw*mh)
	hits := 0
	for ly := 0; ly < mh; ly++ {
		y := r.Min.Y + ly
		for lx := 0; lx < mw; lx++ {
			x := r.Min.X + lx
			c := img.NRGBAAt(x, y)
			dr := float64(c.R) - meanR
			dg := float64(c.G) - meanG
			db := float64(c.B) - meanB
			dist := math.Sqrt((dr*dr + dg*dg + db*db) / 3.0)
			if dist >= 10.0 {
				hits++
				for dy := -1; dy <= 1; dy++ {
					for dx := -1; dx <= 1; dx++ {
						nx, ny := lx+dx, ly+dy
						if nx >= 0 && nx < mw && ny >= 0 && ny < mh {
							wgt := float32(0.65)
							if dx == 0 && dy == 0 {
								wgt = 1.0
							}
							if wgt > alpha[ny*mw+nx] {
								alpha[ny*mw+nx] = wgt
							}
						}
					}
				}
			}
		}
	}
	// If the logo is very faint over a matching background, gently cover interior with soft alpha
	if hits < 8 {
		for ly := 1; ly < mh-1; ly++ {
			for lx := 1; lx < mw-1; lx++ {
				alpha[ly*mw+lx] = 0.85
			}
		}
	}
	return LogoMask{Bounds: r, Alpha: alpha, Source: "region"}
}

// inpaintMaskedLogo performs harmonic diffusion inpainting STRICTLY on masked logo stroke pixels,
// preserving all unmasked background pixels verbatim (zero rectangle smearing!).
func inpaintMaskedLogo(img *image.NRGBA, mask LogoMask) {
	r := mask.Bounds
	mw, mh := r.Dx(), r.Dy()
	if mw < 2 || mh < 2 || len(mask.Alpha) != mw*mh {
		return
	}
	// Work on a 1px-padded float buffer so boundary pixels stay exact
	pw, ph := mw+2, mh+2
	bufR := make([]float64, pw*ph)
	bufG := make([]float64, pw*ph)
	bufB := make([]float64, pw*ph)
	fixed := make([]bool, pw*ph)

	b := img.Bounds()
	for py := 0; py < ph; py++ {
		y := min(b.Max.Y-1, max(b.Min.Y, r.Min.Y-1+py))
		for px := 0; px < pw; px++ {
			x := min(b.Max.X-1, max(b.Min.X, r.Min.X-1+px))
			c := img.NRGBAAt(x, y)
			idx := py*pw + px
			bufR[idx] = float64(c.R)
			bufG[idx] = float64(c.G)
			bufB[idx] = float64(c.B)
			if px == 0 || py == 0 || px == pw-1 || py == ph-1 {
				fixed[idx] = true
			} else {
				a := mask.Alpha[(py-1)*mw+(px-1)]
				if a < 0.2 {
					fixed[idx] = true
				}
			}
		}
	}

	// Iterative Gauss-Seidel Laplace diffusion (28 passes converges cleanly across thin logo strokes)
	for iter := 0; iter < 28; iter++ {
		for py := 1; py < ph-1; py++ {
			row := py * pw
			for px := 1; px < pw-1; px++ {
				idx := row + px
				if fixed[idx] {
					continue
				}
				bufR[idx] = 0.25 * (bufR[idx-1] + bufR[idx+1] + bufR[idx-pw] + bufR[idx+pw])
				bufG[idx] = 0.25 * (bufG[idx-1] + bufG[idx+1] + bufG[idx-pw] + bufG[idx+pw])
				bufB[idx] = 0.25 * (bufB[idx-1] + bufB[idx+1] + bufB[idx-pw] + bufB[idx+pw])
			}
		}
	}

	for ly := 0; ly < mh; ly++ {
		y := r.Min.Y + ly
		for lx := 0; lx < mw; lx++ {
			a := float64(mask.Alpha[ly*mw+lx])
			if a < 0.05 {
				continue
			}
			x := r.Min.X + lx
			idx := (ly+1)*pw + (lx + 1)
			orig := img.NRGBAAt(x, y)
			nr := uint8(math.Round(float64(orig.R)*(1-a) + bufR[idx]*a))
			ng := uint8(math.Round(float64(orig.G)*(1-a) + bufG[idx]*a))
			nb := uint8(math.Round(float64(orig.B)*(1-a) + bufB[idx]*a))
			img.SetNRGBA(x, y, color.NRGBA{R: nr, G: ng, B: nb, A: orig.A})
		}
	}
}

// RemoveLogoRegions removes ONLY the stroke pixels inside verified station logo regions.
func RemoveLogoRegions(img image.Image, regions []LogoRegion) (*image.NRGBA, int) {
	if img == nil || len(regions) == 0 {
		return toNRGBA(img), 0
	}
	out := toNRGBA(img)
	removed := 0
	for _, rg := range regions {
		if rg.W < 4 || rg.H < 4 {
			continue
		}
		mask := buildStrokeMaskInRegion(out, image.Rect(rg.X, rg.Y, rg.X+rg.W, rg.Y+rg.H))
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

// RemoveCornerLogos is kept for backward compatibility: without verified multi-frame/VLM regions,
// it intentionally does NOT blindly smear single frames (preventing telop destruction).
func RemoveCornerLogos(img image.Image) (*image.NRGBA, int) {
	if img == nil {
		return nil, 0
	}
	return toNRGBA(img), 0
}

// DetectCornerLogoBoxes is kept for compatibility; returns nil on a single unverified frame
// so program telops are never mistaken for station watermarks.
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

// DetectCornerLogoBoxesFromMedia samples multiple frames across the video to detect ONLY
// persistent semi-transparent station watermarks (rejecting opaque/changing telops).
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

// DetectStaticLogoMasksFromMedia extracts up to 6 temporally separated frames across probe.Duration
// in bounded parallel workers and runs multi-frame temporal watermark detection.
func DetectStaticLogoMasksFromMedia(probe MediaProbe, deint string) []LogoMask {
	if strings.TrimSpace(probe.Path) == "" || probe.DisplayWidth <= 0 || probe.DisplayHeight <= 0 || probe.Duration < 3.0 {
		return nil
	}
	vSpec := ffmpegStreamSpec(probe, "video")
	deintFlt := BuildFFmpegDeintFilter(deint)
	vf := fmt.Sprintf("%s,scale=%d:%d:flags=bilinear", deintFlt, probe.DisplayWidth, probe.DisplayHeight)

	const sampleCount = 6
	results := make([]*image.NRGBA, sampleCount)
	sem := make(chan struct{}, 3)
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
	return DetectStaticLogoMasksFromFrames(frames)
}

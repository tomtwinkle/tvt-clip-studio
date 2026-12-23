package main

import (
	"fmt"
	"image"
	"math"
	"regexp"
	"strconv"
	"strings"
)

type assStyleInfo struct {
	fontSize  float64
	outline   float64
	shadow    float64
	alignment int
	marginV   float64
}

type assBandSpec struct {
	script   string
	y0       int
	h        int
	playResY int
	scaleY   int
	minResY  float64
	maxResY  float64
	ok       bool
}

var (
	reASSPos     = regexp.MustCompile(`\\pos\(\s*(-?\d+(?:\.\d+)?)\s*,\s*(-?\d+(?:\.\d+)?)\s*\)`)
	reASSAlign   = regexp.MustCompile(`\\an([1-9])`)
	reASSFontSz  = regexp.MustCompile(`\\fs(\d+(?:\.\d+)?)`)
	reASSUnsafe  = regexp.MustCompile(`\\(?:move|org|clip|iclip|frz|frx|fry|t)\(|\\p[1-9]\b`)
	reASSPlayRes = regexp.MustCompile(`(?im)^PlayResY:\s*(\d+)\s*$`)
)

func parseASSFieldIdx(formatLine string) map[string]int {
	idx := map[string]int{}
	rest := strings.TrimSpace(strings.TrimPrefix(formatLine, "Format:"))
	for i, part := range strings.Split(rest, ",") {
		idx[strings.ToLower(strings.TrimSpace(part))] = i
	}
	return idx
}

func splitASSCSV(line string, maxCols int) []string {
	if maxCols <= 1 {
		return []string{line}
	}
	out := make([]string, 0, maxCols)
	start := 0
	for i := 0; i < len(line) && len(out) < maxCols-1; i++ {
		if line[i] == ',' {
			out = append(out, line[start:i])
			start = i + 1
		}
	}
	out = append(out, line[start:])
	return out
}

// computeTightASSBand computes a conservative vertical pixel band [y0, y0+h) covering all
// Dialogue lines in an ASS script. Returns ok=false for unsupported transforms or bands
// taller than imgH/2 so callers transparently fall back to full-frame rendering.
func computeTightASSBand(assScript string, imgW, imgH int) assBandSpec {
	assScript = strings.TrimPrefix(assScript, "\xef\xbb\xbf")
	if assScript == "" || imgW <= 0 || imgH <= 0 || !strings.Contains(assScript, "Dialogue:") {
		return assBandSpec{}
	}
	if reASSUnsafe.MatchString(assScript) {
		return assBandSpec{}
	}
	playResY := imgH
	if m := reASSPlayRes.FindStringSubmatch(assScript); len(m) == 2 {
		if v, err := strconv.Atoi(m[1]); err == nil && v > 0 {
			playResY = v
		}
	}
	if imgH%playResY != 0 {
		return assBandSpec{}
	}
	scaleY := imgH / playResY

	section := ""
	styleCols := map[string]int{}
	eventCols := map[string]int{}
	styles := map[string]assStyleInfo{}
	minResY := math.MaxFloat64
	maxResY := -math.MaxFloat64
	dialogues := 0

	for _, rawLine := range strings.Split(strings.ReplaceAll(assScript, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			continue
		}
		switch section {
		case "v4+ styles":
			if strings.HasPrefix(line, "Format:") {
				styleCols = parseASSFieldIdx(line)
			} else if strings.HasPrefix(line, "Style:") && len(styleCols) > 0 {
				cols := splitASSCSV(strings.TrimSpace(strings.TrimPrefix(line, "Style:")), len(styleCols))
				get := func(name string) string {
					if idx, ok := styleCols[name]; ok && idx < len(cols) {
						return strings.TrimSpace(cols[idx])
					}
					return ""
				}
				name := strings.ToLower(get("name"))
				fs, _ := strconv.ParseFloat(get("fontsize"), 64)
				if fs <= 0 {
					fs = float64(playResY) / 18.0
				}
				outl, _ := strconv.ParseFloat(get("outline"), 64)
				shd, _ := strconv.ParseFloat(get("shadow"), 64)
				an, _ := strconv.Atoi(get("alignment"))
				if an < 1 || an > 9 {
					an = 2
				}
				mv, _ := strconv.ParseFloat(get("marginv"), 64)
				styles[name] = assStyleInfo{fontSize: fs, outline: outl, shadow: shd, alignment: an, marginV: mv}
			}
		case "events":
			if strings.HasPrefix(line, "Format:") {
				eventCols = parseASSFieldIdx(line)
			} else if strings.HasPrefix(line, "Dialogue:") && len(eventCols) > 0 {
				cols := splitASSCSV(strings.TrimSpace(strings.TrimPrefix(line, "Dialogue:")), len(eventCols))
				get := func(name string) string {
					if idx, ok := eventCols[name]; ok && idx < len(cols) {
						return strings.TrimSpace(cols[idx])
					}
					return ""
				}
				stName := strings.ToLower(get("style"))
				st, hasSt := styles[stName]
				if !hasSt {
					st = assStyleInfo{fontSize: float64(playResY) / 18.0, outline: 3, shadow: 1, alignment: 2, marginV: 20}
				}
				text := get("text")
				fs := st.fontSize
				for _, fm := range reASSFontSz.FindAllStringSubmatch(text, -1) {
					if v, err := strconv.ParseFloat(fm[1], 64); err == nil && v > fs {
						fs = v
					}
				}
				an := st.alignment
				if am := reASSAlign.FindStringSubmatch(text); len(am) == 2 {
					if v, err := strconv.Atoi(am[1]); err == nil && v >= 1 && v <= 9 {
						an = v
					}
				}
				nLines := 1 + strings.Count(text, `\N`) + strings.Count(text, `\n`)
				textH := float64(nLines) * fs * 1.42
				pad := math.Max(fs*0.75+st.outline+st.shadow+8.0, 28.0/float64(scaleY))

				var top, bot float64
				if pm := reASSPos.FindStringSubmatch(text); len(pm) == 3 {
					py, err := strconv.ParseFloat(pm[2], 64)
					if err != nil {
						return assBandSpec{}
					}
					switch an {
					case 7, 8, 9:
						top, bot = py-pad, py+textH+pad
					case 4, 5, 6:
						top, bot = py-textH*0.5-pad, py+textH*0.5+pad
					default:
						top, bot = py-textH-pad, py+pad
					}
				} else {
					mv := st.marginV
					if lmv, err := strconv.ParseFloat(get("marginv"), 64); err == nil && lmv > 0 {
						mv = lmv
					}
					switch an {
					case 7, 8, 9:
						top, bot = mv-pad, mv+textH+pad
					case 1, 2, 3:
						top, bot = float64(playResY)-mv-textH-pad, float64(playResY)-mv+pad
					default:
						return assBandSpec{}
					}
				}
				if top < minResY {
					minResY = top
				}
				if bot > maxResY {
					maxResY = bot
				}
				dialogues++
			}
		}
	}
	if dialogues == 0 || minResY >= maxResY {
		return assBandSpec{}
	}
	step := 2 * scaleY
	y0 := int(math.Floor((minResY*float64(scaleY))/float64(step))) * step
	y1 := int(math.Ceil((maxResY*float64(scaleY))/float64(step))) * step
	if y0 < 0 {
		y0 = 0
	}
	if y1 > imgH {
		y1 = imgH
	}
	h := y1 - y0
	if h <= 0 || h > imgH/2 {
		return assBandSpec{}
	}
	return assBandSpec{
		y0:       y0,
		h:        h,
		playResY: playResY,
		scaleY:   scaleY,
		minResY:  minResY,
		maxResY:  maxResY,
		ok:       true,
	}
}

// rewriteASSBand rewrites an ASS script to render onto a band of height targetH starting at
// image row targetY0 (both aligned to 2*scaleY), returning the rewritten script and ok flag.
func rewriteASSBand(assScript string, spec assBandSpec, imgH, targetH int) (assBandSpec, bool) {
	assScript = strings.TrimPrefix(assScript, "\xef\xbb\xbf")
	if !spec.ok || targetH <= 0 || targetH > imgH/2 || targetH%spec.scaleY != 0 {
		return assBandSpec{}, false
	}
	y0 := spec.y0
	if y0+targetH > imgH {
		y0 = imgH - targetH
	}
	step := 2 * spec.scaleY
	y0 = (y0 / step) * step
	if y0 < 0 || y0+targetH > imgH {
		return assBandSpec{}, false
	}
	y0Res := y0 / spec.scaleY
	newPlayResY := targetH / spec.scaleY
	botShiftRes := spec.playResY - (y0Res + newPlayResY)

	section := ""
	styleCols := map[string]int{}
	eventCols := map[string]int{}
	styles := map[string]assStyleInfo{}
	rawLines := strings.Split(strings.ReplaceAll(assScript, "\r\n", "\n"), "\n")
	outLines := make([]string, 0, len(rawLines))
	replacedPlayRes := false

	for _, rawLine := range rawLines {
		trimmed := strings.TrimSpace(rawLine)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			section = strings.ToLower(strings.TrimSpace(trimmed[1 : len(trimmed)-1]))
			outLines = append(outLines, rawLine)
			continue
		}
		if section == "script info" && reASSPlayRes.MatchString(trimmed) {
			outLines = append(outLines, fmt.Sprintf("PlayResY: %d", newPlayResY))
			replacedPlayRes = true
			continue
		}
		if section == "v4+ styles" {
			if strings.HasPrefix(trimmed, "Format:") {
				styleCols = parseASSFieldIdx(trimmed)
			} else if strings.HasPrefix(trimmed, "Style:") && len(styleCols) > 0 {
				cols := splitASSCSV(strings.TrimSpace(strings.TrimPrefix(trimmed, "Style:")), len(styleCols))
				get := func(name string) string {
					if idx, ok := styleCols[name]; ok && idx < len(cols) {
						return strings.TrimSpace(cols[idx])
					}
					return ""
				}
				name := strings.ToLower(get("name"))
				an, _ := strconv.Atoi(get("alignment"))
				if an < 1 || an > 9 {
					an = 2
				}
				mv, _ := strconv.ParseFloat(get("marginv"), 64)
				styles[name] = assStyleInfo{alignment: an, marginV: mv}
				if idx, ok := styleCols["marginv"]; ok && idx < len(cols) {
					var newMV float64
					switch an {
					case 7, 8, 9:
						newMV = mv - float64(y0Res)
					case 1, 2, 3:
						newMV = mv - float64(botShiftRes)
					default:
						newMV = mv
					}
					if newMV < 0 {
						newMV = 0
					}
					cols[idx] = fmt.Sprintf("%.0f", math.Round(newMV))
					outLines = append(outLines, "Style: "+strings.Join(cols, ","))
					continue
				}
			}
			outLines = append(outLines, rawLine)
			continue
		}
		if section == "events" {
			if strings.HasPrefix(trimmed, "Format:") {
				eventCols = parseASSFieldIdx(trimmed)
				outLines = append(outLines, rawLine)
				continue
			}
			if strings.HasPrefix(trimmed, "Dialogue:") && len(eventCols) > 0 {
				cols := splitASSCSV(strings.TrimSpace(strings.TrimPrefix(trimmed, "Dialogue:")), len(eventCols))
				txtIdx, hasTxt := eventCols["text"]
				if !hasTxt || txtIdx >= len(cols) {
					return assBandSpec{}, false
				}
				text := cols[txtIdx]
				if reASSPos.MatchString(text) {
					cols[txtIdx] = reASSPos.ReplaceAllStringFunc(text, func(m string) string {
						sm := reASSPos.FindStringSubmatch(m)
						py, err := strconv.ParseFloat(sm[2], 64)
						if err != nil {
							return m
						}
						ny := py - float64(y0Res)
						if math.Abs(ny-math.Round(ny)) < 1e-4 {
							return fmt.Sprintf(`\pos(%s,%.0f)`, sm[1], math.Round(ny))
						}
						return fmt.Sprintf(`\pos(%s,%.2f)`, sm[1], ny)
					})
					outLines = append(outLines, "Dialogue: "+strings.Join(cols, ","))
					continue
				}
				if mvIdx, hasMV := eventCols["marginv"]; hasMV && mvIdx < len(cols) {
					if lmv, err := strconv.ParseFloat(strings.TrimSpace(cols[mvIdx]), 64); err == nil && lmv > 0 {
						stIdx := eventCols["style"]
						st := styles[strings.ToLower(strings.TrimSpace(cols[stIdx]))]
						an := st.alignment
						if am := reASSAlign.FindStringSubmatch(text); len(am) == 2 {
							if v, err2 := strconv.Atoi(am[1]); err2 == nil {
								an = v
							}
						}
						var newMV float64
						switch an {
						case 7, 8, 9:
							newMV = lmv - float64(y0Res)
						case 1, 2, 3:
							newMV = lmv - float64(botShiftRes)
						default:
							return assBandSpec{}, false
						}
						if newMV < 0 {
							return assBandSpec{}, false
						}
						cols[mvIdx] = fmt.Sprintf("%.0f", math.Round(newMV))
					}
				}
				outLines = append(outLines, "Dialogue: "+strings.Join(cols, ","))
				continue
			}
		}
		outLines = append(outLines, rawLine)
	}
	if !replacedPlayRes {
		return assBandSpec{}, false
	}
	res := spec
	res.y0 = y0
	res.h = targetH
	res.script = strings.Join(outLines, "\n")
	return res, true
}

// compositeAlphaOverBand clones base and blends a straight-alpha RGBA overlay band
// onto rows [bandY0 : bandY0+bandH).
func compositeAlphaOverBand(base *image.NRGBA, ovPix []byte, w, bandY0, bandH int) *image.NRGBA {
	return compositeAlphaOverBandInto(base, nil, ovPix, w, bandY0, bandH)
}

func compositeAlphaOverBandInto(base, dst *image.NRGBA, ovPix []byte, w, bandY0, bandH int) *image.NRGBA {
	b := base.Bounds()
	if dst == nil || dst.Bounds() != b || dst.Stride < b.Dx()*4 || len(dst.Pix) < len(base.Pix) {
		dst = image.NewNRGBA(b)
	}
	copy(dst.Pix, base.Pix)
	if bandH <= 0 || w <= 0 || len(ovPix) < w*bandH*4 {
		return dst
	}
	for y := 0; y < bandH; y++ {
		dy := bandY0 + y
		if dy < 0 || dy >= b.Dy() {
			continue
		}
		dRow := dst.Pix[dy*dst.Stride : dy*dst.Stride+w*4]
		oRow := ovPix[y*w*4 : (y+1)*w*4]
		if alphaOverBandRowSIMD(dRow, oRow, w) {
			continue
		}
		for x := 0; x < w*4; x += 4 {
			a := int32(oRow[x+3])
			if a == 0 {
				continue
			}
			if a == 255 {
				dRow[x] = oRow[x]
				dRow[x+1] = oRow[x+1]
				dRow[x+2] = oRow[x+2]
				dRow[x+3] = 255
				continue
			}
			ia := 255 - a
			dRow[x] = uint8((int32(oRow[x])*a + int32(dRow[x])*ia + 127) / 255)
			dRow[x+1] = uint8((int32(oRow[x+1])*a + int32(dRow[x+1])*ia + 127) / 255)
			dRow[x+2] = uint8((int32(oRow[x+2])*a + int32(dRow[x+2])*ia + 127) / 255)
			dRow[x+3] = 255
		}
	}
	return dst
}

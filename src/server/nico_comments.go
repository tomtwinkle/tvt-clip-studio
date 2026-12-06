package main

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type NicoComment struct {
	TimeSec float64 `json:"timeSec"`
	Text    string  `json:"text"`
	Pos     string  `json:"pos"`   // "naka", "ue", "shita"
	Color   string  `json:"color"` // "#RRGGBB"
	Size    string  `json:"size"`  // "medium", "big", "small"
	Mail    string  `json:"mail,omitempty"`
}

var nicoColorMap = map[string]string{
	"white":          "#FFFFFF",
	"red":            "#FF0000",
	"pink":           "#FF8080",
	"orange":         "#FFC000",
	"yellow":         "#FFFF00",
	"green":          "#00FF00",
	"cyan":           "#00FFFF",
	"blue":           "#0000FF",
	"purple":         "#C000FF",
	"black":          "#000000",
	"white2":         "#CCCC99",
	"niconicowhite":  "#CCCC99",
	"red2":           "#CC0033",
	"truered":        "#CC0033",
	"pink2":          "#FF33CC",
	"orange2":        "#FF6600",
	"passionorange":  "#FF6600",
	"yellow2":        "#999900",
	"madyellow":      "#999900",
	"green2":         "#00CC66",
	"elementalgreen": "#00CC66",
	"cyan2":          "#00CCCC",
	"blue2":          "#3399FF",
	"marineblue":     "#3399FF",
	"purple2":        "#6633CC",
	"nobleviolet":    "#6633CC",
	"black2":         "#666666",
}

var (
	reHexColor   = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	reSimpleLine = regexp.MustCompile(`^\[?(\d{1,2}):(\d{2})(?::(\d{2}))?(?:[.,](\d{1,3}))?\]?\s+(.+)$`)
)

func parseNicoMail(mail string) (pos, colorHex, size string) {
	pos = "naka"
	colorHex = "#FFFFFF"
	size = "medium"
	for _, tok := range strings.Fields(strings.ToLower(mail)) {
		switch tok {
		case "ue", "top":
			pos = "ue"
		case "shita", "bottom":
			pos = "shita"
		case "naka":
			pos = "naka"
		case "big":
			size = "big"
		case "small":
			size = "small"
		case "medium":
			size = "medium"
		default:
			if c, ok := nicoColorMap[tok]; ok {
				colorHex = c
			} else if reHexColor.MatchString(tok) {
				colorHex = strings.ToUpper(tok)
			}
		}
	}
	return pos, colorHex, size
}

// ParseNicoComments parses NicoJK XML (.jkl/.xml), JSON arrays, or timestamped text lines.
func ParseNicoComments(raw []byte) []NicoComment {
	trimmed := strings.TrimSpace(strings.TrimPrefix(string(raw), "\xef\xbb\xbf"))
	if trimmed == "" {
		return nil
	}

	// 1. JSON array format
	if strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "{") {
		var list []NicoComment
		if err := json.Unmarshal([]byte(trimmed), &list); err == nil && len(list) > 0 {
			return normalizeNicoComments(list)
		}
		var wrap struct {
			Comments []NicoComment `json:"comments"`
		}
		if err := json.Unmarshal([]byte(trimmed), &wrap); err == nil && len(wrap.Comments) > 0 {
			return normalizeNicoComments(wrap.Comments)
		}
	}

	// 2. NicoNico XML (<packet><chat vpos="..." date="..." mail="...">text</chat></packet> or bare <chat> lines)
	if strings.Contains(trimmed, "<chat") {
		xmlBody := trimmed
		if !strings.Contains(trimmed, "<packet") {
			xmlBody = "<packet>" + trimmed + "</packet>"
		}
		type xmlChat struct {
			Vpos     string `xml:"vpos,attr"`
			Date     string `xml:"date,attr"`
			DateUsec string `xml:"date_usec,attr"`
			Mail     string `xml:"mail,attr"`
			Text     string `xml:",chardata"`
		}
		type xmlPacket struct {
			Chats []xmlChat `xml:"chat"`
		}
		var pkt xmlPacket
		if err := xml.Unmarshal([]byte(xmlBody), &pkt); err == nil && len(pkt.Chats) > 0 {
			// Check if vpos is present; if not, compute relative seconds from minimum date
			hasVpos := false
			var minDate float64 = -1
			for _, ch := range pkt.Chats {
				if strings.TrimSpace(ch.Vpos) != "" {
					hasVpos = true
					break
				}
				if d, err := strconv.ParseFloat(strings.TrimSpace(ch.Date), 64); err == nil && d > 0 {
					if minDate < 0 || d < minDate {
						minDate = d
					}
				}
			}
			out := make([]NicoComment, 0, len(pkt.Chats))
			for _, ch := range pkt.Chats {
				txt := strings.TrimSpace(html.UnescapeString(ch.Text))
				if txt == "" {
					continue
				}
				var tSec float64
				if hasVpos {
					v, err := strconv.ParseFloat(strings.TrimSpace(ch.Vpos), 64)
					if err != nil {
						continue
					}
					tSec = v / 100.0
				} else if minDate >= 0 {
					d, err := strconv.ParseFloat(strings.TrimSpace(ch.Date), 64)
					if err != nil {
						continue
					}
					us, _ := strconv.ParseFloat(strings.TrimSpace(ch.DateUsec), 64)
					tSec = (d - minDate) + us/1e6
				}
				pos, col, sz := parseNicoMail(ch.Mail)
				out = append(out, NicoComment{
					TimeSec: math.Max(0, tSec),
					Text:    txt,
					Pos:     pos,
					Color:   col,
					Size:    sz,
					Mail:    strings.TrimSpace(ch.Mail),
				})
			}
			return normalizeNicoComments(out)
		}
	}

	// 3. Fallback: simple timestamped lines "[MM:SS] comment" or "HH:MM:SS comment"
	var out []NicoComment
	for _, ln := range strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		if m := reSimpleLine.FindStringSubmatch(ln); len(m) == 6 {
			var sec float64
			a, _ := strconv.Atoi(m[1])
			b, _ := strconv.Atoi(m[2])
			if m[3] != "" {
				c, _ := strconv.Atoi(m[3])
				sec = float64(a*3600 + b*60 + c)
			} else {
				sec = float64(a*60 + b)
			}
			if m[4] != "" {
				msStr := m[4]
				for len(msStr) < 3 {
					msStr += "0"
				}
				ms, _ := strconv.Atoi(msStr[:3])
				sec += float64(ms) / 1000.0
			}
			txt := strings.TrimSpace(m[5])
			if txt != "" {
				out = append(out, NicoComment{
					TimeSec: sec,
					Text:    txt,
					Pos:     "naka",
					Color:   "#FFFFFF",
					Size:    "medium",
				})
			}
		}
	}
	return normalizeNicoComments(out)
}

func normalizeNicoComments(in []NicoComment) []NicoComment {
	out := make([]NicoComment, 0, len(in))
	for _, c := range in {
		c.Text = strings.TrimSpace(c.Text)
		if c.Text == "" {
			continue
		}
		if c.TimeSec < 0 {
			c.TimeSec = 0
		}
		if c.Pos != "ue" && c.Pos != "shita" {
			c.Pos = "naka"
		}
		if !reHexColor.MatchString(c.Color) {
			c.Color = "#FFFFFF"
		}
		if c.Size != "big" && c.Size != "small" {
			c.Size = "medium"
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].TimeSec < out[j].TimeSec
	})
	return out
}

func nicoCommentKey(mediaPath string) string {
	clean := strings.ToLower(filepath.Clean(strings.TrimSpace(mediaPath)))
	h := sha1.Sum([]byte(clean))
	return hex.EncodeToString(h[:])[:16]
}

// SaveNicoCommentsForMedia persists NicoNico comments for a media file under cfg.NicoCommentsDir.
func SaveNicoCommentsForMedia(cfg StudioConfig, mediaPath, channel, event string, raw []byte) (string, []NicoComment, error) {
	comments := ParseNicoComments(raw)
	if len(comments) == 0 {
		return "", nil, fmt.Errorf("有効なニコニコ字幕/コメントが見つかりませんでした")
	}
	dir := strings.TrimSpace(cfg.NicoCommentsDir)
	if dir == "" {
		dir = filepath.Join(cfg.TempDir, "NicoComments")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", nil, err
	}
	key := nicoCommentKey(mediaPath)
	outPath := filepath.Join(dir, key+".json")
	payload := map[string]any{
		"mediaPath": mediaPath,
		"channel":   channel,
		"event":     event,
		"count":     len(comments),
		"comments":  comments,
	}
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", nil, err
	}
	if err := os.WriteFile(outPath, b, 0644); err != nil {
		return "", nil, err
	}
	return outPath, comments, nil
}

// LoadNicoCommentsForMedia loads saved NicoNico comments or auto-discovers sidecar .jkl/.xml/.jkc files.
func LoadNicoCommentsForMedia(cfg StudioConfig, mediaPath string) (string, []NicoComment) {
	mediaPath = strings.TrimSpace(mediaPath)
	if mediaPath == "" {
		return "", nil
	}
	dir := strings.TrimSpace(cfg.NicoCommentsDir)
	if dir == "" {
		dir = filepath.Join(cfg.TempDir, "NicoComments")
	}
	savedPath := filepath.Join(dir, nicoCommentKey(mediaPath)+".json")
	if raw, err := os.ReadFile(savedPath); err == nil {
		if comments := ParseNicoComments(raw); len(comments) > 0 {
			return savedPath, comments
		}
	}

	// Auto-discover sidecar NicoJK files next to the media file (.jkl, .xml, .jkc, .nico.json)
	stem := strings.TrimSuffix(mediaPath, filepath.Ext(mediaPath))
	for _, ext := range []string{".jkl", ".xml", ".jkc", ".nico.json"} {
		cand := stem + ext
		if raw, err := os.ReadFile(cand); err == nil {
			if comments := ParseNicoComments(raw); len(comments) > 0 {
				return cand, comments
			}
		}
	}
	return "", nil
}

func hexRGBToASSBGR(hexColor string) string {
	h := strings.TrimPrefix(strings.TrimSpace(hexColor), "#")
	if len(h) != 6 {
		return "FFFFFF"
	}
	return strings.ToUpper(h[4:6] + h[2:4] + h[0:2])
}

func formatASSTime(sec float64) string {
	if sec < 0 {
		sec = 0
	}
	cs := int(math.Round(sec * 100.0))
	h := cs / 360000
	cs %= 360000
	m := cs / 6000
	cs %= 6000
	s := cs / 100
	rem := cs % 100
	return fmt.Sprintf("%d:%02d:%02d.%02d", h, m, s, rem)
}

func escapeASSText(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "{", `\{`)
	s = strings.ReplaceAll(s, "}", `\}`)
	s = strings.ReplaceAll(s, "\r\n", `\N`)
	s = strings.ReplaceAll(s, "\n", `\N`)
	return s
}

// GenerateNicoASS converts NicoNico comments within [startSec, endSec] into an ASS subtitle script
// shifted so that startSec maps to 0:00:00.00 (matching FFmpeg trimmed segment timestamps).
func GenerateNicoASS(comments []NicoComment, width, height int, startSec, endSec float64, opacity float64) string {
	if len(comments) == 0 {
		return ""
	}
	if width <= 0 {
		width = 1920
	}
	if height <= 0 {
		height = 1080
	}
	if opacity <= 0 || opacity > 1 {
		opacity = 0.85
	}
	alphaHex := fmt.Sprintf("%02X", int(math.Round((1.0-opacity)*255.0)))
	baseFontSize := maxInt(20, int(math.Round(float64(height)/16.5)))
	scrollDur := 4.2
	fixedDur := 3.0

	var b strings.Builder
	b.WriteString("[Script Info]\n")
	b.WriteString("ScriptType: v4.00+\n")
	b.WriteString(fmt.Sprintf("PlayResX: %d\n", width))
	b.WriteString(fmt.Sprintf("PlayResY: %d\n", height))
	b.WriteString("ScaledBorderAndShadow: yes\n")
	b.WriteString("Collisions: Normal\n\n")
	b.WriteString("[V4+ Styles]\n")
	b.WriteString("Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding\n")
	b.WriteString(fmt.Sprintf("Style: Nico,Yu Gothic UI,%d,&H%sFFFFFF,&H%sFFFFFF,&H%s000000,&H80000000,-1,0,0,0,100,100,0,0,1,2.5,1,7,10,10,10,1\n\n", baseFontSize, alphaHex, alphaHex, alphaHex))
	b.WriteString("[Events]\n")
	b.WriteString("Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n")

	lanes := maxInt(8, height/(baseFontSize+8))
	nakaLaneFreeAt := make([]float64, lanes)
	ueLaneFreeAt := make([]float64, lanes)
	shitaLaneFreeAt := make([]float64, lanes)

	// Include comments that started slightly before startSec and are still visible at startSec.
	windowStart := startSec - scrollDur
	windowEnd := endSec + 0.5
	emitted := 0

	for _, c := range comments {
		if c.TimeSec < windowStart || c.TimeSec > windowEnd {
			continue
		}
		fs := baseFontSize
		switch c.Size {
		case "big":
			fs = int(math.Round(float64(baseFontSize) * 1.32))
		case "small":
			fs = maxInt(16, int(math.Round(float64(baseFontSize)*0.74)))
		}
		bgr := hexRGBToASSBGR(c.Color)
		escTxt := escapeASSText(c.Text)

		relStart := c.TimeSec - startSec
		dur := scrollDur
		if c.Pos == "ue" || c.Pos == "shita" {
			dur = fixedDur
		}
		relEnd := relStart + dur
		if relEnd <= 0 {
			continue
		}
		// Estimate visual text width in pixels for smooth off-screen exit
		runeCnt := len([]rune(c.Text))
		estTextW := int(math.Round(float64(runeCnt)*float64(fs)*0.92)) + 20

		switch c.Pos {
		case "ue":
			lane := 0
			for i := 0; i < lanes; i++ {
				if ueLaneFreeAt[i] <= c.TimeSec {
					lane = i
					break
				}
				if ueLaneFreeAt[i] < ueLaneFreeAt[lane] {
					lane = i
				}
			}
			ueLaneFreeAt[lane] = c.TimeSec + dur
			y := 12 + lane*(baseFontSize+6)
			tag := fmt.Sprintf(`{\an8\fs%d\c&H%s&\alpha&H%s&\pos(%d,%d)}`, fs, bgr, alphaHex, width/2, y)
			b.WriteString(fmt.Sprintf("Dialogue: 2,%s,%s,Nico,,0,0,0,,%s%s\n", formatASSTime(math.Max(0, relStart)), formatASSTime(relEnd), tag, escTxt))
		case "shita":
			lane := 0
			for i := 0; i < lanes; i++ {
				if shitaLaneFreeAt[i] <= c.TimeSec {
					lane = i
					break
				}
				if shitaLaneFreeAt[i] < shitaLaneFreeAt[lane] {
					lane = i
				}
			}
			shitaLaneFreeAt[lane] = c.TimeSec + dur
			y := height - 16 - lane*(baseFontSize+6)
			tag := fmt.Sprintf(`{\an2\fs%d\c&H%s&\alpha&H%s&\pos(%d,%d)}`, fs, bgr, alphaHex, width/2, y)
			b.WriteString(fmt.Sprintf("Dialogue: 2,%s,%s,Nico,,0,0,0,,%s%s\n", formatASSTime(math.Max(0, relStart)), formatASSTime(relEnd), tag, escTxt))
		default:
			lane := 0
			for i := 0; i < lanes; i++ {
				if nakaLaneFreeAt[i] <= c.TimeSec {
					lane = i
					break
				}
				if nakaLaneFreeAt[i] < nakaLaneFreeAt[lane] {
					lane = i
				}
			}
			// Lane becomes free once the comment's tail clears the right edge (~45% of scroll duration)
			nakaLaneFreeAt[lane] = c.TimeSec + scrollDur*0.45
			y := 12 + lane*(baseFontSize+6)
			x1 := width + 10
			x2 := -estTextW
			// If comment started before startSec, interpolate its x position at t=startSec
			effStart := relStart
			if relStart < 0 {
				frac := (-relStart) / dur
				x1 = int(math.Round(float64(x1) + frac*float64(x2-x1)))
				effStart = 0
			}
			tag := fmt.Sprintf(`{\an7\fs%d\c&H%s&\alpha&H%s&\move(%d,%d,%d,%d)}`, fs, bgr, alphaHex, x1, y, x2, y)
			b.WriteString(fmt.Sprintf("Dialogue: 1,%s,%s,Nico,,0,0,0,,%s%s\n", formatASSTime(effStart), formatASSTime(relEnd), tag, escTxt))
		}
		emitted++
	}
	if emitted == 0 {
		return ""
	}
	return b.String()
}

// EscapeFFmpegFilterPath escapes a file path for FFmpeg's single-quoted ass='...' filter argument.
// In FFmpeg filtergraph syntax, ':' inside single quotes requires '\\:' (two levels of escaping) on Windows drive letters (C\:/...).
func EscapeFFmpegFilterPath(p string) string {
	s := filepath.ToSlash(p)
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `:`, `\\:`)
	s = strings.ReplaceAll(s, `'`, `\\'`)
	return s
}

func normalizeFullwidthASCII(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 'Ａ' && r <= 'Ｚ':
			b.WriteRune(r - 'Ａ' + 'a')
		case r >= 'ａ' && r <= 'ｚ':
			b.WriteRune(r - 'ａ' + 'a')
		case r >= '０' && r <= '９':
			b.WriteRune(r - '０' + '0')
		case r == '－' || r == 'ー' || r == '―':
			b.WriteByte('-')
		case r == '　' || r == ' ' || r == '・':
			// drop spaces/middle dots
		default:
			b.WriteRune(r)
		}
	}
	return strings.ToLower(b.String())
}

// ResolveJikkyoChannelID maps a Japanese broadcast channel name (including full-width names like ＮＨＫ総合１・東京, ＡＴ－Ｘ)
// to its Niconico Jikkyo ID (e.g. "jk1", "jk8", "jk9", "jk211", "jk333").
func ResolveJikkyoChannelID(channelName string) string {
	s := normalizeFullwidthASCII(strings.TrimSpace(channelName))
	if s == "" {
		return ""
	}
	rules := []struct {
		keys []string
		id   string
	}{
		{[]string{"bs11", "bsイレブン"}, "jk211"},
		{[]string{"bs12", "トゥエルビ", "twellv"}, "jk222"},
		{[]string{"bs日テレ"}, "jk141"},
		{[]string{"bs朝日"}, "jk151"},
		{[]string{"bs-tbs", "bstbs"}, "jk161"},
		{[]string{"bsテレ東", "bsジャパン"}, "jk171"},
		{[]string{"bsフジ"}, "jk181"},
		{[]string{"bs松竹東急"}, "jk260"},
		{[]string{"bsよしもと"}, "jk265"},
		{[]string{"bs10", "bsjapanext"}, "jk263"},
		{[]string{"nhkbs", "nhk-bs"}, "jk101"},
		{[]string{"at-x", "atx"}, "jk333"},
		{[]string{"tokyomx", "東京mx", "mx1", "mx2"}, "jk9"},
		{[]string{"nhk総合", "nhkg"}, "jk1"},
		{[]string{"nhkeテレ", "eテレ", "nhk教育"}, "jk2"},
		{[]string{"日本テレビ", "日テレ", "ntv"}, "jk4"},
		{[]string{"テレビ朝日", "テレ朝", "ex"}, "jk5"},
		{[]string{"tbs"}, "jk6"},
		{[]string{"テレビ東京", "テレ東", "tx"}, "jk7"},
		{[]string{"フジテレビ", "フジ", "cx"}, "jk8"},
		{[]string{"テレ玉", "テレビ埼玉"}, "jk10"},
		{[]string{"tvk", "テレビ神奈川"}, "jk11"},
		{[]string{"チバテレ", "千葉テレビ"}, "jk12"},
	}
	for _, r := range rules {
		for _, k := range r.keys {
			if strings.Contains(s, k) {
				return r.id
			}
		}
	}
	return ""
}

var (
	reChatElem     = regexp.MustCompile(`<chat\s+([^>]+)>(.*?)</chat>`)
	reAttrDate     = regexp.MustCompile(`\bdate="([0-9]+)"`)
	reAttrDateUsec = regexp.MustCompile(`\bdate_usec="([0-9]+)"`)
	reAttrMail     = regexp.MustCompile(`\bmail="([^"]*)"`)
)

// ParseNicoCommentsWindow parses NicoJK / KakoLog <chat date="..." date_usec="..." mail="...">text</chat>
// line-by-line (resilient against unescaped '&' or '<' in real NicoJK logs) within [startUnix, endUnix].
func ParseNicoCommentsWindow(raw []byte, startUnix, endUnix int64) []NicoComment {
	trimmed := strings.TrimSpace(strings.TrimPrefix(string(raw), "\xef\xbb\xbf"))
	if trimmed == "" || !strings.Contains(trimmed, "<chat") {
		return nil
	}
	minT := float64(startUnix) - 5.0
	maxT := float64(endUnix) + 5.0
	matches := reChatElem.FindAllStringSubmatch(trimmed, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make([]NicoComment, 0, len(matches))
	for _, m := range matches {
		attrs := m[1]
		txt := strings.TrimSpace(html.UnescapeString(m[2]))
		if txt == "" {
			continue
		}
		dm := reAttrDate.FindStringSubmatch(attrs)
		if len(dm) < 2 {
			continue
		}
		d, err := strconv.ParseFloat(dm[1], 64)
		if err != nil || d <= 0 {
			continue
		}
		var us float64
		if um := reAttrDateUsec.FindStringSubmatch(attrs); len(um) >= 2 {
			us, _ = strconv.ParseFloat(um[1], 64)
		}
		absSec := d + us/1e6
		if startUnix > 0 && endUnix > startUnix {
			if absSec < minT || absSec > maxT {
				continue
			}
		}
		rel := absSec - float64(startUnix)
		if rel < 0 {
			rel = 0
		}
		mail := ""
		if mm := reAttrMail.FindStringSubmatch(attrs); len(mm) >= 2 {
			mail = html.UnescapeString(mm[1])
		}
		pos, col, sz := parseNicoMail(mail)
		out = append(out, NicoComment{
			TimeSec: rel,
			Text:    txt,
			Pos:     pos,
			Color:   col,
			Size:    sz,
			Mail:    strings.TrimSpace(mail),
		})
	}
	return normalizeNicoComments(out)
}

func saveNicoCommentsStruct(cfg StudioConfig, mediaPath, channel, event, source string, comments []NicoComment) (string, error) {
	if len(comments) == 0 {
		return "", fmt.Errorf("no comments to save")
	}
	dir := strings.TrimSpace(cfg.NicoCommentsDir)
	if dir == "" {
		dir = filepath.Join(cfg.TempDir, "NicoComments")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	outPath := filepath.Join(dir, nicoCommentKey(mediaPath)+".json")
	payload := map[string]any{
		"mediaPath": mediaPath,
		"channel":   channel,
		"event":     event,
		"source":    source,
		"count":     len(comments),
		"comments":  comments,
	}
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(outPath, b, 0644); err != nil {
		return "", err
	}
	return outPath, nil
}

// FindLocalNicoJKComments searches local TVTest NicoJK log folders for jk<id> logs overlapping [startUnix, endUnix].
func FindLocalNicoJKComments(baseDir string, cfg StudioConfig, jkID string, startUnix, endUnix int64) (string, []NicoComment) {
	if jkID == "" || startUnix <= 0 || endUnix <= startUnix {
		return "", nil
	}
	var roots []string
	if d := strings.TrimSpace(cfg.NicoJKLogDir); d != "" {
		roots = append(roots, d)
	}
	parentDir := filepath.Dir(filepath.Clean(baseDir))
	roots = append(roots,
		filepath.Join(baseDir, "Plugins", "NicoJK"),
		filepath.Join(parentDir, "TVTest64", "Plugins", "NicoJK"),
		filepath.Join(parentDir, "TVTest", "Plugins", "NicoJK"),
		filepath.Join(parentDir, "Plugins", "NicoJK"),
	)
	// Auto-scan sibling TVTest folders under parentDir for Plugins\NicoJK and NicoJK.ini logfileFolder=
	if sibs, err := os.ReadDir(parentDir); err == nil {
		for _, sib := range sibs {
			if !sib.IsDir() {
				continue
			}
			tvtDir := filepath.Join(parentDir, sib.Name())
			roots = append(roots, filepath.Join(tvtDir, "Plugins", "NicoJK"))
			iniP := filepath.Join(tvtDir, "Plugins", "NicoJK.ini")
			if rawIni, iErr := os.ReadFile(iniP); iErr == nil {
				for _, ln := range strings.Split(strings.ReplaceAll(string(rawIni), "\r\n", "\n"), "\n") {
					ln = strings.TrimSpace(ln)
					if strings.HasPrefix(ln, ";") || strings.HasPrefix(ln, "#") {
						continue
					}
					if eq := strings.IndexByte(ln, '='); eq > 0 && strings.EqualFold(strings.TrimSpace(ln[:eq]), "logfileFolder") {
						v := strings.TrimSpace(ln[eq+1:])
						if v != "" {
							if filepath.IsAbs(v) {
								roots = append(roots, v)
							} else {
								roots = append(roots, filepath.Join(tvtDir, v))
							}
						}
					}
				}
			}
		}
	}
	seenRoot := make(map[string]bool)
	for _, root := range roots {
		cleanRoot := filepath.Clean(root)
		key := strings.ToLower(cleanRoot)
		if seenRoot[key] {
			continue
		}
		seenRoot[key] = true
		chDir := filepath.Join(cleanRoot, jkID)
		entries, err := os.ReadDir(chDir)
		if err != nil {
			continue
		}
		var all []NicoComment
		matchedFile := ""
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			low := strings.ToLower(name)
			if !strings.HasSuffix(low, ".txt") && !strings.HasSuffix(low, ".jkl") && !strings.HasSuffix(low, ".xml") {
				continue
			}
			// NicoJK names log files by start Unix timestamp (e.g. 1764890000.txt)
			stem := strings.TrimSuffix(name, filepath.Ext(name))
			if ts, pErr := strconv.ParseInt(stem, 10, 64); pErr == nil {
				if ts > endUnix+3600 || ts < startUnix-86400 {
					continue
				}
			}
			full := filepath.Join(chDir, name)
			raw, rErr := os.ReadFile(full)
			if rErr != nil {
				continue
			}
			if c := ParseNicoCommentsWindow(raw, startUnix, endUnix); len(c) > 0 {
				all = append(all, c...)
				if matchedFile == "" {
					matchedFile = full
				}
			}
		}
		if len(all) > 0 {
			return matchedFile, normalizeNicoComments(all)
		}
	}
	return "", nil
}

// FetchKakoLogNicoComments fetches past Jikkyo comments via the public jikkyo.tsukumijima.net KakoLog API.
func FetchKakoLogNicoComments(jkID string, startUnix, endUnix int64) ([]NicoComment, error) {
	if jkID == "" || startUnix <= 0 || endUnix <= startUnix {
		return nil, fmt.Errorf("invalid jikkyo range")
	}
	u := fmt.Sprintf("https://jikkyo.tsukumijima.net/api/kakolog/%s?starttime=%d&endtime=%d&format=xml", jkID, startUnix, endUnix)
	client := &http.Client{Timeout: 8 * time.Second}
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "TVTClipStudio/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("kakolog HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return nil, err
	}
	comments := ParseNicoCommentsWindow(body, startUnix, endUnix)
	if len(comments) == 0 {
		return nil, fmt.Errorf("no comments in kakolog response")
	}
	return comments, nil
}

// AutoSaveNicoCommentsForSession automatically locates/fetches and persists NicoNico comments
// when a media session is loaded in Studio (saved cache -> sidecar -> local NicoJK -> KakoLog API).
func AutoSaveNicoCommentsForSession(baseDir string, cfg StudioConfig, mediaPath, channel, event, capturedAt string, durationSec float64) (string, string, []NicoComment) {
	mediaPath = strings.TrimSpace(mediaPath)
	if mediaPath == "" {
		return "", "", nil
	}
	// 1. Check already persisted JSON or sidecar (.jkl/.xml/.jkc)
	if existingPath, existing := LoadNicoCommentsForMedia(cfg, mediaPath); len(existing) > 0 {
		dir := strings.TrimSpace(cfg.NicoCommentsDir)
		if dir == "" {
			dir = filepath.Join(cfg.TempDir, "NicoComments")
		}
		persistedPath := filepath.Join(dir, nicoCommentKey(mediaPath)+".json")
		if !strings.EqualFold(filepath.Clean(existingPath), filepath.Clean(persistedPath)) {
			if sp, err := saveNicoCommentsStruct(cfg, mediaPath, channel, event, "sidecar", existing); err == nil {
				return sp, "sidecar", existing
			}
		}
		return existingPath, "cached", existing
	}

	jkID := ResolveJikkyoChannelID(channel)
	if jkID == "" {
		jkID = ResolveJikkyoChannelID(event)
	}
	if jkID == "" || durationSec <= 0 {
		return "", "", nil
	}
	zeroT := 0.0
	startDT := ResolveCaptureDateTime(capturedAt, &zeroT, durationSec)
	endDT := startDT.Add(time.Duration(durationSec * float64(time.Second)))
	startUnix := startDT.Unix()
	endUnix := endDT.Unix()

	// 2. Local TVTest NicoJK log folder
	if _, localC := FindLocalNicoJKComments(baseDir, cfg, jkID, startUnix, endUnix); len(localC) > 0 {
		if sp, err := saveNicoCommentsStruct(cfg, mediaPath, channel, event, "nicojk_local", localC); err == nil {
			return sp, "nicojk_local", localC
		}
	}

	// 3. Public Jikkyo KakoLog API (when enabled)
	if cfg.AutoFetchNicoComments {
		if apiC, err := FetchKakoLogNicoComments(jkID, startUnix, endUnix); err == nil && len(apiC) > 0 {
			if sp, sErr := saveNicoCommentsStruct(cfg, mediaPath, channel, event, "kakolog_api", apiC); sErr == nil {
				return sp, "kakolog_api", apiC
			}
		}
	}
	return "", "", nil
}

package main

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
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
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	kakoLogBaseURL      = "https://jikkyo.tsukumijima.net"
	nxJikkyoBaseURL     = "https://nx-jikkyo.tsukumijima.net"
	nicoNowFunc         = time.Now
	nicoHTTPClient      = &http.Client{Timeout: 12 * time.Second}
	jstLocation         = time.FixedZone("JST", 9*3600)
	errKakoLogTooRecent = errors.New("kakolog window too recent")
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

var reSimpleLine = regexp.MustCompile(`^\[?(\d{1,2}):(\d{2})(?::(\d{2}))?(?:[.,](\d{1,3}))?\]?\s+(.+)$`)

func isASCIIHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isHexColor7(s string) bool {
	if len(s) != 7 || s[0] != '#' {
		return false
	}
	return isASCIIHexDigit(s[1]) && isASCIIHexDigit(s[2]) && isASCIIHexDigit(s[3]) &&
		isASCIIHexDigit(s[4]) && isASCIIHexDigit(s[5]) && isASCIIHexDigit(s[6])
}

func parseNicoMail(mail string) (pos, colorHex, size string) {
	pos = "naka"
	colorHex = "#FFFFFF"
	size = "medium"
	i := 0
	n := len(mail)
	var low [16]byte
	for i < n {
		for i < n {
			b := mail[i]
			if b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f' {
				i++
				continue
			}
			if b >= utf8.RuneSelf {
				r, sz := utf8.DecodeRuneInString(mail[i:])
				if unicode.IsSpace(r) {
					i += sz
					continue
				}
			}
			break
		}
		if i >= n {
			break
		}
		start := i
		hasNonASCII := false
		hasUpper := false
		for i < n {
			b := mail[i]
			if b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f' {
				break
			}
			if b >= utf8.RuneSelf {
				r, sz := utf8.DecodeRuneInString(mail[i:])
				if unicode.IsSpace(r) {
					break
				}
				hasNonASCII = true
				i += sz
				continue
			}
			if b >= 'A' && b <= 'Z' {
				hasUpper = true
			}
			i++
		}
		if hasNonASCII {
			continue
		}
		tokLen := i - start
		if tokLen <= 0 || tokLen > len(low) {
			continue
		}
		var tok string
		if !hasUpper {
			tok = mail[start:i]
		} else {
			for k := 0; k < tokLen; k++ {
				c := mail[start+k]
				if c >= 'A' && c <= 'Z' {
					c += 'a' - 'A'
				}
				low[k] = c
			}
			tok = string(low[:tokLen])
		}
		switch tok {
		case "184":
			// Common anonymous flag; skip map lookup.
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
		case "white":
			colorHex = "#FFFFFF"
		case "red":
			colorHex = "#FF0000"
		case "pink":
			colorHex = "#FF8080"
		case "orange":
			colorHex = "#FFC000"
		case "yellow":
			colorHex = "#FFFF00"
		case "green":
			colorHex = "#00FF00"
		case "cyan":
			colorHex = "#00FFFF"
		case "blue":
			colorHex = "#0000FF"
		case "purple":
			colorHex = "#C000FF"
		case "black":
			colorHex = "#000000"
		default:
			if tokLen == 7 && tok[0] == '#' {
				if isASCIIHexDigit(tok[1]) && isASCIIHexDigit(tok[2]) && isASCIIHexDigit(tok[3]) &&
					isASCIIHexDigit(tok[4]) && isASCIIHexDigit(tok[5]) && isASCIIHexDigit(tok[6]) {
					if !hasUpper {
						var up [7]byte
						up[0] = '#'
						for k := 1; k < 7; k++ {
							c := tok[k]
							if c >= 'a' && c <= 'f' {
								c -= 'a' - 'A'
							}
							up[k] = c
						}
						colorHex = string(up[:])
					} else {
						var up [7]byte
						up[0] = '#'
						for k := 1; k < 7; k++ {
							c := low[k]
							if c >= 'a' && c <= 'f' {
								c -= 'a' - 'A'
							}
							up[k] = c
						}
						colorHex = string(up[:])
					}
				}
			} else if c, ok := nicoColorMap[tok]; ok {
				colorHex = c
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
		if !isHexColor7(c.Color) {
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
	if err := atomicWriteFile(outPath, b, 0644); err != nil {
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
	baseFontSize := max(20, int(math.Round(float64(height)/16.5)))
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

	lanes := max(8, height/(baseFontSize+8))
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
			fs = max(16, int(math.Round(float64(baseFontSize)*0.74)))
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
		{[]string{"bsアニマックス", "アニマックス"}, "jk236"},
		{[]string{"wowowprime", "wowowプライム"}, "jk191"},
		{[]string{"wowowlive", "wowowライブ"}, "jk192"},
		{[]string{"wowowcinema", "wowowシネマ"}, "jk193"},
		{[]string{"wowowplus", "wowowプラス"}, "jk252"},
		{[]string{"bs日テレ"}, "jk141"},
		{[]string{"bs朝日"}, "jk151"},
		{[]string{"bs-tbs", "bstbs"}, "jk161"},
		{[]string{"bsテレ東", "bsジャパン"}, "jk171"},
		{[]string{"bsフジ"}, "jk181"},
		{[]string{"j:combs", "j：combs", "jcombs", "bs松竹東急"}, "jk260"},
		{[]string{"bsよしもと"}, "jk265"},
		{[]string{"nhkbsプレミアム4k", "nhkbsp4k", "bsp4k", "bsプレミアム", "bs103"}, "jk103"},
		{[]string{"nhkbs", "nhk-bs", "bs101"}, "jk101"},
		{[]string{"bs10スタ-", "スタ-チャンネル"}, "jk201"},
		{[]string{"bs10"}, "jk200"},
		{[]string{"bsjapanext"}, "jk263"},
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
		{[]string{"サンテレビ", "suntv"}, "jk13"},
		{[]string{"kbs京都"}, "jk14"},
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
	reChatElem     = regexp.MustCompile(`(?s)<chat\s+([^>]+)>(.*?)</chat>`)
	reXMLError     = regexp.MustCompile(`(?s)<error>(.*?)</error>`)
	reAttrDate     = regexp.MustCompile(`\bdate="([0-9]+)"`)
	reAttrDateUsec = regexp.MustCompile(`\bdate_usec="([0-9]+)"`)
	reAttrMail     = regexp.MustCompile(`\bmail="([^"]*)"`)
)

func isChatSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

func extractNicoChatAttrs(attrs string) (dateStr, usecStr, mailStr string, hasDate, hasUsec, hasMail bool) {
	i := 0
	n := len(attrs)
	for i < n {
		for i < n && isChatSpace(attrs[i]) {
			i++
		}
		if i >= n {
			break
		}
		keyStart := i
		for i < n && attrs[i] != '=' && !isChatSpace(attrs[i]) {
			i++
		}
		key := attrs[keyStart:i]
		if i >= n || attrs[i] != '=' {
			continue
		}
		i++ // skip '='
		if i >= n {
			break
		}
		var val string
		if attrs[i] == '"' || attrs[i] == '\'' {
			q := attrs[i]
			i++
			valStart := i
			end := strings.IndexByte(attrs[valStart:], q)
			if end < 0 {
				break
			}
			val = attrs[valStart : valStart+end]
			i = valStart + end + 1
		} else {
			valStart := i
			for i < n && !isChatSpace(attrs[i]) {
				i++
			}
			val = attrs[valStart:i]
		}
		switch key {
		case "date":
			if !hasDate {
				dateStr, hasDate = val, true
			}
		case "date_usec":
			if !hasUsec {
				usecStr, hasUsec = val, true
			}
		case "mail":
			if !hasMail {
				mailStr, hasMail = val, true
			}
		}
	}
	return dateStr, usecStr, mailStr, hasDate, hasUsec, hasMail
}

func extractChatAttr(attrs, name string) (string, bool) {
	needle := name + `="`
	nlen := len(needle)
	cur := 0
	for cur < len(attrs) {
		pos := strings.Index(attrs[cur:], needle)
		if pos < 0 {
			return "", false
		}
		abs := cur + pos
		if abs == 0 || isChatSpace(attrs[abs-1]) {
			valStart := abs + nlen
			end := strings.IndexByte(attrs[valStart:], '"')
			if end < 0 {
				return "", false
			}
			return attrs[valStart : valStart+end], true
		}
		cur = abs + 1
	}
	return "", false
}

func parseASCIIUint64(s string) (int64, bool) {
	if len(s) == 0 || len(s) > 18 {
		return 0, false
	}
	var v int64
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		v = v*10 + int64(c-'0')
	}
	return v, true
}

func unescapeHTMLFast(s string) string {
	idx := strings.IndexByte(s, '&')
	if idx < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	last := 0
	for {
		b.WriteString(s[last:idx])
		rest := s[idx:]
		switch {
		case strings.HasPrefix(rest, "&amp;"):
			b.WriteByte('&')
			last = idx + 5
		case strings.HasPrefix(rest, "&lt;"):
			b.WriteByte('<')
			last = idx + 4
		case strings.HasPrefix(rest, "&gt;"):
			b.WriteByte('>')
			last = idx + 4
		case strings.HasPrefix(rest, "&quot;"):
			b.WriteByte('"')
			last = idx + 6
		case strings.HasPrefix(rest, "&apos;"):
			b.WriteByte('\'')
			last = idx + 6
		case strings.HasPrefix(rest, "&#39;"):
			b.WriteByte('\'')
			last = idx + 5
		case strings.HasPrefix(rest, "&#10;"):
			b.WriteByte('\n')
			last = idx + 5
		case strings.HasPrefix(rest, "&#13;"):
			b.WriteByte('\r')
			last = idx + 5
		default:
			return html.UnescapeString(s)
		}
		next := strings.IndexByte(s[last:], '&')
		if next < 0 {
			b.WriteString(s[last:])
			return b.String()
		}
		idx = last + next
	}
}

func forEachChatElement(text string, fn func(attrs, body string)) {
	cur := 0
	for cur < len(text) {
		pos := strings.Index(text[cur:], "<chat")
		if pos < 0 {
			return
		}
		abs := cur + pos
		after := abs + 5
		if after >= len(text) || !isChatSpace(text[after]) {
			cur = after
			continue
		}
		attrStart := after + 1
		for attrStart < len(text) && isChatSpace(text[attrStart]) {
			attrStart++
		}
		gtRel := strings.IndexByte(text[attrStart:], '>')
		if gtRel < 0 {
			return
		}
		gt := attrStart + gtRel
		endRel := strings.Index(text[gt+1:], "</chat>")
		if endRel < 0 {
			return
		}
		bodyStart := gt + 1
		bodyEnd := bodyStart + endRel
		fn(text[attrStart:gt], text[bodyStart:bodyEnd])
		cur = bodyEnd + 7
	}
}

// ParseNicoCommentsWindow parses NicoJK / KakoLog <chat date="..." date_usec="..." mail="...">text</chat>
// line-by-line (resilient against unescaped '&' or '<' in real NicoJK logs) within [startUnix, endUnix].
func ParseNicoCommentsWindow(raw []byte, startUnix, endUnix int64) []NicoComment {
	trimmed := strings.TrimSpace(strings.TrimPrefix(string(raw), "\xef\xbb\xbf"))
	if trimmed == "" || !strings.Contains(trimmed, "<chat") {
		return nil
	}
	minT := float64(startUnix) - 5.0
	maxT := float64(endUnix) + 5.0
	out := make([]NicoComment, 0, min(512, strings.Count(trimmed, "<chat")))
	forEachChatElement(trimmed, func(attrs, body string) {
		txt := strings.TrimSpace(unescapeHTMLFast(body))
		if txt == "" {
			return
		}
		ds, ok := extractChatAttr(attrs, "date")
		if !ok {
			return
		}
		dInt, ok := parseASCIIUint64(ds)
		if !ok || dInt <= 0 {
			return
		}
		var usInt int64
		if usStr, okU := extractChatAttr(attrs, "date_usec"); okU {
			usInt, _ = parseASCIIUint64(usStr)
		}
		absSec := float64(dInt) + float64(usInt)/1e6
		if startUnix > 0 && endUnix > startUnix {
			if absSec < minT || absSec > maxT {
				return
			}
		}
		rel := absSec - float64(startUnix)
		if rel < 0 {
			rel = 0
		}
		mail := ""
		if ms, okM := extractChatAttr(attrs, "mail"); okM {
			mail = unescapeHTMLFast(ms)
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
	})
	if len(out) == 0 {
		return nil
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
	if err := atomicWriteFile(outPath, b, 0644); err != nil {
		return "", err
	}
	return outPath, nil
}

func collectNicoJKRoots(baseDir string, cfg StudioConfig) []string {
	var rawRoots []string
	if d := strings.TrimSpace(cfg.NicoJKLogDir); d != "" {
		rawRoots = append(rawRoots, d)
	}
	parentDir := filepath.Dir(filepath.Clean(baseDir))
	rawRoots = append(rawRoots,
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
			rawRoots = append(rawRoots, filepath.Join(tvtDir, "Plugins", "NicoJK"))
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
								rawRoots = append(rawRoots, v)
							} else {
								rawRoots = append(rawRoots, filepath.Join(tvtDir, v))
							}
						}
					}
				}
			}
		}
	}
	seenRoot := make(map[string]bool, len(rawRoots))
	out := make([]string, 0, len(rawRoots))
	for _, root := range rawRoots {
		cleanRoot := filepath.Clean(root)
		key := strings.ToLower(cleanRoot)
		if seenRoot[key] {
			continue
		}
		seenRoot[key] = true
		out = append(out, cleanRoot)
	}
	return out
}

// HasLocalNicoJKLogDir checks whether any configured/auto-detected NicoJK root exists and whether jkID subdir exists.
func HasLocalNicoJKLogDir(baseDir string, cfg StudioConfig, jkID string) (hasRoot bool, hasChannelDir bool) {
	for _, cleanRoot := range collectNicoJKRoots(baseDir, cfg) {
		info, err := os.Stat(cleanRoot)
		if err != nil || !info.IsDir() {
			continue
		}
		hasRoot = true
		if jkID != "" {
			if cInfo, cErr := os.Stat(filepath.Join(cleanRoot, jkID)); cErr == nil && cInfo.IsDir() {
				return true, true
			}
		}
	}
	return hasRoot, false
}

type cachedNicoChat struct {
	absSec float64
	text   string
	pos    string
	color  string
	size   string
	mail   string
}

type nicoJKFileCacheEntry struct {
	size     int64
	modNano  int64
	tailBuf  []byte
	chats    []cachedNicoChat
	lastUsed time.Time
}

var (
	nicoJKCacheMu sync.Mutex
	nicoJKCache   = make(map[string]*nicoJKFileCacheEntry)
)

func parseNicoChatsChunk(raw []byte) ([]cachedNicoChat, []byte) {
	if len(raw) == 0 {
		return nil, nil
	}
	text := strings.TrimPrefix(string(raw), "\xef\xbb\xbf")
	if !strings.Contains(text, "<chat") {
		return nil, nil
	}
	var tail []byte
	parsePart := text
	// Preserve any trailing incomplete <chat element so incremental appends never split a tag.
	if lastOpen := strings.LastIndex(text, "<chat"); lastOpen >= 0 {
		if !strings.Contains(text[lastOpen:], "</chat>") {
			tail = []byte(text[lastOpen:])
			parsePart = text[:lastOpen]
		}
	}
	out := make([]cachedNicoChat, 0, strings.Count(parsePart, "<chat"))
	forEachChatElement(parsePart, func(attrs, body string) {
		txt := strings.TrimSpace(unescapeHTMLFast(body))
		if txt == "" {
			return
		}
		ds, usStr, ms, ok, okU, okM := extractNicoChatAttrs(attrs)
		if !ok {
			return
		}
		dInt, ok := parseASCIIUint64(ds)
		if !ok || dInt <= 0 {
			return
		}
		var usInt int64
		if okU {
			usInt, _ = parseASCIIUint64(usStr)
		}
		mail := ""
		if okM {
			mail = unescapeHTMLFast(ms)
		}
		pos, col, sz := parseNicoMail(mail)
		out = append(out, cachedNicoChat{
			absSec: float64(dInt) + float64(usInt)/1e6,
			text:   txt,
			pos:    pos,
			color:  col,
			size:   sz,
			mail:   strings.TrimSpace(mail),
		})
	})
	if len(out) == 0 {
		return nil, tail
	}
	return out, tail
}

func readCachedNicoJKWindow(fullPath string, startUnix, endUnix int64) []NicoComment {
	fi, err := os.Stat(fullPath)
	if err != nil || fi.IsDir() {
		return nil
	}
	key := strings.ToLower(filepath.Clean(fullPath))
	sz := fi.Size()
	modNano := fi.ModTime().UnixNano()

	nicoJKCacheMu.Lock()
	ent, ok := nicoJKCache[key]
	var chats []cachedNicoChat
	if ok && ent.size == sz && ent.modNano == modNano {
		ent.lastUsed = time.Now()
		chats = ent.chats
		nicoJKCacheMu.Unlock()
	} else if ok && sz > ent.size {
		prevSize := ent.size
		prevTail := append([]byte(nil), ent.tailBuf...)
		prevChats := ent.chats
		nicoJKCacheMu.Unlock()

		f, oErr := os.Open(fullPath)
		if oErr != nil {
			return nil
		}
		if _, sErr := f.Seek(prevSize, io.SeekStart); sErr != nil {
			_ = f.Close()
			return nil
		}
		appended, rErr := io.ReadAll(f)
		_ = f.Close()
		if rErr != nil {
			return nil
		}
		var chunk []byte
		if len(prevTail) > 0 {
			chunk = make([]byte, len(prevTail)+len(appended))
			copy(chunk, prevTail)
			copy(chunk[len(prevTail):], appended)
		} else {
			chunk = appended
		}
		added, newTail := parseNicoChatsChunk(chunk)
		merged := make([]cachedNicoChat, len(prevChats)+len(added))
		copy(merged, prevChats)
		copy(merged[len(prevChats):], added)

		nicoJKCacheMu.Lock()
		nicoJKCache[key] = &nicoJKFileCacheEntry{
			size:     sz,
			modNano:  modNano,
			tailBuf:  newTail,
			chats:    merged,
			lastUsed: time.Now(),
		}
		chats = merged
		nicoJKCacheMu.Unlock()
	} else {
		nicoJKCacheMu.Unlock()
		raw, rErr := os.ReadFile(fullPath)
		if rErr != nil {
			return nil
		}
		parsed, newTail := parseNicoChatsChunk(raw)
		nicoJKCacheMu.Lock()
		if len(nicoJKCache) >= 16 {
			var oldestKey string
			var oldestAt time.Time
			for k, v := range nicoJKCache {
				if oldestKey == "" || v.lastUsed.Before(oldestAt) {
					oldestKey = k
					oldestAt = v.lastUsed
				}
			}
			if oldestKey != "" {
				delete(nicoJKCache, oldestKey)
			}
		}
		nicoJKCache[key] = &nicoJKFileCacheEntry{
			size:     sz,
			modNano:  modNano,
			tailBuf:  newTail,
			chats:    parsed,
			lastUsed: time.Now(),
		}
		chats = parsed
		nicoJKCacheMu.Unlock()
	}

	if len(chats) == 0 {
		return nil
	}
	minT := float64(startUnix) - 5.0
	maxT := float64(endUnix) + 5.0
	var out []NicoComment
	for _, ch := range chats {
		if startUnix > 0 && endUnix > startUnix {
			if ch.absSec < minT || ch.absSec > maxT {
				continue
			}
		}
		rel := ch.absSec - float64(startUnix)
		if rel < 0 {
			rel = 0
		}
		out = append(out, NicoComment{
			TimeSec: rel,
			Text:    ch.text,
			Pos:     ch.pos,
			Color:   ch.color,
			Size:    ch.size,
			Mail:    ch.mail,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return normalizeNicoComments(out)
}

// FindLocalNicoJKComments searches local TVTest NicoJK log folders for jk<id> logs overlapping [startUnix, endUnix].
func FindLocalNicoJKComments(baseDir string, cfg StudioConfig, jkID string, startUnix, endUnix int64) (string, []NicoComment) {
	if jkID == "" || startUnix <= 0 || endUnix <= startUnix {
		return "", nil
	}
	for _, cleanRoot := range collectNicoJKRoots(baseDir, cfg) {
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
			if c := readCachedNicoJKWindow(full, startUnix, endUnix); len(c) > 0 {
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
	const (
		marginSec      int64 = 5
		clockSafetySec int64 = 15
		maxSpanSec     int64 = 3*86400 - 60
	)
	reqStart := startUnix - marginSec
	if reqStart < 1 {
		reqStart = 1
	}
	reqEnd := endUnix + marginSec
	maxAllowedEnd := nicoNowFunc().Unix() - clockSafetySec
	if reqEnd > maxAllowedEnd {
		reqEnd = maxAllowedEnd
	}
	if reqEnd <= reqStart {
		return nil, errKakoLogTooRecent
	}
	if reqEnd-reqStart > maxSpanSec {
		reqEnd = reqStart + maxSpanSec
	}

	base := strings.TrimRight(kakoLogBaseURL, "/")
	fetchRange := func(qStart, qEnd int64) ([]byte, string, error) {
		u := fmt.Sprintf("%s/api/kakolog/%s?starttime=%d&endtime=%d&format=xml", base, jkID, qStart, qEnd)
		req, err := http.NewRequest("GET", u, nil)
		if err != nil {
			return nil, "", err
		}
		req.Header.Set("User-Agent", "TVTClipStudio/1.0")
		resp, err := nicoHTTPClient.Do(req)
		if err != nil {
			return nil, "", err
		}
		defer resp.Body.Close()
		dateHdr := resp.Header.Get("Date")
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, dateHdr, fmt.Errorf("kakolog HTTP %d", resp.StatusCode)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
		return body, dateHdr, err
	}

	body, dateHdr, err := fetchRange(reqStart, reqEnd)
	if err != nil {
		return nil, err
	}
	if m := reXMLError.FindSubmatch(body); len(m) >= 2 {
		errMsg := strings.TrimSpace(html.UnescapeString(string(m[1])))
		if srvTime, pErr := http.ParseTime(dateHdr); pErr == nil {
			srvSafe := srvTime.Unix() - 5
			if srvSafe <= reqStart {
				return nil, errKakoLogTooRecent
			}
			if srvSafe < reqEnd {
				body2, _, err2 := fetchRange(reqStart, srvSafe)
				if err2 != nil {
					return nil, err2
				}
				if m2 := reXMLError.FindSubmatch(body2); len(m2) >= 2 {
					errMsg2 := strings.TrimSpace(html.UnescapeString(string(m2[1])))
					return nil, fmt.Errorf("kakolog error: %s", errMsg2)
				}
				body = body2
			} else {
				return nil, fmt.Errorf("kakolog error: %s", errMsg)
			}
		} else {
			return nil, fmt.Errorf("kakolog error: %s", errMsg)
		}
	}

	comments := ParseNicoCommentsWindow(body, startUnix, endUnix)
	if len(comments) == 0 {
		return nil, nil
	}
	return comments, nil
}

func parseNXJikkyoTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	for _, layout := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02T15:04:05.999999", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, jstLocation); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func fetchNXThreadComments(base, threadID string, startUnix, endUnix int64) ([]NicoComment, error) {
	u := fmt.Sprintf("%s/api/v1/threads/%s", base, threadID)
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "TVTClipStudio/1.0")
	resp, err := nicoHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("nx-jikkyo thread HTTP %d", resp.StatusCode)
	}

	dec := json.NewDecoder(io.LimitReader(resp.Body, 48*1024*1024))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, fmt.Errorf("unexpected nx-jikkyo response shape")
	}

	minT := float64(startUnix) - 5.0
	maxT := float64(endUnix) + 5.0
	type nxComment struct {
		Date    string `json:"date"`
		Mail    string `json:"mail"`
		Content string `json:"content"`
	}
	var out []NicoComment
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := kTok.(string)
		if key != "comments" {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil, err
			}
			continue
		}
		valTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if valTok == nil {
			continue
		}
		delim, ok := valTok.(json.Delim)
		if !ok || delim != '[' {
			continue
		}
		for dec.More() {
			var c nxComment
			if err := dec.Decode(&c); err != nil {
				return nil, err
			}
			txt := strings.TrimSpace(c.Content)
			if txt == "" {
				continue
			}
			dt, ok := parseNXJikkyoTime(c.Date)
			if !ok {
				continue
			}
			absSec := float64(dt.UnixNano()) / 1e9
			if absSec < minT || absSec > maxT {
				continue
			}
			rel := math.Max(0, absSec-float64(startUnix))
			pos, col, sz := parseNicoMail(c.Mail)
			out = append(out, NicoComment{
				TimeSec: rel,
				Text:    txt,
				Pos:     pos,
				Color:   col,
				Size:    sz,
				Mail:    strings.TrimSpace(c.Mail),
			})
		}
		if _, err := dec.Token(); err != nil { // closing ']'
			return nil, err
		}
	}
	return out, nil
}

// FetchNXJikkyoNicoComments fetches real-time/recent Jikkyo comments from NX-Jikkyo thread API.
func FetchNXJikkyoNicoComments(jkID string, startUnix, endUnix int64) ([]NicoComment, error) {
	if jkID == "" || startUnix <= 0 || endUnix <= startUnix {
		return nil, fmt.Errorf("invalid jikkyo range")
	}
	base := strings.TrimRight(nxJikkyoBaseURL, "/")
	u := fmt.Sprintf("%s/api/v1/channels/%s/threads", base, jkID)
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "TVTClipStudio/1.0")
	resp, err := nicoHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	body, rErr := func() ([]byte, error) {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return nil, nil
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("nx-jikkyo threads HTTP %d", resp.StatusCode)
		}
		return io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	}()
	if rErr != nil {
		return nil, rErr
	}
	if len(body) == 0 {
		return nil, nil
	}

	type nxThread struct {
		ID      int64  `json:"id"`
		StartAt string `json:"start_at"`
		EndAt   string `json:"end_at"`
		Status  string `json:"status"`
	}
	var threads []nxThread
	if err := json.Unmarshal(body, &threads); err != nil {
		return nil, err
	}

	winStart := startUnix - 5
	winEnd := endUnix + 5
	var targetIDs []string
	for _, th := range threads {
		if strings.EqualFold(th.Status, "UPCOMING") || th.ID <= 0 {
			continue
		}
		ts, ok1 := parseNXJikkyoTime(th.StartAt)
		te, ok2 := parseNXJikkyoTime(th.EndAt)
		if !ok1 || !ok2 {
			continue
		}
		if te.Unix() < winStart || ts.Unix() > winEnd {
			continue
		}
		targetIDs = append(targetIDs, strconv.FormatInt(th.ID, 10))
		if len(targetIDs) >= 2 {
			break
		}
	}
	if len(targetIDs) == 0 {
		return nil, nil
	}

	var all []NicoComment
	var lastErr error
	for _, tid := range targetIDs {
		cs, err := fetchNXThreadComments(base, tid, startUnix, endUnix)
		if err != nil {
			lastErr = err
			continue
		}
		all = append(all, cs...)
	}
	if len(all) == 0 {
		return nil, lastErr
	}
	return normalizeNicoComments(all), nil
}

type NicoResolveResult struct {
	SavedPath string
	Source    string
	Comments  []NicoComment
	JKID      string
	Hint      string
	APIError  string
}

func buildNicoEmptyHint(baseDir string, cfg StudioConfig, jkID string, endUnix int64, kakoTooRecent bool, kakoErr, nxErr string) string {
	hasRoot, hasChDir := HasLocalNicoJKLogDir(baseDir, cfg, jkID)
	isRecent := nicoNowFunc().Unix()-endUnix < 360
	if cfg.AutoFetchNicoComments {
		switch {
		case hasChDir && isRecent:
			return jkID + " この時間帯の投稿なし (過去ログ反映待ちの場合あり)"
		case hasChDir:
			return jkID + " この時間帯の投稿なし"
		case kakoErr != "" && nxErr != "":
			return jkID + " 取得エラー (API応答失敗 / ローカルログ未検出)"
		case kakoErr == "" && nxErr == "" && (isRecent || kakoTooRecent):
			return jkID + " この時間帯の投稿なし (過去ログ反映は約5分後)"
		case kakoErr == "" && nxErr == "":
			return jkID + " この時間帯の投稿なし (過去ログ/NXとも0件)"
		case kakoErr != "":
			return jkID + " この時間帯の投稿なし (過去ログ取得失敗)"
		case nxErr != "" && (kakoTooRecent || isRecent):
			return jkID + " 過去ログ反映待ち (約5分後 / NX取得失敗)"
		default:
			return jkID + " この時間帯の投稿なし (NX取得失敗)"
		}
	}
	if hasChDir {
		return jkID + " この時間帯の投稿なし"
	}
	if !hasRoot {
		return jkID + " ログ未検出 (NicoJK.iniのlogfileMode=1または2 / フォルダ設定を確認)"
	}
	return jkID + " ローカルログ未検出 (自動取得OFF)"
}

const nicoLocalTailRefreshWindowSec int64 = 15

var reSavedNicoSource = regexp.MustCompile(`"source"\s*:\s*"([^"]+)"`)

func readSavedNicoSource(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	var headBuf [1024]byte
	n, rErr := io.ReadFull(f, headBuf[:])
	_ = f.Close()
	if rErr == nil || rErr == io.EOF || rErr == io.ErrUnexpectedEOF {
		head := headBuf[:n]
		if m := reSavedNicoSource.FindSubmatch(head); len(m) >= 2 {
			return strings.TrimSpace(string(m[1]))
		}
		if n < len(headBuf) {
			return ""
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var meta struct {
		Source string `json:"source"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return ""
	}
	return strings.TrimSpace(meta.Source)
}

func resolveNicoLocalWindow(capturedAt string, durationSec float64) (int64, int64, bool) {
	s := strings.TrimSpace(capturedAt)
	if s == "" || durationSec <= 0 {
		return 0, 0, false
	}
	validFormat := false
	for _, layout := range []string{"2006-01-02 15:04:05", "2006/01/02 15:04:05", "2006-01-02T15:04:05", time.RFC3339} {
		if _, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			validFormat = true
			break
		}
	}
	if !validFormat {
		return 0, 0, false
	}
	zeroT := 0.0
	startDT := ResolveCaptureDateTime(s, &zeroT, durationSec)
	endDT := startDT.Add(time.Duration(durationSec * float64(time.Second)))
	return startDT.Unix(), endDT.Unix(), true
}

func shouldRefreshRecentLocalNicoCache(savedPath, capturedAt string, durationSec float64) bool {
	if strings.TrimSpace(savedPath) == "" {
		return false
	}
	_, endUnix, ok := resolveNicoLocalWindow(capturedAt, durationSec)
	if !ok {
		return false
	}
	info, err := os.Stat(savedPath)
	if err != nil {
		return false
	}
	if readSavedNicoSource(savedPath) != "nicojk_local" {
		return false
	}
	modUnix := info.ModTime().Unix()
	return modUnix <= endUnix+nicoLocalTailRefreshWindowSec && nicoNowFunc().Unix() > modUnix
}

func maxNicoTimeSec(list []NicoComment) float64 {
	if len(list) == 0 {
		return -1
	}
	maxT := list[0].TimeSec
	for _, c := range list[1:] {
		if c.TimeSec > maxT {
			maxT = c.TimeSec
		}
	}
	return maxT
}

func isNicoCommentListFresher(candidate, existing []NicoComment) bool {
	if len(candidate) > len(existing) {
		return true
	}
	return len(candidate) == len(existing) && len(candidate) > 0 && maxNicoTimeSec(candidate) > maxNicoTimeSec(existing)+0.001
}

// AutoSaveNicoCommentsDetailed locates/fetches and persists NicoNico comments for a session,
// returning structured diagnostics on empty/error cases (cached -> sidecar -> local NicoJK -> KakoLog API -> NX-Jikkyo API).
func AutoSaveNicoCommentsDetailed(baseDir string, cfg StudioConfig, mediaPath, channel, event, capturedAt string, durationSec float64) NicoResolveResult {
	mediaPath = strings.TrimSpace(mediaPath)
	jkID := ResolveJikkyoChannelID(channel)
	if jkID == "" {
		jkID = ResolveJikkyoChannelID(event)
	}
	if mediaPath == "" {
		return NicoResolveResult{JKID: jkID}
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
				return NicoResolveResult{SavedPath: sp, Source: "sidecar", Comments: existing, JKID: jkID}
			}
		} else if jkID != "" && shouldRefreshRecentLocalNicoCache(existingPath, capturedAt, durationSec) {
			if startUnix, endUnix, ok := resolveNicoLocalWindow(capturedAt, durationSec); ok {
				if _, localC := FindLocalNicoJKComments(baseDir, cfg, jkID, startUnix, endUnix); isNicoCommentListFresher(localC, existing) {
					if sp, err := saveNicoCommentsStruct(cfg, mediaPath, channel, event, "nicojk_local", localC); err == nil {
						return NicoResolveResult{SavedPath: sp, Source: "nicojk_local", Comments: localC, JKID: jkID}
					}
					return NicoResolveResult{SavedPath: existingPath, Source: "nicojk_local", Comments: localC, JKID: jkID}
				} else if now := nicoNowFunc(); now.Unix() > endUnix+nicoLocalTailRefreshWindowSec {
					_ = os.Chtimes(existingPath, now, now)
				}
			}
		}
		return NicoResolveResult{SavedPath: existingPath, Source: "cached", Comments: existing, JKID: jkID}
	}

	if jkID == "" {
		return NicoResolveResult{Hint: "実況ID不明"}
	}
	if durationSec <= 0 {
		return NicoResolveResult{JKID: jkID, Hint: jkID + " 動画長不明"}
	}

	zeroT := 0.0
	startDT := ResolveCaptureDateTime(capturedAt, &zeroT, durationSec)
	endDT := startDT.Add(time.Duration(durationSec * float64(time.Second)))
	startUnix := startDT.Unix()
	endUnix := endDT.Unix()

	// 2. Local TVTest NicoJK log folder
	if _, localC := FindLocalNicoJKComments(baseDir, cfg, jkID, startUnix, endUnix); len(localC) > 0 {
		if sp, err := saveNicoCommentsStruct(cfg, mediaPath, channel, event, "nicojk_local", localC); err == nil {
			return NicoResolveResult{SavedPath: sp, Source: "nicojk_local", Comments: localC, JKID: jkID}
		}
		return NicoResolveResult{Source: "nicojk_local", Comments: localC, JKID: jkID}
	}

	// 3. Public Jikkyo KakoLog API + NX-Jikkyo fallback (when enabled)
	kakoTooRecent := false
	var kakoErr, nxErr string
	if cfg.AutoFetchNicoComments {
		apiC, err := FetchKakoLogNicoComments(jkID, startUnix, endUnix)
		if err == nil && len(apiC) > 0 {
			if sp, sErr := saveNicoCommentsStruct(cfg, mediaPath, channel, event, "kakolog_api", apiC); sErr == nil {
				return NicoResolveResult{SavedPath: sp, Source: "kakolog_api", Comments: apiC, JKID: jkID}
			}
			return NicoResolveResult{Source: "kakolog_api", Comments: apiC, JKID: jkID}
		}
		if errors.Is(err, errKakoLogTooRecent) {
			kakoTooRecent = true
		} else if err != nil {
			kakoErr = err.Error()
			logMsg("[nico] KakoLog fetch failed for %s (%d..%d): %v", jkID, startUnix, endUnix, err)
		}

		nxC, nxFetchErr := FetchNXJikkyoNicoComments(jkID, startUnix, endUnix)
		if nxFetchErr == nil && len(nxC) > 0 {
			if sp, sErr := saveNicoCommentsStruct(cfg, mediaPath, channel, event, "nx_jikkyo_api", nxC); sErr == nil {
				return NicoResolveResult{SavedPath: sp, Source: "nx_jikkyo_api", Comments: nxC, JKID: jkID}
			}
			return NicoResolveResult{Source: "nx_jikkyo_api", Comments: nxC, JKID: jkID}
		}
		if nxFetchErr != nil {
			nxErr = nxFetchErr.Error()
			logMsg("[nico] NX-Jikkyo fetch failed for %s (%d..%d): %v", jkID, startUnix, endUnix, nxFetchErr)
		}
	}

	apiErr := strings.TrimSpace(strings.Trim(strings.Join([]string{kakoErr, nxErr}, "; "), "; "))
	hint := buildNicoEmptyHint(baseDir, cfg, jkID, endUnix, kakoTooRecent, kakoErr, nxErr)
	return NicoResolveResult{
		JKID:     jkID,
		Hint:     hint,
		APIError: apiErr,
	}
}

// AutoSaveNicoCommentsForSession automatically locates/fetches and persists NicoNico comments
// when a media session is loaded in Studio (saved cache -> sidecar -> local NicoJK -> KakoLog/NX-Jikkyo API).
func AutoSaveNicoCommentsForSession(baseDir string, cfg StudioConfig, mediaPath, channel, event, capturedAt string, durationSec float64) (string, string, []NicoComment) {
	res := AutoSaveNicoCommentsDetailed(baseDir, cfg, mediaPath, channel, event, capturedAt, durationSec)
	return res.SavedPath, res.Source, res.Comments
}

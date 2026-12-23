package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type SubtitleCue struct {
	Start     float64 `json:"start"`
	End       float64 `json:"end"`
	Text      string  `json:"text"`
	Color     string  `json:"color,omitempty"`
	PosX      float64 `json:"posX,omitempty"`      // 0..100% (0 means default center)
	PosY      float64 `json:"posY,omitempty"`      // 0..100% (0 means default bottom)
	FontScale float64 `json:"fontScale,omitempty"` // Relative scale vs body font (e.g. 0.5 for ruby/furigana)
	Align     int     `json:"align,omitempty"`     // ASS \an1..9 anchor alignment
}

type DialogueSpan struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
}

type SubtitleCache struct {
	mu       sync.Mutex
	order    []string
	entries  map[string][]SubtitleCue
	inFlight map[string]chan struct{}
	maxItems int
}

func NewSubtitleCache(maxItems int) *SubtitleCache {
	if maxItems < 4 {
		maxItems = 16
	}
	return &SubtitleCache{
		entries:  make(map[string][]SubtitleCue),
		inFlight: make(map[string]chan struct{}),
		maxItems: maxItems,
	}
}

func (sc *SubtitleCache) Prefetch(probe MediaProbe) {
	if !probe.HasSubtitles || strings.TrimSpace(probe.Path) == "" {
		return
	}
	_, _ = sc.GetCues(probe)
}

func (sc *SubtitleCache) SetCues(probe MediaProbe, cues []SubtitleCue) {
	if strings.TrimSpace(probe.Path) == "" || len(cues) == 0 {
		return
	}
	key := strings.ToLower(filepath.Clean(probe.Path)) + "|" + strconv.Itoa(probe.SubtitlePID)
	sc.mu.Lock()
	if _, exists := sc.entries[key]; !exists {
		sc.order = append(sc.order, key)
	}
	sc.entries[key] = cues
	for len(sc.order) > sc.maxItems {
		oldest := sc.order[0]
		sc.order = sc.order[1:]
		delete(sc.entries, oldest)
	}
	sc.mu.Unlock()
}

func (sc *SubtitleCache) GetCues(probe MediaProbe) ([]SubtitleCue, error) {
	if !probe.HasSubtitles || strings.TrimSpace(probe.Path) == "" {
		return nil, nil
	}
	key := strings.ToLower(filepath.Clean(probe.Path)) + "|" + strconv.Itoa(probe.SubtitlePID)

	sc.mu.Lock()
	if cues, ok := sc.entries[key]; ok {
		sc.mu.Unlock()
		return cues, nil
	}
	if ch, loading := sc.inFlight[key]; loading {
		sc.mu.Unlock()
		<-ch
		sc.mu.Lock()
		cues := sc.entries[key]
		sc.mu.Unlock()
		return cues, nil
	}
	ch := make(chan struct{})
	sc.inFlight[key] = ch
	sc.mu.Unlock()

	var cues []SubtitleCue
	var err error
	if rawASS, aErr := ExtractARIBSubtitlesASS(probe); aErr == nil && strings.Contains(rawASS, "Dialogue:") {
		cues = ExtractARIBCuesWithColors(rawASS)
	}
	if len(cues) == 0 {
		cues, err = ExtractARIBSubtitles(probe)
	}

	sc.mu.Lock()
	delete(sc.inFlight, key)
	if err == nil {
		sc.entries[key] = cues
		sc.order = append(sc.order, key)
		for len(sc.order) > sc.maxItems {
			oldest := sc.order[0]
			sc.order = sc.order[1:]
			delete(sc.entries, oldest)
		}
	}
	sc.mu.Unlock()
	close(ch)
	return cues, err
}

func ExtractARIBSubtitles(probe MediaProbe) ([]SubtitleCue, error) {
	if (!probe.HasSubtitles && probe.SubtitleStreamIndex == nil && probe.SubtitlePID <= 0) || strings.TrimSpace(probe.Path) == "" {
		return nil, nil
	}
	sSpec := ffmpegStreamSpec(probe, "subtitle")
	runSRT := func(extraPre ...string) ([]SubtitleCue, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		args := []string{
			"-hide_banner", "-loglevel", "quiet",
			"-analyzeduration", "8000000", "-probesize", "10000000",
		}
		args = append(args, extraPre...)
		args = append(args,
			"-c:s", "libaribb24",
			"-i", probe.Path,
			"-vn", "-an",
			"-map", sSpec,
			"-f", "srt",
			"-",
		)
		cmd := exec.CommandContext(ctx, ffmpegExe(), args...)
		hideCmdWindow(cmd)
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil && out.Len() == 0 {
			return nil, err
		}
		return parseSRTCues(out.String()), nil
	}
	if ptsBase := probeSubtitlePTSBase(probe); ptsBase > 0.001 {
		if cues, err := runSRT("-itsoffset", fmt.Sprintf("-%.6f", ptsBase), "-copyts"); err == nil && len(cues) > 0 {
			return cues, nil
		}
	}
	return runSRT()
}

func ExtractARIBDialogueFromTSBytes(tsBytes []byte, tempDir string, subtitlePID int) string {
	return ExtractARIBDialogueFromTSBytesForService(tsBytes, tempDir, 0, 0, subtitlePID, 0.2)
}

func ExtractARIBDialogueFromTSBytesForService(tsBytes []byte, tempDir string, serviceID, videoPID, subtitlePID int, targetOffsetFromEnd float64) string {
	if len(tsBytes) < 188*10 {
		return ""
	}
	_ = os.MkdirAll(tempDir, 0755)
	tf, err := os.CreateTemp(tempDir, "tvtsub_*.ts")
	if err != nil {
		return ""
	}
	tmpPath := tf.Name()
	_, wErr := tf.Write(tsBytes)
	_ = tf.Close()
	defer os.Remove(tmpPath)
	if wErr != nil {
		return ""
	}

	probe, err := ProbeMedia(tmpPath, serviceID, videoPID)
	if err != nil {
		return ""
	}
	if subtitlePID > 0 && (!probe.HasSubtitles || probe.SubtitlePID == 0) {
		probe.HasSubtitles = true
		probe.SubtitlePID = subtitlePID
		probe.SubtitleStreamIndex = nil
	}
	if !probe.HasSubtitles {
		return ""
	}
	var cues []SubtitleCue
	if rawASS, aErr := ExtractARIBSubtitlesASS(probe); aErr == nil && strings.Contains(rawASS, "Dialogue:") {
		cues = ExtractARIBCuesWithColors(rawASS)
	}
	if len(cues) == 0 {
		var err error
		cues, err = ExtractARIBSubtitles(probe)
		if err != nil || len(cues) == 0 {
			return ""
		}
	}
	if targetOffsetFromEnd < 0.05 {
		targetOffsetFromEnd = 0.05
	}
	targetT := mathMax0(probe.Duration - targetOffsetFromEnd)
	if dlg := strings.TrimSpace(LookupDialogueAt(cues, targetT)); dlg != "" {
		return dlg
	}
	return LookupDialogueRange(cues, mathMax0(targetT-1.5), targetT+0.3)
}

func mathMax0(v float64) float64 {
	if v < 0 {
		return 0
	}
	return v
}

var (
	reSRTTimestamp = regexp.MustCompile(`(\d{1,4}):(\d{2}):(\d{2})[,.](\d{3})\s*-->\s*(\d{1,4}):(\d{2}):(\d{2})[,.](\d{3})`)
	reHTMLTag      = regexp.MustCompile(`<[^>]+>`)
	reMultiBlank   = regexp.MustCompile(`[ \t\x{3000}]+`)
)

func hmsMsToSec(hStr, mStr, sStr, msStr string) float64 {
	h, _ := strconv.Atoi(hStr)
	m, _ := strconv.Atoi(mStr)
	s, _ := strconv.Atoi(sStr)
	ms, _ := strconv.Atoi(msStr)
	return float64(h)*3600 + float64(m)*60 + float64(s) + float64(ms)/1000.0
}

func parseSRTCues(raw string) []SubtitleCue {
	raw = strings.ReplaceAll(strings.TrimPrefix(raw, "\xef\xbb\xbf"), "\r\n", "\n")
	blocks := strings.Split(strings.TrimSpace(raw), "\n\n")
	cues := make([]SubtitleCue, 0, len(blocks))
	var clearStarts []float64
	for _, blk := range blocks {
		lines := strings.Split(strings.TrimSpace(blk), "\n")
		if len(lines) < 2 {
			continue
		}
		tsIdx := -1
		var startSec, endSec float64
		for i, ln := range lines {
			if m := reSRTTimestamp.FindStringSubmatch(ln); len(m) == 9 {
				tsIdx = i
				startSec = hmsMsToSec(m[1], m[2], m[3], m[4])
				endSec = hmsMsToSec(m[5], m[6], m[7], m[8])
				break
			}
		}
		if tsIdx < 0 {
			continue
		}
		textRaw := ""
		if tsIdx+1 < len(lines) {
			textRaw = strings.Join(lines[tsIdx+1:], "\n")
		}
		textRaw = reHTMLTag.ReplaceAllString(textRaw, "")
		textRaw = html.UnescapeString(textRaw)
		var cleanLines []string
		for _, tl := range strings.Split(textRaw, "\n") {
			tl = strings.TrimSpace(reMultiBlank.ReplaceAllString(tl, " "))
			if tl != "" {
				cleanLines = append(cleanLines, tl)
			}
		}
		txt := strings.Join(cleanLines, " / ")
		if txt == "" {
			clearStarts = append(clearStarts, startSec)
			continue
		}
		cues = append(cues, SubtitleCue{Start: startSec, End: endSec, Text: txt})
	}
	sort.Slice(cues, func(i, j int) bool { return cues[i].Start < cues[j].Start })
	allEvents := make([]float64, 0, len(cues)+len(clearStarts))
	for _, c := range cues {
		allEvents = append(allEvents, c.Start)
	}
	allEvents = append(allEvents, clearStarts...)
	sort.Float64s(allEvents)
	sort.Float64s(clearStarts)
	for i := range cues {
		isOpenEnded := cues[i].End <= cues[i].Start || cues[i].End-cues[i].Start > 60.0
		if isOpenEnded {
			nextS := -1.0
			for _, es := range allEvents {
				if es > cues[i].Start+0.05 {
					nextS = es
					break
				}
			}
			if nextS > 0 {
				cues[i].End = nextS
			} else {
				cues[i].End = cues[i].Start + 60.0
			}
		} else {
			for _, cs := range clearStarts {
				if cs > cues[i].Start+0.05 && cs < cues[i].End {
					cues[i].End = cs
					break
				}
			}
		}
	}
	return cues
}

func isKanjiRune(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF) || r == '々' || r == '〆' || r == 'ヶ'
}

func isDigitRune(r rune) bool {
	return (r >= '0' && r <= '9') || (r >= '０' && r <= '９')
}

func isPureKanaRuby(s string) bool {
	s = strings.TrimSpace(s)
	rs := []rune(s)
	if len(rs) < 1 || len(rs) > 16 {
		return false
	}
	hasKana := false
	for _, r := range rs {
		if (r >= 0x3041 && r <= 0x3096) || (r >= 0x30A1 && r <= 0x30FA) || r == 'ー' {
			hasKana = true
		} else if r == ' ' || r == '\u3000' || r == '・' {
			continue
		} else {
			return false
		}
	}
	return hasKana
}

type kanjiRun struct {
	startIdx int
	endIdx   int
	centerX  float64
	isCount  bool
}

func findKanjiRuns(body string, bodyPosX, charWidthPct float64) []kanjiRun {
	rs := []rune(body)
	var runs []kanjiRun
	x := bodyPosX
	i := 0
	for i < len(rs) {
		if isKanjiRune(rs[i]) {
			st := i
			stX := x
			for i < len(rs) && isKanjiRune(rs[i]) {
				x += charWidthPct
				i++
			}
			enX := x
			isCnt := st > 0 && isDigitRune(rs[st-1])
			runs = append(runs, kanjiRun{
				startIdx: st,
				endIdx:   i,
				centerX:  (stX + enX) * 0.5,
				isCount:  isCnt,
			})
		} else {
			if rs[i] < 0x80 {
				x += charWidthPct * 0.5
			} else {
				x += charWidthPct
			}
			i++
		}
	}
	return runs
}

func insertRubiesIntoBody(body string, bodyPosX float64, rubies []SubtitleCue) string {
	if len(rubies) == 0 {
		return body
	}
	charWidthPct := 3.75
	runs := findKanjiRuns(body, bodyPosX, charWidthPct)
	if len(runs) == 0 {
		return body
	}

	type rubyInsert struct {
		endIdx int
		text   string
	}
	usedRun := make(map[int]bool)
	var inserts []rubyInsert

	for _, rb := range rubies {
		rbTxt := strings.TrimSpace(rb.Text)
		if rbTxt == "" {
			continue
		}
		bestRun := -1
		if rb.PosX > 0 && bodyPosX > 0 {
			rbCenterX := rb.PosX + float64(len([]rune(rbTxt)))*(charWidthPct*0.5)*0.5
			bestDist := 1e9
			for idx, rn := range runs {
				if usedRun[idx] {
					continue
				}
				d := math.Abs(rn.centerX - rbCenterX)
				if d < bestDist {
					bestDist = d
					bestRun = idx
				}
			}
		} else {
			bestScore := -1e9
			rbLen := float64(len([]rune(rbTxt)))
			for idx, rn := range runs {
				if usedRun[idx] {
					continue
				}
				kLen := float64(rn.endIdx - rn.startIdx)
				sc := -math.Abs(kLen*2.0 - rbLen)
				if !rn.isCount {
					sc += 4.0
				}
				if kLen >= 2 {
					sc += 1.5
				}
				if sc > bestScore {
					bestScore = sc
					bestRun = idx
				}
			}
		}
		if bestRun >= 0 {
			usedRun[bestRun] = true
			inserts = append(inserts, rubyInsert{endIdx: runs[bestRun].endIdx, text: rbTxt})
		}
	}

	if len(inserts) == 0 {
		return body
	}
	sort.Slice(inserts, func(i, j int) bool { return inserts[i].endIdx > inserts[j].endIdx })
	rs := []rune(body)
	for _, ins := range inserts {
		if ins.endIdx < 0 || ins.endIdx > len(rs) {
			continue
		}
		tag := []rune("（" + ins.text + "）")
		next := make([]rune, 0, len(rs)+len(tag))
		next = append(next, rs[:ins.endIdx]...)
		next = append(next, tag...)
		next = append(next, rs[ins.endIdx:]...)
		rs = next
	}
	return string(rs)
}

// FormatCuesAsDialogue merges ARIB furigana/ruby cues inline with their target kanji as 漢字（ふりがな）
// (e.g. "げきは" + "１体目 撃破だ！" -> "１体目 撃破（げきは）だ！") and returns clean dialogue lines.
func FormatCuesAsDialogue(cues []SubtitleCue) string {
	if len(cues) == 0 {
		return ""
	}
	var flat []SubtitleCue
	for _, c := range cues {
		txt := strings.TrimSpace(c.Text)
		if txt == "" {
			continue
		}
		if c.FontScale == 0 && c.PosX == 0 && (strings.Contains(txt, " / ") || strings.Contains(txt, "\n")) {
			parts := strings.Split(strings.ReplaceAll(txt, " / ", "\n"), "\n")
			for _, p := range parts {
				p = strings.TrimSpace(p)
				if p != "" {
					cp := c
					cp.Text = p
					flat = append(flat, cp)
				}
			}
		} else {
			flat = append(flat, c)
		}
	}

	var outLines []string
	seenOut := make(map[string]bool)
	i := 0
	for i < len(flat) {
		j := i + 1
		for j < len(flat) && math.Abs(flat[j].Start-flat[i].Start) <= 0.25 {
			j++
		}
		cluster := flat[i:j]
		i = j

		isRuby := make([]bool, len(cluster))
		var bodies []int
		for idx, c := range cluster {
			if c.FontScale > 0 && c.FontScale <= 0.65 && isPureKanaRuby(c.Text) {
				isRuby[idx] = true
			} else {
				bodies = append(bodies, idx)
			}
		}
		if len(bodies) == len(cluster) && len(cluster) >= 2 {
			var newBodies []int
			for idx, c := range cluster {
				if c.FontScale == 0 && idx+1 < len(cluster) && isPureKanaRuby(c.Text) && len(findKanjiRuns(cluster[idx+1].Text, 0, 3.75)) > 0 {
					isRuby[idx] = true
				} else {
					newBodies = append(newBodies, idx)
				}
			}
			bodies = newBodies
		}

		bodyRubies := make(map[int][]SubtitleCue)
		var orphanRubies []int
		for idx, c := range cluster {
			if !isRuby[idx] {
				continue
			}
			targetBody := -1
			if c.PosY > 0 {
				bestDY := 14.0
				for _, bIdx := range bodies {
					bc := cluster[bIdx]
					dy := bc.PosY - c.PosY
					if dy > 0 && dy <= bestDY && len(findKanjiRuns(bc.Text, bc.PosX, 3.75)) > 0 {
						bestDY = dy
						targetBody = bIdx
					}
				}
			} else {
				for _, bIdx := range bodies {
					if bIdx > idx && len(findKanjiRuns(cluster[bIdx].Text, 0, 3.75)) > 0 {
						targetBody = bIdx
						break
					}
				}
			}
			if targetBody >= 0 {
				bodyRubies[targetBody] = append(bodyRubies[targetBody], c)
			} else {
				orphanRubies = append(orphanRubies, idx)
			}
		}

		sort.SliceStable(bodies, func(a, b int) bool {
			ya, yb := cluster[bodies[a]].PosY, cluster[bodies[b]].PosY
			if ya > 0 && yb > 0 && math.Abs(ya-yb) > 0.5 {
				return ya < yb
			}
			return bodies[a] < bodies[b]
		})
		for _, bIdx := range bodies {
			bc := cluster[bIdx]
			merged := insertRubiesIntoBody(bc.Text, bc.PosX, bodyRubies[bIdx])
			merged = strings.TrimSpace(merged)
			if merged != "" && !seenOut[merged] {
				seenOut[merged] = true
				outLines = append(outLines, merged)
			}
		}
		for _, oIdx := range orphanRubies {
			txt := strings.TrimSpace(cluster[oIdx].Text)
			if txt != "" && !seenOut[txt] {
				seenOut[txt] = true
				outLines = append(outLines, txt)
			}
		}
	}
	return strings.Join(outLines, "\n")
}

// BuildDialogueSpans groups cues by display window and formats inline-ruby dialogue
// lines matching LookupDialogueAt for instant client-side auto-population.
func BuildDialogueSpans(cues []SubtitleCue) []DialogueSpan {
	if len(cues) == 0 {
		return []DialogueSpan{}
	}
	sorted := make([]SubtitleCue, len(cues))
	copy(sorted, cues)
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].Start < sorted[j].Start
	})
	spans := make([]DialogueSpan, 0, len(sorted))
	i := 0
	for i < len(sorted) {
		j := i + 1
		minStart := sorted[i].Start
		maxEnd := sorted[i].End
		for j < len(sorted) && math.Abs(sorted[j].Start-sorted[i].Start) <= 0.25 {
			if sorted[j].End > maxEnd {
				maxEnd = sorted[j].End
			}
			j++
		}
		txt := strings.TrimSpace(FormatCuesAsDialogue(sorted[i:j]))
		txt = strings.ReplaceAll(txt, "\r\n", "\n")
		txt = strings.ReplaceAll(txt, "\n", " / ")
		if txt != "" {
			spans = append(spans, DialogueSpan{Start: minStart, End: maxEnd, Text: txt})
		}
		i = j
	}
	return spans
}

func LookupDialogueAt(cues []SubtitleCue, t float64) string {
	if len(cues) == 0 {
		return ""
	}
	var exact []SubtitleCue
	maxStart := -1.0
	for _, c := range cues {
		if t >= c.Start-0.3 && t <= c.End+0.3 {
			exact = append(exact, c)
			if c.Start > maxStart {
				maxStart = c.Start
			}
		}
	}
	if len(exact) > 0 {
		var latest []SubtitleCue
		for _, c := range exact {
			if c.Start >= maxStart-0.25 {
				latest = append(latest, c)
			}
		}
		return FormatCuesAsDialogue(latest)
	}
	bestDist := 1.81
	bestStart := -1.0
	for _, c := range cues {
		var d float64
		if t < c.Start {
			d = c.Start - t
		} else if t > c.End {
			d = t - c.End
		}
		if d < bestDist {
			bestDist = d
			bestStart = c.Start
		}
	}
	if bestStart < 0 {
		return ""
	}
	var nearest []SubtitleCue
	for _, c := range cues {
		if math.Abs(c.Start-bestStart) <= 0.25 {
			nearest = append(nearest, c)
		}
	}
	return FormatCuesAsDialogue(nearest)
}

func LookupDialogueRange(cues []SubtitleCue, start, end float64) string {
	if len(cues) == 0 {
		return ""
	}
	if end < start {
		end = start
	}
	var matched []SubtitleCue
	for _, c := range cues {
		if c.End >= start-0.5 && c.Start <= end+0.5 {
			matched = append(matched, c)
		}
	}
	return FormatCuesAsDialogue(matched)
}

func MergeDialogueText(parts ...string) string {
	var out []string
	seen := make(map[string]bool)
	for _, p := range parts {
		for _, ln := range strings.Split(strings.ReplaceAll(p, "\r\n", "\n"), "\n") {
			s := strings.TrimSpace(ln)
			if s != "" && !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return strings.Join(out, "\n")
}

func subtitleMediaKey(mediaPath string) string {
	clean := strings.ToLower(filepath.Clean(strings.TrimSpace(mediaPath)))
	h := sha1.Sum([]byte(clean))
	return hex.EncodeToString(h[:])[:16]
}

func formatSRTTime(sec float64) string {
	if sec < 0 {
		sec = 0
	}
	msTotal := int(math.Round(sec * 1000.0))
	h := msTotal / 3600000
	msTotal %= 3600000
	m := msTotal / 60000
	msTotal %= 60000
	s := msTotal / 1000
	ms := msTotal % 1000
	return fmt.Sprintf("%02d:%02d:%02d,%03d", h, m, s, ms)
}

// FormatCuesToSRT serializes SubtitleCue slices into standard UTF-8 SRT text.
func FormatCuesToSRT(cues []SubtitleCue) string {
	var b strings.Builder
	for i, c := range cues {
		txt := strings.TrimSpace(c.Text)
		if txt == "" {
			continue
		}
		b.WriteString(fmt.Sprintf("%d\n%s --> %s\n%s\n\n", i+1, formatSRTTime(c.Start), formatSRTTime(c.End), txt))
	}
	return b.String()
}

// SaveARIBSubtitlesForMedia persists extracted ARIB subtitle cues as both .srt and .json under cfg.SubtitlesDir.
func SaveARIBSubtitlesForMedia(cfg StudioConfig, mediaPath, channel, event string, cues []SubtitleCue) (srtPath string, jsonPath string, err error) {
	if strings.TrimSpace(mediaPath) == "" || len(cues) == 0 {
		return "", "", nil
	}
	dir := strings.TrimSpace(cfg.SubtitlesDir)
	if dir == "" {
		dir = filepath.Join(cfg.TempDir, "Subtitles")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", "", err
	}
	key := subtitleMediaKey(mediaPath)
	jsonPath = filepath.Join(dir, key+".json")
	stem := SanitizeFilename(strings.TrimSuffix(filepath.Base(mediaPath), filepath.Ext(mediaPath)))
	if stem == "" {
		stem = "arib"
	}
	srtPath = filepath.Join(dir, stem+"_"+key[:8]+".srt")

	payload := map[string]any{
		"mediaPath": mediaPath,
		"channel":   channel,
		"event":     event,
		"count":     len(cues),
		"srtPath":   srtPath,
		"cues":      cues,
	}
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", "", err
	}
	if err := atomicWriteFile(jsonPath, b, 0644); err != nil {
		return "", "", err
	}
	if err := atomicWriteFile(srtPath, []byte(FormatCuesToSRT(cues)), 0644); err != nil {
		return "", jsonPath, err
	}
	return srtPath, jsonPath, nil
}

// LoadSavedARIBSubtitles loads persisted ARIB subtitles from cfg.SubtitlesDir or sidecar .srt next to mediaPath.
func LoadSavedARIBSubtitles(cfg StudioConfig, mediaPath string) (string, []SubtitleCue) {
	mediaPath = strings.TrimSpace(mediaPath)
	if mediaPath == "" {
		return "", nil
	}
	dir := strings.TrimSpace(cfg.SubtitlesDir)
	if dir == "" {
		dir = filepath.Join(cfg.TempDir, "Subtitles")
	}
	jsonPath := filepath.Join(dir, subtitleMediaKey(mediaPath)+".json")
	if raw, err := os.ReadFile(jsonPath); err == nil {
		var wrap struct {
			SRTPath string        `json:"srtPath"`
			Cues    []SubtitleCue `json:"cues"`
		}
		if json.Unmarshal(raw, &wrap) == nil && len(wrap.Cues) > 0 {
			retPath := wrap.SRTPath
			if retPath == "" {
				retPath = jsonPath
			}
			return retPath, wrap.Cues
		}
	}
	sideSRT := strings.TrimSuffix(mediaPath, filepath.Ext(mediaPath)) + ".srt"
	if raw, err := os.ReadFile(sideSRT); err == nil {
		if cues := parseSRTCues(string(raw)); len(cues) > 0 {
			return sideSRT, cues
		}
	}
	return "", nil
}

const aribASSCacheMarker = "; tvt-sub-sync: v2"

var (
	reASSDialogue   = regexp.MustCompile(`^(Dialogue:\s*\d+,)(\d+:\d{2}:\d{2}\.\d{2}),(\d+:\d{2}:\d{2}\.\d{2})(,.*)$`)
	reASSInlineTags = regexp.MustCompile(`\{[^}]*\}`)
)

func isEphemeralMediaPath(p string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(p)))
	return strings.HasPrefix(base, "tvtlive_") || strings.HasPrefix(base, "tvtsub_")
}

func hasCurrentASSCacheMarker(raw string) bool {
	return strings.Contains(raw, aribASSCacheMarker)
}

func stampASSCacheMarker(raw string) string {
	if raw == "" || hasCurrentASSCacheMarker(raw) {
		return raw
	}
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	if idx := strings.Index(norm, "[Script Info]\n"); idx >= 0 {
		ins := idx + len("[Script Info]\n")
		return norm[:ins] + aribASSCacheMarker + "\n" + norm[ins:]
	}
	return aribASSCacheMarker + "\n" + norm
}

func probeSubtitlePTSBase(probe MediaProbe) float64 {
	if probe.FormatStartTime > 0.001 {
		return probe.FormatStartTime
	}
	if strings.Contains(strings.ToLower(probe.FormatName), "mpegts") && probe.StartTime > 0.001 {
		return probe.StartTime
	}
	return 0
}

func extractASSDialogueText(rest string) string {
	parts := strings.SplitN(strings.TrimPrefix(rest, ","), ",", 7)
	rawTxt := rest
	if len(parts) >= 7 {
		rawTxt = parts[6]
	}
	clean := reASSInlineTags.ReplaceAllString(rawTxt, "")
	clean = strings.ReplaceAll(clean, `\N`, "\n")
	clean = strings.ReplaceAll(clean, `\n`, "\n")
	clean = strings.ReplaceAll(clean, `\h`, " ")
	return strings.Trim(clean, " \t\r\n\u3000")
}

type parsedASSDialogue struct {
	prefix string
	s0     float64
	e0     float64
	rest   string
}

func parseAndResolveASSDialogues(assRaw string) (headerLines []string, resolved []parsedASSDialogue) {
	lines := strings.Split(strings.ReplaceAll(strings.TrimPrefix(assRaw, "\xef\xbb\xbf"), "\r\n", "\n"), "\n")
	type rawASSItem struct {
		prefix  string
		s0      float64
		e0      float64
		rest    string
		isClear bool
	}
	var items []rawASSItem
	var allStarts []float64
	var clearStarts []float64
	for _, ln := range lines {
		if m := reASSDialogue.FindStringSubmatch(ln); len(m) == 5 {
			s0 := parseASSTime(m[2])
			e0 := parseASSTime(m[3])
			isClear := extractASSDialogueText(m[4]) == ""
			items = append(items, rawASSItem{prefix: m[1], s0: s0, e0: e0, rest: m[4], isClear: isClear})
			allStarts = append(allStarts, s0)
			if isClear {
				clearStarts = append(clearStarts, s0)
			}
		} else {
			headerLines = append(headerLines, ln)
		}
	}
	sort.Float64s(allStarts)
	sort.Float64s(clearStarts)
	for _, it := range items {
		if it.isClear {
			continue
		}
		e0 := it.e0
		isOpenEnded := e0 <= it.s0 || e0 >= 32400.0
		if isOpenEnded {
			nextS := -1.0
			for _, st := range allStarts {
				if st > it.s0+0.05 {
					nextS = st
					break
				}
			}
			if nextS > 0 {
				e0 = nextS
			} else {
				e0 = it.s0 + 60.0
			}
		} else {
			for _, cs := range clearStarts {
				if cs > it.s0+0.05 && cs < e0 {
					e0 = cs
					break
				}
			}
		}
		if e0 > it.s0 {
			resolved = append(resolved, parsedASSDialogue{prefix: it.prefix, s0: it.s0, e0: e0, rest: it.rest})
		}
	}
	return headerLines, resolved
}

func assHasValidOffsetTimings(assRaw string) bool {
	lines := strings.Split(strings.ReplaceAll(strings.TrimPrefix(assRaw, "\xef\xbb\xbf"), "\r\n", "\n"), "\n")
	for _, ln := range lines {
		if m := reASSDialogue.FindStringSubmatch(ln); len(m) == 5 {
			s0 := parseASSTime(m[2])
			e0 := parseASSTime(m[3])
			if s0 >= 0 && s0 < 32400.0 && e0 > s0 {
				return true
			}
		}
	}
	return false
}

func parseASSTime(s string) float64 {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 3 {
		return 0
	}
	h, _ := strconv.Atoi(parts[0])
	m, _ := strconv.Atoi(parts[1])
	secParts := strings.Split(parts[2], ".")
	sec, _ := strconv.Atoi(secParts[0])
	cs := 0
	if len(secParts) > 1 {
		cs, _ = strconv.Atoi(secParts[1])
	}
	return float64(h)*3600 + float64(m)*60 + float64(sec) + float64(cs)/100.0
}

// ShiftASSToWindow filters and shifts ASS Dialogue events for either a single still instant
// (endSec - startSec <= 0.05) or a video/GIF range [startSec, endSec].
// In still mode, strictly keeps ONLY the active caption screen at exact instant startSec
// (excluding previous superseded captions and upcoming captions so lines never overlap!).
func ShiftASSToWindow(assRaw string, startSec, endSec float64) string {
	if strings.TrimSpace(assRaw) == "" {
		return ""
	}
	if endSec < startSec {
		endSec = startSec
	}
	isStill := (endSec - startSec) <= 0.05
	headerLines, dlgs := parseAndResolveASSDialogues(assRaw)

	var out []string
	out = append(out, headerLines...)
	emitted := 0

	if isStill {
		// Strictly select events active at exact timestamp startSec (s0 <= startSec < e0)
		var active []parsedASSDialogue
		maxStart := -1.0
		for _, d := range dlgs {
			if d.s0 <= startSec+0.05 && startSec < d.e0-0.01 {
				active = append(active, d)
				if d.s0 > maxStart {
					maxStart = d.s0
				}
			}
		}
		// Keep ONLY the most recent caption screen at startSec (drop older superseded captions!)
		for _, d := range active {
			if d.s0 < maxStart-0.25 {
				continue
			}
			out = append(out, d.prefix+"0:00:00.00,0:00:02.00"+d.rest)
			emitted++
		}
	} else {
		for _, d := range dlgs {
			if d.e0 <= startSec || d.s0 >= endSec {
				continue
			}
			ns := math.Max(0, d.s0-startSec)
			ne := math.Max(ns+0.2, d.e0-startSec)
			out = append(out, d.prefix+formatASSTime(ns)+","+formatASSTime(ne)+d.rest)
			emitted++
		}
	}
	if emitted == 0 {
		return ""
	}
	return strings.Join(out, "\n")
}

func hasValidASSHeader(s string) bool {
	return strings.Contains(s, "[Script Info]") && strings.Contains(s, "[Events]")
}

// ExtractARIBSubtitlesASS extracts native ASS with exact ARIB positioning (\pos) and per-speaker colors.
// Aligns subtitle timestamps to format.start_time (matching video -ss) via -itsoffset -<formatStartTime> -copyts,
// preserving full-width Japanese glyphs and leaving ARIB clear-screen (CS) events intact for Go end-time resolution.
func ExtractARIBSubtitlesASS(probe MediaProbe) (string, error) {
	if (!probe.HasSubtitles && probe.SubtitleStreamIndex == nil && probe.SubtitlePID <= 0) || strings.TrimSpace(probe.Path) == "" {
		return "", nil
	}
	sSpec := ffmpegStreamSpec(probe, "subtitle")
	runDec := func(analyzeUs, probeSz string, preArgs []string, decArgs []string, outArgs []string, extraOutputs []string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		args := []string{
			"-hide_banner", "-loglevel", "quiet",
			"-analyzeduration", analyzeUs, "-probesize", probeSz,
		}
		extLow := strings.ToLower(filepath.Ext(probe.Path))
		if extLow == ".ts" || extLow == ".m2ts" {
			args = append(args, "-f", "mpegts")
		}
		args = append(args, preArgs...)
		args = append(args, decArgs...)
		args = append(args, "-i", probe.Path, "-map", sSpec)
		args = append(args, outArgs...)
		args = append(args, "-f", "ass", "-")
		args = append(args, extraOutputs...)
		cmd := exec.CommandContext(ctx, ffmpegExe(), args...)
		hideCmdWindow(cmd)
		var out bytes.Buffer
		cmd.Stdout = &out
		err := cmd.Run()
		if err != nil && out.Len() == 0 {
			return "", err
		}
		return out.String(), nil
	}

	aribCapArgs := []string{"-c:s", "libaribcaption", "-sub_type", "ass", "-ass_single_rect", "0", "-replace_msz_japanese", "0"}
	if ptsBase := probeSubtitlePTSBase(probe); ptsBase > 0.001 {
		offArgs := []string{"-itsoffset", fmt.Sprintf("-%.6f", ptsBase), "-copyts"}
		if s, err := runDec("500000", "1000000", offArgs, aribCapArgs, []string{"-vn", "-an"}, nil); err == nil {
			if strings.Contains(s, "Dialogue:") {
				if assHasValidOffsetTimings(s) {
					return s, nil
				}
			} else if hasValidASSHeader(s) {
				// Cleanly decoded with zero captions in stream; avoid redundant fallback spawns.
				return s, nil
			}
		}
		if s, err := runDec("8000000", "10000000", offArgs, aribCapArgs, []string{"-vn", "-an"}, nil); err == nil {
			if strings.Contains(s, "Dialogue:") {
				if assHasValidOffsetTimings(s) {
					return s, nil
				}
			} else if hasValidASSHeader(s) {
				return s, nil
			}
		}
	}
	// Fallback: anchor muxer start_time via video stream if available (handles rare 33-bit PTS wraps)
	if vSpec := ffmpegStreamSpec(probe, "video"); vSpec != "" {
		if s, err := runDec("8000000", "10000000", nil, aribCapArgs, []string{"-vn", "-an"}, []string{"-map", vSpec, "-t", "0.05", "-c", "copy", "-f", "null", "-"}); err == nil {
			if strings.Contains(s, "Dialogue:") || hasValidASSHeader(s) {
				return s, nil
			}
		}
	}
	if s, err := runDec("8000000", "10000000", nil, aribCapArgs, []string{"-vn", "-an"}, nil); err == nil {
		if strings.Contains(s, "Dialogue:") || hasValidASSHeader(s) {
			return s, nil
		}
	}

	// Fallback: libaribb24
	if ptsBase := probeSubtitlePTSBase(probe); ptsBase > 0.001 {
		offArgs := []string{"-itsoffset", fmt.Sprintf("-%.6f", ptsBase), "-copyts"}
		if s, err := runDec("8000000", "10000000", offArgs, []string{"-c:s", "libaribb24"}, []string{"-vn", "-an"}, nil); err == nil && strings.Contains(s, "Dialogue:") && assHasValidOffsetTimings(s) {
			return s, nil
		}
	}
	return runDec("8000000", "10000000", nil, []string{"-c:s", "libaribb24"}, []string{"-vn", "-an"}, nil)
}

// GenerateARIBFallbackASS renders SubtitleCues with default ARIB subtitle style.
func GenerateARIBFallbackASS(cues []SubtitleCue, width, height int, startSec, endSec float64) string {
	return GenerateARIBFallbackASSWithStyle(cues, width, height, startSec, endSec, defaultConfig(""))
}

// GenerateARIBFallbackASSWithStyle renders SubtitleCues using user-configured font, size, color, and background opacity.
func GenerateARIBFallbackASSWithStyle(cues []SubtitleCue, width, height int, startSec, endSec float64, cfg StudioConfig) string {
	if len(cues) == 0 {
		return ""
	}
	if width <= 0 {
		width = 1920
	}
	if height <= 0 {
		height = 1080
	}
	if endSec < startSec {
		endSec = startSec + 0.5
	}
	fontName := strings.TrimSpace(cfg.SubtitleFontName)
	if fontName == "" {
		fontName = "Yu Gothic UI"
	}
	baseFS := cfg.SubtitleFontSize
	if baseFS < 20 || baseFS > 140 {
		baseFS = 64
	}
	fs := max(20, int(math.Round(float64(baseFS)*float64(height)/1080.0)))
	marginV := max(24, int(math.Round(float64(height)*0.055)))

	primaryBGR := hexRGBToASSBGR(cfg.SubtitleFontColor)
	bgOpacity := cfg.SubtitleBgOpacity
	if bgOpacity < 0 {
		bgOpacity = 0
	} else if bgOpacity > 1 {
		bgOpacity = 1
	}
	borderStyle := 3
	outlineW := 6
	bgAlpha := int(math.Round((1.0 - bgOpacity) * 255.0))
	if bgOpacity <= 0.01 {
		borderStyle = 1 // outline only (no background box when 0% opacity)
		outlineW = 3
		bgAlpha = 255
	}

	var b strings.Builder
	b.WriteString("\xef\xbb\xbf[Script Info]\n")
	b.WriteString("ScriptType: v4.00+\n")
	b.WriteString(fmt.Sprintf("PlayResX: %d\n", width))
	b.WriteString(fmt.Sprintf("PlayResY: %d\n", height))
	b.WriteString("ScaledBorderAndShadow: yes\n\n")
	b.WriteString("[V4+ Styles]\n")
	b.WriteString("Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding\n")
	b.WriteString(fmt.Sprintf("Style: ARIB,%s,%d,&H00%s,&H00FFFFFF,&H00000000,&H%02X000000,-1,0,0,0,100,100,0,0,%d,%d,0,2,40,40,%d,1\n\n", fontName, fs, primaryBGR, bgAlpha, borderStyle, outlineW, marginV))
	b.WriteString("[Events]\n")
	b.WriteString("Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n")

	isStill := (endSec - startSec) <= 0.05
	emitted := 0
	if isStill {
		var active []SubtitleCue
		maxStart := -1.0
		for _, c := range cues {
			if c.Start <= startSec+0.05 && startSec < c.End-0.02 {
				active = append(active, c)
				if c.Start > maxStart {
					maxStart = c.Start
				}
			}
		}
		for _, c := range active {
			if c.Start < maxStart-0.25 {
				continue
			}
			txt := strings.ReplaceAll(strings.TrimSpace(c.Text), " / ", `\N`)
			txt = escapeASSText(txt)
			txt = strings.ReplaceAll(txt, `\\N`, `\N`)
			if txt != "" {
				b.WriteString(fmt.Sprintf("Dialogue: 0,0:00:00.00,0:00:02.00,ARIB,,0,0,0,,%s\n", txt))
				emitted++
			}
		}
	} else {
		for _, c := range cues {
			if c.End <= startSec || c.Start >= endSec {
				continue
			}
			ns := math.Max(0, c.Start-startSec)
			ne := math.Max(ns+0.3, c.End-startSec)
			txt := strings.ReplaceAll(strings.TrimSpace(c.Text), " / ", `\N`)
			txt = escapeASSText(txt)
			txt = strings.ReplaceAll(txt, `\\N`, `\N`)
			if txt == "" {
				continue
			}
			b.WriteString(fmt.Sprintf("Dialogue: 0,%s,%s,ARIB,,0,0,0,,%s\n", formatASSTime(ns), formatASSTime(ne), txt))
			emitted++
		}
	}
	if emitted == 0 {
		return ""
	}
	return b.String()
}

var (
	reASSFontTag   = regexp.MustCompile(`\\fn[^\\}]*`)
	reASSColorTag  = regexp.MustCompile(`\\1?c&H([0-9A-Fa-f]{6})&`)
	reASSBackAlpha = regexp.MustCompile(`\\4a&H[0-9A-Fa-f]{2}&`)
	reASSPosTag    = regexp.MustCompile(`\\pos\(([0-9.]+),([0-9.]+)\)`)
	reASSAlignTag  = regexp.MustCompile(`\\an([1-9])`)
	reASSFsTag     = regexp.MustCompile(`\\fs([0-9.]+)`)
	reASSFscyTag   = regexp.MustCompile(`\\fscy([0-9.]+)`)
)

// ApplyUserStyleToNativeASS applies user-configured font name and background opacity to native
// libaribb24 ASS while strictly preserving per-speaker ARIB text colors (white/yellow/green/cyan).
func ApplyUserStyleToNativeASS(assRaw string, cfg StudioConfig) string {
	if strings.TrimSpace(assRaw) == "" {
		return ""
	}
	fontName := strings.TrimSpace(cfg.SubtitleFontName)
	if fontName == "" {
		fontName = "Yu Gothic UI"
	}
	bgOpacity := cfg.SubtitleBgOpacity
	if bgOpacity < 0 {
		bgOpacity = 0
	} else if bgOpacity > 1 {
		bgOpacity = 1
	}
	bgAlpha := int(math.Round((1.0 - bgOpacity) * 255.0))
	borderStyle := "3"
	if bgOpacity <= 0.01 {
		borderStyle = "1"
		bgAlpha = 255
	}
	bgCol := fmt.Sprintf("&H%02X000000", bgAlpha)
	backAlphaTag := fmt.Sprintf(`\4a&H%02X&`, bgAlpha)

	lines := strings.Split(strings.ReplaceAll(strings.TrimPrefix(assRaw, "\xef\xbb\xbf"), "\r\n", "\n"), "\n")
	baseFS := cfg.SubtitleFontSize
	if baseFS < 20 || baseFS > 140 {
		baseFS = 64
	}
	fsScale := float64(baseFS) / 64.0
	boxOutline := "10"
	if bgOpacity <= 0.01 {
		boxOutline = "3"
	}

	for i, ln := range lines {
		if strings.HasPrefix(ln, "Style:") {
			body := strings.TrimPrefix(ln, "Style:")
			cols := strings.Split(body, ",")
			// Standard V4+ Style columns: 0:Name, 1:Fontname, 2:Fontsize, 3:Primary, 4:Secondary, 5:Outline, 6:BackColour,
			// 7:Bold, ..., 13:Spacing, ..., 15:BorderStyle, 16:Outline, 17:Shadow, 18:Alignment, 19:MarginL, 20:MarginR
			if len(cols) >= 21 {
				cols[1] = fontName
				if origFS, err := strconv.ParseFloat(strings.TrimSpace(cols[2]), 64); err == nil && origFS > 0 {
					newFS := max(20, int(math.Round(origFS*1.25*fsScale)))
					cols[2] = strconv.Itoa(newFS)
				}
				cols[6] = bgCol
				cols[7] = "-1" // bold like TVTest ARIB renderer
				cols[13] = "4" // ARIB-like character spacing
				cols[15] = borderStyle
				cols[16] = boxOutline // connected translucent box padding
				cols[19] = "16"
				cols[20] = "16"
				lines[i] = "Style:" + strings.Join(cols, ",")
			} else if len(cols) >= 16 {
				cols[1] = fontName
				cols[6] = bgCol
				cols[7] = "-1"
				cols[15] = borderStyle
				lines[i] = "Style:" + strings.Join(cols, ",")
			}
		} else if strings.HasPrefix(ln, "Dialogue:") {
			// Preserve native ARIB \pos(x,y), \an7, and per-speaker \c&H...& colors verbatim so output matches TVTest 1:1!
			ln = reASSFontTag.ReplaceAllString(ln, `\fn`+fontName)
			ln = reASSBackAlpha.ReplaceAllString(ln, backAlphaTag)
			lines[i] = ln
		}
	}
	return "\xef\xbb\xbf" + strings.Join(lines, "\n")
}

// ExtractARIBCuesWithColors parses native libaribcaption/libaribb24 ASS to preserve per-speaker ARIB colors and \pos(x,y) coordinates.
func ExtractARIBCuesWithColors(rawASS string) []SubtitleCue {
	if strings.TrimSpace(rawASS) == "" {
		return nil
	}
	headerLines, dlgs := parseAndResolveASSDialogues(rawASS)
	playResX, playResY := 960.0, 540.0
	defaultFS := 0.0
	for _, ln := range headerLines {
		trimLn := strings.TrimSpace(ln)
		if strings.HasPrefix(trimLn, "PlayResX:") {
			if v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(trimLn, "PlayResX:")), 64); err == nil && v > 0 {
				playResX = v
			}
			continue
		}
		if strings.HasPrefix(trimLn, "PlayResY:") {
			if v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(trimLn, "PlayResY:")), 64); err == nil && v > 0 {
				playResY = v
			}
			continue
		}
		if strings.HasPrefix(trimLn, "Style:") && defaultFS <= 0 {
			sFields := strings.Split(strings.TrimSpace(strings.TrimPrefix(trimLn, "Style:")), ",")
			if len(sFields) >= 3 {
				if v, err := strconv.ParseFloat(strings.TrimSpace(sFields[2]), 64); err == nil && v > 0 {
					defaultFS = v
				}
			}
		}
	}
	if defaultFS <= 0 {
		defaultFS = playResY / 15.0
	}
	var cues []SubtitleCue
	for _, d := range dlgs {
		parts := strings.SplitN(strings.TrimPrefix(d.rest, ","), ",", 7)
		if len(parts) < 7 {
			continue
		}
		rawTxt := parts[6]
		colHex := "#FFFFFF"
		if cm := reASSColorTag.FindStringSubmatch(rawTxt); len(cm) == 2 {
			bgr := strings.ToUpper(cm[1])
			colHex = "#" + bgr[4:6] + bgr[2:4] + bgr[0:2]
		}
		var posX, posY float64
		if pm := reASSPosTag.FindStringSubmatch(rawTxt); len(pm) == 3 {
			if px, err1 := strconv.ParseFloat(pm[1], 64); err1 == nil {
				posX = math.Max(1, math.Min(99, (px/playResX)*100.0))
			}
			if py, err2 := strconv.ParseFloat(pm[2], 64); err2 == nil {
				posY = math.Max(1, math.Min(99, (py/playResY)*100.0))
			}
		}
		align := 0
		if am := reASSAlignTag.FindStringSubmatch(rawTxt); len(am) == 2 {
			align, _ = strconv.Atoi(am[1])
		}
		cueFS := defaultFS
		if fm := reASSFsTag.FindStringSubmatch(rawTxt); len(fm) == 2 {
			if v, err := strconv.ParseFloat(fm[1], 64); err == nil && v > 0 {
				cueFS = v
			}
		}
		fscy := 100.0
		if ym := reASSFscyTag.FindStringSubmatch(rawTxt); len(ym) == 2 {
			if v, err := strconv.ParseFloat(ym[1], 64); err == nil && v > 0 {
				fscy = v
			}
		}
		fontScale := math.Round(math.Max(0.30, math.Min(2.0, (cueFS/defaultFS)*(fscy/100.0)))*100.0) / 100.0
		clean := reASSInlineTags.ReplaceAllString(rawTxt, "")
		clean = strings.ReplaceAll(clean, `\N`, "\n")
		clean = strings.ReplaceAll(clean, `\n`, "\n")
		clean = strings.TrimSpace(clean)
		if clean == "" {
			continue
		}
		cues = append(cues, SubtitleCue{Start: d.s0, End: d.e0, Text: clean, Color: colHex, PosX: posX, PosY: posY, FontScale: fontScale, Align: align})
	}
	sort.Slice(cues, func(i, j int) bool { return cues[i].Start < cues[j].Start })
	return cues
}

// BuildShiftedARIBASSFromRaw shifts a pre-extracted native ASS document to [startSec, endSec]
// without spawning FFmpeg again. Returns "" if rawASS confirms zero captions or none overlap.
func BuildShiftedARIBASSFromRaw(rawASS string, probe MediaProbe, cfg StudioConfig, startSec, endSec float64, dispW, dispH int) string {
	if rawASS != "" {
		if strings.Contains(rawASS, "Dialogue:") {
			if shifted := ShiftASSToWindow(rawASS, startSec, endSec); shifted != "" {
				return ApplyUserStyleToNativeASS(shifted, cfg)
			}
			return ""
		}
		if hasValidASSHeader(rawASS) {
			return ""
		}
	}
	return ""
}

// BuildShiftedARIBASS returns an ASS subtitle script shifted to [startSec, endSec] (with startSec -> 0:00:00.00).
// Prioritizes native libaribb24 ASS so per-speaker ARIB text colors (green/yellow/cyan/white) are preserved,
// applying only the user's font and background opacity settings, and falls back to SRT cues if native ASS is empty.
func BuildShiftedARIBASS(probe MediaProbe, cfg StudioConfig, startSec, endSec float64, dispW, dispH int) string {
	if strings.TrimSpace(probe.Path) == "" {
		return ""
	}
	ephemeral := isEphemeralMediaPath(probe.Path)
	var assCachePath string
	if !ephemeral {
		dir := strings.TrimSpace(cfg.SubtitlesDir)
		if dir == "" {
			dir = filepath.Join(cfg.TempDir, "Subtitles")
		}
		assCachePath = filepath.Join(dir, subtitleMediaKey(probe.Path)+".ass")
	}
	var rawASS string
	if assCachePath != "" {
		if b, err := os.ReadFile(assCachePath); err == nil && len(b) > 0 && hasCurrentASSCacheMarker(string(b)) {
			rawASS = string(b)
		}
	}
	if rawASS == "" && (probe.HasSubtitles || probe.SubtitleStreamIndex != nil || probe.SubtitlePID > 0) {
		if ex, err := ExtractARIBSubtitlesASS(probe); err == nil {
			if strings.Contains(ex, "Dialogue:") {
				rawASS = stampASSCacheMarker(ex)
				if assCachePath != "" {
					_ = atomicWriteFile(assCachePath, []byte(rawASS), 0644)
				}
			} else if hasValidASSHeader(ex) {
				// Cleanly decoded with zero captions in stream; skip slow SRT fallback.
				return ""
			}
		}
	}
	if rawASS != "" {
		return BuildShiftedARIBASSFromRaw(rawASS, probe, cfg, startSec, endSec, dispW, dispH)
	}

	// Fallback: saved or freshly extracted SRT cues
	var cues []SubtitleCue
	if !ephemeral {
		_, cues = LoadSavedARIBSubtitles(cfg, probe.Path)
	}
	if len(cues) == 0 && (probe.HasSubtitles || probe.SubtitleStreamIndex != nil || probe.SubtitlePID > 0) {
		if exCues, err := ExtractARIBSubtitles(probe); err == nil && len(exCues) > 0 {
			cues = exCues
			if !ephemeral {
				_, _, _ = SaveARIBSubtitlesForMedia(cfg, probe.Path, "", "", cues)
			}
		}
	}
	if len(cues) > 0 {
		return GenerateARIBFallbackASSWithStyle(cues, dispW, dispH, startSec, endSec, cfg)
	}
	return ""
}

// ResolveSubtitleTextAt returns the subtitle line active at timestamp t (or explicit fallback).
func ResolveSubtitleTextAt(probe MediaProbe, cfg StudioConfig, t float64, explicit string) string {
	if _, cues := LoadSavedARIBSubtitles(cfg, probe.Path); len(cues) > 0 {
		if dlg := strings.TrimSpace(LookupDialogueAt(cues, t)); dlg != "" {
			return dlg
		}
	}
	if probe.HasSubtitles || probe.SubtitleStreamIndex != nil || probe.SubtitlePID > 0 {
		if exCues, err := ExtractARIBSubtitles(probe); err == nil && len(exCues) > 0 {
			_, _, _ = SaveARIBSubtitlesForMedia(cfg, probe.Path, "", "", exCues)
			if dlg := strings.TrimSpace(LookupDialogueAt(exCues, t)); dlg != "" {
				return dlg
			}
		}
	}
	return strings.TrimSpace(explicit)
}

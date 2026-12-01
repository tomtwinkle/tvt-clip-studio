package main

import (
	"bytes"
	"context"
	"html"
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

	cues, err := ExtractARIBSubtitles(probe)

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
	if !probe.HasSubtitles || strings.TrimSpace(probe.Path) == "" {
		return nil, nil
	}
	sSpec := ffmpegStreamSpec(probe, "subtitle")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(
		ctx,
		"ffmpeg",
		"-hide_banner",
		"-loglevel", "quiet",
		"-analyzeduration", "8000000",
		"-probesize", "10000000",
		"-c:s", "libaribb24",
		"-i", probe.Path,
		"-vn", "-an",
		"-map", sSpec,
		"-f", "srt",
		"-",
	)
	hideCmdWindow(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil && out.Len() == 0 {
		return nil, err
	}
	return parseSRTCues(out.String()), nil
}

func ExtractARIBDialogueFromTSBytes(tsBytes []byte, tempDir string, subtitlePID int) string {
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

	probe, err := ProbeMedia(tmpPath, 0, 0)
	if err != nil {
		return ""
	}
	if !probe.HasSubtitles && subtitlePID > 0 {
		probe.HasSubtitles = true
		probe.SubtitlePID = subtitlePID
	}
	if !probe.HasSubtitles {
		return ""
	}
	cues, err := ExtractARIBSubtitles(probe)
	if err != nil || len(cues) == 0 {
		return ""
	}
	return LookupDialogueRange(cues, mathMax0(probe.Duration-6.0), probe.Duration)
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
		if tsIdx < 0 || tsIdx+1 >= len(lines) {
			continue
		}
		textRaw := strings.Join(lines[tsIdx+1:], "\n")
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
			continue
		}
		cues = append(cues, SubtitleCue{Start: startSec, End: endSec, Text: txt})
	}
	sort.Slice(cues, func(i, j int) bool { return cues[i].Start < cues[j].Start })
	for i := range cues {
		if cues[i].End <= cues[i].Start || cues[i].End-cues[i].Start > 15.0 {
			capEnd := cues[i].Start + 4.5
			if i+1 < len(cues) && cues[i+1].Start > cues[i].Start+0.2 && cues[i+1].Start < capEnd {
				capEnd = cues[i+1].Start
			}
			cues[i].End = capEnd
		}
	}
	return cues
}

func LookupDialogueAt(cues []SubtitleCue, t float64) string {
	if len(cues) == 0 {
		return ""
	}
	var exact []string
	seen := make(map[string]bool)
	for _, c := range cues {
		if t >= c.Start-0.3 && t <= c.End+0.3 {
			if !seen[c.Text] {
				seen[c.Text] = true
				exact = append(exact, c.Text)
			}
		}
	}
	if len(exact) > 0 {
		return strings.Join(exact, "\n")
	}
	// Fallback: nearest cue within +-1.8s
	bestDist := 1.81
	bestText := ""
	for _, c := range cues {
		var d float64
		if t < c.Start {
			d = c.Start - t
		} else if t > c.End {
			d = t - c.End
		}
		if d < bestDist {
			bestDist = d
			bestText = c.Text
		}
	}
	return bestText
}

func LookupDialogueRange(cues []SubtitleCue, start, end float64) string {
	if len(cues) == 0 {
		return ""
	}
	if end < start {
		end = start
	}
	var out []string
	seen := make(map[string]bool)
	for _, c := range cues {
		if c.End >= start-0.5 && c.Start <= end+0.5 {
			if !seen[c.Text] {
				seen[c.Text] = true
				out = append(out, c.Text)
			}
		}
	}
	return strings.Join(out, "\n")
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

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
)

type MediaProbe struct {
	Path                string  `json:"path"`
	FormatName          string  `json:"formatName"`
	Codec               string  `json:"codec"`
	SrcWidth            int     `json:"srcWidth"`
	SrcHeight           int     `json:"srcHeight"`
	DisplayWidth        int     `json:"displayWidth"`
	DisplayHeight       int     `json:"displayHeight"`
	FPS                 float64 `json:"fps"`
	Duration            float64 `json:"duration"`
	FormatStartTime     float64 `json:"formatStartTime,omitempty"`
	StartTime           float64 `json:"startTime"`
	AudioStartTime      float64 `json:"audioStartTime"`
	HasAudio            bool    `json:"hasAudio"`
	AudioCodec          string  `json:"audioCodec"`
	AudioChannels       int     `json:"audioChannels"`
	AudioSampleRate     int     `json:"audioSampleRate"`
	IsInterlaced        bool    `json:"isInterlaced"`
	FieldOrder          string  `json:"fieldOrder"`
	VideoStreamIndex    int     `json:"videoStreamIndex"`
	AudioStreamIndex    *int    `json:"audioStreamIndex"`
	SubtitleStreamIndex *int    `json:"subtitleStreamIndex"`
	VideoPID            int     `json:"videoPid"`
	AudioPID            int     `json:"audioPid"`
	SubtitlePID         int     `json:"subtitlePid"`
	HasSubtitles        bool    `json:"hasSubtitles"`
	ProgramID           int     `json:"programId"`
}

func parseFraction(val string, def float64) float64 {
	val = strings.TrimSpace(val)
	if val == "" || val == "0/0" {
		return def
	}
	if a, b, ok := strings.Cut(val, "/"); ok {
		fa, errA := strconv.ParseFloat(a, 64)
		fb, errB := strconv.ParseFloat(b, 64)
		if errA == nil && errB == nil && fb != 0 {
			return fa / fb
		}
		return def
	}
	if f, err := strconv.ParseFloat(val, 64); err == nil {
		return f
	}
	return def
}

func parseStreamPID(idStr string) int {
	idStr = strings.TrimSpace(idStr)
	if idStr == "" {
		return 0
	}
	v, err := strconv.ParseInt(idStr, 0, 64)
	if err != nil {
		return 0
	}
	return int(v)
}

func ffmpegStreamSpec(p MediaProbe, kind string) string {
	switch kind {
	case "audio":
		if p.AudioPID > 0 {
			return fmt.Sprintf("0:i:0x%x", p.AudioPID)
		}
		if p.AudioStreamIndex != nil {
			return fmt.Sprintf("0:%d", *p.AudioStreamIndex)
		}
		return "0:a:0"
	case "subtitle":
		if p.SubtitlePID > 0 {
			return fmt.Sprintf("0:i:0x%x", p.SubtitlePID)
		}
		if p.SubtitleStreamIndex != nil {
			return fmt.Sprintf("0:%d", *p.SubtitleStreamIndex)
		}
		return "0:s:0"
	default:
		if p.VideoPID > 0 {
			return fmt.Sprintf("0:i:0x%x", p.VideoPID)
		}
		return fmt.Sprintf("0:%d", p.VideoStreamIndex)
	}
}

type ffprobeStream struct {
	Index             int    `json:"index"`
	ID                string `json:"id"`
	CodecType         string `json:"codec_type"`
	CodecName         string `json:"codec_name"`
	Width             int    `json:"width"`
	Height            int    `json:"height"`
	SampleAspectRatio string `json:"sample_aspect_ratio"`
	AvgFrameRate      string `json:"avg_frame_rate"`
	RFrameRate        string `json:"r_frame_rate"`
	StartTime         string `json:"start_time"`
	Duration          string `json:"duration"`
	FieldOrder        string `json:"field_order"`
	Channels          int    `json:"channels"`
	SampleRate        string `json:"sample_rate"`
}

type ffprobeProgram struct {
	ProgramID int             `json:"program_id"`
	Streams   []ffprobeStream `json:"streams"`
}

type ffprobeResult struct {
	Streams  []ffprobeStream  `json:"streams"`
	Programs []ffprobeProgram `json:"programs"`
	Format   struct {
		FormatName string `json:"format_name"`
		StartTime  string `json:"start_time"`
		Duration   string `json:"duration"`
	} `json:"format"`
}

var errTargetStreamNotReady = errors.New("requested service/video PID stream dimensions not yet probed")

// ProbeMediaFast probes TS/media headers with smaller limits first (~120ms vs ~170ms)
// and falls back to the full ProbeMedia scan if needed.
func ProbeMediaFast(path string, serviceID, videoPID int) (MediaProbe, error) {
	if pr, err := probeMediaWithLimits(path, serviceID, videoPID, "1500000", "2000000", true); err == nil {
		return pr, nil
	}
	return ProbeMedia(path, serviceID, videoPID)
}

func ProbeMedia(path string, serviceID int, videoPID int) (MediaProbe, error) {
	pr, err := probeMediaWithLimits(path, serviceID, videoPID, "8000000", "10000000", true)
	if err == nil {
		return pr, nil
	}
	if errors.Is(err, errTargetStreamNotReady) {
		return probeMediaWithLimits(path, serviceID, videoPID, "15000000", "25000000", false)
	}
	return pr, err
}

func probeMediaWithLimits(path string, serviceID int, videoPID int, analyzeDur, probeSize string, strictTarget bool) (MediaProbe, error) {
	cmd := exec.Command(
		"ffprobe",
		"-v", "quiet",
		"-analyzeduration", analyzeDur,
		"-probesize", probeSize,
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		"-show_programs",
		path,
	)
	hideCmdWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return MediaProbe{}, fmt.Errorf("ffprobe failed: %w", err)
	}
	var data ffprobeResult
	if err := json.Unmarshal(out, &data); err != nil {
		return MediaProbe{}, fmt.Errorf("ffprobe json parse error: %w", err)
	}
	return selectMediaProbe(path, data, serviceID, videoPID, strictTarget)
}

func pickLargestVideo(streams []ffprobeStream) *ffprobeStream {
	bestIdx := -1
	bestArea := -1
	for i, s := range streams {
		if s.CodecType == "video" && s.Width > 0 {
			area := s.Width * s.Height
			if area > bestArea {
				bestArea = area
				bestIdx = i
			}
		}
	}
	if bestIdx < 0 {
		return nil
	}
	return &streams[bestIdx]
}

func selectMediaProbe(path string, data ffprobeResult, serviceID, videoPID int, strictTarget bool) (MediaProbe, error) {
	var chosenProg *ffprobeProgram
	if serviceID > 0 && len(data.Programs) > 0 {
		for i := range data.Programs {
			if data.Programs[i].ProgramID == serviceID {
				chosenProg = &data.Programs[i]
				break
			}
		}
	}

	var vStream *ffprobeStream
	if chosenProg != nil {
		if videoPID > 0 {
			for i := range chosenProg.Streams {
				s := &chosenProg.Streams[i]
				if parseStreamPID(s.ID) == videoPID {
					if s.CodecType == "video" && s.Width > 0 {
						vStream = s
						break
					}
					return MediaProbe{}, errTargetStreamNotReady
				}
			}
		}
		if vStream == nil {
			vStream = pickLargestVideo(chosenProg.Streams)
			if vStream == nil {
				hasUnprobedVideo := false
				for _, s := range chosenProg.Streams {
					if s.CodecType == "video" {
						hasUnprobedVideo = true
						break
					}
				}
				if hasUnprobedVideo || len(data.Programs) > 1 {
					return MediaProbe{}, errTargetStreamNotReady
				}
			}
		}
	} else if videoPID > 0 {
		for i := range data.Streams {
			s := &data.Streams[i]
			if parseStreamPID(s.ID) == videoPID {
				if s.CodecType == "video" && s.Width > 0 {
					vStream = s
					break
				}
				return MediaProbe{}, errTargetStreamNotReady
			}
		}
		if vStream == nil {
			if strictTarget || len(data.Programs) > 1 {
				return MediaProbe{}, errTargetStreamNotReady
			}
			vStream = pickLargestVideo(data.Streams)
		}
	} else if serviceID > 0 {
		if strictTarget || len(data.Programs) > 1 {
			return MediaProbe{}, errTargetStreamNotReady
		}
		vStream = pickLargestVideo(data.Streams)
	} else {
		vStream = pickLargestVideo(data.Streams)
	}
	if vStream == nil {
		return MediaProbe{}, errors.New("no valid video stream found in file")
	}

	vIndex := vStream.Index
	if chosenProg == nil && len(data.Programs) > 0 {
		for i := range data.Programs {
			for _, ps := range data.Programs[i].Streams {
				if ps.Index == vIndex {
					chosenProg = &data.Programs[i]
					break
				}
			}
			if chosenProg != nil {
				break
			}
		}
	}

	progStreams := data.Streams
	if chosenProg != nil {
		progStreams = chosenProg.Streams
	}
	var audioStreams []ffprobeStream
	for _, s := range progStreams {
		if s.CodecType == "audio" && s.Channels > 0 {
			audioStreams = append(audioStreams, s)
		}
	}
	if len(audioStreams) == 0 {
		if chosenProg != nil {
			for _, s := range progStreams {
				if s.CodecType == "audio" {
					audioStreams = append(audioStreams, s)
				}
			}
		} else {
			for _, s := range data.Streams {
				if s.CodecType == "audio" && s.Channels > 0 {
					audioStreams = append(audioStreams, s)
				}
			}
		}
	}
	var aStream *ffprobeStream
	var aIndex *int
	if len(audioStreams) > 0 {
		aStream = &audioStreams[0]
		idx := aStream.Index
		aIndex = &idx
	}

	var subStreams []ffprobeStream
	for _, s := range progStreams {
		if s.CodecType == "subtitle" {
			subStreams = append(subStreams, s)
		}
	}
	// Only fall back to all streams when no specific program/service was matched;
	// in multi-program BS/CS TS streams, falling back to data.Streams would steal another channel's subtitles.
	if len(subStreams) == 0 && chosenProg == nil {
		for _, s := range data.Streams {
			if s.CodecType == "subtitle" {
				subStreams = append(subStreams, s)
			}
		}
	}
	var sIndex *int
	sPID := 0
	if len(subStreams) > 0 {
		idx := subStreams[0].Index
		sIndex = &idx
		sPID = parseStreamPID(subStreams[0].ID)
	}

	srcW := vStream.Width
	if srcW <= 0 {
		srcW = 1920
	}
	srcH := vStream.Height
	if srcH <= 0 {
		srcH = 1080
	}
	sar := parseFraction(strings.ReplaceAll(vStream.SampleAspectRatio, ":", "/"), 1.0)
	if sar <= 0 {
		sar = 1.0
	}
	dispW := int(math.Round(float64(srcW) * sar))
	if srcH == 1080 && dispW >= 1900 && dispW <= 1940 {
		dispW = 1920
	} else if dispW%2 != 0 {
		dispW++
	}
	dispH := srcH

	fps := parseFraction(vStream.AvgFrameRate, 0.0)
	if fps <= 0 {
		fps = parseFraction(vStream.RFrameRate, 29.97)
	}
	if fps <= 1.0 || fps > 120.0 {
		fps = 29.97
	}

	startTime, _ := strconv.ParseFloat(vStream.StartTime, 64)
	formatStartTime, fErr := strconv.ParseFloat(data.Format.StartTime, 64)
	if vStream.StartTime == "" {
		startTime = formatStartTime
	}
	if fErr != nil || data.Format.StartTime == "" || data.Format.StartTime == "N/A" {
		formatStartTime = startTime
	}
	audioStartTime := startTime
	if aStream != nil && aStream.StartTime != "" && aStream.StartTime != "N/A" {
		if v, err := strconv.ParseFloat(aStream.StartTime, 64); err == nil {
			audioStartTime = v
		}
	}
	dur, _ := strconv.ParseFloat(data.Format.Duration, 64)
	if dur <= 0 {
		dur, _ = strconv.ParseFloat(vStream.Duration, 64)
	}
	if dur <= 0 {
		dur = 1.0
	}

	fieldOrder := vStream.FieldOrder
	if fieldOrder == "" {
		fieldOrder = "progressive"
	}
	codecName := vStream.CodecName
	if codecName == "" {
		codecName = "unknown"
	}
	isInterlaced := fieldOrder == "tt" || fieldOrder == "bb" || fieldOrder == "tb" || fieldOrder == "bt" || codecName == "mpeg2video"

	aCodec := ""
	aChan := 0
	aSR := 0
	aPID := 0
	if aStream != nil {
		aCodec = aStream.CodecName
		aChan = aStream.Channels
		aSR, _ = strconv.Atoi(aStream.SampleRate)
		aPID = parseStreamPID(aStream.ID)
	}
	progID := serviceID
	if chosenProg != nil {
		progID = chosenProg.ProgramID
	}

	return MediaProbe{
		Path:                path,
		FormatName:          data.Format.FormatName,
		Codec:               codecName,
		SrcWidth:            srcW,
		SrcHeight:           srcH,
		DisplayWidth:        dispW,
		DisplayHeight:       dispH,
		FPS:                 math.Round(fps*1000) / 1000,
		Duration:            math.Round(dur*1000) / 1000,
		FormatStartTime:     formatStartTime,
		StartTime:           startTime,
		AudioStartTime:      audioStartTime,
		HasAudio:            aStream != nil,
		AudioCodec:          aCodec,
		AudioChannels:       aChan,
		AudioSampleRate:     aSR,
		IsInterlaced:        isInterlaced,
		FieldOrder:          fieldOrder,
		VideoStreamIndex:    vIndex,
		AudioStreamIndex:    aIndex,
		SubtitleStreamIndex: sIndex,
		VideoPID:            parseStreamPID(vStream.ID),
		AudioPID:            aPID,
		SubtitlePID:         sPID,
		HasSubtitles:        sIndex != nil,
		ProgramID:           progID,
	}, nil
}

func DeintEffectiveFPS(baseFPS float64, deint string, preview bool) float64 {
	if deint == "bwdif60" || deint == "estdif60" {
		return baseFPS * 2.0
	}
	if deint == "ivtc24" {
		if preview {
			return baseFPS
		}
		return baseFPS * 0.8
	}
	return baseFPS
}

func BuildFFmpegDeintFilter(deint string) string {
	switch deint {
	case "bwdif60":
		return "bwdif=mode=send_field:parity=auto:deint=all"
	case "bwdif30":
		return "bwdif=mode=send_frame:parity=auto:deint=all"
	case "estdif":
		return "estdif=mode=frame:parity=auto:deint=all"
	case "estdif60":
		return "estdif=mode=field:parity=auto:deint=all"
	case "ivtc24":
		return "fieldmatch=order=auto:combmatch=full,decimate"
	default:
		return "null"
	}
}

func BuildPreviewDeintFilter(deint string) string {
	switch deint {
	case "bwdif60":
		return "bwdif=mode=send_field:parity=auto:deint=all"
	case "bwdif30":
		return "bwdif=mode=send_frame:parity=auto:deint=all"
	case "estdif":
		return "estdif=mode=frame:parity=auto:deint=all"
	case "estdif60":
		return "estdif=mode=field:parity=auto:deint=all"
	case "ivtc24":
		return "fieldmatch=order=auto:combmatch=full"
	default:
		return "null"
	}
}

func calcPreviewStreamDims(dispW, dispH, maxH int) (int, int) {
	if dispW <= 0 {
		dispW = 1280
	}
	if dispH <= 0 {
		dispH = 720
	}
	if maxH <= 0 {
		maxH = 720
	}
	outW, outH := dispW, dispH
	if outH > maxH {
		outW = int(math.Round(float64(dispW) * float64(maxH) / float64(dispH)))
		outH = maxH
	}
	outW = max(16, (outW/2)*2)
	outH = max(16, (outH/2)*2)
	return outW, outH
}

func BuildRealtimePreviewDeintFilter(deint string) string {
	switch deint {
	case "bwdif60", "estdif60":
		return "bwdif=mode=send_field:parity=auto:deint=all"
	case "bwdif30", "estdif", "ivtc24":
		return "bwdif=mode=send_frame:parity=auto:deint=all"
	default:
		return ""
	}
}

// PreviewStreamMIMEType returns the MediaSource MIME string matching BuildPreviewStreamArgs output.
func PreviewStreamMIMEType(p MediaProbe) string {
	if p.AudioStreamIndex != nil || p.AudioPID > 0 {
		return `video/mp4; codecs="avc1.42e029, mp4a.40.2"`
	}
	return `video/mp4; codecs="avc1.42e029"`
}

func BuildPreviewStreamArgs(p MediaProbe, startSec, durSec float64, deint string) ([]string, error) {
	if strings.TrimSpace(p.Path) == "" {
		return nil, fmt.Errorf("missing media path")
	}
	if startSec < 0 {
		startSec = 0
	}
	if p.Duration > 0 {
		maxStart := math.Max(0, p.Duration-0.05)
		if startSec > maxStart {
			startSec = maxStart
		}
	}
	preSS := math.Max(0, startSec-1.2)
	relSS := math.Max(0, startSec-preSS)
	outW, outH := calcPreviewStreamDims(p.DisplayWidth, p.DisplayHeight, 720)
	scaleFlt := fmt.Sprintf("scale=%d:%d:flags=bilinear,setsar=1,format=yuv420p", outW, outH)
	vf := scaleFlt
	if deintFlt := BuildRealtimePreviewDeintFilter(deint); deintFlt != "" {
		vf = deintFlt + "," + scaleFlt
	}

	args := []string{
		"-y", "-hide_banner", "-loglevel", "error",
		"-fflags", "+genpts+discardcorrupt",
		"-analyzeduration", "8000000", "-probesize", "10000000",
		"-ss", fmt.Sprintf("%.3f", preSS),
		"-i", p.Path,
		"-ss", fmt.Sprintf("%.3f", relSS),
	}
	if durSec > 0 {
		args = append(args, "-t", fmt.Sprintf("%.3f", durSec))
	}
	vSpec := ffmpegStreamSpec(p, "video")
	args = append(args, "-map", vSpec)
	if p.AudioStreamIndex != nil || p.AudioPID > 0 {
		aSpec := ffmpegStreamSpec(p, "audio")
		args = append(args, "-map", aSpec, "-c:a", "aac", "-ac", "2", "-ar", "48000", "-b:a", "128k")
	} else {
		args = append(args, "-an")
	}
	args = append(args,
		"-vf", vf,
		"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-profile:v", "baseline", "-level:v", "4.1", "-crf", "24",
		"-g", "60", "-bf", "0", "-sn", "-avoid_negative_ts", "make_zero",
		"-f", "mp4", "-movflags", "frag_keyframe+empty_moov+default_base_moof",
		"-frag_duration", "200000",
		"pipe:1",
	)
	return args, nil
}

type frameKey struct {
	path  string
	vpid  int
	deint string
	idx   int
}

type cachedFrame struct {
	key  frameKey
	jpg  []byte
	actT float64
}

type FrameCache struct {
	mu      sync.Mutex
	maxSize int
	items   map[frameKey]int
	order   []cachedFrame
}

func NewFrameCache(maxSize int) *FrameCache {
	if maxSize <= 0 {
		maxSize = 180
	}
	return &FrameCache{
		maxSize: maxSize,
		items:   make(map[frameKey]int, maxSize),
		order:   make([]cachedFrame, 0, maxSize),
	}
}

func (fc *FrameCache) Clear() {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	fc.items = make(map[frameKey]int, fc.maxSize)
	fc.order = fc.order[:0]
}

func (fc *FrameCache) ClearPath(path string) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	var kept []cachedFrame
	for _, it := range fc.order {
		if it.key.path != path {
			kept = append(kept, it)
		}
	}
	fc.order = kept
	fc.items = make(map[frameKey]int, len(kept))
	for i, it := range fc.order {
		fc.items[it.key] = i
	}
}

func (fc *FrameCache) Get(k frameKey) ([]byte, float64, bool) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	idx, ok := fc.items[k]
	if !ok {
		return nil, 0, false
	}
	item := fc.order[idx]
	// Move to back
	if idx != len(fc.order)-1 {
		copy(fc.order[idx:], fc.order[idx+1:])
		fc.order[len(fc.order)-1] = item
		for i := idx; i < len(fc.order); i++ {
			fc.items[fc.order[i].key] = i
		}
	}
	return item.jpg, item.actT, true
}

func (fc *FrameCache) PutBatch(batch []cachedFrame) {
	if len(batch) == 0 {
		return
	}
	fc.mu.Lock()
	defer fc.mu.Unlock()
	for _, it := range batch {
		if idx, ok := fc.items[it.key]; ok {
			fc.order[idx].jpg = it.jpg
			fc.order[idx].actT = it.actT
			continue
		}
		if len(fc.order) >= fc.maxSize {
			evict := fc.order[0]
			delete(fc.items, evict.key)
			copy(fc.order[0:], fc.order[1:])
			fc.order[len(fc.order)-1] = it
			for i := 0; i < len(fc.order); i++ {
				fc.items[fc.order[i].key] = i
			}
		} else {
			fc.items[it.key] = len(fc.order)
			fc.order = append(fc.order, it)
		}
	}
}

func splitMJPEG(raw []byte) [][]byte {
	var frames [][]byte
	n := len(raw)
	i := 0
	for i+2 < n {
		// Find SOI: FF D8
		pos := bytes.Index(raw[i:], []byte{0xFF, 0xD8, 0xFF})
		if pos < 0 {
			break
		}
		start := i + pos
		endRel := bytes.Index(raw[start+2:], []byte{0xFF, 0xD9})
		if endRel < 0 {
			break
		}
		end := start + 2 + endRel + 2
		cp := make([]byte, end-start)
		copy(cp, raw[start:end])
		frames = append(frames, cp)
		i = end
	}
	return frames
}

// summarizeFFmpegStderr filters out non-fatal MPEG-2/H.264 TS probe noise when
// fatal lines exist and returns the trailing tail up to maxLen runes.
func summarizeFFmpegStderr(raw string, maxLen int) string {
	norm := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	rawLines := strings.Split(norm, "\n")
	var useful []string
	var all []string
	for _, ln := range rawLines {
		s := strings.TrimSpace(ln)
		if s == "" {
			continue
		}
		all = append(all, s)
		if strings.Contains(s, "Invalid frame dimensions 0x0") ||
			strings.Contains(s, "Last message repeated") ||
			strings.Contains(s, "non-existing PPS") ||
			strings.Contains(s, "no frame!") {
			continue
		}
		useful = append(useful, s)
	}
	chosen := useful
	if len(chosen) == 0 {
		chosen = all
	}
	msg := strings.Join(chosen, " | ")
	if maxLen > 0 {
		rs := []rune(msg)
		if len(rs) > maxLen {
			msg = "..." + string(rs[len(rs)-maxLen:])
		}
	}
	return msg
}

func mjpegScaleFilter(prefix string, w, h int, flags string) string {
	if flags == "" {
		flags = "lanczos"
	}
	var scale string
	if w > 0 && h > 0 {
		scale = fmt.Sprintf("scale=%d:%d:flags=%s:in_color_matrix=bt709:in_range=tv:out_range=pc,format=yuvj420p", w, h, flags)
	} else {
		scale = "scale=in_color_matrix=bt709:in_range=tv:out_range=pc,format=yuvj420p"
	}
	if prefix != "" {
		return prefix + "," + scale
	}
	return scale
}

func runFFmpegPipe(args ...string) ([]byte, error) {
	fullArgs := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, args...)
	ctx, cancel := context.WithTimeout(context.Background(), defaultCmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffmpeg", fullArgs...)
	hideCmdWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("ffmpeg timed out after %v", defaultCmdTimeout)
		}
		return nil, fmt.Errorf("ffmpeg failed (%w): %s", err, summarizeFFmpegStderr(stderr.String(), 400))
	}
	return stdout.Bytes(), nil
}

func (fc *FrameCache) GetFrameJPEG(p MediaProbe, t float64, deint string) ([]byte, float64, error) {
	if deint == "" {
		deint = "bwdif60"
	}
	dur := math.Max(0.05, p.Duration)
	if t < 0 {
		t = 0
	} else if t > dur-0.01 {
		t = math.Max(0, dur-0.01)
	}
	effFPS := DeintEffectiveFPS(p.FPS, deint, true)
	targetIdx := int(math.Round(t * effFPS))
	if targetIdx < 0 {
		targetIdx = 0
	}
	key := frameKey{path: p.Path, vpid: p.VideoPID, deint: deint, idx: targetIdx}
	if jb, actT, ok := fc.Get(key); ok {
		return jb, actT, nil
	}

	winBefore := 0.25
	winDur := 1.05
	seekRel := math.Max(0, t-winBefore)
	preSS := math.Max(0, seekRel-1.4)
	relSS := math.Max(0, seekRel-preSS)
	vSpec := ffmpegStreamSpec(p, "video")
	deintFlt := BuildPreviewDeintFilter(deint)
	vf := mjpegScaleFilter(deintFlt, p.DisplayWidth, p.DisplayHeight, "lanczos")

	raw, err := runFFmpegPipe(
		"-analyzeduration", "8000000",
		"-probesize", "10000000",
		"-ss", fmt.Sprintf("%.3f", preSS),
		"-i", p.Path,
		"-ss", fmt.Sprintf("%.3f", relSS),
		"-t", fmt.Sprintf("%.3f", winDur),
		"-map", vSpec,
		"-vf", vf,
		"-an", "-sn",
		"-strict", "unofficial",
		"-f", "image2pipe", "-vcodec", "mjpeg", "-q:v", "4", "pipe:1",
	)
	if err == nil {
		jpegs := splitMJPEG(raw)
		if len(jpegs) > 0 {
			batch := make([]cachedFrame, 0, len(jpegs)+1)
			bestIdx := 0
			bestDiff := 1e18
			for i, jb := range jpegs {
				rt := seekRel + float64(i)/effFPS
				if rt >= dur {
					rt = dur - 0.01
				}
				fidx := int(math.Round(rt * effFPS))
				k := frameKey{path: p.Path, vpid: p.VideoPID, deint: deint, idx: fidx}
				batch = append(batch, cachedFrame{key: k, jpg: jb, actT: rt})
				if d := math.Abs(rt - t); d < bestDiff {
					bestDiff = d
					bestIdx = i
				}
			}
			bestRT := seekRel + float64(bestIdx)/effFPS
			bestJB := jpegs[bestIdx]
			if batch[bestIdx].key != key {
				batch = append(batch, cachedFrame{key: key, jpg: bestJB, actT: bestRT})
			}
			fc.PutBatch(batch)
			return bestJB, bestRT, nil
		}
	}

	// Single-frame fallback (e.g. near EOF)
	preSS2 := math.Max(0, t-1.8)
	relSS2 := math.Max(0, t-preSS2)
	raw2, err2 := runFFmpegPipe(
		"-analyzeduration", "8000000",
		"-probesize", "10000000",
		"-ss", fmt.Sprintf("%.3f", preSS2),
		"-i", p.Path,
		"-ss", fmt.Sprintf("%.3f", relSS2),
		"-map", vSpec,
		"-vf", vf,
		"-frames:v", "1",
		"-an", "-sn",
		"-strict", "unofficial",
		"-f", "image2pipe", "-vcodec", "mjpeg", "-q:v", "4", "pipe:1",
	)
	if err2 == nil {
		if jpegs := splitMJPEG(raw2); len(jpegs) > 0 {
			fc.PutBatch([]cachedFrame{{key: key, jpg: jpegs[0], actT: t}})
			return jpegs[0], t, nil
		}
	}

	// Third near-EOF fallback without output -ss (handles multi-program TS where container duration exceeds primary video)
	for _, preSS3 := range []float64{math.Max(0, t-4.5), 0} {
		raw3, err3 := runFFmpegPipe(
			"-analyzeduration", "8000000",
			"-probesize", "10000000",
			"-ss", fmt.Sprintf("%.3f", preSS3),
			"-i", p.Path,
			"-t", "4.600",
			"-map", vSpec,
			"-vf", vf,
			"-an", "-sn",
			"-strict", "unofficial",
			"-f", "image2pipe", "-vcodec", "mjpeg", "-q:v", "4", "pipe:1",
		)
		if err3 == nil {
			if jpegs := splitMJPEG(raw3); len(jpegs) > 0 {
				lastJB := jpegs[len(jpegs)-1]
				fc.PutBatch([]cachedFrame{{key: key, jpg: lastJB, actT: t}})
				return lastJB, t, nil
			}
		} else if err2 == nil {
			err2 = err3
		}
		if preSS3 == 0 {
			break
		}
	}
	if err2 != nil {
		return nil, t, err2
	}
	return nil, t, errors.New("could not decode frame at requested timestamp")
}

func (fc *FrameCache) GetFrameImage(p MediaProbe, t float64, deint string) (image.Image, float64, error) {
	jb, actT, err := fc.GetFrameJPEG(p, t, deint)
	if err != nil {
		return nil, actT, err
	}
	img, err := jpeg.Decode(bytes.NewReader(jb))
	if err != nil {
		return nil, actT, err
	}
	return img, actT, nil
}

func (fc *FrameCache) GetFramePNG(p MediaProbe, t float64, deint string) ([]byte, float64, error) {
	img, actT, err := fc.GetFrameImage(p, t, deint)
	if err != nil {
		return nil, actT, err
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, actT, err
	}
	return buf.Bytes(), actT, nil
}

type FilmstripThumb struct {
	T       float64 `json:"t"`
	DataURL string  `json:"dataUrl"`
}

func GetFilmstrip(p MediaProbe, count int) []FilmstripThumb {
	if count < 4 {
		count = 4
	} else if count > 24 {
		count = 24
	}
	dur := math.Max(0.2, p.Duration)
	vSpec := ffmpegStreamSpec(p, "video")

	// For long TS files (>15s, up to 30m), parallel keyframe-seek extraction runs in <2s
	// instead of decoding the entire stream linearly.
	if dur > 15.0 {
		results := make([]FilmstripThumb, count)
		hasSlot := make([]bool, count)
		jobs := make(chan int, count)
		for i := 0; i < count; i++ {
			jobs <- i
		}
		close(jobs)

		workers := 4
		if count < workers {
			workers = count
		}
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobs {
					t := dur * (float64(idx) + 0.5) / float64(count)
					if t > dur-0.05 {
						t = math.Max(0, dur-0.05)
					}
					vf := "bwdif=mode=send_frame:parity=auto:deint=all,scale=192:108:flags=fast_bilinear:in_color_matrix=bt709:in_range=tv:out_range=pc,format=yuvj420p"
					raw, err := runFFmpegPipe(
						"-analyzeduration", "4000000",
						"-probesize", "6000000",
						"-ss", fmt.Sprintf("%.3f", t),
						"-i", p.Path,
						"-map", vSpec,
						"-frames:v", "1",
						"-vf", vf,
						"-an", "-sn",
						"-strict", "unofficial",
						"-f", "image2pipe", "-vcodec", "mjpeg", "-q:v", "6", "pipe:1",
					)
					if err != nil || len(raw) == 0 {
						continue
					}
					jpegs := splitMJPEG(raw)
					if len(jpegs) > 0 {
						results[idx] = FilmstripThumb{
							T:       math.Round(t*1000) / 1000,
							DataURL: "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpegs[0]),
						}
						hasSlot[idx] = true
					}
				}
			}()
		}
		wg.Wait()

		out := make([]FilmstripThumb, 0, count)
		for i := 0; i < count; i++ {
			if hasSlot[i] {
				out = append(out, results[i])
			}
		}
		if len(out) > 0 {
			return out
		}
	}

	rate := float64(count) / dur
	vf := fmt.Sprintf("fps=%.6f,bwdif=mode=send_frame:parity=auto:deint=all,scale=192:108:flags=bilinear:in_color_matrix=bt709:in_range=tv:out_range=pc,format=yuvj420p", rate)
	raw, err := runFFmpegPipe(
		"-analyzeduration", "8000000",
		"-probesize", "10000000",
		"-i", p.Path,
		"-map", vSpec,
		"-vf", vf,
		"-frames:v", strconv.Itoa(count),
		"-an", "-sn",
		"-strict", "unofficial",
		"-f", "image2pipe", "-vcodec", "mjpeg", "-q:v", "6", "pipe:1",
	)
	if err != nil {
		return []FilmstripThumb{}
	}
	jpegs := splitMJPEG(raw)
	out := make([]FilmstripThumb, 0, len(jpegs))
	for i, jb := range jpegs {
		t := dur * (float64(i) + 0.5) / float64(max(1, len(jpegs)))
		out = append(out, FilmstripThumb{
			T:       math.Round(t*1000) / 1000,
			DataURL: "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jb),
		})
	}
	return out
}

type BurstThumbItem struct {
	FrameIndex int     `json:"frameIndex"`
	T          float64 `json:"t"`
	IsCenter   bool    `json:"isCenter"`
	DataURL    string  `json:"dataUrl"`
}

func GetBurstThumbs(p MediaProbe, t float64, deint string, count int) []BurstThumbItem {
	if count < 5 {
		count = 5
	} else if count > 25 {
		count = 25
	}
	dur := math.Max(0.1, p.Duration)
	if t < 0 {
		t = 0
	} else if t > dur-0.01 {
		t = dur - 0.01
	}
	effFPS := DeintEffectiveFPS(p.FPS, deint, true)
	centerIdx := int(math.Round(t * effFPS))
	half := count / 2
	startIdx := max(0, centerIdx-half)
	startT := float64(startIdx) / effFPS
	preSS := math.Max(0, startT-1.5)
	relSS := math.Max(0, startT-preSS)
	vSpec := ffmpegStreamSpec(p, "video")
	deintFlt := BuildPreviewDeintFilter(deint)
	vf := mjpegScaleFilter(deintFlt, 224, 126, "bilinear")
	raw, err := runFFmpegPipe(
		"-analyzeduration", "8000000",
		"-probesize", "10000000",
		"-ss", fmt.Sprintf("%.3f", preSS),
		"-i", p.Path,
		"-ss", fmt.Sprintf("%.3f", relSS),
		"-map", vSpec,
		"-vf", vf,
		"-frames:v", strconv.Itoa(count),
		"-an", "-sn",
		"-strict", "unofficial",
		"-f", "image2pipe", "-vcodec", "mjpeg", "-q:v", "5", "pipe:1",
	)
	if err != nil {
		return []BurstThumbItem{}
	}
	jpegs := splitMJPEG(raw)
	items := make([]BurstThumbItem, 0, len(jpegs))
	for i, jb := range jpegs {
		fidx := startIdx + i
		ft := float64(fidx) / effFPS
		if ft > dur {
			break
		}
		items = append(items, BurstThumbItem{
			FrameIndex: fidx,
			T:          math.Round(ft*10000) / 10000,
			IsCenter:   fidx == centerIdx,
			DataURL:    "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jb),
		})
	}
	return items
}

type WaveformResult struct {
	HasAudio  bool      `json:"hasAudio"`
	Peaks     []float64 `json:"peaks"`
	Duration  float64   `json:"duration"`
	OffsetSec float64   `json:"offsetSec"`
}

func ExtractAudioAndWaveform(p MediaProbe, audioOutPath, waveOutPath string, numBins int) WaveformResult {
	_ = os.MkdirAll(filepath.Dir(audioOutPath), 0755)
	_ = os.MkdirAll(filepath.Dir(waveOutPath), 0755)
	dur := math.Max(0.1, p.Duration)
	if p.AudioStreamIndex == nil && p.AudioPID == 0 {
		res := WaveformResult{HasAudio: false, Peaks: []float64{}, Duration: math.Round(dur*1000) / 1000, OffsetSec: 0}
		_ = atomicWriteJSON(waveOutPath, res)
		return res
	}

	offset := p.StartTime - p.AudioStartTime
	wrap := float64(int64(1)<<33) / 90000.0
	if offset < -40000.0 {
		offset += wrap
	} else if offset > 40000.0 {
		offset -= wrap
	}
	if math.Abs(offset) > 10.0 {
		offset = 0.0
	}

	var afilter string
	if offset > 0.005 {
		afilter = fmt.Sprintf("atrim=start=%.4f:duration=%.4f,asetpts=PTS-STARTPTS", offset, dur)
	} else if offset < -0.005 {
		delayMs := int(math.Round(math.Abs(offset) * 1000.0))
		afilter = fmt.Sprintf("adelay=%d:all=1,atrim=duration=%.4f,asetpts=PTS-STARTPTS", delayMs, dur)
	} else {
		afilter = fmt.Sprintf("atrim=duration=%.4f,asetpts=PTS-STARTPTS", dur)
	}

	aSpec := ffmpegStreamSpec(p, "audio")
	tmpM4a := strings.TrimSuffix(audioOutPath, filepath.Ext(audioOutPath)) + ".part.m4a"
	cmd := exec.Command(
		"ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-analyzeduration", "8000000", "-probesize", "10000000",
		"-i", p.Path,
		"-map", aSpec, "-vn", "-sn", "-dn",
		"-af", afilter, "-c:a", "aac", "-b:a", "128k", "-ac", "2", "-movflags", "+faststart", tmpM4a,
		"-map", aSpec, "-vn", "-sn", "-dn",
		"-af", afilter, "-ac", "1", "-ar", "4000", "-f", "s16le", "pipe:1",
	)
	hideCmdWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		if info, stErr := os.Stat(tmpM4a); stErr == nil && info.Size() > 256 {
			pcmBytes := stdout.Bytes()
			nSamples := len(pcmBytes) / 2
			peaks := make([]float64, 0, numBins)
			if nSamples >= numBins {
				binSize := nSamples / numBins
				rawPeaks := make([]float64, numBins)
				maxP := 0.0
				vals := make([]float64, binSize)
				for b := 0; b < numBins; b++ {
					base := b * binSize * 2
					for j := 0; j < binSize; j++ {
						s := int16(binary.LittleEndian.Uint16(pcmBytes[base+j*2 : base+j*2+2]))
						v := math.Abs(float64(s)) / 32768.0
						vals[j] = v
					}
					sort.Float64s(vals)
					p95Idx := int(float64(len(vals)-1) * 0.95)
					pv := vals[p95Idx]
					rawPeaks[b] = pv
					if pv > maxP {
						maxP = pv
					}
				}
				for _, pv := range rawPeaks {
					if maxP > 1e-6 {
						pv = pv / maxP
					}
					if pv > 1.0 {
						pv = 1.0
					}
					peaks = append(peaks, math.Round(pv*1000)/1000)
				}
			} else if nSamples > 0 {
				step := max(1, nSamples/numBins)
				maxP := 0.0
				var raw []float64
				for i := 0; i < nSamples && len(raw) < numBins; i += step {
					s := int16(binary.LittleEndian.Uint16(pcmBytes[i*2 : i*2+2]))
					v := math.Abs(float64(s)) / 32768.0
					raw = append(raw, v)
					if v > maxP {
						maxP = v
					}
				}
				for _, pv := range raw {
					if maxP > 1e-6 {
						pv = pv / maxP
					}
					peaks = append(peaks, math.Round(pv*1000)/1000)
				}
			}
			_ = os.Rename(tmpM4a, audioOutPath)
			res := WaveformResult{
				HasAudio:  true,
				Peaks:     peaks,
				Duration:  math.Round(dur*1000) / 1000,
				OffsetSec: math.Round(offset*10000) / 10000,
			}
			_ = atomicWriteJSON(waveOutPath, res)
			return res
		}
	}
	_ = os.Remove(tmpM4a)
	if s := strings.TrimSpace(stderr.String()); s != "" {
		logMsg("Audio extraction failed for %s: %s", p.Path, s)
	}
	res := WaveformResult{HasAudio: false, Peaks: []float64{}, Duration: math.Round(dur*1000) / 1000, OffsetSec: 0}
	_ = atomicWriteJSON(waveOutPath, res)
	return res
}

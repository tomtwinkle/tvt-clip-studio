package main

import (
	"bytes"
	"container/list"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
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
func findTSSyncOffset(tsBytes []byte) int {
	n := len(tsBytes)
	if n < 188*3 {
		if n >= 188 && tsBytes[0] == 0x47 {
			return 0
		}
		return -1
	}
	limit := min(n-188*2, 188*4)
	for i := 0; i < limit; i++ {
		if tsBytes[i] == 0x47 && tsBytes[i+188] == 0x47 && tsBytes[i+376] == 0x47 {
			return i
		}
	}
	return -1
}

// tsHasPacketsForPID performs a fast 188-byte stride header scan to check whether
// any payload-bearing packet for pid exists in tsBytes (no disk I/O or ffprobe).
func tsHasPacketsForPID(tsBytes []byte, pid int) bool {
	if pid <= 0 || len(tsBytes) < 188 {
		return false
	}
	syncOff := findTSSyncOffset(tsBytes)
	if syncOff < 0 {
		return false
	}
	target := pid & 0x1FFF
	for off := syncOff; off+188 <= len(tsBytes); off += 188 {
		pkt := tsBytes[off : off+188]
		if pkt[0] != 0x47 {
			continue
		}
		p := ((int(pkt[1]) & 0x1F) << 8) | int(pkt[2])
		if p == target && (pkt[3]&0x10) != 0 {
			return true
		}
	}
	return false
}

func extractTSPacketPayload(pkt []byte) ([]byte, bool) {
	if len(pkt) < 188 || pkt[0] != 0x47 {
		return nil, false
	}
	afc := (pkt[3] >> 4) & 0x03
	if afc == 0 || afc == 2 {
		return nil, false
	}
	off := 4
	if afc == 3 {
		if off >= 188 {
			return nil, false
		}
		afLen := int(pkt[off])
		off += 1 + afLen
	}
	if off >= 188 {
		return nil, false
	}
	return pkt[off:188], true
}

func parsePESTimestampPTS(pes []byte) (int64, bool) {
	if len(pes) < 14 || pes[0] != 0 || pes[1] != 0 || pes[2] != 1 {
		return 0, false
	}
	flags := pes[7]
	if (flags & 0x80) == 0 {
		return 0, false
	}
	pts := (int64(pes[9]&0x0E) << 29) |
		(int64(pes[10]) << 22) |
		(int64(pes[11]&0xFE) << 14) |
		(int64(pes[12]) << 7) |
		(int64(pes[13]&0xFE) >> 1)
	return pts, true
}

func tsPTSDiffSeconds(first, last int64) float64 {
	const wrap = int64(1) << 33
	diff := last - first
	if diff < 0 && -diff > wrap/2 {
		diff += wrap
	}
	if diff < 0 {
		return 0
	}
	return float64(diff) / 90000.0
}

func parseMPEG2SeqHeader(buf []byte) (w, h, dispW int, fps float64, ok bool) {
	for i := 0; i+11 < len(buf); i++ {
		if buf[i] != 0x00 || buf[i+1] != 0x00 || buf[i+2] != 0x01 || buf[i+3] != 0xB3 {
			continue
		}
		b4, b5, b6, b7 := buf[i+4], buf[i+5], buf[i+6], buf[i+7]
		sw := (int(b4) << 4) | (int(b5) >> 4)
		sh := ((int(b5) & 0x0F) << 8) | int(b6)
		if sw < 160 || sh < 120 || sw > 4096 || sh > 2160 {
			continue
		}
		arInfo := (b7 >> 4) & 0x0F
		frCode := b7 & 0x0F
		var fr float64
		switch frCode {
		case 1:
			fr = 23.976
		case 2:
			fr = 24.0
		case 3:
			fr = 25.0
		case 4:
			fr = 29.97
		case 5:
			fr = 30.0
		case 6:
			fr = 50.0
		case 7:
			fr = 59.94
		case 8:
			fr = 60.0
		default:
			continue
		}
		dw := sw
		switch arInfo {
		case 2: // DAR 4:3
			dw = int(math.Round(float64(sh) * 4.0 / 3.0))
		case 3: // DAR 16:9
			dw = int(math.Round(float64(sh) * 16.0 / 9.0))
		case 4: // DAR 2.21:1
			dw = int(math.Round(float64(sh) * 2.21))
		}
		if sh == 1080 && dw >= 1900 && dw <= 1940 {
			dw = 1920
		} else if dw%2 != 0 {
			dw++
		}
		return sw, sh, dw, fr, true
	}
	return 0, 0, 0, 0, false
}

func isARIBSubtitlePMTDescriptors(desc []byte) bool {
	for i := 0; i+2 <= len(desc); {
		tag := desc[i]
		dlen := int(desc[i+1])
		i += 2
		if i+dlen > len(desc) {
			break
		}
		body := desc[i : i+dlen]
		switch tag {
		case 0xFD: // data_component_descriptor
			if len(body) >= 2 && ((int(body[0])<<8)|int(body[1])) == 0x0008 {
				return true
			}
		case 0x52: // stream_identifier_descriptor
			if len(body) >= 1 && ((body[0] >= 0x30 && body[0] <= 0x37) || body[0] == 0x87) {
				return true
			}
		}
		i += dlen
	}
	return false
}

// ProbeTSBytesFast extracts MediaProbe metadata directly from in-memory MPEG-2
// broadcast TS bytes (PAT/PMT, MPEG-2 sequence header, and PES PTS span) to
// avoid spawning ffprobe on every instant/auto capture. Returns ok=false for
// non-MPEG2 streams or incomplete headers so callers fall back to ffprobe.
func ProbeTSBytesFast(tsBytes []byte, path string, serviceID, videoPID, subtitlePID int) (MediaProbe, bool) {
	syncOff := findTSSyncOffset(tsBytes)
	if syncOff < 0 {
		return MediaProbe{}, false
	}
	maxScan := min(len(tsBytes), syncOff+1536*1024)

	// Collect PAT sections to map program_number -> PMT PID
	pmtByProg := make(map[int]int)
	var patBuf []byte
	for off := syncOff; off+188 <= maxScan; off += 188 {
		pkt := tsBytes[off : off+188]
		if pkt[0] != 0x47 {
			continue
		}
		pid := ((int(pkt[1]) & 0x1F) << 8) | int(pkt[2])
		if pid != 0x0000 {
			continue
		}
		pusi := (pkt[1] & 0x40) != 0
		pay, ok := extractTSPacketPayload(pkt)
		if !ok {
			continue
		}
		if pusi {
			if len(pay) < 1 {
				continue
			}
			ptr := int(pay[0])
			if 1+ptr >= len(pay) {
				continue
			}
			patBuf = append(patBuf[:0], pay[1+ptr:]...)
		} else if len(patBuf) > 0 {
			patBuf = append(patBuf, pay...)
		}
		if len(patBuf) < 8 || patBuf[0] != 0x00 {
			continue
		}
		secLen := ((int(patBuf[1]) & 0x0F) << 8) | int(patBuf[2])
		if secLen < 9 || len(patBuf) < 3+secLen {
			continue
		}
		end := 3 + secLen - 4
		for i := 8; i+4 <= end; i += 4 {
			progNum := (int(patBuf[i]) << 8) | int(patBuf[i+1])
			pmtPID := ((int(patBuf[i+2]) & 0x1F) << 8) | int(patBuf[i+3])
			if progNum > 0 && pmtPID > 0 {
				pmtByProg[progNum] = pmtPID
			}
		}
		if len(pmtByProg) > 0 {
			break
		}
	}
	if len(pmtByProg) == 0 {
		return MediaProbe{}, false
	}

	// Build candidate PMT PIDs (prefer exact serviceID when provided)
	pmtPIDToProg := make(map[int]int, len(pmtByProg))
	if serviceID > 0 {
		if pmtPID, ok := pmtByProg[serviceID]; ok {
			pmtPIDToProg[pmtPID] = serviceID
		}
	}
	if len(pmtPIDToProg) == 0 {
		for prog, pmtPID := range pmtByProg {
			pmtPIDToProg[pmtPID] = prog
		}
	}

	type pmtStreams struct {
		progID     int
		vidPID     int
		vidType    byte
		audPID     int
		audType    byte
		subPID     int
		hasSub     bool
	}
	parsePMT := func(sec []byte, progFallback int) (pmtStreams, bool) {
		if len(sec) < 12 || sec[0] != 0x02 {
			return pmtStreams{}, false
		}
		secLen := ((int(sec[1]) & 0x0F) << 8) | int(sec[2])
		if secLen < 9 || len(sec) < 3+secLen {
			return pmtStreams{}, false
		}
		progNum := (int(sec[3]) << 8) | int(sec[4])
		if progNum == 0 {
			progNum = progFallback
		}
		progInfoLen := ((int(sec[10]) & 0x0F) << 8) | int(sec[11])
		pos := 12 + progInfoLen
		end := 3 + secLen - 4
		if pos > end {
			return pmtStreams{}, false
		}
		res := pmtStreams{progID: progNum}
		for pos+5 <= end {
			st := sec[pos]
			ePID := ((int(sec[pos+1]) & 0x1F) << 8) | int(sec[pos+2])
			esInfoLen := ((int(sec[pos+3]) & 0x0F) << 8) | int(sec[pos+4])
			dStart := pos + 5
			dEnd := dStart + esInfoLen
			if dEnd > end {
				break
			}
			desc := sec[dStart:dEnd]
			switch st {
			case 0x02, 0x1B, 0x24: // MPEG-2, H.264, HEVC
				if res.vidPID == 0 || (videoPID > 0 && ePID == videoPID) {
					res.vidPID = ePID
					res.vidType = st
				}
			case 0x0F, 0x11, 0x03, 0x04, 0x81: // AAC / MPEG audio / AC-3
				if res.audPID == 0 {
					res.audPID = ePID
					res.audType = st
				}
			case 0x06: // Private data (ARIB captions)
				if !res.hasSub && (isARIBSubtitlePMTDescriptors(desc) || (subtitlePID > 0 && ePID == subtitlePID)) {
					res.subPID = ePID
					res.hasSub = true
				}
			}
			pos = dEnd
		}
		return res, res.vidPID > 0
	}

	pmtBufs := make(map[int][]byte, len(pmtPIDToProg))
	var chosen pmtStreams
	haveChosen := false
	for off := syncOff; off+188 <= maxScan; off += 188 {
		pkt := tsBytes[off : off+188]
		if pkt[0] != 0x47 {
			continue
		}
		pid := ((int(pkt[1]) & 0x1F) << 8) | int(pkt[2])
		progFallback, isPMT := pmtPIDToProg[pid]
		if !isPMT {
			continue
		}
		pusi := (pkt[1] & 0x40) != 0
		pay, ok := extractTSPacketPayload(pkt)
		if !ok {
			continue
		}
		if pusi {
			if len(pay) < 1 {
				continue
			}
			ptr := int(pay[0])
			if 1+ptr >= len(pay) {
				continue
			}
			pmtBufs[pid] = append(pmtBufs[pid][:0], pay[1+ptr:]...)
		} else if len(pmtBufs[pid]) > 0 {
			pmtBufs[pid] = append(pmtBufs[pid], pay...)
		}
		ps, ok := parsePMT(pmtBufs[pid], progFallback)
		if !ok {
			continue
		}
		if serviceID > 0 && ps.progID == serviceID {
			if videoPID > 0 && ps.vidPID != videoPID {
				continue
			}
			chosen = ps
			haveChosen = true
			break
		}
		if videoPID > 0 && ps.vidPID == videoPID {
			chosen = ps
			haveChosen = true
			break
		}
		if !haveChosen {
			chosen = ps
			haveChosen = true
		}
	}
	if !haveChosen || chosen.vidType != 0x02 || chosen.vidPID <= 0 {
		return MediaProbe{}, false
	}

	// Scan first 1.5 MiB for MPEG-2 Sequence Header and initial video/audio PTS
	var vidSeqBuf []byte
	var srcW, srcH, dispW int
	var fps float64
	haveSeq := false
	var firstVidPTS, firstAudPTS int64
	haveFirstVidPTS, haveFirstAudPTS := false, false
	seqScanEnd := min(len(tsBytes), syncOff+1536*1024)
	ptsHeadEnd := min(len(tsBytes), syncOff+512*1024)
	for off := syncOff; off+188 <= seqScanEnd; off += 188 {
		pkt := tsBytes[off : off+188]
		if pkt[0] != 0x47 {
			continue
		}
		pid := ((int(pkt[1]) & 0x1F) << 8) | int(pkt[2])
		if pid != chosen.vidPID && pid != chosen.audPID {
			continue
		}
		pusi := (pkt[1] & 0x40) != 0
		pay, ok := extractTSPacketPayload(pkt)
		if !ok {
			continue
		}
		if pid == chosen.vidPID {
			if pusi && !haveFirstVidPTS && off < ptsHeadEnd {
				if pts, okPTS := parsePESTimestampPTS(pay); okPTS {
					firstVidPTS = pts
					haveFirstVidPTS = true
				}
			}
			if !haveSeq {
				if len(vidSeqBuf) > 128*1024 {
					vidSeqBuf = append(vidSeqBuf[:0], vidSeqBuf[len(vidSeqBuf)-16:]...)
				}
				vidSeqBuf = append(vidSeqBuf, pay...)
				if sw, sh, dw, fr, okSeq := parseMPEG2SeqHeader(vidSeqBuf); okSeq {
					srcW, srcH, dispW, fps, haveSeq = sw, sh, dw, fr, true
				}
			}
		} else if pid == chosen.audPID && pusi && !haveFirstAudPTS && off < ptsHeadEnd {
			if pts, okPTS := parsePESTimestampPTS(pay); okPTS {
				firstAudPTS = pts
				haveFirstAudPTS = true
			}
		}
		if haveSeq && haveFirstVidPTS && (chosen.audPID == 0 || haveFirstAudPTS) {
			break
		}
	}
	if !haveSeq || !haveFirstVidPTS {
		return MediaProbe{}, false
	}

	// Scan last 512 KiB for latest video PTS
	tailStart := syncOff
	if len(tsBytes)-syncOff > 512*1024 {
		skipPkts := ((len(tsBytes) - syncOff) - 512*1024) / 188
		tailStart = syncOff + skipPkts*188
	}
	var lastVidPTS int64
	haveLastVidPTS := false
	for off := tailStart; off+188 <= len(tsBytes); off += 188 {
		pkt := tsBytes[off : off+188]
		if pkt[0] != 0x47 {
			continue
		}
		pid := ((int(pkt[1]) & 0x1F) << 8) | int(pkt[2])
		if pid != chosen.vidPID || (pkt[1]&0x40) == 0 {
			continue
		}
		pay, ok := extractTSPacketPayload(pkt)
		if !ok {
			continue
		}
		if pts, okPTS := parsePESTimestampPTS(pay); okPTS {
			lastVidPTS = pts
			haveLastVidPTS = true
		}
	}
	if !haveLastVidPTS {
		return MediaProbe{}, false
	}
	dur := tsPTSDiffSeconds(firstVidPTS, lastVidPTS)
	if dur <= 0.1 || dur > 86400.0 {
		return MediaProbe{}, false
	}

	startSec := float64(firstVidPTS) / 90000.0
	audStartSec := startSec
	fmtStartSec := startSec
	if haveFirstAudPTS {
		audStartSec = float64(firstAudPTS) / 90000.0
		if audStartSec < fmtStartSec && fmtStartSec-audStartSec < 30.0 {
			fmtStartSec = audStartSec
		}
	}
	aCodec := ""
	if chosen.audPID > 0 {
		switch chosen.audType {
		case 0x0F, 0x11:
			aCodec = "aac"
		case 0x03, 0x04:
			aCodec = "mp2"
		case 0x81:
			aCodec = "ac3"
		}
	}
	subPID := chosen.subPID
	hasSub := chosen.hasSub
	if subtitlePID > 0 && (!hasSub || subPID == 0) {
		subPID = subtitlePID
		hasSub = true
	}

	return MediaProbe{
		Path:            path,
		FormatName:      "mpegts",
		Codec:           "mpeg2video",
		SrcWidth:        srcW,
		SrcHeight:       srcH,
		DisplayWidth:    dispW,
		DisplayHeight:   srcH,
		FPS:             math.Round(fps*1000) / 1000,
		Duration:        math.Round(dur*1000) / 1000,
		FormatStartTime: fmtStartSec,
		StartTime:       startSec,
		AudioStartTime:  audStartSec,
		HasAudio:        chosen.audPID > 0,
		AudioCodec:      aCodec,
		IsInterlaced:    true,
		FieldOrder:      "tt",
		VideoPID:        chosen.vidPID,
		AudioPID:        chosen.audPID,
		SubtitlePID:     subPID,
		HasSubtitles:    hasSub,
		ProgramID:       chosen.progID,
	}, true
}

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
		ffprobeExe(),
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
	case "bwdif60", "estdif60":
		return "bwdif=mode=send_field:parity=auto:deint=all"
	case "bwdif30", "estdif", "ivtc24":
		return "bwdif=mode=send_frame:parity=auto:deint=all"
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

// FrameFetchOpts carries optional directional and stepping hints for preview frame decoding.
type FrameFetchOpts struct {
	Dir     int     // -1 backward, 0 neutral, +1 forward
	Mode    string  // "", "step", "jump", "scrub"
	StepSec float64 // optional jump step in seconds (e.g., +1.0, -1.0, +10.0)
}

type frameStreamJob struct {
	path     string
	vpid     int
	deint    string
	startIdx int
	endIdx   int

	mu      sync.Mutex
	notify  chan struct{} // closed and swapped on every decoded frame; stays closed when done
	done    bool
	err     error
	lastIdx int
	waiters int
	cancel  context.CancelFunc
	bg      bool
}

type FrameCache struct {
	mu      sync.Mutex
	maxSize int
	items   map[frameKey]*list.Element
	order   *list.List // front = oldest (LRU), back = newest (MRU)

	bgCtx       context.Context
	bgCancel    context.CancelFunc
	jobsMu      sync.Mutex
	activeJobs  []*frameStreamJob
	prefetchSem chan struct{}
}

func NewFrameCache(maxSize int) *FrameCache {
	if maxSize <= 0 {
		maxSize = 600
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &FrameCache{
		maxSize:     maxSize,
		items:       make(map[frameKey]*list.Element, maxSize),
		order:       list.New(),
		bgCtx:       bgCtx,
		bgCancel:    bgCancel,
		prefetchSem: make(chan struct{}, 2),
	}
}

func (fc *FrameCache) Close() {
	if fc == nil {
		return
	}
	if fc.bgCancel != nil {
		fc.bgCancel()
	}
	fc.cancelMatchingJobs(func(*frameStreamJob) bool { return true })
}

func (fc *FrameCache) cancelMatchingJobs(match func(*frameStreamJob) bool) {
	fc.jobsMu.Lock()
	var toCancel []context.CancelFunc
	for _, j := range fc.activeJobs {
		if match(j) && j.cancel != nil {
			toCancel = append(toCancel, j.cancel)
		}
	}
	fc.jobsMu.Unlock()
	for _, cancel := range toCancel {
		cancel()
	}
}

func (fc *FrameCache) Clear() {
	fc.cancelMatchingJobs(func(*frameStreamJob) bool { return true })
	fc.mu.Lock()
	defer fc.mu.Unlock()
	fc.items = make(map[frameKey]*list.Element, fc.maxSize)
	fc.order.Init()
}

func (fc *FrameCache) ClearPath(path string) {
	fc.cancelMatchingJobs(func(j *frameStreamJob) bool { return j.path == path })
	fc.mu.Lock()
	defer fc.mu.Unlock()
	for el := fc.order.Front(); el != nil; {
		next := el.Next()
		it := el.Value.(cachedFrame)
		if it.key.path == path {
			delete(fc.items, it.key)
			fc.order.Remove(el)
		}
		el = next
	}
}

func (fc *FrameCache) Has(k frameKey) bool {
	fc.mu.Lock()
	_, ok := fc.items[k]
	fc.mu.Unlock()
	return ok
}

func (fc *FrameCache) Get(k frameKey) ([]byte, float64, bool) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	el, ok := fc.items[k]
	if !ok {
		return nil, 0, false
	}
	fc.order.MoveToBack(el)
	item := el.Value.(cachedFrame)
	return item.jpg, item.actT, true
}

func (fc *FrameCache) getNearestInRange(base frameKey, targetIdx, maxDist int) ([]byte, float64, bool) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	k := base
	k.idx = targetIdx
	if el, ok := fc.items[k]; ok {
		fc.order.MoveToBack(el)
		item := el.Value.(cachedFrame)
		return item.jpg, item.actT, true
	}
	for d := 1; d <= maxDist; d++ {
		if targetIdx-d >= 0 {
			k.idx = targetIdx - d
			if el, ok := fc.items[k]; ok {
				fc.order.MoveToBack(el)
				item := el.Value.(cachedFrame)
				return item.jpg, item.actT, true
			}
		}
		k.idx = targetIdx + d
		if el, ok := fc.items[k]; ok {
			fc.order.MoveToBack(el)
			item := el.Value.(cachedFrame)
			return item.jpg, item.actT, true
		}
	}
	return nil, 0, false
}

func (fc *FrameCache) putLocked(it cachedFrame) {
	if el, ok := fc.items[it.key]; ok {
		el.Value = it
		fc.order.MoveToBack(el)
		return
	}
	for fc.order.Len() >= fc.maxSize {
		front := fc.order.Front()
		if front == nil {
			break
		}
		evict := front.Value.(cachedFrame)
		delete(fc.items, evict.key)
		fc.order.Remove(front)
	}
	fc.items[it.key] = fc.order.PushBack(it)
}

func (fc *FrameCache) Put(it cachedFrame) {
	fc.mu.Lock()
	fc.putLocked(it)
	fc.mu.Unlock()
}

func (fc *FrameCache) PutBatch(batch []cachedFrame) {
	if len(batch) == 0 {
		return
	}
	fc.mu.Lock()
	defer fc.mu.Unlock()
	for _, it := range batch {
		fc.putLocked(it)
	}
}

func extractCompleteMJPEGs(buf []byte) ([][]byte, []byte) {
	var frames [][]byte
	n := len(buf)
	i := 0
	for i+2 < n {
		pos := bytes.Index(buf[i:], []byte{0xFF, 0xD8, 0xFF})
		if pos < 0 {
			if n-i > 2 {
				return frames, buf[n-2:]
			}
			return frames, buf[i:]
		}
		start := i + pos
		endRel := bytes.Index(buf[start+2:], []byte{0xFF, 0xD9})
		if endRel < 0 {
			return frames, buf[start:]
		}
		end := start + 2 + endRel + 2
		cp := make([]byte, end-start)
		copy(cp, buf[start:end])
		frames = append(frames, cp)
		i = end
	}
	return frames, buf[i:]
}

func splitMJPEG(raw []byte) [][]byte {
	frames, _ := extractCompleteMJPEGs(raw)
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

func runFFmpegPipeContext(ctx context.Context, args ...string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	fullArgs := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, args...)
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, ffmpegExe(), fullArgs...)
	hideCmdWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, context.Canceled
		}
		if errors.Is(cmdCtx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("ffmpeg timed out after %v", defaultCmdTimeout)
		}
		return nil, fmt.Errorf("ffmpeg failed (%w): %s", err, summarizeFFmpegStderr(stderr.String(), 400))
	}
	return stdout.Bytes(), nil
}

func runFFmpegPipe(args ...string) ([]byte, error) {
	return runFFmpegPipeContext(context.Background(), args...)
}

func (fc *FrameCache) removeActiveJob(job *frameStreamJob) {
	fc.jobsMu.Lock()
	for i, j := range fc.activeJobs {
		if j == job {
			fc.activeJobs = append(fc.activeJobs[:i], fc.activeJobs[i+1:]...)
			break
		}
	}
	fc.jobsMu.Unlock()
}

func (fc *FrameCache) findCoveringJob(path string, vpid int, deint string, targetIdx int) *frameStreamJob {
	fc.jobsMu.Lock()
	defer fc.jobsMu.Unlock()
	for _, j := range fc.activeJobs {
		if j.path == path && j.vpid == vpid && j.deint == deint && j.startIdx <= targetIdx && targetIdx < j.endIdx {
			return j
		}
	}
	return nil
}

func (fc *FrameCache) hasOverlappingJob(path string, vpid int, deint string, startIdx, endIdx int) bool {
	fc.jobsMu.Lock()
	defer fc.jobsMu.Unlock()
	for _, j := range fc.activeJobs {
		if j.path == path && j.vpid == vpid && j.deint == deint && j.startIdx <= startIdx && endIdx <= j.endIdx {
			return true
		}
	}
	return false
}

func (fc *FrameCache) cancelDistantIdleJobs(path string, vpid int, deint string, targetIdx int, maxDistFrames int) {
	fc.jobsMu.Lock()
	var toCancel []context.CancelFunc
	for _, j := range fc.activeJobs {
		if j.path != path || j.vpid != vpid || j.deint != deint {
			continue
		}
		j.mu.Lock()
		idle := j.waiters == 0
		j.mu.Unlock()
		if idle && (targetIdx < j.startIdx-maxDistFrames || targetIdx > j.endIdx+maxDistFrames) && j.cancel != nil {
			toCancel = append(toCancel, j.cancel)
		}
	}
	fc.jobsMu.Unlock()
	for _, cancel := range toCancel {
		cancel()
	}
}

func (fc *FrameCache) startStreamingWindowJob(p MediaProbe, deint string, startIdx int, winDur, effFPS float64, bg bool) *frameStreamJob {
	if fc.bgCtx == nil || fc.bgCtx.Err() != nil {
		return nil
	}
	if startIdx < 0 {
		startIdx = 0
	}
	dur := math.Max(0.05, p.Duration)
	seekRel := float64(startIdx) / effFPS
	if seekRel >= dur-0.01 {
		return nil
	}
	if winDur < 0.2 {
		winDur = 0.2
	}
	endIdx := startIdx + max(1, int(math.Ceil(winDur*effFPS)))
	lastValidIdx := max(0, int(math.Round((dur-0.01)*effFPS)))
	preSS := math.Max(0, seekRel-0.9)
	relSS := math.Max(0, seekRel-preSS)
	vSpec := ffmpegStreamSpec(p, "video")
	deintFlt := BuildPreviewDeintFilter(deint)
	vf := mjpegScaleFilter(deintFlt, p.DisplayWidth, p.DisplayHeight, "fast_bilinear")

	jobCtx, cancel := context.WithTimeout(fc.bgCtx, 10*time.Second)
	args := []string{
		"-y", "-hide_banner", "-loglevel", "error",
		"-analyzeduration", "2000000",
		"-probesize", "3000000",
		"-ss", fmt.Sprintf("%.3f", preSS),
		"-i", p.Path,
		"-ss", fmt.Sprintf("%.3f", relSS),
		"-t", fmt.Sprintf("%.3f", winDur),
		"-map", vSpec,
		"-vf", vf,
		"-an", "-sn",
		"-strict", "unofficial",
		"-f", "image2pipe", "-vcodec", "mjpeg", "-q:v", "5", "pipe:1",
	}

	initWaiters := 0
	if !bg {
		initWaiters = 1
	}
	job := &frameStreamJob{
		path:     p.Path,
		vpid:     p.VideoPID,
		deint:    deint,
		startIdx: startIdx,
		endIdx:   endIdx,
		notify:   make(chan struct{}),
		lastIdx:  -1,
		waiters:  initWaiters,
		cancel:   cancel,
		bg:       bg,
	}

	fc.jobsMu.Lock()
	if fc.bgCtx.Err() != nil {
		fc.jobsMu.Unlock()
		cancel()
		return nil
	}
	fc.activeJobs = append(fc.activeJobs, job)
	fc.jobsMu.Unlock()

	go func() {
		defer func() {
			cancel()
			fc.removeActiveJob(job)
			if bg {
				<-fc.prefetchSem
			}
		}()

		cmd := exec.CommandContext(jobCtx, ffmpegExe(), args...)
		hideCmdWindow(cmd)
		stdout, err := cmd.StdoutPipe()
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			job.mu.Lock()
			job.done = true
			job.err = err
			close(job.notify)
			job.mu.Unlock()
			return
		}

		readBuf := make([]byte, 64*1024)
		var rem []byte
		frameCount := 0
		for {
			n, rErr := stdout.Read(readBuf)
			if n > 0 {
				combined := append(rem, readBuf[:n]...)
				frames, tail := extractCompleteMJPEGs(combined)
				if len(tail) > 0 {
					rem = make([]byte, len(tail))
					copy(rem, tail)
				} else {
					rem = rem[:0]
				}
				if len(frames) > 0 {
					highestIdx := -1
					for _, jb := range frames {
						rt := seekRel + float64(frameCount)/effFPS
						fidx := startIdx + frameCount
						if rt >= dur {
							rt = dur - 0.01
							fidx = lastValidIdx
						}
						fc.Put(cachedFrame{
							key:  frameKey{path: p.Path, vpid: p.VideoPID, deint: deint, idx: fidx},
							jpg:  jb,
							actT: rt,
						})
						if fidx > highestIdx {
							highestIdx = fidx
						}
						frameCount++
					}
					job.mu.Lock()
					if highestIdx > job.lastIdx {
						job.lastIdx = highestIdx
					}
					old := job.notify
					job.notify = make(chan struct{})
					close(old)
					job.mu.Unlock()
				}
			}
			if rErr != nil {
				break
			}
		}

		waitErr := cmd.Wait()
		var jobErr error
		if waitErr != nil && frameCount == 0 {
			jobErr = fmt.Errorf("ffmpeg failed (%w): %s", waitErr, summarizeFFmpegStderr(stderr.String(), 400))
		} else if frameCount == 0 && jobCtx.Err() != nil {
			jobErr = jobCtx.Err()
		}

		job.mu.Lock()
		job.done = true
		job.err = jobErr
		close(job.notify)
		job.mu.Unlock()
	}()

	return job
}

func (fc *FrameCache) waitForJobFrame(ctx context.Context, job *frameStreamJob, key frameKey, targetIdx int, abortOnCancel, alreadyCounted bool) ([]byte, float64, bool, error) {
	if job == nil {
		return nil, 0, false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !alreadyCounted {
		job.mu.Lock()
		job.waiters++
		job.mu.Unlock()
	}
	defer func() {
		job.mu.Lock()
		if job.waiters > 0 {
			job.waiters--
		}
		remaining := job.waiters
		job.mu.Unlock()
		if abortOnCancel && remaining == 0 && ctx.Err() != nil && !job.bg && job.cancel != nil {
			job.cancel()
		}
	}()

	for {
		if jb, actT, ok := fc.Get(key); ok {
			return jb, actT, true, nil
		}
		job.mu.Lock()
		lastIdx := job.lastIdx
		done := job.done
		jobErr := job.err
		ch := job.notify
		job.mu.Unlock()

		if lastIdx >= targetIdx {
			if jb, actT, ok := fc.getNearestInRange(key, targetIdx, 2); ok {
				return jb, actT, true, nil
			}
		}
		if done {
			if jb, actT, ok := fc.getNearestInRange(key, targetIdx, 3); ok {
				return jb, actT, true, nil
			}
			return nil, 0, false, jobErr
		}
		select {
		case <-ctx.Done():
			return nil, 0, false, ctx.Err()
		case <-ch:
		}
	}
}

func (fc *FrameCache) schedulePrefetchWindow(p MediaProbe, deint string, startIdx int, winDur, effFPS float64) {
	if fc.bgCtx == nil || fc.bgCtx.Err() != nil {
		return
	}
	if startIdx < 0 {
		startIdx = 0
	}
	dur := math.Max(0.05, p.Duration)
	if float64(startIdx)/effFPS >= dur-0.02 {
		return
	}
	endIdx := startIdx + max(1, int(math.Ceil(winDur*effFPS)))
	lastValidIdx := max(0, int(math.Round((dur-0.01)*effFPS)))
	chkEnd := min(endIdx-1, lastValidIdx)
	if chkEnd < startIdx {
		chkEnd = startIdx
	}
	chkMid := (startIdx + chkEnd) / 2
	base := frameKey{path: p.Path, vpid: p.VideoPID, deint: deint}
	kStart, kMid, kEnd := base, base, base
	kStart.idx, kMid.idx, kEnd.idx = startIdx, chkMid, chkEnd
	if fc.Has(kStart) && fc.Has(kMid) && fc.Has(kEnd) {
		return
	}
	if fc.hasOverlappingJob(p.Path, p.VideoPID, deint, startIdx, min(endIdx, lastValidIdx+1)) {
		return
	}
	select {
	case fc.prefetchSem <- struct{}{}:
		if job := fc.startStreamingWindowJob(p, deint, startIdx, winDur, effFPS, true); job == nil {
			<-fc.prefetchSem
		}
	default:
	}
}

func (fc *FrameCache) triggerReadAhead(p MediaProbe, t float64, deint string, effFPS float64, targetIdx int, winDur float64, leadFrames int, opts FrameFetchOpts) {
	dur := math.Max(0.05, p.Duration)
	winFrames := max(1, int(math.Ceil(winDur*effFPS)))
	overlap := max(2, int(math.Round(0.15*effFPS)))
	base := frameKey{path: p.Path, vpid: p.VideoPID, deint: deint}

	if opts.Mode == "jump" && math.Abs(opts.StepSec) >= 0.45 && math.Abs(opts.StepSec) <= 2.5 {
		nextT := t + opts.StepSec
		if nextT >= 0 && nextT < dur-0.02 {
			nextIdx := max(0, int(math.Round(nextT*effFPS)))
			kNext := base
			kNext.idx = nextIdx
			if !fc.Has(kNext) {
				if opts.StepSec > 0 {
					fc.schedulePrefetchWindow(p, deint, max(0, nextIdx-overlap), winDur, effFPS)
				} else {
					lead := max(4, int(math.Round(0.25*effFPS)))
					fc.schedulePrefetchWindow(p, deint, max(0, nextIdx-(winFrames-lead)), winDur, effFPS)
				}
			}
		}
		return
	}
	if opts.Mode == "scrub" {
		return
	}
	if opts.Dir > 0 {
		aheadIdx := targetIdx + leadFrames
		if float64(aheadIdx)/effFPS < dur-0.02 {
			kAhead := base
			kAhead.idx = aheadIdx
			if !fc.Has(kAhead) {
				fc.schedulePrefetchWindow(p, deint, max(0, aheadIdx-overlap), winDur, effFPS)
			}
		}
		return
	}
	if opts.Dir < 0 {
		if targetIdx > 0 {
			behindIdx := max(0, targetIdx-leadFrames)
			kBehind := base
			kBehind.idx = behindIdx
			if !fc.Has(kBehind) {
				fc.schedulePrefetchWindow(p, deint, max(0, behindIdx-winFrames+overlap), winDur, effFPS)
			}
		}
		return
	}
	if t > dur-1.5 && targetIdx > 0 {
		behindIdx := max(0, targetIdx-leadFrames)
		kBehind := base
		kBehind.idx = behindIdx
		if !fc.Has(kBehind) {
			fc.schedulePrefetchWindow(p, deint, max(0, behindIdx-winFrames+overlap), winDur, effFPS)
		}
		return
	}
	aheadIdx := targetIdx + leadFrames
	if float64(aheadIdx)/effFPS < dur-0.02 {
		kAhead := base
		kAhead.idx = aheadIdx
		if !fc.Has(kAhead) {
			fc.schedulePrefetchWindow(p, deint, max(0, aheadIdx-overlap), winDur, effFPS)
		}
	}
}

func (fc *FrameCache) fetchSingleFrameFast(ctx context.Context, p MediaProbe, t float64, deint string, preLookback float64, analyzeDur, probeSize string) ([]byte, error) {
	preSS := math.Max(0, t-preLookback)
	relSS := math.Max(0, t-preSS)
	vSpec := ffmpegStreamSpec(p, "video")
	deintFlt := BuildPreviewDeintFilter(deint)
	vf := mjpegScaleFilter(deintFlt, p.DisplayWidth, p.DisplayHeight, "fast_bilinear")
	raw, err := runFFmpegPipeContext(ctx,
		"-analyzeduration", analyzeDur,
		"-probesize", probeSize,
		"-ss", fmt.Sprintf("%.3f", preSS),
		"-i", p.Path,
		"-ss", fmt.Sprintf("%.3f", relSS),
		"-map", vSpec,
		"-vf", vf,
		"-frames:v", "1",
		"-an", "-sn",
		"-strict", "unofficial",
		"-f", "image2pipe", "-vcodec", "mjpeg", "-q:v", "5", "pipe:1",
	)
	if err != nil {
		return nil, err
	}
	jpegs := splitMJPEG(raw)
	if len(jpegs) == 0 {
		return nil, errors.New("single-frame decode returned no jpeg")
	}
	return jpegs[0], nil
}

func (fc *FrameCache) PrefetchAround(p MediaProbe, t float64, deint string, opts FrameFetchOpts) {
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
	if effFPS <= 0 {
		effFPS = 29.97
	}
	targetIdx := max(0, int(math.Round(t*effFPS)))
	winDur := 2.0
	if effFPS > 35 {
		winDur = 1.4
	}
	winFrames := max(1, int(math.Ceil(winDur*effFPS)))
	overlap := max(2, int(math.Round(0.2*effFPS)))

	if opts.Dir < 0 || t > dur-1.5 {
		fc.schedulePrefetchWindow(p, deint, max(0, targetIdx-winFrames+overlap), winDur, effFPS)
		return
	}
	fc.schedulePrefetchWindow(p, deint, max(0, targetIdx-overlap), winDur, effFPS)
	if opts.Dir == 0 && t > 0.5 {
		bwdStart := max(0, targetIdx-winFrames+overlap)
		if bwdStart < targetIdx {
			fc.schedulePrefetchWindow(p, deint, bwdStart, math.Min(1.6, winDur), effFPS)
		}
	}
}

func (fc *FrameCache) GetFrameJPEG(p MediaProbe, t float64, deint string) ([]byte, float64, error) {
	return fc.GetFrameJPEGWithOptions(context.Background(), p, t, deint, FrameFetchOpts{})
}

func (fc *FrameCache) GetFrameJPEGWithOptions(ctx context.Context, p MediaProbe, t float64, deint string, opts FrameFetchOpts) ([]byte, float64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, t, err
	}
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
	if effFPS <= 0 {
		effFPS = 29.97
	}
	targetIdx := max(0, int(math.Round(t*effFPS)))
	key := frameKey{path: p.Path, vpid: p.VideoPID, deint: deint, idx: targetIdx}
	winDur := 2.0
	if effFPS > 35 {
		winDur = 1.4
	}
	winFrames := max(1, int(math.Ceil(winDur*effFPS)))
	leadFrames := max(8, int(math.Round(0.85*effFPS)))
	overlap := max(2, int(math.Round(0.15*effFPS)))

	// Step A: Tier-2 RAM cache hit
	if jb, actT, ok := fc.Get(key); ok {
		fc.triggerReadAhead(p, t, deint, effFPS, targetIdx, winDur, leadFrames, opts)
		return jb, actT, nil
	}

	// Step B: join existing in-flight streaming job covering targetIdx
	if job := fc.findCoveringJob(p.Path, p.VideoPID, deint, targetIdx); job != nil {
		if jb, actT, ok, _ := fc.waitForJobFrame(ctx, job, key, targetIdx, false, false); ok {
			fc.triggerReadAhead(p, t, deint, effFPS, targetIdx, winDur, leadFrames, opts)
			return jb, actT, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, t, err
		}
		if jb, actT, ok := fc.Get(key); ok {
			fc.triggerReadAhead(p, t, deint, effFPS, targetIdx, winDur, leadFrames, opts)
			return jb, actT, nil
		}
	}

	// Step C: cache miss strategy
	fc.cancelDistantIdleJobs(p.Path, p.VideoPID, deint, targetIdx, int(3.0*effFPS))
	var lastErr error

	if opts.Mode == "scrub" || (opts.Mode == "jump" && math.Abs(opts.StepSec) > 2.5) {
		jb, err := fc.fetchSingleFrameFast(ctx, p, t, deint, 0.9, "2000000", "3000000")
		if err == nil {
			fc.Put(cachedFrame{key: key, jpg: jb, actT: t})
			return jb, t, nil
		}
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return nil, t, ctx.Err()
		}
		lastErr = err
	} else if opts.Mode == "jump" && opts.Dir < 0 {
		jb, err := fc.fetchSingleFrameFast(ctx, p, t, deint, 0.9, "2000000", "3000000")
		if err == nil {
			fc.Put(cachedFrame{key: key, jpg: jb, actT: t})
			bwdWin := 2.15
			if effFPS > 35 {
				bwdWin = 1.5
			}
			bwdFrames := max(1, int(math.Ceil(bwdWin*effFPS)))
			fc.schedulePrefetchWindow(p, deint, max(0, targetIdx-bwdFrames+overlap), bwdWin, effFPS)
			return jb, t, nil
		}
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return nil, t, ctx.Err()
		}
		lastErr = err
	} else if (opts.Mode == "step" && opts.Dir < 0) || (opts.Dir == 0 && t > dur-1.5) {
		shortBefore := int(math.Round(0.45 * effFPS))
		startIdx := max(0, targetIdx-shortBefore)
		if job := fc.startStreamingWindowJob(p, deint, startIdx, 0.55, effFPS, false); job != nil {
			if startIdx > 0 {
				prevStart := max(0, startIdx-winFrames+overlap)
				if prevStart < startIdx {
					fc.schedulePrefetchWindow(p, deint, prevStart, winDur, effFPS)
				}
			}
			jb, actT, ok, jErr := fc.waitForJobFrame(ctx, job, key, targetIdx, true, true)
			if ok {
				return jb, actT, nil
			}
			if ctx.Err() != nil {
				return nil, t, ctx.Err()
			}
			if jErr != nil {
				lastErr = jErr
			}
		}
	} else {
		beforeFrames := int(math.Round(0.15 * effFPS))
		startIdx := max(0, targetIdx-beforeFrames)
		if job := fc.startStreamingWindowJob(p, deint, startIdx, winDur, effFPS, false); job != nil {
			if opts.Dir == 0 && t > 0.5 && startIdx > 0 {
				prevStart := max(0, startIdx-winFrames+overlap)
				if prevStart < startIdx {
					fc.schedulePrefetchWindow(p, deint, prevStart, math.Min(1.8, winDur), effFPS)
				}
			}
			jb, actT, ok, jErr := fc.waitForJobFrame(ctx, job, key, targetIdx, true, true)
			if ok {
				return jb, actT, nil
			}
			if ctx.Err() != nil {
				return nil, t, ctx.Err()
			}
			if jErr != nil {
				lastErr = jErr
			}
		}
	}

	// Step D: near-EOF / multi-program TS fallbacks
	if err := ctx.Err(); err != nil {
		return nil, t, err
	}
	vSpec := ffmpegStreamSpec(p, "video")
	deintFlt := BuildPreviewDeintFilter(deint)
	vf := mjpegScaleFilter(deintFlt, p.DisplayWidth, p.DisplayHeight, "fast_bilinear")

	jb2, err2 := fc.fetchSingleFrameFast(ctx, p, t, deint, 1.8, "8000000", "10000000")
	if err2 == nil {
		fc.Put(cachedFrame{key: key, jpg: jb2, actT: t})
		return jb2, t, nil
	}
	if errors.Is(err2, context.Canceled) || ctx.Err() != nil {
		return nil, t, ctx.Err()
	}
	lastErr = err2

	// Third near-EOF fallback without output -ss (handles multi-program TS where container duration exceeds primary video)
	for _, preSS3 := range []float64{math.Max(0, t-4.5), 0} {
		if err := ctx.Err(); err != nil {
			return nil, t, err
		}
		raw3, err3 := runFFmpegPipeContext(ctx,
			"-analyzeduration", "8000000",
			"-probesize", "10000000",
			"-ss", fmt.Sprintf("%.3f", preSS3),
			"-i", p.Path,
			"-t", "4.600",
			"-map", vSpec,
			"-vf", vf,
			"-an", "-sn",
			"-strict", "unofficial",
			"-f", "image2pipe", "-vcodec", "mjpeg", "-q:v", "5", "pipe:1",
		)
		if err3 == nil {
			if jpegs := splitMJPEG(raw3); len(jpegs) > 0 {
				lastJB := jpegs[len(jpegs)-1]
				fc.Put(cachedFrame{key: key, jpg: lastJB, actT: t})
				return lastJB, t, nil
			}
		} else {
			if errors.Is(err3, context.Canceled) || ctx.Err() != nil {
				return nil, t, ctx.Err()
			}
			lastErr = err3
		}
		if preSS3 == 0 {
			break
		}
	}
	if lastErr != nil {
		return nil, t, lastErr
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
	data, err := encodePNGFast(toNRGBA(img))
	if err != nil {
		return nil, actT, err
	}
	return data, actT, nil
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

func computeWaveformPeaksFromPCM(pcmBytes []byte, numBins int) []float64 {
	if numBins <= 0 {
		return []float64{}
	}
	nSamples := len(pcmBytes) / 2
	peaks := make([]float64, 0, numBins)
	if nSamples >= numBins {
		binSize := nSamples / numBins
		rawPeaks := make([]float64, numBins)
		maxP := 0.0
		p95Idx := int(float64(binSize-1) * 0.95)
		needFromTop := binSize - p95Idx
		var hist [1025]int
		for b := 0; b < numBins; b++ {
			clear(hist[:])
			base := b * binSize * 2
			seg := pcmBytes[base : base+binSize*2]
			_ = seg[len(seg)-1]
			for j := 0; j < binSize; j++ {
				s := int(int16(binary.LittleEndian.Uint16(seg[j*2 : j*2+2])))
				if s < 0 {
					s = -s
				}
				hist[s>>5]++
			}
			rem := needFromTop
			bucket := 0
			for k := 1024; k >= 0; k-- {
				rem -= hist[k]
				if rem <= 0 {
					bucket = k
					break
				}
			}
			var pv float64
			if bucket == 0 {
				pv = 0.0
			} else if bucket == 1024 {
				pv = 1.0
			} else {
				pv = float64(bucket*32+16) / 32768.0
			}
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
		return peaks
	}
	if nSamples > 0 {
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
	return peaks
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
		ffmpegExe(), "-y", "-hide_banner", "-loglevel", "error",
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
			peaks := computeWaveformPeaksFromPCM(stdout.Bytes(), numBins)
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

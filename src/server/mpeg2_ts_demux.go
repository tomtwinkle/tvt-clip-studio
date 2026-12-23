package main

import "sync"

type mpeg2PTSMark struct {
	esOff  int
	ptsSec float64
}

type mpeg2ExtractedStream struct {
	es       []byte
	ptsMarks []mpeg2PTSMark
}

var mpeg2ESPool sync.Pool

func getMPEG2ESBuf(hint int) *[]byte {
	if p := mpeg2ESPool.Get(); p != nil {
		bp := p.(*[]byte)
		*bp = (*bp)[:0]
		return bp
	}
	if hint < 512*1024 {
		hint = 512 * 1024
	}
	b := make([]byte, 0, hint)
	return &b
}

func putMPEG2ESBuf(bp *[]byte) {
	if bp != nil && cap(*bp) <= 6*1024*1024 {
		mpeg2ESPool.Put(bp)
	}
}

// extractMPEG2GOPForTarget demuxes videoPID from an in-memory MPEG-TS buffer without
// touching disk or spawning ffmpeg.exe, returning a minimal contiguous elementary stream
// starting at a sequence header covering targetSec (and the prior GOP when near a boundary
// so open-GOP leading B-frames and bwdif's prev frame have valid references).
func extractMPEG2GOPForTarget(tsBytes []byte, videoPID int, firstVidPTS int64, targetSec float64) (mpeg2ExtractedStream, func(), bool) {
	if videoPID <= 0 || len(tsBytes) < 188*3 {
		return mpeg2ExtractedStream{}, nil, false
	}
	syncOff := findTSSyncOffset(tsBytes)
	if syncOff < 0 {
		return mpeg2ExtractedStream{}, nil, false
	}

	// Estimate approximate byte offset for targetSec, starting scan comfortably earlier
	// (3 GOPs back ~ 2s) to keep RAM scanning super fast even on large buffers.
	approxStart := syncOff
	if len(tsBytes)-syncOff > 4*1024*1024 {
		// Still scan a generous trailing window when targetSec is near end of clip.
		skipPkts := ((len(tsBytes) - syncOff) - 4*1024*1024) / 188
		approxStart = syncOff + skipPkts*188
	}

	demux := func(startOff int) (mpeg2ExtractedStream, func(), bool, bool) {
		esPtr := getMPEG2ESBuf(min(len(tsBytes)-startOff, 3*1024*1024))
		es := *esPtr
		var ptsMarks []mpeg2PTSMark
		var errOffs []int
		pesSkip := 0
		pendingPTS := -1.0
		hasPendingPTS := false
		lastCC := -1
		inPES := false

		for off := startOff; off+188 <= len(tsBytes); off += 188 {
			pkt := tsBytes[off : off+188]
			if pkt[0] != 0x47 {
				continue
			}
			pid := ((int(pkt[1]) & 0x1F) << 8) | int(pkt[2])
			if pid != videoPID {
				continue
			}
			if (pkt[1] & 0x80) != 0 { // transport_error_indicator
				errOffs = append(errOffs, len(es))
				continue
			}
			cc := int(pkt[3] & 0x0F)
			afc := (pkt[3] >> 4) & 3
			hasPayload := afc == 1 || afc == 3
			if lastCC >= 0 && hasPayload {
				want := (lastCC + 1) & 0x0F
				if cc != want {
					errOffs = append(errOffs, len(es))
				}
			}
			if hasPayload {
				lastCC = cc
			}
			if !hasPayload {
				continue
			}
			pusi := (pkt[1] & 0x40) != 0
			pay, ok := extractTSPacketPayload(pkt)
			if !ok || len(pay) == 0 {
				continue
			}
			if pusi {
				if len(pay) < 9 || pay[0] != 0x00 || pay[1] != 0x00 || pay[2] != 0x01 {
					inPES = false
					continue
				}
				streamID := pay[3]
				if streamID < 0xE0 || streamID > 0xEF {
					inPES = false
					continue
				}
				hdrLen := int(pay[8])
				if pts, okPTS := parsePESTimestampPTS(pay); okPTS {
					pendingPTS = tsPTSDiffSeconds(firstVidPTS, pts)
					hasPendingPTS = true
				}
				inPES = true
				if 9+hdrLen <= len(pay) {
					body := pay[9+hdrLen:]
					if hasPendingPTS && len(body) > 0 {
						ptsMarks = append(ptsMarks, mpeg2PTSMark{esOff: len(es), ptsSec: pendingPTS})
						hasPendingPTS = false
					}
					es = append(es, body...)
					pesSkip = 0
				} else {
					pesSkip = 9 + hdrLen - len(pay)
				}
				continue
			}
			if !inPES {
				continue
			}
			if pesSkip > 0 {
				if len(pay) <= pesSkip {
					pesSkip -= len(pay)
					continue
				}
				pay = pay[pesSkip:]
				pesSkip = 0
			}
			if hasPendingPTS && len(pay) > 0 {
				ptsMarks = append(ptsMarks, mpeg2PTSMark{esOff: len(es), ptsSec: pendingPTS})
				hasPendingPTS = false
			}
			es = append(es, pay...)
		}
		*esPtr = es

		// Find all sequence headers (00 00 01 B3) and pick the minimal slice covering targetSec.
		type seqPos struct {
			off    int
			ptsSec float64
			hasPTS bool
		}
		var seqs []seqPos
		markIdx := 0
		for pos := 0; pos+4 <= len(es); {
			rel := indexStartCode(es[pos:], 0xB3)
			if rel < 0 {
				break
			}
			abs := pos + rel
			for markIdx < len(ptsMarks) && ptsMarks[markIdx].esOff < abs {
				markIdx++
			}
			sp := seqPos{off: abs}
			if markIdx < len(ptsMarks) {
				sp.ptsSec = ptsMarks[markIdx].ptsSec
				sp.hasPTS = true
			}
			seqs = append(seqs, sp)
			pos = abs + 4
		}
		if len(seqs) == 0 {
			hadErr := len(errOffs) > 0
			putMPEG2ESBuf(esPtr)
			return mpeg2ExtractedStream{}, nil, false, hadErr
		}
		// Find latest seq header with ptsSec <= targetSec - 0.12 (ensuring prev frame exists for bwdif).
		chosenIdx := -1
		for i, sp := range seqs {
			if sp.hasPTS && sp.ptsSec <= targetSec-0.12 {
				chosenIdx = i
			}
		}
		if chosenIdx < 0 {
			if seqs[0].hasPTS && seqs[0].ptsSec <= targetSec {
				chosenIdx = 0
			} else {
				hadErr := len(errOffs) > 0
				putMPEG2ESBuf(esPtr)
				return mpeg2ExtractedStream{}, nil, false, hadErr
			}
		}
		// Back up 1 GOP if targetSec is close to the start of chosenIdx (open-GOP B-frames / bwdif prev).
		if chosenIdx > 0 && seqs[chosenIdx].hasPTS && targetSec-seqs[chosenIdx].ptsSec < 0.25 {
			chosenIdx--
		}
		startES := seqs[chosenIdx].off
		// Keep through at least targetSec + 0.35 (next frame for bwdif + B-frame reference).
		endES := len(es)
		for i := chosenIdx + 1; i < len(seqs); i++ {
			if seqs[i].hasPTS && seqs[i].ptsSec >= targetSec+0.35 {
				if i+1 < len(seqs) {
					endES = seqs[i+1].off
				}
				break
			}
		}
		// Only abort on TEI/CC discontinuity if it falls inside (or just before) the selected GOP range.
		guardStart := startES - 1024
		for _, eo := range errOffs {
			if eo >= guardStart && eo < endES {
				putMPEG2ESBuf(esPtr)
				return mpeg2ExtractedStream{}, nil, false, true
			}
		}
		trimmed := es[startES:endES]
		var trimmedMarks []mpeg2PTSMark
		for _, m := range ptsMarks {
			if m.esOff >= startES && m.esOff < endES {
				trimmedMarks = append(trimmedMarks, mpeg2PTSMark{esOff: m.esOff - startES, ptsSec: m.ptsSec})
			}
		}
		release := func() { putMPEG2ESBuf(esPtr) }
		return mpeg2ExtractedStream{es: trimmed, ptsMarks: trimmedMarks}, release, true, false
	}

	out, release, ok, hadErr := demux(approxStart)
	if !ok && !hadErr && approxStart > syncOff {
		out, release, ok, _ = demux(syncOff)
	}
	return out, release, ok
}

func indexStartCode(data []byte, code byte) int {
	n := len(data)
	for i := 0; i+3 < n; i++ {
		if data[i] == 0x00 && data[i+1] == 0x00 && data[i+2] == 0x01 && data[i+3] == code {
			return i
		}
	}
	return -1
}

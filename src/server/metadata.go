package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"math"
	"os"
	"strings"
	"time"
	"unicode/utf16"
)

type SceneInfo struct {
	CutType    string   `json:"cutType"`
	VisualTags []string `json:"visualTags"`
}

type StillMetadata struct {
	Title            string
	Program          string
	Episode          string
	Channel          string
	Event            string
	DT               time.Time
	ExifDT           string
	Offset           string
	IsoDT            string
	IptcDate         string
	IptcTime         string
	Keywords         []string
	CutTags          []string
	SceneNote        string
	Description      string
	AltText          string
	SceneFilenameTag string
	Width            int
	Height           int
}

func splitSceneTags(raw string) []string {
	var out []string
	seen := make(map[string]bool)
	f := func(r rune) bool {
		return r == ',' || r == '、' || r == ';' || r == ' ' || r == '　' || r == '\t' || r == '\n'
	}
	for _, tok := range strings.FieldsFunc(raw, f) {
		s := strings.TrimLeft(strings.TrimSpace(tok), "#")
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func AnalyzeStillScene(img image.Image, hasCrop bool, preset string, burnSubtitles bool, event string, cutType string) SceneInfo {
	var tags []string
	if img != nil {
		b := img.Bounds()
		w, h := b.Dx(), b.Dy()
		gw, gh := 160, 90
		n := gw * gh
		var hist [1024]int
		var sumY, sumSat, sumWarm float64
		accum := func(rf, gf, bf float64) {
			y := 0.2126*rf + 0.7152*gf + 0.0722*bf
			bin := int(y*4.0 + 0.5)
			if bin < 0 {
				bin = 0
			} else if bin > 1023 {
				bin = 1023
			}
			hist[bin]++
			sumY += y
			cmax := rf
			if gf > cmax {
				cmax = gf
			}
			if bf > cmax {
				cmax = bf
			}
			cmin := rf
			if gf < cmin {
				cmin = gf
			}
			if bf < cmin {
				cmin = bf
			}
			if cmax > 1.0 {
				sumSat += (cmax - cmin) / cmax
			}
			sumWarm += rf - bf
		}
		if w > 0 && h > 0 {
			switch src := img.(type) {
			case *image.NRGBA:
				for gy := 0; gy < gh; gy++ {
					sy := b.Min.Y + (gy*h)/gh
					yOff := (sy - src.Rect.Min.Y) * src.Stride
					for gx := 0; gx < gw; gx++ {
						sx := b.Min.X + (gx*w)/gw
						off := yOff + (sx-src.Rect.Min.X)*4
						accum(float64(src.Pix[off]), float64(src.Pix[off+1]), float64(src.Pix[off+2]))
					}
				}
			case *image.RGBA:
				for gy := 0; gy < gh; gy++ {
					sy := b.Min.Y + (gy*h)/gh
					yOff := (sy - src.Rect.Min.Y) * src.Stride
					for gx := 0; gx < gw; gx++ {
						sx := b.Min.X + (gx*w)/gw
						off := yOff + (sx-src.Rect.Min.X)*4
						accum(float64(src.Pix[off]), float64(src.Pix[off+1]), float64(src.Pix[off+2]))
					}
				}
			case *image.YCbCr:
				for gy := 0; gy < gh; gy++ {
					sy := b.Min.Y + (gy*h)/gh
					for gx := 0; gx < gw; gx++ {
						sx := b.Min.X + (gx*w)/gw
						yi := src.YOffset(sx, sy)
						ci := src.COffset(sx, sy)
						rr, gg, bb := color.YCbCrToRGB(src.Y[yi], src.Cb[ci], src.Cr[ci])
						accum(float64(rr), float64(gg), float64(bb))
					}
				}
			default:
				for gy := 0; gy < gh; gy++ {
					sy := b.Min.Y + (gy*h)/gh
					for gx := 0; gx < gw; gx++ {
						sx := b.Min.X + (gx*w)/gw
						r32, g32, b32, _ := img.At(sx, sy).RGBA()
						accum(float64(r32>>8), float64(g32>>8), float64(b32>>8))
					}
				}
			}
			target05 := int(float64(n-1) * 0.05)
			target95 := int(float64(n-1) * 0.95)
			var p05, p95 float64
			found05 := false
			cum := 0
			for bin := 0; bin < 1024; bin++ {
				cum += hist[bin]
				if !found05 && cum > target05 {
					p05 = float64(bin) * 0.25
					found05 = true
				}
				if cum > target95 {
					p95 = float64(bin) * 0.25
					break
				}
			}
			meanY := sumY / float64(n)
			if meanY < 52.0 {
				tags = append(tags, "暗シーン")
			} else if meanY > 188.0 {
				tags = append(tags, "明シーン")
			}
			if p95-p05 > 170.0 {
				tags = append(tags, "高コントラスト")
			}
			meanSat := sumSat / float64(n)
			if meanSat < 0.12 {
				tags = append(tags, "モノクロ調")
			} else if meanSat > 0.45 {
				tags = append(tags, "鮮やか")
			}
			warmth := sumWarm / float64(n)
			if warmth > 24.0 {
				tags = append(tags, "暖色系")
			} else if warmth < -24.0 {
				tags = append(tags, "寒色系")
			}
		}
	}
	if cutType == "" {
		cutType = "通常カット"
	}
	switch preset {
	case "anime_ai":
		tags = append(tags, "アニメ")
	case "live_ai":
		tags = append(tags, "実写")
	}
	if hasCrop {
		tags = append(tags, "クロップ切抜")
	}
	if burnSubtitles || strings.Contains(event, "[字]") {
		tags = append(tags, "字幕あり")
	}

	seen := make(map[string]bool)
	dedup := make([]string, 0, len(tags))
	for _, t := range tags {
		if t != "" && !seen[t] {
			seen[t] = true
			dedup = append(dedup, t)
		}
	}
	return SceneInfo{CutType: cutType, VisualTags: dedup}
}

func ResolveCaptureDateTime(capturedAt string, t *float64, duration float64) time.Time {
	loc := time.Local
	var dt time.Time
	if s := strings.TrimSpace(capturedAt); s != "" {
		for _, layout := range []string{"2006-01-02 15:04:05", "2006/01/02 15:04:05", "2006-01-02T15:04:05", time.RFC3339} {
			if parsed, err := time.ParseInLocation(layout, s, loc); err == nil {
				dt = parsed
				break
			}
		}
	}
	if dt.IsZero() {
		dt = time.Now().In(loc)
	}
	if t != nil && duration > 0 {
		back := duration - *t
		if back < 0 {
			back = 0
		} else if back > duration {
			back = duration
		}
		dt = dt.Add(-time.Duration(back * float64(time.Second)))
	}
	return dt
}

func BuildStillMetadata(
	channel, event string,
	dt time.Time,
	width, height int,
	sceneInfo *SceneInfo,
	sceneNote string,
	userTags []string,
	t *float64,
	isLive bool,
	rangeText string,
) StillMetadata {
	prog, ep := ParseProgramAndEpisode(event, channel)
	var titleParts []string
	if prog != "" {
		titleParts = append(titleParts, prog)
	}
	if ep != "" {
		titleParts = append(titleParts, ep)
	}
	title := strings.Join(titleParts, " ")
	if title == "" {
		if strings.TrimSpace(event) != "" {
			title = strings.TrimSpace(event)
		} else if strings.TrimSpace(channel) != "" {
			title = strings.TrimSpace(channel)
		} else {
			title = "TVT Clip Studio"
		}
	}

	sceneNote = strings.TrimSpace(sceneNote)
	cutSeen := make(map[string]bool)
	var cutTags []string
	addCut := func(s string) {
		s = strings.TrimSpace(strings.TrimLeft(s, "#"))
		if s != "" && !cutSeen[s] {
			cutSeen[s] = true
			cutTags = append(cutTags, s)
		}
	}
	for _, ut := range userTags {
		addCut(ut)
	}
	if sceneInfo != nil {
		addCut(sceneInfo.CutType)
		for _, vt := range sceneInfo.VisualTags {
			addCut(vt)
		}
	}

	exifDT := dt.Format("2006:01:02 15:04:05")
	off := dt.Format("-07:00")
	isoDT := dt.Format("2006-01-02T15:04:05-07:00")
	humanDT := dt.Format("2006-01-02 15:04:05")
	iptcDate := dt.Format("20060102")
	iptcTime := dt.Format("150405-0700")

	kwSeen := make(map[string]bool)
	var keywords []string
	addKW := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !kwSeen[s] {
			kwSeen[s] = true
			keywords = append(keywords, s)
		}
	}
	addKW(prog)
	addKW(ep)
	addKW(channel)
	addKW(dt.Format("2006-01-02"))
	addKW(dt.Format("2006年01月"))
	for _, ct := range cutTags {
		addKW(ct)
	}

	segs := []string{title}
	if strings.TrimSpace(channel) != "" {
		segs = append(segs, "放送局: "+strings.TrimSpace(channel))
	}
	segs = append(segs, "日時: "+humanDT)
	if len(cutTags) > 0 {
		segs = append(segs, "カットシーン: "+strings.Join(cutTags, ", "))
	}
	if sceneNote != "" {
		segs = append(segs, "内容: "+sceneNote)
	}
	if rangeText != "" {
		segs = append(segs, "区間: "+rangeText)
	} else if t != nil {
		tv := math.Max(0, *t)
		m := int(tv) / 60
		rem := tv - float64(m*60)
		segs = append(segs, fmt.Sprintf("位置: %02d:%06.3f", m, rem))
	} else if isLive {
		segs = append(segs, "ライブ瞬撮")
	}
	if evClean := strings.TrimSpace(event); evClean != "" && evClean != title {
		segs = append(segs, "番組情報: "+evClean)
	}
	var hashtags []string
	for _, k := range keywords {
		if len(hashtags) >= 16 {
			break
		}
		if k != "" && !strings.Contains(k, " ") && !strings.Contains(k, "\u3000") {
			hashtags = append(hashtags, "#"+k)
		}
	}
	if len(hashtags) > 0 {
		segs = append(segs, strings.Join(hashtags, " "))
	}
	description := strings.Join(segs, " | ")

	sceneShort := ""
	if len(userTags) > 0 && strings.TrimSpace(userTags[0]) != "" {
		sceneShort = strings.TrimSpace(userTags[0])
	} else if sceneNote != "" {
		r := []rune(sceneNote)
		if len(r) > 16 {
			r = r[:16]
		}
		sceneShort = string(r)
	} else if sceneInfo != nil && sceneInfo.CutType != "" {
		sceneShort = sceneInfo.CutType
	}

	altTail := sceneNote
	if altTail == "" {
		limit := min(4, len(cutTags))
		altTail = strings.Join(cutTags[:limit], ", ")
	}

	return StillMetadata{
		Title:            title,
		Program:          prog,
		Episode:          ep,
		Channel:          strings.TrimSpace(channel),
		Event:            strings.TrimSpace(event),
		DT:               dt,
		ExifDT:           exifDT,
		Offset:           off,
		IsoDT:            isoDT,
		IptcDate:         iptcDate,
		IptcTime:         iptcTime,
		Keywords:         keywords,
		CutTags:          cutTags,
		SceneNote:        sceneNote,
		Description:      description,
		AltText:          strings.TrimSpace(fmt.Sprintf("%s (%s) %s", title, humanDT, altTail)),
		SceneFilenameTag: SanitizeFilename(sceneShort),
		Width:            width,
		Height:           height,
	}
}

func encodeUTF16LENull(s string) []byte {
	u := utf16.Encode([]rune(s + "\x00"))
	out := make([]byte, len(u)*2)
	for i, c := range u {
		binary.LittleEndian.PutUint16(out[i*2:], c)
	}
	return out
}

func encodeUTF16LE(s string) []byte {
	u := utf16.Encode([]rune(s))
	out := make([]byte, len(u)*2)
	for i, c := range u {
		binary.LittleEndian.PutUint16(out[i*2:], c)
	}
	return out
}

type tiffEntry struct {
	tag   uint16
	typ   uint16 // 1=BYTE, 2=ASCII, 4=LONG, 7=UNDEFINED
	count uint32
	data  []byte
}

func writeIFD(entries []tiffEntry, baseOffset uint32, nextIFD uint32) []byte {
	for i := 1; i < len(entries); i++ {
		v := entries[i]
		j := i - 1
		for j >= 0 && entries[j].tag > v.tag {
			entries[j+1] = entries[j]
			j--
		}
		entries[j+1] = v
	}
	headerLen := 2 + len(entries)*12 + 4
	extraLen := 0
	for i := range entries {
		if n := len(entries[i].data); n > 4 {
			extraLen += n + (n & 1)
		}
	}
	out := make([]byte, headerLen+extraLen)
	binary.LittleEndian.PutUint16(out[0:2], uint16(len(entries)))
	pos := 2
	extraPos := headerLen
	for _, e := range entries {
		binary.LittleEndian.PutUint16(out[pos:pos+2], e.tag)
		binary.LittleEndian.PutUint16(out[pos+2:pos+4], e.typ)
		binary.LittleEndian.PutUint32(out[pos+4:pos+8], e.count)
		if len(e.data) <= 4 {
			copy(out[pos+8:pos+12], e.data)
		} else {
			binary.LittleEndian.PutUint32(out[pos+8:pos+12], baseOffset+uint32(extraPos))
			copy(out[extraPos:], e.data)
			extraPos += len(e.data) + (len(e.data) & 1)
		}
		pos += 12
	}
	binary.LittleEndian.PutUint32(out[pos:pos+4], nextIFD)
	return out
}

func BuildExifBytes(m StillMetadata) []byte {
	ascii := func(tag uint16, s string) tiffEntry {
		b := make([]byte, len(s)+1)
		copy(b, s)
		return tiffEntry{tag: tag, typ: 2, count: uint32(len(b)), data: b}
	}
	xp := func(tag uint16, s string) tiffEntry {
		b := encodeUTF16LENull(s)
		return tiffEntry{tag: tag, typ: 1, count: uint32(len(b)), data: b}
	}

	// TIFF byte order is Little Endian ('I','I'), so EXIF UserComment UNICODE payload must be UTF-16LE.
	ucUTF16 := encodeUTF16LE(m.Description)
	userComment := make([]byte, 8+len(ucUTF16))
	copy(userComment, "UNICODE\x00")
	copy(userComment[8:], ucUTF16)
	subEntries := []tiffEntry{
		ascii(0x9003, m.ExifDT),
		ascii(0x9004, m.ExifDT),
		ascii(0x9010, m.Offset),
		ascii(0x9011, m.Offset),
		ascii(0x9012, m.Offset),
		{tag: 0x9286, typ: 7, count: uint32(len(userComment)), data: userComment},
	}

	subPtrData := make([]byte, 4)
	ifd0Entries := []tiffEntry{
		ascii(0x010E, m.Description),
		ascii(0x0131, "TVT Clip Studio"),
		ascii(0x0132, m.ExifDT),
		{tag: 0x8769, typ: 4, count: 1, data: subPtrData},
		xp(0x9C9B, m.Title),
		xp(0x9C9C, m.Description),
		xp(0x9C9E, strings.Join(m.Keywords, ";")),
		xp(0x9C9F, strings.Join(m.CutTags, ", ")),
	}
	if m.Channel != "" {
		ifd0Entries = append(ifd0Entries, ascii(0x013B, m.Channel))
	}

	ifd0Len := 2 + len(ifd0Entries)*12 + 4
	for i := range ifd0Entries {
		if n := len(ifd0Entries[i].data); n > 4 {
			ifd0Len += n + (n & 1)
		}
	}
	subOffset := uint32(8 + ifd0Len)
	binary.LittleEndian.PutUint32(subPtrData, subOffset)
	ifd0Bytes := writeIFD(ifd0Entries, 8, 0)
	subBytes := writeIFD(subEntries, subOffset, 0)

	tiff := make([]byte, 8+len(ifd0Bytes)+len(subBytes))
	tiff[0] = 'I'
	tiff[1] = 'I'
	tiff[2] = 0x2A
	tiff[3] = 0x00
	binary.LittleEndian.PutUint32(tiff[4:8], 8)
	copy(tiff[8:], ifd0Bytes)
	copy(tiff[8+len(ifd0Bytes):], subBytes)
	return tiff
}

func cleanXMLText(s string) string {
	needsEscape := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 0x20 && c != '\t' && c != '\n' && c != '\r') || c == '&' || c == '<' || c == '>' || c == '"' || c == '\'' {
			needsEscape = true
			break
		}
	}
	if !needsEscape {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 && c != '\t' && c != '\n' && c != '\r' {
			continue
		}
		switch c {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		case '\'':
			b.WriteString("&apos;")
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func BuildXMPBytes(m StillMetadata) []byte {
	var subj strings.Builder
	for _, k := range m.Keywords {
		subj.WriteString("<rdf:li>")
		subj.WriteString(cleanXMLText(k))
		subj.WriteString("</rdf:li>")
	}
	subjStr := subj.String()
	var scenes strings.Builder
	for _, s := range m.CutTags {
		scenes.WriteString("<rdf:li>")
		scenes.WriteString(cleanXMLText(s))
		scenes.WriteString("</rdf:li>")
	}
	scenesStr := scenes.String()
	creator := m.Channel
	if creator == "" {
		creator = "TVT Clip Studio"
	}
	title := cleanXMLText(m.Title)
	desc := cleanXMLText(m.Description)
	creatorClean := cleanXMLText(creator)
	isoDT := cleanXMLText(m.IsoDT)
	altText := cleanXMLText(m.AltText)

	var buf bytes.Buffer
	buf.Grow(2048 + len(title)*2 + len(desc)*2 + len(subjStr)*3 + len(scenesStr) + len(altText))
	buf.WriteString(`<?xpacket begin="` + "\xef\xbb\xbf" + `" id="W5M0MpCehiHzreSzNTczkc9d"?>` +
		`<x:xmpmeta xmlns:x="adobe:ns:meta/">` +
		`<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">` +
		`<rdf:Description rdf:about="" ` +
		`xmlns:dc="http://purl.org/dc/elements/1.1/" ` +
		`xmlns:xmp="http://ns.adobe.com/xap/1.0/" ` +
		`xmlns:photoshop="http://ns.adobe.com/photoshop/1.0/" ` +
		`xmlns:Iptc4xmpCore="http://iptc.org/std/Iptc4xmpCore/1.0/xmlns/" ` +
		`xmlns:lr="http://ns.adobe.com/lightroom/1.0/" ` +
		`xmlns:digiKam="http://www.digikam.org/ns/1.0/" ` +
		`xmlns:tiff="http://ns.adobe.com/tiff/1.0/" ` +
		`xmlns:exif="http://ns.adobe.com/exif/1.0/">` +
		`<dc:title><rdf:Alt><rdf:li xml:lang="x-default">`)
	buf.WriteString(title)
	buf.WriteString(`</rdf:li></rdf:Alt></dc:title><dc:description><rdf:Alt><rdf:li xml:lang="x-default">`)
	buf.WriteString(desc)
	buf.WriteString(`</rdf:li></rdf:Alt></dc:description><dc:creator><rdf:Seq><rdf:li>`)
	buf.WriteString(creatorClean)
	buf.WriteString(`</rdf:li></rdf:Seq></dc:creator><dc:subject><rdf:Bag>`)
	buf.WriteString(subjStr)
	buf.WriteString(`</rdf:Bag></dc:subject><lr:hierarchicalSubject><rdf:Bag>`)
	buf.WriteString(subjStr)
	buf.WriteString(`</rdf:Bag></lr:hierarchicalSubject><digiKam:TagsList><rdf:Seq>`)
	buf.WriteString(subjStr)
	buf.WriteString(`</rdf:Seq></digiKam:TagsList><tiff:ImageDescription><rdf:Alt><rdf:li xml:lang="x-default">`)
	buf.WriteString(desc)
	buf.WriteString(`</rdf:li></rdf:Alt></tiff:ImageDescription><exif:DateTimeOriginal>`)
	buf.WriteString(isoDT)
	buf.WriteString(`</exif:DateTimeOriginal><xmp:CreateDate>`)
	buf.WriteString(isoDT)
	buf.WriteString(`</xmp:CreateDate><xmp:ModifyDate>`)
	buf.WriteString(isoDT)
	buf.WriteString(`</xmp:ModifyDate><xmp:CreatorTool>TVT Clip Studio</xmp:CreatorTool><photoshop:DateCreated>`)
	buf.WriteString(isoDT)
	buf.WriteString(`</photoshop:DateCreated><photoshop:Headline>`)
	buf.WriteString(title)
	buf.WriteString(`</photoshop:Headline>`)
	if m.Channel != "" {
		buf.WriteString(`<photoshop:Source>`)
		buf.WriteString(creatorClean)
		buf.WriteString(`</photoshop:Source>`)
	}
	buf.WriteString(`<Iptc4xmpCore:Scene><rdf:Bag>`)
	buf.WriteString(scenesStr)
	buf.WriteString(`</rdf:Bag></Iptc4xmpCore:Scene><Iptc4xmpCore:AltTextAccessibility><rdf:Alt><rdf:li xml:lang="x-default">`)
	buf.WriteString(altText)
	buf.WriteString(`</rdf:li></rdf:Alt></Iptc4xmpCore:AltTextAccessibility></rdf:Description></rdf:RDF></x:xmpmeta><?xpacket end="w"?>`)
	return buf.Bytes()
}

func appendPNGITXtBytes(dst []byte, keyword string, text []byte) []byte {
	dataLen := len(keyword) + 5 + len(text)
	lenOff := len(dst)
	var hdr [8]byte
	binary.BigEndian.PutUint32(hdr[0:4], uint32(dataLen))
	copy(hdr[4:8], "iTXt")
	dst = append(dst, hdr[:]...)
	dst = append(dst, keyword...)
	dst = append(dst, 0, 0, 0, 0, 0)
	dst = append(dst, text...)
	crc := crc32.ChecksumIEEE(dst[lenOff+4:])
	var cbuf [4]byte
	binary.BigEndian.PutUint32(cbuf[:], crc)
	return append(dst, cbuf[:]...)
}

func appendPNGITXt(dst []byte, keyword, text string) []byte {
	dataLen := len(keyword) + 5 + len(text)
	lenOff := len(dst)
	var hdr [8]byte
	binary.BigEndian.PutUint32(hdr[0:4], uint32(dataLen))
	copy(hdr[4:8], "iTXt")
	dst = append(dst, hdr[:]...)
	dst = append(dst, keyword...)
	dst = append(dst, 0, 0, 0, 0, 0)
	dst = append(dst, text...)
	crc := crc32.ChecksumIEEE(dst[lenOff+4:])
	var cbuf [4]byte
	binary.BigEndian.PutUint32(cbuf[:], crc)
	return append(dst, cbuf[:]...)
}

func isStrippedPNGMetaKeyword(kw []byte) bool {
	switch string(kw) {
	case "XML:com.adobe.xmp", "Title", "Description", "Comment", "Keywords", "Author", "Creation Time", "Software":
		return true
	}
	return false
}

func buildPNGMetadataChunks(m StillMetadata) []byte {
	exifBytes := BuildExifBytes(m)
	xmpBytes := BuildXMPBytes(m)
	author := m.Channel
	if author == "" {
		author = "TVT Clip Studio"
	}
	keywords := strings.Join(m.Keywords, ", ")

	metaEst := len(exifBytes) + len(xmpBytes) + len(m.Title) + len(m.Description)*2 + len(keywords) + len(author) + len(m.IsoDT) + 320
	meta := make([]byte, 0, metaEst)
	meta = appendPNGChunk(meta, "eXIf", exifBytes)
	meta = appendPNGITXtBytes(meta, "XML:com.adobe.xmp", xmpBytes)
	meta = appendPNGITXt(meta, "Title", m.Title)
	meta = appendPNGITXt(meta, "Description", m.Description)
	meta = appendPNGITXt(meta, "Comment", m.Description)
	meta = appendPNGITXt(meta, "Keywords", keywords)
	meta = appendPNGITXt(meta, "Author", author)
	meta = appendPNGITXt(meta, "Creation Time", m.IsoDT)
	meta = appendPNGITXt(meta, "Software", "TVT Clip Studio")
	return meta
}

func pngHasSimpleIHDRIDATIEND(pngBytes []byte) bool {
	if len(pngBytes) < 57 {
		return false
	}
	sig := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}
	if !bytes.Equal(pngBytes[:8], sig) {
		return false
	}
	if binary.BigEndian.Uint32(pngBytes[8:12]) != 13 ||
		pngBytes[12] != 'I' || pngBytes[13] != 'H' || pngBytes[14] != 'D' || pngBytes[15] != 'R' {
		return false
	}
	idatLen := int64(binary.BigEndian.Uint32(pngBytes[33:37]))
	if idatLen < 0 || pngBytes[37] != 'I' || pngBytes[38] != 'D' || pngBytes[39] != 'A' || pngBytes[40] != 'T' {
		return false
	}
	iendOff := int64(33) + 12 + idatLen
	if iendOff+12 != int64(len(pngBytes)) {
		return false
	}
	return binary.BigEndian.Uint32(pngBytes[iendOff:iendOff+4]) == 0 &&
		pngBytes[iendOff+4] == 'I' && pngBytes[iendOff+5] == 'E' && pngBytes[iendOff+6] == 'N' && pngBytes[iendOff+7] == 'D'
}

func EmbedPNGMetadata(pngBytes []byte, m StillMetadata) []byte {
	sig := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}
	if len(pngBytes) < 33 || !bytes.Equal(pngBytes[:8], sig) {
		return pngBytes
	}
	metaChunks := buildPNGMetadataChunks(m)
	// Rebuild cleanly keeping existing chunks (stripping prior managed metadata chunks) and inserting before IDAT.
	out := make([]byte, 0, len(pngBytes)+len(metaChunks))
	out = append(out, sig...)
	pos := 8
	inserted := false
	for pos+12 <= len(pngBytes) {
		clen := int(binary.BigEndian.Uint32(pngBytes[pos : pos+4]))
		ctypBytes := pngBytes[pos+4 : pos+8]
		end := pos + 12 + clen
		if end > len(pngBytes) {
			return pngBytes
		}
		if !inserted && ctypBytes[0] == 'I' && ctypBytes[1] == 'D' && ctypBytes[2] == 'A' && ctypBytes[3] == 'T' {
			out = append(out, metaChunks...)
			inserted = true
		}
		if ctypBytes[0] == 'e' && ctypBytes[1] == 'X' && ctypBytes[2] == 'I' && ctypBytes[3] == 'f' {
			pos = end
			continue
		}
		if (ctypBytes[0] == 'i' || ctypBytes[0] == 't') &&
			((ctypBytes[0] == 'i' && ctypBytes[1] == 'T' && ctypBytes[2] == 'X' && ctypBytes[3] == 't') ||
				(ctypBytes[0] == 't' && ctypBytes[1] == 'E' && ctypBytes[2] == 'X' && ctypBytes[3] == 't')) {
			payload := pngBytes[pos+8 : pos+8+clen]
			kwBytes := payload
			if nul := bytes.IndexByte(payload, 0); nul >= 0 {
				kwBytes = payload[:nul]
			}
			if isStrippedPNGMetaKeyword(kwBytes) {
				pos = end
				continue
			}
		}
		out = append(out, pngBytes[pos:end]...)
		pos = end
	}
	if !inserted {
		return pngBytes
	}
	return out
}

func truncateUTF8(s string, maxBytes int) []byte {
	b := []byte(s)
	if len(b) <= maxBytes {
		return b
	}
	cut := b[:maxBytes]
	for len(cut) > 0 {
		// Check last rune boundary
		if (cut[len(cut)-1] & 0x80) == 0 {
			break
		}
		// Walk back at most 3 bytes to start of incomplete UTF-8 sequence
		i := len(cut) - 1
		for i >= 0 && (cut[i]&0xC0) == 0x80 {
			i--
		}
		if i < 0 {
			return nil
		}
		lead := cut[i]
		expLen := 1
		if lead&0xE0 == 0xC0 {
			expLen = 2
		} else if lead&0xF0 == 0xE0 {
			expLen = 3
		} else if lead&0xF8 == 0xF0 {
			expLen = 4
		}
		if len(cut)-i == expLen {
			break
		}
		cut = cut[:i]
		break
	}
	return cut
}

func buildJPEGSegments(m StillMetadata) []byte {
	var segs bytes.Buffer

	// 1. APP1 EXIF
	exifBody := append([]byte("Exif\x00\x00"), BuildExifBytes(m)...)
	if len(exifBody)+2 <= 65535 {
		segs.Write([]byte{0xFF, 0xE1})
		_ = binary.Write(&segs, binary.BigEndian, uint16(len(exifBody)+2))
		segs.Write(exifBody)
	}

	// 2. APP1 XMP
	xmpBody := append([]byte("http://ns.adobe.com/xap/1.0/\x00"), BuildXMPBytes(m)...)
	if len(xmpBody)+2 <= 65535 {
		segs.Write([]byte{0xFF, 0xE1})
		_ = binary.Write(&segs, binary.BigEndian, uint16(len(xmpBody)+2))
		segs.Write(xmpBody)
	}

	// 3. APP13 Photoshop 3.0 IPTC
	var iptc bytes.Buffer
	addDS := func(rec, ds byte, payload []byte) {
		if len(payload) > 32767 {
			payload = payload[:32767]
		}
		iptc.WriteByte(0x1C)
		iptc.WriteByte(rec)
		iptc.WriteByte(ds)
		_ = binary.Write(&iptc, binary.BigEndian, uint16(len(payload)))
		iptc.Write(payload)
	}
	addDS(1, 90, []byte("\x1b%G"))
	addDS(2, 0, []byte{0x00, 0x04})
	addDS(2, 5, truncateUTF8(m.Title, 64))
	for i, kw := range m.Keywords {
		if i >= 20 {
			break
		}
		if kb := truncateUTF8(kw, 64); len(kb) > 0 {
			addDS(2, 25, kb)
		}
	}
	addDS(2, 55, []byte(m.IptcDate))
	addDS(2, 60, []byte(m.IptcTime))
	addDS(2, 105, truncateUTF8(m.Title, 256))
	if m.Channel != "" {
		addDS(2, 115, truncateUTF8(m.Channel, 32))
	}
	addDS(2, 120, truncateUTF8(m.Description, 2000))

	iptcData := iptc.Bytes()
	var irb bytes.Buffer
	irb.WriteString("Photoshop 3.0\x00")
	irb.Write([]byte{'8', 'B', 'I', 'M', 0x04, 0x04, 0x00, 0x00})
	_ = binary.Write(&irb, binary.BigEndian, uint32(len(iptcData)))
	irb.Write(iptcData)
	if len(iptcData)%2 != 0 {
		irb.WriteByte(0)
	}
	if irb.Len()+2 <= 65535 {
		segs.Write([]byte{0xFF, 0xED})
		_ = binary.Write(&segs, binary.BigEndian, uint16(irb.Len()+2))
		segs.Write(irb.Bytes())
	}
	return segs.Bytes()
}

func EmbedJPEGMetadata(jpgBytes []byte, m StillMetadata) []byte {
	if len(jpgBytes) < 6 || jpgBytes[0] != 0xFF || jpgBytes[1] != 0xD8 {
		return jpgBytes
	}
	metaSegs := buildJPEGSegments(m)
	var out bytes.Buffer
	out.Grow(len(jpgBytes) + len(metaSegs))
	out.Write(jpgBytes[:2]) // SOI

	pos := 2
	inserted := false
	for pos+4 <= len(jpgBytes) && jpgBytes[pos] == 0xFF {
		marker := jpgBytes[pos+1]
		if marker == 0xDA || marker == 0xD9 {
			break
		}
		segLen := int(binary.BigEndian.Uint16(jpgBytes[pos+2 : pos+4]))
		if segLen < 2 || pos+2+segLen > len(jpgBytes) {
			break
		}
		segEnd := pos + 2 + segLen
		payload := jpgBytes[pos+4 : segEnd]

		// Preserve APP0 (JFIF) first, then insert fresh metadata segments once.
		if marker == 0xE0 {
			out.Write(jpgBytes[pos:segEnd])
			pos = segEnd
			if !inserted {
				out.Write(metaSegs)
				inserted = true
			}
			continue
		}
		// Strip prior EXIF/XMP (APP1) and Photoshop IPTC (APP13) to avoid duplicate conflicting metadata on AI re-embed.
		if marker == 0xE1 && (bytes.HasPrefix(payload, []byte("Exif\x00\x00")) || bytes.HasPrefix(payload, []byte("http://ns.adobe.com/xap/1.0/\x00"))) {
			pos = segEnd
			continue
		}
		if marker == 0xED && bytes.HasPrefix(payload, []byte("Photoshop 3.0\x00")) {
			pos = segEnd
			continue
		}
		if !inserted {
			out.Write(metaSegs)
			inserted = true
		}
		out.Write(jpgBytes[pos:segEnd])
		pos = segEnd
	}
	if !inserted {
		out.Write(metaSegs)
	}
	out.Write(jpgBytes[pos:])
	return out.Bytes()
}

func EmbedWebPMetadata(webpBytes []byte, m StillMetadata) []byte {
	if len(webpBytes) < 16 || string(webpBytes[0:4]) != "RIFF" || string(webpBytes[8:12]) != "WEBP" {
		return webpBytes
	}
	exifData := BuildExifBytes(m)
	xmpData := BuildXMPBytes(m)

	var bodyChunks [][]byte
	pos := 12
	hasVP8X := false
	var vp8xFlags [4]byte
	var canvasW, canvasH int

	for pos+8 <= len(webpBytes) {
		tag := string(webpBytes[pos : pos+4])
		clen := int(binary.LittleEndian.Uint32(webpBytes[pos+4 : pos+8]))
		end := pos + 8 + clen
		if end > len(webpBytes) {
			return webpBytes
		}
		padEnd := end
		if clen%2 != 0 && end < len(webpBytes) {
			padEnd++
		}
		payload := webpBytes[pos+8 : end]
		switch tag {
		case "VP8X":
			hasVP8X = true
			if len(payload) >= 10 {
				copy(vp8xFlags[:], payload[:4])
				canvasW = 1 + int(payload[4]) + (int(payload[5]) << 8) + (int(payload[6]) << 16)
				canvasH = 1 + int(payload[7]) + (int(payload[8]) << 8) + (int(payload[9]) << 16)
			}
		case "EXIF", "XMP ":
			// replace below
		case "VP8 ":
			if canvasW == 0 && len(payload) >= 10 && payload[3] == 0x9D && payload[4] == 0x01 && payload[5] == 0x2A {
				canvasW = int(binary.LittleEndian.Uint16(payload[6:8])) & 0x3FFF
				canvasH = int(binary.LittleEndian.Uint16(payload[8:10])) & 0x3FFF
			}
			bodyChunks = append(bodyChunks, webpBytes[pos:padEnd])
		case "VP8L":
			if canvasW == 0 && len(payload) >= 5 && payload[0] == 0x2F {
				bits := binary.LittleEndian.Uint32(payload[1:5])
				canvasW = int(bits&0x3FFF) + 1
				canvasH = int((bits>>14)&0x3FFF) + 1
			}
			bodyChunks = append(bodyChunks, webpBytes[pos:padEnd])
		default:
			bodyChunks = append(bodyChunks, webpBytes[pos:padEnd])
		}
		pos = padEnd
	}
	if canvasW <= 0 || canvasH <= 0 {
		canvasW = max(1, m.Width)
		canvasH = max(1, m.Height)
	}
	// Set EXIF (bit 3 = 0x08) and XMP (bit 2 = 0x04) flags in VP8X first byte
	if !hasVP8X {
		vp8xFlags = [4]byte{0, 0, 0, 0}
	}
	vp8xFlags[0] |= 0x08 | 0x04

	writeChunk := func(dst *bytes.Buffer, tag string, data []byte) {
		dst.WriteString(tag)
		_ = binary.Write(dst, binary.LittleEndian, uint32(len(data)))
		dst.Write(data)
		if len(data)%2 != 0 {
			dst.WriteByte(0)
		}
	}

	var riffBody bytes.Buffer
	riffBody.WriteString("WEBP")

	var vp8xPayload [10]byte
	copy(vp8xPayload[:4], vp8xFlags[:])
	wMinus1 := uint32(canvasW - 1)
	hMinus1 := uint32(canvasH - 1)
	vp8xPayload[4] = byte(wMinus1)
	vp8xPayload[5] = byte(wMinus1 >> 8)
	vp8xPayload[6] = byte(wMinus1 >> 16)
	vp8xPayload[7] = byte(hMinus1)
	vp8xPayload[8] = byte(hMinus1 >> 8)
	vp8xPayload[9] = byte(hMinus1 >> 16)
	writeChunk(&riffBody, "VP8X", vp8xPayload[:])

	for _, ch := range bodyChunks {
		riffBody.Write(ch)
		if len(ch)%2 != 0 {
			riffBody.WriteByte(0)
		}
	}
	writeChunk(&riffBody, "EXIF", exifData)
	writeChunk(&riffBody, "XMP ", xmpData)

	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(riffBody.Len()))
	out.Write(riffBody.Bytes())
	return out.Bytes()
}

func EmbedGIFMetadata(gifPath string, m StillMetadata) error {
	return EmbedGIFMetadataWithOptions(gifPath, m, true)
}

func EmbedGIFMetadataWithOptions(gifPath string, m StillMetadata, includeXMP bool) error {
	unlock := lockFilePath(gifPath)
	defer unlock()
	return embedGIFMetadataWithOptionsUnlocked(gifPath, m, includeXMP)
}

func embedGIFMetadataWithOptionsUnlocked(gifPath string, m StillMetadata, includeXMP bool) error {
	raw, err := os.ReadFile(gifPath)
	if err != nil {
		return err
	}
	if len(raw) < 14 || !bytes.HasPrefix(raw, []byte("GIF89a")) || raw[len(raw)-1] != 0x3B {
		return nil
	}
	descBytes := truncateUTF8(m.Description, 1020)
	var cmt bytes.Buffer
	cmt.Write([]byte{0x21, 0xFE})
	for i := 0; i < len(descBytes); i += 255 {
		end := min(len(descBytes), i+255)
		part := descBytes[i:end]
		cmt.WriteByte(byte(len(part)))
		cmt.Write(part)
	}
	cmt.WriteByte(0)

	var xmpExt bytes.Buffer
	if includeXMP {
		xmpBytes := BuildXMPBytes(m)
		xmpExt.WriteString("\x21\xff\x0bXMP DataXMP")
		xmpExt.Write(xmpBytes)
		// Exact Adobe XMP Specification Part 3 GIF magic trailer: 258 bytes (0x01, 255..1, 0x00, 0x00)
		xmpExt.WriteByte(0x01)
		for b := 255; b >= 1; b-- {
			xmpExt.WriteByte(byte(b))
		}
		xmpExt.Write([]byte{0x00, 0x00})
	}

	var out bytes.Buffer
	out.Grow(len(raw) + cmt.Len() + xmpExt.Len())
	out.Write(raw[:len(raw)-1])
	out.Write(cmt.Bytes())
	if includeXMP {
		out.Write(xmpExt.Bytes())
	}
	out.WriteByte(0x3B)

	if err := atomicWriteFile(gifPath, out.Bytes(), 0644); err != nil {
		return err
	}
	_ = os.Chtimes(gifPath, m.DT, m.DT)
	return nil
}

func skipGIFSubBlocks(b []byte, p int) int {
	for p < len(b) {
		sz := int(b[p])
		p++
		if sz == 0 {
			return p
		}
		p += sz
		if p > len(b) {
			return len(b)
		}
	}
	return len(b)
}

func extractGIFMetadataBlocks(raw []byte) (comments []byte, xmpBlock []byte) {
	if len(raw) < 14 || string(raw[:6]) != "GIF89a" {
		return nil, nil
	}
	pos := 13
	if raw[10]&0x80 != 0 {
		gctSize := 3 * (1 << ((raw[10] & 0x07) + 1))
		pos += gctSize
	}
	var xmpMagic [258]byte
	xmpMagic[0] = 0x01
	for i := 0; i < 255; i++ {
		xmpMagic[1+i] = byte(255 - i)
	}
	// xmpMagic[256] = 0x00, xmpMagic[257] = 0x00 (total 258 bytes per Adobe XMP Part 3 spec)
	magicSuffix := xmpMagic[:]

	var cBuf bytes.Buffer
	for pos < len(raw) {
		b := raw[pos]
		switch b {
		case 0x3B:
			return cBuf.Bytes(), xmpBlock
		case 0x2C:
			if pos+10 > len(raw) {
				return cBuf.Bytes(), xmpBlock
			}
			packed := raw[pos+9]
			pos += 10
			if packed&0x80 != 0 {
				lctSize := 3 * (1 << ((packed & 0x07) + 1))
				pos += lctSize
			}
			if pos >= len(raw) {
				return cBuf.Bytes(), xmpBlock
			}
			pos++ // LZW minimum code size
			pos = skipGIFSubBlocks(raw, pos)
		case 0x21:
			if pos+2 >= len(raw) {
				return cBuf.Bytes(), xmpBlock
			}
			label := raw[pos+1]
			if label == 0xFE {
				end := skipGIFSubBlocks(raw, pos+2)
				cBuf.Write(raw[pos:end])
				pos = end
			} else if label == 0xFF && pos+3 < len(raw) {
				blkSz := int(raw[pos+2])
				if blkSz == 11 && pos+14 <= len(raw) && string(raw[pos+3:pos+14]) == "XMP DataXMP" {
					if mIdx := bytes.Index(raw[pos+14:], magicSuffix); mIdx >= 0 {
						end := pos + 14 + mIdx + len(magicSuffix)
						xmpBlock = append([]byte(nil), raw[pos:end]...)
						// Skip legacy stray 0x00 byte if written by older 259-byte trailer bug
						if end < len(raw) && raw[end] == 0x00 {
							end++
						}
						pos = end
						continue
					}
				}
				pos += 3 + blkSz
				pos = skipGIFSubBlocks(raw, pos)
			} else if pos+2 < len(raw) {
				blkSz := int(raw[pos+2])
				pos += 3 + blkSz
				pos = skipGIFSubBlocks(raw, pos)
			} else {
				return cBuf.Bytes(), xmpBlock
			}
		default:
			return cBuf.Bytes(), xmpBlock
		}
	}
	return cBuf.Bytes(), xmpBlock
}

// CopyGIFMetadata copies Comment and XMP DataXMP blocks and timestamps from srcPath into dstPath.
func CopyGIFMetadata(srcPath, dstPath string) error {
	return CopyGIFMetadataWithOptions(srcPath, dstPath, true)
}

func CopyGIFMetadataWithOptions(srcPath, dstPath string, includeXMP bool) error {
	srcSt, err := os.Stat(srcPath)
	if err != nil {
		return err
	}
	srcRaw, err := os.ReadFile(srcPath)
	if err != nil {
		return err
	}
	dstRaw, err := os.ReadFile(dstPath)
	if err != nil {
		return err
	}
	if len(dstRaw) < 14 || !bytes.HasPrefix(dstRaw, []byte("GIF89a")) || dstRaw[len(dstRaw)-1] != 0x3B {
		return nil
	}
	comments, xmpBlock := extractGIFMetadataBlocks(srcRaw)
	if len(comments) == 0 && (!includeXMP || len(xmpBlock) == 0) {
		_ = os.Chtimes(dstPath, srcSt.ModTime(), srcSt.ModTime())
		return nil
	}
	hasDstXMP := bytes.Contains(dstRaw, []byte("XMP DataXMP"))
	var out bytes.Buffer
	out.Grow(len(dstRaw) + len(comments) + len(xmpBlock))
	out.Write(dstRaw[:len(dstRaw)-1])
	if len(comments) > 0 && !bytes.Contains(dstRaw, comments) {
		out.Write(comments)
	}
	if includeXMP && len(xmpBlock) > 0 && !hasDstXMP {
		out.Write(xmpBlock)
	}
	out.WriteByte(0x3B)

	if err := atomicWriteFile(dstPath, out.Bytes(), 0644); err != nil {
		return err
	}
	_ = os.Chtimes(dstPath, srcSt.ModTime(), srcSt.ModTime())
	return nil
}

func EmbedMetadataOnFile(filePath, ext string, m StillMetadata) error {
	unlock := lockFilePath(filePath)
	defer unlock()

	if strings.EqualFold(strings.TrimPrefix(ext, "."), "gif") {
		return embedGIFMetadataWithOptionsUnlocked(filePath, m, true)
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}
	var out []byte
	switch strings.ToLower(strings.TrimPrefix(ext, ".")) {
	case "png":
		out = EmbedPNGMetadata(raw, m)
	case "jpg", "jpeg":
		out = EmbedJPEGMetadata(raw, m)
	case "webp":
		out = EmbedWebPMetadata(raw, m)
	default:
		return nil
	}
	if len(out) == 0 {
		return fmt.Errorf("empty metadata output for %s", filePath)
	}
	if err := atomicWriteFile(filePath, out, 0644); err != nil {
		return err
	}
	_ = os.Chtimes(filePath, m.DT, m.DT)
	return nil
}

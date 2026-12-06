package main

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"math"
	"math/bits"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type SakugaPost struct {
	ID         int      `json:"id"`
	Tags       string   `json:"tags"`
	Source     string   `json:"source"`
	PreviewURL string   `json:"preview_url"`
	FileURL    string   `json:"file_url"`
	Score      int      `json:"score"`
	Artists    []string `json:"artists,omitempty"`
}

type SakugaMatch struct {
	PostID      int      `json:"postId"`
	PostURL     string   `json:"postUrl"`
	Source      string   `json:"source"`
	Artists     []string `json:"artists"`
	HammingDist int      `json:"hammingDist"`
	Similarity  float64  `json:"similarity"`
	Tags        []string `json:"tags"`
}

type SakugaAnimatorEstimate struct {
	Name       string  `json:"name"`
	Confidence float64 `json:"confidence"`
	Source     string  `json:"source"` // "sakugabooru_match" | "vlm_motion"
	Reason     string  `json:"reason,omitempty"`
}

type SakugaAnalysisResult struct {
	Program             string                   `json:"program"`
	Episode             string                   `json:"episode"`
	CopyrightTag        string                   `json:"copyrightTag,omitempty"`
	CutStart            float64                  `json:"cutStart"`
	CutEnd              float64                  `json:"cutEnd"`
	FrameCount          int                      `json:"frameCount"`
	Matches             []SakugaMatch            `json:"matches"`
	Animators           []SakugaAnimatorEstimate `json:"animators"`
	EpisodeKeyAnimators []string                 `json:"episodeKeyAnimators,omitempty"`
	StyleSummary        string                   `json:"styleSummary"`
	Tags                []string                 `json:"tags"`
	ElapsedSec          float64                  `json:"elapsedSec"`
}

var (
	sakugaTagTypeMu sync.Mutex
	sakugaTagTypes  = make(map[string]int) // tag -> Moebooru type (1=artist, 3=copyright)
	reEpisodeDigits = regexp.MustCompile(`\d+`)
)

// ComputeDHash64 computes a 64-bit horizontal difference perceptual hash (9x8 grayscale grid).
func ComputeDHash64(im image.Image) uint64 {
	if im == nil {
		return 0
	}
	b := im.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return 0
	}
	var gray [8][9]uint32
	for y := 0; y < 8; y++ {
		sy := b.Min.Y + (y*h)/8 + h/16
		if sy >= b.Max.Y {
			sy = b.Max.Y - 1
		}
		for x := 0; x < 9; x++ {
			sx := b.Min.X + (x*w)/9 + w/18
			if sx >= b.Max.X {
				sx = b.Max.X - 1
			}
			r, g, bl, _ := im.At(sx, sy).RGBA()
			gray[y][x] = (r*299 + g*587 + bl*114) / 1000
		}
	}
	var hash uint64
	var bit uint
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			if gray[y][x] > gray[y][x+1] {
				hash |= 1 << bit
			}
			bit++
		}
	}
	return hash
}

func dHashHamming(a, b uint64) int {
	return bits.OnesCount64(a ^ b)
}

// BuildMotionContactSheet composes up to 6 sequential cut frames into a 3x2 numbered JPEG sheet
// so a local VLM can inspect animation timing, smears, effects, and camera motion in one pass.
func BuildMotionContactSheet(frames []image.Image) ([]byte, error) {
	if len(frames) == 0 {
		return nil, fmt.Errorf("no frames provided")
	}
	if len(frames) > 6 {
		frames = frames[:6]
	}
	cols := 3
	if len(frames) < 3 {
		cols = len(frames)
	}
	rows := (len(frames) + cols - 1) / cols
	cellW, cellH := 384, 216
	gap := 6
	sheetW := cols*cellW + (cols+1)*gap
	sheetH := rows*cellH + (rows+1)*gap

	sheet := image.NewRGBA(image.Rect(0, 0, sheetW, sheetH))
	draw.Draw(sheet, sheet.Bounds(), &image.Uniform{C: color.RGBA{R: 12, G: 14, B: 18, A: 255}}, image.Point{}, draw.Src)

	for i, fr := range frames {
		if fr == nil {
			continue
		}
		r := i / cols
		c := i % cols
		x0 := gap + c*(cellW+gap)
		y0 := gap + r*(cellH+gap)
		thumb := resizePortraitCover(fr, cellW, cellH)
		draw.Draw(sheet, image.Rect(x0, y0, x0+cellW, y0+cellH), thumb, image.Point{}, draw.Src)
		drawNumberBadge(sheet, x0+6, y0+6, i+1)
	}

	var out bytes.Buffer
	if err := jpeg.Encode(&out, sheet, &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func sakugaCacheDir() string {
	castCacheMu.Lock()
	base := castCacheDir
	castCacheMu.Unlock()
	if base == "" {
		base = filepath.Join(os.TempDir(), "tvt_cast_cache")
	}
	dir := filepath.Join(base, "sakuga")
	_ = os.MkdirAll(dir, 0755)
	return dir
}

func fetchAniListRomajiEnglishTitles(client *http.Client, query string) []string {
	gql := `query ($search: String) {
  Page(page: 1, perPage: 2) {
    media(search: $search, type: ANIME, sort: [SEARCH_MATCH, POPULARITY_DESC]) {
      title { romaji english native }
    }
  }
}`
	payload, _ := json.Marshal(map[string]any{
		"query":     gql,
		"variables": map[string]any{"search": query},
	})
	req, err := http.NewRequest("POST", "https://graphql.anilist.co", bytes.NewReader(payload))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "TVTClipStudio/1.0 (local-metadata-tagger)")
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	var parsed struct {
		Data struct {
			Page struct {
				Media []struct {
					Title struct {
						Romaji  string `json:"romaji"`
						English string `json:"english"`
						Native  string `json:"native"`
					} `json:"title"`
				} `json:"media"`
			} `json:"page"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !seen[strings.ToLower(s)] {
			seen[strings.ToLower(s)] = true
			out = append(out, s)
		}
	}
	for _, m := range parsed.Data.Page.Media {
		add(m.Title.Romaji)
		add(m.Title.English)
	}
	return out
}

func toBooruTagSlug(title string) string {
	s := strings.ToLower(strings.TrimSpace(title))
	var b strings.Builder
	prevUnderscore := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevUnderscore = false
		} else if !prevUnderscore && b.Len() > 0 {
			b.WriteByte('_')
			prevUnderscore = true
		}
	}
	return strings.Trim(b.String(), "_")
}

func lookupSakugabooruCopyrightTag(client *http.Client, program string) string {
	titles := fetchAniListRomajiEnglishTitles(client, program)
	if len(titles) == 0 {
		titles = []string{program}
	}
	for _, t := range titles {
		slug := toBooruTagSlug(t)
		if len(slug) < 3 {
			continue
		}
		// Try full slug first, then first 2-3 words wildcard
		queries := []string{slug}
		parts := strings.Split(slug, "_")
		if len(parts) > 2 {
			queries = append(queries, strings.Join(parts[:2], "_")+"*")
		}
		for _, q := range queries {
			u := "https://www.sakugabooru.com/tag.json?limit=8&order=count&name=" + url.QueryEscape(q)
			var tags []struct {
				Name  string `json:"name"`
				Count int    `json:"count"`
				Type  int    `json:"type"`
			}
			if err := httpGetJSON(client, u, &tags); err == nil {
				for _, tg := range tags {
					if tg.Type == 3 && tg.Count > 0 {
						return tg.Name
					}
				}
			}
		}
	}
	return ""
}

func resolveSakugabooruArtistTags(client *http.Client, tagList []string) []string {
	var artists []string
	var unknown []string
	// Common non-artist general tags to skip immediately
	skip := map[string]bool{
		"presumed": true, "effects": true, "smoke": true, "fire": true, "explosions": true,
		"fighting": true, "character_acting": true, "hair": true, "fabric": true, "liquid": true,
		"smear": true, "impact_frames": true, "background_animation": true, "camera_movement": true,
		"debris": true, "lightning": true, "sparks": true, "wind": true, "water": true,
		"running": true, "creatures": true, "animals": true, "mecha": true, "cgi": true,
		"artist_unknown": true, "uncredited": true, "opening": true, "ending": true,
		"animated": true, "production_materials": true, "genga": true, "kagenashi": true,
	}
	sakugaTagTypeMu.Lock()
	for _, tg := range tagList {
		tg = strings.TrimSpace(tg)
		if tg == "" || skip[tg] {
			continue
		}
		if tp, ok := sakugaTagTypes[tg]; ok {
			if tp == 1 {
				artists = append(artists, tg)
			}
		} else {
			unknown = append(unknown, tg)
		}
	}
	sakugaTagTypeMu.Unlock()

	if len(unknown) > 12 {
		unknown = unknown[:12]
	}
	for _, tg := range unknown {
		u := "https://www.sakugabooru.com/tag.json?limit=5&name=" + url.QueryEscape(tg)
		var res []struct {
			Name string `json:"name"`
			Type int    `json:"type"`
		}
		tp := 0
		if err := httpGetJSON(client, u, &res); err == nil {
			for _, r := range res {
				if r.Name == tg {
					tp = r.Type
					break
				}
			}
		}
		sakugaTagTypeMu.Lock()
		sakugaTagTypes[tg] = tp
		sakugaTagTypeMu.Unlock()
		if tp == 1 {
			artists = append(artists, tg)
		}
	}
	return artists
}

func formatBooruArtistName(tag string) string {
	parts := strings.Split(strings.TrimSpace(tag), "_")
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

func fetchSakugabooruPosts(client *http.Client, copyrightTag string) []SakugaPost {
	if copyrightTag == "" {
		return nil
	}
	cacheFile := filepath.Join(sakugaCacheDir(), copyrightTag+"_posts.json")
	if st, err := os.Stat(cacheFile); err == nil && time.Since(st.ModTime()) < 6*time.Hour {
		if raw, err := os.ReadFile(cacheFile); err == nil {
			var cached []SakugaPost
			if json.Unmarshal(raw, &cached) == nil && len(cached) > 0 {
				return cached
			}
		}
	}
	u := "https://www.sakugabooru.com/post.json?limit=60&tags=" + url.QueryEscape(copyrightTag)
	var posts []SakugaPost
	if err := httpGetJSON(client, u, &posts); err != nil || len(posts) == 0 {
		return nil
	}
	if b, err := json.Marshal(posts); err == nil {
		_ = os.WriteFile(cacheFile, b, 0644)
	}
	return posts
}

func episodeMatchesSource(episode, source string) bool {
	epNum := reEpisodeDigits.FindString(episode)
	if epNum == "" || strings.TrimSpace(source) == "" {
		return false
	}
	srcNums := reEpisodeDigits.FindAllString(source, -1)
	for _, n := range srcNums {
		if strings.TrimLeft(n, "0") == strings.TrimLeft(epNum, "0") {
			return true
		}
	}
	return false
}

// MatchSakugabooruByDHash downloads preview thumbnails for candidate Sakugabooru posts (prioritizing
// matching episode numbers) and compares 64-bit dHash Hamming distance against the cut's keyframes.
func MatchSakugabooruByDHash(client *http.Client, copyrightTag, episode string, frameHashes []uint64) ([]SakugaMatch, []string) {
	posts := fetchSakugabooruPosts(client, copyrightTag)
	if len(posts) == 0 {
		return nil, nil
	}

	// Prioritize posts from the matching episode
	var epPosts, otherPosts []SakugaPost
	for _, p := range posts {
		if episodeMatchesSource(episode, p.Source) {
			epPosts = append(epPosts, p)
		} else {
			otherPosts = append(otherPosts, p)
		}
	}
	ordered := append(epPosts, otherPosts...)
	if len(ordered) > 28 {
		ordered = ordered[:28]
	}

	type hashRes struct {
		post SakugaPost
		dist int
	}
	results := make([]hashRes, len(ordered))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, p := range ordered {
		results[i] = hashRes{post: p, dist: 64}
		if p.PreviewURL == "" {
			continue
		}
		wg.Add(1)
		go func(idx int, post SakugaPost) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			sum := sha1.Sum([]byte(post.PreviewURL))
			localThumb := filepath.Join(sakugaCacheDir(), "prev_"+hex.EncodeToString(sum[:8])+".jpg")
			var raw []byte
			if b, err := os.ReadFile(localThumb); err == nil && len(b) > 200 {
				raw = b
			} else {
				req, err := http.NewRequest("GET", post.PreviewURL, nil)
				if err != nil {
					return
				}
				req.Header.Set("User-Agent", "TVTClipStudio/1.0 (local-metadata-tagger)")
				resp, err := client.Do(req)
				if err != nil {
					return
				}
				defer resp.Body.Close()
				if resp.StatusCode < 200 || resp.StatusCode >= 300 {
					return
				}
				raw, _ = io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
				if len(raw) > 200 {
					_ = os.WriteFile(localThumb, raw, 0644)
				}
			}
			im, _, err := image.Decode(bytes.NewReader(raw))
			if err != nil {
				return
			}
			ph := ComputeDHash64(im)
			best := 64
			for _, fh := range frameHashes {
				if d := dHashHamming(ph, fh); d < best {
					best = d
				}
			}
			results[idx].dist = best
		}(i, p)
	}
	wg.Wait()

	sort.Slice(results, func(i, j int) bool { return results[i].dist < results[j].dist })

	// Collect unique episode/show artist names for VLM candidate context
	artistSet := make(map[string]bool)
	var artistList []string
	var matches []SakugaMatch

	for i, r := range results {
		rawTags := strings.Fields(r.post.Tags)
		if r.dist <= 16 && len(matches) < 3 {
			artists := resolveSakugabooruArtistTags(client, rawTags)
			pretty := make([]string, 0, len(artists))
			for _, a := range artists {
				pa := formatBooruArtistName(a)
				pretty = append(pretty, pa)
				if !artistSet[pa] {
					artistSet[pa] = true
					artistList = append(artistList, pa)
				}
			}
			sim := math.Round((1.0-float64(r.dist)/64.0)*1000.0) / 10.0
			matches = append(matches, SakugaMatch{
				PostID:      r.post.ID,
				PostURL:     fmt.Sprintf("https://www.sakugabooru.com/post/show/%d", r.post.ID),
				Source:      r.post.Source,
				Artists:     pretty,
				HammingDist: r.dist,
				Similarity:  sim,
				Tags:        rawTags,
			})
		} else if i < 10 && episodeMatchesSource(episode, r.post.Source) {
			for _, a := range resolveSakugabooruArtistTags(client, rawTags) {
				pa := formatBooruArtistName(a)
				if !artistSet[pa] {
					artistSet[pa] = true
					artistList = append(artistList, pa)
				}
			}
		}
	}
	return matches, artistList
}

// AnalyzeSakugaCut inspects a cut's keyframes using Sakugabooru perceptual hash matching
// plus a 3x2 motion contact sheet sent to the local VLM for animation style & animator estimation.
func (m *LocalAIManager) AnalyzeSakugaCut(frames []image.Image, channel, event string, cutStart, cutEnd float64) (SakugaAnalysisResult, error) {
	t0 := time.Now()
	prog, ep := ParseProgramAndEpisode(event, channel)
	if prog == "" {
		prog = strings.TrimSpace(event)
	}
	res := SakugaAnalysisResult{
		Program:    prog,
		Episode:    ep,
		CutStart:   math.Round(cutStart*1000) / 1000,
		CutEnd:     math.Round(cutEnd*1000) / 1000,
		FrameCount: len(frames),
	}
	if len(frames) == 0 {
		return res, fmt.Errorf("分析対象のフレームが空です")
	}

	frameHashes := make([]uint64, 0, len(frames))
	for _, fr := range frames {
		if fr != nil {
			frameHashes = append(frameHashes, ComputeDHash64(fr))
		}
	}

	client := &http.Client{Timeout: 8 * time.Second}
	if prog != "" {
		if cpTag := lookupSakugabooruCopyrightTag(client, prog); cpTag != "" {
			res.CopyrightTag = cpTag
			matches, epArtists := MatchSakugabooruByDHash(client, cpTag, ep, frameHashes)
			res.Matches = matches
			res.EpisodeKeyAnimators = epArtists
			for _, mt := range matches {
				if mt.HammingDist <= 12 && len(mt.Artists) > 0 {
					for _, a := range mt.Artists {
						res.Animators = append(res.Animators, SakugaAnimatorEstimate{
							Name:       a,
							Confidence: math.Min(0.98, 0.70+float64(12-mt.HammingDist)*0.025),
							Source:     "sakugabooru_match",
							Reason:     fmt.Sprintf("Sakugabooru #%d とフレーム一致 (類似度 %.1f%%)", mt.PostID, mt.Similarity),
						})
					}
				}
			}
		}
	}

	// Build 3x2 motion contact sheet and ask local VLM for animation technique & style analysis
	if m != nil {
		sheetBytes, sErr := BuildMotionContactSheet(frames)
		if sErr == nil && len(sheetBytes) > 500 {
			m.inferMu.Lock()
			epURL, modelName, bErr := m.ensureBackend()
			m.inferMu.Unlock()
			if bErr == nil && epURL != "" {
				vlmStyle, vlmTags, vlmAnims := analyzeSakugaSheetWithVLM(epURL, modelName, sheetBytes, prog, ep, res.EpisodeKeyAnimators, res.Matches)
				res.StyleSummary = vlmStyle
				res.Tags = cleanAITags(vlmTags)
				// Append VLM animator estimates only if not already confirmed by Sakugabooru
				seenA := make(map[string]bool)
				for _, a := range res.Animators {
					seenA[strings.ToLower(a.Name)] = true
				}
				for _, va := range vlmAnims {
					if !seenA[strings.ToLower(va.Name)] {
						seenA[strings.ToLower(va.Name)] = true
						res.Animators = append(res.Animators, va)
					}
				}
			}
		}
	}

	// Prefix verified/estimated animator tags into Tags
	var finalTags []string
	seenT := make(map[string]bool)
	addT := func(t string) {
		t = strings.TrimSpace(t)
		if t != "" && !seenT[t] {
			seenT[t] = true
			finalTags = append(finalTags, t)
		}
	}
	for _, a := range res.Animators {
		if a.Confidence >= 0.70 {
			addT("作画:" + a.Name)
		}
	}
	for _, t := range res.Tags {
		addT(t)
	}
	res.Tags = cleanAITags(finalTags)
	res.ElapsedSec = math.Round(time.Since(t0).Seconds()*1000) / 1000
	return res, nil
}

func analyzeSakugaSheetWithVLM(ep, modelName string, sheetBytes []byte, program, episode string, epArtists []string, matches []SakugaMatch) (string, []string, []SakugaAnimatorEstimate) {
	sheetURI := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(sheetBytes)
	var b strings.Builder
	b.WriteString(fmt.Sprintf("この画像はアニメ『%s %s』の選択カットから時系列（1〜6番）に抽出した連続フレームシートです。", program, episode))
	b.WriteString("\n作画・アニメーション技術（動きの緩急・エフェクト・煙/炎・カメラワーク・芝居・崩し・影付け等）を簡潔に分析してください。")
	if len(matches) > 0 {
		b.WriteString("\nSakugabooru視覚一致候補:")
		for _, mt := range matches {
			b.WriteString(fmt.Sprintf("\n- Post #%d (類似度%.1f%%) 原画候補: %s", mt.PostID, mt.Similarity, strings.Join(mt.Artists, ", ")))
		}
	}
	if len(epArtists) > 0 {
		b.WriteString("\nこの作品・話数の既知原画マン候補: " + strings.Join(epArtists, ", "))
	}
	b.WriteString("\n\n重要: 原画マンの断定はSakugabooru一致または明確な作風一致がある場合のみ行い、不明な場合は animators を空配列にしてください。\n" +
		`必ず有効なJSONのみ返してください: {"styleSummary":"作画・動きの特徴を40〜110文字の日本語で解説","tags":["アクション作画","エフェクト作画","芝居作画","カメラワーク"等の検索タグ3〜6個],"animators":[{"name":"候補内の原画マン名","confidence":0.75,"reason":"根拠"}]}`)

	reqBody := map[string]any{
		"model": modelName,
		"messages": []map[string]any{
			{
				"role":    "system",
				"content": "You are an expert Japanese anime sakuga (key animation) analyst. Never hallucinate animator names outside provided candidates. Output strict valid JSON only.",
			},
			{
				"role": "user",
				"content": []map[string]any{
					{"type": "text", "text": b.String()},
					{"type": "image_url", "image_url": map[string]any{"url": sheetURI}},
				},
			},
		},
		"temperature": 0.2,
		"max_tokens":  320,
		"chat_template_kwargs": map[string]any{
			"enable_thinking": false,
		},
	}
	reqBytes, _ := json.Marshal(reqBody)
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Post(ep+"/chat/completions", "application/json", bytes.NewReader(reqBytes))
	if err != nil {
		return "", nil, nil
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", nil, nil
	}
	var chatResp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBytes, &chatResp); err != nil || len(chatResp.Choices) == 0 {
		return "", nil, nil
	}
	clean := strings.TrimSpace(reThinkTag.ReplaceAllString(chatResp.Choices[0].Message.Content, ""))
	if mm := reCodeFence.FindStringSubmatch(clean); len(mm) == 2 {
		clean = strings.TrimSpace(mm[1])
	}
	if i0, i1 := strings.IndexByte(clean, '{'), strings.LastIndexByte(clean, '}'); i0 >= 0 && i1 > i0 {
		clean = clean[i0 : i1+1]
	}
	var parsed struct {
		StyleSummary string   `json:"styleSummary"`
		Tags         []string `json:"tags"`
		Animators    []struct {
			Name       string  `json:"name"`
			Confidence float64 `json:"confidence"`
			Reason     string  `json:"reason"`
		} `json:"animators"`
	}
	if err := json.Unmarshal([]byte(clean), &parsed); err != nil {
		return "", nil, nil
	}
	var anims []SakugaAnimatorEstimate
	for _, a := range parsed.Animators {
		if a.Confidence >= 0.60 && strings.TrimSpace(a.Name) != "" {
			anims = append(anims, SakugaAnimatorEstimate{
				Name:       strings.TrimSpace(a.Name),
				Confidence: a.Confidence,
				Source:     "vlm_motion",
				Reason:     strings.TrimSpace(a.Reason),
			})
		}
	}
	return strings.TrimSpace(parsed.StyleSummary), parsed.Tags, anims
}

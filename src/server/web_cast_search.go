package main

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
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

type CastCandidate struct {
	Name         string   `json:"name"`
	Reading      string   `json:"reading,omitempty"`
	Group        string   `json:"group,omitempty"`
	Role         string   `json:"role,omitempty"`
	Traits       string   `json:"traits,omitempty"`
	VisualTags   []string `json:"visualTags,omitempty"`
	ImageURL     string   `json:"imageUrl,omitempty"`
	PortraitPath string   `json:"portraitPath,omitempty"`
}

type ProgramCastContext struct {
	Program    string          `json:"program"`
	Candidates []CastCandidate `json:"candidates"`
	Sources    []string        `json:"sources"`
	FetchedAt  time.Time       `json:"fetchedAt"`
}

var (
	castCacheMu  sync.Mutex
	castCache    = make(map[string]ProgramCastContext)
	castCacheDir string
)

// SetCastCacheDataDir configures persistent disk caching under <dataDir>/cast_cache.
func SetCastCacheDataDir(dataDir string) {
	if strings.TrimSpace(dataDir) == "" {
		return
	}
	dir := filepath.Join(filepath.Clean(dataDir), "cast_cache")
	_ = os.MkdirAll(dir, 0755)
	castCacheMu.Lock()
	castCacheDir = dir
	castCacheMu.Unlock()
}

// SetCastCacheDir configures persistent disk caching under <baseDir>/Data/cast_cache.
func SetCastCacheDir(baseDir string) {
	if strings.TrimSpace(baseDir) == "" {
		return
	}
	SetCastCacheDataDir(filepath.Join(baseDir, "Data"))
}

var (
	reWikiHeading   = regexp.MustCompile(`(?m)^(={2,5})\s*([^=\n]+?)\s*={2,5}\s*$`)
	reCharLine      = regexp.MustCompile(`(?m)^[;:\*・●■\-]?\s*([^\n（(【\[:：]{1,22})(?:[（(]([^）)]{1,40})[）)])?(?:\s*[:：]\s*|\s*声\s*[-ー−:：]\s*|\n)([^\n]{0,160})`)
	reStripBrackets = regexp.MustCompile(`[\[\(（【][^\]\)）】]*[\]\)）】]`)
	reWikiSeeAlso   = regexp.MustCompile(`詳細は[「『]([^」』§#]+)`)
	reReadingParen  = regexp.MustCompile(`[（(]([ァ-ヶー・ぁ-ん\s]{2,24})[）)]`)
)

// visualTraitGroup maps a canonical visual attribute key to Japanese keywords
// found in both VLM scene captions and Wikipedia character descriptions.
type visualTraitGroup struct {
	Key      string
	Weight   int
	Keywords []string
}

var visualTraitGroups = []visualTraitGroup{
	{Key: "glasses", Weight: 28, Keywords: []string{"眼鏡", "メガネ", "めがね", "丸眼鏡", "モノクル", "片眼鏡", "サングラス"}},
	{Key: "black_hair", Weight: 14, Keywords: []string{"黒髪", "黒い髪", "黒の髪", "暗髪"}},
	{Key: "green_hair", Weight: 18, Keywords: []string{"緑髪", "緑の髪", "深緑の髪", "青緑の髪"}},
	{Key: "red_hair", Weight: 18, Keywords: []string{"赤髪", "赤い髪", "紅髪", "赤毛"}},
	{Key: "blonde_hair", Weight: 18, Keywords: []string{"金髪", "金色", "ブロンド", "黄髪"}},
	{Key: "silver_hair", Weight: 18, Keywords: []string{"銀髪", "白髪", "白い髪", "灰髪"}},
	{Key: "blue_hair", Weight: 18, Keywords: []string{"青髪", "青い髪", "紺髪", "水色の髪"}},
	{Key: "purple_hair", Weight: 18, Keywords: []string{"紫髪", "紫の髪", "紫紺"}},
	{Key: "pink_hair", Weight: 18, Keywords: []string{"ピンクの髪", "桃色の髪", "桜色の髪"}},
	{Key: "brown_hair", Weight: 12, Keywords: []string{"茶髪", "茶色の髪", "栗毛"}},
	{Key: "headwear", Weight: 14, Keywords: []string{"帽子", "頭巾", "冠", "ヘアバンド", "バンダナ", "フード", "かんざし", "簪", "リボン", "髪飾り"}},
	{Key: "beard", Weight: 20, Keywords: []string{"髭", "ヒゲ", "ひげ", "あごひげ", "口ひげ"}},
	{Key: "freckles", Weight: 22, Keywords: []string{"そばかす", "ソバカス", "雀斑"}},
	{Key: "scar", Weight: 18, Keywords: []string{"傷跡", "傷", "眼帯", "包帯"}},
	{Key: "ponytail", Weight: 10, Keywords: []string{"ポニーテール", "結び髪", "お団子", "三つ編み", "ツインテール", "長髪", "ロングヘア"}},
	{Key: "short_hair", Weight: 8, Keywords: []string{"短髪", "ショートヘア", "坊主"}},
	{Key: "male", Weight: 8, Keywords: []string{"男性", "男", "青年", "少年", "男子", "おじさん", "老人", "兄", "弟", "父"}},
	{Key: "female", Weight: 8, Keywords: []string{"女性", "女", "少女", "女子", "姫", "姉", "妹", "母", "老婆", "娘"}},
	{Key: "petite", Weight: 8, Keywords: []string{"小柄", "背が低い", "低身長", "幼い", "童顔"}},
	{Key: "tall", Weight: 8, Keywords: []string{"長身", "背が高い", "大柄", "偉丈夫"}},
	{Key: "red_outfit", Weight: 6, Keywords: []string{"赤い服", "赤色", "紅", "赤の衣装"}},
	{Key: "blue_outfit", Weight: 6, Keywords: []string{"青い服", "青色", "紺色"}},
	{Key: "green_outfit", Weight: 6, Keywords: []string{"緑の服", "緑色"}},
	{Key: "black_outfit", Weight: 6, Keywords: []string{"黒い服", "黒装束", "黒衣"}},
	{Key: "white_outfit", Weight: 6, Keywords: []string{"白い服", "白衣", "白色"}},
}

func extractVisualTraitKeys(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var keys []string
	for _, grp := range visualTraitGroups {
		for _, kw := range grp.Keywords {
			if strings.Contains(text, kw) {
				keys = append(keys, grp.Key)
				break
			}
		}
	}
	return keys
}

func cleanProgramQuery(program, event string) string {
	q := strings.TrimSpace(program)
	if q == "" {
		q = strings.TrimSpace(event)
	}
	q = reStripBrackets.ReplaceAllString(q, " ")
	q = strings.Join(strings.Fields(q), " ")
	if len([]rune(q)) > 48 {
		q = string([]rune(q)[:48])
	}
	return strings.TrimSpace(q)
}

func castDiskCachePath(cacheKey string) string {
	castCacheMu.Lock()
	dir := castCacheDir
	castCacheMu.Unlock()
	if dir == "" {
		return ""
	}
	sum := sha1.Sum([]byte(cacheKey))
	return filepath.Join(dir, hex.EncodeToString(sum[:8])+".json")
}

func loadCastFromDisk(cacheKey string) (ProgramCastContext, bool) {
	p := castDiskCachePath(cacheKey)
	if p == "" {
		return ProgramCastContext{}, false
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return ProgramCastContext{}, false
	}
	var ctx ProgramCastContext
	if err := json.Unmarshal(raw, &ctx); err != nil {
		return ProgramCastContext{}, false
	}
	if len(ctx.Candidates) == 0 || time.Since(ctx.FetchedAt) > 7*24*time.Hour {
		return ProgramCastContext{}, false
	}
	return ctx, true
}

func saveCastToDisk(cacheKey string, ctx ProgramCastContext) {
	p := castDiskCachePath(cacheKey)
	if p == "" || len(ctx.Candidates) == 0 {
		return
	}
	if b, err := json.MarshalIndent(ctx, "", "  "); err == nil {
		_ = os.WriteFile(p, b, 0644)
	}
}

// SearchProgramCastContext searches Japanese Wikipedia (with persistent 7-day disk cache)
// for full character/cast names, readings, and visual descriptions for a broadcast program title.
func SearchProgramCastContext(programTitle, event string) ProgramCastContext {
	q := cleanProgramQuery(programTitle, event)
	if q == "" {
		return ProgramCastContext{}
	}
	cacheKey := strings.ToLower(q)
	castCacheMu.Lock()
	if cached, ok := castCache[cacheKey]; ok && time.Since(cached.FetchedAt) < 24*time.Hour && len(cached.Candidates) > 0 {
		castCacheMu.Unlock()
		return cached
	}
	castCacheMu.Unlock()

	if diskCtx, ok := loadCastFromDisk(cacheKey); ok {
		castCacheMu.Lock()
		castCache[cacheKey] = diskCtx
		castCacheMu.Unlock()
		return diskCtx
	}

	ctx := ProgramCastContext{
		Program:   q,
		FetchedAt: time.Now(),
	}

	client := &http.Client{Timeout: 8 * time.Second}
	seenName := make(map[string]bool)
	seenPage := make(map[string]bool)
	addFromPage := func(pageTitle, pageURL string) string {
		if pageTitle == "" || seenPage[pageTitle] {
			return ""
		}
		seenPage[pageTitle] = true
		extract := fetchJaWikipediaExtract(client, pageTitle)
		if extract == "" {
			return ""
		}
		cands := extractCastCandidatesFromWikiText(extract)
		added := 0
		for _, c := range cands {
			if !seenName[c.Name] {
				seenName[c.Name] = true
				ctx.Candidates = append(ctx.Candidates, c)
				added++
			}
		}
		if added > 0 && pageURL != "" {
			ctx.Sources = append(ctx.Sources, pageURL)
		}
		return extract
	}

	title, pageURL := searchJaWikipediaTitle(client, q)
	if title != "" {
		ext := addFromPage(title, pageURL)
		// Follow "詳細は「〇〇の登場人物」を参照" or "詳細は「〇〇」を参照" links when main page delegates cast list
		if ext != "" {
			for _, m := range reWikiSeeAlso.FindAllStringSubmatch(ext, 4) {
				refTitle := strings.TrimSpace(m[1])
				if refTitle != "" && !seenPage[refTitle] &&
					(strings.Contains(refTitle, "登場人物") || strings.Contains(refTitle, q)) {
					refURL := "https://ja.wikipedia.org/wiki/" + url.PathEscape(strings.ReplaceAll(refTitle, " ", "_"))
					addFromPage(refTitle, refURL)
				}
			}
		}
	}

	// If still few candidates (e.g., anime subpage or dedicated character list page), search explicitly
	if len(ctx.Candidates) < 6 {
		if subTitle, subURL := searchJaWikipediaTitle(client, q+" 登場人物"); subTitle != "" && !seenPage[subTitle] {
			addFromPage(subTitle, subURL)
		}
	}

	// Enrich with AniList GraphQL official character portraits (free public API, no key required)
	if aniCands, aniURL := fetchAniListCharacters(client, q); len(aniCands) > 0 {
		mergeAniListCandidates(&ctx, aniCands, seenName)
		if aniURL != "" {
			ctx.Sources = append(ctx.Sources, aniURL)
		}
	}

	castCacheMu.Lock()
	castCache[cacheKey] = ctx
	castCacheMu.Unlock()
	if len(ctx.Candidates) > 0 {
		saveCastToDisk(cacheKey, ctx)
		logMsg("[web-cast] Loaded %d cast candidates for %q (%d sources)", len(ctx.Candidates), q, len(ctx.Sources))
	}
	return ctx
}

func normalizeCastKey(name string) string {
	s := strings.TrimSpace(name)
	s = strings.ReplaceAll(s, " ", "")
	s = strings.ReplaceAll(s, "　", "")
	s = strings.ReplaceAll(s, "・", "")
	return strings.ToLower(s)
}

func fetchAniListCharacters(client *http.Client, query string) ([]CastCandidate, string) {
	gql := `query ($search: String) {
  Page(page: 1, perPage: 3) {
    media(search: $search, type: ANIME, sort: [SEARCH_MATCH, POPULARITY_DESC]) {
      id
      siteUrl
      title { native romaji }
      characters(page: 1, perPage: 50, sort: [ROLE, FAVOURITES_DESC]) {
        edges {
          role
          node {
            name { native full }
            image { large medium }
            description(asHtml: false)
          }
        }
      }
    }
  }
}`
	payload, _ := json.Marshal(map[string]any{
		"query":     gql,
		"variables": map[string]any{"search": query},
	})
	req, err := http.NewRequest("POST", "https://graphql.anilist.co", bytes.NewReader(payload))
	if err != nil {
		return nil, ""
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "TVTClipStudio/1.0 (local-metadata-tagger)")
	resp, err := client.Do(req)
	if err != nil {
		return nil, ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, ""
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, ""
	}
	var parsed struct {
		Data struct {
			Page struct {
				Media []struct {
					ID      int    `json:"id"`
					SiteURL string `json:"siteUrl"`
					Title   struct {
						Native string `json:"native"`
						Romaji string `json:"romaji"`
					} `json:"title"`
					Characters struct {
						Edges []struct {
							Role string `json:"role"`
							Node struct {
								Name struct {
									Native string `json:"native"`
									Full   string `json:"full"`
								} `json:"name"`
								Image struct {
									Large  string `json:"large"`
									Medium string `json:"medium"`
								} `json:"image"`
								Description string `json:"description"`
							} `json:"node"`
						} `json:"edges"`
					} `json:"characters"`
				} `json:"media"`
			} `json:"page"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Data.Page.Media) == 0 {
		return nil, ""
	}

	qNorm := normalizeCastKey(query)
	var out []CastCandidate
	seen := make(map[string]bool)
	siteURL := ""
	for mIdx, med := range parsed.Data.Page.Media {
		natNorm := normalizeCastKey(med.Title.Native)
		// Only merge media entries that belong to the same franchise (skip unrelated search hits)
		if mIdx > 0 && qNorm != "" && natNorm != "" && !strings.Contains(natNorm, qNorm) && !strings.Contains(qNorm, natNorm) {
			continue
		}
		if siteURL == "" {
			siteURL = med.SiteURL
		}
		for _, ed := range med.Characters.Edges {
			name := strings.TrimSpace(ed.Node.Name.Native)
			if name == "" {
				name = strings.TrimSpace(ed.Node.Name.Full)
			}
			if name == "" {
				continue
			}
			key := normalizeCastKey(name)
			if seen[key] {
				continue
			}
			imgURL := strings.TrimSpace(ed.Node.Image.Large)
			if imgURL == "" {
				imgURL = strings.TrimSpace(ed.Node.Image.Medium)
			}
			if strings.Contains(imgURL, "default.jpg") {
				imgURL = ""
			}
			desc := strings.Join(strings.Fields(ed.Node.Description), " ")
			if r := []rune(desc); len(r) > 160 {
				desc = string(r[:160])
			}
			seen[key] = true
			out = append(out, CastCandidate{
				Name:     name,
				Role:     ed.Role,
				Traits:   desc,
				ImageURL: imgURL,
			})
		}
	}
	return out, siteURL
}

func mergeAniListCandidates(ctx *ProgramCastContext, ani []CastCandidate, seenName map[string]bool) {
	idxByNorm := make(map[string]int, len(ctx.Candidates))
	for i, c := range ctx.Candidates {
		idxByNorm[normalizeCastKey(c.Name)] = i
	}
	for _, ac := range ani {
		ak := normalizeCastKey(ac.Name)
		matchedIdx := -1
		if idx, ok := idxByNorm[ak]; ok {
			matchedIdx = idx
		} else if len([]rune(ak)) >= 2 {
			// Match minor honorific or title suffix variations between sources
			for k, idx := range idxByNorm {
				if strings.HasPrefix(k, ak) || strings.HasPrefix(ak, k) {
					matchedIdx = idx
					break
				}
			}
		}
		if matchedIdx >= 0 {
			if ctx.Candidates[matchedIdx].ImageURL == "" && ac.ImageURL != "" {
				ctx.Candidates[matchedIdx].ImageURL = ac.ImageURL
			}
			if ctx.Candidates[matchedIdx].Role == "" && ac.Role != "" {
				ctx.Candidates[matchedIdx].Role = ac.Role
			}
			continue
		}
		if !seenName[ac.Name] && len(ctx.Candidates) < 180 {
			seenName[ac.Name] = true
			idxByNorm[ak] = len(ctx.Candidates)
			ctx.Candidates = append(ctx.Candidates, ac)
		}
	}
}

func httpGetJSON(client *http.Client, rawURL string, dst any) error {
	req, err := http.NewRequest("GET", rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "TVTClipStudio/1.0 (local-metadata-tagger)")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

func searchJaWikipediaTitle(client *http.Client, query string) (string, string) {
	u := "https://ja.wikipedia.org/w/api.php?action=query&list=search&format=json&srlimit=5&srsearch=" + url.QueryEscape(query)
	var resp struct {
		Query struct {
			Search []struct {
				Title string `json:"title"`
			} `json:"search"`
		} `json:"query"`
	}
	if err := httpGetJSON(client, u, &resp); err != nil || len(resp.Query.Search) == 0 {
		return "", ""
	}
	// Prefer exact match or non-disambiguation / non-attraction page
	best := strings.TrimSpace(resp.Query.Search[0].Title)
	for _, s := range resp.Query.Search {
		t := strings.TrimSpace(s.Title)
		if t == query {
			best = t
			break
		}
	}
	if best == "" {
		return "", ""
	}
	pageURL := "https://ja.wikipedia.org/wiki/" + url.PathEscape(strings.ReplaceAll(best, " ", "_"))
	return best, pageURL
}

func fetchJaWikipediaExtract(client *http.Client, title string) string {
	u := "https://ja.wikipedia.org/w/api.php?action=query&prop=extracts&explaintext=1&format=json&titles=" + url.QueryEscape(title)
	var resp struct {
		Query struct {
			Pages map[string]struct {
				Extract string `json:"extract"`
			} `json:"pages"`
		} `json:"query"`
	}
	if err := httpGetJSON(client, u, &resp); err != nil {
		return ""
	}
	for _, p := range resp.Query.Pages {
		if p.Extract != "" {
			return p.Extract
		}
	}
	return ""
}

func isCastSectionHeading(heading string) bool {
	return strings.Contains(heading, "登場人物") ||
		strings.Contains(heading, "キャラクター") ||
		strings.Contains(heading, "キャスト") ||
		strings.Contains(heading, "出演") ||
		strings.Contains(heading, "メンバー")
}

func extractCastCandidatesFromWikiText(extract string) []CastCandidate {
	type wikiHeading struct {
		start int
		end   int
		level int
		title string
	}
	locs := reWikiHeading.FindAllStringSubmatchIndex(extract, -1)
	var headings []wikiHeading
	for _, loc := range locs {
		eqs := extract[loc[2]:loc[3]]
		title := strings.TrimSpace(extract[loc[4]:loc[5]])
		headings = append(headings, wikiHeading{
			start: loc[0],
			end:   loc[1],
			level: len(eqs),
			title: title,
		})
	}

	// Capture ENTIRE cast section including all nested subsections (===, ====)
	// until the next heading of equal or shallower level (<= h.level).
	var relevantSections []string
	i := 0
	for i < len(headings) {
		h := headings[i]
		if isCastSectionHeading(h.title) {
			secStart := h.end
			secEnd := len(extract)
			nextIdx := i + 1
			for nextIdx < len(headings) {
				if headings[nextIdx].level <= h.level {
					secEnd = headings[nextIdx].start
					break
				}
				nextIdx++
			}
			relevantSections = append(relevantSections, extract[secStart:secEnd])
			i = nextIdx
			continue
		}
		i++
	}
	if len(relevantSections) == 0 {
		// If the page itself is a dedicated "〇〇の登場人物" article, parse entire body
		if strings.Contains(extract, "声 -") || strings.Contains(extract, "声：") {
			relevantSections = append(relevantSections, extract)
		} else {
			return nil
		}
	}

	body := strings.Join(relevantSections, "\n")
	seen := make(map[string]bool)
	var out []CastCandidate
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	curGroup := ""

	const maxCandidates = 150
	for idx := 0; idx < len(lines) && len(out) < maxCandidates; idx++ {
		ln := strings.TrimSpace(lines[idx])
		if ln == "" {
			continue
		}
		if hm := reWikiHeading.FindStringSubmatch(ln); len(hm) == 3 {
			curGroup = strings.TrimSpace(hm[2])
			continue
		}
		if strings.HasPrefix(ln, "主な") || strings.HasPrefix(ln, "詳細は") || strings.HasPrefix(ln, "声の項") {
			continue
		}

		isVoiceLine := strings.Contains(ln, "声 -") || strings.Contains(ln, "声：") ||
			strings.Contains(ln, "演 -") || strings.Contains(ln, "演：")
		isShortNameLine := len([]rune(ln)) >= 1 && len([]rune(ln)) <= 28 && !strings.Contains(ln, "。") && !strings.Contains(ln, "、")
		if !isVoiceLine && !isShortNameLine {
			continue
		}

		// Require a description line right after a short name line so we don't pick up stray notes
		if !isVoiceLine {
			if idx+1 >= len(lines) {
				continue
			}
			nxt := strings.TrimSpace(lines[idx+1])
			if nxt == "" || strings.HasPrefix(nxt, "=") || len([]rune(nxt)) < 10 {
				continue
			}
		}

		reading := ""
		if rm := reReadingParen.FindStringSubmatch(ln); len(rm) == 2 {
			reading = strings.TrimSpace(rm[1])
		}

		name := ln
		if idxCut := strings.IndexAny(name, "（(【[:："); idxCut > 0 {
			name = strings.TrimSpace(name[:idxCut])
		}
		if idxVoice := strings.Index(name, " 声"); idxVoice > 0 {
			name = strings.TrimSpace(name[:idxVoice])
		}
		if idxSlash := strings.Index(name, " / "); idxSlash > 0 {
			// Keep primary name before slash (e.g. "役職 / 本名")
			name = strings.TrimSpace(name[:idxSlash])
		}
		name = strings.TrimLeft(name, "・●■*- ")
		rc := len([]rune(name))
		if rc < 1 || rc > 18 || seen[name] || strings.ContainsAny(name, "。、！？「」『』") {
			continue
		}
		// Skip generic non-character headings
		if name == "注釈" || name == "脚注" || name == "参考文献" || name == "外部リンク" || name == "概要" {
			continue
		}

		// Collect multi-line bio/appearance description (up to 260 runes) until next character or heading
		var descParts []string
		totalRunes := 0
		for j := idx + 1; j < len(lines) && j <= idx+6; j++ {
			nxt := strings.TrimSpace(lines[j])
			if nxt == "" || strings.HasPrefix(nxt, "=") {
				break
			}
			if strings.Contains(nxt, "声 -") || strings.Contains(nxt, "声：") || strings.Contains(nxt, "演 -") || strings.Contains(nxt, "演：") {
				break
			}
			if len([]rune(nxt)) <= 24 && !strings.Contains(nxt, "。") && j+1 < len(lines) && len([]rune(strings.TrimSpace(lines[j+1]))) >= 12 {
				// Looks like the next character's name line
				break
			}
			descParts = append(descParts, nxt)
			totalRunes += len([]rune(nxt))
			if totalRunes >= 260 {
				break
			}
		}
		traits := strings.Join(descParts, " ")
		if r := []rune(traits); len(r) > 260 {
			traits = string(r[:260])
		}
		visTags := extractVisualTraitKeys(name + " " + curGroup + " " + traits)
		seen[name] = true
		out = append(out, CastCandidate{
			Name:       name,
			Reading:    reading,
			Group:      curGroup,
			Traits:     traits,
			VisualTags: visTags,
		})
	}

	// Secondary regex pass if line structure was inline "名前: 説明"
	if len(out) < 4 {
		for _, m := range reCharLine.FindAllStringSubmatch(body, 40) {
			name := strings.TrimSpace(m[1])
			rc := len([]rune(name))
			if rc < 1 || rc > 18 || seen[name] || strings.ContainsAny(name, "。、！？「」") {
				continue
			}
			traits := strings.TrimSpace(m[3])
			if r := []rune(traits); len(r) > 220 {
				traits = string(r[:220])
			}
			seen[name] = true
			out = append(out, CastCandidate{
				Name:       name,
				Reading:    strings.TrimSpace(m[2]),
				Traits:     traits,
				VisualTags: extractVisualTraitKeys(name + " " + traits),
			})
			if len(out) >= maxCandidates {
				break
			}
		}
	}
	return out
}

// RankCastCandidatesForScene ranks a program's full cast list against Stage-1 visual caption,
// OCR text, and ARIB dialogue so visually matching secondary/recurring characters (e.g. matching glasses + hair traits)
// surface into the top candidate shortlist sent to the VLM character verifier.
func RankCastCandidatesForScene(ctx ProgramCastContext, sceneCaption, ocrText, dialogue string, maxN int) []CastCandidate {
	if len(ctx.Candidates) == 0 {
		return nil
	}
	if maxN <= 0 {
		maxN = 20
	}
	if len(ctx.Candidates) <= maxN {
		return ctx.Candidates
	}

	sceneVis := make(map[string]bool)
	for _, k := range extractVisualTraitKeys(sceneCaption) {
		sceneVis[k] = true
	}
	textBlob := sceneCaption + "\n" + ocrText + "\n" + dialogue

	type scoredCand struct {
		cand  CastCandidate
		score int
		idx   int
	}
	scored := make([]scoredCand, 0, len(ctx.Candidates))
	for i, c := range ctx.Candidates {
		sc := 0
		// Small baseline for top main characters & official portrait availability
		if i < 6 {
			sc += 10 - i
		}
		if c.Role == "LEARNED" {
			sc += 14
		} else if c.Role == "MAIN" {
			sc += 5
		}
		if c.ImageURL != "" || c.PortraitPath != "" {
			sc += 4
		}
		// Direct name or reading mention in dialogue / OCR / caption
		if len([]rune(c.Name)) >= 2 && strings.Contains(textBlob, c.Name) {
			sc += 45
		}
		if c.Reading != "" && len([]rune(c.Reading)) >= 2 && strings.Contains(textBlob, c.Reading) {
			sc += 35
		}
		// Visual trait overlap
		cVis := c.VisualTags
		if len(cVis) == 0 {
			cVis = extractVisualTraitKeys(c.Name + " " + c.Group + " " + c.Traits)
		}
		cVisSet := make(map[string]bool, len(cVis))
		for _, k := range cVis {
			cVisSet[k] = true
		}
		for _, grp := range visualTraitGroups {
			if sceneVis[grp.Key] && cVisSet[grp.Key] {
				sc += grp.Weight
			}
		}
		// Penalize explicit gender mismatch when scene clearly states one gender only
		if sceneVis["male"] && !sceneVis["female"] && cVisSet["female"] && !cVisSet["male"] {
			sc -= 8
		}
		if sceneVis["female"] && !sceneVis["male"] && cVisSet["male"] && !cVisSet["female"] {
			sc -= 8
		}
		scored = append(scored, scoredCand{cand: c, score: sc, idx: i})
	}

	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].idx < scored[j].idx
	})

	out := make([]CastCandidate, 0, maxN)
	for i := 0; i < len(scored) && len(out) < maxN; i++ {
		out = append(out, scored[i].cand)
	}
	return out
}

// FormatCastPromptHint formats retrieved character/cast candidates for VLM visual matching.
func FormatCastPromptHint(ctx ProgramCastContext) string {
	return FormatRankedCastPromptHint(ctx.Candidates, 20)
}

// FormatRankedCastPromptHint formats a ranked shortlist of candidates for VLM matching.
func FormatRankedCastPromptHint(cands []CastCandidate, maxN int) string {
	if len(cands) == 0 {
		return ""
	}
	if maxN <= 0 || maxN > len(cands) {
		maxN = len(cands)
	}
	var b strings.Builder
	b.WriteString("\nWeb検索で取得した番組の登場人物・出演者候補（画像内の髪型・髪色・眼鏡・服装・性別等の特徴と一致する人物・キャラのみ characters と tags に含めること。一致しない候補は含めないこと）:")
	for i := 0; i < maxN; i++ {
		c := cands[i]
		label := c.Name
		if c.Reading != "" {
			label += "（" + c.Reading + "）"
		}
		if c.Traits != "" {
			tr := c.Traits
			if r := []rune(tr); len(r) > 130 {
				tr = string(r[:130]) + "…"
			}
			b.WriteString(fmt.Sprintf("\n- %s: %s", label, tr))
		} else {
			b.WriteString(fmt.Sprintf("\n- %s", label))
		}
	}
	return b.String()
}

package main

import (
	"strings"
)

var animeGenericStopTags = map[string]bool{
	"おいしそうな料理":  true,
	"美味しい料理":    true,
	"美味しそうな料理":  true,
	"食べ物":       true,
	"飲み物":       true,
	"料理":        true,
	"お菓子":       true,
	"スイーツ":      true,
	"アニメ":       true,
	"アニメキャプチャ":  true,
	"テレビ":       true,
	"テレビキャプチャ":  true,
	"キャプチャ":     true,
	"スクリーンショット": true,
	"画像":        true,
	"シーン":       true,
	"カット":       true,
	"場面":        true,
	"画面":        true,
	"演出":        true,
	"キャラクター":    true,
	"人物":        true,
	"背景":        true,
	"かわいい":      true,
	"可愛い":       true,
	"かっこいい":     true,
	"カッコいい":     true,
	"すごい":       true,
	"面白い":       true,
	"きれい":       true,
	"綺麗":        true,
	"美しい":       true,
	"フォルダ":      true,
	"フォルダー":     true,
	"タグ":        true,
	"その他":       true,
	"不明":        true,
}

var animeTagAliases = map[string]string{
	"黒帯演出":        "黒帯",
	"シネスコ":        "黒帯",
	"レターボックス":     "黒帯",
	"画面分割":        "分割画面",
	"l字":          "L字画面",
	"ｌ字":          "L字画面",
	"ｌ字画面":        "L字画面",
	"l字テロップ":      "L字画面",
	"l字放送":        "L字画面",
	"エンドカード":      "ENDカード",
	"endカード":      "ENDカード",
	"エンディングクレジット": "EDクレジット",
	"スタッフロール":     "EDクレジット",
	"メガネ":         "眼鏡",
	"めがね":         "眼鏡",
}

func trimTagWrappers(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "　", " "))
	s = strings.TrimLeft(s, "#＃")
	s = strings.TrimSpace(s)
	for _, pair := range [][2]string{{"「", "」"}, {"『", "』"}, {`"`, `"`}, {"'", "'"}} {
		if strings.HasPrefix(s, pair[0]) && strings.HasSuffix(s, pair[1]) && len(s) > len(pair[0])+len(pair[1]) {
			s = strings.TrimSpace(s[len(pair[0]) : len(s)-len(pair[1])])
		}
	}
	return s
}

// normalizeAnimeSearchTag strips wrapper punctuation, maps known notation
// variants to canonical tags, and drops generic filler words.
func normalizeAnimeSearchTag(raw string) string {
	s := trimTagWrappers(raw)
	if s == "" {
		return ""
	}
	s = strings.Trim(s, "・:：-")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if canon, ok := animeTagAliases[strings.ToLower(s)]; ok {
		s = canon
	} else if canon, ok := animeTagAliases[s]; ok {
		s = canon
	}
	if animeGenericStopTags[s] || animeGenericStopTags[strings.ToLower(s)] {
		return ""
	}
	return s
}

func cleanCharacterNames(in []string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, raw := range in {
		s := trimTagWrappers(raw)
		if s == "" || len([]rune(s)) > 24 {
			continue
		}
		key := strings.ToLower(s)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
		if len(out) >= 12 {
			break
		}
	}
	return out
}

func buildAnimeMetadataPrompt(ctxHint, dialogue string, isLivePreset bool) string {
	dlgHint := ""
	if d := strings.TrimSpace(strings.ReplaceAll(dialogue, "\n", " ")); d != "" {
		if rs := []rune(d); len(rs) > 120 {
			d = string(rs[:120]) + "…"
		}
		dlgHint = "\nセリフ・字幕ヒント: " + d
	}

	if isLivePreset {
		return "このテレビ番組キャプチャ画像を分析し、有効なJSONオブジェクトのみを返してください。思考過程やMarkdown記法は不要です。" +
			ctxHint + dlgHint +
			"\nルール: 曖昧な一般語（画像・シーン・食べ物等）は避け、写っている料理名・道具・服装・行動・テロップを簡潔な日本語名詞で具体的に書く。\n" +
			`JSON: {"caption":"場面・人物・服装・表情・背景を40〜100文字で説明","cutType":"表情・アップ|全身|アクション|背景・風景|テロップ・字幕|タイトル・ロゴ|パノラマ結合|通常カット","characters":["特定できた人物名(不明なら空配列)"],"tags":["具体的な検索用日本語タグ4〜10個"],"ocr":"画面内テキスト(無ければ空文字)"}`
	}

	return "このアニメキャプチャ画像を分析し、有効なJSONオブジェクトのみを返してください。思考過程やMarkdown記法は不要です。" +
		ctxHint + dlgHint +
		"\nルール: 画像から確認できる要素のみ採用し、曖昧な一般語（画像・シーン・アニメ・かわいい・食べ物等）は避けて、服装・表情・小物・料理名・背景・構図・テロップを簡潔な日本語名詞で具体的に書く。\n" +
		`JSON: {"caption":"場面・人物・表情・所持物・背景を40〜100文字で説明","cutType":"表情・アップ|全身|アクション|背景・風景|テロップ・字幕|タイトル・ロゴ|パノラマ結合|通常カット","characters":["特定できたキャラクター名(不明なら空配列)"],"tags":["具体的な検索用日本語タグ4〜10個"],"ocr":"画面内テキスト(無ければ空文字)"}`
}

var animeMotifExcludeTags = map[string]bool{
	"通常カット":   true,
	"表情・アップ":  true,
	"表情":      true,
	"全身":      true,
	"アクション":   true,
	"背景・風景":   true,
	"風景":      true,
	"テロップ・字幕": true,
	"タイトル・ロゴ": true,
	"パノラマ結合":  true,
	"アニメ":     true,
	"実写":      true,
	"字幕あり":    true,
	"クロップ切抜":  true,
	"暗シーン":    true,
	"明シーン":    true,
	"高コントラスト": true,
	"モノクロ調":   true,
	"鮮やか":     true,
	"暖色系":     true,
	"寒色系":     true,
	"gifアニメ":  true,
	"webpアニメ": true,
	"apngアニメ": true,
	"動画切り出し":  true,
	"op":      true,
	"ed":      true,
	"アイキャッチ":  true,
	"予告":      true,
	"名シーン":    true,
	"ライブ瞬撮":   true,
	"静止画":     true,
	"動画":      true,
	"パノラマ":    true,
}

// isCrossProgramMotifTag normalizes a raw tag into a reusable cross-program
// tag and excludes boilerplate cut-type, visual-mood, and timestamp tags.
func isCrossProgramMotifTag(raw string) (string, bool) {
	canon := normalizeAnimeSearchTag(raw)
	if canon == "" || len([]rune(canon)) < 2 {
		return "", false
	}
	if strings.HasPrefix(canon, "201") || strings.HasPrefix(canon, "202") || strings.HasPrefix(canon, "203") {
		return "", false
	}
	if IsNumericASCII(canon) {
		return "", false
	}
	if animeMotifExcludeTags[strings.ToLower(canon)] {
		return "", false
	}
	return canon, true
}

// animeTagSearchTerms returns the canonical tag plus alias spellings
// so Library tag filtering matches both normalized and older stored records.
func animeTagSearchTerms(tag string) []string {
	raw := strings.TrimSpace(tag)
	if raw == "" {
		return nil
	}
	canon := normalizeAnimeSearchTag(raw)
	if canon == "" {
		canon = trimTagWrappers(raw)
	}
	seen := make(map[string]bool)
	var out []string
	push := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		k := strings.ToLower(s)
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, s)
	}
	push(canon)
	push(trimTagWrappers(raw))
	for alias, target := range animeTagAliases {
		if strings.EqualFold(target, canon) {
			push(alias)
		}
	}
	return out
}

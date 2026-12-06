package main

import (
	"fmt"
	"strings"
)

var animeFolderSuffixes = []string{
	"フォルダ入り寸前",
	"フォルダー入り寸前",
	"フォルダ新設準備",
	"フォルダー新設準備",
	"フォルダ入り",
	"フォルダー入り",
	"フォルダ新設",
	"フォルダー新設",
	"フォルダ候補",
	"フォルダー候補",
	"フォルダ",
	"フォルダー",
}

var animeGenericStopTags = map[string]bool{
	"飯テロ":       true,
	"おいしそうな料理":  true,
	"美味しい料理":    true,
	"美味しそうな料理":  true,
	"うまい飯":      true,
	"食べ物":       true,
	"飲み物":       true,
	"料理":        true,
	"お菓子":       true,
	"スイーツ":      true,
	"アニメ":       true,
	"テレビ":       true,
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
	// Food, cooking motions, and eating happenings
	"大根の桂剥き":      "大根桂剥き",
	"大根かつらむき":     "大根桂剥き",
	"大根のかつらむき":    "大根桂剥き",
	"だいこん桂剥き":     "大根桂剥き",
	"箸から卵焼き落とし":   "箸から玉子焼き落とし",
	"卵焼きを箸から落とす":  "箸から玉子焼き落とし",
	"玉子焼きを箸から落とす": "箸から玉子焼き落とし",
	"玉子焼きを落とす":    "箸から玉子焼き落とし",
	"卵焼きを落とす":     "箸から玉子焼き落とし",
	"玉子焼き落とし":     "箸から玉子焼き落とし",
	"卵焼き落とし":      "箸から玉子焼き落とし",
	"飲み物を吹き出す":    "飲み物吹き出し",
	"水を吹き出す":      "飲み物吹き出し",
	"お茶を吹き出す":     "飲み物吹き出し",
	"食べ物を落とす":     "食べ物落下",
	"トーストを咥える":    "遅刻トースト",
	"食パンを咥える":     "遅刻トースト",
	"食パンダッシュ":     "遅刻トースト",
	// Visual framing and stage effects
	"バラフレーム":  "薔薇フレーム",
	"ばらフレーム":  "薔薇フレーム",
	"薔薇のフレーム": "薔薇フレーム",
	"バラのフレーム": "薔薇フレーム",
	"バラ枠":     "薔薇フレーム",
	"薔薇枠":     "薔薇フレーム",
	"花のフレーム":  "花フレーム",
	"花枠":      "花フレーム",
	"フレームオン":  "フレームON",
	"フレーム枠":   "フレームON",
	"額縁フレーム":  "フレームON",
	"黒帯演出":    "黒帯",
	"シネスコ":    "黒帯",
	"レターボックス": "黒帯",
	"画面分割":    "分割画面",
	// Broadcast overlay meta
	"提供の目":        "提供目",
	"提供文字が目":      "提供目",
	"提供が目":        "提供目",
	"提供目隠し":       "提供目",
	"提供が右目":       "提供右目",
	"提供文字が右目":     "提供右目",
	"提供が左目":       "提供左目",
	"提供文字が左目":     "提供左目",
	"提供ヒゲ":        "提供ひげ",
	"提供髭":         "提供ひげ",
	"提供のひげ":       "提供ひげ",
	"提供口元":        "提供ひげ",
	"企業ロゴ目":       "社ロゴ目",
	"スポンサーロゴ目":    "社ロゴ目",
	"ロゴ目":         "社ロゴ目",
	"会社ロゴ目":       "社ロゴ目",
	"l字":          "L字画面",
	"ｌ字":          "L字画面",
	"ｌ字画面":        "L字画面",
	"l字テロップ":      "L字画面",
	"l字放送":        "L字画面",
	"l字枠":         "L字画面",
	"エンドカード":      "ENDカード",
	"endカード":      "ENDカード",
	"エンディングクレジット": "EDクレジット",
	"スタッフロール":     "EDクレジット",
	// Drawing quirks and typos
	"両足とも同じ足":       "両足同じ足",
	"左右同じ足":         "両足同じ足",
	"同じ足":           "両足同じ足",
	"スペルミス":         "英語スペルミス",
	"英単語スペルミス":      "英語スペルミス",
	"英語のスペルミス":      "英語スペルミス",
	"英語の誤植":         "英語スペルミス",
	"英語誤植":          "英語スペルミス",
	"誤字":            "文字誤植",
	"誤植":            "文字誤植",
	"テロップ誤植":        "文字誤植",
	"作中誤植":          "文字誤植",
	"スペル間違ってmuscle": "スペル間違ってMUSCLE",
	// Classic anime expressions and gestures
	"じと目":     "ジト目",
	"グルグル目":   "ぐるぐる目",
	"うずまき目":   "ぐるぐる目",
	"渦巻き目":    "ぐるぐる目",
	"どや顔":     "ドヤ顔",
	"メガネクイッ":  "眼鏡クイッ",
	"眼鏡を上げる":  "眼鏡クイッ",
	"メガネを上げる": "眼鏡クイッ",
	"ほおづえ":    "頬杖",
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

// normalizeAnimeSearchTag strips trailing "フォルダ" suffixes, maps known synonym
// variants to canonical motif names, and drops generic filler words.
func normalizeAnimeSearchTag(raw string) string {
	s := trimTagWrappers(raw)
	if s == "" {
		return ""
	}
	for _, suf := range animeFolderSuffixes {
		if strings.HasSuffix(s, suf) {
			s = strings.TrimSpace(strings.TrimSuffix(s, suf))
			break
		}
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

func containsAnySubstr(haystack string, needles ...string) bool {
	for _, n := range needles {
		if n != "" && strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}

// deriveAnimeMotifTags deterministically extracts high-precision concrete motif
// tags from verified scene caption, OCR text, and dialogue cues.
func deriveAnimeMotifTags(caption, ocr, dialogue string) []string {
	var raw []string

	// Broadcast overlay & sponsor sync motifs
	if strings.Contains(ocr, "提供") {
		hasOverlap := containsAnySubstr(caption, "重な", "被", "隠", "かぶ")
		if strings.Contains(caption, "右目") && hasOverlap {
			raw = append(raw, "提供目", "提供右目")
		} else if strings.Contains(caption, "左目") && hasOverlap {
			raw = append(raw, "提供目", "提供左目")
		} else if containsAnySubstr(caption, "目", "瞳") && hasOverlap {
			raw = append(raw, "提供目")
		}
		if containsAnySubstr(caption, "口元", "鼻の下", "ひげ", "ヒゲ", "髭") && containsAnySubstr(caption, "重な", "被", "かぶ", "見") {
			raw = append(raw, "提供ひげ")
		}
	}
	if containsAnySubstr(caption, "社ロゴ", "企業ロゴ", "スポンサー") && containsAnySubstr(caption, "目", "瞳") && containsAnySubstr(caption, "重な", "被", "隠", "かぶ") {
		raw = append(raw, "社ロゴ目")
	}
	if containsAnySubstr(caption+" "+ocr, "L字画面", "Ｌ字画面", "L字テロップ") {
		raw = append(raw, "L字画面")
	}
	if containsAnySubstr(ocr, "緊急地震速報", "地震速報") {
		raw = append(raw, "地震速報")
	}
	if strings.Contains(ocr, "ニュース速報") {
		raw = append(raw, "ニュース速報")
	}

	// Framing & decorative overlay effects
	if containsAnySubstr(caption, "薔薇", "バラ", "ばら") && containsAnySubstr(caption, "フレーム", "枠", "縁") {
		raw = append(raw, "薔薇フレーム")
	} else if strings.Contains(caption, "花") && containsAnySubstr(caption, "フレーム", "枠") {
		raw = append(raw, "花フレーム")
	}

	// Specific food, cooking motions, and eating happenings
	combined := caption + " " + ocr + " " + dialogue
	if containsAnySubstr(combined, "桂剥き", "かつらむき") && containsAnySubstr(combined, "大根", "だいこん") {
		raw = append(raw, "大根桂剥き")
	}
	capDlg := caption + " " + dialogue
	if containsAnySubstr(capDlg, "玉子焼き", "卵焼き", "たまごやき") && strings.Contains(capDlg, "箸") && containsAnySubstr(capDlg, "落", "滑", "すべ", "こぼ") {
		raw = append(raw, "箸から玉子焼き落とし")
	}
	for _, food := range []string{
		"トマトジュース", "ポッキー", "アイリッシュシチュー", "クリームソーダ",
		"メロンパン", "オムライス", "たこ焼き", "たい焼き", "パフェ", "クレープ",
	} {
		if strings.Contains(combined, food) {
			raw = append(raw, food)
		}
	}

	// Drawing quirks & spelling errors
	if strings.Contains(caption, "両足") && containsAnySubstr(caption, "同じ足", "同じ側") {
		raw = append(raw, "両足同じ足")
	}
	if strings.Contains(strings.ToUpper(ocr), "MUSCLE") && containsAnySubstr(caption, "スペル", "誤植", "間違い", "誤字") {
		raw = append(raw, "スペル間違ってMUSCLE", "英語スペルミス")
	} else if containsAnySubstr(caption, "スペルミス", "英語の誤植", "綴り間違い") {
		raw = append(raw, "英語スペルミス")
	}
	if containsAnySubstr(caption, "文字誤植", "誤植", "誤字") {
		raw = append(raw, "文字誤植")
	}

	return cleanAITags(raw)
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
		return "このテレビ番組キャプチャ画像を検索用メタデータのために分析し、必ず有効なJSONオブジェクトのみを返してください。思考過程やMarkdown記法は不要です。" +
			ctxHint + dlgHint +
			"\nタグ付け規則:\n" +
			"1. 漠然とした一般語（飯テロ・おいしそうな料理・食べ物・画像・シーン等）は避け、料理名・道具・服装・行動を具体的に書く。\n" +
			"2. 「提供」や企業ロゴの目・口元への重なり（提供目・提供右目・社ロゴ目・提供ひげ）やL字画面・ニュース速報等がある場合のみ記録する。\n" +
			"3. タグ末尾に「フォルダ」「フォルダー」「タグ」「画像」を絶対に付けない。\n" +
			"\n出力JSONスキーマ:\n" +
			`{"caption":"場面・人物・服装・表情・所持物・背景を具体的に説明する40〜110文字の日本語","cutType":"表情・アップ|全身|アクション|背景・風景|テロップ・字幕|タイトル・ロゴ|パノラマ結合|通常カット のうち最も近い1つ","characters":["特定できた出演者・人物名(不明なら空配列)"],"motifs":["固有料理・特徴的動作・テロップ演出・放送ハプニング等を24文字以内で0〜4個"],"tags":["具体的検索用日本語キーワード4〜10個"],"ocr":"画面内の文字やテロップがあればそのまま記載(無ければ空文字)"}`
	}

	return "このアニメキャプチャ画像を検索用メタデータのために分析し、必ず有効なJSONオブジェクトのみを返してください。思考過程やMarkdown記法は不要です。" +
		ctxHint + dlgHint +
		"\n観察ポイント（画像から明確に確認できる要素だけを採用し、通常の場面で無理に推測しないこと）:\n" +
		"1. 飲食・調理・ハプニング: 「飯テロ」「おいしい料理」等の曖昧語は禁止。具体的な料理・飲料・食材名（トマトジュース、アイリッシュシチュー、ポッキー等）、特徴的な調理動作（大根桂剥き、卵割り等）、飲食ハプニング（箸から玉子焼き落とし、飲み物吹き出し等）をそのまま挙げる。\n" +
		"2. 画面演出・フレーム・構図: 画面周囲の薔薇や花の装飾枠（薔薇フレーム、花フレーム）、枠演出（フレームON）、分割画面、黒帯、集中線、鏡越し、窓越し、逆光、シルエット等が明確な場合のみ挙げる。\n" +
		"3. 放送波オーバーレイ・提供メタ: 放送テロップやロゴとキャラの偶発的な重なり（提供目、提供右目、社ロゴ目、提供ひげ等）やL字画面・緊急速報・ENDカード・EDクレジットがある場合のみ挙げる。\n" +
		"4. 作画の違和感・誤植・定番仕草: 作中英語のスペルミスや誤植（英語スペルミス、文字誤植）、左右同じ足など作画の違和感（両足同じ足）、定番の表情・仕草（ジト目、ぐるぐる目、ドヤ顔、眼鏡クイッ等）があれば挙げる。\n" +
		"5. タグ形式ルール: 簡潔な日本語名詞・短句とし、末尾に「フォルダ」「フォルダー」「タグ」「画像」を絶対に付けない。\n" +
		fmt.Sprintf("\n出力JSONスキーマ:\n"+
			`{"caption":"場面・人物・表情・所持物・演出を具体的に説明する40〜110文字の日本語","cutType":"表情・アップ|全身|アクション|背景・風景|テロップ・字幕|タイトル・ロゴ|パノラマ結合|通常カット のうち最も近い1つ","characters":["画像の特徴と番組候補から特定できたキャラクター名(不明なら空配列)"],"motifs":["上記1〜4に該当する具体的モチーフ・演出・ハプニング名(無ければ空配列、24文字以内・末尾にフォルダ禁止)"],"tags":["服装・表情・小物・食材・背景・動作等の具体的検索タグ4〜10個(曖昧語や末尾フォルダ禁止)"],"ocr":"画面内に読めるセリフ字幕・看板・作中英字・提供テロップがあればそのまま記載(無ければ空文字)"}`)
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

// isCrossProgramMotifTag normalizes a raw tag into a reusable cross-program motif
// and excludes boilerplate cut-type, visual-mood, and timestamp tags.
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

// animeTagSearchTerms returns the canonical motif plus legacy synonym spellings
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

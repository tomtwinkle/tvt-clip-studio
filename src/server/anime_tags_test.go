package main

import (
	"slices"
	"strings"
	"testing"
)

func TestNormalizeAnimeSearchTag_StripsFolderSuffixAndAliases(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"#大根桂剥きフォルダ", "大根桂剥き"},
		{"大根のかつらむきフォルダー", "大根桂剥き"},
		{"提供右目フォルダ", "提供右目"},
		{"提供ひげフォルダ新設準備", "提供ひげ"},
		{"バラフレームフォルダ入り", "薔薇フレーム"},
		{"スペル間違ってMUSCLEフォルダ", "スペル間違ってMUSCLE"},
		{"「箸から卵焼き落としフォルダ候補」", "箸から玉子焼き落とし"},
		{"企業ロゴ目", "社ロゴ目"},
		{"l字テロップ", "L字画面"},
		{"左右同じ足", "両足同じ足"},
		{"ジト目", "ジト目"},
		// Generic filler must be dropped
		{"飯テロ", ""},
		{"おいしそうな料理", ""},
		{"アニメ", ""},
		{"かわいい", ""},
		{"フォルダ", ""},
		{"シーン", ""},
	}
	for _, tc := range cases {
		if got := normalizeAnimeSearchTag(tc.in); got != tc.want {
			t.Errorf("normalizeAnimeSearchTag(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDeriveAnimeMotifTags(t *testing.T) {
	// Positive: broadcast overlay eye/mustache, framing, food/cooking, typo
	got1 := deriveAnimeMotifTags(
		"キャラクターの右目に「提供」の文字が重なり、周囲を薔薇のフレームが囲んでいる",
		"提供 番組スポンサー",
		"",
	)
	for _, want := range []string{"提供目", "提供右目", "薔薇フレーム"} {
		if !slices.Contains(got1, want) {
			t.Errorf("got1=%v missing %q", got1, want)
		}
	}

	got2 := deriveAnimeMotifTags(
		"キャラの鼻の下に提供の文字が被ってヒゲのように見え、手元で箸から卵焼きを落とす",
		"提供",
		"トマトジュースとアイリッシュシチューも注文",
	)
	for _, want := range []string{"提供ひげ", "箸から玉子焼き落とし", "トマトジュース", "アイリッシュシチュー"} {
		if !slices.Contains(got2, want) {
			t.Errorf("got2=%v missing %q", got2, want)
		}
	}

	got3 := deriveAnimeMotifTags(
		"板前姿で大根の桂剥きをしており、看板の英語がスペルミスで間違っている。両足とも同じ側で描かれている",
		"MUSCLE GYM",
		"",
	)
	for _, want := range []string{"大根桂剥き", "スペル間違ってMUSCLE", "英語スペルミス", "両足同じ足"} {
		if !slices.Contains(got3, want) {
			t.Errorf("got3=%v missing %q", got3, want)
		}
	}

	// Negative: normal frame mentioning "提供" in credits without overlap on face/eyes
	neg := deriveAnimeMotifTags("青い空と校舎の遠景、左下に番組ロゴ", "提供クレジット", "おはようございます")
	if len(neg) != 0 {
		t.Errorf("expected no motif tags on normal scene, got %v", neg)
	}
}

func TestParseAIAnalysisJSON_MotifsAndCharacterPriority(t *testing.T) {
	raw := `{
		"caption": "驚いて箸から卵焼きを落とす瞬間",
		"cutType": "表情・アップ",
		"characters": ["サンプルキャラA"],
		"motifs": ["箸から玉子焼き落としフォルダ", "ジト目"],
		"tags": ["おいしそうな料理", "ポッキーフォルダ", "制服", "ジト目"],
		"ocr": ""
	}`
	res := parseAIAnalysisJSON(raw)
	if len(res.Characters) != 1 || res.Characters[0] != "サンプルキャラA" {
		t.Fatalf("characters mismatch: %+v", res.Characters)
	}
	if len(res.Tags) == 0 || res.Tags[0] != "サンプルキャラA" {
		t.Fatalf("expected character first in tags, got %v", res.Tags)
	}
	for _, want := range []string{"箸から玉子焼き落とし", "ポッキー", "制服", "ジト目"} {
		if !slices.Contains(res.Tags, want) {
			t.Errorf("tags %v missing %q", res.Tags, want)
		}
	}
	for _, forbidden := range []string{"おいしそうな料理", "箸から玉子焼き落としフォルダ", "ポッキーフォルダ"} {
		if slices.Contains(res.Tags, forbidden) {
			t.Errorf("tags %v must not contain %q", res.Tags, forbidden)
		}
	}

	prompt := buildAnimeMetadataPrompt("\n番組情報ヒント: 番組=テスト", "大根のかつらむき対決", false)
	if !strings.Contains(prompt, "セリフ・字幕ヒント: 大根のかつらむき対決") {
		t.Errorf("prompt missing dialogue hint: %s", prompt)
	}
	if !strings.Contains(prompt, "末尾に「フォルダ」") {
		t.Errorf("prompt missing no-folder-suffix rule: %s", prompt)
	}
}

func TestIsCrossProgramMotifTag_AndSearchTerms(t *testing.T) {
	if got, ok := isCrossProgramMotifTag("大根のかつらむきフォルダ"); !ok || got != "大根桂剥き" {
		t.Errorf("got (%q, %v), want (大根桂剥き, true)", got, ok)
	}
	for _, drop := range []string{"通常カット", "表情・アップ", "背景・風景", "暖色系", "アニメ", "2026-12-06", "2026年12月", "123", "A", "飯テロ", "ライブ瞬撮"} {
		if got, ok := isCrossProgramMotifTag(drop); ok {
			t.Errorf("isCrossProgramMotifTag(%q) = (%q, true), want excluded", drop, got)
		}
	}
	terms := animeTagSearchTerms("薔薇フレーム")
	for _, want := range []string{"薔薇フレーム", "バラフレーム", "薔薇のフレーム"} {
		if !slices.Contains(terms, want) {
			t.Errorf("search terms %v missing alias %q", terms, want)
		}
	}
}

package main

import (
	"slices"
	"strings"
	"testing"
)

func TestNormalizeAnimeSearchTag_WrappersAliasesAndStopWords(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"#分割画面", "分割画面"},
		{"「画面分割」", "分割画面"},
		{"『シネスコ』", "黒帯"},
		{"レターボックス", "黒帯"},
		{"l字テロップ", "L字画面"},
		{"エンドカード", "ENDカード"},
		{"スタッフロール", "EDクレジット"},
		{"メガネ", "眼鏡"},
		{"制服", "制服"},
		{"夕焼け", "夕焼け"},
		// Generic filler must be dropped
		{"アニメ", ""},
		{"アニメキャプチャ", ""},
		{"テレビキャプチャ", ""},
		{"おいしそうな料理", ""},
		{"かわいい", ""},
		{"フォルダ", ""},
		{"シーン", ""},
		{"タグ", ""},
		{"その他", ""},
	}
	for _, tc := range cases {
		if got := normalizeAnimeSearchTag(tc.in); got != tc.want {
			t.Errorf("normalizeAnimeSearchTag(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseAIAnalysisJSON_CharacterPriorityAndPrompt(t *testing.T) {
	raw := `{
		"caption": "夕方の教室で話すシーン",
		"cutType": "表情・アップ",
		"characters": ["サンプルキャラA"],
		"tags": ["おいしそうな料理", "画面分割", "制服", "メガネ", "アニメキャプチャ"],
		"ocr": ""
	}`
	res := parseAIAnalysisJSON(raw)
	if len(res.Characters) != 1 || res.Characters[0] != "サンプルキャラA" {
		t.Fatalf("characters mismatch: %+v", res.Characters)
	}
	if len(res.Tags) == 0 || res.Tags[0] != "サンプルキャラA" {
		t.Fatalf("expected character first in tags, got %v", res.Tags)
	}
	for _, want := range []string{"分割画面", "制服", "眼鏡"} {
		if !slices.Contains(res.Tags, want) {
			t.Errorf("tags %v missing %q", res.Tags, want)
		}
	}
	for _, forbidden := range []string{"おいしそうな料理", "アニメキャプチャ"} {
		if slices.Contains(res.Tags, forbidden) {
			t.Errorf("tags %v must not contain %q", res.Tags, forbidden)
		}
	}

	prompt := buildAnimeMetadataPrompt("\n番組情報ヒント: 番組=テスト", "テストセリフ", false)
	if !strings.Contains(prompt, "セリフ・字幕ヒント: テストセリフ") {
		t.Errorf("prompt missing dialogue hint: %s", prompt)
	}
	if strings.Contains(prompt, "フォルダ") || strings.Contains(prompt, `"motifs"`) {
		t.Errorf("prompt must not contain folder/motifs boilerplate: %s", prompt)
	}
}

func TestIsCrossProgramMotifTag_AndSearchTerms(t *testing.T) {
	if got, ok := isCrossProgramMotifTag("画面分割"); !ok || got != "分割画面" {
		t.Errorf("got (%q, %v), want (分割画面, true)", got, ok)
	}
	for _, drop := range []string{"通常カット", "表情・アップ", "背景・風景", "暖色系", "アニメ", "アニメキャプチャ", "2026-12-06", "2026年12月", "123", "A", "ライブ瞬撮"} {
		if got, ok := isCrossProgramMotifTag(drop); ok {
			t.Errorf("isCrossProgramMotifTag(%q) = (%q, true), want excluded", drop, got)
		}
	}
	terms := animeTagSearchTerms("黒帯")
	for _, want := range []string{"黒帯", "シネスコ", "レターボックス"} {
		if !slices.Contains(terms, want) {
			t.Errorf("search terms %v missing alias %q", terms, want)
		}
	}
}

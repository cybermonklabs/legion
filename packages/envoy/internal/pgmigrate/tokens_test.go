package pgmigrate

import (
	"strings"
	"testing"
)

func TestWalkTokensDistinguishesUnicodeNamesFromStrings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text string
		kind TokenKind
	}{
		{`U&"r\006fute"`, TokenOther},
		{`u&"r\006fute"`, TokenOther},
		{`U&'r\006fute'`, TokenString},
		{`u&'r\006fute'`, TokenString},
	} {
		t.Run(tc.text, func(t *testing.T) {
			var tokens []Token
			failure := WalkTokens(tc.text, func(token Token) {
				tokens = append(tokens, token)
			})
			if failure != -1 {
				t.Fatalf("WalkTokens(%q) failed at byte %d", tc.text, failure)
			}
			if len(tokens) != 1 {
				t.Fatalf("WalkTokens(%q) returned %d tokens, want 1", tc.text, len(tokens))
			}
			token := tokens[0]
			if token.Kind != tc.kind || token.Start != 0 || token.End != len(tc.text) {
				t.Errorf("WalkTokens(%q) returned %+v, want kind %d over all bytes", tc.text, token, tc.kind)
			}
			if name, ok := token.Identifier(tc.text); ok {
				t.Errorf("Identifier(%q) returned %q, want no identifier", tc.text, name)
			}
		})
	}
}

func TestTokenIdentifierFoldsAndTruncatesNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		text string
		want string
	}{
		{"unquoted case", "MiXeD_É", "mixed_É"},
		{"quoted case", `"MiXeD_É"`, "MiXeD_É"},
		{"doubled quote", `"r""oute"`, `r"oute`},
		{"63 ASCII bytes", strings.Repeat("A", 63), strings.Repeat("a", 63)},
		{"64 ASCII bytes", strings.Repeat("A", 64), strings.Repeat("a", 63)},
		{"quoted ASCII bytes", `"` + strings.Repeat("A", 64) + `"`, strings.Repeat("A", 63)},
		{"UTF8 fits", strings.Repeat("A", 61) + "é", strings.Repeat("a", 61) + "é"},
		{"UTF8 retained before truncation", strings.Repeat("A", 61) + "éZ", strings.Repeat("a", 61) + "é"},
		{"UTF8 crosses boundary", strings.Repeat("A", 62) + "é", strings.Repeat("a", 62)},
		{"quoted UTF8 crosses boundary", `"` + strings.Repeat("A", 62) + "é" + `"`, strings.Repeat("A", 62)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tokens []Token
			failure := WalkTokens(tc.text, func(token Token) {
				tokens = append(tokens, token)
			})
			if failure != -1 {
				t.Fatalf("WalkTokens(%q) failed at byte %d", tc.text, failure)
			}
			if len(tokens) != 1 {
				t.Fatalf("WalkTokens(%q) returned %d tokens, want 1", tc.text, len(tokens))
			}
			if name, ok := tokens[0].Identifier(tc.text); !ok || name != tc.want {
				t.Errorf("Identifier(%q) = (%q, %t), want (%q, true)", tc.text, name, ok, tc.want)
			}
		})
	}
}

func TestWalkTokensReportsMalformedIdentifiers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text    string
		failure int
	}{
		{`"route`, 0},
		{` "route`, 1},
		{`""`, 0},
		{`U&"route`, 0},
		{`route /* unfinished`, 6},
		{`"route" /* unfinished`, 8},
		{`"route"`, -1},
		{`"r""oute"`, -1},
		{` /* complete */ "route" -- complete`, -1},
	} {
		t.Run(tc.text, func(t *testing.T) {
			failure := WalkTokens(tc.text, func(Token) {})
			if failure != tc.failure {
				t.Errorf("WalkTokens(%q) failed at byte %d, want %d", tc.text, failure, tc.failure)
			}
		})
	}
}

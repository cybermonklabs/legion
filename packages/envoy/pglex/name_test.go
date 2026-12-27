package pglex

import (
	"strings"
	"testing"
)

func TestNameReadsNoUnicodeEscapeAsAName(t *testing.T) {
	t.Parallel()
	for _, text := range []string{`U&"r\006fute"`, `u&"r\006fute"`, `U&'r\006fute'`, `u&'r\006fute'`} {
		t.Run(text, func(t *testing.T) {
			var tokens []Lexeme
			failure := Lex(text, true, func(token Lexeme) {
				tokens = append(tokens, token)
			})
			if failure != -1 {
				t.Fatalf("Lex(%q) failed at byte %d", text, failure)
			}
			if len(tokens) != 1 {
				t.Fatalf("Lex(%q) returned %d tokens, want 1", text, len(tokens))
			}
			token := tokens[0]
			if token.Kind != UnicodeEscape || token.Start != 0 || token.End != len(text) {
				t.Errorf("Lex(%q) returned %+v, want one Unicode escape over all bytes", text, token)
			}
			if name, ok := token.Name(text); ok {
				t.Errorf("Name(%q) returned %q, want no name", text, name)
			}
		})
	}
}

func TestNameFoldsAndTruncatesNames(t *testing.T) {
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
			var tokens []Lexeme
			failure := Lex(tc.text, true, func(token Lexeme) {
				tokens = append(tokens, token)
			})
			if failure != -1 {
				t.Fatalf("Lex(%q) failed at byte %d", tc.text, failure)
			}
			if len(tokens) != 1 {
				t.Fatalf("Lex(%q) returned %d tokens, want 1", tc.text, len(tokens))
			}
			if name, ok := tokens[0].Name(tc.text); !ok || name != tc.want {
				t.Errorf("Name(%q) = (%q, %t), want (%q, true)", tc.text, name, ok, tc.want)
			}
		})
	}
}

func TestLexReportsMalformedIdentifiers(t *testing.T) {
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
			failure := Lex(tc.text, true, func(Lexeme) {})
			if failure != tc.failure {
				t.Errorf("Lex(%q) failed at byte %d, want %d", tc.text, failure, tc.failure)
			}
		})
	}
}

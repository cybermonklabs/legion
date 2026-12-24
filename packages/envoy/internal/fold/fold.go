package fold

import (
	"strings"
	"unicode"
)

func ASCII(s string) string {
	for i := range len(s) {
		if 'A' <= s[i] && s[i] <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if 'A' <= b[j] && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

func EqualASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		x, y := a[i], b[i]
		if x == y {
			continue
		}
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

func Login(login string) string {
	return ASCII(strings.TrimSpace(login))
}

// LoginSQL is Login spelled in SQL over the text expression login: every Unicode white space
// trimmed from both ends, as strings.TrimSpace trims it, and the ASCII letters lowered and nothing
// else, as ASCII lowers them. Postgres's lower() would fold a non-ASCII letter too (U+212A KELVIN
// SIGN to "k"), and a btrim() with no set trims the space alone, so either would name a person
// other than the one the writer names.
func LoginSQL(login string) string {
	return `translate(btrim(` + login + `, '` + WhiteSpaceSQL + `'), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')`
}

// WhiteSpaceSQL is every character unicode.IsSpace reports, the set strings.TrimSpace trims, as
// the body of a SQL string literal. None of them is a quote.
var WhiteSpaceSQL = func() string {
	var set strings.Builder
	for _, span := range unicode.White_Space.R16 {
		for r := rune(span.Lo); r <= rune(span.Hi); r += rune(span.Stride) {
			set.WriteRune(r)
		}
	}
	for _, span := range unicode.White_Space.R32 {
		for r := rune(span.Lo); r <= rune(span.Hi); r += rune(span.Stride) {
			set.WriteRune(r)
		}
	}
	return set.String()
}()

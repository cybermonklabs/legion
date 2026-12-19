package cievents

import (
	"strings"
	"unicode/utf8"
)

// clean is s as Postgres text takes it (plan D6, "Text Postgres refuses"): cut to its valid UTF-8
// prefix where a byte is no UTF-8, and with every U+0000 removed, which text refuses (SQLSTATE
// 22021), so a body holding one is stored, never parked.
func clean(s string) string {
	if !utf8.ValidString(s) {
		for i, r := range s {
			if r == utf8.RuneError {
				if _, size := utf8.DecodeRuneInString(s[i:]); size <= 1 {
					s = s[:i]
					break
				}
			}
		}
	}
	return strings.ReplaceAll(s, "\x00", "")
}

// nullText is s, or SQL null where it is empty.
func nullText(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

package store

import (
	"strings"
	"unicode"
)

// CanonicalLoginSQL is model.CanonicalLogin spelled in SQL over the text expression login.
// Postgres lower folds non-ASCII letters too, and btrim without a set trims only spaces.
// Either would name a different person than model.CanonicalLogin does.
func CanonicalLoginSQL(login string) string {
	return `translate(btrim(` + login + `, '` + LoginWhitespaceSQL + `'), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')`
}

// LoginWhitespaceSQL holds no quote, so it can sit inside a SQL string literal.
var LoginWhitespaceSQL = func() string {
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

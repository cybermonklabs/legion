package store

import "strings"

// QuoteLiteral is s as a SQL string literal: in single quotes, with each single quote in s
// doubled. It is for text a statement is built from once, such as a rename pair, where a bound
// parameter cannot go. A backslash stays as it is, because standard_conforming_strings is on,
// which is Postgres's default.
func QuoteLiteral(s string) string {
	return `'` + strings.ReplaceAll(s, `'`, `''`) + `'`
}

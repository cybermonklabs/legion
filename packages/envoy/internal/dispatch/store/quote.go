package store

import "strings"

// QuoteLiteral is s as a SQL string literal: in single quotes, with each single quote in s
// doubled. It is for text a statement is built from once, where a bound parameter cannot go. A
// backslash stays as it is, because standard_conforming_strings is on, which is Postgres's
// default. Request viewer settings use quoteLiteral's escape form instead, so their caller-supplied
// values keep the same meaning even when standard_conforming_strings is off.
func QuoteLiteral(s string) string {
	return `'` + strings.ReplaceAll(s, `'`, `''`) + `'`
}

// QuoteLiterals is values as the list of SQL string literals an `in` list takes: each value
// through QuoteLiteral, in the order of values, joined with a comma and a space. Like
// QuoteLiteral, it is for text a statement is built from once, such as a list of kinds or
// statuses, where a bound parameter does not go.
func QuoteLiterals(values []string) string {
	quoted := make([]string, len(values))
	for index, value := range values {
		quoted[index] = QuoteLiteral(value)
	}
	return strings.Join(quoted, ", ")
}

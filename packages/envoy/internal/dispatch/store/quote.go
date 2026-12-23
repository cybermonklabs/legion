package store

import "strings"

func QuoteLiteral(s string) string {
	return `'` + strings.ReplaceAll(s, `'`, `''`) + `'`
}

func QuoteLiterals(values []string) string {
	quoted := make([]string, len(values))
	for index, value := range values {
		quoted[index] = QuoteLiteral(value)
	}
	return strings.Join(quoted, ", ")
}

package store

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// QuoteLiteral writes s as a string literal that reads as s whatever the connection's
// standard_conforming_strings, as libpq's PQescapeLiteral does. A connection can read with that
// setting off (a DSN option, a role or database default, or a pooled server connection another
// client left so), and then a backslash is an escape in a plain '…' literal: doubling the quotes
// alone would let a backslash before a quote end the literal early and run the rest of s as SQL.
// So a value that holds a backslash is written as an escape string, E'…', with each backslash
// doubled and a space before the E, which keeps it from joining a word before it; a value without
// one stays a plain '…' literal, which reads the same either way.
func QuoteLiteral(s string) string {
	quoted := strings.ReplaceAll(s, `'`, `''`)
	if !strings.Contains(s, `\`) {
		return `'` + quoted + `'`
	}
	return ` E'` + strings.ReplaceAll(quoted, `\`, `\\`) + `'`
}

func QuoteLiterals(values []string) string {
	quoted := make([]string, len(values))
	for index, value := range values {
		quoted[index] = QuoteLiteral(value)
	}
	return strings.Join(quoted, ", ")
}

func replaceParameters(sql string, args int, literal func(number int) string) (string, error) {
	var text strings.Builder
	written := 0
	tokens := pgmigrate.Tokens(sql)
	for token := tokens.Next(); token.Kind != pgmigrate.TokenEnd; token = tokens.Next() {
		digits, isParameter := strings.CutPrefix(sql[token.Start:token.End], "$")
		number, err := strconv.Atoi(digits)
		if !isParameter || token.Kind != pgmigrate.TokenOther || err != nil {
			continue
		}
		if number < 1 || number > args {
			return "", fmt.Errorf("the text names $%d and has %d arguments", number, args)
		}
		text.WriteString(sql[written:token.Start])
		text.WriteString(" " + literal(number) + " ")
		written = token.End
	}
	if at := tokens.FailAt(); at >= 0 {
		return "", fmt.Errorf("the text cannot be read at byte %d", at)
	}
	text.WriteString(sql[written:])
	return text.String(), nil
}

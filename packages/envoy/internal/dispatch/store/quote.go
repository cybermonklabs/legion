package store

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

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

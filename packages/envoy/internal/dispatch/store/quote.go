package store

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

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

// WithLiterals is sql with each parameter ($1) replaced by its argument as a literal, for a statement
// whose plan needs the value in the text. It finds the parameters with PostgreSQL's lexer and writes each
// value as pgx's simple protocol does. The literals hold while standard_conforming_strings is on, which
// the pool and its transactions require of each send.
func WithLiterals(sql string, args ...any) (string, error) {
	types := pgtype.NewMap()
	literals := make([]string, len(args))
	for i, arg := range args {
		value, err := types.Encode(0, pgtype.TextFormatCode, arg, []byte{})
		if err != nil {
			return "", fmt.Errorf("write argument $%d as a literal: %w", i+1, err)
		}
		literals[i] = " null "
		if value != nil {
			literals[i] = " " + QuoteLiteral(string(value)) + " "
		}
	}
	var text strings.Builder
	used := make([]bool, len(args))
	written := 0
	tokens := pgmigrate.Tokens(sql)
	for token := tokens.Next(); token.Kind != pgmigrate.TokenEnd; token = tokens.Next() {
		digits, isParameter := strings.CutPrefix(sql[token.Start:token.End], "$")
		number, err := strconv.Atoi(digits)
		if !isParameter || token.Kind != pgmigrate.TokenOther || err != nil {
			continue
		}
		if number < 1 || number > len(args) {
			return "", fmt.Errorf("the text names $%d and has %d arguments", number, len(args))
		}
		used[number-1] = true
		text.WriteString(sql[written:token.Start])
		text.WriteString(literals[number-1])
		written = token.End
	}
	if at := tokens.FailAt(); at >= 0 {
		return "", fmt.Errorf("the text cannot be read at byte %d", at)
	}
	if unused := slices.Index(used, false); unused >= 0 {
		return "", fmt.Errorf("the text names no $%d", unused+1)
	}
	text.WriteString(sql[written:])
	return text.String(), nil
}

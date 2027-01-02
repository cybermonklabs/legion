//go:build testhooks

package store

import (
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5/pgtype"
)

// WithLiterals is sql with each parameter ($1) replaced by its argument as a literal, for a statement
// whose plan needs the value in the text. It finds the parameters with PostgreSQL's lexer, writes each
// value as text as pgx's simple protocol does, and quotes it with QuoteLiteral, so the literals hold
// whatever the connection's standard_conforming_strings; the pool and its transactions also require
// it on for each send.
func WithLiterals(sql string, args ...any) (string, error) {
	types := pgtype.NewMap()
	literals := make([]string, len(args))
	for i, arg := range args {
		value, err := types.Encode(0, pgtype.TextFormatCode, arg, []byte{})
		if err != nil {
			return "", fmt.Errorf("write argument $%d as a literal: %w", i+1, err)
		}
		literals[i] = "null"
		if value != nil {
			literals[i] = QuoteLiteral(string(value))
		}
	}
	used := make([]bool, len(args))
	text, err := replaceParameters(sql, len(args), func(number int) string {
		used[number-1] = true
		return literals[number-1]
	})
	if err != nil {
		return "", err
	}
	if unused := slices.Index(used, false); unused >= 0 {
		return "", fmt.Errorf("the text names no $%d", unused+1)
	}
	return text, nil
}

package api

import (
	"context"
	"strings"
)

const caseKeysTable = "steps"

// corpus: writes/admitted-built-read-case-end-piece
func readCaseKeys(ctx context.Context, q queryer, named bool) error {
	_, err := q.Exec(ctx, caseKeysStatement(caseKeysTable, named))
	return err
}

func caseKeysStatement(table string, named bool) string {
	if named {
		return "select case when key is not null then key" + " end from " + table
	}
	return "select key from " + table
}

// corpus: writes/built-read-case-end-piece-beside-a-leaf
func readLeafCaseKeys(ctx context.Context, q queryer, named bool) error {
	_, err := q.Exec(ctx, leafCaseKeysStatement(caseKeysTable, named))
	return err
}

func leafCaseKeysStatement(table string, named bool) string {
	if named {
		return "select case when key is not null then " + strings.ToUpper(table) + " end from " + table
	}
	return "select key from " + table
}

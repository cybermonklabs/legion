package pgx

import (
	"context"
	"strings"
)

type Tx interface {
	Exec(ctx context.Context, sql string) error
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
}

type Identifier []string

func (ident Identifier) Sanitize() string {
	parts := make([]string, len(ident))
	for i := range ident {
		parts[i] = `"` + strings.ReplaceAll(ident[i], `"`, `""`) + `"`
	}
	return strings.Join(parts, ".")
}

// Package pgxpool stands in for pgx's pool, whose QueryRow the census reads at its call sites.
package pgxpool

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type Pool struct{}

func (*Pool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row { return nil }

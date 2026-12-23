// Package store stands in for the store: the shared pool, which a queryer may hold.
package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Pool is the shared pool.
type Pool struct{}

func (*Pool) Exec(ctx context.Context, sql string, args ...any) error       { return nil }
func (*Pool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row { return nil }
func (*Pool) SendBatch(ctx context.Context, batch any) error                { return nil }
func (*Pool) Begin(ctx context.Context) (pgx.Tx, error)                     { return nil, nil }

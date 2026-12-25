// Package store stands in for the module's store package in the nostop tree: its Pool and its
// Queryer, types program.DatabaseReceivers names, whose statement methods are the database's own,
// and a Queryer that sends its reads at a cut.
package store

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Pool sends its statements on pgx's pool.
type Pool struct{ pool *pgxpool.Pool }

// Query sends sql on the pool.
func (p *Pool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return p.pool.Query(ctx, sql, args...)
}

// Queryer reads rows.
type Queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

type cutQueryer struct{ pool *pgxpool.Pool }

func (q cutQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return q.pool.Query(ctx, sql, args...)
}

// Package pgxpool stands in for pgx's pool, whose statement methods the rule reads at their call
// sites.
package pgxpool

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Pool is a pool of connections.
type Pool struct{}

func (*Pool) Exec(ctx context.Context, sql string, args ...any) error            { return nil }
func (*Pool) Query(ctx context.Context, sql string, args ...any) error           { return nil }
func (*Pool) QueryRow(ctx context.Context, sql string, args ...any) error        { return nil }
func (*Pool) SendBatch(ctx context.Context, batch any) error                     { return nil }
func (*Pool) CopyFrom(ctx context.Context, table string) error                   { return nil }
func (*Pool) Begin(ctx context.Context) (pgx.Tx, error)                          { return nil, nil }
func (*Pool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) { return nil, nil }

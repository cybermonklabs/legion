// Package pgxpool stands in for pgx's pool, whose statement methods the rule reads at their call
// sites.
package pgxpool

import "context"

// ReadOnly is the access mode of a read-only transaction.
const ReadOnly = "read only"

// TxOptions are a transaction's options.
type TxOptions struct{ AccessMode string }

// Pool is a pool of connections.
type Pool struct{}

func (*Pool) Exec(ctx context.Context, sql string, args ...any) error     { return nil }
func (*Pool) Query(ctx context.Context, sql string, args ...any) error    { return nil }
func (*Pool) QueryRow(ctx context.Context, sql string, args ...any) error { return nil }
func (*Pool) Begin(ctx context.Context) error                             { return nil }
func (*Pool) BeginTx(ctx context.Context, options TxOptions) error        { return nil }
func (*Pool) SendBatch(ctx context.Context, batch any) error              { return nil }
func (*Pool) CopyFrom(ctx context.Context, table string) error            { return nil }

// Conn is one connection the pool hands out.
type Conn struct{}

func (*Conn) Exec(ctx context.Context, sql string, args ...any) error { return nil }

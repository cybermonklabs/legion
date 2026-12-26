// Package pgx stands in for pgx, whose connection's statement methods the rule reads at their
// call sites, and whose transaction runs a statement inside itself.
package pgx

import "context"

// Row is a row a QueryRow returns.
type Row interface{ Scan(dest ...any) error }

// Conn is one connection.
type Conn struct{}

func (*Conn) QueryRow(ctx context.Context, sql string, args ...any) Row { return nil }
func (*Conn) Exec(ctx context.Context, sql string, args ...any) error   { return nil }

// Tx is a transaction: it has a Commit.
type Tx interface {
	Query(ctx context.Context, sql string, args ...any) error
	QueryRow(ctx context.Context, sql string, args ...any) Row
	Commit(ctx context.Context) error
}

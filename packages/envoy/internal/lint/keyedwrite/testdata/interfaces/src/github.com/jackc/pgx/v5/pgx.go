// Package pgx stands in for pgx: a transaction, which runs a statement inside itself.
package pgx

import "context"

// Row is a row a QueryRow returns.
type Row interface{ Scan(dest ...any) error }

// Tx is a transaction: it has a Commit.
type Tx interface {
	Exec(ctx context.Context, sql string, args ...any) error
	QueryRow(ctx context.Context, sql string, args ...any) Row
	SendBatch(ctx context.Context, batch any) error
	Commit(ctx context.Context) error
}

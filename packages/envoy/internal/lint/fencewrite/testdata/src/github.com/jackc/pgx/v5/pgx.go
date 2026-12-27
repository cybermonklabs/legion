// Package pgx stands in for pgx: a transaction runs a statement inside itself, and BeginFunc and
// BeginTxFunc begin one on the pool they are handed.
package pgx

import "context"

// ReadOnly is the access mode of a read-only transaction.
const ReadOnly = "read only"

// TxOptions are a transaction's options.
type TxOptions struct{ AccessMode string }

// Tx is a transaction: it has a Commit.
type Tx interface {
	Exec(ctx context.Context, sql string, args ...any) error
	Commit(ctx context.Context) error
}

// BeginFunc runs fn in a transaction db begins on ctx.
func BeginFunc(ctx context.Context, db interface {
	Begin(ctx context.Context) (Tx, error)
}, fn func(Tx) error) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// BeginTxFunc runs fn in a transaction db begins on ctx with options.
func BeginTxFunc(ctx context.Context, db interface {
	BeginTx(ctx context.Context, options TxOptions) (Tx, error)
}, options TxOptions, fn func(Tx) error) error {
	tx, err := db.BeginTx(ctx, options)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

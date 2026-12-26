// Package deliverystore owns delivery SQL and converts stored rows into delivery records.
package deliverystore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Beginner opens a classed platform transaction or a savepoint of one.
type Beginner interface {
	Begin(context.Context) (pgx.Tx, error)
}

// WithTx reuses a caller's transaction and otherwise commits one operation in its own transaction.
func WithTx[T any](ctx context.Context, db any, operation func(pgx.Tx) (T, error)) (T, error) {
	if tx, ok := db.(pgx.Tx); ok {
		return operation(tx)
	}
	var zero T
	beginner, ok := db.(Beginner)
	if !ok {
		return zero, fmt.Errorf("delivery store: %T cannot open a platform transaction", db)
	}
	tx, err := beginner.Begin(ctx)
	if err != nil {
		return zero, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	result, err := operation(tx)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(ctx); err != nil {
		return zero, err
	}
	return result, nil
}

// Do reuses a caller's transaction and otherwise commits one operation in its own transaction.
func Do(ctx context.Context, db any, operation func(pgx.Tx) error) error {
	_, err := WithTx(ctx, db, func(tx pgx.Tx) (struct{}, error) {
		return struct{}{}, operation(tx)
	})
	return err
}

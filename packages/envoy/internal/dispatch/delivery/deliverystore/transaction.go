// Package deliverystore owns delivery SQL and converts stored rows into delivery records.
package deliverystore

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Do runs statements that must commit together: in db where it is the caller's transaction, else in
// a transaction of their own. A single statement that needs no such grouping goes through store.RunOn.
func Do(ctx context.Context, db any, operation func(pgx.Tx) error) error {
	switch db := db.(type) {
	case pgx.Tx:
		return operation(db)
	case *store.Pool:
		return pgx.BeginFunc(ctx, db, operation)
	}
	return fmt.Errorf("delivery store: %T is neither the store's pool nor a transaction", db)
}

const apartRollbackBound = 2 * time.Second

// doApart commits what a GitHub read found in a transaction of its own, outside the caller's write
// attempt and commit steps, so the caller's write keeps or loses nothing with it. Its rollback runs
// on a context of its own, which returns the connection to the pool where the caller's has ended.
func doApart(ctx context.Context, pool *store.Pool, operation func(pgx.Tx) error) error {
	tx, err := pool.Begin(store.WithoutAttempt(ctx))
	if err != nil {
		return err
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), apartRollbackBound)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	if err := operation(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Package store stands in for a store package of the module, which the census reads from its
// summary: a sentinel that holds pgx.ErrNoRows, a value use of pgx.ErrNoRows, and a read's own
// not-found.
package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrMissing is a key no row holds, pgx.ErrNoRows wrapped.
var ErrMissing = fmt.Errorf("store: the key holds no row: %w", pgx.ErrNoRows)

// Lookup answers ErrMissing for an empty key.
func Lookup(key string) error {
	if key == "" {
		return ErrMissing
	}
	return nil
}

// Missing answers pgx.ErrNoRows itself for a key it takes for missing.
func Missing(key string) error {
	if key == "missing" {
		return pgx.ErrNoRows
	}
	return nil
}

type batchRow struct{ found bool }

// Scan answers pgx.ErrNoRows where the batch's statement returned no row: its read's own.
func (b batchRow) Scan(dest ...any) error {
	if !b.found {
		return pgx.ErrNoRows
	}
	return nil
}

// ReadBatch reads key's row through a batchRow.
func ReadBatch(key string) error { return batchRow{found: key != ""}.Scan() }

var pool *pgxpool.Pool

// Insert inserts a row of key, whose second insert violates rows_key_key.
func Insert(ctx context.Context, key string) error {
	_, err := pool.Exec(ctx, "insert into rows (key) values ($1)", key)
	return err
}

// Owner names a lock's owner.
type Owner struct{ Kind, Key string }

// LockOwnerAndRead takes owner's lock, then runs read behind it and scans its one row into dest:
// read's not-found comes back as Scan answers it, which each call reads as its own read. It hands
// its statement on to LockOwnersAndRead, so the read is its callers', never its own.
func LockOwnerAndRead(ctx context.Context, tx pgx.Tx, owner Owner, read string, args []any, dest ...any) error {
	return LockOwnersAndRead(ctx, tx, []Owner{owner}, read, args, dest...)
}

// LockOwnersAndRead is LockOwnerAndRead for the locks of several owners.
func LockOwnersAndRead(ctx context.Context, tx pgx.Tx, owners []Owner, read string, args []any, dest ...any) error {
	batch := &pgx.Batch{}
	for _, owner := range owners {
		batch.Queue("select pg_advisory_xact_lock(hashtext($1))", owner.Key)
	}
	batch.Queue(read, args...)
	return (&guardedRead{dest: dest}).scan(tx.SendBatch(ctx, batch))
}

// guardedRead is the read LockOwnerAndRead runs behind the lock.
type guardedRead struct{ dest []any }

// scan scans the read's row into its destinations.
func (read *guardedRead) scan(results pgx.BatchResults) error {
	err := results.QueryRow().Scan(read.dest...)
	if closeErr := results.Close(); err == nil {
		err = closeErr
	}
	return err
}

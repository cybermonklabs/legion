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

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

var snapshotOptions = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

// Snapshot opens a repeatable-read transaction that accepts only reads, on the shared pool.
func (p *Pool) Snapshot(ctx context.Context) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	tx, err := beginTransaction(ctx, p.pool, snapshotOptions, true)
	if err != nil {
		return nil, err
	}
	tx.(*classedTx).release = hold(ctx)
	return tx, nil
}

// SnapshotOn opens a Snapshot on a separate pool or a connection the caller already holds.
func SnapshotOn(ctx context.Context, db interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}) (pgx.Tx, error) {
	return beginTransaction(ctx, db, snapshotOptions, true)
}

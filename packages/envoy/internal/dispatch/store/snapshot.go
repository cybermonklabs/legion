package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

var snapshotOptions = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

// Snapshot opens a classed REPEATABLE READ READ ONLY transaction on the shared pool.
// It accepts only Read statements and refuses settings that can change its transaction mode.
func (p *Pool) Snapshot(ctx context.Context) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.begin(ctx, snapshotOptions, true)
}

// SnapshotOn opens a Snapshot on a separate pool or a connection the caller already holds.
func SnapshotOn(ctx context.Context, db transactionBeginner) (pgx.Tx, error) {
	return beginTransaction(ctx, db, snapshotOptions, true)
}

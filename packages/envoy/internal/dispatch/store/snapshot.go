package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

var snapshotOptions = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

// Snapshot opens a classed REPEATABLE READ READ ONLY transaction on the shared pool.
// It refuses mode-changing settings and accepts Read statements, plus LockForSnapshot before its first read.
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

// LockForSnapshot records and takes relation's ACCESS SHARE lock before tx's first read.
// LOCK takes no snapshot, so a migration holding a stronger lock commits before that snapshot
// or waits for tx to end. relation is a single unqualified relation name.
func LockForSnapshot(ctx context.Context, tx pgx.Tx, relation string) error {
	classed, ok := tx.(*classedTx)
	if !ok || !classed.state.snapshot {
		return &RefusedMethodError{Method: "LockForSnapshot outside a Snapshot"}
	}
	_, err := classed.exec(ctx, `lock table `+pgx.Identifier{relation}.Sanitize()+` in access share mode`, nil, true)
	return err
}

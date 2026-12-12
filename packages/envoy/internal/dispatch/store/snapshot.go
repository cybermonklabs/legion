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

// LockForSnapshot takes relation's ACCESS SHARE lock, the lock every read of it takes, in tx, a
// Snapshot that has run no read yet, whose own statements refuse a Lock. LOCK takes no snapshot,
// so the snapshot tx's first read takes is taken once the lock is held: a migration that holds a
// stronger lock on relation commits before that snapshot or waits for tx to end (graphcensus'
// openCensusSnapshot). relation is a name the caller writes, never input.
func LockForSnapshot(ctx context.Context, tx pgx.Tx, relation string) error {
	classed, ok := tx.(*classedTx)
	if !ok || !classed.state.snapshot {
		return &RefusedMethodError{Method: "LockForSnapshot outside a Snapshot"}
	}
	_, err := classed.inner.Exec(ctx, `lock table `+relation+` in access share mode`)
	return err
}

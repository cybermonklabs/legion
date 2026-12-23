package store

import (
	"context"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"
)

var snapshotOptions = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

// Snapshot opens a classed REPEATABLE READ READ ONLY transaction on the pool Begin uses (pgxFor).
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

// exportedSnapshot is the form of an id pg_export_snapshot answers.
var exportedSnapshot = regexp.MustCompile(`^[0-9A-F]+-[0-9A-F]+-[0-9]+$`)

// ImportSnapshotError is ImportSnapshot's refusal, which sends nothing.
type ImportSnapshotError struct{ Reason string }

func (e *ImportSnapshotError) Error() string { return "store: a snapshot's import " + e.Reason }

// ImportSnapshot has tx, a Snapshot, read the snapshot another transaction exported
// (pg_export_snapshot answered id), so the two read one snapshot. It is a Snapshot's one way to
// send SET TRANSACTION SNAPSHOT, which a Snapshot refuses as SQL (asof.LeavesReadOnly) and
// PostgreSQL takes only before the transaction's first query. It refuses, sending nothing, a
// transaction that is no Snapshot, a savepoint, a Snapshot at a cut or one that has sent a
// statement, and an id not in the exported form. SET takes no parameter, so the id goes as a
// literal. The text differs with each id, so it is recorded with its class, Read, without the
// class cache, which would keep each distinct text (classCacheBound).
func ImportSnapshot(ctx context.Context, tx pgx.Tx, id string) error {
	t, ok := tx.(*classedTx)
	if !ok || !t.state.snapshot {
		return &ImportSnapshotError{Reason: "needs a Snapshot"}
	}
	if err := t.refusal(); err != nil {
		return err
	}
	switch {
	case t.parent != nil:
		return &ImportSnapshotError{Reason: "is refused in a savepoint"}
	case t.state.atCut:
		return &ImportSnapshotError{Reason: "is refused at a cut, which reads its own snapshot"}
	case t.state.sent:
		return &ImportSnapshotError{Reason: "must be the Snapshot's first statement"}
	case !exportedSnapshot.MatchString(id):
		return &ImportSnapshotError{Reason: fmt.Sprintf("refuses %q, which is no exported snapshot id", id)}
	}
	statement := RanStatement{SQL: "set transaction snapshot '" + id + "'", Class: Read}
	t.state.record(statement)
	observation := startObservation(ctx, t.inner, statement)
	tag, err := t.inner.Exec(ctx, statement.SQL)
	observation.finish(tag, err)
	t.state.attempt.refused(err, AtStatement)
	return err
}

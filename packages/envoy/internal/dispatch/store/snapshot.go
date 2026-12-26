package store

import (
	"context"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"
)

var snapshotOptions = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

func (p *Pool) Snapshot(ctx context.Context) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.begin(ctx, snapshotOptions, true)
}

func SnapshotOn(ctx context.Context, db transactionBeginner) (pgx.Tx, error) {
	return beginTransaction(ctx, db, snapshotOptions, true)
}

var exportedSnapshot = regexp.MustCompile(`^[0-9A-F]+-[0-9A-F]+-[0-9]+$`)

type ImportSnapshotError struct{ Reason string }

func (e *ImportSnapshotError) Error() string { return "store: a snapshot's import " + e.Reason }

func ImportSnapshot(ctx context.Context, tx pgx.Tx, id string) error {
	t, ok := tx.(*classedTx)
	if !ok || !t.state.snapshot {
		return &ImportSnapshotError{Reason: "needs a Snapshot"}
	}
	driverCtx, release, err := t.enter(ctx)
	if err != nil {
		return err
	}
	defer release()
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
	observation := startObservation(driverCtx, t.inner, statement)
	tag, err := t.inner.Exec(driverCtx, statement.SQL)
	observation.finish(tag, err)
	t.state.attempt.refused(err, AtStatement)
	return err
}

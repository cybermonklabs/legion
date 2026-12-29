package store

import (
	"context"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"
)

var snapshotOptions = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

func newSnapshotState() *transactionState {
	return &transactionState{readOnly: true, snapshot: true, release: func() {}, releaseConn: func() {}}
}

// Snapshot opens a read-only repeatable-read transaction. It refuses non-Read statements,
// settings that asof.Bind refuses, and changes of transaction_isolation before sending them.
// Its savepoints keep those refusals.
func (p *Pool) Snapshot(ctx context.Context) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.conn.BeginTx(ctx, BeginOptions{TxOptions: snapshotOptions, Snapshot: true})
}

// SnapshotError is a statement that a Snapshot refused before sending it.
// Class Read identifies a forbidden setting or change of isolation.
type SnapshotError struct{ Class Class }

func (e *SnapshotError) Error() string {
	if e.Class == Read {
		return "store: a Snapshot refuses a setting that changes its read-only repeatable-read view"
	}
	return fmt.Sprintf("store: a Snapshot refuses a statement of the class %s", e.Class)
}

func refuseInSnapshot(statement statementClass) error {
	if statement.class != Read || statement.setsUnbound {
		return &SnapshotError{Class: statement.class}
	}
	return nil
}

var exportedSnapshot = regexp.MustCompile(`^[0-9A-F]+-[0-9A-F]+-[0-9]+$`)

// ImportSnapshotError is an import refused before anything was sent.
type ImportSnapshotError struct{ Reason string }

func (e *ImportSnapshotError) Error() string { return "store: ImportSnapshot " + e.Reason }

// ImportSnapshot imports id's exported view into a root Snapshot before its first statement.
// The exporting transaction must remain open until the import succeeds.
func ImportSnapshot(ctx context.Context, tx pgx.Tx, id string) error {
	importer, ok := tx.(*classedTx)
	if !ok || importer == nil || importer.state == nil || !importer.state.snapshot {
		return &ImportSnapshotError{Reason: "takes a Snapshot"}
	}
	if !exportedSnapshot.MatchString(id) {
		return &ImportSnapshotError{Reason: fmt.Sprintf("takes the id of an exported snapshot, not %q", id)}
	}
	if _, err := importer.sendsOn(); err != nil {
		return err
	}
	if importer.parent != nil {
		return &ImportSnapshotError{Reason: "refuses a savepoint"}
	}
	if importer.state.snapshotStarted {
		return &ImportSnapshotError{Reason: "must be the Snapshot's first statement"}
	}
	importer.state.snapshotStarted = true
	defer importer.state.send()()
	_, err := importer.inner.Exec(ctx, "set transaction snapshot '"+id+"'")
	return err
}

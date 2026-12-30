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

// Snapshots opens read-only repeatable-read transactions.
type Snapshots interface {
	Snapshot(ctx context.Context) (pgx.Tx, error)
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

// InSnapshot commits read's Snapshot when read succeeds, and rolls it back otherwise.
func (p *Pool) InSnapshot(ctx context.Context, read func(pgx.Tx) error) error {
	tx, err := p.Snapshot(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := read(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SnapshotConn owns a dedicated connection that exposes only Snapshot transactions.
type SnapshotConn struct{ conn *pgx.Conn }

// ConnectSnapshots opens a dedicated connection for Snapshot reads.
func ConnectSnapshots(ctx context.Context, databaseURL, applicationName string) (*SnapshotConn, error) {
	conn, err := Connect(ctx, databaseURL, applicationName)
	if err != nil {
		return nil, err
	}
	return &SnapshotConn{conn: conn}, nil
}

// Snapshot opens a Snapshot on the dedicated connection.
func (c *SnapshotConn) Snapshot(ctx context.Context) (pgx.Tx, error) {
	if err := refuseTextSettings(c.conn); err != nil {
		return nil, err
	}
	tx, err := c.conn.BeginTx(ctx, snapshotOptions)
	if err != nil {
		return nil, err
	}
	return newClassedTx(ctx, tx, newSnapshotState()), nil
}

// Close closes the dedicated connection.
func (c *SnapshotConn) Close(ctx context.Context) error { return c.conn.Close(ctx) }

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

package store

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var snapshotOptions = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

func newSnapshotState() *transactionState {
	return &transactionState{readOnly: true, snapshot: true, release: func() {}, releaseConn: func() {}}
}

// Snapshots opens Snapshots: a Pool does, and so does a connection of its own (ConnSnapshots).
type Snapshots interface {
	Snapshot(ctx context.Context) (pgx.Tx, error)
}

// Snapshot opens a transaction whose reads all see the database as it stood at the first of them. It
// is REPEATABLE READ and READ ONLY, and it refuses, before it sends anything, a statement of any class
// but Read and a setting that asof.Bind does not admit (SnapshotError), alone or in a batch. A
// savepoint of a Snapshot is a Snapshot.
func (p *Pool) Snapshot(ctx context.Context) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.conn.BeginTx(ctx, BeginOptions{TxOptions: snapshotOptions, Snapshot: true})
}

// InSnapshot runs read in a Snapshot, which it commits where read succeeds and rolls back where it fails.
func (p *Pool) InSnapshot(ctx context.Context, read func(tx pgx.Tx) error) error {
	tx, err := p.Snapshot(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := read(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SnapshotOn opens a Snapshot on pool, a pool that a Pool keeps apart from its shared one (Rooms,
// Compaction). Its session may sit idle for idle and IdleTransactionTimeout more, as AllowIdle allows
// it. That bound goes with the begin in one message, so it holds before the first statement and costs
// no round trip.
func SnapshotOn(ctx context.Context, pool *pgxpool.Pool, idle time.Duration) (pgx.Tx, error) {
	conn, err := checkedConn(ctx, pool)
	if err != nil {
		return nil, err
	}
	options := snapshotOptions
	options.BeginQuery = beginText(snapshotOptions) + "; " + AllowIdleSetting(idle)
	return beginOn(ctx, conn, options, newSnapshotState())
}

// ConnSnapshots opens Snapshots on Conn, a connection that Connect gave and that no pool holds.
type ConnSnapshots struct{ Conn *pgx.Conn }

// Snapshot opens a Snapshot on the connection.
func (c ConnSnapshots) Snapshot(ctx context.Context) (pgx.Tx, error) {
	if err := refuseTextSettings(c.Conn); err != nil {
		return nil, err
	}
	tx, err := c.Conn.BeginTx(ctx, snapshotOptions)
	if err != nil {
		return nil, err
	}
	return newClassedTx(ctx, tx, newSnapshotState()), nil
}

// SnapshotError is a statement that a Snapshot refused before it was sent: one of Class or, where Class
// is Read, a setting that asof.Bind does not admit.
type SnapshotError struct{ Class Class }

func (e *SnapshotError) Error() string {
	if e.Class == Read {
		return "store: a Snapshot refuses a setting that asof.Bind does not admit"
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

// ImportSnapshotError is an import that was refused before anything was sent.
type ImportSnapshotError struct{ Reason string }

func (e *ImportSnapshotError) Error() string { return "store: ImportSnapshot " + e.Reason }

// ImportSnapshot lets tx, a Snapshot that has read nothing yet, read what the transaction that exported
// id (pg_export_snapshot) reads. The exporter must still be open.
func ImportSnapshot(ctx context.Context, tx pgx.Tx, id string) error {
	importer, ok := tx.(*classedTx)
	if !ok || !importer.state.snapshot {
		return &ImportSnapshotError{Reason: "takes a Snapshot"}
	}
	if !exportedSnapshot.MatchString(id) {
		return &ImportSnapshotError{Reason: fmt.Sprintf("takes the id of an exported snapshot, not %q", id)}
	}
	if _, err := importer.sendsOn(); err != nil {
		return err
	}
	_, err := importer.inner.Exec(ctx, "set transaction snapshot '"+id+"'")
	return err
}

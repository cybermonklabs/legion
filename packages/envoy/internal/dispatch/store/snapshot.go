package store

import (
	"context"
	"fmt"
	"regexp"
	"time"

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
	return SnapshotsOn(conn), nil
}

// SnapshotsOn opens Snapshots on conn, which its caller may use for other work between them.
func SnapshotsOn(conn *pgx.Conn) *SnapshotConn { return &SnapshotConn{conn: conn} }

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

// ImportSnapshotError is an import refused before anything was sent, since ID is no id that PostgreSQL
// gives an exported snapshot.
type ImportSnapshotError struct{ ID string }

func (e *ImportSnapshotError) Error() string {
	return fmt.Sprintf("store: %q is no id of an exported snapshot", e.ID)
}

// ImportSnapshot opens a Snapshot of the view that another transaction exported under id. That transaction
// must stay open until ImportSnapshot returns. SET TRANSACTION SNAPSHOT takes no parameter, so keep the check
// of the snapshot id's form in importSnapshot, the helper that ImportSnapshot, ImportSnapshotWithin and
// ImportSnapshotAtOnce call, which keeps any other text out of the statement.
func (p *Pool) ImportSnapshot(ctx context.Context, id string) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.importSnapshot(ctx, id, BeginOptions{})
}

// ImportSnapshotWithin is ImportSnapshot with at most wait for the connection, and with settings behind the
// import in the message of the begin, judged as BeginSet's are. The begin itself runs under ctx alone, since
// pgx closes a connection whose context ends in the middle of a statement.
func (p *Pool) ImportSnapshotWithin(ctx context.Context, wait time.Duration, id, settings string) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.importSnapshot(ctx, id, BeginOptions{AcquireWait: wait, Settings: settings})
}

// ImportSnapshotAtOnce is ImportSnapshot on a connection that is free at once: where it would wait for one
// or open one, it answers ErrAcquireWait or the end of acquireCtx.
func (p *Pool) ImportSnapshotAtOnce(ctx, acquireCtx context.Context, id string) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	return p.importSnapshot(WithAcquireBound(ctx, acquireCtx), id, BeginOptions{})
}

func (p *Pool) importSnapshot(ctx context.Context, id string, options BeginOptions) (pgx.Tx, error) {
	if !exportedSnapshot.MatchString(id) {
		return nil, &ImportSnapshotError{ID: id}
	}
	options.TxOptions, options.Snapshot, options.Import = snapshotOptions, true, id
	return p.conn.BeginTx(ctx, options)
}

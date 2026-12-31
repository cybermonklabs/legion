package store

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/poolguard"
)

func withSettings(options pgx.TxOptions, settings string) pgx.TxOptions {
	if settings != "" {
		options.BeginQuery = beginSQL(options) + "; " + settings
	}
	return options
}

// BeginSet opens a transaction as BeginTx does and sends settings, such as StatementTimeoutSetting's,
// in one message behind the begin, so each bound that they set holds from the start.
func (p *Pool) BeginSet(ctx context.Context, options pgx.TxOptions, settings string) (pgx.Tx, error) {
	return p.BeginTx(ctx, withSettings(options, settings))
}

// AsideFromRequest is ctx for a write that a request makes beside what it was asked for, such as the
// record of a check, what GitHub answered or the settlement of a document before its issue closes.
// Its transactions take none of the request's steps but the Legion fence's (WithFenceStep), so such a
// write of a deposed daemon is refused too, and none is held to the check of the request's writes
// (WithBeforeWrite). It can commit before the request's own: if it marked the request's key, a crash
// between the two would answer the repeat KEY_COMMITTED for a write nobody made. Nor does it end the
// limit on the request's waits for its turn (WithTurnRequest).
func AsideFromRequest(ctx context.Context) context.Context { return WithoutBeforeCommit(ctx) }

func pgxConnOf(tx pgx.Tx) *pgx.Conn {
	tx = unwrapped(tx)
	if tx == nil {
		return nil
	}
	return tx.Conn()
}

// BackendPID is the backend process id, or zero when tx has no connection.
func BackendPID(tx pgx.Tx) uint32 {
	if conn := pgxConnOf(tx); conn != nil {
		return conn.PgConn().PID()
	}
	return 0
}

// TxStatus is what tx's connection says of its transaction: 'T' while it stands, 'E' once a
// statement of it failed, 'I' when there is none.
func TxStatus(tx pgx.Tx) byte {
	if conn := pgxConnOf(tx); conn != nil {
		return conn.PgConn().TxStatus()
	}
	return 'I'
}

// ConnClosed is whether tx's connection is gone. A stand-in that has no connection answers false.
func ConnClosed(tx pgx.Tx) bool {
	conn := pgxConnOf(tx)
	return conn != nil && conn.IsClosed()
}

// RollbackAndRelease ends savepoint as its Rollback does. The savepoint stays open in Postgres until the
// transaction ends.
func RollbackAndRelease(ctx context.Context, savepoint pgx.Tx) error {
	for tx := savepoint; ; {
		if open, ok := tx.(interface {
			RollbackAndRelease(ctx context.Context) error
		}); ok {
			return open.RollbackAndRelease(ctx)
		}
		wrapped, ok := tx.(WrappedTx)
		if !ok {
			return savepoint.Rollback(ctx)
		}
		tx = wrapped.Unwrapped()
	}
}

// Snapshots opens read-only repeatable-read transactions.
type Snapshots interface {
	Snapshot(ctx context.Context) (pgx.Tx, error)
}

func tracked(tx pgx.Tx, err error) (pgx.Tx, error) {
	if _, wrapped := tx.(WrappedTx); wrapped || err != nil {
		return tx, err
	}
	return &trackedTx{Tx: tx}, nil
}

// Snapshot opens a read-only repeatable-read transaction. It takes none of the request's steps but the
// Legion fence's (AsideFromRequest): the step that marks the request's key would fail in it. Its end keeps
// the connection where ctx is cancelled (Commit, Rollback).
func (p *Pool) Snapshot(ctx context.Context) (pgx.Tx, error) {
	return tracked(p.BeginTx(AsideFromRequest(ctx), readSnapshotOptions))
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
	return c.conn.BeginTx(ctx, readSnapshotOptions)
}

// Close closes the dedicated connection.
func (c *SnapshotConn) Close(ctx context.Context) error { return c.conn.Close(ctx) }

var exportedSnapshot = regexp.MustCompile(`^[0-9A-F]+-[0-9A-F]+-[0-9]+$`)

// ImportSnapshotError is an import refused before anything was sent, since ID is no id that PostgreSQL
// gives an exported snapshot.
type ImportSnapshotError struct{ ID string }

func (e *ImportSnapshotError) Error() string {
	return fmt.Sprintf("store: %q is no id of an exported snapshot", e.ID)
}

func importing(id, settings string) (pgx.TxOptions, error) {
	if !exportedSnapshot.MatchString(id) {
		return pgx.TxOptions{}, &ImportSnapshotError{ID: id}
	}
	return withSettings(withSettings(readSnapshotOptions, "set transaction snapshot "+QuoteLiteral(id)), settings), nil
}

// ImportSnapshot opens a Snapshot of the view that another transaction exported under id. That transaction
// must stay open until ImportSnapshot returns.
func (p *Pool) ImportSnapshot(ctx context.Context, id string) (pgx.Tx, error) {
	options, err := importing(id, "")
	if err != nil {
		return nil, err
	}
	return tracked(p.BeginTx(AsideFromRequest(ctx), options))
}

// ImportSnapshotWithin is ImportSnapshot with at most wait for the connection, and with settings behind the
// import in the message of the begin. It takes the connection as Acquire does. The begin itself runs under
// ctx alone, since pgx closes a connection whose context ends in the middle of a statement.
func (p *Pool) ImportSnapshotWithin(ctx context.Context, wait time.Duration, id, settings string) (pgx.Tx, error) {
	options, err := importing(id, settings)
	if err != nil {
		return nil, err
	}
	acquiring, stop := context.WithTimeout(ctx, wait)
	defer stop()
	conn, err := p.Acquire(acquiring)
	if err != nil {
		return nil, err
	}
	held := &trackedTx{release: poolguard.Hold(ctx), releaseConn: conn.Release}
	if held.Tx, err = conn.BeginTx(ctx, options); err != nil {
		held.end()
		return nil, err
	}
	return held, nil
}

// TakeReadSnapshot takes and marks a connection without beginning a transaction. Begin sends the opening
// batch, and nothing is sent before it. Commit, Rollback and Release each return the connection. The
// rollback of a transaction that is still open then takes at most rollbackBound. A request pool refuses it.
func (p *Pool) TakeReadSnapshot(ctx context.Context, rollbackBound time.Duration) (*ReadSnapshot, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	if err := p.conn.CheckContext(ctx, "TakeReadSnapshot"); err != nil {
		return nil, err
	}
	conn, err := p.pgxFor(ctx).Acquire(ctx)
	if err != nil {
		return nil, err
	}
	return &ReadSnapshot{tx: &boundedTx{rollbackBound: rollbackBound}, conn: conn, release: poolguard.Hold(ctx)}, nil
}

// Begin opens the Snapshot and runs first in the same exchange on its held connection.
func (s *ReadSnapshot) Begin(ctx context.Context, first *pgx.Batch) error {
	taken, ok := s.tx.(*boundedTx)
	if !ok || taken.Tx != nil {
		return pgx.ErrTxClosed
	}
	opening := &pgx.Batch{}
	opening.BeginTx(readSnapshotOptions)
	opening.QueuedQueries = append(opening.QueuedQueries, first.QueuedQueries...)
	results := s.conn.SendBatch(ctx, opening)
	taken.Tx = results.Tx()
	return results.Close()
}

// Release rolls back an open transaction and returns the connection, even if ctx is cancelled.
func (s *ReadSnapshot) Release(ctx context.Context) { s.Rollback(ctx) }

type boundedTx struct {
	pgx.Tx
	rollbackBound time.Duration
}

func (t *boundedTx) Rollback(ctx context.Context) error {
	if t.Tx == nil {
		return pgx.ErrTxClosed
	}
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), t.rollbackBound)
	defer cancel()
	return t.Tx.Rollback(rollback)
}

// ReleaseAsNew releases conn, which Acquire lent, for the pool's next transaction. The caller holds no
// transaction and no session lock on conn, and sends nothing on it afterwards, nor on the *pgx.Conn under
// it: that would run beside the statements of the next holder.
func ReleaseAsNew(_ context.Context, conn *pgxpool.Conn) { conn.Release() }

// FreeLockAsNew frees the session lock that conn, which Acquire lent, holds, with unlock and args as
// duty.FreeSessionLock does, and then gives conn back as ReleaseAsNew does, under the same terms. It closes
// conn where the unlock fails.
func FreeLockAsNew(_ context.Context, conn *pgxpool.Conn, unlock string, args ...any) error {
	return duty.FreeSessionLock(conn, unlock, args...)
}

// FreeUnlockAsNew is FreeLockAsNew for the session lock of a registry take, which it frees through unlock as
// duty.FreeSessionUnlock does.
func FreeUnlockAsNew(_ context.Context, conn *pgxpool.Conn, unlock advisorystore.Unlock) error {
	return duty.FreeSessionUnlock(conn, unlock)
}

// JudgedConn is one connection for several statements of its holder. It never gives the connection itself.
type JudgedConn struct{ conn *pgxpool.Conn }

// AcquireJudged takes a pooled connection that the caller holds until it releases it. A request pool gives
// one of the system pool for the server's own work (WithSystemWork), and refuses every other caller.
func (p *Pool) AcquireJudged(ctx context.Context) (*JudgedConn, error) {
	if carried, _ := ctx.Value(scopeKey{}).(*scope); p.request != nil && carried != nil && carried.system {
		return p.request.system.AcquireJudged(ctx)
	}
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	if err := p.conn.CheckContext(ctx, "AcquireJudged"); err != nil {
		return nil, err
	}
	conn, err := p.pgxFor(ctx).Acquire(ctx)
	if err != nil {
		return nil, err
	}
	return &JudgedConn{conn: conn}, nil
}

// Query sends sql as QueryRow does. c sends nothing more until its rows are closed.
func (c *JudgedConn) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return c.conn.Query(ctx, sql, args...)
}

func (c *JudgedConn) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return c.conn.QueryRow(ctx, sql, args...)
}

func (c *JudgedConn) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return c.conn.Exec(ctx, sql, args...)
}

// Release gives the connection back.
func (c *JudgedConn) Release() { c.conn.Release() }

// SeparatePool is a pool that a Pool keeps apart from its shared one (Rooms, DocumentChecks, Compaction),
// for code that reads Snapshots there. It is outside the nested-acquire guard, as the pool itself is.
type SeparatePool struct{ pool *pgxpool.Pool }

// Config returns a copy of the separate pool's configuration.
func (s SeparatePool) Config() *pgxpool.Config { return s.pool.Config() }

// Stat returns the separate pool's current statistics.
func (s SeparatePool) Stat() *pgxpool.Stat { return s.pool.Stat() }

func (s SeparatePool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return s.pool.Query(ctx, sql, args...)
}

func (s SeparatePool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return s.pool.QueryRow(ctx, sql, args...)
}

// Acquire lends a connection as Pool.Acquire does.
func (s SeparatePool) Acquire(ctx context.Context) (*pgxpool.Conn, error) { return s.pool.Acquire(ctx) }

// AcquireJudged takes a connection for several statements, as Pool.AcquireJudged does.
func (s SeparatePool) AcquireJudged(ctx context.Context) (*JudgedConn, error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	return &JudgedConn{conn: conn}, nil
}

// Begin opens a transaction for background work: it takes none of the steps that ctx carries for a request
// (WithBeforeCommit, WithBeforeRequestWriteCommit).
func (s SeparatePool) Begin(ctx context.Context) (pgx.Tx, error) {
	return s.begin(ctx, pgx.TxOptions{})
}

// Snapshot opens a Snapshot that may sit idle for idle, as AllowIdle allows it. That bound goes with the
// begin in one message, so it holds before the first statement and costs no round trip. With an idle of zero
// the session's own bound stays.
func (s SeparatePool) Snapshot(ctx context.Context, idle time.Duration) (pgx.Tx, error) {
	if idle == 0 {
		return s.begin(ctx, readSnapshotOptions)
	}
	return s.begin(ctx, withSettings(readSnapshotOptions, AllowIdleSetting(idle)))
}

func (s SeparatePool) begin(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	return tracked(s.pool.BeginTx(ctx, options))
}

// WithLiterals is sql with each parameter ($1) replaced by its argument as a literal, for a statement
// whose plan needs the value in the text. It finds the parameters with PostgreSQL's lexer and writes each
// value as pgx's simple protocol does. The literals hold while standard_conforming_strings is on.
func WithLiterals(sql string, args ...any) (string, error) {
	types := pgtype.NewMap()
	literals := make([]string, len(args))
	for i, arg := range args {
		value, err := types.Encode(0, pgtype.TextFormatCode, arg, []byte{})
		if err != nil {
			return "", fmt.Errorf("write argument $%d as a literal: %w", i+1, err)
		}
		literals[i] = " null "
		if value != nil {
			literals[i] = " " + QuoteLiteral(string(value)) + " "
		}
	}
	var text strings.Builder
	used := make([]bool, len(args))
	written := 0
	tokens := pgmigrate.Tokens(sql)
	for token := tokens.Next(); token.Kind != pgmigrate.TokenEnd; token = tokens.Next() {
		digits, isParameter := strings.CutPrefix(sql[token.Start:token.End], "$")
		number, err := strconv.Atoi(digits)
		if !isParameter || token.Kind != pgmigrate.TokenOther || err != nil {
			continue
		}
		if number < 1 || number > len(args) {
			return "", fmt.Errorf("the text names $%d and has %d arguments", number, len(args))
		}
		used[number-1] = true
		text.WriteString(sql[written:token.Start])
		text.WriteString(literals[number-1])
		written = token.End
	}
	if at := tokens.FailAt(); at >= 0 {
		return "", fmt.Errorf("the text cannot be read at byte %d", at)
	}
	if unused := slices.Index(used, false); unused >= 0 {
		return "", fmt.Errorf("the text names no $%d", unused+1)
	}
	text.WriteString(sql[written:])
	return text.String(), nil
}

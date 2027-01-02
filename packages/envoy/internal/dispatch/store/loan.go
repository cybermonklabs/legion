package store

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const lentRawKey = "dispatch.store.lent_raw"

func lend(conn *pgxpool.Conn) *pgxpool.Conn {
	conn.Conn().PgConn().CustomData()[lentRawKey] = true
	return conn
}

func lentRaw(conn *pgx.Conn) bool {
	_, lent := conn.PgConn().CustomData()[lentRawKey]
	return lent
}

func resetLent(ctx context.Context, conn *pgx.Conn) error {
	if !lentRaw(conn) {
		return nil
	}
	if err := pgmigrate.ResetSession(ctx, conn); err != nil {
		return err
	}
	if err := recordDefaultStatementTimeout(ctx, conn.PgConn()); err != nil {
		return err
	}
	delete(conn.PgConn().CustomData(), lentRawKey)
	return nil
}

// ReleaseAsNew releases conn, which Acquire lent, for the pool's next transaction: it first gives conn's
// session the state of a new connection (pgmigrate.ResetSession), under a bound of its own (duty.LeaseCall).
// The caller holds no transaction and no session lock on conn, and sends nothing on it afterwards, nor on the
// *pgx.Conn under it: that would run beside the statements of the next holder. Where ctx, the context of the
// caller's work, has already ended, it resets nothing. There, and where the reset fails, the pool closes conn
// at its next begin, as it closes one that its holder released alone. A connection that carries no mark of a
// raw loan, as one of a pool that the store does not judge, is only released. A request pool lends no raw
// connection, so none of its connections is ever reset: each takes its role as it connects, and DISCARD ALL
// would undo that and lift the row rules.
func ReleaseAsNew(ctx context.Context, conn *pgxpool.Conn) {
	defer conn.Release()
	if ctx.Err() != nil || conn.Conn().IsClosed() {
		return
	}
	bounded, cancel := duty.LeaseCall()
	defer cancel()
	if err := resetLent(bounded, conn.Conn()); err != nil {
		slog.Warn("dispatch: a lent connection was not given back as new, so the pool closes it", "error", err)
	}
}

// FreeLockAsNew frees the session lock that conn, which Acquire lent, holds, with unlock and args as
// duty.FreeSessionLock does, and then gives conn back as ReleaseAsNew does, under the same terms. It closes
// conn where the unlock or the reset fails. Where ctx has ended it still frees the lock, and resets nothing.
func FreeLockAsNew(ctx context.Context, conn *pgxpool.Conn, unlock string, args ...any) error {
	if ctx.Err() != nil {
		return duty.FreeSessionLock(conn, unlock, args...)
	}
	return duty.FreeSessionLockThenReset(conn, resetLent, unlock, args...)
}

// FreeUnlockAsNew is FreeLockAsNew for the session lock of a registry take, which it frees through unlock as
// duty.FreeSessionUnlock does.
func FreeUnlockAsNew(ctx context.Context, conn *pgxpool.Conn, unlock advisorystore.Unlock) error {
	if ctx.Err() != nil {
		return duty.FreeSessionUnlock(conn, unlock)
	}
	return duty.FreeSessionUnlockThenReset(conn, resetLent, unlock)
}

type unconnectedError struct{ err error }

func (e unconnectedError) Error() string { return e.err.Error() }

func (e unconnectedError) Unwrap() error { return e.err }

// SafeToRetry tells pgconn.SafeToRetry that the caller's statement was never sent. The pool's own error
// cannot: where the caller's context ends the wait for a connection, it is that context's error alone, and
// so is the error of a statement whose answer never came.
func (unconnectedError) SafeToRetry() bool { return true }

func checkedConn(ctx context.Context, pool *pgxpool.Pool) (*pgxpool.Conn, error) {
	return checkedConnOf(ctx, pool, func() (*pgxpool.Conn, error) { return pool.Acquire(ctx) })
}

func checkedConnOf(ctx context.Context, pool *pgxpool.Pool, take func() (*pgxpool.Conn, error)) (*pgxpool.Conn, error) {
	for refusals := int32(0); ; {
		conn, err := take()
		if err != nil {
			return nil, unconnectedError{err}
		}
		if lentRaw(conn.Conn()) {
			discard(ctx, conn)
			continue
		}
		refused := refuseTextSettings(conn.Conn())
		if refused == nil {
			return conn, nil
		}
		discard(ctx, conn)
		if refusals++; refusals > pool.Stat().MaxConns() {
			return nil, refused
		}
	}
}

// JudgedConn is one connection for several statements of its holder, each judged as a statement of the Pool
// is. It never gives the connection itself, so the pool keeps it afterwards, where one from Acquire serves
// no transaction again unless its holder gives it back with ReleaseAsNew, FreeLockAsNew or FreeUnlockAsNew.
type JudgedConn struct {
	conn    *pgxpool.Conn
	sending bool
}

// AcquireJudged takes a pooled connection that the caller holds until it releases it. A request pool gives
// one of the system pool for the server's own work (WithSystemWork), and refuses every other caller.
func (p *Pool) AcquireJudged(ctx context.Context) (*JudgedConn, error) {
	if carried, _ := ctx.Value(scopeKey{}).(*scope); p.request != nil && carried != nil && carried.system {
		return p.request.system.AcquireJudged(ctx)
	}
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	if err := p.mayLend(ctx, "AcquireJudged"); err != nil {
		return nil, err
	}
	conn, err := checkedConn(ctx, p.pgxFor(ctx))
	if err != nil {
		return nil, err
	}
	return &JudgedConn{conn: conn}, nil
}

func (c *JudgedConn) send(sql string, args []any) (sent func(), err error) {
	if c.sending {
		return nil, &RefusedMethodError{Method: "a call on a JudgedConn from an argument that it is sending"}
	}
	if _, err := admittedClass(sql, args); err != nil {
		return nil, err
	}
	if err := refuseTextSettings(c.conn.Conn()); err != nil {
		return nil, err
	}
	if err := refuseWrittenArguments(c.conn.Conn(), args); err != nil {
		return nil, err
	}
	c.sending = true
	return func() { c.sending = false }, nil
}

// Query sends sql as QueryRow does. c sends nothing more until its rows are closed.
func (c *JudgedConn) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	sent, err := c.send(sql, args)
	if err != nil {
		return failedRows(err), err
	}
	defer sent()
	attempt := AttemptFrom(ctx)
	sql, args = attempt.bareStatement(sql, args)
	rows, err := c.conn.Query(ctx, sql, args...)
	if err != nil {
		attempt.refused(err, AtStatement)
		return failedRows(err), err
	}
	return attempt.rows(rows), nil
}

func (c *JudgedConn) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	sent, err := c.send(sql, args)
	if err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
	}
	defer sent()
	attempt := AttemptFrom(ctx)
	sql, args = attempt.bareStatement(sql, args)
	return attempt.row(c.conn.QueryRow(ctx, sql, args...))
}

func (c *JudgedConn) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	sent, err := c.send(sql, args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer sent()
	attempt := AttemptFrom(ctx)
	sql, args = attempt.bareStatement(sql, args)
	tag, err := c.conn.Exec(ctx, sql, args...)
	attempt.refused(err, AtStatement)
	return tag, err
}

// SendBatch sends batch, which Pool.SendBatch would take, as QueryRow does. c sends nothing more until the
// results are closed.
func (c *JudgedConn) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if c.sending {
		return pgx.FailedBatchResults(batch, &RefusedMethodError{Method: "a call on a JudgedConn from an argument that it is sending"})
	}
	if err := errors.Join(refuseBareBatch(batch), refuseTextSettings(c.conn.Conn()), refuseBatchMode(c.conn.Conn(), batch)); err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	c.sending = true
	defer func() { c.sending = false }()
	attempt := AttemptFrom(ctx)
	return attempt.results(c.conn.SendBatch(ctx, attempt.bareBatch(batch)))
}

// Release gives the connection back. An argument that calls it while pgx encodes that argument for a send
// of c panics with a RefusedMethodError: the next transaction would get the connection in the middle of the
// send.
func (c *JudgedConn) Release() {
	if c.sending {
		panic(&RefusedMethodError{Method: "JudgedConn.Release from an argument that it is sending"})
	}
	c.conn.Release()
}

// Closing is nil while c's connection stands. Where the end of a statement's context closed it, the channel
// closes once the driver has sent that statement's cancel and let the connection go. Read it before Release.
func (c *JudgedConn) Closing() <-chan struct{} {
	driver := c.conn.Conn().PgConn()
	if !driver.IsClosed() {
		return nil
	}
	return driver.CleanupDone()
}

package store

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// AbortedStatementBound is how long the server waits, once a request's client has ended the request
// while one of its statements runs, for the database to end that statement on the server's cancel
// before it closes the statement's connection; cmd/dispatch/README.md states it as the abort bound.
// It is above the 2.8 s that a cancel took at its slowest through the deployment's database proxy,
// so a cancel the database answers keeps its connection.
const AbortedStatementBound = 3 * time.Second

const (
	requestAbortKey = "dispatch.request_abort"
	abortedKey      = "dispatch.aborted"
)

func cancelOnRequestAbort(config *pgxpool.Config) {
	config.ConnConfig.BuildContextWatcherHandler = requestAbortHandler
	config.ConnConfig.OnPgError = noteCancelAcknowledged(config.ConnConfig.OnPgError)
	config.ConnConfig.DialFunc = confirmCancelDelivery(config.ConnConfig.DialFunc)
	config.PrepareConn = keepUnaborted
}

func closeWhenContextEnds(config *pgxpool.Config) {
	config.ConnConfig.BuildContextWatcherHandler = func(pgConn *pgconn.PgConn) ctxwatch.Handler {
		return &pgconn.DeadlineContextWatcherHandler{Conn: pgConn.Conn()}
	}
}

func requestAbortHandler(pgConn *pgconn.PgConn) ctxwatch.Handler {
	abort := &requestAbort{pgConn: pgConn}
	pgConn.CustomData()[requestAbortKey] = abort
	return abort
}

type requestAbort struct {
	pgConn *pgconn.PgConn
	mu     sync.Mutex
	cancel *sentCancel
}

type sentCancel struct {
	answered     chan struct{}
	sent         bool
	delivered    bool
	acknowledged bool
}

type cancelDeliveryKey struct{}

func (a *requestAbort) HandleCancel(ctx context.Context) {
	conn := a.pgConn.Conn()
	if !accesslog.ClientEnded(ctx) {
		_ = conn.SetDeadline(time.Now())
		return
	}
	deadline := time.Now().Add(AbortedStatementBound)
	_ = conn.SetDeadline(deadline)
	cancel := &sentCancel{answered: make(chan struct{})}
	a.mu.Lock()
	a.cancel = cancel
	a.mu.Unlock()
	go func() {
		defer close(cancel.answered)
		cancelCtx, stop := context.WithDeadline(context.WithValue(context.Background(), cancelDeliveryKey{}, cancel), deadline)
		defer stop()
		if err := a.pgConn.CancelRequest(cancelCtx); err != nil {
			_ = conn.SetDeadline(time.Now())
			return
		}
		cancel.sent = true
	}()
}

func (a *requestAbort) HandleUnwatchAfterCancel() {
	a.mu.Lock()
	cancel := a.cancel
	a.mu.Unlock()
	if cancel != nil {
		<-cancel.answered
	}
	_ = a.pgConn.Conn().SetDeadline(time.Time{})
	if cancel == nil {
		return
	}
	a.mu.Lock()
	acknowledged := cancel.acknowledged
	a.cancel = nil
	a.mu.Unlock()
	if !cancel.sent || !cancel.delivered || !acknowledged {
		a.pgConn.CustomData()[abortedKey] = true
	}
}

func confirmCancelDelivery(dial pgconn.DialFunc) pgconn.DialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		cancel, ok := ctx.Value(cancelDeliveryKey{}).(*sentCancel)
		if !ok || err != nil {
			return conn, err
		}
		deadline, _ := ctx.Deadline()
		return &cancelConn{Conn: conn, cancel: cancel, deadline: deadline}, nil
	}
}

type cancelConn struct {
	net.Conn
	cancel   *sentCancel
	deadline time.Time
	unread   bool
	closing  sync.Once
	closeErr error
}

func (c *cancelConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.unread = err == nil
	return n, err
}

func (c *cancelConn) Read(b []byte) (int, error) {
	c.unread = false
	n, err := c.Conn.Read(b)
	if errors.Is(err, io.EOF) {
		c.cancel.delivered = true
	}
	return n, err
}

func (c *cancelConn) Close() error {
	c.closing.Do(func() {
		if c.unread && !c.cancel.delivered && !c.deadline.IsZero() && c.Conn.SetReadDeadline(c.deadline) == nil {
			var rest [64]byte
			for {
				_, err := c.Conn.Read(rest[:])
				if err != nil {
					c.cancel.delivered = errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET)
					break
				}
			}
		}
		c.closeErr = c.Conn.Close()
	})
	return c.closeErr
}

func (a *requestAbort) noteError(err *pgconn.PgError) {
	if !accesslog.CancelRequested(err) {
		return
	}
	a.mu.Lock()
	if a.cancel != nil {
		a.cancel.acknowledged = true
	}
	a.mu.Unlock()
}

func noteCancelAcknowledged(next pgconn.PgErrorHandler) pgconn.PgErrorHandler {
	return func(pgConn *pgconn.PgConn, err *pgconn.PgError) bool {
		if abort, ok := pgConn.CustomData()[requestAbortKey].(*requestAbort); ok {
			abort.noteError(err)
		}
		return next == nil || next(pgConn, err)
	}
}

func keepUnaborted(_ context.Context, conn *pgx.Conn) (bool, error) {
	_, aborted := conn.PgConn().CustomData()[abortedKey]
	return !aborted, nil
}

// Rollback rolls tx back on ctx, and once ctx has ended canceled, on a context of its own with
// ctx's values, bounded by AbortedStatementBound: pgx closes a connection whose rollback fails, as
// one on an ended context does, and a rollback the database answers keeps it. It answers pgx's
// error. A deferred rollback of a transaction a request opens outside Pool.Begin takes it.
func Rollback(ctx context.Context, tx pgx.Tx) error {
	if ctx.Err() != context.Canceled {
		return tx.Rollback(ctx)
	}
	detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), AbortedStatementBound)
	defer cancel()
	return tx.Rollback(detached)
}

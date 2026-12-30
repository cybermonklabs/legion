package store

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// AbortedStatementBound is how long the server waits, once a client has ended its request or its
// socket while a statement of it runs (accesslog.ClientEnded), for the database to end that
// statement on the server's cancel before it closes the statement's connection;
// cmd/dispatch/README.md states it as the abort bound.
// It is above the 2.8 s that a cancel took at its slowest through the deployment's database proxy,
// so a cancel the database answers keeps its connection.
//
// The request's line reads closed by its client from the moment the cancel starts
// (accesslog.MarkClientEnded), whether the statement then ends on the cancel, on its own bound or
// with its result. The connection is kept only where CancelRequest answered nil, the cancel's own
// connection was closed from the far end within the bound, which the server does once it has taken
// the cancel, and the statement ended with a 57014 of a cancel request (cancelRequested). The
// server's close is read as the cancel socket's EOF; on a TLS connection, where crypto/tls stops
// its read at the server's close_notify and sends its own, the socket is read to its end within
// the bound as pgx closes it, and a reset there counts too, as what follows when that close_notify
// reaches a server socket that is closing. The close shows the server's own only through a proxy
// that relays it, as the deployment's database proxy does, holding a cancel's connection open up
// to the 2.8 s a cancel took at its slowest; a proxy that closes its side before it forwards the
// cancel would read as delivered. CancelRequest answers nil also when the bound cuts its read with
// the cancel still in a proxy, so its answer alone shows nothing; a 57014 alone can be another
// session's cancel (pg_cancel_backend), behind which the server's own can still land; and pgx's
// CancelRequestContextWatcherHandler hands a connection back 100 ms after its cancel whether the
// cancel landed or not. A late cancel can end the connection's next statement
// (https://github.com/authzed/spicedb/issues/2434). A connection not kept takes no later statement,
// and an error on it, for a request its client closed, reads as that close
// (accesslog.ClosedByClient). How it closes depends on whether its statement still runs as the
// statement's watch ends (HandleUnwatchAfterCancel).
//
// Where the statement still runs, a read or a write of it met its deadline, which is the bound or,
// where the cancel is refused, the refusal, and the connection is left to pgx with that deadline in
// the past. pgx closes it on that error (pgconn's asyncClose): it cancels once more, on a deadline
// of its own, and it reads the connection until the server closes it, for up to 15 s, before
// CleanupDone. pgxpool holds the connection's place in the pool until then. Closing the connection
// here instead would free that place while the backend still works, so a burst of dropped requests
// on a slow database would run more backends than the pool may open, and more than the connection
// budget counts.
//
// pgx can also drop that error: its background reader, which runs beside a slow write, can hold the
// whole answer and meet the bound on one read more. The statement then ends well, and the
// connection goes back to its pool with its deadline still in the past. So the pool pings a
// connection that met the bound before it hands it out (shouldPing), whatever its idle time: the
// ping fails, and the pool takes another connection. A configuration that sets a DialFunc of its
// own after PoolConfig has no socket to mark, and there a connection whose statement still runs
// frees its place at once.
//
// Where the statement has ended, with its result or on a cancel before the server's own was shown to
// be delivered, its backend is idle, and the connection closes at once. The close takes first the
// transport, which under TLS is the socket below it, so no close_notify write waits on crypto/tls's
// own five-second deadline, then pgx's own state (pgconn.PgConn.Close with context.Background(),
// which takes no watcher, and whose Terminate fails at once on the closed transport). pgx then reads
// the connection as closed, so no later use of it writes, whatever its context and however its
// transaction was opened: a statement on it fails at once with pgconn.ErrConnClosed, a release
// destroys it rather than park it for a ping at a later acquire, and no failed write makes pgconn
// send a second CancelRequest.
//
// A pool that serves requests also asks, once it has a connection for a caller, whether that caller's
// context has ended meanwhile, and then takes the connection back and answers the context's error:
// pgx closes a connection whose BEGIN meets an ended context, though it sent nothing. A context that
// ends between that question and pgx's own still costs the connection.
//
// On a pool that serves requests it also bounds the close of a prepared statement's name whose
// Describe failed. PostgreSQL keeps the name that the Parse made, and pgx closes it only at the
// connection's next Prepare, so a batch of the same text fails with SQLSTATE 42P05 and a later
// statement with 26000. The cleanup is a second Prepare, since that call alone clears pgx's own
// record of the name, and it rests on the order inside that call: pgx closes the failed name, calls
// TracePrepareStart, and refuses an ended context before it sends a Parse. The tracer of
// withFailedPreparationCleanup ends the context there, so it must stay the pool's outermost prepare
// tracer: one composed around it that replaces the context would let the cleanup send a Parse. The
// pools that close their connection on an ended context keep the cleanup within the statement's own
// context, so that it cannot extend a health probe's bound.
const AbortedStatementBound = 3 * time.Second

const requestAbortKey = "dispatch.request_abort"

func cancelOnRequestAbort(config *pgxpool.Config) {
	config.ConnConfig.BuildContextWatcherHandler = func(pgConn *pgconn.PgConn) ctxwatch.Handler {
		return newRequestAbort(pgConn, &cancelCounts{})
	}
	config.ConnConfig.OnPgError = noteCancelAcknowledged(config.ConnConfig.OnPgError)
	config.ConnConfig.DialFunc = dialAbortable(config.ConnConfig.DialFunc)
	config.ShouldPing = shouldPing
	config.PrepareConn = keepFromEnded
}

func keepFromEnded(ctx context.Context, _ *pgx.Conn) (bool, error) { return true, ctx.Err() }

func shouldPing(_ context.Context, params pgxpool.ShouldPingParams) bool {
	abort, ok := params.Conn.PgConn().CustomData()[requestAbortKey].(*requestAbort)
	return params.IdleDuration > time.Second || ok && abort.socket.metDeadline.Load()
}

func closeWhenContextEnds(config *pgxpool.Config) {
	config.ConnConfig.BuildContextWatcherHandler = func(pgConn *pgconn.PgConn) ctxwatch.Handler {
		pgConn.CustomData()[preparationCleanupKeepsContextKey] = struct{}{}
		return &pgconn.DeadlineContextWatcherHandler{Conn: pgConn.Conn()}
	}
}

func newRequestAbort(pgConn *pgconn.PgConn, counts *cancelCounts) *requestAbort {
	transport := pgConn.Conn()
	if secured, ok := transport.(*tls.Conn); ok {
		transport = secured.NetConn()
	}
	socket, ok := transport.(*pooledSocket)
	if !ok {
		socket = &pooledSocket{Conn: transport}
	}
	abort := &requestAbort{pgConn: pgConn, socket: socket, counts: counts}
	pgConn.CustomData()[requestAbortKey] = abort
	return abort
}

type requestAbort struct {
	pgConn *pgconn.PgConn
	socket *pooledSocket
	counts *cancelCounts
	mu     sync.Mutex
	cancel *sentCancel
}

type sentCancel struct {
	answered     chan struct{}
	sent         bool
	refused      bool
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
	accesslog.MarkClientEnded(ctx)
	a.socket.metDeadline.Store(false)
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
			if now := time.Now(); now.Before(deadline) {
				cancel.refused = true
				_ = conn.SetDeadline(now)
			}
			return
		}
		cancel.sent = true
	}()
}

func (a *requestAbort) HandleUnwatchAfterCancel() {
	a.mu.Lock()
	cancel := a.cancel
	a.mu.Unlock()
	if cancel == nil {
		if !a.pgConn.IsClosed() {
			a.keep()
		}
		return
	}
	<-cancel.answered
	a.mu.Lock()
	a.cancel = nil
	a.mu.Unlock()
	outcome := a.outcomeOf(cancel)
	a.counts.dropped[outcome].Add(1)
	switch {
	case outcome == DroppedKept:
		a.keep()
	case a.pgConn.IsClosed(), a.socket.metDeadline.Load():
	default:
		_ = a.socket.Close()
		_ = a.pgConn.Close(context.Background())
	}
}

func (a *requestAbort) outcomeOf(cancel *sentCancel) DroppedStatementOutcome {
	closed, delivered := a.pgConn.IsClosed(), cancel.sent && cancel.delivered
	switch {
	case !closed && delivered && cancel.acknowledged:
		return DroppedKept
	case cancel.refused:
		return DroppedCancelRefused
	case a.socket.metDeadline.Load():
		return DroppedPastBound
	case closed:
		return DroppedConnectionLost
	case !delivered:
		return DroppedCancelUndelivered
	default:
		return DroppedEndedFirst
	}
}

func (a *requestAbort) keep() {
	_ = a.pgConn.Conn().SetDeadline(time.Time{})
	a.socket.metDeadline.Store(false)
}

func dialAbortable(dial pgconn.DialFunc) pgconn.DialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return conn, err
		}
		cancel, ok := ctx.Value(cancelDeliveryKey{}).(*sentCancel)
		if !ok {
			return &pooledSocket{Conn: conn}, nil
		}
		deadline, _ := ctx.Deadline()
		return &cancelConn{Conn: conn, cancel: cancel, deadline: deadline}, nil
	}
}

type pooledSocket struct {
	net.Conn
	metDeadline atomic.Bool
}

func (s *pooledSocket) NetConn() net.Conn { return s.Conn }

func (s *pooledSocket) Read(b []byte) (int, error) {
	n, err := s.Conn.Read(b)
	return n, s.note(err)
}

func (s *pooledSocket) Write(b []byte) (int, error) {
	n, err := s.Conn.Write(b)
	return n, s.note(err)
}

func (s *pooledSocket) note(err error) error {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		s.metDeadline.Store(true)
	}
	return err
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
	if !cancelRequested(err) {
		return
	}
	a.mu.Lock()
	if a.cancel != nil {
		a.cancel.acknowledged = true
	} else {
		a.counts.foreign.Add(1)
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

// Rollback rolls tx back on ctx, and once ctx has ended canceled, on a context of its own with
// ctx's values, bounded by AbortedStatementBound: pgx closes a connection whose rollback fails, as
// one on an ended context does, and a rollback the database answers keeps it. It answers pgx's
// error. A deferred rollback of a transaction a request opens outside Pool.Begin takes it; that of a
// ReadSnapshot sets the same bound itself.
func Rollback(ctx context.Context, tx pgx.Tx) error {
	if ctx.Err() != context.Canceled {
		return tx.Rollback(ctx)
	}
	detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), AbortedStatementBound)
	defer cancel()
	return tx.Rollback(detached)
}

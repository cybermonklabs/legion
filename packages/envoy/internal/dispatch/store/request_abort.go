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

// AbortedStatementBound is how long the server waits for the database as it clears a connection for
// its next use, and a connection whose clearing fails or outlasts it closes: the rollback of a
// transaction whose request ended between two statements (Rollback), what a released connection gives
// back (ClearArguments), and the close of a failed statement's name. cmd/dispatch/README.md states it
// as the abort bound.
//
// A statement whose client left while it ran gets no such wait. Its connection takes a deadline that
// has passed (requestAbort.HandleCancel), as pgx's own DeadlineContextWatcherHandler sets it, and the
// request's line reads closed by its client from that moment (accesslog.MarkClientEnded). pgx closes
// the connection on that deadline (pgconn's asyncClose): it sends one cancel, and it reads the
// connection until the server closes it, for up to 15 s, before CleanupDone. pgxpool holds the
// connection's place in the pool until then, so a burst of dropped requests on a slow database runs
// no more backends than the pool may open. No later statement runs on that connection, so pgx's
// cancel can end none, however late it comes.
//
// A statement whose whole answer pgx has already read ends well, and its connection stays: no cancel
// was sent for it.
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
	config.ConnConfig.OnPgError = countForeignCancels(config.ConnConfig.OnPgError)
	config.ConnConfig.DialFunc = dialAbortable(config.ConnConfig.DialFunc)
	config.ShouldPing = shouldPing
}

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
	socket := pooledSocketOf(transport)
	if socket == nil {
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
	answered  chan struct{}
	sent      bool
	refused   bool
	delivered bool
}

type cancelDeliveryKey struct{}

func (a *requestAbort) HandleCancel(ctx context.Context) {
	if accesslog.ClientEnded(ctx) {
		accesslog.MarkClientEnded(ctx)
	}
	_ = a.pgConn.Conn().SetDeadline(time.Now())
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
	case outcome == droppedKept:
		a.keep()
	case a.pgConn.IsClosed(), a.socket.metDeadline.Load():
	default:
		_ = a.socket.Close()
		_ = a.pgConn.Close(context.Background())
	}
}

func (a *requestAbort) outcomeOf(cancel *sentCancel) DroppedStatementOutcome {
	switch {
	case cancel.refused:
		return droppedCancelRefused
	case a.socket.metDeadline.Load():
		return droppedPastBound
	case a.pgConn.IsClosed():
		return droppedConnectionLost
	case !cancel.sent, !cancel.delivered:
		return droppedCancelUndelivered
	default:
		return droppedKept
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

func pooledSocketOf(conn net.Conn) *pooledSocket {
	for conn != nil {
		if s, ok := conn.(*pooledSocket); ok {
			return s
		}
		wrapper, ok := conn.(interface{ NetConn() net.Conn })
		if !ok {
			return nil
		}
		conn = wrapper.NetConn()
	}
	return nil
}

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
	if a.cancel == nil {
		a.counts.foreign.Add(1)
	}
	a.mu.Unlock()
}

func countForeignCancels(next pgconn.PgErrorHandler) pgconn.PgErrorHandler {
	return func(pgConn *pgconn.PgConn, err *pgconn.PgError) bool {
		if abort, ok := pgConn.CustomData()[requestAbortKey].(*requestAbort); ok {
			abort.noteError(err)
		}
		return next == nil || next(pgConn, err)
	}
}

// Commit commits tx on ctx, and once ctx has ended canceled, rolls it back as Rollback does and
// answers CommitNotSentError around ctx's error, since it sent no COMMIT: pgx refuses to send a
// commit on an ended context and closes the connection for its open transaction, so a statement
// that ended with its result as its client left would cost the connection. A cancellation after that point answers pgx's own error, which alone does not say
// whether COMMIT reached the server.
//
// It first clears what the transaction's statements left on the connection (ClearArguments), since
// pgx would do that just before the COMMIT, and where that fails it sends no COMMIT.
//
// Once PostgreSQL has answered COMMIT, Commit answers nil whatever error follows, since the
// transaction is stored: PostgreSQL raises a cancel that came during the commit after that answer,
// where it logs the statement's duration, and the session or the connection can end there too. pgx
// gives the error alone, so the answer is read where the connection's tracer sees it
// (argumentReleaser), which open sets on the server's pools. A pool whose tracer a test replaced
// answers the error.
func Commit(ctx context.Context, tx pgx.Tx) error {
	err := clearConnection(ctx, tx.Conn(), 'T')
	if ctx.Err() == context.Canceled {
		err = ctx.Err()
	}
	if err != nil {
		_ = Rollback(ctx, tx)
		return &CommitNotSentError{Err: err}
	}
	var stored bool
	if err := tx.Commit(context.WithValue(ctx, commitStoredKey{}, &stored)); err != nil && !stored {
		return err
	}
	return nil
}

type commitStoredKey struct{}

// AnsweredCommit reports whether tag is PostgreSQL's answer to a COMMIT that stored its transaction,
// which an error can still follow (Commit).
func AnsweredCommit(tag pgconn.CommandTag) bool { return tag.String() == "COMMIT" }

func noteCommitStored(ctx context.Context, data pgx.TraceQueryEndData) {
	if data.Err == nil || !AnsweredCommit(data.CommandTag) {
		return
	}
	if stored, ok := ctx.Value(commitStoredKey{}).(*bool); ok {
		*stored = true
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

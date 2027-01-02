// Package aborttest runs a statement as a request of the server runs it and reads what an abort
// of that request left in Postgres, for the tests of the server's rule on a request its client
// ends (store's request-abort handler) in store, docs and api. It imports nothing of store, so
// store's own tests take it too.
package aborttest

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Request is a request Serve runs, whose client the test ends with End.
type Request struct {
	endClient context.CancelFunc
	ended     time.Time
	answered  chan error
	served    chan struct{}
}

// Handle runs handle under the context of a request made on ctx, and returns once it has.
func Handle(ctx context.Context, handle func(ctx context.Context)) {
	HandleOn(ctx, slog.New(slog.DiscardHandler), handle)
}

// HandleOn is Handle that writes the request's line to logger.
func HandleOn(ctx context.Context, logger *slog.Logger, handle func(ctx context.Context)) {
	accesslog.HandlerOn("/abort", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { handle(r.Context()) }),
		nil, logger, nil).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/abort", nil))
}

// Connected notes that the request of ctx has had a database connection of its own, as the store does once it gets one.
func Connected(ctx context.Context) { accesslog.TimingOf(ctx).NoteStart() }

// Serve runs handle under a request's context, in a handler accesslog serves, so the store reads
// it as a request's statements: accesslog.ClientEnded holds once End ends the request's client.
func Serve(t testing.TB, handle func(ctx context.Context) error) *Request {
	t.Helper()
	client, endClient := context.WithCancel(context.Background())
	testcleanup.Add(t, endClient)
	request := &Request{endClient: endClient, answered: make(chan error, 1), served: make(chan struct{})}
	handler := accesslog.HandlerOn("/abort", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		request.answered <- handle(r.Context())
	}), nil, slog.New(slog.DiscardHandler), nil)
	go func() {
		defer close(request.served)
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(client, http.MethodGet, "/abort", nil))
	}()
	return request
}

// End ends the request's client, as a client that closes its connection does.
func (r *Request) End() {
	r.ended = time.Now()
	r.endClient()
}

// Ended is when End ended the request's client.
func (r *Request) Ended() time.Time { return r.ended }

// Answer waits for handle's answer and for the request's handler to return.
func (r *Request) Answer(t testing.TB, what string) error {
	t.Helper()
	err := testwait.Receive(t, what+" to answer", r.answered)
	testwait.Receive(t, what+"'s handler to return", r.served)
	return err
}

// AnsweredEarly takes handle's answer where it has come, for a wait that must fail once the
// request answers before the fact it waits for.
func (r *Request) AnsweredEarly() (bool, error) {
	select {
	case err := <-r.answered:
		return true, err
	default:
		return false, nil
	}
}

// Querier reads Postgres: a store.Pool, a pgxpool.Pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// AdvisoryLockHolders lists the backends of the current database, other than the one it reads
// on, that hold a granted advisory lock.
func AdvisoryLockHolders(t testing.TB, q Querier) []uint32 {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select pid from pg_locks
		where locktype = 'advisory' and granted and pid <> pg_backend_pid()
			and database = (select oid from pg_database where datname = current_database())
		order by pid`)
	if err != nil {
		t.Fatalf("read the advisory locks held: %v", err)
	}
	holders, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
	if err != nil {
		t.Fatalf("read the advisory locks held: %v", err)
	}
	return holders
}

// KeptLockHolders lists the backends of the idle connections pool keeps, which its next acquires
// hand out, that hold a granted advisory lock (AdvisoryLockHolders, read on q).
func KeptLockHolders(t testing.TB, pool *pgxpool.Pool, q Querier) []uint32 {
	t.Helper()
	var kept []uint32
	for _, conn := range pool.AcquireAllIdle(context.Background()) {
		kept = append(kept, conn.Conn().PgConn().PID())
		conn.Release()
	}
	return slices.DeleteFunc(AdvisoryLockHolders(t, q), func(holder uint32) bool { return !slices.Contains(kept, holder) })
}

// RequireBackendGone waits until PostgreSQL has removed a closed session and all its locks.
func RequireBackendGone(t testing.TB, q Querier, backend uint32) {
	t.Helper()
	testwait.Until(t, "the aborted session and its locks to disappear", func() (int, bool) {
		rows, err := q.Query(context.Background(), `
			select pid from pg_stat_activity where datname = current_database() and pid = $1
			union all
			select pid from pg_locks where pid = $1`, backend)
		if err != nil {
			t.Fatalf("read the aborted session and its locks: %v", err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatalf("read the aborted session and its locks: %v", err)
		}
		return len(pids), len(pids) == 0
	})
}

// SlowRollbacks holds each rollback that a connection opened with config sends for by before it goes
// out, and returns the count of the rollbacks it held. A rollback whose bound is shorter than by
// closes its connection.
func SlowRollbacks(t testing.TB, config *pgxpool.Config, by time.Duration) *atomic.Int64 {
	held := &atomic.Int64{}
	dial := testdb.PlaintextObserverDial(&config.ConnConfig.Config)
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &slowRollbackConn{Conn: conn, hold: func() {
			held.Add(1)
			testwait.Span(t, by, "a rollback's bound is a real deadline on its connection, which no fake clock moves and no state shows before it passes, so the rollback itself must take this long")
		}}, nil
	}
	return held
}

type slowRollbackConn struct {
	net.Conn
	hold func()
}

func (c *slowRollbackConn) Write(sent []byte) (int, error) {
	if bytes.Contains(sent, []byte("rollback")) {
		c.hold()
	}
	return c.Conn.Write(sent)
}

// WithReadDeadline returns a context of parent, and the function that ends it as the read deadline
// ends a request's.
func WithReadDeadline(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	return ctx, func() { cancel(accesslog.ErrReadDeadline) }
}

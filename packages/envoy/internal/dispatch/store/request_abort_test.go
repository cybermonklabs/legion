package store

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// A request whose client ends it while one of its statements runs keeps its pooled connection
// when the database ends the statement on the server's cancel within the bound the server's README
// states, and closes it otherwise, as at a statement's own deadline. Each row runs its statement
// as a request does, in a handler accesslog serves, and ends the request's client once the
// statement is seen running in pg_stat_activity (or its lock granted, in pg_locks).
//
// The inventory classes every pool Pool.Stats names. On each pool a request's statement runs on,
// row (a) aborts a sleep: it answers the cancel's own 57014, the pool dials no connection, and the
// same backend runs the next statement. Row (b) does so inside a transaction of Pool.Begin, which
// rolls back. Rows (c) to (e) stand a proxy between the pool and Postgres that holds each cancel.
// In (c) the proxy closes each cancel's connection as soon as it has read the cancel, and two
// aborted statements end on their own before their cancels reach Postgres; those cancels land
// more than 100 ms after their statements ended, while every connection the pool hands out runs
// its next statement, and none ends with 57014. In (c)'s second row the proxy relays the cancel's
// close as a proxy that relays every byte does, so its connection stays open while it holds the
// cancel, and another session's pg_cancel_backend ends the aborted statement with the same 57014:
// the pool hands that connection out no more, since the cancel behind it could land on its next
// statement. In (d) the cancel's own connection is refused, and in (e) the cancel is held past the
// bound: either way the aborted connection closes. The TLS rows run the pool over TLS, as
// sslmode=require and sslmode=verify-full render it, through the proxy, which answers the
// SSLRequest, ends TLS with a test certificate and relays plaintext to Postgres. Once Postgres has
// taken a forwarded cancel, the proxy ends the cancel's connection with close_notify, as
// PostgreSQL does, and then either with a FIN or, once the client's own close_notify arrives, with
// a reset, as PostgreSQL's close answers a close_notify that reaches it as it closes: either way
// the aborted statement keeps its connection. One whose cancel the proxy holds past the bound
// closes it, and the two-canceller row keeps no connection. Rows (a) and (b) run over TLS too
// where the test database is a TLS server (DISPATCH_TEST_DATABASE_URL with sslmode=require). An
// abort near a session-level lock leaves no connection the pool kept holding the lock, an ended
// request's commit rolls back and answers the request's error, a detached write of that request
// still commits, and the four pools that close their connection on every ended context do so on
// an abort.
//
// Controls: PoolConfig with pgx's own handler, and rows (a) and (b) see NewConnsCount rise; pgx's
// CancelRequestContextWatcherHandler with its DeadlineDelay at AbortedStatementBound, and row (c)
// sees a reused connection's next statement fail with 57014; the keep rule without its reading of
// the cancel connection's close, and (c)'s second row sees its next statement run on the aborted
// backend with no new connection; that close read without the socket's read to its end as pgx
// closes it, and the TLS rows that keep their connection, and rows (a) and (b) over a TLS server,
// see a new connection; that read without its reading of a reset, and the TLS rows whose proxy
// resets, and rows (a) and (b) over a TLS server, see a new connection; ExecSessionLockWait's
// statement on conn.Exec with no close on its error, and the GitHub GraphQL slot's row finds a kept
// backend holding the lock; accesslog.ClientEnded without its reading of the context's own end,
// and the detached write rolls back.
//
//nolint:paralleltest // rows (d) and (e) and the TLS held row hold wall-clock bounds (a refused cancel closes within 1 s of the abort; a held one within AbortedStatementBound and 1 s), and row (c) needs the held cancels' statements answered inside AbortedStatementBound: the parallel tests' load could break either.
func TestAnAbortedRequestKeepsItsPooledConnection(t *testing.T) {
	t.Run("the README states AbortedStatementBound", func(t *testing.T) {
		bound := readmeAbortBound(t)
		t.Logf("the server's README states an abort bound of %s", bound)
		if bound != AbortedStatementBound {
			t.Errorf("the README's abort bound is %s and AbortedStatementBound is %s, want them equal", bound, AbortedStatementBound)
		}
		if bound < 2800*time.Millisecond {
			t.Errorf("the abort bound is %s, want at least 2.8 s, the slowest cancel measured through the database proxy", bound)
		}
	})
	database := openTestStore(t)
	watch := database.Pool
	ctx := context.Background()
	if _, err := watch.Exec(ctx, `
		create table abort_rows (id int primary key, note text not null);
		insert into abort_rows values (1, 'held by row c'), (2, 'held by row c''s next statements')
	`); err != nil {
		t.Fatalf("create the rows the test locks and writes: %v", err)
	}

	t.Run("the inventory classes every pool", func(t *testing.T) {
		pool := abortPool(t, database, nil)
		openEveryPool(t, pool)
		var named []string
		for _, stats := range pool.Stats() {
			named = append(named, stats.Name)
			if _, classed := abortInventory[stats.Name]; !classed {
				t.Errorf("Pool.Stats names the pool %q, which the inventory does not class", stats.Name)
			}
		}
		for name := range abortInventory {
			if !slices.Contains(named, name) {
				t.Errorf("the inventory classes %q, which Pool.Stats does not name", name)
			}
		}
	})

	for _, name := range abortPoolsOf(requestStatements) {
		t.Run("(a) an aborted statement on the "+name+" pool keeps its connection", func(t *testing.T) {
			pool := abortPool(t, database, nil)
			raw := pooledByName(t, pool, name)
			warmConnections(t, raw, 1)
			before := raw.Stat().NewConnsCount()
			marker := "abort row a on " + name
			request := aborttest.Serve(t, func(ctx context.Context) error {
				conn, err := raw.Acquire(ctx)
				if err != nil {
					return err
				}
				defer conn.Release()
				_, err = conn.Exec(ctx, "select pg_sleep(30) /* "+marker+" */")
				return err
			})
			backend := awaitRunning(t, watch, marker, false, 1, request)[0]
			request.End()
			err := request.Answer(t, "the aborted sleep")
			next := backendRunning(t, raw)
			if after := raw.Stat().NewConnsCount(); after != before {
				t.Errorf("the %s pool dialed %d connections after the abort, want none", name, after-before)
			}
			if next != backend {
				t.Errorf("the next statement ran on backend %d, want %d, the one the abort kept", next, backend)
			}
			if !accesslog.CancelRequested(err) {
				t.Errorf("the aborted sleep answered %v, want the 57014 of a cancel request", err)
			}
		})
	}

	t.Run("(b) an aborted statement in a transaction rolls back and keeps its connection", func(t *testing.T) {
		pool := abortPool(t, database, nil)
		warmConnections(t, pool.pool, 1)
		before := pool.pool.Stat().NewConnsCount()
		const marker = "abort row b"
		request := aborttest.Serve(t, func(ctx context.Context) error {
			return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `insert into abort_rows values (3, 'written before row b''s abort')`); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, "select pg_sleep(30) /* "+marker+" */")
				return err
			})
		})
		backend := awaitRunning(t, watch, marker, false, 1, request)[0]
		request.End()
		err := request.Answer(t, "the aborted transaction")
		next := backendRunning(t, pool.pool)
		if after := pool.pool.Stat().NewConnsCount(); after != before {
			t.Errorf("the pool dialed %d connections after the abort, want none", after-before)
		}
		if next != backend {
			t.Errorf("the next statement ran on backend %d, want %d, the one the abort kept", next, backend)
		}
		if !accesslog.CancelRequested(err) {
			t.Errorf("the aborted transaction answered %v, want the 57014 of a cancel request", err)
		}
		if abortRowExists(t, watch, 3) {
			t.Error("the aborted transaction's insert is stored, want it rolled back")
		}
	})

	t.Run("(c) a held cancel lands on no connection the pool hands out", func(t *testing.T) {
		proxy := newCancelProxy(t, database.Pool.Config().ConnConfig, closesCancelAtOnce, nil)
		pool := abortPool(t, database, proxy.carries(4))
		warmConnections(t, pool.pool, 4)
		lockerHold := holdAbortRow(t, watch, 1)
		const lockerMarker, sleeperMarker, nextMarker = "abort row c locker", "abort row c sleeper", "abort row c next"
		statement := func(sql string) func(ctx context.Context) error {
			return func(ctx context.Context) error {
				_, err := pool.Exec(ctx, sql)
				return err
			}
		}
		lockers := []*aborttest.Request{
			aborttest.Serve(t, statement("select id from abort_rows where id = 1 for update /* "+lockerMarker+" */")),
			aborttest.Serve(t, statement("select id from abort_rows where id = 1 for update /* "+lockerMarker+" */")),
		}
		sleepers := []*aborttest.Request{
			aborttest.Serve(t, statement("select pg_sleep(30) /* "+sleeperMarker+" */")),
			aborttest.Serve(t, statement("select pg_sleep(30) /* "+sleeperMarker+" */")),
		}
		lockerBackends := awaitRunning(t, watch, lockerMarker, true, 2, lockers...)
		sleeperBackends := awaitRunning(t, watch, sleeperMarker, false, 2, sleepers...)
		for _, request := range slices.Concat(lockers, sleepers) {
			request.End()
		}
		held := map[uint32]heldCancel{}
		for range 4 {
			cancel := testwait.Receive(t, "each aborted statement's cancel at the proxy", proxy.held)
			held[cancel.pid] = cancel
		}
		for _, backend := range slices.Concat(lockerBackends, sleeperBackends) {
			if _, ok := held[backend]; !ok {
				t.Fatalf("the proxy holds cancels for backends %v, none for backend %d", slices.Collect(maps.Keys(held)), backend)
			}
		}
		if err := lockerHold.Rollback(ctx); err != nil {
			t.Fatalf("let row 1 go: %v", err)
		}
		for _, request := range lockers {
			if err := request.Answer(t, "a statement that waited for row 1"); err != nil {
				t.Logf("a statement that ended on its own once row 1 was let go answered %v", err)
			}
		}
		lockersEnded := time.Now()
		for _, backend := range sleeperBackends {
			proxy.forward(t, held[backend])
		}
		for _, request := range sleepers {
			if err := request.Answer(t, "a sleep its forwarded cancel ended"); !accesslog.CancelRequested(err) {
				t.Fatalf("a sleep whose cancel the proxy forwarded answered %v, want the 57014 of a cancel request", err)
			}
		}

		nextHold := holdAbortRow(t, watch, 2)
		type next struct {
			backend uint32
			err     error
		}
		answered := make(chan next, 4)
		for range 4 {
			go func() {
				conn, err := pool.pool.Acquire(ctx)
				if err != nil {
					answered <- next{err: err}
					return
				}
				defer conn.Release()
				_, err = conn.Exec(ctx, "select id from abort_rows where id = 2 for update /* "+nextMarker+" */")
				answered <- next{backend: conn.Conn().PgConn().PID(), err: err}
			}()
		}
		awaitRunning(t, watch, nextMarker, true, 4)
		if left := pgxCancelGuard + 50*time.Millisecond - time.Since(lockersEnded); left > 0 {
			testwait.Span(t, left, "pgx's CancelRequestContextWatcherHandler hands a connection back 100 ms after its cancel's answer, and nothing the test reads shows that span passing, so each held cancel waits past it before it is forwarded")
		}
		forwarded := time.Now()
		for _, backend := range lockerBackends {
			proxy.forward(t, held[backend])
		}
		gap := forwarded.Sub(lockersEnded)
		t.Logf("the held cancels of the statements that ended on their own reached Postgres %s after those statements ended, while every connection the pool handed out ran its next statement", gap.Round(time.Millisecond))
		if gap <= pgxCancelGuard {
			t.Fatalf("the held cancels were forwarded %s after their statements ended, want more than pgx's %s", gap, pgxCancelGuard)
		}
		if err := nextHold.Rollback(ctx); err != nil {
			t.Fatalf("let row 2 go: %v", err)
		}
		for range 4 {
			got := testwait.Receive(t, "a next statement", answered)
			if got.err != nil {
				t.Errorf("a next statement on backend %d (a backend of a statement that ended on its own: %t) answered %v, want none: a cancel the connection's earlier statement left reached it",
					got.backend, slices.Contains(lockerBackends, got.backend), got.err)
			}
		}
	})

	t.Run("(c) a statement another session cancels while the server's cancel is held keeps no connection", func(t *testing.T) {
		proxy := newCancelProxy(t, database.Pool.Config().ConnConfig, relaysCancelClose, nil)
		pool := abortPool(t, database, proxy.carries(1))
		warmConnections(t, pool.pool, 1)
		before := pool.pool.Stat().NewConnsCount()
		const marker = "abort row c, two cancellers"
		request := aborttest.Serve(t, func(ctx context.Context) error {
			_, err := pool.Exec(ctx, "select pg_sleep(30) /* "+marker+" */")
			return err
		})
		backend := awaitRunning(t, watch, marker, false, 1, request)[0]
		request.End()
		held := testwait.Receive(t, "the server's cancel at the proxy", proxy.held)
		if held.pid != backend {
			t.Fatalf("the proxy holds a cancel for backend %d, want %d", held.pid, backend)
		}
		if _, err := watch.Exec(ctx, `select pg_cancel_backend($1)`, backend); err != nil {
			t.Fatalf("cancel backend %d from another session: %v", backend, err)
		}
		if err := request.Answer(t, "the sleep another session cancelled"); !accesslog.CancelRequested(err) {
			t.Fatalf("the sleep another session cancelled answered %v, want the 57014 of a cancel request", err)
		}
		next := backendRunning(t, pool.pool)
		if next == backend {
			t.Errorf("the next statement ran on backend %d, the one whose cancel the proxy still holds, want a new connection", next)
		}
		if after := pool.pool.Stat().NewConnsCount(); after != before+1 {
			t.Errorf("the pool dialed %d connections after the abort, want 1 in place of the one whose cancel was never delivered", after-before)
		}
	})

	t.Run("(d) an aborted connection whose cancel is refused closes at once", func(t *testing.T) {
		proxy := newCancelProxy(t, database.Pool.Config().ConnConfig, closesCancelAtOnce, nil)
		pool := abortPool(t, database, proxy.carries(1))
		warmConnections(t, pool.pool, 1)
		before, accepted := pool.pool.Stat().NewConnsCount(), proxy.acceptedCount()
		const marker = "abort row d"
		var closed bool
		var closedAt time.Time
		request := aborttest.Serve(t, func(ctx context.Context) error {
			conn, err := pool.pool.Acquire(ctx)
			if err != nil {
				return err
			}
			defer conn.Release()
			_, err = conn.Exec(ctx, "select pg_sleep(30) /* "+marker+" */")
			closed, closedAt = conn.Conn().IsClosed(), time.Now()
			return err
		})
		backend := awaitRunning(t, watch, marker, false, 1, request)[0]
		proxy.refuse(t)
		request.End()
		err := request.Answer(t, "the sleep whose cancel was refused")
		proxy.listen(t)
		if _, cancelErr := watch.Exec(ctx, `select pg_cancel_backend($1)`, backend); cancelErr != nil {
			t.Fatalf("end the refused cancel's sleep on its backend: %v", cancelErr)
		}
		if err == nil || !closed {
			t.Fatalf("the sleep whose cancel was refused answered %v on a connection closed: %t, want an error on a closed connection", err, closed)
		}
		if took := closedAt.Sub(request.Ended()); took >= time.Second {
			t.Errorf("the connection closed %s after its request ended, want within 1 s: well before the bound of %s that a statement's deadline would wait", took, AbortedStatementBound)
		}
		backendRunning(t, pool.pool)
		if after := pool.pool.Stat().NewConnsCount(); after != before+1 {
			t.Errorf("the pool dialed %d connections after the closed one, want 1", after-before)
		}
		if got := proxy.acceptedCount(); got != accepted+1 {
			t.Errorf("the proxy carried %d new connections, want 1", got-accepted)
		}
	})

	t.Run("(e) an aborted connection whose cancel is held past the bound closes within it", func(t *testing.T) {
		proxy := newCancelProxy(t, database.Pool.Config().ConnConfig, closesCancelAtOnce, nil)
		pool := abortPool(t, database, proxy.carries(1))
		warmConnections(t, pool.pool, 1)
		before := pool.pool.Stat().NewConnsCount()
		const marker = "abort row e"
		var closed bool
		var closedAt time.Time
		request := aborttest.Serve(t, func(ctx context.Context) error {
			conn, err := pool.pool.Acquire(ctx)
			if err != nil {
				return err
			}
			defer conn.Release()
			_, err = conn.Exec(ctx, "select pg_sleep(30) /* "+marker+" */")
			closed, closedAt = conn.Conn().IsClosed(), time.Now()
			return err
		})
		backend := awaitRunning(t, watch, marker, false, 1, request)[0]
		request.End()
		cancel := testwait.Receive(t, "the sleep's cancel at the proxy", proxy.held)
		err := request.Answer(t, "the sleep whose cancel is held")
		if cancel.pid != backend {
			t.Fatalf("the proxy holds a cancel for backend %d, want %d", cancel.pid, backend)
		}
		proxy.forward(t, cancel)
		if err == nil || !closed {
			t.Fatalf("the sleep whose cancel is held answered %v on a connection closed: %t, want an error on a closed connection", err, closed)
		}
		if took := closedAt.Sub(request.Ended()); took >= AbortedStatementBound+time.Second {
			t.Errorf("the connection closed %s after its request ended, want within the bound of %s", took, AbortedStatementBound)
		}
		backendRunning(t, pool.pool)
		if after := pool.pool.Stat().NewConnsCount(); after != before+1 {
			t.Errorf("the pool dialed %d connections after the closed one, want 1", after-before)
		}
	})

	serverTLS, roots := abortTestCertificates(t)
	for _, mode := range []struct {
		name   string
		client *tls.Config
	}{
		{"sslmode=require", &tls.Config{InsecureSkipVerify: true}},
		{"sslmode=verify-full", &tls.Config{RootCAs: roots, ServerName: "localhost"}},
	} {
		overTLS := func(proxy *cancelProxy) func(*pgxpool.Config) {
			return func(config *pgxpool.Config) {
				proxy.carries(1)(config)
				config.ConnConfig.TLSConfig = mode.client.Clone()
			}
		}

		for _, end := range []struct {
			name   string
			answer cancelAnswer
		}{
			{"close_notify and FIN", relaysCancelClose},
			{"close_notify, then a reset of the client's own", relaysCancelReset},
		} {
			t.Run("TLS ("+mode.name+"): an aborted statement whose cancel the server takes and ends with "+end.name+" keeps its connection", func(t *testing.T) {
				proxy := newCancelProxy(t, database.Pool.Config().ConnConfig, end.answer, serverTLS)
				pool := abortPool(t, database, overTLS(proxy))
				warmConnections(t, pool.pool, 1)
				before := pool.pool.Stat().NewConnsCount()
				marker := "abort over TLS, " + mode.name + ", " + end.name
				request := aborttest.Serve(t, func(ctx context.Context) error {
					_, err := pool.Exec(ctx, "select pg_sleep(30) /* "+marker+" */")
					return err
				})
				backend := awaitRunning(t, watch, marker, false, 1, request)[0]
				request.End()
				held := testwait.Receive(t, "the server's cancel at the proxy", proxy.held)
				if held.pid != backend {
					t.Fatalf("the proxy holds a cancel for backend %d, want %d", held.pid, backend)
				}
				proxy.forward(t, held)
				err := request.Answer(t, "the aborted sleep")
				next := backendRunning(t, pool.pool)
				if after := pool.pool.Stat().NewConnsCount(); after != before {
					t.Errorf("the pool dialed %d connections after the abort, want none", after-before)
				}
				if next != backend {
					t.Errorf("the next statement ran on backend %d, want %d, the one the abort kept", next, backend)
				}
				if !accesslog.CancelRequested(err) {
					t.Errorf("the aborted sleep answered %v, want the 57014 of a cancel request", err)
				}
			})
		}

		t.Run("TLS ("+mode.name+"): an aborted connection whose cancel is held past the bound closes within it", func(t *testing.T) {
			proxy := newCancelProxy(t, database.Pool.Config().ConnConfig, closesCancelAtOnce, serverTLS)
			pool := abortPool(t, database, overTLS(proxy))
			warmConnections(t, pool.pool, 1)
			before := pool.pool.Stat().NewConnsCount()
			marker := "abort over TLS held past the bound, " + mode.name
			var closed bool
			var closedAt time.Time
			request := aborttest.Serve(t, func(ctx context.Context) error {
				conn, err := pool.pool.Acquire(ctx)
				if err != nil {
					return err
				}
				defer conn.Release()
				_, err = conn.Exec(ctx, "select pg_sleep(30) /* "+marker+" */")
				closed, closedAt = conn.Conn().IsClosed(), time.Now()
				return err
			})
			backend := awaitRunning(t, watch, marker, false, 1, request)[0]
			request.End()
			held := testwait.Receive(t, "the sleep's cancel at the proxy", proxy.held)
			err := request.Answer(t, "the sleep whose cancel is held")
			if held.pid != backend {
				t.Fatalf("the proxy holds a cancel for backend %d, want %d", held.pid, backend)
			}
			proxy.forward(t, held)
			if err == nil || !closed {
				t.Fatalf("the sleep whose cancel is held answered %v on a connection closed: %t, want an error on a closed connection", err, closed)
			}
			if took := closedAt.Sub(request.Ended()); took >= AbortedStatementBound+time.Second {
				t.Errorf("the connection closed %s after its request ended, want within the bound of %s", took, AbortedStatementBound)
			}
			backendRunning(t, pool.pool)
			if after := pool.pool.Stat().NewConnsCount(); after != before+1 {
				t.Errorf("the pool dialed %d connections after the closed one, want 1", after-before)
			}
		})

		t.Run("TLS ("+mode.name+"): a statement another session cancels while the server's cancel is held keeps no connection", func(t *testing.T) {
			proxy := newCancelProxy(t, database.Pool.Config().ConnConfig, relaysCancelClose, serverTLS)
			pool := abortPool(t, database, overTLS(proxy))
			warmConnections(t, pool.pool, 1)
			before := pool.pool.Stat().NewConnsCount()
			marker := "abort over TLS, two cancellers, " + mode.name
			request := aborttest.Serve(t, func(ctx context.Context) error {
				_, err := pool.Exec(ctx, "select pg_sleep(30) /* "+marker+" */")
				return err
			})
			backend := awaitRunning(t, watch, marker, false, 1, request)[0]
			request.End()
			held := testwait.Receive(t, "the server's cancel at the proxy", proxy.held)
			if held.pid != backend {
				t.Fatalf("the proxy holds a cancel for backend %d, want %d", held.pid, backend)
			}
			if _, err := watch.Exec(ctx, `select pg_cancel_backend($1)`, backend); err != nil {
				t.Fatalf("cancel backend %d from another session: %v", backend, err)
			}
			if err := request.Answer(t, "the sleep another session cancelled"); !accesslog.CancelRequested(err) {
				t.Fatalf("the sleep another session cancelled answered %v, want the 57014 of a cancel request", err)
			}
			next := backendRunning(t, pool.pool)
			if next == backend {
				t.Errorf("the next statement ran on backend %d, the one whose cancel the proxy still holds, want a new connection", next)
			}
			if after := pool.pool.Stat().NewConnsCount(); after != before+1 {
				t.Errorf("the pool dialed %d connections after the abort, want 1 in place of the one whose cancel was never delivered", after-before)
			}
		})
	}

	t.Run("an abort near the GitHub GraphQL slot's lock leaves no kept connection holding it", func(t *testing.T) {
		aborttest.ShadowLocks(t, watch)
		pool := abortPool(t, database, aborttest.ShadowedLocks)
		request := aborttest.Serve(t, func(ctx context.Context) error {
			release, err := pool.TakeGraphQLSlot(ctx, 7287, false)
			if err == nil {
				release()
			}
			return err
		})
		holder := testwait.Until(t, "the slot's lock to be granted while its statement runs", func() ([]uint32, bool) {
			holders := aborttest.AdvisoryLockHolders(t, watch)
			return holders, len(holders) == 1
		})[0]
		request.End()
		if err := request.Answer(t, "the slot's aborted wait"); err == nil {
			t.Fatal("the slot's aborted wait answered no error")
		}
		slots, err := pool.githubGraphQLPool(false)
		if err != nil {
			t.Fatalf("open the targeted GitHub GraphQL pool: %v", err)
		}
		for _, holding := range aborttest.KeptLockHolders(t, slots, watch) {
			t.Errorf("backend %d holds an advisory lock and the pool kept it (the lock was granted to backend %d)", holding, holder)
		}
	})

	t.Run("an ended request's commit rolls back and answers the request's error", func(t *testing.T) {
		pool := abortPool(t, database, nil)
		warmConnections(t, pool.pool, 1)
		before := pool.pool.Stat().NewConnsCount()
		wrote := make(chan uint32, 1)
		request := aborttest.Serve(t, func(ctx context.Context) error {
			tx, err := pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(ctx) }()
			var backend uint32
			if err := tx.QueryRow(ctx, `insert into abort_rows values (4, 'written by an ended request') returning pg_backend_pid()`).Scan(&backend); err != nil {
				return err
			}
			wrote <- backend
			<-ctx.Done()
			return tx.Commit(ctx)
		})
		backend := testwait.Receive(t, "the request's write", wrote)
		request.End()
		err := request.Answer(t, "the ended request's commit")
		if !errors.Is(err, context.Canceled) {
			t.Errorf("the ended request's commit answered %v, want the request's %v", err, context.Canceled)
		}
		if abortRowExists(t, watch, 4) {
			t.Error("the ended request's write is stored, want it rolled back")
		}
		if next := backendRunning(t, pool.pool); next != backend {
			t.Errorf("the next statement ran on backend %d, want %d, the one the rollback kept", next, backend)
		}
		if after := pool.pool.Stat().NewConnsCount(); after != before {
			t.Errorf("the pool dialed %d connections after the ended commit, want none", after-before)
		}
	})

	t.Run("a detached write of an ended request commits", func(t *testing.T) {
		pool := abortPool(t, database, nil)
		waiting := make(chan struct{})
		request := aborttest.Serve(t, func(ctx context.Context) error {
			close(waiting)
			<-ctx.Done()
			detached := context.WithoutCancel(ctx)
			tx, err := pool.Begin(detached)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(detached) }()
			if _, err := tx.Exec(detached, `insert into abort_rows values (5, 'written on a detached context')`); err != nil {
				return err
			}
			return tx.Commit(detached)
		})
		testwait.Receive(t, "the request's handler to start", waiting)
		request.End()
		if err := request.Answer(t, "the detached write"); err != nil {
			t.Errorf("the detached write answered %v, want its commit", err)
		}
		if !abortRowExists(t, watch, 5) {
			t.Error("the detached write is not stored, want it committed")
		}
	})

	for _, name := range abortPoolsOf(closesOnEveryEnd) {
		t.Run("an aborted statement on the "+name+" pool closes its connection", func(t *testing.T) {
			pool := abortPool(t, database, nil)
			connect := connectorByName(t, pool, name)
			marker := "abort on " + name
			var closed bool
			request := aborttest.Serve(t, func(ctx context.Context) error {
				conn, release, err := connect(ctx)
				if err != nil {
					return err
				}
				defer release()
				_, err = conn.Exec(ctx, "select pg_sleep(30) /* "+marker+" */")
				closed = conn.IsClosed()
				return err
			})
			awaitRunning(t, watch, marker, false, 1, request)
			request.End()
			if err := request.Answer(t, "the aborted sleep"); err == nil {
				t.Fatal("the aborted sleep answered no error")
			}
			if !closed {
				t.Errorf("the aborted sleep kept its connection on the %s pool, want it closed as at a statement's own deadline", name)
			}
		})
	}
}

var abortBoundPattern = regexp.MustCompile(`within (\d+(?:\.\d+)?) s \(the abort bound\)`)

func readmeAbortBound(t *testing.T) time.Duration {
	t.Helper()
	readme, err := os.ReadFile(filepath.Join("..", "..", "..", "cmd", "dispatch", "README.md"))
	if err != nil {
		t.Fatalf("read the server's README: %v", err)
	}
	match := abortBoundPattern.FindSubmatch(readme)
	if match == nil {
		t.Fatalf("the server's README states no bound that %q reads", abortBoundPattern)
	}
	seconds, err := strconv.ParseFloat(string(match[1]), 64)
	if err != nil {
		t.Fatalf("read the README's abort bound %q: %v", match[1], err)
	}
	return time.Duration(seconds * float64(time.Second))
}

type abortClass string

const (
	requestStatements  abortClass = "a request's statement runs here"
	noRequestStatement abortClass = "no request's statement"
	closesOnEveryEnd   abortClass = "an ended context closes the connection"
)

var abortInventory = map[string]struct {
	class  abortClass
	caller string
}{
	"requests":                {requestStatements, "every route's statements: Pool.Query, Exec, SendBatch, Acquire and Begin"},
	"rooms":                   {requestStatements, "a document read's stamp (docs' read cache, PgVersioned.DocumentStamp) and the ask texts' stamps (PgVersioned.DocumentStamps)"},
	"horizon":                 {requestStatements, "GET /auth/whoami's event head: events.Horizon.WriterFloor and Persisted on the request's context (api's eventFeedHead)"},
	"room-appends":            {closesOnEveryEnd, "a room's batch of browser updates under the room's session lock, which closing the connection frees (docs' appendRoomTx)"},
	"health":                  {closesOnEveryEnd, "the health probes, short reads under bounds of their own (HealthyOnBy, HealthyWithin, PingHealthWithin)"},
	"listen":                  {closesOnEveryEnd, "Listener and Dedicated, whose connections leave the pool (Hijack) and never pass PrepareConn"},
	"leases":                  {closesOnEveryEnd, "duty.Exclusive's leases and duty.Hold's holds, whose stopped passes leave the pool (LeasePool.detachStoppedPasses)"},
	"outbox":                  {noRequestStatement, "the events outbox's scan and its publisher hold (outbox.Outbox.Run)"},
	"relay":                   {noRequestStatement, "the delivery relay, on the outbox intent pass's context (api.Background.RelayIntent)"},
	"compaction":              {noRequestStatement, "document compaction: its sweep, its queue and the rooms' close, on contexts of their own"},
	"text-trees":              {noRequestStatement, "the display tree fill (texttreefill.Run)"},
	"github-graphql-bulk":     {noRequestStatement, "the GitHub GraphQL slot (TakeGraphQLSlot) of the CI reconcile's rollups and the merge window's and merge bot's reads, background passes"},
	"github-graphql-targeted": {noRequestStatement, "the GitHub GraphQL slot (TakeGraphQLSlot) of the CI repairs' and the merge window's reads, background passes"},
}

func abortPoolsOf(class abortClass) []string {
	var names []string
	for name, entry := range abortInventory {
		if entry.class == class {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func abortPool(t *testing.T, database *Store, configure func(*pgxpool.Config)) *Pool {
	t.Helper()
	config := database.Pool.Config()
	if configure != nil {
		configure(config)
	}
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool on the test's database: %v", err)
	}
	pool := NewPool(opened)
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the abort row's pool to come back, so the pool closes", pool.Close)
	})
	return pool
}

func openEveryPool(t *testing.T, pool *Pool) {
	t.Helper()
	opens := map[string]func() error{
		"rooms":        func() error { _, err := pool.Rooms(); return err },
		"room-appends": func() error { _, err := pool.RoomAppends(); return err },
		"health":       func() error { _, err := pool.healthPool(); return err },
		"leases":       func() error { _, err := pool.Leases(); return err },
		"outbox":       func() error { _, err := pool.Outbox(); return err },
		"relay":        pool.OpenRelay,
		"compaction":   func() error { _, err := pool.Compaction(); return err },
		"horizon":      func() error { _, err := pool.Horizon(); return err },
		"text-trees":   func() error { _, err := pool.TextTrees(); return err },
		"github-graphql-bulk": func() error {
			_, err := pool.githubGraphQLPool(true)
			return err
		},
		"github-graphql-targeted": func() error {
			_, err := pool.githubGraphQLPool(false)
			return err
		},
		"listen": func() error {
			listener, err := pool.Listener(context.Background())
			if err == nil {
				t.Cleanup(func() { _ = listener.Close(context.Background()) })
			}
			return err
		},
	}
	for name, open := range opens {
		if err := open(); err != nil {
			t.Fatalf("open the %s pool: %v", name, err)
		}
	}
}

func pooledByName(t *testing.T, pool *Pool, name string) *pgxpool.Pool {
	t.Helper()
	var opened *pgxpool.Pool
	var err error
	switch name {
	case "requests":
		opened = pool.pool
	case "rooms":
		opened, err = pool.Rooms()
	case "horizon":
		opened, err = pool.Horizon()
	case "room-appends":
		opened, err = pool.RoomAppends()
	case "health":
		opened, err = pool.healthPool()
	case "leases":
		var leases *LeaseCallers
		if leases, err = pool.Leases(); err == nil {
			opened = leases.pool.pool
		}
	default:
		t.Fatalf("the test acquires from no pool named %q", name)
	}
	if err != nil {
		t.Fatalf("open the %s pool: %v", name, err)
	}
	return opened
}

func connectorByName(t *testing.T, pool *Pool, name string) func(ctx context.Context) (*pgx.Conn, func(), error) {
	t.Helper()
	if name == "listen" {
		return func(ctx context.Context) (*pgx.Conn, func(), error) {
			conn, err := pool.Listener(ctx)
			if err != nil {
				return nil, nil, err
			}
			return conn, func() { _ = conn.Close(context.Background()) }, nil
		}
	}
	raw := pooledByName(t, pool, name)
	return func(ctx context.Context) (*pgx.Conn, func(), error) {
		conn, err := raw.Acquire(ctx)
		if err != nil {
			return nil, nil, err
		}
		return conn.Conn(), conn.Release, nil
	}
}

func warmConnections(t *testing.T, pool *pgxpool.Pool, n int) {
	t.Helper()
	ctx := context.Background()
	conns := make([]*pgxpool.Conn, 0, n)
	defer func() {
		for _, conn := range conns {
			conn.Release()
		}
	}()
	for range n {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("open a connection of the row's pool: %v", err)
		}
		conns = append(conns, conn)
		if _, err := conn.Exec(ctx, "select 1"); err != nil {
			t.Fatalf("run a statement on a connection of the row's pool: %v", err)
		}
	}
}

func backendRunning(t *testing.T, pool *pgxpool.Pool) uint32 {
	t.Helper()
	var backend uint32
	if err := pool.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&backend); err != nil {
		t.Fatalf("run the next statement on the row's pool: %v", err)
	}
	return backend
}

func holdAbortRow(t *testing.T, watch *Pool, id int) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := watch.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds row %d: %v", id, err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `select id from abort_rows where id = $1 for update`, id); err != nil {
		t.Fatalf("hold row %d: %v", id, err)
	}
	return tx
}

func abortRowExists(t *testing.T, watch *Pool, id int) bool {
	t.Helper()
	var exists bool
	if err := watch.QueryRow(context.Background(), `select exists (select 1 from abort_rows where id = $1)`, id).Scan(&exists); err != nil {
		t.Fatalf("read row %d: %v", id, err)
	}
	return exists
}

func awaitRunning(t *testing.T, watch *Pool, marker string, queued bool, want int, requests ...*aborttest.Request) []uint32 {
	t.Helper()
	predicate := "state = 'active'"
	if queued {
		predicate = lockwaittest.Waiting
	}
	type reading struct {
		Backends []uint32
		Early    error
	}
	got := testwait.Until(t, fmt.Sprintf("%d backends to run the statement marked %q", want, marker), func() (reading, bool) {
		for _, request := range requests {
			if early, err := request.AnsweredEarly(); early {
				return reading{Early: fmt.Errorf("a request answered %v", err)}, true
			}
		}
		rows, err := watch.Query(context.Background(), `
			select pid from pg_stat_activity
			where datname = current_database() and pid <> pg_backend_pid() and strpos(query, $1) > 0 and `+predicate+`
			order by pid`, marker)
		if err != nil {
			return reading{Early: err}, true
		}
		backends, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			return reading{Early: err}, true
		}
		return reading{Backends: backends}, len(backends) == want
	})
	if got.Early != nil {
		t.Fatalf("waiting for the statement marked %q: %v", marker, got.Early)
	}
	return got.Backends
}

const pgxCancelGuard = 100 * time.Millisecond

const (
	cancelRequestCode = 80877102
	sslRequestCode    = 80877103
)

type heldCancel struct {
	pid    uint32
	packet []byte
	client net.Conn
}

type cancelAnswer int

const (
	closesCancelAtOnce cancelAnswer = iota
	relaysCancelClose
	relaysCancelReset
)

type cancelProxy struct {
	network, address string
	at               string
	answer           cancelAnswer
	serverTLS        *tls.Config
	held             chan heldCancel

	mu       sync.Mutex
	listener net.Listener
	accepted int
	sockets  []net.Conn
	closed   bool
	carrying sync.WaitGroup
}

func newCancelProxy(t *testing.T, config *pgx.ConnConfig, answer cancelAnswer, serverTLS *tls.Config) *cancelProxy {
	t.Helper()
	network, address := pgconn.NetworkAddress(config.Host, config.Port)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the proxy: %v", err)
	}
	proxy := &cancelProxy{network: network, address: address, at: listener.Addr().String(), answer: answer, serverTLS: serverTLS, held: make(chan heldCancel, 64)}
	proxy.serve(listener)
	t.Cleanup(proxy.close)
	return proxy
}

func (p *cancelProxy) carries(maxConns int32) func(*pgxpool.Config) {
	return func(config *pgxpool.Config) {
		host, port, _ := net.SplitHostPort(p.at)
		parsed, _ := strconv.ParseUint(port, 10, 16)
		config.ConnConfig.Host = host
		config.ConnConfig.Port = uint16(parsed)
		config.ConnConfig.Fallbacks = nil
		config.ConnConfig.TLSConfig = nil
		config.MaxConns = maxConns
	}
}

func (p *cancelProxy) serve(listener net.Listener) {
	p.mu.Lock()
	p.listener = listener
	p.mu.Unlock()
	p.carrying.Add(1)
	go func() {
		defer p.carrying.Done()
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			p.track(client)
			p.carrying.Add(1)
			go func() {
				defer p.carrying.Done()
				p.carry(client)
			}()
		}
	}()
}

func (p *cancelProxy) track(socket net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		_ = socket.Close()
		return
	}
	p.sockets = append(p.sockets, socket)
}

func (p *cancelProxy) carry(client net.Conn) {
	var head [8]byte
	if _, err := io.ReadFull(client, head[:]); err != nil {
		_ = client.Close()
		return
	}
	if p.serverTLS != nil && binary.BigEndian.Uint32(head[4:8]) == sslRequestCode {
		if _, err := client.Write([]byte{'S'}); err != nil {
			_ = client.Close()
			return
		}
		client = tls.Server(client, p.serverTLS)
		if _, err := io.ReadFull(client, head[:]); err != nil {
			_ = client.Close()
			return
		}
	}
	length := binary.BigEndian.Uint32(head[0:4])
	if binary.BigEndian.Uint32(head[4:8]) == cancelRequestCode && length >= 12 && length <= 1024 {
		packet := make([]byte, length)
		copy(packet, head[:])
		if _, err := io.ReadFull(client, packet[8:]); err != nil {
			_ = client.Close()
			return
		}
		cancel := heldCancel{pid: binary.BigEndian.Uint32(packet[8:12]), packet: packet}
		if p.answer != closesCancelAtOnce {
			cancel.client = client
		} else {
			_ = client.Close()
		}
		p.held <- cancel
		return
	}
	p.mu.Lock()
	p.accepted++
	p.mu.Unlock()
	server, err := net.Dial(p.network, p.address)
	if err != nil {
		_ = client.Close()
		return
	}
	p.track(server)
	if _, err := server.Write(head[:]); err != nil {
		_ = client.Close()
		_ = server.Close()
		return
	}
	done := make(chan struct{}, 2)
	pipe := func(to, from net.Conn) {
		_, _ = io.Copy(to, from)
		_ = to.Close()
		_ = from.Close()
		done <- struct{}{}
	}
	go pipe(server, client)
	go pipe(client, server)
	<-done
	<-done
}

func (p *cancelProxy) forward(t *testing.T, cancel heldCancel) {
	t.Helper()
	conn, err := net.Dial(p.network, p.address)
	if err != nil {
		t.Fatalf("dial Postgres to forward backend %d's cancel: %v", cancel.pid, err)
	}
	defer conn.Close()
	if _, err := conn.Write(cancel.packet); err != nil {
		t.Fatalf("forward backend %d's cancel: %v", cancel.pid, err)
	}
	_, _ = io.Copy(io.Discard, conn)
	if cancel.client != nil {
		p.endCancel(cancel.client)
	}
}

func (p *cancelProxy) endCancel(client net.Conn) {
	session, ok := client.(*tls.Conn)
	if !ok {
		_ = client.Close()
		return
	}
	raw := session.NetConn().(*net.TCPConn)
	_ = session.CloseWrite()
	if p.answer == relaysCancelClose {
		_ = raw.CloseWrite()
	}
	_ = session.SetReadDeadline(time.Now().Add(AbortedStatementBound))
	_, _ = io.Copy(io.Discard, session)
	if p.answer == relaysCancelReset {
		_ = raw.SetLinger(0)
	}
	_ = raw.Close()
}

func (p *cancelProxy) refuse(t *testing.T) {
	t.Helper()
	p.mu.Lock()
	listener := p.listener
	p.listener = nil
	p.mu.Unlock()
	if err := listener.Close(); err != nil {
		t.Fatalf("close the proxy's listener: %v", err)
	}
}

func (p *cancelProxy) listen(t *testing.T) {
	t.Helper()
	listener, err := net.Listen("tcp", p.at)
	if err != nil {
		t.Fatalf("listen for the proxy again at %s: %v", p.at, err)
	}
	p.serve(listener)
}

func (p *cancelProxy) acceptedCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.accepted
}

func (p *cancelProxy) close() {
	p.mu.Lock()
	p.closed = true
	if p.listener != nil {
		_ = p.listener.Close()
	}
	sockets := p.sockets
	p.mu.Unlock()
	for _, socket := range sockets {
		_ = socket.Close()
	}
	p.carrying.Wait()
}

func abortTestCertificates(t *testing.T) (*tls.Config, *x509.CertPool) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("make the test CA's key: %v", err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "abort test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("make the test CA: %v", err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("read the test CA: %v", err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("make the proxy's key: %v", err)
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "localhost"},
		DNSNames:     []string{"localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("make the proxy's certificate: %v", err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}}}, roots
}

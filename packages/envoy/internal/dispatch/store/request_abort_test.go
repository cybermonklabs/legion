package store

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

//nolint:paralleltest // rows (d) and (e) and the TLS held row hold wall-clock bounds (a refused cancel closes within 1 s of the abort; a held one within AbortedStatementBound and 1 s; no second cancel comes for 1 s after), and row (c) needs the held cancels' statements answered inside AbortedStatementBound: the parallel tests' load could break either.
func TestAnAbortedRequestKeepsItsPooledConnection(t *testing.T) {
	t.Logf("the server's abort bound is %s", AbortedStatementBound)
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
			pool := servingPool(t, database)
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
			if !cancelRequested(err) {
				t.Errorf("the aborted sleep answered %v, want the 57014 of a cancel request", err)
			}
			requireDropped(t, pool, name, DroppedKept)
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
		if !cancelRequested(err) {
			t.Errorf("the aborted transaction answered %v, want the 57014 of a cancel request", err)
		}
		if abortRowExists(t, watch, 3) {
			t.Error("the aborted transaction's insert is stored, want it rolled back")
		}
	})

	for _, batched := range []struct {
		name                          string
		prepared, unread, transaction bool
	}{
		{name: "a pool batch whose results are read"},
		{name: "a pool batch of prepared statements, closed unread", prepared: true, unread: true},
		{name: "a batch in a transaction", prepared: true, transaction: true},
	} {
		t.Run("(b) "+batched.name+", aborted at its second statement, keeps its connection", func(t *testing.T) {
			pool := abortPool(t, database, nil)
			warmConnections(t, pool.pool, 1)
			marker := "abort row b in " + batched.name
			send := func(ctx context.Context, on interface {
				SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
			}, seconds float64) error {
				batch := &pgx.Batch{}
				batch.Queue("select count(*) from abort_rows /* before " + marker + " */")
				batch.Queue("select pg_sleep($1) /* "+marker+" */", seconds)
				batch.Queue("select note from abort_rows where id = $1 /* after "+marker+" */", 1)
				results := on.SendBatch(ctx, batch)
				if !batched.unread {
					for range batch.Len() {
						if _, err := results.Exec(); err != nil {
							_ = results.Close()
							return err
						}
					}
				}
				return results.Close()
			}
			if batched.prepared {
				if err := send(ctx, pool, 0); err != nil {
					t.Fatalf("prepare the batch's statements: %v", err)
				}
			}
			before := pool.pool.Stat().NewConnsCount()
			request := aborttest.Serve(t, func(ctx context.Context) error {
				if !batched.transaction {
					return send(ctx, pool, 30)
				}
				return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `insert into abort_rows values (20, 'written before the batch''s abort')`); err != nil {
						return err
					}
					return send(ctx, tx, 30)
				})
			})
			backend := awaitRunning(t, watch, "select pg_sleep($1) /* "+marker, false, 1, request)[0]
			request.End()
			requireKeptByTheAbort(t, pool.pool, backend, before, request.Answer(t, "the aborted batch"))
			if abortRowExists(t, watch, 20) {
				t.Error("the aborted transaction's insert is stored, want it rolled back")
			}
		})
	}

	t.Run("(b) a write batch aborted while it waits for a lock under its lift rolls back and keeps its connection", func(t *testing.T) {
		pool := abortPool(t, database, nil)
		warmConnections(t, pool.pool, 1)
		before := pool.pool.Stat().NewConnsCount()
		hold := holdAbortRow(t, watch, 1)
		const lock = `select 1 from abort_rows where id = $1 for no key update`
		request := aborttest.Serve(t, func(ctx context.Context) error {
			return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				batch := NewWriteBatch(ctx)
				batch.Queue("write before the lock", `insert into abort_rows values ($1, 'written before the lock')`, 21)
				batch.QueueLockWait("take the held row", lock, 1)
				return batch.Send(ctx, tx)
			})
		})
		backend := awaitRunning(t, watch, lock, true, 1, request)[0]
		request.End()
		err := request.Answer(t, "the aborted write batch")
		if err := hold.Rollback(ctx); err != nil {
			t.Fatalf("release the held row: %v", err)
		}
		requireKeptByTheAbort(t, pool.pool, backend, before, err)
		if abortRowExists(t, watch, 21) {
			t.Error("the aborted write batch's insert is stored, want it rolled back")
		}
	})

	t.Run("(c) a cancel taken after its statement ended keeps the connection and ends no later statement", func(t *testing.T) {
		proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, nil, AbortedStatementBound)
		pool := abortPool(t, database, proxy.Carries(4))
		warmConnections(t, pool.pool, 4)
		before := pool.pool.Stat().NewConnsCount()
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
		held := map[uint32]aborttest.HeldCancel{}
		for range 4 {
			cancel := testwait.Receive(t, "each aborted statement's cancel at the proxy", proxy.Held)
			held[cancel.PID] = cancel
		}
		for _, backend := range slices.Concat(lockerBackends, sleeperBackends) {
			if _, ok := held[backend]; !ok {
				t.Fatalf("the proxy holds cancels for backends %v, none for backend %d", slices.Collect(maps.Keys(held)), backend)
			}
		}
		if err := lockerHold.Rollback(ctx); err != nil {
			t.Fatalf("let row 1 go: %v", err)
		}
		for _, backend := range lockerBackends {
			awaitIdle(t, watch, backend)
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
		testwait.Span(t, 150*time.Millisecond, "pgx's CancelRequestContextWatcherHandler hands a connection back 100 ms after its statement ends, and nothing the test reads shows that span passing, so each held cancel waits past it before it is forwarded")
		for _, backend := range slices.Concat(lockerBackends, sleeperBackends) {
			proxy.Forward(t, held[backend])
		}
		for _, request := range lockers {
			if err := request.Answer(t, "a statement that ended with its result before the server took its cancel"); err != nil {
				t.Errorf("a statement that ended with its result before the server took its cancel answered %v, want its result", err)
			}
		}
		for _, request := range sleepers {
			if err := request.Answer(t, "a sleep its forwarded cancel ended"); !cancelRequested(err) {
				t.Errorf("a sleep whose cancel the proxy forwarded answered %v, want the 57014 of a cancel request", err)
			}
		}
		testwait.Until(t, "each next statement to wait for row 2 or to answer", func() (int, bool) {
			var waiting int
			if err := watch.QueryRow(ctx, `
				select count(*) from pg_stat_activity
				where datname = current_database() and pid <> pg_backend_pid() and strpos(query, $1) > 0 and `+lockwaittest.Waiting, nextMarker).Scan(&waiting); err != nil {
				t.Fatalf("read the next statements: %v", err)
			}
			settled := waiting + len(answered)
			return settled, settled == 4
		})
		testwait.Span(t, 200*time.Millisecond, "nothing shows a signal that never comes, so each next statement waits for row 2 past the time a late one would take")
		if err := nextHold.Rollback(ctx); err != nil {
			t.Fatalf("let row 2 go: %v", err)
		}
		for range 4 {
			got := testwait.Receive(t, "a next statement", answered)
			if got.err != nil {
				t.Errorf("a next statement on backend %d (a backend of a statement that ended on its own: %t) answered %v, want its result: a cancel the connection's earlier statement left reached it",
					got.backend, slices.Contains(lockerBackends, got.backend), got.err)
			}
		}
		if after := pool.pool.Stat().NewConnsCount(); after != before {
			t.Errorf("the pool dialed %d connections after the aborts, want none: the server took each cancel within the bound", after-before)
		}
		requireDropped(t, pool, "system", DroppedKept, DroppedKept, DroppedKept, DroppedKept)
	})

	t.Run("(i) a cancel the server takes after its statement's own result keeps the connection of a pool of one", func(t *testing.T) {
		keepsItsOnlyConnection(t, database, nil, func(proxy *aborttest.CancelProxy) func(*pgxpool.Config) { return proxy.Carries(1) }, "abort row i")
	})

	t.Run("(c) a statement another session cancels while the server's cancel is held keeps no connection", func(t *testing.T) {
		proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, nil, AbortedStatementBound)
		pool := abortPool(t, database, proxy.Carries(1))
		warmConnections(t, pool.pool, 1)
		before := pool.pool.Stat().NewConnsCount()
		const marker = "abort row c, two cancellers"
		request := aborttest.Serve(t, func(ctx context.Context) error {
			_, err := pool.Exec(ctx, "select pg_sleep(30) /* "+marker+" */")
			return err
		})
		backend := awaitRunning(t, watch, marker, false, 1, request)[0]
		request.End()
		held := testwait.Receive(t, "the server's cancel at the proxy", proxy.Held)
		if held.PID != backend {
			t.Fatalf("the proxy holds a cancel for backend %d, want %d", held.PID, backend)
		}
		if _, err := watch.Exec(ctx, `select pg_cancel_backend($1)`, backend); err != nil {
			t.Fatalf("cancel backend %d from another session: %v", backend, err)
		}
		if err := request.Answer(t, "the sleep another session cancelled"); !cancelRequested(err) {
			t.Fatalf("the sleep another session cancelled answered %v, want the 57014 of a cancel request", err)
		}
		requireNotParked(t, pool.pool)
		next := backendRunning(t, pool.pool)
		if next == backend {
			t.Errorf("the next statement ran on backend %d, the one whose cancel the proxy still holds, want a new connection", next)
		}
		if after := pool.pool.Stat().NewConnsCount(); after != before+1 {
			t.Errorf("the pool dialed %d connections after the abort, want 1 in place of the one whose cancel was never delivered", after-before)
		}
		requireNoSecondCancel(t, proxy)
		requireDropped(t, pool, "system", DroppedCancelUndelivered)
	})

	t.Run("(i) a statement that ends on its own timeout keeps its connection once the server takes its cancel", func(t *testing.T) {
		proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, nil, AbortedStatementBound)
		pool := abortPool(t, database, proxy.Carries(1))
		warmConnections(t, pool.pool, 1)
		before := pool.pool.Stat().NewConnsCount()
		const marker = "abort row c statement timeout"
		request := aborttest.Serve(t, func(ctx context.Context) error {
			tx, err := pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `set local statement_timeout = '1s'`); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "select pg_sleep(30) /* "+marker+" */")
			return err
		})
		backend := awaitRunning(t, watch, marker, false, 1, request)[0]
		request.End()
		held := testwait.Receive(t, "the timed statement's cancel at the proxy", proxy.Held)
		if held.PID != backend {
			t.Fatalf("the proxy holds a cancel for backend %d, want %d", held.PID, backend)
		}
		awaitIdle(t, watch, backend)
		proxy.Forward(t, held)
		err := request.Answer(t, "the statement's own timeout")
		pgErr, ok := errors.AsType[*pgconn.PgError](err)
		if !ok || pgErr.Code != "57014" || pgErr.Message != "canceling statement due to statement timeout" {
			t.Fatalf("the statement answered %v, want statement_timeout's 57014", err)
		}
		if next := backendRunning(t, pool.pool); next != backend {
			t.Errorf("the next statement ran on backend %d, want %d, whose statement timed out before the server took its cancel", next, backend)
		}
		if after := pool.pool.Stat().NewConnsCount(); after != before {
			t.Errorf("the pool dialed %d connections after the statement's timeout, want none", after-before)
		}
		requireDropped(t, pool, "system", DroppedKept)
	})

	t.Run("(d) an aborted connection whose cancel is refused closes at once", func(t *testing.T) {
		proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, nil, AbortedStatementBound)
		pool := abortPool(t, database, proxy.Carries(1))
		warmConnections(t, pool.pool, 1)
		before, accepted := pool.pool.Stat().NewConnsCount(), proxy.AcceptedCount()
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
		proxy.Refuse(t)
		request.End()
		err := request.Answer(t, "the sleep whose cancel was refused")
		requirePlacesHeld(t, pool.pool, 1, "while the refused cancel's sleep still runs on its backend")
		if _, cancelErr := watch.Exec(ctx, `select pg_cancel_backend($1)`, backend); cancelErr != nil {
			t.Fatalf("end the refused cancel's sleep on its backend: %v", cancelErr)
		}
		awaitPlacesFree(t, pool.pool)
		proxy.Listen(t)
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
		if got := proxy.AcceptedCount(); got != accepted+1 {
			t.Errorf("the proxy carried %d new connections, want 1", got-accepted)
		}
		requireDropped(t, pool, "system", DroppedCancelRefused)
	})

	t.Run("(e) a statement that outlasts a cancel the server took closes its connection at the bound", func(t *testing.T) {
		pool := abortPool(t, database, nil)
		warmConnections(t, pool.pool, 1)
		const marker = "abort row e, the cancel caught"
		request := aborttest.Serve(t, func(ctx context.Context) error {
			_, err := pool.pool.Exec(ctx, "do $do$ begin perform pg_sleep(30) /* "+marker+" */; exception when query_canceled then perform pg_sleep(30); end $do$")
			return err
		})
		backend := awaitRunning(t, watch, marker, false, 1, request)[0]
		request.End()
		if err := request.Answer(t, "the statement that caught its cancel"); err == nil {
			t.Fatal("the statement that caught its cancel answered no error")
		}
		if took := time.Since(request.Ended()); took < AbortedStatementBound {
			t.Errorf("the statement that caught its cancel answered %s after its request ended, want at the %s bound", took, AbortedStatementBound)
		}
		if next := backendRunning(t, pool.pool); next == backend {
			t.Errorf("the next statement ran on backend %d, whose statement outlasted the bound, want a new connection", next)
		}
		requireDropped(t, pool, "system", DroppedPastBound)
	})

	t.Run("(e) an aborted connection whose cancel is held past the bound closes within it", func(t *testing.T) {
		proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, nil, AbortedStatementBound)
		pool := abortPool(t, database, proxy.Carries(1))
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
		cancel := testwait.Receive(t, "the sleep's cancel at the proxy", proxy.Held)
		err := request.Answer(t, "the sleep whose cancel is held")
		if cancel.PID != backend {
			t.Fatalf("the proxy holds a cancel for backend %d, want %d", cancel.PID, backend)
		}
		if again := testwait.Receive(t, "pgx's own cancel of the sleep at the proxy", proxy.Held); again.PID != backend {
			t.Fatalf("the proxy holds a second cancel for backend %d, want %d", again.PID, backend)
		} else {
			requirePlacesHeld(t, pool.pool, 1, "while the sleep still runs on its backend")
			proxy.Forward(t, again)
		}
		if err == nil || !closed {
			t.Fatalf("the sleep whose cancel is held answered %v on a connection closed: %t, want an error on a closed connection", err, closed)
		}
		if took := closedAt.Sub(request.Ended()); took >= AbortedStatementBound+time.Second {
			t.Errorf("the connection closed %s after its request ended, want within the bound of %s", took, AbortedStatementBound)
		}
		requireNotParked(t, pool.pool)
		backendRunning(t, pool.pool)
		if after := pool.pool.Stat().NewConnsCount(); after != before+1 {
			t.Errorf("the pool dialed %d connections after the closed one, want 1", after-before)
		}
		requireNoSecondCancel(t, proxy)
		requireDropped(t, pool, "system", DroppedPastBound)
	})

	serverTLS, roots := abortTestCertificates(t)
	for _, mode := range []struct {
		name   string
		client *tls.Config
	}{
		{"sslmode=require", &tls.Config{InsecureSkipVerify: true}},
		{"sslmode=verify-full", &tls.Config{RootCAs: roots, ServerName: "localhost"}},
	} {
		overTLS := func(proxy *aborttest.CancelProxy) func(*pgxpool.Config) {
			return func(config *pgxpool.Config) {
				proxy.Carries(1)(config)
				config.ConnConfig.TLSConfig = mode.client.Clone()
			}
		}
		for _, end := range []struct {
			name   string
			answer aborttest.CancelAnswer
		}{
			{"close_notify and FIN", aborttest.RelayCancelClose},
			{"close_notify, then a reset of the client's own", aborttest.RelayCancelReset},
		} {
			t.Run("TLS ("+mode.name+"): an aborted statement whose cancel the server takes and ends with "+end.name+" keeps its connection", func(t *testing.T) {
				proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, end.answer, serverTLS, AbortedStatementBound)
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
				held := testwait.Receive(t, "the server's cancel at the proxy", proxy.Held)
				if held.PID != backend {
					t.Fatalf("the proxy holds a cancel for backend %d, want %d", held.PID, backend)
				}
				proxy.Forward(t, held)
				err := request.Answer(t, "the aborted sleep")
				next := backendRunning(t, pool.pool)
				if after := pool.pool.Stat().NewConnsCount(); after != before {
					t.Errorf("the pool dialed %d connections after the abort, want none", after-before)
				}
				if next != backend {
					t.Errorf("the next statement ran on backend %d, want %d, the one the abort kept", next, backend)
				}
				if !cancelRequested(err) {
					t.Errorf("the aborted sleep answered %v, want the 57014 of a cancel request", err)
				}
				requireDropped(t, pool, "system", DroppedKept)
			})
		}

		t.Run("TLS ("+mode.name+"): a cancel the server takes after its statement's own result keeps the connection of a pool of one", func(t *testing.T) {
			keepsItsOnlyConnection(t, database, serverTLS, overTLS, "abort row i over TLS, "+mode.name)
		})

		t.Run("TLS ("+mode.name+"): an aborted connection whose cancel is held past the bound closes within it", func(t *testing.T) {
			proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, serverTLS, AbortedStatementBound)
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
			held := testwait.Receive(t, "the sleep's cancel at the proxy", proxy.Held)
			err := request.Answer(t, "the sleep whose cancel is held")
			if held.PID != backend {
				t.Fatalf("the proxy holds a cancel for backend %d, want %d", held.PID, backend)
			}
			if again := testwait.Receive(t, "pgx's own cancel of the sleep at the proxy", proxy.Held); again.PID != backend {
				t.Fatalf("the proxy holds a second cancel for backend %d, want %d", again.PID, backend)
			} else {
				requirePlacesHeld(t, pool.pool, 1, "while the sleep still runs on its backend")
				proxy.Forward(t, again)
			}
			if err == nil || !closed {
				t.Fatalf("the sleep whose cancel is held answered %v on a connection closed: %t, want an error on a closed connection", err, closed)
			}
			if took := closedAt.Sub(request.Ended()); took >= AbortedStatementBound+time.Second {
				t.Errorf("the connection closed %s after its request ended, want within the bound of %s", took, AbortedStatementBound)
			}
			requireNotParked(t, pool.pool)
			backendRunning(t, pool.pool)
			if after := pool.pool.Stat().NewConnsCount(); after != before+1 {
				t.Errorf("the pool dialed %d connections after the closed one, want 1", after-before)
			}
			requireNoSecondCancel(t, proxy)
			requireDropped(t, pool, "system", DroppedPastBound)
		})

		t.Run("TLS ("+mode.name+"): a statement another session cancels keeps its connection once the server takes its own cancel", func(t *testing.T) {
			proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, serverTLS, AbortedStatementBound)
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
			held := testwait.Receive(t, "the server's cancel at the proxy", proxy.Held)
			if held.PID != backend {
				t.Fatalf("the proxy holds a cancel for backend %d, want %d", held.PID, backend)
			}
			if _, err := watch.Exec(ctx, `select pg_cancel_backend($1)`, backend); err != nil {
				t.Fatalf("cancel backend %d from another session: %v", backend, err)
			}
			awaitIdle(t, watch, backend)
			proxy.Forward(t, held)
			if err := request.Answer(t, "the sleep another session cancelled"); !cancelRequested(err) {
				t.Fatalf("the sleep another session cancelled answered %v, want the 57014 of a cancel request", err)
			}
			if next := backendRunning(t, pool.pool); next != backend {
				t.Errorf("the next statement ran on backend %d, want %d, whose statement another session cancelled before the server took its own cancel", next, backend)
			}
			if after := pool.pool.Stat().NewConnsCount(); after != before {
				t.Errorf("the pool dialed %d connections after the abort, want none", after-before)
			}
			requireDropped(t, pool, "system", DroppedKept)
		})
	}

	for _, lost := range []struct {
		name string
		lose func(t *testing.T, backend uint32, socket net.Conn)
	}{
		{"backend is terminated", func(t *testing.T, backend uint32, _ net.Conn) {
			if _, err := watch.Exec(ctx, `select pg_terminate_backend($1)`, backend); err != nil {
				t.Fatalf("terminate backend %d: %v", backend, err)
			}
		}},
		{"socket breaks", func(t *testing.T, _ uint32, socket net.Conn) {
			if err := socket.Close(); err != nil {
				t.Fatalf("break the statement's socket: %v", err)
			}
		}},
	} {
		t.Run("an aborted statement whose "+lost.name+" counts as a lost connection", func(t *testing.T) {
			proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, nil, AbortedStatementBound)
			pool := abortPool(t, database, proxy.Carries(1))
			warmConnections(t, pool.pool, 1)
			marker := "abort row, " + lost.name
			sockets := make(chan net.Conn, 1)
			request := aborttest.Serve(t, func(ctx context.Context) error {
				conn, err := pool.pool.Acquire(ctx)
				if err != nil {
					return err
				}
				defer conn.Release()
				sockets <- conn.Conn().PgConn().Conn()
				_, err = conn.Exec(ctx, "select pg_sleep(30) /* "+marker+" */")
				return err
			})
			backend := awaitRunning(t, watch, marker, false, 1, request)[0]
			request.End()
			held := testwait.Receive(t, "the server's cancel at the proxy", proxy.Held)
			lost.lose(t, backend, testwait.Receive(t, "the statement's socket", sockets))
			proxy.Forward(t, held)
			if err := request.Answer(t, "the statement whose connection is lost"); err == nil {
				t.Error("the statement whose connection is lost answered no error")
			}
			requireDropped(t, pool, "system", DroppedConnectionLost)
		})
	}

	t.Run("an abort near the GitHub GraphQL slot's lock leaves no kept connection holding it", func(t *testing.T) {
		proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, nil, AbortedStatementBound)
		pool := abortPool(t, database, proxy.Carries(1))
		slots, err := pool.githubGraphQLPool(false)
		if err != nil {
			t.Fatalf("open the targeted GitHub GraphQL pool: %v", err)
		}
		warmConnections(t, slots, 1)
		gate := proxy.HoldLockResult()
		request := aborttest.Serve(t, func(ctx context.Context) error {
			release, err := pool.TakeGraphQLSlot(ctx, 7287, false)
			if err == nil {
				release()
			}
			return err
		})
		holder := testwait.Receive(t, "the slot's granted lock result", gate.Granted)
		if !slices.Contains(aborttest.AdvisoryLockHolders(t, watch), holder) {
			t.Fatalf("backend %d answered the lock result but holds no advisory lock", holder)
		}
		request.End()
		held := testwait.Receive(t, "the slot lock's held cancel", proxy.Held)
		if held.PID != holder {
			t.Fatalf("the held cancel names backend %d, want the lock holder %d", held.PID, holder)
		}
		proxy.Forward(t, held)
		gate.Cut()
		if err := request.Answer(t, "the slot's aborted wait"); err == nil {
			t.Fatal("the slot's aborted wait answered no error")
		}
		proxy.Forward(t, testwait.Receive(t, "pgx's own cancel of the cut connection", proxy.Held))
		for _, holding := range aborttest.KeptLockHolders(t, slots, watch) {
			t.Errorf("backend %d holds an advisory lock and the pool kept it (the lock was granted to backend %d)", holding, holder)
		}
	})

	t.Run("a slot lock granted while its cancel is held past the bound closes without an unlock warning", func(t *testing.T) {
		proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, nil, AbortedStatementBound)
		pool := abortPool(t, database, proxy.Carries(1))
		slots, err := pool.githubGraphQLPool(false)
		if err != nil {
			t.Fatalf("open the targeted GitHub GraphQL pool: %v", err)
		}
		warmConnections(t, slots, 1)
		gate := proxy.HoldLockResult()
		before := slots.Stat().NewConnsCount()
		logs := captureLogs(t)
		request := aborttest.Serve(t, func(ctx context.Context) error {
			release, err := pool.TakeGraphQLSlot(ctx, 7288, false)
			if err != nil {
				return err
			}
			release()
			return nil
		})
		backend := testwait.Receive(t, "the slot's granted lock result", gate.Granted)
		if !slices.Contains(aborttest.AdvisoryLockHolders(t, watch), backend) {
			t.Fatalf("backend %d answered the lock result but holds no advisory lock", backend)
		}
		request.End()
		held := testwait.Receive(t, "the slot lock's held cancel", proxy.Held)
		if held.PID != backend {
			t.Fatalf("the proxy holds a cancel for backend %d, want %d", held.PID, backend)
		}
		gate.Release()
		if err := request.Answer(t, "the granted slot's release"); err != nil {
			t.Fatalf("the slot's lock statement answered %v, want it to finish before its cancel", err)
		}
		if idle := slots.Stat().IdleConns(); idle != 0 {
			t.Fatalf("release left abort-marked backend %d idle in the pool (idle=%d)", backend, idle)
		}
		proxy.Forward(t, held)
		aborttest.RequireBackendGone(t, watch, backend)
		if lines := logs.Lines("dispatch: release the GitHub GraphQL slot"); lines != "" {
			t.Errorf("the granted slot's release logged a warning:\n%s", lines)
		}
		if next := backendRunning(t, slots); next == backend {
			t.Errorf("the next slot uses aborted backend %d", next)
		}
		if after := slots.Stat().NewConnsCount(); after != before+1 {
			t.Errorf("the slot pool dialed %d connections after the release, want 1", after-before)
		}
		logStart := logs.Len()
		release, err := pool.TakeGraphQLSlot(ctx, 7288, false)
		if err != nil {
			t.Fatalf("take the released local and cross-process slot again: %v", err)
		}
		release()
		if lines := logs.String()[logStart:]; strings.Contains(lines, "dispatch: release the GitHub GraphQL slot") {
			t.Errorf("the ordinary slot release logged a warning:\n%s", lines)
		}
	})

	t.Run("a slot lock granted before the server takes its cancel is released on the kept connection", func(t *testing.T) {
		proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, nil, AbortedStatementBound)
		pool := abortPool(t, database, proxy.Carries(1))
		slots, err := pool.githubGraphQLPool(false)
		if err != nil {
			t.Fatalf("open the targeted GitHub GraphQL pool: %v", err)
		}
		warmConnections(t, slots, 1)
		gate := proxy.HoldLockResult()
		before := slots.Stat().NewConnsCount()
		logs := captureLogs(t)
		request := aborttest.Serve(t, func(ctx context.Context) error {
			release, err := pool.TakeGraphQLSlot(ctx, 7289, false)
			if err == nil {
				release()
			}
			return err
		})
		backend := testwait.Receive(t, "the slot's granted lock result", gate.Granted)
		request.End()
		held := testwait.Receive(t, "the slot lock's held cancel", proxy.Held)
		if held.PID != backend {
			t.Fatalf("the proxy holds a cancel for backend %d, want %d", held.PID, backend)
		}
		gate.Release()
		proxy.Forward(t, held)
		if err := request.Answer(t, "the granted slot's release"); err != nil {
			t.Fatalf("the slot's lock statement answered %v, want it to finish before its cancel", err)
		}
		if holders := aborttest.AdvisoryLockHolders(t, watch); slices.Contains(holders, backend) {
			t.Errorf("backend %d still holds the slot's lock after its release", backend)
		}
		if lines := logs.Lines("dispatch: release the GitHub GraphQL slot"); lines != "" {
			t.Errorf("the granted slot's release logged a warning:\n%s", lines)
		}
		if next := backendRunning(t, slots); next != backend || slots.Stat().NewConnsCount() != before {
			t.Errorf("the next statement ran on backend %d and the slot pool dialed %d connections, want the kept backend %d and none", next, slots.Stat().NewConnsCount()-before, backend)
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

	t.Run("an ended request's commit whose hook ended with its own result rolls back on the kept connection", func(t *testing.T) {
		proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, nil, AbortedStatementBound)
		pool := abortPool(t, database, proxy.Carries(1))
		warmConnections(t, pool.pool, 1)
		before := pool.pool.Stat().NewConnsCount()
		hold := holdAbortRow(t, watch, 1)
		const marker = "abort, the hook of a commit"
		hooked := errors.New("the hook did not run")
		request := aborttest.Serve(t, func(ctx context.Context) error {
			tx, err := pool.Begin(WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
				_, hooked = tx.Exec(ctx, "select id from abort_rows where id = 1 for update /* "+marker+" */")
				return hooked
			}))
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `insert into abort_rows values (6, 'written before an ended commit')`); err != nil {
				return err
			}
			return tx.Commit(ctx)
		})
		backend := awaitRunning(t, watch, marker, true, 1, request)[0]
		request.End()
		held := testwait.Receive(t, "the cancel of the hook's statement at the proxy", proxy.Held)
		if err := hold.Rollback(ctx); err != nil {
			t.Fatalf("let row 1 go: %v", err)
		}
		awaitIdle(t, watch, backend)
		proxy.Forward(t, held)
		err := request.Answer(t, "the commit whose hook ended with its own result")
		if hooked != nil {
			t.Fatalf("the hook answered %v, want its statement's own result", hooked)
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("the ended request's commit answered %v, want the request's %v", err, context.Canceled)
		}
		if abortRowExists(t, watch, 6) {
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

func keepsItsOnlyConnection(t *testing.T, database *Store, serverTLS *tls.Config, route func(*aborttest.CancelProxy) func(*pgxpool.Config), marker string) {
	t.Helper()
	watch := database.Pool
	proxy := aborttest.NewCancelProxy(t, watch.Config().ConnConfig, aborttest.RelayCancelClose, serverTLS, AbortedStatementBound)
	pool := abortPool(t, database, route(proxy))
	warmConnections(t, pool.pool, 1)
	before := pool.pool.Stat().NewConnsCount()
	hold := holdAbortRow(t, watch, 1)
	request := aborttest.Serve(t, func(ctx context.Context) error {
		_, err := pool.Exec(ctx, "select id from abort_rows where id = 1 for update /* "+marker+" */")
		return err
	})
	backend := awaitRunning(t, watch, marker, true, 1, request)[0]
	request.End()
	held := testwait.Receive(t, "the statement's cancel at the proxy", proxy.Held)
	if held.PID != backend {
		t.Fatalf("the proxy holds a cancel for backend %d, want %d", held.PID, backend)
	}
	if err := hold.Rollback(context.Background()); err != nil {
		t.Fatalf("let row 1 go: %v", err)
	}
	awaitIdle(t, watch, backend)
	type next struct {
		backend uint32
		err     error
	}
	answered := make(chan next, 1)
	go func() {
		var got next
		got.err = pool.pool.QueryRow(context.Background(), `select pg_backend_pid() from pg_sleep(0.3)`).Scan(&got.backend)
		answered <- got
	}()
	proxy.Forward(t, held)
	if err := request.Answer(t, "the statement that ended before its cancel did"); err != nil {
		t.Errorf("the statement that ended with its result before its cancel did answered %v, want its result", err)
	}
	if got := testwait.Receive(t, "the next statement", answered); got.err != nil || got.backend != backend {
		t.Errorf("the next statement answered %v on backend %d, want its result on backend %d", got.err, got.backend, backend)
	}
	if after := pool.pool.Stat().NewConnsCount(); after != before {
		t.Errorf("the pool dialed %d connections after the abort, want none", after-before)
	}
	requireDropped(t, pool, "system", DroppedKept)
}

// TestAConnectionTheAbortDoesNotKeepIsClosedWithOneCancel: a statement that ends with its result
// and whose cancel the server does not take within the bound, because the cancel's dial is refused,
// its connection is reset or it is held past the bound, leaves a connection the abort does not
// keep. Its backend ends with the bound, the pool parks nothing, and nothing writes to the
// connection again, so the server sends no second cancel: not its release, not an acquire a second
// later, before which pgxpool pings a connection it parked, and not a rollback, on a context that
// never ends, of a transaction pgx opened or of one Pool.Begin opened.
//
//nolint:paralleltest // a refused cancel closes within 1 s of the abort, a held one within AbortedStatementBound and 1 s, and no second cancel comes for 1 s after: the parallel tests' load could break either.
func TestAConnectionTheAbortDoesNotKeepIsClosedWithOneCancel(t *testing.T) {
	database := openTestStore(t)
	watch := database.Pool
	if _, err := watch.Exec(context.Background(), `
		create table abort_rows (id int primary key, note text not null);
		insert into abort_rows values (1, 'held until the statement''s cancel is on its way')
	`); err != nil {
		t.Fatalf("create the row the test locks: %v", err)
	}
	type afterTheAbort struct {
		name string
		run  func(ctx context.Context, pool *Pool, statement string, ended chan<- struct{}, next <-chan struct{}) error
		idle time.Duration
	}
	poolStatement := func(ctx context.Context, pool *Pool, statement string, ended chan<- struct{}, _ <-chan struct{}) error {
		_, err := pool.Exec(ctx, statement)
		ended <- struct{}{}
		return err
	}
	rolledBackDetached := func(begin func(ctx context.Context, pool *Pool) (pgx.Tx, error)) func(context.Context, *Pool, string, chan<- struct{}, <-chan struct{}) error {
		return func(ctx context.Context, pool *Pool, statement string, ended chan<- struct{}, next <-chan struct{}) error {
			tx, err := begin(ctx, pool)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, statement)
			ended <- struct{}{}
			<-next
			_ = tx.Rollback(context.WithoutCancel(ctx))
			return err
		}
	}
	everyUse := []afterTheAbort{
		{"its release", poolStatement, 0},
		{"an acquire a second later", poolStatement, 1100 * time.Millisecond},
		{"a rollback on a context that never ends, of a transaction pgx opened", rolledBackDetached(func(ctx context.Context, pool *Pool) (pgx.Tx, error) {
			return pool.pool.Begin(ctx)
		}), 0},
		{"a rollback on a context that never ends, of a transaction Pool.Begin opened", rolledBackDetached(func(ctx context.Context, pool *Pool) (pgx.Tx, error) {
			return pool.Begin(ctx)
		}), 0},
	}
	released := everyUse[0]

	type cancelFate int
	const (
		heldPastTheBound cancelFate = iota
		refused
		reset
	)
	closesItOnce := func(t *testing.T, serverTLS *tls.Config, route func(*aborttest.CancelProxy) func(*pgxpool.Config), fate cancelFate, marker string, after afterTheAbort) {
		t.Helper()
		proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, serverTLS, AbortedStatementBound)
		dialing, dial := make(chan struct{}, 1), make(chan struct{})
		releaseDial := sync.OnceFunc(func() { close(dial) })
		pool := abortPool(t, database, func(config *pgxpool.Config) {
			route(proxy)(config)
			if fate != refused {
				return
			}
			next := config.ConnConfig.DialFunc
			config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
				if _, cancelling := ctx.Value(cancelDeliveryKey{}).(*sentCancel); cancelling {
					dialing <- struct{}{}
					<-dial
				}
				return next(ctx, network, address)
			}
			buildHandler := config.ConnConfig.BuildContextWatcherHandler
			config.ConnConfig.BuildContextWatcherHandler = func(conn *pgconn.PgConn) ctxwatch.Handler {
				return &cancelDialOnUnwatch{Handler: buildHandler(conn), release: releaseDial}
			}
		})
		t.Cleanup(releaseDial)
		warmConnections(t, pool.pool, 1)
		before, acquired := pool.pool.Stat().NewConnsCount(), pool.pool.Stat().AcquireCount()
		hold := holdAbortRow(t, watch, 1)
		ended, next := make(chan struct{}, 1), make(chan struct{})
		releaseNext := sync.OnceFunc(func() { close(next) })
		t.Cleanup(releaseNext)
		request := aborttest.Serve(t, func(ctx context.Context) error {
			return after.run(ctx, pool, "select id from abort_rows where id = 1 for update /* "+marker+" */", ended, next)
		})
		backend := awaitRunning(t, watch, marker, true, 1, request)[0]
		request.End()
		var held aborttest.HeldCancel
		if fate == refused {
			testwait.Receive(t, "the cancel's dial", dialing)
			proxy.Refuse(t)
		} else {
			held = testwait.Receive(t, "the statement's cancel at the proxy", proxy.Held)
		}
		if err := hold.Rollback(context.Background()); err != nil {
			t.Fatalf("let row 1 go: %v", err)
		}
		if fate == reset {
			awaitIdle(t, watch, backend)
			proxy.Reset(t, held)
		}
		testwait.Receive(t, "the row's statement to end", ended)
		closesWithin := AbortedStatementBound
		if fate == heldPastTheBound {
			closesWithin += time.Second
		}
		if took := time.Since(request.Ended()); took >= closesWithin {
			t.Errorf("the statement returned %s after its request ended, want inside %s", took.Round(time.Millisecond), closesWithin)
		}
		switch fate {
		case refused:
			proxy.Listen(t)
		case heldPastTheBound:
			proxy.Forward(t, held)
		}
		releaseNext()
		if err := request.Answer(t, "the statement that ended before its cancel did"); err != nil {
			t.Fatalf("the statement that ended with its result before its cancel did answered %v, want its result", err)
		}
		requireBackendGoneWithin(t, watch, backend, request.Ended(), closesWithin)
		if got := pool.pool.Stat().AcquireCount(); got != acquired+1 {
			t.Errorf("the pool handed out %d connections after the warm-up, want 1, the request's own: no acquire may close the aborted one", got-acquired)
		}
		requireNotParked(t, pool.pool)
		if after.idle > 0 {
			testwait.Span(t, after.idle, "pgxpool pings a connection idle longer than a second before it hands it out, and the row's next statement must come after that")
		}
		if next := backendRunning(t, pool.pool); next == backend {
			t.Errorf("the next statement ran on backend %d, the aborted one, want a new connection", next)
		}
		if after := pool.pool.Stat().NewConnsCount(); after != before+1 {
			t.Errorf("the pool dialed %d connections after the abort, want 1 in place of the closed one", after-before)
		}
		requireNoSecondCancel(t, proxy)
		if fate == refused {
			requireDropped(t, pool, "system", DroppedCancelRefused)
		} else {
			requireDropped(t, pool, "system", DroppedCancelUndelivered)
		}
	}

	plaintext := func(proxy *aborttest.CancelProxy) func(*pgxpool.Config) { return proxy.Carries(1) }
	t.Run("(d) a statement that ends before its cancel's dial is refused closes its connection within the bound", func(t *testing.T) {
		closesItOnce(t, nil, plaintext, refused, "abort row d, refused after the result", released)
	})
	t.Run("(i) a statement that ends with its result while its cancel is held past the bound closes its connection at it", func(t *testing.T) {
		closesItOnce(t, nil, plaintext, heldPastTheBound, "abort row i, held past the bound after the result", released)
	})
	for _, after := range everyUse {
		t.Run("(i) a statement that ends before its cancel's connection is reset closes its connection within the bound, and "+after.name+" writes nothing to it", func(t *testing.T) {
			closesItOnce(t, nil, plaintext, reset, "abort row i, reset after the result, then "+after.name, after)
		})
	}

	serverTLS, roots := abortTestCertificates(t)
	for _, mode := range []struct {
		name   string
		client *tls.Config
	}{
		{"sslmode=require", &tls.Config{InsecureSkipVerify: true}},
		{"sslmode=verify-full", &tls.Config{RootCAs: roots, ServerName: "localhost"}},
	} {
		overTLS := func(proxy *aborttest.CancelProxy) func(*pgxpool.Config) {
			return func(config *pgxpool.Config) {
				proxy.Carries(1)(config)
				config.ConnConfig.TLSConfig = mode.client.Clone()
			}
		}
		t.Run("TLS ("+mode.name+"): a statement that ends before its cancel's dial is refused closes its connection within the bound", func(t *testing.T) {
			closesItOnce(t, serverTLS, overTLS, refused, "abort over TLS, refused after the result, "+mode.name, released)
		})
		t.Run("TLS ("+mode.name+"): a statement that ends with its result while its cancel is held past the bound closes its connection at it", func(t *testing.T) {
			closesItOnce(t, serverTLS, overTLS, heldPastTheBound, "abort over TLS, held past the bound after the result, "+mode.name, released)
		})
		t.Run("TLS ("+mode.name+"): a statement that ends before its cancel's connection is reset with no close_notify closes its connection within the bound", func(t *testing.T) {
			closesItOnce(t, serverTLS, overTLS, reset, "abort over TLS, reset after the result, "+mode.name, released)
		})
	}
}

type cancelDialOnUnwatch struct {
	ctxwatch.Handler
	release func()
}

func (w *cancelDialOnUnwatch) HandleUnwatchAfterCancel() {
	w.release()
	w.Handler.HandleUnwatchAfterCancel()
}

// TestAConnectionTheAbortGivesUpKeepsItsPlaceUntilItsBackendEnds: two clients leave while the
// cancels of their statements go unanswered, and two more requests come. A pool of two never holds
// more than two sessions at the database, so the new requests wait until a backend has ended. pgx
// ends the watch of a single statement before it closes the connection, and that of a batch after,
// so each has a row.
//
//nolint:paralleltest // both statements run until the abort bound has passed, and the parallel tests' load could delay the later cancels.
func TestAConnectionTheAbortGivesUpKeepsItsPlaceUntilItsBackendEnds(t *testing.T) {
	database := openTestStore(t)
	for _, row := range []struct {
		name  string
		sleep func(ctx context.Context, pool *Pool, sleep string) error
	}{
		{"a single statement", func(ctx context.Context, pool *Pool, sleep string) error {
			_, err := pool.Exec(ctx, sleep, 30)
			return err
		}},
		{"a batch", func(ctx context.Context, pool *Pool, sleep string) error {
			var batch pgx.Batch
			batch.Queue("select 1")
			batch.Queue(sleep, 30)
			return pool.SendBatch(ctx, &batch).Close()
		}},
	} {
		t.Run(row.name, func(t *testing.T) { requirePlacesKeptByTheAbort(t, database, row.name, row.sleep) })
	}
}

func requirePlacesKeptByTheAbort(t *testing.T, database *Store, name string, sleep func(ctx context.Context, pool *Pool, sleep string) error) {
	t.Helper()
	const places = 2
	watch := database.Pool
	proxy := aborttest.NewCancelProxy(t, watch.Config().ConnConfig, aborttest.RelayCancelClose, nil, AbortedStatementBound)
	application := "abort places, " + name
	pool := abortPool(t, database, func(config *pgxpool.Config) {
		proxy.Carries(places)(config)
		config.ConnConfig.RuntimeParams["application_name"] = application
	})
	sessions := func() int {
		var n int
		if err := watch.QueryRow(context.Background(), `select count(*) from pg_stat_activity where datname = current_database() and application_name = $1`, application).Scan(&n); err != nil {
			t.Fatalf("count the pool's sessions: %v", err)
		}
		return n
	}
	warmConnections(t, pool.pool, places)
	left := make([]*aborttest.Request, places)
	for i := range left {
		left[i] = aborttest.Serve(t, func(ctx context.Context) error {
			return sleep(ctx, pool, "select pg_sleep($1::float8) /* "+application+" */")
		})
	}
	backends := awaitRunning(t, watch, application, false, places, left...)
	for _, request := range left {
		request.End()
	}
	for range left {
		testwait.Receive(t, "an unanswered cancel at the proxy", proxy.Held)
	}
	for _, request := range left {
		if err := request.Answer(t, "a sleep whose cancel goes unanswered"); err == nil {
			t.Fatal("a sleep whose cancel goes unanswered answered no error")
		}
	}
	next := make([]*aborttest.Request, places)
	for i := range next {
		next[i] = aborttest.Serve(t, func(ctx context.Context) error {
			_, err := pool.Exec(ctx, "select 1")
			return err
		})
	}
	most := testwait.Until(t, "pgx to cancel both sleeps again, or a session past the pool", func() (int, bool) {
		n := sessions()
		return n, n > places || len(proxy.Held) == places
	})
	watched := time.Now().Add(time.Second)
	most = max(most, testwait.Until(t, "a session past the pool, or a second to pass", func() (int, bool) {
		n := sessions()
		return n, n > places || time.Now().After(watched)
	}))
	if most > places {
		t.Fatalf("a pool of %d holds %d sessions at the database while its given-up statements still run, want at most %d", places, most, places)
	}
	for i, request := range next {
		if early, err := request.AnsweredEarly(); early {
			t.Fatalf("request %d after the abort answered %v while both places are still taken, want it to wait", i+1, err)
		}
	}
	for range left {
		again := testwait.Receive(t, "pgx's own cancel of a sleep at the proxy", proxy.Held)
		if !slices.Contains(backends, again.PID) {
			t.Fatalf("the proxy holds a second cancel for backend %d, want one of %v", again.PID, backends)
		}
		proxy.Forward(t, again)
	}
	for i, request := range next {
		if err := request.Answer(t, "a request after the abort"); err != nil {
			t.Errorf("request %d after the abort answered %v, want its result", i+1, err)
		}
	}
	if n := sessions(); n > places {
		t.Errorf("a pool of %d holds %d sessions once its given-up statements have ended, want at most %d", places, n, places)
	}
	requireDropped(t, pool, "system", DroppedPastBound, DroppedPastBound)
}

// TestALateErrorOfTheServersCancelLeavesPgxsCloseAlone: a batch's connection meets the bound, pgx
// closes it and reads it until its backend ends, and only then does the server's own cancel fail.
// That error must not end pgx's read, which holds the connection's place in the pool.
func TestALateErrorOfTheServersCancelLeavesPgxsCloseAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	watch := database.Pool
	var aborted atomic.Bool
	terminated := make(chan struct{})
	pool := abortPool(t, database, func(config *pgxpool.Config) {
		config.MaxConns = 1
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			if _, own := ctx.Value(cancelDeliveryKey{}).(*sentCancel); own {
				<-ctx.Done()
				<-terminated
				return nil, ctx.Err()
			}
			if aborted.Load() {
				return nil, errors.New("pgx's own cancel is refused")
			}
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			socket := conn.(*pooledSocket)
			socket.Conn = &terminateWatch{Conn: socket.Conn, terminated: terminated}
			return socket, nil
		}
	})
	warmConnections(t, pool.pool, 1)
	const marker = "abort, a late error of the server's cancel"
	request := aborttest.Serve(t, func(ctx context.Context) error {
		var batch pgx.Batch
		batch.Queue("select 1")
		batch.Queue("select pg_sleep($1::float8) /* "+marker+" */", 30)
		return pool.SendBatch(ctx, &batch).Close()
	})
	backend := awaitRunning(t, watch, marker, false, 1, request)[0]
	aborted.Store(true)
	request.End()
	if err := request.Answer(t, "the batch whose cancel fails late"); err == nil {
		t.Fatal("the batch whose cancel fails late answered no error")
	}
	requirePlacesHeld(t, pool.pool, 1, "while the batch's sleep still runs on its backend")
	if _, err := watch.Exec(context.Background(), `select pg_cancel_backend($1)`, backend); err != nil {
		t.Fatalf("end the batch's sleep on its backend: %v", err)
	}
	awaitPlacesFree(t, pool.pool)
	requireDropped(t, pool, "system", DroppedPastBound)
}

// TestAForeignCancelIsCountedOnItsPool: the count takes a statement that another session cancels,
// and neither one that ends at its statement_timeout nor one that this process cancels as its client
// leaves. A pool that closes its connections as their context ends has no count.
func TestAForeignCancelIsCountedOnItsPool(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	watch, pool := database.Pool, servingPool(t, database)
	rooms := pooledByName(t, pool, "rooms")
	sleep := func(raw *pgxpool.Pool, marker string) *aborttest.Request {
		return aborttest.Serve(t, func(ctx context.Context) error {
			_, err := raw.Exec(ctx, "select pg_sleep(30) /* "+marker+" */")
			return err
		})
	}
	cancelledElsewhere := func(raw *pgxpool.Pool, marker string) {
		request := sleep(raw, marker)
		backend := awaitRunning(t, watch, marker, false, 1, request)[0]
		if _, err := watch.Exec(context.Background(), `select pg_cancel_backend($1)`, backend); err != nil {
			t.Fatalf("cancel backend %d from another session: %v", backend, err)
		}
		if err := request.Answer(t, "the sleep another session cancelled"); !cancelRequested(err) {
			t.Fatalf("the sleep another session cancelled answered %v, want the 57014 of a cancel request", err)
		}
	}

	if err := rooms.AcquireFunc(context.Background(), func(conn *pgxpool.Conn) error {
		if _, err := conn.Exec(context.Background(), `set statement_timeout = '50ms'`); err != nil {
			return err
		}
		_, err := conn.Exec(context.Background(), `select pg_sleep(30)`)
		if !ReadSQLState(err).Is(pgerrcode.QueryCanceled) || cancelRequested(err) {
			return fmt.Errorf("the timed sleep answered %w, want statement_timeout's 57014", err)
		}
		_, err = conn.Exec(context.Background(), `reset statement_timeout`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	requireDropped(t, pool, "rooms")

	const left = "foreign cancel, the client leaves"
	request := sleep(rooms, left)
	awaitRunning(t, watch, left, false, 1, request)
	request.End()
	if err := request.Answer(t, "the sleep whose client left"); !cancelRequested(err) {
		t.Fatalf("the sleep whose client left answered %v, want the 57014 of a cancel request", err)
	}
	requireDropped(t, pool, "rooms", DroppedKept)

	cancelledElsewhere(rooms, "foreign cancel on rooms")
	if got := cancelsOn(t, pool, "rooms"); got == nil || got.Foreign != 1 || got.Dropped[DroppedKept] != 1 {
		t.Errorf("the rooms pool counts %+v after another session's cancel, want 1 foreign cancel beside the 1 kept", got)
	}
	requireDropped(t, pool, "system")

	cancelledElsewhere(pooledByName(t, pool, "room-appends"), "foreign cancel on room-appends")
	if got := cancelsOn(t, pool, "room-appends"); got != nil {
		t.Errorf("the room-appends pool counts %+v, want no count: its connections close as their context ends", got)
	}
}

// TestADroppedStatementCountsOnTheRequestPoolItRanOn: a request pool copies the system pool's
// configuration, and what became of a statement dropped on it counts under "requests", its name in
// Pool.Stats, and not under "system".
func TestADroppedStatementCountsOnTheRequestPoolItRanOn(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	system := servingPool(t, database)
	requests, err := OpenRequestPool(context.Background(), system)
	if err != nil {
		t.Fatalf("open the request pool: %v", err)
	}
	const marker = "dropped on a request pool"
	request := aborttest.Serve(t, func(ctx context.Context) error {
		_, err := requests.Exec(WithViewer(ctx, Viewer{Open: true}), "select pg_sleep(30) /* "+marker+" */")
		return err
	})
	awaitRunning(t, database.Pool, marker, false, 1, request)
	request.End()
	if err := request.Answer(t, "the sleep whose client left"); !cancelRequested(err) {
		t.Fatalf("the sleep whose client left answered %v, want the 57014 of a cancel request", err)
	}
	requireDropped(t, system, "requests", DroppedKept)
	requireDropped(t, system, "system")
}

type terminateWatch struct {
	net.Conn
	terminated chan struct{}
}

func (w *terminateWatch) Write(b []byte) (int, error) {
	n, err := w.Conn.Write(b)
	if len(b) > 0 && b[0] == 'X' {
		close(w.terminated)
	}
	return n, err
}

// TestAConnectionThatMetTheAbortBoundIsNotHandedOut: pgx drops the timeout of a read that its
// background reader began past a statement's whole answer, so the statement ends well and its
// connection goes back to the pool with its deadline in the past. The next request takes another.
func TestAConnectionThatMetTheAbortBoundIsNotHandedOut(t *testing.T) {
	t.Parallel()
	pool := abortPool(t, openTestStore(t), func(config *pgxpool.Config) { config.MaxConns = 1 })
	var met uint32
	if err := pool.pool.AcquireFunc(context.Background(), func(conn *pgxpool.Conn) error {
		met = conn.Conn().PgConn().PID()
		socket := conn.Conn().PgConn().Conn()
		if err := socket.SetDeadline(time.Now()); err != nil {
			return err
		}
		if _, err := socket.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
			return fmt.Errorf("the read past the answer ended with %v, want the deadline", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("meet the bound on an idle connection: %v", err)
	}
	if next := backendRunning(t, pool.pool); next == met {
		t.Errorf("the next statement ran on backend %d, whose connection met the bound, want a new connection", next)
	}
}

// TestAnAbortWhilePgxPreparesAgainLeavesTheConnectionUsable: pgx prepares a statement again once a
// cancel has ended it. A client that leaves meanwhile keeps the connection, and the statement then
// runs on it.
//
// Control: a pgx that closes the first preparation under another name, and each row meets 42P05
// (duplicate_prepared_statement).
//
//nolint:paralleltest // each cancel must reach the database inside AbortedStatementBound, which the parallel tests' load could pass.
func TestAnAbortWhilePgxPreparesAgainLeavesTheConnectionUsable(t *testing.T) {
	database := openTestStore(t)
	watch := database.Pool
	ctx := context.Background()
	if _, err := watch.Exec(ctx, `create table abort_rows (id int primary key)`); err != nil {
		t.Fatalf("create the table the test locks: %v", err)
	}
	const marker = "abort, prepared again"
	const statement = "select count(*) from abort_rows where id = $1 /* " + marker + " */"
	alone := func(ctx context.Context, pool *Pool) error {
		var count int
		return pool.QueryRow(ctx, statement, 1).Scan(&count)
	}
	inABatch := func(ctx context.Context, pool *Pool) error {
		var batch pgx.Batch
		batch.Queue("select $1::int /* prepared beside it */", 1)
		batch.Queue(statement, 1)
		return pool.SendBatch(ctx, &batch).Close()
	}
	type rig struct {
		proxy   *aborttest.CancelProxy
		table   pgx.Tx
		backend uint32
	}
	leaveOnceQueued := func(t *testing.T, on rig, request *aborttest.Request) aborttest.HeldCancel {
		t.Helper()
		awaitRunning(t, watch, marker, true, 1, request)
		request.End()
		return testwait.Receive(t, "the preparation's cancel at the proxy", on.proxy.Held)
	}
	cancelled := func(t *testing.T, on rig, request *aborttest.Request) {
		t.Helper()
		on.proxy.Forward(t, leaveOnceQueued(t, on, request))
	}
	for _, row := range []struct {
		name  string
		send  func(ctx context.Context, pool *Pool) error
		leave func(t *testing.T, on rig, request *aborttest.Request)
		ended func(err error) bool
		want  string
	}{
		{"as the statement is prepared", alone, cancelled, func(err error) bool {
			_, preparing := errors.AsType[*pgconn.PrepareError](err)
			return preparing && cancelRequested(err)
		}, "the 57014 of a cancel request as it was prepared"},
		{"as a batch prepares the statement beside another", inABatch, cancelled, func(err error) bool {
			_, preparing := errors.AsType[pgx.ErrPreprocessingBatch](err)
			return preparing && cancelRequested(err)
		}, "the 57014 of a cancel request as it was prepared"},
		{"as the statement is prepared, which ends before the server takes the cancel", alone, func(t *testing.T, on rig, request *aborttest.Request) {
			t.Helper()
			held := leaveOnceQueued(t, on, request)
			if err := on.table.Rollback(ctx); err != nil {
				t.Fatalf("let the table go: %v", err)
			}
			awaitIdle(t, watch, on.backend)
			on.proxy.Forward(t, held)
		}, func(err error) bool { return errors.Is(err, context.Canceled) }, "its execution refused on the ended context"},
	} {
		t.Run("a client that leaves "+row.name, func(t *testing.T) {
			proxy := aborttest.NewCancelProxy(t, watch.Config().ConnConfig, aborttest.RelayCancelClose, nil, AbortedStatementBound)
			pool := abortPool(t, database, proxy.Carries(1))
			if err := alone(ctx, pool); err != nil {
				t.Fatalf("prepare the statement: %v", err)
			}
			before := pool.pool.Stat().NewConnsCount()
			table, err := watch.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds the table: %v", err)
			}
			t.Cleanup(func() { _ = table.Rollback(context.Background()) })
			if _, err := table.Exec(ctx, `lock table abort_rows in access exclusive mode`); err != nil {
				t.Fatalf("hold the table: %v", err)
			}
			first := aborttest.Serve(t, func(ctx context.Context) error { return alone(ctx, pool) })
			backend := awaitRunning(t, watch, marker, true, 1, first)[0]
			first.End()
			proxy.Forward(t, testwait.Receive(t, "the prepared statement's cancel at the proxy", proxy.Held))
			if err := first.Answer(t, "the prepared statement"); !cancelRequested(err) {
				t.Fatalf("the prepared statement answered %v, want the 57014 of a cancel request", err)
			}
			if idle := pool.pool.Stat().IdleConns(); idle != 1 {
				t.Fatalf("the pool holds %d idle connections after the prepared statement's abort, want the one it kept", idle)
			}

			request := aborttest.Serve(t, func(ctx context.Context) error { return row.send(ctx, pool) })
			row.leave(t, rig{proxy: proxy, table: table, backend: backend}, request)
			if err := request.Answer(t, "the statement prepared again"); !row.ended(err) {
				t.Errorf("the statement prepared again answered %v, want %s", err, row.want)
			}
			if err := table.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
				t.Fatalf("let the table go: %v", err)
			}
			for range 2 {
				if err := row.send(ctx, pool); err != nil {
					t.Errorf("the statement answered %v on the connection the abort kept, want its result", err)
				}
			}
			if next := backendRunning(t, pool.pool); next != backend {
				t.Errorf("the next statement ran on backend %d, want %d, the one the abort kept", next, backend)
			}
			if after := pool.pool.Stat().NewConnsCount(); after != before {
				t.Errorf("the pool dialed %d connections after the aborts, want none", after-before)
			}
		})
	}
}

// TestABeginAfterAPreparationLeftBehindKeepsItsConnection: an error, or an eviction from a full cache,
// leaves a statement's preparation at the server, and the connection's next use would close it on that
// request's context, where a client that leaves meanwhile costs the connection at BEGIN. The release
// closes it instead.
//
//nolint:paralleltest // the cancel must reach the database inside AbortedStatementBound, which the parallel tests' load could pass.
func TestABeginAfterAPreparationLeftBehindKeepsItsConnection(t *testing.T) {
	database := openTestStore(t)
	for _, row := range []struct {
		name   string
		cached int
		leave  func(t *testing.T, pool *Pool)
	}{
		{"a statement whose client left", 512, func(t *testing.T, pool *Pool) {
			t.Helper()
			const marker = "abort before a begin"
			request := aborttest.Serve(t, func(ctx context.Context) error {
				_, err := pool.Exec(ctx, "select pg_sleep($1::float8) /* "+marker+" */", 30)
				return err
			})
			awaitRunning(t, database.Pool, marker, false, 1, request)
			request.End()
			if err := request.Answer(t, "the dropped statement"); !cancelRequested(err) {
				t.Fatalf("the dropped statement answered %v, want the 57014 of a cancel request", err)
			}
		}},
		{"a statement whose client left inside a transaction", 512, func(t *testing.T, pool *Pool) {
			t.Helper()
			const marker = "abort in a transaction before a begin"
			request := aborttest.Serve(t, func(ctx context.Context) error {
				tx, err := pool.Begin(ctx)
				if err != nil {
					return err
				}
				_, err = tx.Exec(ctx, "select pg_sleep($1::float8) /* "+marker+" */", 30)
				return errors.Join(err, tx.Rollback(ctx))
			})
			awaitRunning(t, database.Pool, marker, false, 1, request)
			request.End()
			if err := request.Answer(t, "the dropped transaction"); !cancelRequested(err) {
				t.Fatalf("the dropped transaction answered %v, want the 57014 of a cancel request", err)
			}
		}},
		{"a statement that failed", 512, func(t *testing.T, pool *Pool) {
			t.Helper()
			_, err := pool.Exec(context.Background(), "select 1 / $1::int", 0)
			if refused, ok := errors.AsType[*pgconn.PgError](err); !ok || refused.Code != pgerrcode.DivisionByZero {
				t.Fatalf("the failing statement answered %v, want division_by_zero", err)
			}
		}},
		{"a new statement in a full cache", 1, func(t *testing.T, pool *Pool) {
			t.Helper()
			if _, err := pool.Exec(context.Background(), "select $1::int /* it evicts the first */", 1); err != nil {
				t.Fatalf("send the evicting statement: %v", err)
			}
		}},
		{"a batch's new statement in a full cache", 1, func(t *testing.T, pool *Pool) {
			t.Helper()
			var batch pgx.Batch
			batch.Queue("select $1::int /* it evicts the first from a batch */", 1)
			if err := pool.SendBatch(context.Background(), &batch).Close(); err != nil {
				t.Fatalf("send the evicting batch: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool, hold := closeHoldingPool(t, database, row.cached)
			backend := backendRunning(t, pool.pool)
			before := pool.pool.Stat().NewConnsCount()
			row.leave(t, pool)

			hold.holding.Store(true)
			next := aborttest.Serve(t, func(ctx context.Context) error {
				tx, err := pool.Begin(ctx)
				hold.reached <- struct{}{}
				if err != nil {
					return err
				}
				<-ctx.Done()
				return tx.Rollback(ctx)
			})
			testwait.Receive(t, "the next request's begin, or a close of the preparation left behind before it", hold.reached)
			next.End()
			hold.letClose()
			if err := next.Answer(t, "the next request"); err != nil {
				t.Errorf("the next request, whose client left once it had begun, answered %v, want its rollback", err)
			}
			if after := backendRunning(t, pool.pool); after != backend {
				t.Errorf("the statement after it ran on backend %d, want %d, the pool's one connection", after, backend)
			}
			if after := pool.pool.Stat().NewConnsCount(); after != before {
				t.Errorf("the pool dialed %d connections after the begin, want none", after-before)
			}
		})
	}
}

// TestAReleaseWhoseCloseIsNotAnsweredGivesItsConnectionUp: the release waits for the server's answer no
// longer than AbortedStatementBound, and the pool then takes another connection.
//
//nolint:paralleltest // it captures the default logger used by argumentReleaser.
func TestAReleaseWhoseCloseIsNotAnsweredGivesItsConnectionUp(t *testing.T) {
	pool, losing := closeLosingPool(t, openTestStore(t), 512)
	backend := backendRunning(t, pool.pool)
	logs := captureLogs(t)
	losing.Store(true)
	started := time.Now()
	if _, err := pool.Exec(context.Background(), "select 1 / $1::int", 0); err == nil {
		t.Fatal("the division by zero answered no error")
	}
	if took := time.Since(started); took >= AbortedStatementBound+time.Second {
		t.Errorf("the release whose close the server never answered took %s, want it within the %s bound", took, AbortedStatementBound)
	}
	losing.Store(false)
	if next := backendRunning(t, pool.pool); next == backend {
		t.Errorf("the next statement ran on backend %d, whose connection still owes an answer", next)
	}
	if lines := logs.Lines("could not give back what its statements left"); lines == "" {
		t.Error("the release that closed its connection logged no warning")
	}
}

// TestAHealthProbeThatFailedDoesNotWaitAtItsRelease: the probe has a bound of its own, and the server's
// answer to a close would come on top of it.
func TestAHealthProbeThatFailedDoesNotWaitAtItsRelease(t *testing.T) {
	t.Parallel()
	pool, losing := closeLosingPool(t, openTestStore(t), 512)
	health, err := pool.healthPool()
	if err != nil {
		t.Fatalf("open the health probe's pool: %v", err)
	}
	losing.Store(true)
	started := time.Now()
	if _, err := health.Exec(context.Background(), "select 1 / $1::int", 0); err == nil {
		t.Fatal("the division by zero answered no error")
	}
	if took := time.Since(started); took >= AbortedStatementBound {
		t.Errorf("the failed probe took %s, so its release waited for the answer to a close", took)
	}
}

func closeLosingPool(t *testing.T, database *Store, cached int) (*Pool, *atomic.Bool) {
	t.Helper()
	losing := new(atomic.Bool)
	return oneObservedConnection(t, database, cached, func(conn net.Conn) net.Conn {
		return &statementCloseLoss{Conn: conn, losing: losing}
	}), losing
}

func oneObservedConnection(t *testing.T, database *Store, cached int, observe func(net.Conn) net.Conn) *Pool {
	t.Helper()
	return abortPool(t, database, func(config *pgxpool.Config) {
		config.MaxConns = 1
		config.ConnConfig.StatementCacheCapacity = cached
		dial := testdb.PlaintextObserverDial(&config.ConnConfig.Config)
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if socket, ok := conn.(*pooledSocket); ok {
				socket.Conn = observe(socket.Conn)
			}
			return conn, err
		}
	})
}

type statementCloseLoss struct {
	net.Conn
	losing *atomic.Bool
}

func (l *statementCloseLoss) Write(b []byte) (int, error) {
	if len(b) > 0 && b[0] == 'C' && l.losing.Load() {
		return len(b), nil
	}
	return l.Conn.Write(b)
}

// TestACommitAfterAnEvictionKeepsItsConnection: a statement of the transaction evicts another from the
// cache, and the client leaves while its preparation is closed just before the COMMIT. The transaction
// rolls back, and its connection stays, also where the cancel ends the close.
//
//nolint:paralleltest // the rollback must reach the database inside AbortedStatementBound, which the parallel tests' load could pass.
func TestACommitAfterAnEvictionKeepsItsConnection(t *testing.T) {
	database := openTestStore(t)
	const evicting = "select $1::int /* it evicts the first inside a transaction */"
	transaction := func(ctx context.Context, pool *Pool) error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, evicting, 1); err != nil {
			return errors.Join(err, tx.Rollback(ctx))
		}
		return tx.Commit(ctx)
	}
	for _, row := range []struct {
		name     string
		refusing bool
		requests bool
		commit   func(ctx context.Context, pool *Pool) error
	}{
		{"the server closes the preparation", false, false, transaction},
		{"the cancel ends the close", true, false, transaction},
		{"a request's statement in a transaction of its own", false, true, func(ctx context.Context, pool *Pool) error {
			_, err := pool.Exec(WithViewer(ctx, Viewer{}), evicting, pgx.QueryExecModeCacheStatement, 1)
			return err
		}},
		{"a snapshot's bare commit", false, false, func(ctx context.Context, pool *Pool) error {
			first := &pgx.Batch{}
			first.Queue(evicting, 1)
			snapshot, err := pool.ReadSnapshot(ctx, first)
			if err != nil {
				return err
			}
			defer snapshot.Rollback(ctx)
			return snapshot.Commit(ctx, &pgx.Batch{})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool, hold := closeHoldingPool(t, database, 1)
			if row.requests {
				var err error
				if pool, err = OpenRequestPoolForTest(context.Background(), pool); err != nil {
					t.Fatalf("open the request pool of one connection: %v", err)
				}
			}
			backend := backendRunning(t, pool.pool)
			before := pool.pool.Stat().NewConnsCount()
			hold.refusing.Store(row.refusing)
			hold.holding.Store(true)
			request := aborttest.Serve(t, func(ctx context.Context) error { return row.commit(ctx, pool) })
			testwait.Receive(t, "the close of the evicted preparation before the commit", hold.reached)
			request.End()
			hold.letClose()
			if err := request.Answer(t, "the commit whose client left"); !CommitWasNotSent(err) || !errors.Is(err, context.Canceled) {
				t.Errorf("the commit whose client left before it was sent answered %v, want the context's error, as one of a commit not sent", err)
			}
			if next := backendRunning(t, pool.pool); next != backend {
				t.Errorf("the statement after it ran on backend %d, want %d, the pool's one connection", next, backend)
			}
			if after := pool.pool.Stat().NewConnsCount(); after != before {
				t.Errorf("the pool dialed %d connections after the commit, want none", after-before)
			}
		})
	}
}

// TestACommitWhoseCloseIsNotAnsweredEndsAtItsDeadline: the clear before a COMMIT runs no longer than
// its caller may, and answers the caller's own end, by which a route tells a write stopped at its bound.
//
//nolint:paralleltest // its deadline also covers the begin and a statement, which the parallel tests' load could outlast.
func TestACommitWhoseCloseIsNotAnsweredEndsAtItsDeadline(t *testing.T) {
	pool, losing := closeLosingPool(t, openTestStore(t), 1)
	if _, err := pool.Exec(context.Background(), "select $1::int /* the first in the cache */", 1); err != nil {
		t.Fatalf("send the first statement: %v", err)
	}
	const allowed = 500 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), allowed)
	defer cancel()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction: %v", err)
	}
	if _, err := tx.Exec(ctx, "select $1::int /* it evicts the first before a deadline */", 1); err != nil {
		t.Fatalf("send the evicting statement: %v", err)
	}
	losing.Store(true)
	started := time.Now()
	if err := tx.Commit(ctx); !CommitWasNotSent(err) || !errors.Is(err, context.DeadlineExceeded) || ctx.Err() == nil {
		t.Errorf("the commit answered %v with its context at %v, want the context's deadline, as one of a commit not sent", err, ctx.Err())
	}
	if took := time.Since(started); took >= AbortedStatementBound {
		t.Errorf("the commit took %s, want it to end with its context, which allowed %s in all", took, allowed)
	}
}

func TestASecondCommitLeavesTheConnectionToItsNextCaller(t *testing.T) {
	t.Parallel()
	pool, _ := closeHoldingPool(t, openTestStore(t), 1)
	ctx := context.Background()
	first, err := pool.Begin(WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error { return nil }))
	if err != nil {
		t.Fatalf("begin the first transaction: %v", err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatalf("commit the first transaction: %v", err)
	}
	next, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the next caller's transaction: %v", err)
	}
	if _, err := next.Exec(ctx, "select $1::int /* it evicts the first for the next caller */", 1); err != nil {
		t.Fatalf("leave a preparation behind on the next caller's connection: %v", err)
	}
	if err := first.Commit(ctx); !errors.Is(err, pgx.ErrTxClosed) {
		t.Errorf("a second commit of the first transaction answered %v, want %v", err, pgx.ErrTxClosed)
	}
	if _, marked := pgxConnOf(next).PgConn().CustomData()[leftBehindKey]; !marked {
		t.Error("the second commit cleared the connection inside the next caller's transaction")
	}
	if err := next.Commit(ctx); err != nil {
		t.Errorf("the next caller's commit answered %v", err)
	}
}

type closeHold struct {
	holding  atomic.Bool
	refusing atomic.Bool
	reached  chan struct{}
	letClose func()
}

func closeHoldingPool(t *testing.T, database *Store, cached int) (*Pool, *closeHold) {
	t.Helper()
	let := make(chan struct{})
	hold := &closeHold{reached: make(chan struct{}, 2), letClose: sync.OnceFunc(func() { close(let) })}
	t.Cleanup(hold.letClose)
	pool := oneObservedConnection(t, database, cached, func(conn net.Conn) net.Conn {
		return &statementCloseHold{Conn: conn, hold: hold, let: let}
	})
	if _, err := pool.Exec(context.Background(), "select $1::int /* the first in the cache */", 1); err != nil {
		t.Fatalf("send the first statement: %v", err)
	}
	return pool, hold
}

type statementCloseHold struct {
	net.Conn
	hold    *closeHold
	let     <-chan struct{}
	refused atomic.Bool
}

func (h *statementCloseHold) Write(b []byte) (int, error) {
	if len(b) == 0 || b[0] != 'C' || !h.hold.holding.CompareAndSwap(true, false) {
		return h.Conn.Write(b)
	}
	h.refused.Store(h.hold.refusing.Load())
	h.hold.reached <- struct{}{}
	if h.refused.Load() {
		return len(b), nil
	}
	<-h.let
	return h.Conn.Write(b)
}

func (h *statementCloseHold) Read(b []byte) (int, error) {
	if !h.refused.CompareAndSwap(true, false) {
		return h.Conn.Read(b)
	}
	<-h.let
	refusal := &pgproto3.ErrorResponse{Severity: "ERROR", Code: pgerrcode.QueryCanceled, Message: "canceling statement due to user request"}
	answer, err := refusal.Encode(nil)
	if err == nil {
		answer, err = (&pgproto3.ReadyForQuery{TxStatus: 'E'}).Encode(answer)
	}
	return copy(b, answer), err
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
	"requests":                {requestStatements, "every route's statements: Pool.Query, Exec, SendBatch and Begin, as the request role"},
	"system":                  {requestStatements, "what a route reads and writes as the owner: its caller's access, and each statement under WithSystemWork"},
	"rooms":                   {requestStatements, "a whole document's load for a read or an edit (docs' PgVersioned.loadStoredWithin)"},
	"document-checks":         {requestStatements, "a document read's stamp and stored head (docs' PgVersioned.DocumentStamp and Head), the ask texts' stamps (PgVersioned.DocumentStamps) and the rows an open document lacks (docs' readBehind)"},
	"horizon":                 {requestStatements, "GET /auth/whoami's event head: events.Horizon.WriterFloor and Persisted on the request's context (api's eventFeedHead)"},
	"room-appends":            {closesOnEveryEnd, "a room's batch of browser updates, whose transaction docs' appendRoomTx leaves to the connection's close where a canceled context ends the batch that opens it"},
	"health":                  {closesOnEveryEnd, "the health probes, short reads under bounds of their own (HealthyOnBy, HealthyWithin, PingHealthWithin)"},
	"listen":                  {closesOnEveryEnd, "Listener and Dedicated, whose connections leave the pool (Hijack) and never pass its release"},
	"leases":                  {closesOnEveryEnd, "duty.Exclusive's leases and duty.Hold's holds, whose stopped passes leave the pool (LeasePool.detachStoppedPasses)"},
	"outbox":                  {noRequestStatement, "the events outbox's scan and its publisher hold (outbox.Outbox.Run)"},
	"relay":                   {noRequestStatement, "the delivery relay, on the outbox intent pass's context (api.Background.RelayIntent)"},
	"compaction":              {noRequestStatement, "document compaction: its sweep, its queue and the rooms' close, on contexts of their own"},
	"text-trees":              {noRequestStatement, "the display tree fill (texttreefill.Run)"},
	"index-builds":            {noRequestStatement, "the owed, search and meaning-vector index builds (Store.BuildOwedIndexes, BuildSearchIndexes and BuildMeaningVectorIndexes), background jobs"},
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
	config, cancels := database.Pool.Config(), &poolCancels{}
	cancels.countAs(poolTable[sharedPool].Name, config)
	if configure != nil {
		configure(config)
	}
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool on the test's database: %v", err)
	}
	pool := NewPool(opened)
	pool.cancels = cancels
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the abort row's pool to come back, so the pool closes", pool.Close)
	})
	return pool
}

func servingPool(t *testing.T, database *Store) *Pool {
	t.Helper()
	opened, err := Open(context.Background(), database.Pool.Config().ConnString(), WithIdleSessionEnded(func(EndedSession) {}))
	if err != nil {
		t.Fatalf("open the store as the server does, with a report of its idle sessions' ends: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the abort row's store to come back, so the store closes", opened.Pool.Close)
	})
	return opened.Pool
}

func openEveryPool(t *testing.T, pool *Pool) {
	t.Helper()
	opens := map[string]func() error{
		"requests":        func() error { _, err := OpenRequestPoolForTest(context.Background(), pool); return err },
		"rooms":           func() error { _, err := pool.Rooms(); return err },
		"document-checks": func() error { _, err := pool.DocumentChecks(); return err },
		"room-appends":    func() error { _, err := pool.RoomAppends(); return err },
		"health":          func() error { _, err := pool.healthPool(); return err },
		"leases": func() error {
			leases, err := pool.Leases()
			if err == nil {
				_, err = leases.pool.Pool()
			}
			return err
		},
		"outbox":     func() error { _, err := pool.Outbox(); return err },
		"relay":      pool.OpenRelay,
		"compaction": func() error { _, err := pool.Compaction(); return err },
		"horizon":    func() error { _, err := pool.Horizon(); return err },
		"text-trees": func() error { _, err := pool.TextTrees(); return err },
		"index-builds": func() error {
			_, err := pool.IndexBuilds()
			return err
		},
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
		var requests *Pool
		if requests, err = OpenRequestPoolForTest(context.Background(), pool); err == nil {
			opened = requests.pool
		}
	case "system":
		opened = pool.pool
	case "rooms":
		var rooms SeparatePool
		rooms, err = pool.Rooms()
		opened = rooms.pool
	case "document-checks":
		var checks SeparatePool
		checks, err = pool.DocumentChecks()
		opened = checks.pool
	case "horizon":
		opened, err = pool.Horizon()
	case "room-appends":
		opened, err = pool.RoomAppends()
	case "health":
		opened, err = pool.healthPool()
	case "leases":
		var leases *LeaseCallers
		if leases, err = pool.Leases(); err == nil {
			opened, err = leases.pool.Pool()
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

func requireKeptByTheAbort(t *testing.T, pool *pgxpool.Pool, backend uint32, before int64, err error) {
	t.Helper()
	next := backendRunning(t, pool)
	if after := pool.Stat().NewConnsCount(); after != before {
		t.Errorf("the pool dialed %d connections after the abort, want none", after-before)
	}
	if next != backend {
		t.Errorf("the next statement ran on backend %d, want %d, the one the abort kept", next, backend)
	}
	if !cancelRequested(err) {
		t.Errorf("the aborted batch answered %v, want the 57014 of a cancel request", err)
	}
}

func cancelsOn(t *testing.T, pool *Pool, name string) *StatementCancels {
	t.Helper()
	for _, stats := range pool.Stats() {
		if stats.Name == name {
			return stats.Cancels
		}
	}
	t.Fatalf("Pool.Stats names no pool %q", name)
	return nil
}

func requireDropped(t *testing.T, pool *Pool, name string, outcomes ...DroppedStatementOutcome) {
	t.Helper()
	var want StatementCancels
	for _, outcome := range outcomes {
		want.Dropped[outcome]++
	}
	got := cancelsOn(t, pool, name)
	if got == nil {
		t.Fatalf("the %s pool has no count of its statements' cancels", name)
	}
	if got.Foreign != 0 {
		t.Errorf("the %s pool counts %d foreign cancels, want none", name, got.Foreign)
	}
	for outcome, n := range got.Dropped {
		if n != want.Dropped[outcome] {
			t.Errorf("the %s pool counts %d dropped statements as %s, want %d", name, n, DroppedStatementOutcome(outcome), want.Dropped[outcome])
		}
	}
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
	predicate := "wait_event = 'PgSleep'"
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

func awaitIdle(t *testing.T, watch *Pool, backend uint32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("backend %d to answer its statement and go idle", backend), func() (string, bool) {
		var state string
		if err := watch.QueryRow(context.Background(), `select coalesce(state, '') from pg_stat_activity where pid = $1`, backend).Scan(&state); err != nil {
			t.Fatalf("read backend %d's state: %v", backend, err)
		}
		return state, strings.HasPrefix(state, "idle")
	})
}

func requireBackendGoneWithin(t *testing.T, watch *Pool, backend uint32, ended time.Time, bound time.Duration) {
	t.Helper()
	present := testwait.Until(t, fmt.Sprintf("backend %d to leave pg_stat_activity, or %s to pass", backend, bound), func() (bool, bool) {
		var present bool
		if err := watch.QueryRow(context.Background(), `select exists (select from pg_stat_activity where pid = $1)`, backend).Scan(&present); err != nil {
			t.Fatalf("read backend %d: %v", backend, err)
		}
		return present, !present || time.Since(ended) >= bound
	})
	if present {
		t.Fatalf("backend %d is still open %s after its request ended, with no acquire of its pool since, want it closed within %s", backend, time.Since(ended).Round(time.Millisecond), bound)
	}
}

func requireNotParked(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if idle := pool.Stat().IdleConns(); idle != 0 {
		t.Errorf("the pool parks %d idle connections after the abort, want none: a connection the abort did not keep is destroyed at its release, not pinged at a later acquire", idle)
	}
}

func requirePlacesHeld(t *testing.T, pool *pgxpool.Pool, places int32, while string) {
	t.Helper()
	watched := time.Now().Add(time.Second)
	taken := testwait.Until(t, "the pool to free a place, or a second to pass", func() (int32, bool) {
		taken := pool.Stat().TotalConns()
		return taken, taken != places || time.Now().After(watched)
	})
	if taken != places {
		t.Errorf("the pool counts %d connections %s, want %d", taken, while, places)
	}
}

func awaitPlacesFree(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	testwait.Until(t, "the pool to free the places of the connections it destroys", func() (int32, bool) {
		taken := pool.Stat().TotalConns()
		return taken, taken == 0
	})
}

func requireNoSecondCancel(t *testing.T, proxy *aborttest.CancelProxy) {
	t.Helper()
	testwait.Quiet(t, "a second cancel at the proxy", proxy.Held, time.Second,
		"pgconn sends the cancel of a connection whose write fails (asyncClose) on a goroutine of its own")
}

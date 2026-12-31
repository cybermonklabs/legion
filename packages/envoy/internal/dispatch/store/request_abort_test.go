package store

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store/commitfaulttest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// TestAnAbortedRequestClosesItsStatementsConnection: a statement that runs as its request's client
// leaves loses its connection. The pool runs no later statement there, the transaction it was in
// stores nothing, and the connection keeps its place in the pool until its backend has ended.
//
// Control: a HandleCancel that sets no deadline, and each statement runs on to its end.
func TestAnAbortedRequestClosesItsStatementsConnection(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	watch := database.Pool
	ctx := context.Background()
	if _, err := watch.Exec(ctx, `
		create table abort_rows (id int primary key, note text not null);
		insert into abort_rows values (1, 'held by a row''s transaction')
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
		t.Run("an aborted statement on the "+name+" pool", func(t *testing.T) {
			pool := servingPool(t, database)
			raw := pooledByName(t, pool, name)
			warmConnections(t, raw, 1)
			before := raw.Stat().NewConnsCount()
			marker := "abort a request on " + name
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
			requireClosedByTheAbort(t, raw, backend, before, request.Answer(t, "the aborted sleep"))
			requireDropped(t, pool, name)
		})
	}

	t.Run("an aborted statement in a transaction, which rolls back", func(t *testing.T) {
		pool := abortPool(t, database, nil)
		warmConnections(t, pool.pool, 1)
		before := pool.pool.Stat().NewConnsCount()
		const marker = "abort in a transaction"
		request := aborttest.Serve(t, func(ctx context.Context) error {
			return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `insert into abort_rows values (3, 'written before the abort')`); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, "select pg_sleep(30) /* "+marker+" */")
				return err
			})
		})
		backend := awaitRunning(t, watch, marker, false, 1, request)[0]
		request.End()
		requireClosedByTheAbort(t, pool.pool, backend, before, request.Answer(t, "the aborted transaction"))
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
		t.Run(batched.name+", aborted at its second statement", func(t *testing.T) {
			pool := abortPool(t, database, nil)
			warmConnections(t, pool.pool, 1)
			marker := "abort in " + batched.name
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
			requireClosedByTheAbort(t, pool.pool, backend, before, request.Answer(t, "the aborted batch"))
			if abortRowExists(t, watch, 20) {
				t.Error("the aborted transaction's insert is stored, want it rolled back")
			}
		})
	}

	t.Run("a write batch aborted while it waits for a lock under its lift, which rolls back", func(t *testing.T) {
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
		requireClosedByTheAbort(t, pool.pool, backend, before, err)
		if abortRowExists(t, watch, 21) {
			t.Error("the aborted write batch's insert is stored, want it rolled back")
		}
	})

	serverTLS, roots := abortTestCertificates(t)
	for _, transport := range []struct {
		name           string
		server, client *tls.Config
	}{
		{name: "plaintext"},
		{name: "TLS", server: serverTLS, client: &tls.Config{RootCAs: roots, ServerName: "localhost"}},
	} {
		t.Run("a cancel that comes late, over "+transport.name+", ends no later statement", func(t *testing.T) {
			proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, transport.server, AbortedStatementBound)
			pool := abortPool(t, database, func(config *pgxpool.Config) {
				proxy.Carries(2)(config)
				config.ConnConfig.TLSConfig = transport.client.Clone()
			})
			warmConnections(t, pool.pool, 1)
			before := pool.pool.Stat().NewConnsCount()
			marker, nextMarker := "abort, a late cancel over "+transport.name, "after the abort over "+transport.name
			var closed bool
			request := aborttest.Serve(t, func(ctx context.Context) error {
				conn, err := pool.pool.Acquire(ctx)
				if err != nil {
					return err
				}
				defer conn.Release()
				_, err = conn.Exec(ctx, "select pg_sleep(30) /* "+marker+" */")
				closed = conn.Conn().IsClosed()
				return err
			})
			backend := awaitRunning(t, watch, marker, false, 1, request)[0]
			request.End()
			if err := request.Answer(t, "the sleep whose client left"); !errors.Is(err, context.Canceled) || !closed {
				t.Fatalf("the sleep whose client left answered %v on a connection closed: %t, want %v on a closed connection", err, closed, context.Canceled)
			}
			held := testwait.Receive(t, "pgx's cancel of the closed connection at the proxy", proxy.Held)
			if held.PID != backend {
				t.Fatalf("the proxy holds a cancel for backend %d, want %d", held.PID, backend)
			}
			requirePlacesHeld(t, pool.pool, 1, "while the sleep still runs on its backend")

			hold := holdAbortRow(t, watch, 1)
			type next struct {
				backend uint32
				err     error
			}
			answered := make(chan next, 1)
			go func() {
				var got next
				got.err = pool.QueryRow(ctx, "select pg_backend_pid() from abort_rows where id = 1 for update /* "+nextMarker+" */").Scan(&got.backend)
				answered <- got
			}()
			awaitRunning(t, watch, nextMarker, true, 1)
			proxy.Forward(t, held)
			aborttest.RequireBackendGone(t, watch, backend)
			if err := hold.Rollback(ctx); err != nil {
				t.Fatalf("let row 1 go: %v", err)
			}
			if got := testwait.Receive(t, "the next statement", answered); got.err != nil || got.backend == backend {
				t.Errorf("the next statement answered %v on backend %d, want its result on another backend than %d", got.err, got.backend, backend)
			}
			if after := pool.pool.Stat().NewConnsCount(); after != before+1 {
				t.Errorf("the pool dialed %d connections after the abort, want 1 in place of the closed one", after-before)
			}
			requireDropped(t, pool, "requests")
		})
	}

	t.Run("an abort as the GitHub GraphQL slot's lock is granted, which frees the lock", func(t *testing.T) {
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
		if err := request.Answer(t, "the slot's aborted wait"); err == nil {
			t.Fatal("the slot's aborted wait answered no error")
		}
		held := testwait.Receive(t, "pgx's cancel of the closed connection at the proxy", proxy.Held)
		if held.PID != holder {
			t.Fatalf("the held cancel names backend %d, want the lock holder %d", held.PID, holder)
		}
		proxy.Forward(t, held)
		gate.Cut()
		aborttest.RequireBackendGone(t, watch, holder)
	})

	t.Run("an ended request's commit, which rolls back on the kept connection and answers the request's error", func(t *testing.T) {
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

	t.Run("a handler that answers without its aborted statement, whose line reads 499", func(t *testing.T) {
		pool := abortPool(t, database, nil)
		warmConnections(t, pool.pool, 1)
		before := pool.pool.Stat().NewConnsCount()
		const marker = "abort, the handler answers"
		var logged bytes.Buffer
		client, leave := context.WithCancel(ctx)
		defer leave()
		answered, served := make(chan error, 1), make(chan struct{})
		handler := accesslog.HandlerOn("/abort", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := pool.Exec(r.Context(), "select pg_sleep(30) /* "+marker+" */")
			answered <- err
			w.WriteHeader(http.StatusOK)
		}), nil, slog.New(slog.NewTextHandler(&logged, nil)), nil)
		go func() {
			defer close(served)
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(client, http.MethodGet, "/abort", nil))
		}()
		backend := awaitRunning(t, watch, marker, false, 1)[0]
		leave()
		requireClosedByTheAbort(t, pool.pool, backend, before, testwait.Receive(t, "the aborted sleep", answered))
		testwait.Receive(t, "the request's access line", served)
		if want := fmt.Sprintf("status=%d ", accesslog.StatusClientClosed); !strings.Contains(logged.String(), want) {
			t.Errorf("the access line of a request whose client left mid-statement is %q, want %s", logged.String(), want)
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

// PostgreSQL answers COMMIT once the transaction is stored, and an error can still follow that answer:
// a cancel that it raises as it logs the statement's duration (log_min_duration_statement), a failure
// of its own, the end of the session or of the connection. The request's client leaves at that moment.
// Commit answers nil, and the pool keeps the connection wherever it stands. After the tag ROLLBACK the
// same error stays, since nothing is stored.
//
// Control: noteCommitStored that notes nothing, and each stored row answers its error.
func TestAnErrorAfterTheTagCommitLeavesTheTransactionStored(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if _, err := database.Pool.Exec(context.Background(), `create table answered_commit_probe (name text)`); err != nil {
		t.Fatalf("create the probe table: %v", err)
	}
	after := func(severity, code string) *pgproto3.ErrorResponse {
		return &pgproto3.ErrorResponse{Severity: severity, SeverityUnlocalized: severity, Code: code, Message: "an error after the tag"}
	}
	for _, row := range []struct {
		name    string
		then    *pgproto3.ErrorResponse
		aborted bool
		keeps   bool
	}{
		{name: "a cancel", then: after("ERROR", pgerrcode.QueryCanceled), keeps: true},
		{name: "want of memory", then: after("ERROR", pgerrcode.OutOfMemory), keeps: true},
		{name: "the end of the session", then: after("FATAL", pgerrcode.AdminShutdown)},
		{name: "the end of the connection"},
		{name: "a cancel after the tag ROLLBACK", then: after("ERROR", pgerrcode.QueryCanceled), aborted: true, keeps: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fault := commitfaulttest.New()
			answered, left := make(chan struct{}), make(chan struct{})
			fault.AfterCommit = func() {
				close(answered)
				<-left
			}
			fault.Then = row.then
			pool := abortPool(t, database, func(config *pgxpool.Config) {
				config.MaxConns = 1
				config.ConnConfig.DialFunc = fault.Wrap(config.ConnConfig.DialFunc)
			})
			var backend uint32
			request := aborttest.Serve(t, func(ctx context.Context) error {
				tx, err := pool.Begin(ctx)
				if err != nil {
					return err
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				if err := tx.QueryRow(ctx, `insert into answered_commit_probe values ($1) returning pg_backend_pid()`, row.name).Scan(&backend); err != nil {
					return err
				}
				if row.aborted {
					if _, err := tx.Exec(ctx, `select 1 / 0`); err == nil {
						return errors.New("a division by zero left the transaction usable")
					}
				}
				fault.Arm(commitfaulttest.ErrorAfter, "")
				return tx.Commit(ctx)
			})
			testwait.Receive(t, "PostgreSQL to answer the COMMIT", answered)
			request.End()
			close(left)
			err := request.Answer(t, "the write whose COMMIT was answered as its client left")
			wantRows := 1
			if row.aborted {
				wantRows = 0
			}
			if row.aborted != ReadSQLState(err).Is(pgerrcode.QueryCanceled) || !row.aborted && err != nil {
				t.Errorf("Commit = %v, want the error only after the tag ROLLBACK", err)
			}
			var rows int
			var next uint32
			if err := pool.QueryRow(context.Background(),
				`select count(*), pg_backend_pid() from answered_commit_probe where name = $1`, row.name).Scan(&rows, &next); err != nil {
				t.Fatalf("read the probe's rows on the pool: %v", err)
			}
			if rows != wantRows {
				t.Errorf("the table holds %d rows of this write, want %d", rows, wantRows)
			}
			if kept := next == backend; kept != row.keeps {
				t.Errorf("the pool kept the connection: %t, want %t", kept, row.keeps)
			}
		})
	}
}

// TestAConnectionTheAbortClosesKeepsItsPlaceUntilItsBackendEnds: two clients leave while pgx's
// cancels of their statements go unanswered, and two more requests come. A pool of two never holds
// more than two sessions at the database, so the new requests wait until a backend has ended. pgx
// ends the watch of a single statement before it closes the connection, and that of a batch after,
// so each has a row.
func TestAConnectionTheAbortClosesKeepsItsPlaceUntilItsBackendEnds(t *testing.T) {
	t.Parallel()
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
		t.Run(row.name, func(t *testing.T) { requirePlacesHeldByTheClosed(t, database, row.name, row.sleep) })
	}
}

func requirePlacesHeldByTheClosed(t *testing.T, database *Store, name string, sleep func(ctx context.Context, pool *Pool, sleep string) error) {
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
	for _, request := range left {
		if err := request.Answer(t, "a sleep whose cancel goes unanswered"); err == nil {
			t.Fatal("a sleep whose cancel goes unanswered answered no error")
		}
	}
	next, handlers := make([]*aborttest.Request, places), make([]chan uint64, places)
	for i := range next {
		handlers[i] = make(chan uint64, 1)
		next[i] = aborttest.Serve(t, func(ctx context.Context) error {
			handlers[i] <- goroutinetest.ID()
			_, err := pool.Exec(ctx, "select 1")
			return err
		})
	}
	most := testwait.Until(t, "pgx to cancel both sleeps, or a session past the pool", func() (int, bool) {
		n := sessions()
		return n, n > places || len(proxy.Held) == places
	})
	for i, request := range next {
		handler := testwait.Receive(t, fmt.Sprintf("request %d after the abort to start", i+1), handlers[i])
		most = max(most, testwait.Until(t, "the requests after the abort, which alone could open a session past the pool, to wait for a place of it, or such a session", func() (int, bool) {
			if early, err := request.AnsweredEarly(); early {
				t.Fatalf("request %d after the abort answered %v while both places are still taken, want it to wait", i+1, err)
			}
			_, waits := goroutinetest.WaitsIn(handler, "select", "semaphore.(*Weighted).Acquire")
			n := sessions()
			return n, n > places || waits
		}))
	}
	if most > places {
		t.Fatalf("a pool of %d holds %d sessions at the database while its closed connections' statements still run, want at most %d", places, most, places)
	}
	for range left {
		held := testwait.Receive(t, "pgx's cancel of a sleep at the proxy", proxy.Held)
		if !slices.Contains(backends, held.PID) {
			t.Fatalf("the proxy holds a cancel for backend %d, want one of %v", held.PID, backends)
		}
		proxy.Forward(t, held)
	}
	for i, request := range next {
		if err := request.Answer(t, "a request after the abort"); err != nil {
			t.Errorf("request %d after the abort answered %v, want its result", i+1, err)
		}
	}
	if n := sessions(); n > places {
		t.Errorf("a pool of %d holds %d sessions once its closed connections' statements have ended, want at most %d", places, n, places)
	}
}

// TestAForeignCancelIsCountedOnItsPool: the count takes a statement that another session cancels,
// and neither one that ends at its statement_timeout nor one whose client leaves. The pools that
// abortInventory classes as closesOnEveryEnd have no count.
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
	if err := request.Answer(t, "the sleep whose client left"); !errors.Is(err, context.Canceled) {
		t.Fatalf("the sleep whose client left answered %v, want %v", err, context.Canceled)
	}
	requireDropped(t, pool, "rooms")

	cancelledElsewhere(rooms, "foreign cancel on rooms")
	if got := cancelsOn(t, pool, "rooms"); got == nil || got.Foreign != 1 {
		t.Errorf("the rooms pool counts %+v after another session's cancel, want 1 foreign cancel", got)
	}
	requireDropped(t, pool, "requests")

	cancelledElsewhere(pooledByName(t, pool, "room-appends"), "foreign cancel on room-appends")
	if got := cancelsOn(t, pool, "room-appends"); got != nil {
		t.Errorf("the room-appends pool counts %+v, want no count: its connections close as their context ends", got)
	}
}

// TestPoolStatsReadsEachPoolsOwnCount: Pool.Stats reads a pool's count under the name that the pool's
// configuration has, so a wrong name there takes the pool's series off /metrics, or shows another's.
func TestPoolStatsReadsEachPoolsOwnCount(t *testing.T) {
	t.Parallel()
	pool := servingPool(t, openTestStore(t))
	openEveryPool(t, pool)
	opened := map[string]*pgxpool.Pool{
		"requests":                pool.pool,
		"rooms":                   pool.rooms,
		"document-checks":         pool.documentChecks,
		"outbox":                  pool.outbox,
		"relay":                   pool.relay.Load(),
		"compaction":              pool.compaction,
		"horizon":                 pool.horizon,
		"event-wakes":             pool.eventWakes,
		"text-trees":              pool.textTrees,
		"index-builds":            pool.indexBuilds,
		"github-graphql-bulk":     pool.githubGraphQLBulk,
		"github-graphql-targeted": pool.githubGraphQLTargeted,
	}
	for _, name := range append(abortPoolsOf(requestStatements), abortPoolsOf(noRequestStatement)...) {
		raw := opened[name]
		if raw == nil {
			t.Fatalf("the test holds no open pool named %q", name)
		}
		if _, err := raw.Exec(context.Background(), `select pg_cancel_backend(pg_backend_pid()), pg_sleep(30)`); !cancelRequested(err) {
			t.Fatalf("a statement of the %s pool that cancels its own backend answered %v, want the 57014 of a cancel request", name, err)
		}
		if got := cancelsOn(t, pool, name); got == nil || got.Foreign != 1 {
			t.Errorf("after one foreign cancel on the %s pool, Pool.Stats counts %+v for it, want 1", name, got)
		}
	}
	for _, name := range abortPoolsOf(closesOnEveryEnd) {
		if got := cancelsOn(t, pool, name); got != nil {
			t.Errorf("Pool.Stats counts %+v for the %s pool, want no count: its connections close as their context ends", got, name)
		}
	}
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
	"rooms":                   {requestStatements, "a whole document's load for a read or an edit (docs' PgVersioned.loadStoredWithin)"},
	"document-checks":         {requestStatements, "a document read's stamp and stored head (docs' PgVersioned.DocumentStamp and Head), the ask texts' stamps (PgVersioned.DocumentStamps) and the rows an open document lacks (docs' readBehind)"},
	"horizon":                 {requestStatements, "GET /auth/whoami's event head: events.Horizon.WriterFloor and Persisted on the request's context (api's eventFeedHead)"},
	"room-appends":            {closesOnEveryEnd, "a room's batch of browser updates under its transaction lock, retaining the append pool's close-on-end behavior (docs' appendRoomTx)"},
	"health":                  {closesOnEveryEnd, "the health probes, short reads under bounds of their own (HealthyOnBy, HealthyWithin, PingHealthWithin)"},
	"listen":                  {closesOnEveryEnd, "Listener and Dedicated, whose connections leave the pool (Hijack) and never pass its release"},
	"leases":                  {closesOnEveryEnd, "duty.Exclusive's leases and duty.Hold's holds, whose stopped passes leave the pool (LeasePool.detachStoppedPasses)"},
	"outbox":                  {noRequestStatement, "the events outbox's scan and its publisher hold (outbox.Outbox.Run)"},
	"relay":                   {noRequestStatement, "the delivery relay, on the outbox intent pass's context (api.Background.RelayIntent)"},
	"compaction":              {noRequestStatement, "document compaction: its sweep, its queue and the rooms' close, on contexts of their own"},
	"event-wakes":             {noRequestStatement, "the read of the event log's newest id (events.LogWaker), on the process's context"},
	"text-trees":              {noRequestStatement, "the display tree fill (texttreefill.Run)"},
	"index-builds":            {noRequestStatement, "the background index builds of a worker process: the owed, the search and the meaning-vector index build, each with its lock watch"},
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
		"outbox":       func() error { _, err := pool.Outbox(); return err },
		"relay":        pool.OpenRelay,
		"compaction":   func() error { _, err := pool.Compaction(); return err },
		"horizon":      func() error { _, err := pool.Horizon(); return err },
		"event-wakes":  func() error { _, err := pool.EventWakes(); return err },
		"text-trees":   func() error { _, err := pool.TextTrees(); return err },
		"index-builds": func() error { _, err := pool.IndexBuilds(); return err },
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
	case "document-checks":
		opened, err = pool.DocumentChecks()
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

func requireClosedByTheAbort(t *testing.T, pool *pgxpool.Pool, backend uint32, before int64, err error) {
	t.Helper()
	next := backendRunning(t, pool)
	if after := pool.Stat().NewConnsCount(); after != before+1 {
		t.Errorf("the pool dialed %d connections after the abort, want 1 in place of the closed one", after-before)
	}
	if next == backend {
		t.Errorf("the next statement ran on backend %d, whose statement the client left, want a new connection", next)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("the aborted statement answered %v, want %v", err, context.Canceled)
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

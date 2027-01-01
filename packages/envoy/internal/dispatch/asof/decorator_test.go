//go:build testhooks

package asof_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/poolguard"
)

const boundEvents = "public.events where created_at <="

// The cut decorator binds every way the pool sends a statement under a cut, and refuses every way
// it hands out SQL that nothing binds; with no cut it passes each call on as its caller made it.
// One event stands at the cut and one a microsecond after it, so a statement bound to the cut
// counts one event where the present counts two, and a tracer on the pool (cutTrace) reads what
// each path sent. The rows: the store binds nothing itself; no cut; a row, a cursor and a
// statement, each in a read-only transaction of its own; a cursor's end before its hold mark's,
// however it ends; an implicit read on a tracked context, which marks what a read with no cut
// marks; a batch, empty, bound and refused whole; a one-trip batch, in a transaction of its own and
// in one opened at the cut; a transaction opened by Begin or BeginTx,
// untracked, its savepoints, and one that takes no commit step, since it wrote nothing;
// each connection handed out and each copy refused before anything is dialled; the nested-acquire
// guard before the decorator, naming its caller; and no prepared statement left by a bound one.
//
//nolint:paralleltest // its nested-acquire subtest swaps the default logger (logtest.SetDefault) to read the guard's line.
func TestTheCutDecoratorBindsEveryPath(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	seedTheCut(t, database)
	for _, statement := range []string{"create sequence asof_drawn", "create table asof_copied (n int)"} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	cut := mustCut(t, "2026-11-10T00:00:00Z")
	atCut := asof.WithCut(ctx, cut)
	trace := &cutTrace{}
	traced := storetest.Traced(t, database.Pool, trace, nil)

	t.Run("the store binds nothing: the decorator does", func(t *testing.T) {
		opened, err := pgxpool.NewWithConfig(ctx, database.Pool.Config())
		if err != nil {
			t.Fatalf("open a second pool: %v", err)
		}
		plain := store.NewPool(opened)
		defer plain.Close()
		if n := countOf(t, "a read at the cut on a pool with no decorator", plain.QueryRow(atCut, countEvents)); n != 2 {
			t.Errorf("a read at the cut on a pool with no decorator counts %d events, want the present's 2: the store binds nothing", n)
		}
		reopened, _ := storetest.ReopenedWithPool(t, database, func(*pgxpool.Config) {})
		for what, pool := range map[string]*store.Pool{"the test's store": database.Pool, "a pool reopened from it": traced, "a pool reopened with its pgx pool": reopened.Pool} {
			if n := countOf(t, "a read at the cut on "+what, pool.QueryRow(atCut, countEvents)); n != 1 {
				t.Errorf("a read at the cut on %s counts %d events, want the cut's 1", what, n)
			}
		}
	})

	t.Run("with no cut each call goes to the pool as its caller made it", func(t *testing.T) {
		trace.take()
		if n := countOf(t, "a row", traced.QueryRow(ctx, countEvents)); n != 2 {
			t.Errorf("a row with no cut counts %d events, want 2", n)
		}
		rows, err := traced.Query(ctx, countEvents)
		if err != nil {
			t.Fatalf("open a cursor: %v", err)
		}
		if !rows.Next() {
			t.Fatalf("a cursor answers no row: %v", rows.Err())
		}
		if n := countOf(t, "a cursor", rows); n != 2 {
			t.Errorf("a cursor with no cut counts %d events, want 2", n)
		}
		rows.Close()
		if _, err := traced.Exec(ctx, countEvents); err != nil {
			t.Errorf("a statement: %v", err)
		}
		batch := &pgx.Batch{}
		batch.Queue(countEvents)
		results := traced.SendBatch(ctx, batch)
		if n := countOf(t, "a batch", results.QueryRow()); n != 2 {
			t.Errorf("a batch with no cut counts %d events, want 2", n)
		}
		if err := results.Close(); err != nil {
			t.Errorf("close the batch: %v", err)
		}
		for what, begin := range map[string]func() (pgx.Tx, error){
			"Begin":   func() (pgx.Tx, error) { return traced.Begin(ctx) },
			"BeginTx": func() (pgx.Tx, error) { return traced.BeginTx(ctx, pgx.TxOptions{}) },
		} {
			tx, err := begin()
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			if n := countOf(t, what+"'s transaction", tx.QueryRow(ctx, countEvents)); n != 2 {
				t.Errorf("a transaction %s opened with no cut counts %d events, want 2", what, n)
			}
			if status := store.TxStatus(tx); status != 'T' || store.BackendPID(tx) == 0 {
				t.Errorf("a transaction %s opened with no cut has the status %q on backend %d, want an open one", what, status, store.BackendPID(tx))
			}
			_ = tx.Rollback(ctx)
		}
		if n := countOf(t, "a read under WithoutCut", traced.QueryRow(asof.WithoutCut(atCut), countEvents)); n != 2 {
			t.Errorf("a read under WithoutCut counts %d events, want the present's 2", n)
		}
		sent := trace.take().sent
		if got := slices.DeleteFunc(slices.Clone(sent), func(statement string) bool { return !strings.Contains(statement, "events") }); len(got) != 7 ||
			slices.ContainsFunc(got, func(statement string) bool { return statement != countEvents }) {
			t.Errorf("with no cut the reads sent %q, want %q seven times as it was written", got, countEvents)
		}

		connection, err := traced.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire a connection: %v", err)
		}
		connection.Release()
		called := false
		if err := traced.AcquireFunc(ctx, func(*pgxpool.Conn) error { called = true; return nil }); err != nil || !called {
			t.Errorf("acquire a connection for a function: %v, called %t", err, called)
		}
		if copied, err := traced.CopyFrom(ctx, pgx.Identifier{"asof_copied"}, []string{"n"}, pgx.CopyFromRows([][]any{{1}})); err != nil || copied != 1 {
			t.Errorf("copy a row: %d, %v; want 1", copied, err)
		}
		idle := traced.AcquireAllIdle(ctx)
		if len(idle) == 0 {
			t.Error("with no cut the pool gives no idle connection")
		}
		for _, connection := range idle {
			connection.Release()
		}
		listener, err := traced.Listener(ctx)
		if err != nil {
			t.Fatalf("dial a listener: %v", err)
		}
		_ = listener.Close(ctx)
		dedicated, err := traced.Dedicated(ctx, "asof-decorator-test")
		if err != nil {
			t.Fatalf("dial a dedicated connection: %v", err)
		}
		_ = dedicated.Close(ctx)
	})

	t.Run("a row, a cursor and a statement at the cut each read the cut in a read-only transaction of their own", func(t *testing.T) {
		trace.take()
		if n := countOf(t, "a row at the cut", traced.QueryRow(atCut, countEvents)); n != 1 {
			t.Errorf("a row at the cut counts %d events, want 1", n)
		}
		requireOwnRead(t, "a row", trace.take().sent)

		rows, err := traced.Query(atCut, countEvents)
		if err != nil {
			t.Fatalf("open a cursor at the cut: %v", err)
		}
		if !rows.Next() {
			t.Fatalf("a cursor at the cut answers no row: %v", rows.Err())
		}
		if n := countOf(t, "a cursor at the cut", rows); n != 1 {
			t.Errorf("a cursor at the cut counts %d events, want 1", n)
		}
		rows.Close()
		requireOwnRead(t, "a cursor", trace.take().sent)

		if _, err := traced.Exec(atCut, countEvents); err != nil {
			t.Errorf("a statement at the cut: %v", err)
		}
		requireOwnRead(t, "a statement", trace.take().sent)

		var drawn int64
		if err := traced.QueryRow(atCut, "select nextval('asof_drawn')").Scan(&drawn); !refusedAsAWrite(err) {
			t.Errorf("a read at the cut that writes: %v, want PostgreSQL's refusal of a write in a read-only transaction (%s)", err, pgerrcode.ReadOnlySQLTransaction)
		}
		trace.take()
	})

	t.Run("a cursor at the cut ends its read before its caller's mark clears, however it ends", func(t *testing.T) {
		for _, row := range []struct {
			name string
			end  func(pgx.Rows)
		}{
			{name: "its close", end: func(rows pgx.Rows) { rows.Close() }},
			{name: "its last row", end: func(rows pgx.Rows) {
				for rows.Next() {
				}
			}},
			{name: "a scan that fails", end: func(rows pgx.Rows) {
				rows.Next()
				var one, two int
				_ = rows.Scan(&one, &two)
			}},
		} {
			t.Run(row.name, func(t *testing.T) {
				tracked := poolguard.WithTransactionTracking(atCut)
				trace.take()
				rows, err := traced.Query(tracked, countEvents)
				if err != nil {
					t.Fatalf("open a cursor at the cut: %v", err)
				}
				defer rows.Close()
				if !poolguard.HoldsPooledConnection(tracked) {
					t.Error("an open cursor at the cut leaves its caller unmarked, want it marked as holding its connection")
				}
				row.end(rows)
				if poolguard.HoldsPooledConnection(tracked) {
					t.Errorf("the cursor's caller is still marked once %s ended it", row.name)
				}
				rows.Close()
				if held := trace.take().heldAtRollback; len(held) != 1 || !held[0] {
					t.Errorf("the cursor's read ended with rollbacks sent while its caller was marked %v, want one, sent before the mark cleared", held)
				}
			})
		}
	})

	t.Run("an implicit read on a tracked context holds the connection as a read with no cut does", func(t *testing.T) {
		var steps atomic.Int32
		tracked := store.WithBeforeCommit(poolguard.WithTransactionTracking(atCut), func(context.Context, pgx.Tx) error {
			steps.Add(1)
			return nil
		})
		var one int
		second := func() error {
			return database.Pool.QueryRow(tracked, "select 1").Scan(&one)
		}

		row := database.Pool.QueryRow(tracked, countEvents)
		if err := second(); err != nil {
			t.Errorf("a second pool call while a row at the cut is unread: %v, want none", err)
		}
		var counted int
		if err := row.Scan(&counted); err != nil || counted != 1 {
			t.Errorf("the row at the cut: %d events, %v; want 1", counted, err)
		}

		if _, err := database.Pool.Exec(tracked, countEvents); err != nil {
			t.Errorf("a statement at the cut: %v", err)
		}
		if err := second(); err != nil {
			t.Errorf("a second pool call after a statement at the cut: %v, want none", err)
		}

		batch := &pgx.Batch{}
		batch.Queue(countEvents)
		results := database.Pool.SendBatch(tracked, batch)
		if err := second(); err != nil {
			t.Errorf("a second pool call while a batch at the cut is open: %v, want none", err)
		}
		if err := results.QueryRow().Scan(&counted); err != nil || counted != 1 {
			t.Errorf("the batch at the cut: %d events, %v; want 1", counted, err)
		}
		if err := results.Close(); err != nil {
			t.Errorf("close the batch at the cut: %v", err)
		}

		rows, err := database.Pool.Query(tracked, countEvents)
		if err != nil {
			t.Fatalf("open a cursor at the cut: %v", err)
		}
		if err := second(); !errors.Is(err, poolguard.ErrNestedAcquire) {
			t.Errorf("a second pool call while a cursor at the cut is open: %v, want ErrNestedAcquire", err)
		}
		rows.Close()
		if err := second(); err != nil {
			t.Errorf("a second pool call after the cursor at the cut closed: %v, want none", err)
		}
		if got := steps.Load(); got != 0 {
			t.Errorf("the implicit reads at the cut took the BeforeCommit step %d times, want none", got)
		}

		tx, err := database.Pool.BeginTx(tracked, pgx.TxOptions{})
		if err != nil {
			t.Fatalf("begin at the cut: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := tx.QueryRow(ctx, countEvents).Scan(&counted); err != nil || counted != 1 {
			t.Errorf("the transaction at the cut: %d events, %v; want 1", counted, err)
		}
		var committed error
		if recovered := panicOf(func() { committed = tx.Commit(ctx) }); recovered != nil {
			t.Fatalf("the commit of the transaction at the cut panicked: %v", recovered)
		}
		if committed != nil {
			t.Fatalf("commit the transaction at the cut: %v", committed)
		}
		if got := steps.Load(); got != 0 {
			t.Errorf("the transaction at the cut, which only read, took the BeforeCommit step %d times, want none", got)
		}
	})

	t.Run("a batch at the cut", func(t *testing.T) {
		t.Run("binds each statement and sends them one at a time in a read-only transaction of its own, running the callbacks left at its close", func(t *testing.T) {
			trace.take()
			batch := &pgx.Batch{}
			batch.Queue(countEvents)
			var after int
			batch.Queue("select count(*) from events where type = 'asof.after_the_cut'").QueryRow(func(row pgx.Row) error {
				return row.Scan(&after)
			})
			results := traced.SendBatch(atCut, batch)
			if n := countOf(t, "the batch's first statement", results.QueryRow()); n != 1 {
				t.Errorf("the batch's first statement at the cut counts %d events, want 1", n)
			}
			after = -1
			if err := results.Close(); err != nil {
				t.Fatalf("close the batch at the cut: %v", err)
			}
			if after != 0 {
				t.Errorf("the callback the batch's close ran counts %d events after the cut, want 0", after)
			}
			sent := trace.take().sent
			if len(sent) != 4 || sent[0] != "begin read only" || !strings.Contains(sent[1], boundEvents) ||
				!strings.Contains(sent[2], boundEvents) || sent[3] != "rollback" {
				t.Errorf("the batch at the cut sent %q, want a begin read only, each statement bound to the cut (naming %q) on its own, and a rollback", sent, boundEvents)
			}
		})
		t.Run("an empty batch goes to the pool as it is and opens no transaction", func(t *testing.T) {
			trace.take()
			if err := traced.SendBatch(atCut, &pgx.Batch{}).Close(); err != nil {
				t.Errorf("close an empty batch at the cut: %v", err)
			}
			if sent := trace.take().sent; len(sent) != 0 {
				t.Errorf("an empty batch at the cut sent %q, want nothing", sent)
			}
		})
		t.Run("a statement Bind refuses refuses the whole batch before any is sent", func(t *testing.T) {
			var copied int
			if err := database.Pool.QueryRow(ctx, "select count(*) from asof_copied").Scan(&copied); err != nil {
				t.Fatalf("count the copied rows: %v", err)
			}
			trace.take()
			batch := &pgx.Batch{}
			batch.Queue(countEvents)
			batch.Queue("delete from asof_copied")
			results := traced.SendBatch(atCut, batch)
			var refused *asof.RefusedError
			if err := results.QueryRow().Scan(new(int)); !errors.As(err, &refused) {
				t.Errorf("the refused batch's first statement: %v, want an *asof.RefusedError", err)
			}
			if err := results.Close(); !errors.As(err, &refused) {
				t.Errorf("the refused batch's close: %v, want an *asof.RefusedError", err)
			}
			if sent := trace.take().sent; len(sent) != 0 {
				t.Errorf("a refused batch at the cut sent %q, want nothing", sent)
			}
			if n := countOf(t, "a read after the refused batch", database.Pool.QueryRow(ctx, "select count(*) from asof_copied")); n != copied {
				t.Errorf("a read with no cut after the refused batch counts %d copied rows, want the %d before it", n, copied)
			}
		})
	})
	for _, held := range []bool{false, true} {
		name := "a one-trip batch at the cut in a transaction of its own"
		if held {
			name = "a one-trip batch in a transaction opened at the cut"
		}
		t.Run(name, func(t *testing.T) {
			sender := func(t *testing.T) func(*pgx.Batch) pgx.BatchResults {
				t.Helper()
				if !held {
					return func(batch *pgx.Batch) pgx.BatchResults { return traced.SendBatchInOneTrip(atCut, batch) }
				}
				tx, err := traced.BeginTx(atCut, pgx.TxOptions{})
				if err != nil {
					t.Fatalf("begin at the cut: %v", err)
				}
				t.Cleanup(func() { _ = tx.Rollback(ctx) })
				return func(batch *pgx.Batch) pgx.BatchResults { return traced.SendTxBatchInOneTrip(ctx, tx, batch) }
			}
			t.Run("binds each statement and sends them together", func(t *testing.T) {
				send := sender(t)
				trace.take()
				batch := &pgx.Batch{}
				batch.Queue(countEvents)
				after := -1
				batch.Queue("select count(*) from events where type = 'asof.after_the_cut'").QueryRow(func(row pgx.Row) error {
					return row.Scan(&after)
				})
				results := send(batch)
				if n := countOf(t, "the batch's first statement", results.QueryRow()); n != 1 {
					t.Errorf("the batch's first statement at the cut counts %d events, want 1", n)
				}
				for range 2 {
					if err := results.Close(); err != nil {
						t.Fatalf("close the batch at the cut: %v", err)
					}
				}
				if after != 0 {
					t.Errorf("the callback the batch's close ran counts %d events after the cut, want 0", after)
				}
				sent := slices.DeleteFunc(trace.take().sent, func(statement string) bool { return statement == "a batch of 0" })
				if !held {
					if len(sent) < 2 || sent[0] != "begin read only" || sent[len(sent)-1] != "rollback" {
						t.Fatalf("the batch at the cut sent %q, want a begin read only first and one rollback last", sent)
					}
					sent = sent[1 : len(sent)-1]
				}
				if len(sent) != 3 || sent[0] != "a batch of 2" || !strings.Contains(sent[1], boundEvents) || !strings.Contains(sent[2], boundEvents) {
					t.Errorf("the batch at the cut sent %q, want one batch of both statements bound to the cut (naming %q)", sent, boundEvents)
				}
			})
			t.Run("sends nothing where Bind refuses its third statement", func(t *testing.T) {
				send := sender(t)
				refusedBatch := func() *pgx.Batch {
					batch := &pgx.Batch{}
					batch.Queue(countEvents)
					batch.Queue(countEvents)
					batch.Queue("delete from asof_copied")
					return batch
				}
				want := traced.SendBatch(atCut, refusedBatch()).Close()
				trace.take()
				err := send(refusedBatch()).Close()
				var refused *asof.RefusedError
				if !errors.As(err, &refused) || want == nil || err.Error() != want.Error() {
					t.Errorf("the refused one-trip batch: %v, want the refusal of an ordinary batch, %v", err, want)
				}
				if sent := trace.take().sent; len(sent) != 0 {
					t.Errorf("a refused batch at the cut sent %q, want nothing", sent)
				}
			})
			t.Run("runs no statement outside a read-only transaction", func(t *testing.T) {
				batch := &pgx.Batch{}
				batch.Queue(countEvents)
				batch.Queue("select nextval('asof_drawn')")
				if err := sender(t)(batch).Close(); !refusedAsAWrite(err) {
					t.Errorf("a batch at the cut that writes: %v, want PostgreSQL's refusal of a write in a read-only transaction (%s)", err, pgerrcode.ReadOnlySQLTransaction)
				}
			})
			trace.take()
		})
	}

	t.Run("a transaction at the cut", func(t *testing.T) {
		t.Run("untracked: it binds its statements whatever their context, refuses a write, and hands out no connection", func(t *testing.T) {
			tx, err := traced.BeginTx(atCut, pgx.TxOptions{AccessMode: pgx.ReadWrite})
			if err != nil {
				t.Fatalf("begin at the cut: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			requireBoundTx(t, "the transaction", tx)
		})
		t.Run("Begin opens it as BeginTx does", func(t *testing.T) {
			tx, err := traced.Begin(atCut)
			if err != nil {
				t.Fatalf("begin at the cut: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			requireBoundTx(t, "the transaction Begin opened", tx)
		})
		t.Run("its savepoints, and theirs, bind as it does", func(t *testing.T) {
			tx, err := traced.BeginTx(atCut, pgx.TxOptions{})
			if err != nil {
				t.Fatalf("begin at the cut: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			savepoint, err := tx.Begin(ctx)
			if err != nil {
				t.Fatalf("open a savepoint at the cut: %v", err)
			}
			ended, err := savepoint.Begin(ctx)
			if err != nil {
				t.Fatalf("open a savepoint to end at once: %v", err)
			}
			if err := store.RollbackAndRelease(ctx, ended); err != nil {
				t.Fatalf("roll back and release a savepoint at the cut: %v", err)
			}
			nested, err := savepoint.Begin(ctx)
			if err != nil {
				t.Fatalf("open a savepoint of the savepoint at the cut: %v", err)
			}
			requireBoundTx(t, "a savepoint of a savepoint", nested)
			if err := nested.Rollback(ctx); err != nil {
				t.Fatalf("roll back to the savepoint of the savepoint: %v", err)
			}
			requireBoundTx(t, "a savepoint", savepoint)
			if err := savepoint.Rollback(ctx); err != nil {
				t.Fatalf("roll back to the savepoint: %v", err)
			}
			if n := countOf(t, "the transaction after its savepoints", tx.QueryRow(ctx, countEvents)); n != 1 {
				t.Errorf("the transaction after its savepoints counts %d events, want 1", n)
			}
		})
		t.Run("its caller gets no Conn, and holds the pool until it ends", func(t *testing.T) {
			held := poolguard.WithTransactionTracking(atCut)
			tx, err := traced.BeginTx(held, pgx.TxOptions{})
			if err != nil {
				t.Fatalf("begin at the cut: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if n := countOf(t, "the transaction's read", tx.QueryRow(ctx, countEvents)); n != 1 {
				t.Errorf("the transaction's read counts %d events, want 1", n)
			}
			if recovered := panicOf(func() { _ = tx.Conn() }); !refusedAs(recovered, "Tx.Conn") {
				t.Errorf("the caller's Conn of the transaction: panic %v, want it to panic with the refusal of Tx.Conn", recovered)
			}
			if err := traced.QueryRow(held, "select 1").Scan(new(int)); !errors.Is(err, poolguard.ErrNestedAcquire) {
				t.Errorf("a pool read inside the transaction: %v, want ErrNestedAcquire", err)
			}
			var committed error
			if recovered := panicOf(func() { committed = tx.Commit(ctx) }); recovered != nil {
				t.Fatalf("the commit panicked: %v", recovered)
			}
			if committed != nil {
				t.Fatalf("commit: %v", committed)
			}
			if err := traced.QueryRow(held, "select 1").Scan(new(int)); err != nil {
				t.Errorf("a pool read once the transaction committed: %v", err)
			}
		})
	})

	t.Run("each connection handed out and each copy is refused at the cut before anything is dialled", func(t *testing.T) {
		cancelled, cancel := context.WithCancel(atCut)
		cancel()
		trace.take()
		if connection, err := traced.Acquire(cancelled); !refusedAtCut(err, "Acquire") {
			if connection != nil {
				connection.Release()
			}
			t.Errorf("a connection acquired at the cut: %v, want it refused", err)
		}
		called := false
		if err := traced.AcquireFunc(cancelled, func(*pgxpool.Conn) error { called = true; return nil }); !refusedAtCut(err, "AcquireFunc") || called {
			t.Errorf("a connection acquired for a function at the cut: %v, called %t; want it refused", err, called)
		}
		if _, err := traced.CopyFrom(cancelled, pgx.Identifier{"asof_copied"}, []string{"n"}, pgx.CopyFromRows([][]any{{1}})); !refusedAtCut(err, "CopyFrom") {
			t.Errorf("a copy at the cut: %v, want it refused", err)
		}
		if _, err := traced.BeginSet(cancelled, pgx.TxOptions{}, "set local statement_timeout = 5000"); !refusedAtCut(err, "BeginSet") {
			t.Errorf("a transaction at the cut that begins with settings: %v, want it refused", err)
		}
		if _, err := traced.BeginTx(cancelled, pgx.TxOptions{BeginQuery: "begin"}); !refusedAtCut(err, "BeginTx with BeginQuery") {
			t.Errorf("a transaction at the cut that names its begin query: %v, want it refused", err)
		}
		if _, err := traced.ImportSnapshot(cancelled, "00000003-00000001-1"); !refusedAtCut(err, "ImportSnapshot") {
			t.Errorf("a snapshot at the cut that imports another's view: %v, want it refused", err)
		}
		if _, err := traced.ImportSnapshotWithin(cancelled, time.Second, "00000003-00000001-1", "set local statement_timeout = 5000"); !refusedAtCut(err, "ImportSnapshot") {
			t.Errorf("a snapshot at the cut that imports another's view with settings: %v, want it refused", err)
		}
		if _, err := traced.ImportSnapshotAtOnce(cancelled, ctx, "00000003-00000001-1"); !refusedAtCut(err, "ImportSnapshot") {
			t.Errorf("a snapshot at the cut that imports another's view on a free connection: %v, want it refused", err)
		}
		snapshot, err := traced.ReadSnapshot(atCut, &pgx.Batch{})
		if !refusedAtCut(err, "ReadSnapshot") {
			t.Errorf("a snapshot at the cut: %v, want it refused", err)
		}
		if taken, err := traced.TakeReadSnapshot(atCut, time.Second); !refusedAtCut(err, "TakeReadSnapshot") {
			if taken != nil {
				taken.Release(ctx)
			}
			t.Errorf("a snapshot connection taken at the cut: %v, want it refused", err)
		}
		if held := traced.Stat().AcquiredConns(); held != 0 {
			t.Errorf("the refused calls hold %d connections, want none", held)
		}
		if snapshot != nil {
			snapshot.Rollback(ctx)
		}
		held, release := poolguard.HoldsConnection(cancelled)
		defer release()
		for _, asked := range []context.Context{cancelled, held} {
			if connection, err := traced.Listener(asked); !refusedAtCut(err, "Listener") {
				if connection != nil {
					_ = connection.Close(context.Background())
				}
				t.Errorf("a listening connection at the cut: %v, want it refused", err)
			}
			if connection, err := traced.Dedicated(asked, "asof-decorator-test"); !refusedAtCut(err, "Dedicated") {
				if connection != nil {
					_ = connection.Close(context.Background())
				}
				t.Errorf("a dedicated connection at the cut: %v, want it refused", err)
			}
		}
		idle := traced.AcquireAllIdle(ctx)
		if len(idle) == 0 {
			t.Fatal("with no cut the pool gives no idle connection, so its giving none at the cut proves nothing")
		}
		for _, connection := range idle {
			connection.Release()
		}
		if atCutIdle := traced.AcquireAllIdle(atCut); len(atCutIdle) != 0 {
			for _, connection := range atCutIdle {
				connection.Release()
			}
			t.Errorf("the pool gives %d idle connections at the cut, want none", len(atCutIdle))
		}
		if sent := trace.take().sent; len(sent) != 0 {
			t.Errorf("the refused calls sent %q, want nothing", sent)
		}
	})

	t.Run("the nested-acquire guard runs before the decorator and names the caller", func(t *testing.T) {
		recorder := &logtest.Recorder{}
		logtest.SetDefault(t, recorder)
		held, release := poolguard.HoldsConnection(atCut)
		defer release()
		const write = "delete from events"
		calls := []struct {
			method string
			call   func() error
		}{
			{"Query", func() error { _, err := traced.Query(held, write); return err }},
			{"QueryRow", func() error { return traced.QueryRow(held, write).Scan() }},
			{"Exec", func() error { _, err := traced.Exec(held, write); return err }},
			{"SendBatch", func() error {
				batch := &pgx.Batch{}
				batch.Queue(write)
				return traced.SendBatch(held, batch).Close()
			}},
			{"Begin", func() error { _, err := traced.Begin(held); return err }},
			{"BeginTx", func() error { _, err := traced.BeginTx(held, pgx.TxOptions{BeginQuery: "begin"}); return err }},
			{"BeginSet", func() error {
				_, err := traced.BeginSet(held, pgx.TxOptions{}, "set local statement_timeout = 5000")
				return err
			}},
			{"Acquire", func() error { _, err := traced.Acquire(held); return err }},
			{"AcquireJudged", func() error { _, err := traced.AcquireJudged(held); return err }},
			{"AcquireFunc", func() error { return traced.AcquireFunc(held, func(*pgxpool.Conn) error { return nil }) }},
			{"ReadSnapshot", func() error { _, err := traced.ReadSnapshot(held, &pgx.Batch{}); return err }},
			{"TakeReadSnapshot", func() error { _, err := traced.TakeReadSnapshot(held, time.Second); return err }},
			{"ImportSnapshot", func() error { _, err := traced.ImportSnapshot(held, "00000003-00000001-1"); return err }},
			{"ImportSnapshotWithin", func() error {
				_, err := traced.ImportSnapshotWithin(held, time.Second, "00000003-00000001-1", "")
				return err
			}},
			{"ImportSnapshotAtOnce", func() error {
				_, err := traced.ImportSnapshotAtOnce(held, ctx, "00000003-00000001-1")
				return err
			}},
			{"CopyFrom", func() error {
				_, err := traced.CopyFrom(held, pgx.Identifier{"asof_copied"}, []string{"n"}, pgx.CopyFromRows(nil))
				return err
			}},
		}
		methods := []string{"AcquireAllIdle"}
		for _, call := range calls {
			methods = append(methods, call.method)
			if err := call.call(); !errors.Is(err, poolguard.ErrNestedAcquire) {
				t.Errorf("%s at the cut while its caller holds a connection: %v, want ErrNestedAcquire, the guard's refusal before the decorator's", call.method, err)
			}
		}
		if idle := traced.AcquireAllIdle(held); len(idle) != 0 {
			t.Errorf("AcquireAllIdle while its caller holds a connection gave %d connections, want none", len(idle))
		}

		if guardRowLogged.Swap(true) {
			t.Log("an earlier run of this row in this process logged each call site, and the store logs a site once a process, so no line is read")
			return
		}
		logged := map[string][]string{}
		for _, record := range recorder.Records() {
			if record.Message != nestedAcquireLine {
				continue
			}
			var stack string
			record.Attrs(func(attr slog.Attr) bool {
				if attr.Key == "stack" {
					stack = attr.Value.String()
				}
				return true
			})
			frames := refusalFrames(stack)
			if len(frames) < 2 {
				t.Errorf("a refusal's logged stack holds no frames past the guard:\n%s", stack)
				continue
			}
			method := strings.TrimPrefix(frames[0], storePackage+".(*Pool).")
			logged[method] = append(logged[method], frames[1])
		}
		for _, method := range methods {
			callers := logged[method]
			if len(callers) != 1 || !strings.HasPrefix(callers[0], testPackage+".") {
				t.Errorf("the refusal of %s logged its caller as %q, want one line naming this test's frame (%s), past the pool's method", method, callers, testPackage)
			}
		}
		if len(logged) != len(methods) {
			t.Errorf("the refusals logged frames past the guard for %v, want each of the %d methods called, each straight from the guard", slices.Sorted(maps.Keys(logged)), len(methods))
		}
	})

	t.Run("a statement bound to the cut leaves no prepared statement on its connection", func(t *testing.T) {
		single := storetest.SingleConnection(t, database)
		const present = "select count(*) from events where type <> $1"
		if n := countOf(t, "a row at the cut", single.Pool.QueryRow(atCut, present, "asof.single")); n != 1 {
			t.Errorf("a row at the cut counts %d events, want 1", n)
		}
		if _, err := single.Pool.Exec(atCut, "select count(*) from events where type = $1", "asof.single"); err != nil {
			t.Fatalf("a statement at the cut: %v", err)
		}
		batch := &pgx.Batch{}
		batch.Queue(present, "asof.batch")
		batch.Queue("select count(*) from events where type = $1", "asof.batch")
		if err := single.Pool.SendBatch(atCut, batch).Close(); err != nil {
			t.Fatalf("a batch at the cut: %v", err)
		}
		if n := countOf(t, "a row with no cut", single.Pool.QueryRow(ctx, present, "asof.single")); n != 2 {
			t.Errorf("a row with no cut counts %d events, want 2", n)
		}
		var bound, prepared int
		if err := single.Pool.QueryRow(ctx, `
			select count(*) filter (where strpos(statement, $1) > 0), count(*) filter (where statement = $2)
			from pg_prepared_statements`, boundEvents, present).Scan(&bound, &prepared); err != nil {
			t.Fatalf("read the connection's prepared statements: %v", err)
		}
		if bound != 0 || prepared != 1 {
			t.Errorf("the connection holds %d prepared statements bound to the cut and %d of the present read, want none and one", bound, prepared)
		}
	})
}

var guardRowLogged atomic.Bool

const nestedAcquireLine = "dispatch: second pooled connection requested while one is held"

const (
	storePackage = "github.com/sjawhar/envoy/internal/dispatch/store"
	testPackage  = "github.com/sjawhar/envoy/internal/dispatch/asof_test"
)

func refusalFrames(stack string) []string {
	var functions []string
	for _, line := range strings.Split(stack, "\n") {
		if line == "" || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "goroutine ") {
			continue
		}
		if open := strings.LastIndex(line, "("); open > 0 {
			line = line[:open]
		}
		functions = append(functions, line)
	}
	logged := slices.Index(functions, storePackage+".logRefusal")
	if logged < 0 || logged+2 >= len(functions) || functions[logged+1] != storePackage+".(*Pool).guard" {
		return nil
	}
	return functions[logged+2:]
}

func countOf(t *testing.T, what string, row pgx.Row) int {
	t.Helper()
	var n int
	if err := row.Scan(&n); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return n
}

func requireOwnRead(t *testing.T, what string, sent []string) {
	t.Helper()
	if len(sent) != 3 || sent[0] != "begin read only" || !strings.Contains(sent[1], boundEvents) || sent[2] != "rollback" {
		t.Errorf("%s at the cut sent %q, want a begin read only, the statement bound to the cut (naming %q) and a rollback", what, sent, boundEvents)
	}
}

func requireBoundTx(t *testing.T, what string, tx pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	if n := countOf(t, what+"'s read", tx.QueryRow(ctx, countEvents)); n != 1 {
		t.Errorf("%s's read under a context with no cut counts %d events, want the cut's 1", what, n)
	}
	rows, err := tx.Query(ctx, countEvents)
	if err != nil {
		t.Fatalf("open %s's cursor: %v", what, err)
	}
	if n, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[int]); err != nil || n != 1 {
		t.Errorf("%s's cursor counts %d events, %v; want the cut's 1", what, n, err)
	}
	if tag, err := tx.Exec(ctx, "select from events"); err != nil || tag.RowsAffected() != 1 {
		t.Errorf("%s's statement reads %d events, %v; want the cut's 1", what, tag.RowsAffected(), err)
	}
	batch := &pgx.Batch{}
	batch.Queue(countEvents)
	results := tx.SendBatch(ctx, batch)
	if n := countOf(t, what+"'s batch", results.QueryRow()); n != 1 {
		t.Errorf("%s's batch counts %d events, want the cut's 1", what, n)
	}
	if err := results.Close(); err != nil {
		t.Errorf("close %s's batch: %v", what, err)
	}
	var refused *asof.RefusedError
	if _, err := tx.Exec(ctx, "delete from events"); !errors.As(err, &refused) {
		t.Errorf("a delete in %s: %v, want an *asof.RefusedError", what, err)
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"asof_copied"}, []string{"n"}, pgx.CopyFromRows(nil)); !refusedAtCut(err, "Tx.CopyFrom") {
		t.Errorf("a copy in %s: %v, want it refused at the cut", what, err)
	}
	if _, err := tx.Prepare(ctx, "asof_prepared", countEvents); !refusedAtCut(err, "Tx.Prepare") {
		t.Errorf("a prepare in %s: %v, want it refused at the cut", what, err)
	}
	if recovered := panicOf(func() { _ = tx.Conn() }); !refusedAs(recovered, "Tx.Conn") {
		t.Errorf("the Conn of %s: panic %v, want it to panic with the refusal of Tx.Conn", what, recovered)
	}
	if recovered := panicOf(func() { _ = tx.LargeObjects() }); !refusedAs(recovered, "Tx.LargeObjects") {
		t.Errorf("the LargeObjects of %s: panic %v, want it to panic with the refusal of Tx.LargeObjects", what, recovered)
	}
	if _, err := tx.Exec(ctx, "select nextval('asof_drawn')"); !refusedAsAWrite(err) {
		t.Errorf("a read in %s that writes: %v, want PostgreSQL's refusal of a write in a read-only transaction (%s)", what, err, pgerrcode.ReadOnlySQLTransaction)
	}
}

func panicOf(f func()) (recovered any) {
	defer func() { recovered = recover() }()
	f()
	return nil
}

func refusedAs(recovered any, method string) bool {
	refused, ok := recovered.(*asof.RefusedAtCutError)
	return ok && refused.Method == method
}

func refusedAsAWrite(err error) bool {
	return store.ReadSQLState(err).Is(pgerrcode.ReadOnlySQLTransaction)
}

type cutTrace struct {
	mu   sync.Mutex
	seen cutTraced
}

type cutTraced struct {
	sent           []string
	heldAtRollback []bool
}

func (c *cutTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen.sent = append(c.seen.sent, data.SQL)
	if data.SQL == "rollback" {
		c.seen.heldAtRollback = append(c.seen.heldAtRollback, poolguard.HoldsPooledConnection(ctx))
	}
	return ctx
}

func (c *cutTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *cutTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen.sent = append(c.seen.sent, fmt.Sprintf("a batch of %d", data.Batch.Len()))
	return ctx
}

func (c *cutTrace) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen.sent = append(c.seen.sent, data.SQL)
}

func (c *cutTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (c *cutTrace) take() cutTraced {
	c.mu.Lock()
	defer c.mu.Unlock()
	taken := c.seen
	c.seen = cutTraced{}
	return taken
}

func TestColdHistoricalBatchKeepsItsReadAfterAQueryIsCanceled(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, raw := storetest.ReopenedWithPool(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	})
	pool := database.Pool
	earlier := asof.CutAt(time.Now())
	later := asof.CutAt(earlier.Time().Add(time.Microsecond))
	const limit = 32

	inventory := func() (uint32, int, int) {
		t.Helper()
		var pid uint32
		var old, next int
		err := pool.QueryRow(ctx, `select pg_backend_pid(),
			count(*) filter (where strpos(statement, $1) > 0),
			count(*) filter (where strpos(statement, $2) > 0)
			from pg_prepared_statements where left(name, 22) = 'dispatch_literal_read_'`,
			earlier.Literal(), later.Literal()).Scan(&pid, &old, &next)
		if err != nil || pid == 0 {
			t.Fatalf("read historical plan inventory on backend %d: %v", pid, err)
		}
		return pid, old, next
	}
	backend, old, next := inventory()
	if old != 0 || next != 0 {
		t.Fatalf("fresh backend %d holds historical plans: earlier=%d later=%d", backend, old, next)
	}
	checkInventory := func(wantOld, wantNext int) {
		t.Helper()
		pid, old, next := inventory()
		if pid != backend || old != wantOld || next != wantNext || raw.Stat().NewConnsCount() != 1 {
			t.Fatalf("historical plans on backend %d (want %d): earlier=%d later=%d, want %d and %d",
				pid, backend, old, next, wantOld, wantNext)
		}
	}
	read := func(cut asof.Cut, count, arg int) error {
		batch := &pgx.Batch{}
		if arg == 0 {
			batch.Queue(store.StatementTimeoutSetting(400 * time.Millisecond))
		}
		for index := range count {
			sql := fmt.Sprintf(`select pg_backend_pid(), %s, %d + $1::int
				from pg_sleep(case when $1::int = 0 then 10 else 0 end)`, store.CutArgument, index)
			batch.Queue(sql, arg).QueryRow(func(row pgx.Row) error {
				var pid uint32
				var instant time.Time
				var value int
				if err := row.Scan(&pid, &instant, &value); err != nil {
					return err
				}
				if pid != backend || !instant.Equal(cut.Time()) || value != index+arg {
					return fmt.Errorf("read at %s returned backend %d, cutoff %s, value %d", cut, pid, instant, value)
				}
				return nil
			})
		}
		return pool.SendBatch(asof.WithLiteralReadPlans(asof.WithCut(ctx, cut)), batch).Close()
	}
	traceRead := func(cut asof.Cut, arg int) (string, error) {
		t.Helper()
		acquire := func() *pgxpool.Conn {
			t.Helper()
			conn, err := raw.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if pid := conn.Conn().PgConn().PID(); pid != backend {
				conn.Release()
				t.Fatalf("query trace saw backend %d, want %d", pid, backend)
			}
			return conn
		}
		var wire bytes.Buffer
		conn := acquire()
		conn.Conn().PgConn().Frontend().Trace(&wire, pgproto3.TracerOptions{SuppressTimestamps: true})
		conn.Release()
		err := read(cut, 1, arg)
		conn = acquire()
		conn.Conn().PgConn().Frontend().Untrace()
		conn.Release()
		return wire.String(), err
	}
	if err := read(earlier, limit, 1); err != nil {
		t.Fatal(err)
	}
	checkInventory(0, 0)
	if err := read(earlier, limit, 2); err != nil {
		t.Fatal(err)
	}
	checkInventory(limit, 0)
	wire, err := traceRead(earlier, 0)
	if !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) || !strings.Contains(wire, `"dispatch_literal_read_0"`) {
		t.Fatalf("expected a PostgreSQL cancellation on a retained statement, got %v", err)
	}
	checkInventory(limit, 0)

	wire, err = traceRead(later, 3)
	if err != nil {
		t.Fatalf("the first read of the later cut failed after cancellation: %v", err)
	}
	closes := strings.Count(wire, "F\tClose\t")
	completed := strings.Count(wire, "B\tCloseComplete\t")
	syncs := strings.Count(wire, "F\tSync\t")
	t.Logf("cold historical read after cancellation: backend=%d prepared_before=%d close=%d close_complete=%d sync=%d", backend, limit, closes, completed, syncs)
	if closes != 0 || completed != 0 {
		t.Fatalf("first read of a new cutoff ran %d Close and received %d CloseComplete messages before it could read", closes, completed)
	}
	checkInventory(limit, 0)

	wire, err = traceRead(later, 4)
	if err != nil {
		t.Fatalf("the second read of the later cut failed: %v", err)
	}
	closes = strings.Count(wire, "F\tClose\t")
	completed = strings.Count(wire, "B\tCloseComplete\t")
	if closes != limit || completed != limit {
		t.Fatalf("admission of the repeated cutoff ran %d Close and received %d CloseComplete messages, want %d of each", closes, completed, limit)
	}
	checkInventory(0, 1)
	t.Logf("historical read after readmission: backend=%d close=%d close_complete=%d retained=1", backend, closes, completed)
}

func TestColdHistoricalReadStaysColdAcrossInterleavedBatches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	})
	pool := database.Pool
	earlier := asof.CutAt(time.Now())
	later := asof.CutAt(earlier.Time().Add(time.Microsecond))
	other := asof.CutAt(later.Time().Add(time.Microsecond))
	requestAt := func(cut asof.Cut) context.Context {
		return asof.WithLiteralReadPlans(asof.WithCut(ctx, cut))
	}

	var backend uint32
	if err := pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&backend); err != nil || backend == 0 {
		t.Fatalf("read PostgreSQL backend: id=%d, err=%v", backend, err)
	}
	read := func(request context.Context, cut asof.Cut) {
		t.Helper()
		batch := &pgx.Batch{}
		batch.Queue(`select pg_backend_pid(), ` + store.CutArgument).QueryRow(func(row pgx.Row) error {
			var pid uint32
			var instant time.Time
			if err := row.Scan(&pid, &instant); err != nil {
				return err
			}
			if pid != backend || !instant.Equal(cut.Time()) {
				return fmt.Errorf("historical batch read backend %d at %s, want backend %d at %s", pid, instant, backend, cut)
			}
			return nil
		})
		if err := pool.SendBatch(request, batch).Close(); err != nil {
			t.Fatal(err)
		}
	}
	inventory := func(phase string, wantEarlier, wantLater, wantOther int) {
		t.Helper()
		var pid uint32
		var early, late, between int
		if err := pool.QueryRow(ctx, `select pg_backend_pid(),
			count(*) filter (where strpos(statement, $1) > 0),
			count(*) filter (where strpos(statement, $2) > 0),
			count(*) filter (where strpos(statement, $3) > 0)
			from pg_prepared_statements where left(name, 22) = 'dispatch_literal_read_'`,
			earlier.Literal(), later.Literal(), other.Literal()).Scan(&pid, &early, &late, &between); err != nil {
			t.Fatal(err)
		}
		if pid != backend || early != wantEarlier || late != wantLater || between != wantOther {
			t.Fatalf("%s: backend=%d plans earlier=%d later=%d other=%d, want backend=%d plans earlier=%d later=%d other=%d",
				phase, pid, early, late, between, backend, wantEarlier, wantLater, wantOther)
		}
	}

	read(requestAt(earlier), earlier)
	read(requestAt(earlier), earlier)
	inventory("warm earlier cutoff", 1, 0, 0)

	firstLater := requestAt(later)
	read(firstLater, later)
	read(requestAt(other), other)
	read(requestAt(later), later)
	inventory("before the first later request's details batch", 1, 0, 0)
	read(firstLater, later)
	inventory("the first later request's details batch replaced the warm plans", 1, 0, 0)

	read(requestAt(later), later)
	inventory("the next eligible request can admit the later cutoff", 0, 1, 0)

	olderWarm := requestAt(later)
	read(olderWarm, later)
	read(requestAt(earlier), earlier)
	read(requestAt(earlier), earlier)
	inventory("the earlier cutoff replaced the later cutoff", 1, 0, 0)
	read(requestAt(later), later)
	inventory("the first new read of the later cutoff is still cold", 1, 0, 0)
	read(olderWarm, later)
	inventory("a previously warm request replaced the active cutoff on its second batch", 1, 0, 0)

	read(requestAt(later), later)
	inventory("a new repeated request can replace the active cutoff", 0, 1, 0)
}

func TestRetainedHistoricalReadTracesFailedPreparation(t *testing.T) {
	t.Parallel()
	const marker = "missing_retained_trace_test_column"
	trace := &failedLiteralPrepareTrace{marker: marker}
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.Tracer = trace
	})
	cut := asof.CutAt(time.Now())
	read := func(sql string) error {
		batch := &pgx.Batch{}
		batch.Queue(sql, 9).QueryRow(func(row pgx.Row) error {
			var instant time.Time
			var value int
			return row.Scan(&instant, &value)
		})
		ctx := asof.WithLiteralReadPlans(asof.WithCut(t.Context(), cut))
		return database.Pool.SendBatch(ctx, batch).Close()
	}
	if err := read(`select ` + store.CutArgument + `, $1::int`); err != nil {
		t.Fatal(err)
	}
	if err := read(`select ` + store.CutArgument + `, ` + marker + ` + $1::int`); !store.ReadSQLState(err).Is(pgerrcode.UndefinedColumn) {
		t.Fatalf("expected PostgreSQL undefined-column error while preparing the literal read, got %v", err)
	}
	if trace.prepares != 1 || !trace.prepareFailed {
		t.Fatalf("expected exactly one failing Prepare, got %d prepare starts and prepareFailed=%t", trace.prepares, trace.prepareFailed)
	}
	if trace.starts != 1 || trace.ends != 1 || !trace.prepareInQuery || !trace.queryFailed {
		t.Fatalf("failed preparation escaped its query trace: query starts=%d ends=%d prepare in query=%t query failed=%t",
			trace.starts, trace.ends, trace.prepareInQuery, trace.queryFailed)
	}
	if !strings.Contains(trace.sql, cut.Literal()) || strings.Contains(trace.sql, store.CutArgument) ||
		!slices.Equal(trace.args, []any{pgx.QueryExecModeCacheDescribe, 9}) {
		t.Fatalf("query trace cannot replay bound SQL %q with arguments %v", trace.sql, trace.args)
	}
}

type failedLiteralPrepareTrace struct {
	marker                        string
	prepares, starts, ends        int
	prepareFailed, prepareInQuery bool
	queryFailed                   bool
	sql                           string
	args                          []any
}

type retainedQueryTraceKey struct{}
type retainedPrepareTraceKey struct{}

func (p *failedLiteralPrepareTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, p.marker) {
		return ctx
	}
	p.starts++
	p.sql, p.args = data.SQL, slices.Clone(data.Args)
	return context.WithValue(ctx, retainedQueryTraceKey{}, true)
}

func (p *failedLiteralPrepareTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(retainedQueryTraceKey{}) == true {
		p.ends++
		p.queryFailed = store.ReadSQLState(data.Err).Is(pgerrcode.UndefinedColumn)
	}
}

func (p *failedLiteralPrepareTrace) TracePrepareStart(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	if !strings.Contains(data.SQL, p.marker) {
		return ctx
	}
	p.prepares++
	p.prepareInQuery = ctx.Value(retainedQueryTraceKey{}) == true
	return context.WithValue(ctx, retainedPrepareTraceKey{}, true)
}

func (p *failedLiteralPrepareTrace) TracePrepareEnd(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareEndData) {
	if ctx.Value(retainedPrepareTraceKey{}) == true {
		p.prepareFailed = store.ReadSQLState(data.Err).Is(pgerrcode.UndefinedColumn)
	}
}

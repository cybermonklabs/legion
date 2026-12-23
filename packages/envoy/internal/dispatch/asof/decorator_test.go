package asof_test

import (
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

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/poolguard"
)

// countEvents is the read most rows send: one event stands at their cut and two at the present
// (seedTheCut).
const countEvents = "select count(*) from events"

// boundEvents is a part of the text of each statement that names events once Bind has bound it to
// a cut: the events shadow's own read of the table.
const boundEvents = "public.events where created_at <="

// The cut decorator binds every way the pool sends a statement under a cut, and refuses every way
// it hands out SQL that nothing binds; with no cut it passes each call on as its caller made it.
// One event stands at the cut and one a microsecond after it, so a statement bound to the cut
// counts one event where the present counts two, and a tracer on the pool (cutTrace) reads what
// each path sent. The rows: the store binds nothing itself; no cut; a row, a cursor and a
// statement, each in a read-only transaction of its own; a cursor's end before its hold mark's,
// however it ends; an implicit read on a tracked context, which marks what a read with no cut
// marks; a batch, empty, bound and refused whole; a transaction opened by Begin or BeginTx,
// untracked, its savepoints, and one whose BeforeCommit step is given the transaction pgx opened;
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

	t.Run("the store binds nothing: the decorator does, on every pool reopened from a decorated one", func(t *testing.T) {
		plain := storetest.OpenWith(t)
		seedTheCut(t, plain)
		if decorators := len(plain.Pool.Decorators()); decorators != 0 {
			t.Fatalf("a store opened with no option carries %d decorators, want none", decorators)
		}
		if n := countOf(t, "a read at the cut on a pool with no decorator", plain.Pool.QueryRow(atCut, countEvents)); n != 2 {
			t.Errorf("a read at the cut on a pool with no decorator counts %d events, want the present's 2: the store binds nothing", n)
		}
		for what, pool := range map[string]*store.Pool{"the test's store": database.Pool, "a pool reopened from it": traced} {
			if decorators := len(pool.Decorators()); decorators != 1 {
				t.Errorf("%s carries %d decorators, want the cut decorator once", what, decorators)
			}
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
			var conn *pgx.Conn
			if recovered := panicOf(func() { conn = tx.Conn() }); recovered != nil || conn == nil {
				t.Errorf("the Conn of a transaction %s opened with no cut: %v, panic %v; want its connection", what, conn, recovered)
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
		listener, err := storetest.Listener(t, traced)(ctx)
		if err != nil {
			t.Fatalf("dial a listener: %v", err)
		}
		_ = listener.Close(ctx)
		dedicated, err := storetest.Dedicated(t, traced)(ctx, "asof-decorator-test")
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

	// The rollback that ends a cursor's own read runs while the cursor's caller is still marked as
	// holding its connection, and the mark clears after it: the connection is back in the pool
	// before another call on the context may take one.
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

	// A statement of QueryRow, Exec or SendBatch at the cut runs in a read-only transaction of its
	// own that marks no hold and takes no BeforeCommit step, as such a statement with no cut marks
	// none, so a second call on the same context is no nested acquire. A cursor holds its
	// connection until it closes, as a cursor with no cut does. A transaction on the context takes
	// the step, so the step is live there and an implicit read is what skips it. The row ran at the
	// base, where the pool bound each statement itself, and passed there.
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
		if got := steps.Load(); got != 1 {
			t.Errorf("the transaction at the cut took the BeforeCommit step %d times, want once", got)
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
		// The refused statement writes a table no other row counts, so a batch sent anyway leaves
		// the events the other rows read.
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
		// The store tracks the transaction it opened, inside the decorator's: the step is given
		// that transaction, whose connection it may use, while the caller's is the decorator's.
		t.Run("its BeforeCommit step is given the transaction pgx opened, and its caller is not", func(t *testing.T) {
			var steps int
			var stepConn *pgx.Conn
			var stepPanic any
			hooked := store.WithBeforeCommit(poolguard.WithTransactionTracking(atCut), func(_ context.Context, tx pgx.Tx) error {
				steps++
				stepPanic = panicOf(func() { stepConn = tx.Conn() })
				return nil
			})
			tx, err := traced.BeginTx(hooked, pgx.TxOptions{})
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
			if err := traced.QueryRow(hooked, "select 1").Scan(new(int)); !errors.Is(err, poolguard.ErrNestedAcquire) {
				t.Errorf("a pool read inside the transaction: %v, want ErrNestedAcquire", err)
			}
			var committed error
			if recovered := panicOf(func() { committed = tx.Commit(ctx) }); recovered != nil {
				t.Fatalf("the commit panicked: %v", recovered)
			}
			if committed != nil {
				t.Fatalf("commit: %v", committed)
			}
			if steps != 1 || stepPanic != nil || stepConn == nil {
				t.Errorf("the BeforeCommit step ran %d times and its transaction's Conn answered %v with panic %v, want once, a connection and no panic", steps, stepConn, stepPanic)
			}
			if err := traced.QueryRow(hooked, "select 1").Scan(new(int)); err != nil {
				t.Errorf("a pool read once the transaction committed: %v", err)
			}
		})
	})

	// A refusal comes before the pool takes or dials a connection: on a cancelled context, a pool
	// that reached for one would answer the cancel instead.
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
		if _, err := traced.BeginTx(cancelled, pgx.TxOptions{BeginQuery: "begin"}); !refusedAtCut(err, "BeginTx with BeginQuery") {
			t.Errorf("a transaction at the cut that names its begin query: %v, want it refused", err)
		}
		// Hijack and Dedicated are outside the nested-acquire guard, so a caller holding a
		// connection is refused them at the cut all the same.
		held, release := poolguard.HoldsConnection(cancelled)
		defer release()
		listen, dedicate := storetest.Listener(t, traced), storetest.Dedicated(t, traced)
		for _, asked := range []context.Context{cancelled, held} {
			if connection, err := listen(asked); !refusedAtCut(err, "Listener") {
				if connection != nil {
					_ = connection.Close(context.Background())
				}
				t.Errorf("a listening connection at the cut: %v, want it refused", err)
			}
			if connection, err := dedicate(asked, "asof-decorator-test"); !refusedAtCut(err, "Dedicated") {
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

	// The pool runs its nested-acquire guard before it calls the decorator: a caller that holds a
	// connection is refused that way first, even for a statement Bind would refuse, and the
	// refusal's log names the caller's frame, the one past the pool's method, which keys the
	// refusal (store's logRefusal). The store logs each call site once a process, so only the first
	// run of this row in a process can read the lines.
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
			{"Acquire", func() error { _, err := traced.Acquire(held); return err }},
			{"AcquireFunc", func() error { return traced.AcquireFunc(held, func(*pgxpool.Conn) error { return nil }) }},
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
		// The same text with no cut is prepared on the connection, as pgx's default mode
		// prepares it, so the read below sees a prepared statement where there is one.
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

// The cut decorator binds each picked entity's shadow by the set of history fills that the
// process's gate holds: its payload derivation while the gate lacks the entity's fill, and its
// history reader once the gate holds it. A row, a statement, a cursor and a batch outside a
// transaction each read the gate as they find it. A transaction reads it once, at its begin, and
// every statement and batch of it and of its savepoints binds by that set though the gate grows
// while it runs: a repeatable-read snapshot taken before a fill's last range committed misses that
// range's rows. A transaction begun after the gate grew binds by the grown set, and a decorator
// with no gate binds every payload derivation. A tracer on each pool (cutTrace) reads which
// definition each statement it sent binds issue_links by (issueLinksBoundBy).
func TestTheCutDecoratorReadsTheHistoryGateOncePerStatementOrTransaction(t *testing.T) {
	t.Parallel()
	gate := store.NewHistoryGate()
	database := storetest.OpenWith(t, asof.WithCutDecorator(gate))
	ctx := context.Background()
	atCut := asof.WithCut(ctx, mustCut(t, "2026-11-10T00:00:00Z"))
	trace := &cutTrace{}
	traced := storetest.Traced(t, database.Pool, trace, nil)
	const links = "select count(*) from issue_links"
	require := func(t *testing.T, what string, want ...string) {
		t.Helper()
		if got := issueLinksBoundBy(t, trace.take().sent); !slices.Equal(got, want) {
			t.Errorf("%s bound issue_links by %q, want %q", what, got, want)
		}
	}
	outside := func(t *testing.T, definition string) {
		t.Helper()
		countOf(t, "a row at the cut", traced.QueryRow(atCut, links))
		require(t, "a row at the cut", definition)
		if _, err := traced.Exec(atCut, links); err != nil {
			t.Fatalf("a statement at the cut: %v", err)
		}
		require(t, "a statement at the cut", definition)
		rows, err := traced.Query(atCut, links)
		if err != nil {
			t.Fatalf("open a cursor at the cut: %v", err)
		}
		rows.Close()
		require(t, "a cursor at the cut", definition)
		batch := &pgx.Batch{}
		batch.Queue(links)
		batch.Queue(links)
		if err := traced.SendBatch(atCut, batch).Close(); err != nil {
			t.Fatalf("a batch at the cut: %v", err)
		}
		require(t, "a batch at the cut", definition, definition)
	}

	trace.take()
	outside(t, "payload derivation")
	tx, err := traced.BeginTx(atCut, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin at the cut: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	countOf(t, "the transaction's first read", tx.QueryRow(ctx, links))
	require(t, "the transaction's first read, begun while its fill was owed", "payload derivation")

	gate.MarkDone(store.HistoryDone(1) << store.HistoryIndex("issue_links"))
	t.Run("outside a transaction each statement reads the gate it finds", func(t *testing.T) {
		outside(t, "history reader")
	})
	t.Run("a transaction binds every statement and savepoint by the set it read at its begin", func(t *testing.T) {
		countOf(t, "the transaction's read", tx.QueryRow(ctx, links))
		if _, err := tx.Exec(ctx, links); err != nil {
			t.Fatalf("the transaction's statement: %v", err)
		}
		batch := &pgx.Batch{}
		batch.Queue(links)
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			t.Fatalf("the transaction's batch: %v", err)
		}
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			t.Fatalf("open a savepoint: %v", err)
		}
		countOf(t, "the savepoint's read", savepoint.QueryRow(ctx, links))
		nested, err := savepoint.Begin(ctx)
		if err != nil {
			t.Fatalf("open a savepoint of the savepoint: %v", err)
		}
		countOf(t, "the nested savepoint's read", nested.QueryRow(ctx, links))
		require(t, "the transaction's read, statement, batch, savepoint and nested savepoint once its fill was done",
			"payload derivation", "payload derivation", "payload derivation", "payload derivation", "payload derivation")
		if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("roll back the transaction: %v", err)
		}
	})
	t.Run("a transaction begun once the gate grew binds by the grown set", func(t *testing.T) {
		later, err := traced.Begin(atCut)
		if err != nil {
			t.Fatalf("begin at the cut: %v", err)
		}
		defer func() { _ = later.Rollback(ctx) }()
		countOf(t, "the later transaction's read", later.QueryRow(ctx, links))
		require(t, "the later transaction's read", "history reader")
	})
	t.Run("a decorator with no gate binds the payload derivation", func(t *testing.T) {
		ungated := storetest.Traced(t, storetest.OpenWith(t, asof.WithCutDecorator(nil)).Pool, trace, nil)
		trace.take()
		countOf(t, "a row at the cut", ungated.QueryRow(atCut, links))
		require(t, "a row at the cut with no gate", "payload derivation")
	})
}

// issueLinksBoundBy names, for each statement of sent that reads issue_links, the definition it
// binds the table by: its history reader, which reads public.issue_links_history, or its payload
// derivation, which reads public.events and no history.
func issueLinksBoundBy(t *testing.T, sent []string) []string {
	t.Helper()
	var definitions []string
	for _, statement := range sent {
		switch {
		case !strings.Contains(statement, "issue_links"):
		case strings.Contains(statement, "public.issue_links_history"):
			definitions = append(definitions, "history reader")
		case strings.Contains(statement, "public.events"):
			definitions = append(definitions, "payload derivation")
		default:
			t.Errorf("a statement names issue_links bound by neither definition: %q", statement)
		}
	}
	return definitions
}

// guardRowLogged is whether a run of the guard's row has read the refusals' lines in this process:
// the store logs each call site once a process, so a later run reads none (-count).
var guardRowLogged atomic.Bool

// nestedAcquireLine is the message of the store's log line of a refusal of a second connection.
const nestedAcquireLine = "dispatch: second pooled connection requested while one is held"

const (
	storePackage = "github.com/sjawhar/envoy/internal/dispatch/store"
	testPackage  = "github.com/sjawhar/envoy/internal/dispatch/asof_test"
)

// refusalFrames is the functions of a refusal's logged stack (runtime/debug.Stack) past the guard:
// the pool's method that ran the guard, then that method's caller, and the frames below it. It is
// empty unless the stack holds the store's logRefusal called by the pool's guard.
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

// seedTheCut writes the two events every row reads: one at 2026-11-10T00:00:00Z, the cut, and one
// a microsecond after it.
func seedTheCut(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into events (seq, type, actor, payload, notify, created_at) values
			(0, 'asof.at_the_cut', '{"kind":"user","id":"alice"}', '{}', false, '2026-11-10T00:00:00Z'),
			(0, 'asof.after_the_cut', '{"kind":"user","id":"alice"}', '{}', false, '2026-11-10T00:00:00.000001Z')
	`); err != nil {
		t.Fatalf("seed the events: %v", err)
	}
}

// countOf is the count row answers, failing t on its error.
func countOf(t *testing.T, what string, row pgx.Row) int {
	t.Helper()
	var n int
	if err := row.Scan(&n); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return n
}

// requireOwnRead fails t unless sent is one statement at the cut in a read-only transaction of its
// own: the transaction's begin, the statement bound to the cut, and its rollback.
func requireOwnRead(t *testing.T, what string, sent []string) {
	t.Helper()
	if len(sent) != 3 || sent[0] != "begin read only" || !strings.Contains(sent[1], boundEvents) || sent[2] != "rollback" {
		t.Errorf("%s at the cut sent %q, want a begin read only, the statement bound to the cut (naming %q) and a rollback", what, sent, boundEvents)
	}
}

// requireBoundTx fails t unless tx, a transaction or a savepoint opened at the cut, binds a read
// and a batch to its cut under a context with none, refuses a write Bind sees and one it cannot see
// (the database's read-only refusal, which ends tx's use), refuses its copy and its prepare, and
// panics with the refusal from Conn and LargeObjects.
func requireBoundTx(t *testing.T, what string, tx pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	if n := countOf(t, what+"'s read", tx.QueryRow(ctx, countEvents)); n != 1 {
		t.Errorf("%s's read under a context with no cut counts %d events, want the cut's 1", what, n)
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

// panicOf runs f and answers what it panicked with, or nil.
func panicOf(f func()) (recovered any) {
	defer func() { recovered = recover() }()
	f()
	return nil
}

// refusedAs reports whether recovered is the cut decorator's refusal of method.
func refusedAs(recovered any, method string) bool {
	refused, ok := recovered.(*asof.RefusedAtCutError)
	return ok && refused.Method == method
}

// refusedAsAWrite reports whether err is PostgreSQL's refusal of a write in a read-only
// transaction.
func refusedAsAWrite(err error) bool {
	return store.ReadSQLState(err).Is(pgerrcode.ReadOnlySQLTransaction)
}

// cutTrace records what a pool it traces sends: the SQL of each statement sent on its own and of
// each statement of a batch, the batch counted where it starts, and for each rollback whether the
// context it was sent under marked its caller as holding a connection of the pool then.
type cutTrace struct {
	mu   sync.Mutex
	seen cutTraced
}

// cutTraced is what a cutTrace has recorded since its last take.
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

// take answers what c has recorded since its last take, and forgets it.
func (c *cutTrace) take() cutTraced {
	c.mu.Lock()
	defer c.mu.Unlock()
	taken := c.seen
	c.seen = cutTraced{}
	return taken
}

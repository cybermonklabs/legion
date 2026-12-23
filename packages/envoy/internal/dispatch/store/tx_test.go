package store_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	store.SetTestParallelismForTest()
	os.Exit(storetest.Run(func() int { return store.RunStoreTestsForTest(m) }))
}

const writeItem = `insert into classed_items values ($1)`
const writeBookkeeping = `insert into request_keys (login, idempotency_key, request_digest, method, path) values ('fixture', $1, 'digest', 'POST', '/fixture')`

func transactionFixture(t *testing.T) (*store.Store, context.Context) {
	t.Helper()
	db := storetest.Open(t)
	ctx := testwait.Context(t)
	if _, err := db.Pool.Exec(ctx, `create table classed_items (id int primary key)`); err != nil {
		t.Fatalf("create classed_items: %v", err)
	}
	return db, ctx
}

func begin(t *testing.T, ctx context.Context, db interface {
	Begin(context.Context) (pgx.Tx, error)
}) pgx.Tx {
	t.Helper()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func execute(t *testing.T, ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, sql string, args ...any) {
	t.Helper()
	if _, err := db.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("execute %q: %v", sql, err)
	}
}

func commit(t *testing.T, ctx context.Context, tx pgx.Tx) {
	t.Helper()
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

func TestEveryWayToOpenATransactionGivesTheType(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	p := database.Pool
	cut, err := asof.ParseCut("2026-10-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	outbox, err := p.Outbox()
	if err != nil {
		t.Fatal(err)
	}
	trees, err := p.TextTrees()
	if err != nil {
		t.Fatal(err)
	}
	rooms, err := p.Rooms()
	if err != nil {
		t.Fatal(err)
	}
	conn, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	const selectText = `select 17 /* opener inventory */`
	for _, test := range []struct {
		name string
		open func(context.Context, func(pgx.Tx) error) error
	}{
		{"Begin", func(c context.Context, run func(pgx.Tx) error) error { return run(begin(t, c, p)) }},
		{"BeginTx", func(c context.Context, run func(pgx.Tx) error) error {
			return openRun(c, run, func() (pgx.Tx, error) { return p.BeginTx(c, pgx.TxOptions{}) })
		}},
		{"pgx.BeginFunc", func(c context.Context, run func(pgx.Tx) error) error { return pgx.BeginFunc(c, p, run) }},
		{"pgx.BeginTxFunc", func(c context.Context, run func(pgx.Tx) error) error {
			return pgx.BeginTxFunc(c, p, pgx.TxOptions{}, run)
		}},
		{"Outbox", func(c context.Context, run func(pgx.Tx) error) error { return run(begin(t, c, outbox)) }},
		{"TextTrees", func(c context.Context, run func(pgx.Tx) error) error { return run(begin(t, c, trees)) }},
		{"savepoint", func(c context.Context, run func(pgx.Tx) error) error { return run(begin(t, c, begin(t, c, p))) }},
		{"nested savepoint", func(c context.Context, run func(pgx.Tx) error) error {
			return run(begin(t, c, begin(t, c, begin(t, c, p))))
		}},
		{"BeginOn", func(c context.Context, run func(pgx.Tx) error) error {
			return openRun(c, run, func() (pgx.Tx, error) { return store.BeginOn(c, conn, pgx.TxOptions{}) })
		}},
		{"Snapshot", func(c context.Context, run func(pgx.Tx) error) error {
			return openRun(c, run, func() (pgx.Tx, error) { return p.Snapshot(c) })
		}},
		{"SnapshotOn", func(c context.Context, run func(pgx.Tx) error) error {
			return openRun(c, run, func() (pgx.Tx, error) { return store.SnapshotOn(c, rooms) })
		}},
		{"cut", func(c context.Context, run func(pgx.Tx) error) error { return run(begin(t, asof.WithCut(c, cut), p)) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			var observed []store.RanStatement
			opened := store.ObserveStatements(ctx, func(s store.RanStatement) { observed = append(observed, s) })
			if err := test.open(opened, func(tx pgx.Tx) error {
				var n int
				if err := tx.QueryRow(ctx, selectText).Scan(&n); err != nil || n != 17 {
					return fmt.Errorf("read through opener: %d, %v", n, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if want := []store.RanStatement{{SQL: selectText, Class: store.Read}}; !slices.Equal(observed, want) {
				t.Fatalf("observed %+v, want %+v", observed, want)
			}
		})
	}
}

func openRun(ctx context.Context, run func(pgx.Tx) error, open func() (pgx.Tx, error)) error {
	tx, err := open()
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	return run(tx)
}

func TestASavepointsRecordIsDroppedOnRollbackAndKeptOnRelease(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	for _, row := range []struct {
		name                       string
		rootWrite, release, marked bool
	}{
		{"drop child write", false, false, false},
		{"keep released child write", false, true, true},
		{"keep parent write", true, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := database.Pool.Exec(ctx, `truncate classed_items`); err != nil {
				t.Fatal(err)
			}
			marks := 0
			markedCtx := store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error { marks++; return nil })
			outer := begin(t, markedCtx, database.Pool)
			// A bookkeeping write assigns an XID even when the savepoint rolls back.
			execute(t, ctx, outer, writeBookkeeping, row.name)
			if row.rootWrite {
				execute(t, ctx, outer, writeItem, 1)
			}
			child := begin(t, ctx, outer)
			grandchild := begin(t, ctx, child)
			// PostgreSQL still runs this write at the deepest level when called on a parent handle.
			execute(t, ctx, outer, writeItem, 2)
			commit(t, ctx, grandchild)
			if row.release {
				commit(t, ctx, child)
			} else if err := child.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			commit(t, ctx, outer)
			if (marks == 1) != row.marked {
				t.Fatalf("before-commit step ran %d times, want mark %t", marks, row.marked)
			}
			var got []int32
			if err := database.Pool.QueryRow(ctx, `select array(select id from classed_items order by id)`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			var want []int32
			if row.rootWrite {
				want = append(want, 1)
			}
			if row.release {
				want = append(want, 2)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("saved rows %v, want %v", got, want)
			}
		})
	}
}

// RollbackAndRelease ends a savepoint both ways in one round trip, whether it is clean or a
// statement in it failed: the savepoint's `set local` and its writes, and those of the savepoint
// under it, are undone, no subtransaction stays open (pg_export_snapshot, which Postgres refuses
// in one, runs on the transaction), and the transaction keeps its own setting and writes, which
// alone decide whether its before-commit steps run and whether its commit counts as durable. The
// savepoints it ended refuse everything after it, and it refuses a pgx.Tx that is not such a
// savepoint, each without sending anything. At a cut it ends a savepoint the same way.
func TestRollbackAndReleaseUndoesASavepointAndEndsItInOneRoundTrip(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	traced := new(storetest.StatementRecorder)
	p := storetest.Traced(t, database.Pool, traced, nil)
	sentSince := func(from int) []string { return traced.Statements()[from:] }
	// Another transaction holds the lock the aborted rows wait for under the savepoint's bound.
	const heldLock = `select pg_advisory_xact_lock(7304)`
	execute(t, ctx, begin(t, ctx, database.Pool), heldLock)
	lockTimeout := func(t *testing.T, tx pgx.Tx) string {
		t.Helper()
		var got string
		if err := tx.QueryRow(ctx, `show lock_timeout`).Scan(&got); err != nil {
			t.Fatalf("read lock_timeout: %v", err)
		}
		return got
	}
	// openSavepoint opens a savepoint on tx and answers the name its SAVEPOINT gave it.
	openSavepoint := func(t *testing.T, tx pgx.Tx) (pgx.Tx, string) {
		t.Helper()
		from := len(traced.Statements())
		savepoint := begin(t, ctx, tx)
		sent := sentSince(from)
		name, ok := "", len(sent) == 1
		if ok {
			name, ok = strings.CutPrefix(sent[0], "savepoint ")
		}
		if !ok {
			t.Fatalf("Begin sent %q, want one SAVEPOINT", sent)
		}
		return savepoint, name
	}
	// rollbackAndRelease ends savepoint, which root holds, and requires what that leaves: no
	// subtransaction (SQLSTATE 25001 refuses pg_export_snapshot in one), root's lock_timeout, and
	// one round trip, which sent the rollback to the savepoint and its release together.
	rollbackAndRelease := func(t *testing.T, root, savepoint pgx.Tx, name, rootLockTimeout string) {
		t.Helper()
		from := len(traced.Statements())
		if err := store.RollbackAndRelease(ctx, savepoint); err != nil {
			t.Fatalf("RollbackAndRelease: %v", err)
		}
		sent := sentSince(from)
		var snapshot string
		if err := root.QueryRow(ctx, `select pg_export_snapshot()`).Scan(&snapshot); err != nil {
			t.Fatalf("export a snapshot after RollbackAndRelease: %v; want it exported, as no savepoint is left open", err)
		}
		if got := lockTimeout(t, root); got != rootLockTimeout {
			t.Fatalf("lock_timeout after RollbackAndRelease = %q, want the transaction's own %q", got, rootLockTimeout)
		}
		if want := []string{"rollback to savepoint " + name + "; release savepoint " + name}; !slices.Equal(sent, want) {
			t.Fatalf("RollbackAndRelease sent %q, want %q: the rollback to the savepoint and its release in one round trip", sent, want)
		}
	}
	for _, row := range []struct {
		name                 string
		parentWrote, aborted bool
	}{
		{"clean savepoint under a transaction that wrote", true, false},
		{"aborted savepoint under a transaction that wrote", true, true},
		{"clean savepoint under a transaction that did not write", false, false},
		{"aborted savepoint under a transaction that did not write", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := database.Pool.Exec(ctx, `truncate classed_items`); err != nil {
				t.Fatal(err)
			}
			marks := 0
			var observed []store.RanStatement
			opened, attempt := store.WithAttempt(store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error { marks++; return nil }))
			opened = store.ObserveStatements(opened, func(s store.RanStatement) { observed = append(observed, s) })
			root := begin(t, opened, p)
			execute(t, ctx, root, `set local lock_timeout = '7s'`)
			var want []int32
			wantMarks := 0
			if row.parentWrote {
				execute(t, ctx, root, writeItem, 1)
				want, wantMarks = []int32{1}, 1
			}
			child, name := openSavepoint(t, root)
			execute(t, ctx, child, `set local lock_timeout = '10ms'`)
			if got := lockTimeout(t, child); got != "10ms" {
				t.Fatalf("lock_timeout in the savepoint = %q, want its own 10ms", got)
			}
			execute(t, ctx, child, writeItem, 2)
			grandchild, _ := openSavepoint(t, child)
			execute(t, ctx, grandchild, writeItem, 3)
			if row.aborted {
				var pg *pgconn.PgError
				if _, err := grandchild.Exec(ctx, heldLock); !errors.As(err, &pg) || pg.Code != "55P03" {
					t.Fatalf("wait for the held lock = %v, want lock_not_available (55P03) under the savepoint's 10ms", err)
				}
				if _, err := root.Exec(ctx, `select 1`); !errors.As(err, &pg) || pg.Code != "25P02" {
					t.Fatalf("statement after the failed wait = %v, want 25P02 from the aborted transaction", err)
				}
			}
			from := len(traced.Statements())
			for _, other := range []pgx.Tx{root, struct{ pgx.Tx }{child}} {
				if err := store.RollbackAndRelease(ctx, other); !errors.Is(err, store.ErrNotSavepoint) {
					t.Fatalf("RollbackAndRelease of %T = %v, want store.ErrNotSavepoint", other, err)
				}
			}
			if sent := sentSince(from); len(sent) != 0 {
				t.Fatalf("the refused RollbackAndRelease sent %q", sent)
			}
			rollbackAndRelease(t, root, child, name, "7s")
			from = len(traced.Statements())
			for _, ended := range []pgx.Tx{child, grandchild} {
				if err := store.RollbackAndRelease(ctx, ended); !errors.Is(err, pgx.ErrTxClosed) {
					t.Fatalf("RollbackAndRelease of an ended savepoint = %v, want pgx.ErrTxClosed", err)
				}
				if _, err := ended.Exec(ctx, writeItem, 4); !errors.Is(err, pgx.ErrTxClosed) {
					t.Fatalf("write on an ended savepoint = %v, want pgx.ErrTxClosed", err)
				}
				if _, err := ended.Begin(ctx); !errors.Is(err, pgx.ErrTxClosed) {
					t.Fatalf("Begin on an ended savepoint = %v, want pgx.ErrTxClosed", err)
				}
				for _, end := range []func(context.Context) error{ended.Commit, ended.Rollback} {
					if err := end(ctx); !errors.Is(err, pgx.ErrTxClosed) {
						t.Fatalf("end of an ended savepoint = %v, want pgx.ErrTxClosed", err)
					}
				}
			}
			if sent := sentSince(from); len(sent) != 0 {
				t.Fatalf("the ended savepoints sent %q", sent)
			}
			// The transaction goes on: a savepoint it opens next reads only the writes it kept.
			next, _ := openSavepoint(t, root)
			var kept []int32
			if err := next.QueryRow(ctx, `select array(select id from classed_items order by id)`).Scan(&kept); err != nil {
				t.Fatal(err)
			}
			commit(t, ctx, next)
			commit(t, ctx, root)
			var saved []int32
			if err := database.Pool.QueryRow(ctx, `select array(select id from classed_items order by id)`).Scan(&saved); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(kept, want) || !slices.Equal(saved, want) {
				t.Fatalf("rows read after RollbackAndRelease %v and committed %v, want the transaction's own %v", kept, saved, want)
			}
			if marks != wantMarks {
				t.Fatalf("before-commit step ran %d times, want %d: the steps follow the writes the transaction kept", marks, wantMarks)
			}
			if durable, why := attempt.Durable(); durable != row.parentWrote {
				t.Fatalf("durable = %t, %v; want %t", durable, why, row.parentWrote)
			}
			for _, statement := range observed {
				if strings.Contains(statement.SQL, "savepoint") {
					t.Fatalf("the statement record holds %+v, the transaction's own control", statement)
				}
			}
		})
	}
	t.Run("at a cut", func(t *testing.T) {
		cut, err := asof.ParseCut("2026-10-01T00:00:00Z")
		if err != nil {
			t.Fatal(err)
		}
		root := begin(t, asof.WithCut(ctx, cut), p)
		before := lockTimeout(t, root)
		savepoint, name := openSavepoint(t, root)
		execute(t, ctx, savepoint, `set local lock_timeout = '10ms'`)
		if got := lockTimeout(t, savepoint); got != "10ms" {
			t.Fatalf("lock_timeout in the savepoint = %q, want its own 10ms", got)
		}
		rollbackAndRelease(t, root, savepoint, name, before)
		// At a cut a batch sends each statement when its result is read, through the savepoint's
		// Exec or Query, so a read after the batch's savepoint ended sends nothing and answers
		// that the savepoint ended.
		for _, read := range []struct {
			name string
			read func(pgx.BatchResults) error
		}{
			{"Exec", func(results pgx.BatchResults) error { _, err := results.Exec(); return err }},
			{"Query", func(results pgx.BatchResults) error { _, err := results.Query(); return err }},
		} {
			lazy, _ := openSavepoint(t, root)
			batch := &pgx.Batch{}
			batch.Queue(`select 1`)
			results := lazy.SendBatch(ctx, batch)
			if err := store.RollbackAndRelease(ctx, lazy); err != nil {
				t.Fatalf("RollbackAndRelease of the batch's savepoint: %v", err)
			}
			from := len(traced.Statements())
			if err := read.read(results); !errors.Is(err, pgx.ErrTxClosed) {
				t.Fatalf("the batch's %s after its savepoint ended = %v, want pgx.ErrTxClosed", read.name, err)
			}
			_ = results.Close()
			if sent := sentSince(from); len(sent) != 0 {
				t.Fatalf("the batch's %s after its savepoint ended sent %q", read.name, sent)
			}
		}
	})
}

func requireRefusal(t *testing.T, err error) {
	t.Helper()
	var method *store.RefusedMethodError
	var control *store.TransactionControlError
	var snapshot *store.SnapshotStatementError
	if !errors.As(err, &method) && !errors.As(err, &control) && !errors.As(err, &snapshot) {
		t.Fatalf("got %v, want a store refusal before sending SQL", err)
	}
}

func requireRefusalPanic(t *testing.T, call func()) {
	t.Helper()
	defer func() {
		refusal, _ := recover().(error)
		requireRefusal(t, refusal)
	}()
	call()
}

func TestTheTransactionRefusesEachWayAroundItsRecord(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	sent := new(storetest.SentStatements)
	p := storetest.SentStore(t, database, sent).Pool
	for _, options := range []pgx.TxOptions{{BeginQuery: "begin"}, {CommitQuery: "commit"}} {
		_, err := p.BeginTx(ctx, options)
		requireRefusal(t, err)
	}
	root := begin(t, ctx, p)
	for _, nested := range []bool{false, true} {
		tx := root
		if nested {
			tx = begin(t, ctx, begin(t, ctx, root))
		}
		_, err := tx.Prepare(ctx, "prepared", "select 1")
		requireRefusal(t, err)
		requireRefusalPanic(t, func() { _ = tx.Conn() })
		requireRefusalPanic(t, func() { _ = tx.LargeObjects() })
		before := len(sent.Statements())
		for _, input := range []struct {
			sql  string
			args []any
		}{
			{sql: "begin"}, {sql: "start transaction"}, {sql: "commit"}, {sql: "end"},
			{sql: "rollback"}, {sql: "abort"}, {sql: "savepoint s"}, {sql: "release s"},
			{sql: "rollback to s"}, {sql: "prepare transaction 's'"}, {sql: "commit prepared 's'"},
			{sql: "rollback prepared 's'"}, {sql: "select 1; /* later */ commit"},
			{"select @n::int", []any{pgx.NamedArgs{"n": 1}}},
			{"select @n::int", []any{pgx.StrictNamedArgs{"n": 1}}},
		} {
			_, err := tx.Exec(ctx, input.sql, input.args...)
			requireRefusal(t, err)
			_, err = tx.Query(ctx, input.sql, input.args...)
			requireRefusal(t, err)
			requireRefusal(t, tx.QueryRow(ctx, input.sql, input.args...).Scan())
			var batch pgx.Batch
			batch.Queue("select 21")
			batch.Queue("select 22")
			batch.Queue(input.sql, input.args...)
			requireRefusal(t, tx.SendBatch(ctx, &batch).Close())
		}
		if got := sent.Statements()[before:]; len(got) != 0 {
			t.Fatalf("refusals sent %+v", got)
		}
		rows, err := tx.Query(ctx, "select 1")
		if err != nil {
			t.Fatal(err)
		}
		requireRefusalPanic(t, func() { _ = rows.Conn() })
		rows.Close()
		var batch pgx.Batch
		called := false
		batch.Queue("select 2").Query(func(rows pgx.Rows) error {
			called = true
			requireRefusalPanic(t, func() { _ = rows.Conn() })
			return nil
		})
		if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
			t.Fatal(err)
		}
		if !called {
			t.Fatal("the accepted batch did not call its Query callback")
		}
	}
}

func TestTheBarePoolRefusesTransactionControlAndRewrittenArgumentsBeforeSendingThem(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	sent := new(storetest.SentStatements)
	p := storetest.SentStore(t, database, sent).Pool
	before := len(sent.Statements())
	for _, input := range []struct {
		sql  string
		args []any
	}{
		{sql: "begin"}, {sql: "start transaction"}, {sql: "commit"}, {sql: "end"},
		{sql: "rollback"}, {sql: "abort"}, {sql: "savepoint s"}, {sql: "release s"},
		{sql: "rollback to s"}, {sql: "prepare transaction 's'"}, {sql: "commit prepared 's'"},
		{sql: "rollback prepared 's'"}, {sql: "select 1; /* later */ commit"},
		{"select @n::int", []any{pgx.NamedArgs{"n": 1}}},
		{"select @n::int", []any{pgx.StrictNamedArgs{"n": 1}}},
	} {
		_, err := p.Exec(ctx, input.sql, input.args...)
		requireRefusal(t, err)
		_, err = p.Query(ctx, input.sql, input.args...)
		requireRefusal(t, err)
		requireRefusal(t, p.QueryRow(ctx, input.sql, input.args...).Scan())
		var batch pgx.Batch
		batch.Queue("select 21")
		batch.Queue("select 22")
		batch.Queue(input.sql, input.args...)
		requireRefusal(t, p.SendBatch(ctx, &batch).Close())
	}
	// A batch that bounds a transaction of its own around reads is refused like any other.
	var contained pgx.Batch
	for _, sql := range []string{"begin", "set local synchronous_commit = off", "select pg_advisory_xact_lock(71)", "select 42", "commit"} {
		contained.Queue(sql)
	}
	requireRefusal(t, p.SendBatch(ctx, &contained).Close())
	if got := sent.Statements()[before:]; len(got) != 0 {
		t.Fatalf("refusals sent %+v", got)
	}
	if blind := sent.Blind(); len(blind) != 0 {
		t.Fatalf("could not record all statements: %v", blind)
	}
}

func TestTheBeforeCommitStepsRunOnlyOnATransactionThatWrote(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	sent := new(storetest.SentStatements)
	pool := storetest.SentStore(t, database, sent).Pool
	var ran []string
	refusal := errors.New("step refused")
	ctx = store.WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
		ran = append(ran, "one")
		var assigned bool
		// Read the ID without adding a fixture statement to the class census.
		if err := storetest.InnerConn(tx).QueryRow(ctx, `select txid_current_if_assigned() is not null`).Scan(&assigned); err != nil {
			return err
		}
		store.RecordTransactionWrote(ctx, assigned)
		return nil
	})
	ctx = store.WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
		ran = append(ran, "two")
		var id *int
		if err := tx.QueryRow(ctx, `select max(id) from classed_items`).Scan(&id); err != nil {
			return err
		}
		if id != nil && *id == 2 {
			return refusal
		}
		return nil
	})
	for _, noWrite := range []string{`select 1`, `select pg_advisory_xact_lock(94)`} {
		tx := begin(t, ctx, pool)
		execute(t, ctx, tx, noWrite)
		commit(t, ctx, tx)
	}
	tx := begin(t, ctx, pool)
	execute(t, ctx, tx, writeBookkeeping, "no mark")
	commit(t, ctx, tx)
	tx = begin(t, ctx, pool)
	savepoint := begin(t, ctx, tx)
	execute(t, ctx, savepoint, writeItem, 99)
	if err := savepoint.Rollback(ctx); err != nil {
		t.Fatalf("roll back the savepoint's write: %v", err)
	}
	commit(t, ctx, tx)
	if len(ran) != 0 {
		t.Fatalf("steps ran without a write: %v", ran)
	}
	attemptCtx, attempt := store.WithAttempt(ctx)
	tx = begin(t, attemptCtx, pool)
	execute(t, ctx, tx, `update classed_items set id = 0 where false`)
	commit(t, ctx, tx)
	if attempt.MadeDurable() {
		t.Fatal("a transaction with no ID counted as durable")
	}
	tx = begin(t, ctx, pool)
	execute(t, ctx, tx, writeItem, 1)
	commit(t, ctx, tx)
	attemptCtx, attempt = store.WithAttempt(ctx)
	tx = begin(t, attemptCtx, pool)
	execute(t, ctx, tx, writeItem, 2)
	if err := tx.Commit(ctx); !errors.Is(err, refusal) {
		t.Fatalf("commit error = %v, want step refusal", err)
	}
	if durable, why := attempt.Durable(); durable {
		t.Fatalf("rolled back commit counted as durable: %v", why)
	}
	if !slices.Equal(ran, []string{"one", "two", "one", "two", "one", "two"}) {
		t.Fatalf("steps ran out of order: %v", ran)
	}
	if blind := sent.Blind(); len(blind) != 0 {
		t.Fatalf("could not record all statements: %v", blind)
	}
	probes := 0
	for _, stmt := range sent.Statements() {
		if strings.Contains(stmt.SQL, "txid_current_if_assigned()") {
			probes++
		}
	}
	if probes != 3 {
		t.Fatalf("the steps sent %d ID probes, want one for each of the three commits that ran steps", probes)
	}
	var ids []int32
	if err := database.Pool.QueryRow(ctx, `select array(select id from classed_items order by id)`).Scan(&ids); err != nil || !slices.Equal(ids, []int32{1}) {
		t.Fatalf("committed rows = %v, %v; want only first write", ids, err)
	}
}

// A transaction that wrote runs the steps of WithBeforeCommit, then its request-write steps, each
// in registration order, whichever was registered first, and a refusal among them rolls the write
// back before any later step runs; WithoutRequestWriteCommit takes off only the request-write steps.
func TestATransactionRunsItsRequestWriteStepsAfterTheOthers(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	var ran []string
	step := func(name string) store.BeforeCommit {
		return func(context.Context, pgx.Tx) error {
			ran = append(ran, name)
			return nil
		}
	}
	ctx = store.WithBeforeRequestWriteCommit(ctx, step("first"))
	ctx = store.WithBeforeCommit(ctx, step("ordinary"))
	ctx = store.WithBeforeRequestWriteCommit(ctx, step("second"))
	tx := begin(t, ctx, database.Pool)
	execute(t, ctx, tx, writeItem, 1)
	commit(t, ctx, tx)
	if !slices.Equal(ran, []string{"ordinary", "first", "second"}) {
		t.Fatalf("the steps ran %q, want ordinary, first, second", ran)
	}
	ran = nil
	aside := store.WithoutRequestWriteCommit(ctx)
	tx = begin(t, aside, database.Pool)
	execute(t, aside, tx, writeItem, 2)
	commit(t, aside, tx)
	if !slices.Equal(ran, []string{"ordinary"}) {
		t.Fatalf("without the request-write steps the steps ran %q, want ordinary alone", ran)
	}
	ran = nil
	refusal := errors.New("the request-write step refuses")
	refused := store.WithBeforeRequestWriteCommit(ctx, func(context.Context, pgx.Tx) error {
		ran = append(ran, "refusing")
		return refusal
	})
	refused = store.WithBeforeRequestWriteCommit(refused, step("after the refusal"))
	tx = begin(t, refused, database.Pool)
	execute(t, refused, tx, writeItem, 3)
	if err := tx.Commit(refused); !errors.Is(err, refusal) {
		t.Fatalf("commit error = %v, want the request-write step's refusal", err)
	}
	if !slices.Equal(ran, []string{"ordinary", "first", "second", "refusing"}) {
		t.Fatalf("with a refusing request-write step the steps ran %q, want ordinary, first, second, refusing", ran)
	}
	var ids []int32
	if err := database.Pool.QueryRow(ctx, `select array(select id from classed_items order by id)`).Scan(&ids); err != nil || !slices.Equal(ids, []int32{1, 2}) {
		t.Fatalf("committed rows = %v, %v; want the two writes no step refused", ids, err)
	}
}

func TestTheTransactionTellsATestEachStatementsClass(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	var got []store.RanStatement
	tx := begin(t, store.ObserveStatements(ctx, func(s store.RanStatement) { got = append(got, s) }), database.Pool)
	execute(t, ctx, tx, `select 11`)
	rows, err := tx.Query(ctx, `select pg_advisory_xact_lock(81)`)
	if err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if err := tx.QueryRow(ctx, writeItem+` returning id`, 1).Scan(new(int)); err != nil {
		t.Fatal(err)
	}
	var b pgx.Batch
	b.Queue(`select 12`)
	b.Queue(writeBookkeeping, "observed")
	b.Queue(writeItem, 2)
	if err := tx.SendBatch(ctx, &b).Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"classed_items"}, []string{"id"}, pgx.CopyFromRows([][]any{{3}})); err != nil {
		t.Fatal(err)
	}
	commit(t, ctx, tx)
	want := []store.RanStatement{
		{SQL: "select 11", Class: store.Read}, {SQL: "select pg_advisory_xact_lock(81)", Class: store.Lock},
		{SQL: writeItem + " returning id", Class: store.Write}, {Class: store.Batch}, {SQL: "select 12", Class: store.Read},
		{SQL: writeBookkeeping, Class: store.Bookkeeping}, {SQL: writeItem, Class: store.Write},
		{SQL: `copy "classed_items" ("id") from stdin`, Class: store.Copy},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("observed %+v, want %+v", got, want)
	}
}

func TestTheAttemptRecordsWhatMadeItDurable(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	p := database.Pool
	for _, row := range []struct {
		name, reason string
		writes       int
		run          func(context.Context, *store.Attempt)
	}{
		{"read commit", "", 0, func(c context.Context, _ *store.Attempt) {
			tx := begin(t, c, p)
			execute(t, c, tx, `select 1`)
			commit(t, c, tx)
		}},
		{"writing commit", "writing transaction committed", 1, func(c context.Context, _ *store.Attempt) {
			tx := begin(t, c, p)
			execute(t, c, tx, writeItem, 1)
			commit(t, c, tx)
		}},
		{"rollback", "", 1, func(c context.Context, _ *store.Attempt) {
			tx := begin(t, c, p)
			execute(t, c, tx, writeItem, 2)
			if err := tx.Rollback(c); err != nil {
				t.Fatal(err)
			}
		}},
		{"bookkeeping", "", 0, func(c context.Context, _ *store.Attempt) {
			tx := begin(t, c, p)
			execute(t, c, tx, writeBookkeeping, "tx")
			commit(t, c, tx)
			execute(t, c, p, writeBookkeeping, "bare")
		}},
		{"failed bare write", "bare writing statement", 0, func(c context.Context, _ *store.Attempt) {
			if _, err := p.Exec(c, writeItem, 1); err == nil {
				t.Fatal("duplicate write succeeded")
			}
		}},
		{"failed bare batch", "bare writing batch", 0, func(c context.Context, _ *store.Attempt) {
			var b pgx.Batch
			b.Queue(writeItem, 1)
			if err := p.SendBatch(c, &b).Close(); err == nil {
				t.Fatal("duplicate batch write succeeded")
			}
		}},
		{"bare copy", "bare copy", 0, func(c context.Context, _ *store.Attempt) {
			if _, err := p.CopyFrom(c, pgx.Identifier{"classed_items"}, []string{"id"}, pgx.CopyFromRows([][]any{{1}})); err == nil {
				t.Fatal("duplicate copy succeeded")
			}
		}},
		{"launch", "launch: worker", 0, func(c context.Context, a *store.Attempt) {
			if store.AttemptFrom(c) != a {
				t.Fatal("context lost attempt")
			}
			a.RecordLaunch("worker")
		}},
		{"recovery wait", "", 0, func(c context.Context, a *store.Attempt) {
			ran := false
			a.AddWait(func(context.Context) error { ran = true; return nil })
			waits := a.Waits()
			if ran || len(waits) != 1 {
				t.Fatal("recovery wait ran before the runner read it")
			}
			if err := waits[0](c); err != nil || !ran {
				t.Fatalf("recovery wait did not run: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, a := store.WithAttempt(ctx)
			row.run(c, a)
			durable, why := a.Durable()
			if row.reason == "" && durable || row.reason != "" && (!durable || !slices.Equal(why, []string{row.reason})) {
				t.Fatalf("durable = %t, %v; want %q", durable, why, row.reason)
			}
			if got := a.WritingTransactions(); got != row.writes {
				t.Fatalf("writing transactions = %d, want %d", got, row.writes)
			}
		})
	}
}

func TestARefusalIsRecordedWherePostgresReturnsIt(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	const match = `select 78 /* conflict target */`
	for _, row := range []struct {
		name  string
		place store.RefusalPlace
		fault store.ConflictFault
		run   func(context.Context, pgx.Tx) error
	}{
		{"Exec", store.AtStatement, store.ConflictFault{SQLState: "40001", Place: store.BeforeStatement, Statement: "conflict target"}, func(c context.Context, tx pgx.Tx) error { _, err := tx.Exec(c, match); return err }},
		{"batch", store.AtBatchItem, store.ConflictFault{SQLState: "40001", Place: store.BeforeStatement, Statement: "conflict target"}, func(c context.Context, tx pgx.Tx) error {
			var b pgx.Batch
			b.Queue("select 77")
			b.Queue(match)
			return tx.SendBatch(c, &b).Close()
		}},
		{"Rows.Err", store.AtRowRead, store.ConflictFault{SQLState: "40001", Place: store.BeforeStatement, Statement: "conflict target"}, func(c context.Context, tx pgx.Tx) error {
			rows, err := tx.Query(c, match)
			if err != nil {
				return fmt.Errorf("Query, before reading the row: %w", err)
			}
			for rows.Next() {
			}
			return rows.Err()
		}},
		{"QueryRow", store.AtRowRead, store.ConflictFault{SQLState: "40001", Place: store.BeforeStatement, Statement: "conflict target"}, func(c context.Context, tx pgx.Tx) error { return tx.QueryRow(c, match).Scan(new(int)) }},
		{"COMMIT", store.AtCommit, store.ConflictFault{SQLState: "40001", Place: store.CommitConflict}, func(c context.Context, tx pgx.Tx) error { execute(t, c, tx, writeItem, 1); return tx.Commit(c) }},
		{"before second transaction writes", store.AtStatement, store.ConflictFault{SQLState: "40P01", Place: store.BeforeFirstWrite, Transaction: 2}, func(c context.Context, tx pgx.Tx) error {
			execute(t, c, tx, writeItem, 1)
			if err := tx.Rollback(c); err != nil {
				return err
			}
			second := begin(t, c, database.Pool)
			_, err := second.Exec(c, writeItem, 2)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, a := store.WithAttempt(ctx)
			if err := a.SetConflictFault(row.fault); err != nil {
				t.Fatal(err)
			}
			err := row.run(c, begin(t, c, database.Pool))
			var pg *pgconn.PgError
			if !errors.As(err, &pg) || pg.Code != row.fault.SQLState {
				t.Fatalf("got %v, want PostgreSQL %s", err, row.fault.SQLState)
			}
			got := a.Refusals()
			if len(got) != 1 || got[0].Place != row.place || got[0].SQLState != row.fault.SQLState {
				t.Fatalf("refusals = %+v, want one %s at %s", got, row.fault.SQLState, row.place)
			}
			if durable, why := a.Durable(); durable {
				t.Fatalf("known rollback made the attempt durable: %v", why)
			}
		})
	}
}

func TestACommitWithNoAnswerIsRecordedDurable(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	p := storetest.CutAfterCommit(t, database)
	c, a := store.WithAttempt(ctx)
	tx := begin(t, c, p)
	execute(t, c, tx, writeItem, 1)
	err := tx.Commit(c)
	var pg *pgconn.PgError
	if err == nil || errors.As(err, &pg) || errors.Is(err, pgx.ErrTxCommitRollback) {
		t.Fatalf("commit = %v, want a lost answer", err)
	}
	if durable, why := a.Durable(); !durable || !slices.Equal(why, []string{"commit has no answer"}) {
		t.Fatalf("durable = %t, %v; want unknown commit recorded", durable, why)
	}
	testwait.Eventually(t, "the write whose COMMIT was forwarded to be visible", func() bool {
		var seen bool
		return database.Pool.QueryRow(ctx, `select exists(select 1 from classed_items where id = 1)`).Scan(&seen) == nil && seen
	})
}

func TestASnapshotReadsOneViewAndRefusesEveryStatementButARead(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	sent := new(storetest.SentStatements)
	p := storetest.SentStore(t, database, sent).Pool
	tx, err := p.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for setting, want := range map[string]string{"transaction_isolation": "repeatable read", "transaction_read_only": "on"} {
		var got string
		if err := tx.QueryRow(ctx, "show "+setting).Scan(&got); err != nil || got != want {
			t.Fatalf("%s = %q, %v; want %q", setting, got, err, want)
		}
	}
	count := func(tx pgx.Tx) int {
		var got int
		if err := tx.QueryRow(ctx, `select count(*) from classed_items`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := count(tx); got != 0 {
		t.Fatalf("initial count = %d", got)
	}
	execute(t, ctx, database.Pool, writeItem, 1)
	execute(t, ctx, tx, `set local jit = off`)
	sp := begin(t, ctx, tx)
	if got := count(sp); got != 0 {
		t.Fatalf("savepoint saw concurrent commit: %d rows", got)
	}
	for _, reader := range []pgx.Tx{tx, sp} {
		before := len(sent.Statements())
		for _, sql := range []string{
			`insert into classed_items values (2)`, `delete from request_keys`, `select public.owner_lock('fixture', 'w2')`,
			`select * from classed_items for update`, `set transaction isolation level serializable`,
			`set transaction_read_only = off`, `set default_transaction_read_only = off`,
		} {
			_, err := reader.Exec(ctx, sql)
			requireRefusal(t, err)
		}
		_, err := reader.CopyFrom(ctx, pgx.Identifier{"classed_items"}, []string{"id"}, pgx.CopyFromRows(nil))
		requireRefusal(t, err)
		var batch pgx.Batch
		batch.Queue("select 1")
		batch.Queue(writeItem, 3)
		requireRefusal(t, reader.SendBatch(ctx, &batch).Close())
		if got := sent.Statements()[before:]; len(got) != 0 {
			t.Fatalf("Snapshot refusals sent %+v", got)
		}
	}
	commit(t, ctx, sp)
	commit(t, ctx, tx)
	for _, call := range sent.Statements() {
		if strings.Contains(call.SQL, "dispatch write oracle") {
			t.Fatal("oracle changed wire test counts")
		}
	}
}

// TxStatus answers the transaction status that the store transaction's connection last read: T in
// the transaction and its savepoint, and E for both once a statement in the savepoint failed. A
// savepoint that ended refuses with pgx.ErrTxClosed, as its other methods do, and once the
// transaction ended so do both. At a cut it refuses as Conn does, and so does BackendPID, whose
// rule it shares.
func TestTxStatusFollowsTheTransactionAndRefusesOnceItEndedOrAtACut(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	refusal := func(read func()) (refused error) {
		defer func() { refused, _ = recover().(error) }()
		read()
		return nil
	}
	tx := begin(t, ctx, database.Pool)
	released := begin(t, ctx, tx)
	commit(t, ctx, released)
	if err := refusal(func() { store.TxStatus(released) }); !errors.Is(err, pgx.ErrTxClosed) {
		t.Errorf("TxStatus of a released savepoint answered with no refusal (recovered %v), want pgx.ErrTxClosed", err)
	}
	savepoint := begin(t, ctx, tx)
	if got := [2]byte{store.TxStatus(tx), store.TxStatus(savepoint)}; got != [2]byte{'T', 'T'} {
		t.Fatalf("the transaction and its savepoint answer %q, want T for each", got)
	}
	if _, err := savepoint.Exec(ctx, `select 1 / 0`); err == nil {
		t.Fatal("a division by zero answered no error")
	}
	if got := [2]byte{store.TxStatus(tx), store.TxStatus(savepoint)}; got != [2]byte{'E', 'E'} {
		t.Fatalf("after the failed statement the transaction and its savepoint answer %q, want E for each", got)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll the transaction back: %v", err)
	}
	for name, level := range map[string]pgx.Tx{"transaction": tx, "savepoint": savepoint} {
		if err := refusal(func() { store.TxStatus(level) }); !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("TxStatus of the ended %s answered with no refusal (recovered %v), want pgx.ErrTxClosed", name, err)
		}
	}
	cut, err := asof.ParseCut("2026-10-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	atCut := begin(t, asof.WithCut(ctx, cut), database.Pool)
	for name, read := range map[string]func(){
		"TxStatus":   func() { store.TxStatus(atCut) },
		"BackendPID": func() { store.BackendPID(atCut) },
	} {
		var refused *store.RefusedAtCutError
		if err := refusal(read); !errors.As(err, &refused) {
			t.Errorf("%s at a cut answered with no refusal (recovered %v), want RefusedAtCutError", name, err)
		}
	}
}

// ConnClosed answers false on an open store transaction and its savepoint, and true once the
// server ended its backend, as a restart or failover does, without handing out the connection.
// It refuses as TxStatus does: on an ended level with pgx.ErrTxClosed, a savepoint released while
// its transaction runs on among them, and at a cut as Conn does, whether or not it ended. A
// pgx.Tx of another type with no connection answers false.
func TestConnClosedFollowsTheConnectionAndRefusesAsTxStatusDoes(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	refusal := func(read func()) (refused error) {
		defer func() { refused, _ = recover().(error) }()
		read()
		return nil
	}
	tx := begin(t, ctx, database.Pool)
	released := begin(t, ctx, tx)
	commit(t, ctx, released)
	if err := refusal(func() { store.ConnClosed(released) }); !errors.Is(err, pgx.ErrTxClosed) {
		t.Errorf("ConnClosed of a released savepoint answered with no refusal (recovered %v), want pgx.ErrTxClosed", err)
	}
	savepoint := begin(t, ctx, tx)
	if store.ConnClosed(tx) || store.ConnClosed(savepoint) {
		t.Fatal("ConnClosed answered true on an open transaction or its savepoint")
	}
	if _, err := savepoint.Exec(ctx, `select pg_terminate_backend(pg_backend_pid())`); err == nil {
		t.Fatal("the server ended the transaction's backend and the statement answered no error")
	}
	if !store.ConnClosed(tx) || !store.ConnClosed(savepoint) {
		t.Fatal("ConnClosed answered false once the server ended the transaction's backend")
	}
	_ = tx.Rollback(ctx)
	for name, level := range map[string]pgx.Tx{"transaction": tx, "savepoint": savepoint} {
		if err := refusal(func() { store.ConnClosed(level) }); !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("ConnClosed of the ended %s answered with no refusal (recovered %v), want pgx.ErrTxClosed", name, err)
		}
	}
	cut, err := asof.ParseCut("2026-10-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	atCut := begin(t, asof.WithCut(ctx, cut), database.Pool)
	var refused *store.RefusedAtCutError
	if err := refusal(func() { store.ConnClosed(atCut) }); !errors.As(err, &refused) {
		t.Errorf("ConnClosed at a cut answered with no refusal (recovered %v), want RefusedAtCutError", err)
	}
	_ = atCut.Rollback(ctx)
	if err := refusal(func() { store.ConnClosed(atCut) }); !errors.As(err, &refused) {
		t.Errorf("ConnClosed at a cut once it ended answered with no refusal (recovered %v), want RefusedAtCutError", err)
	}
	if store.ConnClosed(connlessTx{}) {
		t.Error("ConnClosed of a pgx.Tx with no connection answered true")
	}
}

// connlessTx is a pgx.Tx of another type whose Conn is nil, as a test's double can be.
type connlessTx struct{ pgx.Tx }

func (connlessTx) Conn() *pgx.Conn { return nil }

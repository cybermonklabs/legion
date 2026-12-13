//go:build testhooks

package store_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/sqlstate"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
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

func TestABareBatchMayOnlyBeASelfContainedRead(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	p := database.Pool
	var b pgx.Batch
	b.Queue("begin")
	b.Queue("set local synchronous_commit = off")
	b.Queue("select pg_advisory_xact_lock(71)")
	b.Queue("select 42")
	b.Queue("commit")
	if err := p.SendBatch(ctx, &b).Close(); err != nil {
		t.Fatalf("event horizon batch: %v", err)
	}
	for _, statements := range [][]string{
		{"begin", "insert into classed_items values (1)", "commit"}, {"commit"}, {"begin", "select 1", "end"},
		{"begin", "select 1; commit", "commit"},
	} {
		var refused pgx.Batch
		for _, sql := range statements {
			refused.Queue(sql)
		}
		requireRefusal(t, p.SendBatch(ctx, &refused).Close())
	}
	_, err := p.Exec(ctx, "begin")
	requireRefusal(t, err)
	_, err = p.Query(ctx, "select @n::int", pgx.NamedArgs{"n": 1})
	requireRefusal(t, err)
	requireRefusal(t, p.QueryRow(ctx, "commit").Scan())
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
		{"Exec", store.AtStatement, store.ConflictFault{SQLState: pgerrcode.SerializationFailure, Place: store.BeforeStatement, Statement: "conflict target"}, func(c context.Context, tx pgx.Tx) error { _, err := tx.Exec(c, match); return err }},
		{"batch", store.AtBatchItem, store.ConflictFault{SQLState: pgerrcode.SerializationFailure, Place: store.BeforeStatement, Statement: "conflict target"}, func(c context.Context, tx pgx.Tx) error {
			var b pgx.Batch
			b.Queue("select 77")
			b.Queue(match)
			return tx.SendBatch(c, &b).Close()
		}},
		{"Rows.Err", store.AtRowRead, store.ConflictFault{SQLState: pgerrcode.SerializationFailure, Place: store.BeforeStatement, Statement: "conflict target"}, func(c context.Context, tx pgx.Tx) error {
			rows, err := tx.Query(c, match)
			if err != nil {
				return fmt.Errorf("Query, before reading the row: %w", err)
			}
			for rows.Next() {
			}
			return rows.Err()
		}},
		{"QueryRow", store.AtRowRead, store.ConflictFault{SQLState: pgerrcode.SerializationFailure, Place: store.BeforeStatement, Statement: "conflict target"}, func(c context.Context, tx pgx.Tx) error { return tx.QueryRow(c, match).Scan(new(int)) }},
		{"COMMIT", store.AtCommit, store.ConflictFault{SQLState: pgerrcode.SerializationFailure, Place: store.CommitConflict}, func(c context.Context, tx pgx.Tx) error { execute(t, c, tx, writeItem, 1); return tx.Commit(c) }},
		{"before second transaction writes", store.AtStatement, store.ConflictFault{SQLState: pgerrcode.DeadlockDetected, Place: store.BeforeFirstWrite, Transaction: 2}, func(c context.Context, tx pgx.Tx) error {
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
			if !sqlstate.ReadSQLState(err).Is(row.fault.SQLState) {
				t.Fatalf("got %v, want PostgreSQL %s", err, row.fault.SQLState)
			}
			got := a.Refusals()
			if len(got) != 1 || got[0].Place != row.place || !sqlstate.SQLStateOf(got[0].SQLState).Is(row.fault.SQLState) {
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
	if err == nil || sqlstate.ReadSQLState(err).PgError() != nil || errors.Is(err, pgx.ErrTxCommitRollback) {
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

func TestASnapshotRecordsAndQuotesItsPreReadLock(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	execute(t, ctx, database.Pool, `create table "classed""items" (id int)`)
	var recorded []store.RanStatement
	ctx = store.ObserveStatements(ctx, func(statement store.RanStatement) {
		recorded = append(recorded, statement)
	})
	sent := new(storetest.SentStatements)
	pool := storetest.SentStore(t, database, sent).Pool
	tx, err := pool.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `lock table classed_items in access share mode`)
	before := len(sent.Statements())
	requireRefusal(t, err)
	if err := store.LockForSnapshot(ctx, tx, `classed"items`); err != nil {
		t.Fatalf("lock the quoted relation before the first read: %v", err)
	}
	const lock = `lock table "classed""items" in access share mode`
	if len(recorded) != 1 || recorded[0].SQL != lock || recorded[0].Class != store.Lock {
		t.Fatalf("recorded %+v, want the quoted ACCESS SHARE lock recorded as Lock", recorded)
	}
	if wire := sent.Statements()[before:]; len(wire) != 1 || wire[0].SQL != lock {
		t.Fatalf("sent %+v, want only the quoted ACCESS SHARE lock", wire)
	}
	var count int
	if err := tx.QueryRow(ctx, `select count(*) from "classed""items"`).Scan(&count); err != nil {
		t.Fatalf("read the locked relation: %v", err)
	}
	commit(t, ctx, tx)
	if err := store.LockForSnapshot(ctx, tx, "classed_items"); !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatalf("lock on the closed snapshot = %v, want ErrTxClosed", err)
	}
	ordinary := begin(t, ctx, pool)
	requireRefusal(t, store.LockForSnapshot(ctx, ordinary, "classed_items"))
}

func TestASnapshotRefusesALockAfterEveryReadPath(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	for _, row := range []struct {
		name string
		read func(pgx.Tx) error
	}{
		{"Exec", func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "select 1")
			return err
		}},
		{"Query", func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, "select 1")
			if err != nil {
				return err
			}
			rows.Close()
			return rows.Err()
		}},
		{"QueryRow", func(tx pgx.Tx) error {
			var one int
			return tx.QueryRow(ctx, "select 1").Scan(&one)
		}},
		{"SendBatch", func(tx pgx.Tx) error {
			var batch pgx.Batch
			batch.Queue("select 1")
			return tx.SendBatch(ctx, &batch).Close()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			sent := new(storetest.SentStatements)
			tx, err := storetest.SentStore(t, database, sent).Pool.Snapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if err := row.read(tx); err != nil {
				t.Fatalf("read through %s: %v", row.name, err)
			}
			sp := begin(t, ctx, tx)
			before := len(sent.Statements())
			for _, reader := range []pgx.Tx{tx, sp} {
				requireRefusal(t, store.LockForSnapshot(ctx, reader, "classed_items"))
			}
			if got := sent.Statements()[before:]; len(got) != 0 {
				t.Fatalf("late snapshot locks sent %+v", got)
			}
		})
	}
}

package store

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// hookRuns is what one CommitHook a test made saw: the values of each of its runs, and whether the
// connection each ran on was outside any transaction by then.
type hookRuns struct {
	values [][]string
	idle   []bool
}

// recordedHook is a CommitHook that keeps each run in the hookRuns it answers.
func recordedHook(name string) (*CommitHook[string], *hookRuns) {
	runs := &hookRuns{}
	return NewCommitHook(name, func(_ context.Context, conn *pgx.Conn, values []string) error {
		runs.values = append(runs.values, slices.Clone(values))
		runs.idle = append(runs.idle, conn.PgConn().TxStatus() == 'I')
		return nil
	}), runs
}

// acquiredConn is one connection of database's shared pool, given back when the test ends, so
// every transaction a test begins on it runs on the one connection.
func acquiredConn(t *testing.T, database *Store) *pgxpool.Conn {
	t.Helper()
	conn, err := database.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	t.Cleanup(conn.Release)
	return conn
}

func beginOn(t *testing.T, conn *pgxpool.Conn) pgx.Tx {
	t.Helper()
	tx, err := conn.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	return tx
}

func execOn(t *testing.T, tx pgx.Tx, sql string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// A hook runs once its transaction commits, after the COMMIT, on the committing connection and
// outside the transaction, with every value the transaction added to it in the order they were
// added; each hook runs over its own values. Nothing runs before the COMMIT, and the next
// transaction on the connection, which adds nothing, runs nothing.
func TestACommitHookRunsOnceItsTransactionCommits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := acquiredConn(t, openEmptyTestStore(t))
	stamps, stampRuns := recordedHook("stamps")
	marks, markRuns := recordedHook("marks")
	tx := beginOn(t, conn)
	stamps.Add(conn.Conn(), "a")
	marks.Add(conn.Conn(), "m")
	stamps.Add(conn.Conn(), "b")
	execOn(t, tx, "select 1")
	if len(stampRuns.values) != 0 || len(markRuns.values) != 0 {
		t.Fatalf("the hooks ran %v and %v before the COMMIT", stampRuns.values, markRuns.values)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if !slices.EqualFunc(stampRuns.values, [][]string{{"a", "b"}}, slices.Equal) || !slices.Equal(stampRuns.idle, []bool{true}) {
		t.Fatalf("the stamps hook ran %v (outside a transaction: %v), want once over a and b, after the COMMIT", stampRuns.values, stampRuns.idle)
	}
	if !slices.EqualFunc(markRuns.values, [][]string{{"m"}}, slices.Equal) {
		t.Fatalf("the marks hook ran %v, want once over m", markRuns.values)
	}
	next := beginOn(t, conn)
	if err := next.Commit(ctx); err != nil {
		t.Fatalf("commit the next transaction: %v", err)
	}
	if len(stampRuns.values) != 1 || len(markRuns.values) != 1 {
		t.Fatalf("the next transaction, which added nothing, ran the hooks again: %v, %v", stampRuns.values, markRuns.values)
	}
}

// A transaction that does not commit runs no hook, and leaves none for the next transaction on
// its connection: one rolled back, one whose COMMIT Postgres answers ROLLBACK because a statement
// in it failed, and one whose COMMIT fails on a deferred constraint.
func TestACommitHookRunsNothingForATransactionThatDoesNotCommit(t *testing.T) {
	t.Parallel()
	for _, ending := range []struct {
		name string
		end  func(t *testing.T, tx pgx.Tx)
	}{
		{"rolled back", func(t *testing.T, tx pgx.Tx) {
			if err := tx.Rollback(context.Background()); err != nil {
				t.Fatalf("roll back: %v", err)
			}
		}},
		{"committed after a failed statement", func(t *testing.T, tx pgx.Tx) {
			if _, err := tx.Exec(context.Background(), "select 1 / 0"); err == nil {
				t.Fatal("select 1 / 0 did not fail")
			}
			if err := tx.Commit(context.Background()); !errors.Is(err, pgx.ErrTxCommitRollback) {
				t.Fatalf("commit after a failed statement = %v, want the ROLLBACK Postgres answers", err)
			}
		}},
		{"whose commit fails", func(t *testing.T, tx pgx.Tx) {
			execOn(t, tx, "insert into deferred_once values (1), (1)")
			if err := tx.Commit(context.Background()); err == nil {
				t.Fatal("the commit of a deferred unique violation succeeded")
			}
		}},
	} {
		t.Run(ending.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			conn := acquiredConn(t, openEmptyTestStore(t))
			if _, err := conn.Exec(ctx, "create temp table deferred_once (id int, constraint once unique (id) deferrable initially deferred)"); err != nil {
				t.Fatalf("create the deferred table: %v", err)
			}
			hook, runs := recordedHook("stamps")
			tx := beginOn(t, conn)
			hook.Add(conn.Conn(), "lost")
			ending.end(t, tx)
			next := beginOn(t, conn)
			execOn(t, next, "select 1")
			if err := next.Commit(ctx); err != nil {
				t.Fatalf("commit the next transaction: %v", err)
			}
			if len(runs.values) != 0 {
				t.Fatalf("the hook ran %v, want never: its transaction did not commit", runs.values)
			}
		})
	}
}

// A savepoint rolled back takes off the values added since it was set and keeps the earlier
// ones; one released keeps them all. The savepoints are pgx's nested transactions, one set before
// the transaction's first value, savepoints a pipeline sets and rolls back as a document
// settlement does (docs.Service.lockSettlementCursor), and a roll back by name to an outer one.
func TestASavepointRolledBackTakesOffTheValuesAddedSinceIt(t *testing.T) {
	t.Parallel()
	for _, savepoints := range []struct {
		name string
		add  func(t *testing.T, tx pgx.Tx, add func(string))
		want []string
	}{
		{"nested transactions", func(t *testing.T, tx pgx.Tx, add func(string)) {
			add("a")
			rolledBack := beginNested(t, tx)
			add("b")
			if err := rolledBack.Rollback(context.Background()); err != nil {
				t.Fatalf("roll back the nested transaction: %v", err)
			}
			add("c")
			released := beginNested(t, tx)
			add("d")
			if err := released.Commit(context.Background()); err != nil {
				t.Fatalf("release the nested transaction: %v", err)
			}
		}, []string{"a", "c", "d"}},
		{"set before the first value", func(t *testing.T, tx pgx.Tx, add func(string)) {
			rolledBack := beginNested(t, tx)
			add("x")
			if err := rolledBack.Rollback(context.Background()); err != nil {
				t.Fatalf("roll back the nested transaction: %v", err)
			}
			add("y")
		}, []string{"y"}},
		{"in a pipeline", func(t *testing.T, tx pgx.Tx, add func(string)) {
			add("a")
			set := &pgx.Batch{}
			set.Queue("savepoint piped")
			set.Queue("select 1")
			if err := tx.SendBatch(context.Background(), set).Close(); err != nil {
				t.Fatalf("set the savepoint in a pipeline: %v", err)
			}
			add("b")
			undo := &pgx.Batch{}
			undo.Queue("rollback to savepoint piped")
			undo.Queue("release savepoint piped")
			if err := tx.SendBatch(context.Background(), undo).Close(); err != nil {
				t.Fatalf("roll back the savepoint in a pipeline: %v", err)
			}
			add("c")
		}, []string{"a", "c"}},
		{"rolled back by name to an outer one", func(t *testing.T, tx pgx.Tx, add func(string)) {
			add("a")
			execOn(t, tx, "savepoint Before_B")
			add("b")
			execOn(t, tx, "savepoint before_c")
			add("c")
			execOn(t, tx, "rollback to savepoint before_b")
			add("d")
		}, []string{"a", "d"}},
	} {
		t.Run(savepoints.name, func(t *testing.T) {
			t.Parallel()
			conn := acquiredConn(t, openEmptyTestStore(t))
			hook, runs := recordedHook("stamps")
			tx := beginOn(t, conn)
			savepoints.add(t, tx, func(value string) { hook.Add(conn.Conn(), value) })
			if err := tx.Commit(context.Background()); err != nil {
				t.Fatalf("commit: %v", err)
			}
			if !slices.EqualFunc(runs.values, [][]string{savepoints.want}, slices.Equal) {
				t.Fatalf("the hook ran %v, want once over %v", runs.values, savepoints.want)
			}
		})
	}
}

func beginNested(t *testing.T, tx pgx.Tx) pgx.Tx {
	t.Helper()
	nested, err := tx.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin a nested transaction: %v", err)
	}
	return nested
}

// A pooled connection carries no value into the transaction its next caller begins: not one its
// transaction rolled back, and not one added outside any transaction. The pool holds one
// connection, opened from the shared pool's configuration, so every acquire takes the same one.
func TestAPooledConnectionCarriesNoValueIntoItsNextTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := openEmptyTestStore(t).Pool.Config()
	config.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a pool of one connection: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "the connection of the pool of one to come back, so the pool closes", pool.Close)
	})
	hook, runs := recordedHook("stamps")
	for _, left := range []struct {
		name  string
		leave func(t *testing.T, conn *pgxpool.Conn)
	}{
		{"by a transaction rolled back", func(t *testing.T, conn *pgxpool.Conn) {
			tx := beginOn(t, conn)
			hook.Add(conn.Conn(), "rolled back")
			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("roll back: %v", err)
			}
		}},
		{"outside a transaction", func(t *testing.T, conn *pgxpool.Conn) {
			hook.Add(conn.Conn(), "outside")
		}},
	} {
		leaving := acquiredFrom(t, pool)
		left.leave(t, leaving)
		leaving.Release()
		conn := acquiredFrom(t, pool)
		tx := beginOn(t, conn)
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the next caller's transaction: %v", err)
		}
		conn.Release()
		if len(runs.values) != 0 {
			t.Fatalf("a value left %s ran in the next caller's commit: %v", left.name, runs.values)
		}
	}
}

// acquiredFrom acquires pool's one connection; the caller gives it back.
func acquiredFrom(t *testing.T, pool *pgxpool.Pool) *pgxpool.Conn {
	t.Helper()
	conn, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	return conn
}

// A hook that fails, by its error or by a panic, fails no commit: the commit stands, every other
// hook of the transaction still runs, and the failure is logged naming the hook.
func TestAFailingCommitHookLeavesTheCommitStanding(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault), whose records it reads.
	ctx := context.Background()
	database := openEmptyTestStore(t)
	conn := acquiredConn(t, database)
	if _, err := conn.Exec(ctx, "create table committed_rows (id int)"); err != nil {
		t.Fatalf("create the table: %v", err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	failing := NewCommitHook("failing", func(context.Context, *pgx.Conn, []string) error {
		return errors.New("the hook's own failure")
	})
	panicking := NewCommitHook("panicking", func(context.Context, *pgx.Conn, []string) error {
		panic("the hook's panic")
	})
	after, runs := recordedHook("after")
	tx := beginOn(t, conn)
	execOn(t, tx, "insert into committed_rows values (1)")
	failing.Add(conn.Conn(), "f")
	panicking.Add(conn.Conn(), "p")
	after.Add(conn.Conn(), "a")
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit = %v, want nil: the transaction committed before its hooks ran", err)
	}
	var count int
	if err := database.Pool.QueryRow(ctx, "select count(*) from committed_rows").Scan(&count); err != nil || count != 1 {
		t.Fatalf("another connection reads %d committed rows (%v), want 1", count, err)
	}
	if !slices.EqualFunc(runs.values, [][]string{{"a"}}, slices.Equal) {
		t.Fatalf("the hook after the failing ones ran %v, want once over a", runs.values)
	}
	logged := map[string]bool{}
	for _, record := range records.Records() {
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "hook" {
				logged[attr.Value.String()] = true
			}
			return true
		})
	}
	if !logged["failing"] || !logged["panicking"] {
		t.Fatalf("the log names the hooks %v, want failing and panicking", logged)
	}
}

// BenchmarkAfterCommitTracer times the commit hooks tracer's per-statement path, driven directly on
// one connection of the test database: a plain statement on a connection with no value added, the
// path every statement of every pool takes, and a COMMIT of a transaction that added one value,
// that Add included. The statements are not sent; only the tracer runs.
func BenchmarkAfterCommitTracer(b *testing.B) {
	databaseURL := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if databaseURL == "" {
		b.Skip("DISPATCH_TEST_DATABASE_URL must be set to run Postgres store benchmarks")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		b.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	tracer := commitHooks{}
	b.Run("a statement with no hook", func(b *testing.B) {
		start := pgx.TraceQueryStartData{SQL: "select 1"}
		end := pgx.TraceQueryEndData{CommandTag: pgconn.NewCommandTag("SELECT 1")}
		b.ReportAllocs()
		for b.Loop() {
			tracer.TraceQueryEnd(tracer.TraceQueryStart(ctx, conn, start), conn, end)
		}
	})
	b.Run("a commit with one hook", func(b *testing.B) {
		if _, err := conn.Exec(ctx, "begin"); err != nil {
			b.Fatalf("begin: %v", err)
		}
		defer conn.Exec(ctx, "rollback")
		hook := NewCommitHook("benchmark", func(context.Context, *pgx.Conn, []int64) error { return nil })
		start := pgx.TraceQueryStartData{SQL: "commit"}
		end := pgx.TraceQueryEndData{CommandTag: pgconn.NewCommandTag("COMMIT")}
		b.ReportAllocs()
		for b.Loop() {
			hook.Add(conn, 1)
			tracer.TraceQueryEnd(tracer.TraceQueryStart(ctx, conn, start), conn, end)
		}
	})
}

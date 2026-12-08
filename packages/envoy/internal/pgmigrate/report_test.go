package pgmigrate

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/migrationtime"
)

// observeRuns sets an observer that keeps each run reported for database, puts back the one it
// replaced when t ends, and answers a read of the runs kept so far. A test that sets the process's
// one observer runs alone: a parallel test would replace it, or read another's runs.
func observeRuns(t *testing.T, database string) func() []migrationtime.Run {
	t.Helper()
	var mu sync.Mutex
	var runs []migrationtime.Run
	previous := migrationtime.Observe(func(run migrationtime.Run) {
		if run.Database != database {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		runs = append(runs, run)
	})
	t.Cleanup(func() { migrationtime.Observe(previous) })
	return func() []migrationtime.Run {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(runs)
	}
}

// unobserved clears the process's observer until t ends, when the one it replaced goes back.
func unobserved(t *testing.T) {
	t.Helper()
	previous := migrationtime.Observe(nil)
	t.Cleanup(func() { migrationtime.Observe(previous) })
}

// The Report points and their package wrappers report each attempt that reaches them, with the
// database, migration and result at that point, not a caller's later record or commit. Both
// non-transactional paths are covered: concurrent index build and concurrent drop (#6940).
// Without an observer the same migration applies and no report is retained. Exec's early
// refusal of a non-transactional migration reports nothing.
func TestEachReportPointReportsTheOneMigrationItApplies(t *testing.T) {
	// Not parallel: migrationtime.Observe sets the process's one observer.
	transactional := Migration{Version: 7, Name: "0007_things.up.sql", SQL: "create table things (kind text)"}
	failing := Migration{Version: 8, Name: "0008_nothing.up.sql", SQL: "select * from no_such_table"}
	index := Migration{Version: 20261117064152, Name: "20261117064152_things_kind.up.sql", SQL: "create index concurrently if not exists things_kind on things (kind)", NonTransactional: true}
	drop := Migration{Version: 20261117064153, Name: "20261117064153_drop_things_kind.up.sql", SQL: "drop index concurrently if exists things_kind", NonTransactional: true}
	inTx := func(apply func(context.Context, pgx.Tx, Migration, func(context.Context, *pgx.ConnConfig) error) error) func(*testing.T, *pgx.Conn, Migration) error {
		return func(t *testing.T, conn *pgx.Conn, migration Migration) error {
			ctx := context.Background()
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			if err := apply(ctx, tx, migration, nil); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
	}
	onConn := func(apply func(context.Context, *pgx.Conn, Migration, func(context.Context, *pgx.ConnConfig) error) error) func(*testing.T, *pgx.Conn, Migration) error {
		return func(t *testing.T, conn *pgx.Conn, migration Migration) error {
			if _, err := conn.Exec(context.Background(), "create table things (kind text)"); err != nil {
				t.Fatalf("make the table the index is built on: %v", err)
			}
			return apply(context.Background(), conn, migration, nil)
		}
	}
	onDrop := func(apply func(context.Context, *pgx.Conn, Migration, func(context.Context, *pgx.ConnConfig) error) error) func(*testing.T, *pgx.Conn, Migration) error {
		return func(t *testing.T, conn *pgx.Conn, migration Migration) error {
			ctx := context.Background()
			if _, err := conn.Exec(ctx, "create table things (kind text); create index things_kind on things (kind)"); err != nil {
				t.Fatalf("make the index the migration drops: %v", err)
			}
			err := apply(ctx, conn, migration, nil)
			if err == nil && relationExists(t, ctx, conn, "things_kind") {
				t.Error("the concurrent drop left things_kind behind")
			}
			return err
		}
	}
	for _, point := range []struct {
		name      string
		migration Migration
		apply     func(*testing.T, *pgx.Conn, Migration) error
		fails     bool
		drops     bool
	}{
		{"Locking.Exec", transactional, inTx(Locking{}.Exec), false, false},
		{"Exec", transactional, inTx(Exec), false, false},
		{"Locking.Exec of a migration that fails", failing, inTx(Locking{}.Exec), true, false},
		{"Locking.ExecNonTransactional", index, onConn(Locking{}.ExecNonTransactional), false, false},
		{"ExecNonTransactional", index, onConn(ExecNonTransactional), false, false},
		{"Locking.ExecNonTransactional concurrent drop", drop, onDrop(Locking{}.ExecNonTransactional), false, true},
		{"ExecNonTransactional concurrent drop", drop, onDrop(ExecNonTransactional), false, true},
	} {
		t.Run(point.name+" with an observer", func(t *testing.T) {
			ctx := context.Background()
			conn := connect(t, ctx, testpg.URL(t))
			database := conn.Config().Database
			runs := observeRuns(t, database)
			before := time.Now()
			err := point.apply(t, conn, point.migration)
			after := time.Now()
			if (err != nil) != point.fails {
				t.Fatalf("apply %s = %v, want failed %v", point.migration.Name, err, point.fails)
			}
			got := runs()
			if len(got) != 1 {
				t.Fatalf("%d runs reported for %s, want exactly one: %+v", len(got), point.migration.Name, got)
			}
			run := got[0]
			if run.Database != database || run.Version != int64(point.migration.Version) || run.Name != point.migration.Name || run.Failed != point.fails {
				t.Errorf("run = %+v, want database %s, version %d, name %s, failed %v", run, database, point.migration.Version, point.migration.Name, point.fails)
			}
			if run.Start.Before(before) || run.Start.After(after) || run.Seconds < 0 || run.Seconds > after.Sub(before).Seconds() {
				t.Errorf("run started at %s and took %gs, want a start and a time inside the call (%s to %s)", run.Start, run.Seconds, before, after)
			}
		})
		t.Run(point.name+" with none", func(t *testing.T) {
			ctx := context.Background()
			conn := connect(t, ctx, testpg.URL(t))
			unobserved(t)
			if err := point.apply(t, conn, point.migration); (err != nil) != point.fails {
				t.Fatalf("apply %s with no observer = %v, want failed %v", point.migration.Name, err, point.fails)
			}
			made := "things"
			if point.migration.NonTransactional {
				made = "things_kind"
			}
			if !point.fails && relationExists(t, ctx, conn, made) == point.drops {
				t.Errorf("%s did not apply with no observer set: relation %s, want absent %v", point.migration.Name, made, point.drops)
			}
			if got := observeRuns(t, conn.Config().Database)(); len(got) != 0 {
				t.Errorf("an observer set after the migration was given %+v, want nothing: a report with no observer is dropped", got)
			}
		})
	}
	t.Run("a non-transactional migration Exec refuses", func(t *testing.T) {
		ctx := context.Background()
		conn := connect(t, ctx, testpg.URL(t))
		runs := observeRuns(t, conn.Config().Database)
		if err := inTx(Exec)(t, conn, index); err == nil {
			t.Fatal("Exec applied a non-transactional migration")
		}
		if got := runs(); len(got) != 0 {
			t.Errorf("Exec reported %+v for a migration it refused before taking it on, want nothing", got)
		}
	})
}

// relationExists is whether a relation named name is on conn's search_path.
func relationExists(t *testing.T, ctx context.Context, conn *pgx.Conn, name string) bool {
	t.Helper()
	var exists bool
	if err := conn.QueryRow(ctx, "select to_regclass($1) is not null", name).Scan(&exists); err != nil {
		t.Fatalf("look up %s: %v", name, err)
	}
	return exists
}

// A Report point's reporting helper, called as the point calls it (a live connection, a
// migration and its start) with no observer set, as in every production process, allocates
// nothing: it asks migrationtime.Observed before it reads the connection's configuration, which
// pgx answers with a copy, or builds a run.
func TestReportingAMigrationWithNoObserverAllocatesNothing(t *testing.T) {
	// Not parallel: migrationtime.Observe clears the process's one observer.
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	unobserved(t)
	migration := Migration{Version: 20261117064152, Name: "20261117064152_add_issue_ranks.up.sql", SQL: "select 1", Checksum: "0f3a"}
	start := time.Now()
	if allocs := testing.AllocsPerRun(1000, func() { reportMigration(conn, migration, start, nil) }); allocs != 0 {
		t.Fatalf("reportMigration with no observer set allocates %g times a call, want 0", allocs)
	}
}

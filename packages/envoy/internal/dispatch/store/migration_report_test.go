package store

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/migrationtime"
)

// observedRuns sets an observer that keeps each run reported for database, puts back the one it
// replaced when t ends, and answers a read of the runs kept so far. A test that sets the process's
// one observer runs alone: a parallel test would replace it.
func observedRuns(t *testing.T, database string) func() []migrationtime.Run {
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

// The dispatch store applies each migration through applyMigration, which reaches pgmigrate's
// Report point once: with an observer set, applying the set's first migration gives exactly one
// run, naming the store's database, the migration's version and name, and not failed; with none
// set it gives none, so an observer set afterwards finds nothing of it, and the migration is still
// recorded.
func TestApplyMigrationReportsTheOneMigrationItApplies(t *testing.T) {
	// Not parallel: migrationtime.Observe sets the process's one observer.
	ctx := context.Background()
	migrations := shippedMigrations(t)
	first := migrations[0]
	t.Run("with an observer", func(t *testing.T) {
		store := openEmptyTestStore(t)
		database := store.Pool.Config().ConnConfig.Database
		runs := observedRuns(t, database)
		if _, err := store.prepareVersionTable(ctx, migrations); err != nil {
			t.Fatalf("prepare the version table: %v", err)
		}
		if err := store.applyMigration(ctx, migrations, first); err != nil {
			t.Fatalf("apply %s: %v", first.Name, err)
		}
		got := runs()
		if len(got) != 1 || got[0].Version != int64(first.Version) || got[0].Name != first.Name || got[0].Failed {
			t.Fatalf("runs reported for %s = %+v, want exactly one of version %d, name %s, not failed", database, got, first.Version, first.Name)
		}
	})
	t.Run("with none", func(t *testing.T) {
		store := openEmptyTestStore(t)
		database := store.Pool.Config().ConnConfig.Database
		unobserved(t)
		if _, err := store.prepareVersionTable(ctx, migrations); err != nil {
			t.Fatalf("prepare the version table: %v", err)
		}
		if err := store.applyMigration(ctx, migrations, first); err != nil {
			t.Fatalf("apply %s with no observer: %v", first.Name, err)
		}
		if got := observedRuns(t, database)(); len(got) != 0 {
			t.Errorf("an observer set after the migration was given %+v, want nothing", got)
		}
		if got := appliedVersions(t, store); !slices.Equal(got, []int64{int64(first.Version)}) {
			t.Errorf("schema_migrations records %v with no observer, want %d alone", got, first.Version)
		}
	})
}

// statementCounter is a pgx tracer that counts the statements sent on the connections of one pool:
// those whose backend pid the pool's AfterConnect recorded. A connection pgmigrate's lock watch
// opens from a copy of a pooled connection's configuration carries the tracer too, and is not one
// of the pool's, so the watch's reads, which a slow statement can bring on, are not counted.
type statementCounter struct {
	mu         sync.Mutex
	pids       map[uint32]bool
	statements int
}

// TraceQueryStart implements pgx.QueryTracer.
func (c *statementCounter) TraceQueryStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pids[conn.PgConn().PID()] {
		c.statements++
	}
	return ctx
}

// TraceQueryEnd implements pgx.QueryTracer.
func (*statementCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// sent is how many statements the pool's connections have sent so far.
func (c *statementCounter) sent() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.statements
}

// countedStore is a store on base's database whose pool counts the statements its connections
// send (statementCounter), beside the store's own tracer, closed when t ends.
func countedStore(t *testing.T, base *Store) (*Store, *statementCounter) {
	t.Helper()
	counter := &statementCounter{pids: map[uint32]bool{}}
	config := base.Pool.Config()
	config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, counter)
	afterConnect := config.AfterConnect
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		counter.mu.Lock()
		counter.pids[conn.PgConn().PID()] = true
		counter.mu.Unlock()
		if afterConnect != nil {
			return afterConnect(ctx, conn)
		}
		return nil
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the counted pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return &Store{Pool: NewPool(pool)}, counter
}

// appliedVersions is each version schema_migrations records, in the order they were applied.
// store_test.go's recordedVersions reads them in version order, as ints.
func appliedVersions(t *testing.T, store *Store) []int64 {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `select version::bigint from schema_migrations order by applied_at, version`)
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	return versions
}

// The observer changes nothing applyMigration does: applying the set's first three migrations,
// then a planted migration that fails, on a database of its own with an observer set and on
// another with none, sends the same number of statements on the store's pool (statementCounter),
// leaves the same version rows in the same order, and fails the planted migration with the same
// error, writing no row of it. With the observer set it is given one run for each, the planted
// one failed.
func TestApplyMigrationDoesTheSameWorkWhetherObservedOrNot(t *testing.T) {
	// Not parallel: migrationtime.Observe sets the process's one observer.
	shipped := shippedMigrations(t)
	applied := shipped[:3]
	planted := pgmigrate.Migration{Version: shipped[3].Version, Name: "planted_failure.up.sql", SQL: "select * from m3f_no_such_table"}
	set := append(slices.Clone(applied), planted)
	type work struct {
		statements, failedStatements int
		versions                     []int64
		failure                      string
	}
	apply := func(t *testing.T, observe bool) work {
		ctx := context.Background()
		base := openEmptyTestStore(t)
		database := base.Pool.Config().ConnConfig.Database
		runs := func() []migrationtime.Run { return nil }
		if observe {
			runs = observedRuns(t, database)
		} else {
			unobserved(t)
		}
		store, counter := countedStore(t, base)
		if _, err := store.prepareVersionTable(ctx, set); err != nil {
			t.Fatalf("prepare the version table: %v", err)
		}
		before := counter.sent()
		for _, migration := range applied {
			if err := store.applyMigration(ctx, set, migration); err != nil {
				t.Fatalf("apply %s: %v", migration.Name, err)
			}
		}
		var done work
		done.statements = counter.sent() - before
		err := store.applyMigration(ctx, set, planted)
		if err == nil {
			t.Fatalf("the planted migration %s applied", planted.Name)
		}
		done.failedStatements = counter.sent() - before - done.statements
		done.failure = err.Error()
		done.versions = appliedVersions(t, store)
		if observe {
			got := runs()
			if len(got) != len(set) || !got[len(got)-1].Failed || got[len(got)-1].Version != int64(planted.Version) {
				t.Errorf("runs reported = %+v, want one for each of the %d migrations, the planted one last and failed", got, len(set))
			}
		}
		return done
	}
	var observed, unobservedWork work
	t.Run("observed", func(t *testing.T) { observed = apply(t, true) })
	t.Run("unobserved", func(t *testing.T) { unobservedWork = apply(t, false) })
	if t.Failed() {
		return
	}
	if observed.statements != unobservedWork.statements || observed.failedStatements != unobservedWork.failedStatements {
		t.Errorf("statements sent: %d and %d for the planted one observed, %d and %d unobserved; want the same",
			observed.statements, observed.failedStatements, unobservedWork.statements, unobservedWork.failedStatements)
	}
	want := make([]int64, len(applied))
	for i, migration := range applied {
		want[i] = int64(migration.Version)
	}
	if !slices.Equal(observed.versions, want) || !slices.Equal(unobservedWork.versions, want) {
		t.Errorf("schema_migrations records %v observed and %v unobserved, want %v both ways and no row of the planted migration", observed.versions, unobservedWork.versions, want)
	}
	if observed.failure != unobservedWork.failure {
		t.Errorf("the planted migration failed with %q observed and %q unobserved, want one error", observed.failure, unobservedWork.failure)
	}
	t.Logf("%d statements for %d migrations and %d for the planted one, both ways; it failed with %s", observed.statements, len(applied), observed.failedStatements, observed.failure)
}

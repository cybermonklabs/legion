package store

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openStepTestStore(t *testing.T, opts ...OpenOption) (*Store, string) {
	t.Helper()
	admin := adminDatabaseURL(t)
	databaseURL := testdb.DatabaseOn(t, admin.String(), "", "dispatch_test")
	store, err := Open(context.Background(), databaseURL, opts...)
	if err != nil {
		t.Fatalf("open the test's database: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the test store's pool to come back, so the pool closes", store.Pool.Close)
	})
	return withTestDeadline(t, store), databaseURL
}

func holdSnapshot(t *testing.T, store *Store) (end func() error, pid uint32) {
	t.Helper()
	ctx := context.Background()
	holder := connectForTest(t, ctx, store)
	tx, err := holder.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin the snapshot holder's transaction: %v", err)
	}
	if _, err := tx.Exec(ctx, "select 1"); err != nil {
		t.Fatalf("take the snapshot holder's snapshot: %v", err)
	}
	var once sync.Once
	var committed error
	end = func() error {
		once.Do(func() { committed = tx.Commit(context.Background()) })
		return committed
	}
	t.Cleanup(func() { _ = end() })
	return end, holder.PgConn().PID()
}

func connectWithTheJobsKey(t *testing.T, store *Store, application string) *pgx.Conn {
	t.Helper()
	config := store.Pool.Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = application
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("connect as %s: %v", application, err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	if _, err := conn.Exec(context.Background(), "select pg_advisory_lock($1)", OwedIndexLockKey); err != nil {
		t.Fatalf("take the owed index build's key on the session of %s: %v", application, err)
	}
	return conn
}

func startStatement(t *testing.T, conn *pgx.Conn, store *Store, sql string) <-chan error {
	t.Helper()
	pid := conn.PgConn().PID()
	done := make(chan error, 1)
	returned := make(chan struct{})
	go func() {
		_, err := conn.Exec(context.Background(), sql)
		done <- err
		close(returned)
	}()
	t.Cleanup(func() {
		select {
		case <-returned:
			return
		default:
		}
		if _, err := store.Pool.Exec(context.Background(), "select pg_cancel_backend($1)", pid); err != nil {
			t.Errorf("cancel the statement of pid %d: %v", pid, err)
		}
		testwait.Receive(t, fmt.Sprintf("the cancelled statement of pid %d to return", pid), returned)
	})
	return done
}

type giveWayRow struct {
	name, application string
	givesWay          bool
}

var giveWayRows = []giveWayRow{
	{name: "a build of the job's application gives way", application: IndexBuildApplication, givesWay: true},
	{name: "control: a build of another application keeps the table", application: "dispatch-test-other"},
}

func startBuildBehindSnapshot(t *testing.T, store *Store, application, index, on string) <-chan error {
	t.Helper()
	holdSnapshot(t, store)
	builder := connectWithTheJobsKey(t, store, application)
	built := startStatement(t, builder, store, "create index concurrently "+index+" on "+on)
	waitForInvalidIndex(t, store, index)
	return built
}

func checkGaveWay(t *testing.T, row giveWayRow, what string, err error, took time.Duration, built <-chan error) {
	t.Helper()
	if !row.givesWay {
		if err == nil {
			t.Fatalf("%s beside a build of %s = nil after %v, want its bound to end it", what, row.application, took)
		}
		select {
		case buildErr := <-built:
			t.Errorf("the build of %s ended with %v during %s, want it still building", row.application, buildErr, what)
		default:
		}
		return
	}
	if err != nil {
		t.Fatalf("%s beside S = %v after %v, want nil", what, err, took)
	}
	if err := testwait.Receive(t, "S's build to end", built); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Errorf("S's build returned %v, want SQLSTATE 57014: %s gives way to it at its refused lock", err, what)
	}
}

func owedNames(t *testing.T, store *Store) []string {
	t.Helper()
	owed, err := store.OwedIndexes(context.Background())
	if err != nil {
		t.Fatalf("OwedIndexes: %v", err)
	}
	names := []string{}
	for _, index := range owed {
		names = append(names, index.Schema+"."+index.Index)
	}
	return names
}

func declaredNames(t *testing.T, store *Store) []string {
	t.Helper()
	declared, err := store.DeclaredIndexes(context.Background())
	if err != nil {
		t.Fatalf("DeclaredIndexes: %v", err)
	}
	names := []string{}
	for _, index := range declared {
		names = append(names, index.Schema+"."+index.Index)
	}
	return names
}

func lockTable(t *testing.T, store *Store, table, mode string) (commit func() error) {
	t.Helper()
	ctx := context.Background()
	holder := connectForTest(t, ctx, store)
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	var committed error
	commit = func() error {
		once.Do(func() { committed = tx.Commit(context.Background()) })
		return committed
	}
	t.Cleanup(func() { _ = commit() })
	if _, err := tx.Exec(ctx, "lock table "+table+" in "+mode+" mode"); err != nil {
		t.Fatalf("lock %s in %s mode: %v", table, mode, err)
	}
	return commit
}

func waitForBuild(t *testing.T, store *Store, table, phase string) int32 {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("a build of %s in the phase %q", table, phase), func() (int32, bool) {
		var pid int32
		err := store.Pool.QueryRow(context.Background(), `select pid from pg_stat_progress_create_index
			where relid = to_regclass($1) and starts_with(phase, $2)
			  and datid = (select oid from pg_database where datname = current_database())
			order by pid limit 1`, table, phase).Scan(&pid)
		return pid, err == nil
	})
}

func fillScanned(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), "create table scanned (id integer); insert into scanned select generate_series(1, 60000)"); err != nil {
		t.Fatalf("make scanned: %v", err)
	}
}

func startPartialScan(t *testing.T, store *Store, table, column string) (pid uint32, end func()) {
	t.Helper()
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `create or replace function ib_sleep_row(i integer) returns boolean
		language plpgsql immutable as $$ begin perform pg_sleep(0.005); return true; end $$`); err != nil {
		t.Fatalf("make ib_sleep_row: %v", err)
	}
	conn := connectForTest(t, ctx, store)
	if _, err := conn.Exec(ctx, "set statement_timeout = 0"); err != nil {
		t.Fatalf("lift the role's statement_timeout from the partial build of %s: %v", table, err)
	}
	pid = conn.PgConn().PID()
	done := startStatement(t, conn, store, "create index concurrently "+table+"_scan on "+table+" ("+column+") where ib_sleep_row("+column+")")
	if scanning := waitForBuild(t, store, table, "building index: scanning table"); scanning != int32(pid) {
		t.Fatalf("pid %d scans %s, want the partial build's pid %d", scanning, table, pid)
	}
	return pid, func() {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, "select pg_cancel_backend($1)", pid); err != nil {
			t.Fatalf("cancel the partial build of pid %d: %v", pid, err)
		}
		if err := testwait.Receive(t, "the cancelled partial build to return", done); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
			t.Fatalf("the cancelled partial build of pid %d returned %v, want SQLSTATE 57014", pid, err)
		}
	}
}

type owedBoundaryGate struct {
	mu      sync.Mutex
	match   func(pgx.TraceQueryStartData) bool
	hit     bool
	arrived chan struct{}
	resume  chan struct{}
	once    sync.Once
}

func newOwedBoundaryGate(match func(pgx.TraceQueryStartData) bool) *owedBoundaryGate {
	return &owedBoundaryGate{match: match, arrived: make(chan struct{}), resume: make(chan struct{})}
}

func (g *owedBoundaryGate) open() { g.once.Do(func() { close(g.resume) }) }

func (g *owedBoundaryGate) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	g.mu.Lock()
	hit := !g.hit && g.match(data)
	if hit {
		g.hit = true
	}
	g.mu.Unlock()
	if hit {
		close(g.arrived)
		select {
		case <-g.resume:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (*owedBoundaryGate) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func owedStoreAtBoundary(t *testing.T, database *Store, gate pgx.QueryTracer) *Store {
	t.Helper()
	store := storeWithPool(t, database.Pool.Config().ConnString(), func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = gate
	})
	store.migrations = database.migrations
	return store
}

func holdKey(t *testing.T, store *Store, key int64, shared bool) (free func()) {
	t.Helper()
	ctx := context.Background()
	conn := connectForTest(t, ctx, store)
	lock, unlock := "pg_advisory_lock", "pg_advisory_unlock"
	if shared {
		lock, unlock = lock+"_shared", unlock+"_shared"
	}
	if _, err := conn.Exec(ctx, "select "+lock+"($1)", key); err != nil {
		t.Fatalf("take the advisory key %#x: %v", key, err)
	}
	return func() {
		t.Helper()
		var freed bool
		if err := conn.QueryRow(ctx, "select "+unlock+"($1)", key).Scan(&freed); err != nil || !freed {
			t.Fatalf("free the advisory key %#x: %t, %v", key, freed, err)
		}
	}
}

package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const (
	builtInTheStep  = "dispatch: built an index in the step"
	owedByItsSize   = "dispatch: recorded an index build on a large table as owed; the background job builds it"
	owedByTheBudget = "dispatch: the step's index build budget is spent; recorded the index build as owed"
	owedByALeftover = "dispatch: recorded an index build as owed: an invalid index of its name stands; the background job drops it and builds it"
)

func markedBuildText(index, on string) []byte {
	return []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists " + index + " on " + on + ";")
}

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

func connectAs(t *testing.T, store *Store, application string) *pgx.Conn {
	t.Helper()
	config := store.Pool.Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = application
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("connect as %s: %v", application, err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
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

type runKeyLock struct {
	PID     int32
	Mode    string
	Granted bool
	State   string
}

func runKeyLocks(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) ([]runKeyLock, error) {
	rows, err := q.Query(ctx, "select pid, mode, granted, coalesce((select a.state from pg_stat_activity a where a.pid = pg_locks.pid), '') "+migrationKeyRows+" order by pid", MigrationRunLockKey)
	if err != nil {
		return nil, fmt.Errorf("read the migration run key's locks: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[runKeyLock])
}

type declaration struct {
	Version          int64
	Schema           string
	Table            string
	Index            string
	OwedSinceApplied bool
}

func declarations(t *testing.T, store *Store) []declaration {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `select d.version, d.schema, d.table_name, d.index_name,
			coalesce(d.owed_since = (select m.applied_at from schema_migrations m where m.version = d.version), false)
		from index_build_declarations d order by d.index_name`)
	if err != nil {
		t.Fatalf("read index_build_declarations: %v", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[declaration])
	if err != nil {
		t.Fatalf("read index_build_declarations: %v", err)
	}
	return found
}

func stepLine(t *testing.T, record slog.Record, migration, index, table string) {
	t.Helper()
	if got := loggedAttr(t, record, "migration").String(); !strings.HasPrefix(got, migration) {
		t.Errorf("the line %q names the migration %q; want %s", record.Message, got, migration)
	}
	if got := loggedAttr(t, record, "index").String(); got != index {
		t.Errorf("the line %q names the index %q; want %q", record.Message, got, index)
	}
	if got := loggedAttr(t, record, "table").String(); got != table {
		t.Errorf("the line %q names the table %q; want %q", record.Message, got, table)
	}
}

// A marked build of a table above the store's bound is recorded as owed and not built: Migrate
// returns within 2 s though H, a transaction that holds a snapshot older than the run, would hold
// a concurrent build of things for as long as it stays open; the version is recorded with no valid
// index of its name; the step logs one line naming the index and its table, with the table's size
// and the bound; and index_build_declarations holds the build's row, owed since its version's
// applied_at. The database's schema_migrations stood before the run without
// index_build_declarations, as an earlier runner left it, and the run's preparation creates that
// table too. The control is the runner before the size split, which builds things_kind and waits
// for H until the test's bound ends the run.
func TestTheStepRecordsAMarkedBuildOnALargeTableWithoutBuildingIt(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the step's line, and it holds Migrate to 2 s of wall time.
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	store, _ := openStepTestStore(t, WithLargeTableBytes(1))
	set := fstest.MapFS{
		"migrations/0001_things.up.sql":      {Data: []byte("create table things (id integer, kind text); insert into things select i, 'kind ' || i % 7 from generate_series(1, 100) i")},
		"migrations/0002_things_kind.up.sql": {Data: markedBuildText("things_kind", "things (kind)")},
	}
	if err := store.migrate(ctx, fstest.MapFS{"migrations/0001_things.up.sql": set["migrations/0001_things.up.sql"]}); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, "drop table if exists index_build_declarations"); err != nil {
		t.Fatalf("leave schema_migrations as an earlier runner left it: %v", err)
	}
	holdSnapshot(t, store)
	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	started := time.Now()
	err := store.migrate(bounded, set)
	took := time.Since(started)
	if err != nil {
		t.Fatalf("migrate the large table's marked build = %v after %v, want nil", err, took)
	}
	if took >= 2*time.Second {
		t.Errorf("migrate of the large table's marked build returned after %v, want within 2s: it waited for the build", took)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2}) {
		t.Errorf("schema_migrations records %v, want [1 2]", got)
	}
	if oid, valid, found := indexValidity(t, store, "things_kind"); found && valid {
		t.Errorf("things_kind is a valid index (oid %d) after the run, want none: the step built it", oid)
	}
	lines := loggedLines(records, owedByItsSize)
	if len(lines) != 1 {
		t.Fatalf("the run logged %d lines reading %q, want one", len(lines), owedByItsSize)
	}
	stepLine(t, lines[0], "0002_things_kind", "public.things_kind", "public.things")
	if got := loggedAttr(t, lines[0], "table_bytes").Int64(); got <= 1 {
		t.Errorf("the line names table_bytes %d, want things' size, above the bound of 1", got)
	}
	if got := loggedAttr(t, lines[0], "limit_bytes").Int64(); got != 1 {
		t.Errorf("the line names limit_bytes %d, want the store's bound, 1", got)
	}
	want := []declaration{{Version: 2, Schema: "public", Table: "things", Index: "things_kind", OwedSinceApplied: true}}
	if got := declarations(t, store); !slices.Equal(got, want) {
		t.Errorf("index_build_declarations holds %+v, want %+v", got, want)
	}
}

// A marked build of a table at or below the default bound is built in the step, and the step logs
// its built line, naming the index, its table and the time it took. Its row is declared too. The
// control is the runner before the change, which builds the index and logs no line.
func TestTheStepBuildsAMarkedBuildOnASmallTable(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the step's line.
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	store, _ := openStepTestStore(t)
	set := fstest.MapFS{
		"migrations/0001_things.up.sql":      thingsBase["migrations/0001_things.up.sql"],
		"migrations/0002_things_kind.up.sql": {Data: markedBuildText("things_kind", "things (kind)")},
	}
	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("migrate the small table's marked build: %v", err)
	}
	if _, valid, found := indexValidity(t, store, "things_kind"); !found || !valid {
		t.Errorf("things_kind found %t, valid %t after the run; want a valid index", found, valid)
	}
	lines := loggedLines(records, builtInTheStep)
	if len(lines) != 1 {
		t.Fatalf("the run logged %d lines reading %q, want one", len(lines), builtInTheStep)
	}
	stepLine(t, lines[0], "0002_things_kind", "public.things_kind", "public.things")
	if took := loggedAttr(t, lines[0], "took").Duration(); took <= 0 {
		t.Errorf("the built line names took %v, want the build's time", took)
	}
	want := []declaration{{Version: 2, Schema: "public", Table: "things", Index: "things_kind", OwedSinceApplied: true}}
	if got := declarations(t, store); !slices.Equal(got, want) {
		t.Errorf("index_build_declarations holds %+v, want %+v", got, want)
	}
}

// A run whose budget ends on its last migration, a small marked build that H holds in its wait
// for older snapshots, records that build as owed and returns nil, and frees MigrationRunLockKey
// before it returns. The control is the runner before the budget, which waits for H until the
// test's bound ends the run.
func TestTheBudgetEndingOnTheLastMigrationFreesTheRunKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := openStepTestStore(t)
	store.budget = time.Second
	set := fstest.MapFS{
		"migrations/0001_things.up.sql":      thingsBase["migrations/0001_things.up.sql"],
		"migrations/0002_things_kind.up.sql": {Data: markedBuildText("things_kind", "things (kind)")},
	}
	if err := store.migrate(ctx, fstest.MapFS{"migrations/0001_things.up.sql": set["migrations/0001_things.up.sql"]}); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	holdSnapshot(t, store)
	bounded, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := store.migrate(bounded, set); err != nil {
		t.Fatalf("migrate the stalled build under a budget of 1s = %v, want nil", err)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2}) {
		t.Errorf("schema_migrations records %v, want [1 2]", got)
	}
	if oid, valid, found := indexValidity(t, store, "things_kind"); found && valid {
		t.Errorf("things_kind is a valid index (oid %d), want it owed", oid)
	}
	if got := declarations(t, store); len(got) != 1 || got[0].Index != "things_kind" {
		t.Errorf("index_build_declarations holds %+v, want things_kind's row", got)
	}
	held, err := runKeyLocks(ctx, store.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(held) > 0 {
		t.Errorf("once migrate returned, MigrationRunLockKey is still held: %+v", held)
	}
}

// The small builds of one run share one budget: the first waits for H, which stays open through
// the run, until the budget's end, and is cancelled there and recorded as owed, and the two after
// it are recorded as owed at once, so Migrate returns at least 3 s and less than 6 s after it
// starts with no index valid. A second run, once H has committed, has a budget of its own and
// builds a fourth small table's marked build. The control is a runner that gives each build a
// budget of its own, whose run takes at least 9 s.
func TestTheStepsSmallBuildsShareOneBudget(t *testing.T) {
	// Not parallel: it holds Migrate to a span of wall time, at least 3 s and less than 6 s.
	ctx := context.Background()
	store, _ := openStepTestStore(t)
	store.budget = 3 * time.Second
	tables := fstest.MapFS{"migrations/0001_tables.up.sql": {Data: []byte("create table t1 (k integer); create table t2 (k integer); create table t3 (k integer); create table t4 (k integer)")}}
	if err := store.migrate(ctx, tables); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	set := fstest.MapFS{
		"migrations/0001_tables.up.sql": tables["migrations/0001_tables.up.sql"],
		"migrations/0002_t1_k.up.sql":   {Data: markedBuildText("t1_k", "t1 (k)")},
		"migrations/0003_t2_k.up.sql":   {Data: markedBuildText("t2_k", "t2 (k)")},
		"migrations/0004_t3_k.up.sql":   {Data: markedBuildText("t3_k", "t3 (k)")},
	}
	end, _ := holdSnapshot(t, store)
	bounded, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	started := time.Now()
	err := store.migrate(bounded, set)
	took := time.Since(started)
	if err != nil {
		t.Fatalf("migrate three small builds under one budget of 3s = %v after %v, want nil", err, took)
	}
	if took < 3*time.Second || took >= 6*time.Second {
		t.Errorf("migrate of three stalled small builds returned after %v, want at least the budget, 3s, and less than 6s", took)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2, 3, 4}) {
		t.Errorf("schema_migrations records %v, want [1 2 3 4]", got)
	}
	for _, index := range []string{"t1_k", "t2_k", "t3_k"} {
		if oid, valid, found := indexValidity(t, store, index); found && valid {
			t.Errorf("%s is a valid index (oid %d), want it owed", index, oid)
		}
	}
	if err := end(); err != nil {
		t.Fatalf("commit H: %v", err)
	}
	set["migrations/0005_t4_k.up.sql"] = &fstest.MapFile{Data: markedBuildText("t4_k", "t4 (k)")}
	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("migrate the fourth small build once H has committed: %v", err)
	}
	if _, valid, found := indexValidity(t, store, "t4_k"); !found || !valid {
		t.Errorf("t4_k found %t, valid %t; want a valid index, built within the second run's own budget", found, valid)
	}
}

// A store opened without WithIndexBuildBudget builds each small marked build in the step, however
// long it waits: three builds wait for H, which commits 4 s after the run starts, and Migrate
// returns after that commit with all three valid. The control is a runner that gives every store
// a budget shorter than 4 s, which records the three as owed.
func TestAStoreWithoutTheBudgetBuildsEverySmallBuildInTheStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := openStepTestStore(t)
	tables := fstest.MapFS{"migrations/0001_tables.up.sql": {Data: []byte("create table t1 (k integer); create table t2 (k integer); create table t3 (k integer)")}}
	if err := store.migrate(ctx, tables); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	set := fstest.MapFS{
		"migrations/0001_tables.up.sql": tables["migrations/0001_tables.up.sql"],
		"migrations/0002_t1_k.up.sql":   {Data: markedBuildText("t1_k", "t1 (k)")},
		"migrations/0003_t2_k.up.sql":   {Data: markedBuildText("t2_k", "t2 (k)")},
		"migrations/0004_t3_k.up.sql":   {Data: markedBuildText("t3_k", "t3 (k)")},
	}
	end, _ := holdSnapshot(t, store)
	bounded, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	started := time.Now()
	committed := make(chan error, 1)
	commit := time.AfterFunc(4*time.Second, func() { committed <- end() })
	defer commit.Stop()
	if err := store.migrate(bounded, set); err != nil {
		t.Fatalf("migrate three small builds with no budget = %v, want nil", err)
	}
	if took := time.Since(started); took < 4*time.Second {
		t.Errorf("migrate returned %v after it started, before H committed at 4s: the builds did not wait for it", took)
	}
	if err := testwait.Receive(t, "H's commit", committed); err != nil {
		t.Fatalf("commit H: %v", err)
	}
	for _, index := range []string{"t1_k", "t2_k", "t3_k"} {
		if _, valid, found := indexValidity(t, store, index); !found || !valid {
			t.Errorf("%s found %t, valid %t; want a valid index", index, found, valid)
		}
	}
}

// A small build that waits for the background job's build cancels nothing: S, a session of the
// job's application_name, builds a partial index of t, held in its table scan by a predicate that
// sleeps for each row, and the run's marked partial build of the empty table u waits for S's
// snapshot at a virtualxid, which pg_blocking_pids ties to S. The lock watch cancels a session of
// the job's application only at a relation lock, so u's build spends the budget, 2 s, and is
// recorded as owed, Migrate returns nil no sooner, and S still runs its build in the same backend.
// The control is a watch that cancels the job's session at any wait, which ends S.
func TestASmallBuildBehindAJobsPartialBuildSpendsTheBudgetAndCancelsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := openStepTestStore(t)
	store.budget = 2 * time.Second
	tables := fstest.MapFS{"migrations/0001_tables.up.sql": {Data: []byte(`
		create function ib_sleep_row(i integer) returns boolean language plpgsql immutable as $$ begin perform pg_sleep(0.005); return true; end $$;
		create table t (id integer); insert into t select generate_series(1, 4000);
		create table u (id integer)`)}}
	if err := store.migrate(ctx, tables); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	job := connectAs(t, store, IndexBuildApplication)
	jobPID := job.PgConn().PID()
	built := startStatement(t, job, store, "create index concurrently t_job on t (id) where ib_sleep_row(id)")
	const scanning = "building index: scanning table"
	testwait.Until(t, "S's build to scan t", func() (struct{}, bool) {
		var phase string
		err := store.Pool.QueryRow(ctx, `select phase from pg_stat_progress_create_index
			where pid = $1 and datid = (select oid from pg_database where datname = current_database())`, jobPID).Scan(&phase)
		return struct{}{}, err == nil && phase == scanning
	})
	set := fstest.MapFS{
		"migrations/0001_tables.up.sql": tables["migrations/0001_tables.up.sql"],
		"migrations/0002_u_k.up.sql":    {Data: markedBuildText("u_k", "u (id) where id > 0")},
	}
	bounded, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	migrated := make(chan error, 1)
	started := time.Now()
	go func() { migrated <- store.migrate(bounded, set) }()
	testwait.Until(t, "u's build to wait at a virtualxid that S holds", func() (struct{}, bool) {
		var waits bool
		err := store.Pool.QueryRow(ctx, `select exists (
				select from pg_stat_progress_create_index p join pg_stat_activity a on a.pid = p.pid
				where p.relid = to_regclass('u') and p.datid = (select oid from pg_database where datname = current_database())
					and a.`+lockwaittest.WaitingOn("virtualxid")+` and $1::int = any(pg_blocking_pids(p.pid)))`, jobPID).Scan(&waits)
		return struct{}{}, err == nil && waits
	})
	err := testwait.Receive(t, "migrate of u's build to return", migrated)
	took := time.Since(started)
	if err != nil {
		t.Fatalf("migrate of u's build behind S = %v, want nil", err)
	}
	if took < 2*time.Second {
		t.Errorf("migrate of u's build returned after %v, want at least the budget, 2s", took)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2}) {
		t.Errorf("schema_migrations records %v, want [1 2]", got)
	}
	if oid, valid, found := indexValidity(t, store, "u_k"); found && valid {
		t.Errorf("u_k is a valid index (oid %d), want it owed", oid)
	}
	select {
	case err := <-built:
		t.Fatalf("S's build ended while the run waited for it: %v", err)
	default:
	}
	var state, phase string
	if err := store.Pool.QueryRow(ctx, `select a.state, p.phase from pg_stat_activity a join pg_stat_progress_create_index p on p.pid = a.pid
		where a.pid = $1 and a.datid = (select oid from pg_database where datname = current_database())`, jobPID).Scan(&state, &phase); err != nil {
		t.Fatalf("read S once migrate returned: %v", err)
	}
	if state != "active" || phase != scanning {
		t.Errorf("S (pid %d) is %s in %q once migrate returned, want still active in %q", jobPID, state, phase, scanning)
	}
}

// The statement_timeout the step sets ends a small build that no lock holds: one marked partial
// build whose predicate sleeps about 5 ms for each of 1,000 rows, a scan of about 5 s, under a
// budget of 2 s, with no older snapshot and no lock held. No lock wait meets the build's
// lock_timeout, so only the session's statement_timeout, which the step sets to the budget's
// remainder right before the statement, ends the scan, and the runner reads its 57014 as the
// budget's end: Migrate returns nil within 4 s with the version recorded and the index not valid.
// The control is a runner that leaves the build's statement_timeout at 0, which returns only after
// the scan with the index valid.
func TestTheBudgetsStatementTimeoutEndsASmallBuildInItsTableScan(t *testing.T) {
	// Not parallel: it holds Migrate to 4 s of wall time.
	ctx := context.Background()
	store, _ := openStepTestStore(t)
	store.budget = 2 * time.Second
	if err := store.migrate(ctx, fstest.MapFS{"migrations/0001_things.up.sql": slowScanSet["migrations/0001_things.up.sql"]}); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	started := time.Now()
	err := store.migrate(bounded, slowScanSet)
	took := time.Since(started)
	if err != nil {
		t.Fatalf("migrate the slow scan under a budget of 2s = %v after %v, want nil", err, took)
	}
	if took >= 4*time.Second {
		t.Errorf("migrate of the slow scan returned after %v, want within 4s: the budget's statement_timeout did not end the scan", took)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2}) {
		t.Errorf("schema_migrations records %v, want [1 2]", got)
	}
	if oid, valid, found := indexValidity(t, store, "things_slow"); found && valid {
		t.Errorf("things_slow is a valid index (oid %d), want it owed", oid)
	}
}

var slowScanSet = fstest.MapFS{
	"migrations/0001_things.up.sql": {Data: []byte(`
		create function ib_sleep_row(i integer) returns boolean language plpgsql immutable as $$ begin perform pg_sleep(0.005); return true; end $$;
		create table things (id integer); insert into things select generate_series(1, 1000)`)},
	"migrations/0002_things_slow.up.sql": {Data: markedBuildText("things_slow", "things (id) where ib_sleep_row(id)")},
}

// A small build whose budget ends while the runner sets its session up is never started: one
// marked partial build whose predicate sleeps about 5 ms for each of 1,000 rows, a scan of about
// 5 s, under a budget of 1 µs, so the run has a remainder above zero when the build's turn comes
// and none once the runner has read and set the session and looked for a leftover. Right before
// the statement the step reads a remainder below indexBuildBudgetFloor, sends no build and records
// it as owed: Migrate returns nil within 2 s with the version recorded, no index of the build's
// name, and one budget line naming the migration, the index and its table. The control is the
// budget's one-shot timer, whose cancel fires during that setup, before the build has a progress
// row, and cancels nothing, so the scan runs to its end and the index is valid.
func TestASmallBuildWhoseBudgetEndsInItsSetupIsOwedUnstarted(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the step's lines, and it holds Migrate to 2 s of wall time.
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	store, _ := openStepTestStore(t)
	store.budget = time.Microsecond
	if err := store.migrate(ctx, fstest.MapFS{"migrations/0001_things.up.sql": slowScanSet["migrations/0001_things.up.sql"]}); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	started := time.Now()
	err := store.migrate(bounded, slowScanSet)
	took := time.Since(started)
	if err != nil {
		t.Fatalf("migrate the slow scan under a budget of 1µs = %v after %v, want nil", err, took)
	}
	if took >= 2*time.Second {
		t.Errorf("migrate of the slow scan returned after %v, want within 2s: the build ran though the budget ended before its statement", took)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2}) {
		t.Errorf("schema_migrations records %v, want [1 2]", got)
	}
	if oid, valid, found := indexValidity(t, store, "things_slow"); found {
		t.Errorf("things_slow stands (oid %d, valid %t), want no index of that name: the step started no build once its budget had ended", oid, valid)
	}
	lines := loggedLines(records, owedByTheBudget)
	if len(lines) != 1 {
		t.Fatalf("the run logged %d lines reading %q, want one", len(lines), owedByTheBudget)
	}
	stepLine(t, lines[0], "0002_things_slow", "public.things_slow", "public.things")
}

// A small build that waits for its table's lock when the budget ends, and then scans past it, is
// ended at the budget's end: H holds things in share mode, so the marked partial build of things,
// whose predicate sleeps about 5 ms for each of 1,000 rows, waits for H's lock before it lists
// itself in pg_stat_progress_create_index. Once it waits there, the store's clock moves past the
// budget of 3 s, and H commits a second later, so the build's scan of about 5 s starts with less
// than 2 s of the budget left. The statement_timeout the step set to the budget right before the
// statement ends the scan: Migrate returns nil within 5 s with the version recorded, the index not
// valid and one budget line naming the migration, the index and its table. The control is the
// budget's one-shot timer, which fires when the store's clock passes the budget, finds no progress
// row and cancels nothing, so the build scans to its end and the index is valid after about 6 s.
func TestASmallBuildThatWaitedForItsTableLockIsEndedAtTheBudgetsEnd(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the step's lines, and it holds Migrate to 5 s of wall time.
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	store, _ := openStepTestStore(t)
	store.budget = 3 * time.Second
	if err := store.migrate(ctx, fstest.MapFS{"migrations/0001_things.up.sql": slowScanSet["migrations/0001_things.up.sql"]}); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	fake := clocktest.New(time.Unix(0, 0).UTC())
	store.locking.Clock = fake
	holder := connectForTest(t, ctx, store)
	h, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	var committed error
	commit := func() error {
		once.Do(func() { committed = h.Commit(context.Background()) })
		return committed
	}
	t.Cleanup(func() { _ = commit() })
	if _, err := h.Exec(ctx, "lock table things in share mode"); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	migrated := make(chan error, 1)
	started := time.Now()
	go func() { migrated <- store.migrate(bounded, slowScanSet) }()
	testwait.UntilBeforeAnswer(t, "the build of things_slow to wait for H's lock on things", "migrate", migrated, func() (struct{}, bool) {
		var waits bool
		err := store.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity a
			where a.datname = current_database() and a.`+lockwaittest.WaitingOn("relation")+` and $1::int = any(pg_blocking_pids(a.pid)))`,
			holder.PgConn().PID()).Scan(&waits)
		return struct{}{}, err == nil && waits
	})
	fake.Advance(4 * time.Second)
	ended := make(chan error, 1)
	commitTimer := time.AfterFunc(time.Second, func() { ended <- commit() })
	defer commitTimer.Stop()
	err = testwait.Receive(t, "migrate of things_slow's build to return", migrated)
	took := time.Since(started)
	if err != nil {
		t.Fatalf("migrate the build behind H under a budget of 3s = %v after %v, want nil", err, took)
	}
	if took >= 5*time.Second {
		t.Errorf("migrate of the build behind H returned after %v, want within 5s: the build ran on past the budget's end", took)
	}
	if err := testwait.Receive(t, "H's commit", ended); err != nil {
		t.Fatalf("commit H: %v", err)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2}) {
		t.Errorf("schema_migrations records %v, want [1 2]", got)
	}
	if oid, valid, found := indexValidity(t, store, "things_slow"); found && valid {
		t.Errorf("things_slow is a valid index (oid %d), want it owed", oid)
	}
	lines := loggedLines(records, owedByTheBudget)
	if len(lines) != 1 {
		t.Fatalf("the run logged %d lines reading %q, want one", len(lines), owedByTheBudget)
	}
	stepLine(t, lines[0], "0002_things_slow", "public.things_slow", "public.things")
}

//nolint:paralleltest // logtest.SetDefault swaps the process logger, and concurrent load can break the five-second bound.
func TestASmallBuildStillWaitingForItsTableLockAtTheBudgetsEndIsOwed(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	store, _ := openStepTestStore(t)
	store.budget = 3 * time.Second
	if err := store.migrate(ctx, fstest.MapFS{"migrations/0001_things.up.sql": slowScanSet["migrations/0001_things.up.sql"]}); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	holder := connectForTest(t, ctx, store)
	h, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Commit(context.Background()) })
	if _, err := h.Exec(ctx, "lock table things in share mode"); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	migrated := make(chan error, 1)
	started := time.Now()
	go func() { migrated <- store.migrate(bounded, slowScanSet) }()
	err = testwait.Receive(t, "migrate of things_slow's build behind H to return", migrated)
	took := time.Since(started)
	if err != nil {
		t.Fatalf("migrate the build behind H under a budget of 3s = %v after %v, want nil", err, took)
	}
	if took >= 5*time.Second {
		t.Errorf("migrate of the build behind H returned after %v, want within 5s: the build waited on past the budget's end", took)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2}) {
		t.Errorf("schema_migrations records %v, want [1 2]", got)
	}
	if oid, valid, found := indexValidity(t, store, "things_slow"); found && valid {
		t.Errorf("things_slow is a valid index (oid %d), want it owed", oid)
	}
	lines := loggedLines(records, owedByTheBudget)
	if len(lines) != 1 {
		t.Fatalf("the run logged %d lines reading %q, want one", len(lines), owedByTheBudget)
	}
	stepLine(t, lines[0], "0002_things_slow", "public.things_slow", "public.things")
}

func leftoverDatabase(t *testing.T, opts ...OpenOption) (*Store, uint32, func() error) {
	t.Helper()
	ctx := context.Background()
	store, _ := openStepTestStore(t, opts...)
	if err := store.migrate(ctx, fstest.MapFS{"migrations/0001_tables.up.sql": {Data: []byte("create table a (k integer); create table b (k integer)")}}); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	endSnapshot, _ := holdSnapshot(t, store)
	builder := connectForTest(t, ctx, store)
	builderPID := builder.PgConn().PID()
	built := startStatement(t, builder, store, "create index concurrently a_k on a (k)")
	leftover := waitForInvalidIndex(t, store, "a_k")
	if _, err := store.Pool.Exec(ctx, "select pg_cancel_backend($1)", builderPID); err != nil {
		t.Fatalf("cancel the build of a_k: %v", err)
	}
	if err := testwait.Receive(t, "the cancelled build of a_k to return", built); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the cancelled build of a_k returned %v, want SQLSTATE 57014", err)
	}
	if err := endSnapshot(); err != nil {
		t.Fatalf("commit the snapshot that held the build of a_k: %v", err)
	}
	if _, valid, found := indexValidity(t, store, "a_k"); !found || valid {
		t.Fatalf("a_k found %t, valid %t once its build was cancelled; want an INVALID leftover", found, valid)
	}
	holder := connectForTest(t, ctx, store)
	h, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	var committed error
	commit := func() error {
		once.Do(func() { committed = h.Commit(context.Background()) })
		return committed
	}
	t.Cleanup(func() { _ = commit() })
	if _, err := h.Exec(ctx, "lock table a in share mode"); err != nil {
		t.Fatal(err)
	}
	var holdsSnapshot bool
	if err := store.Pool.QueryRow(ctx, "select backend_xmin is not null from pg_stat_activity where pid = $1", holder.PgConn().PID()).Scan(&holdsSnapshot); err != nil {
		t.Fatal(err)
	}
	if holdsSnapshot {
		t.Fatal("H holds a snapshot (backend_xmin is not null), want none, so that no concurrent build waits for it")
	}
	return store, leftover, commit
}

var leftoverSet = fstest.MapFS{
	"migrations/0001_tables.up.sql": {Data: []byte("create table a (k integer); create table b (k integer)")},
	"migrations/0002_a_k.up.sql":    {Data: markedBuildText("a_k", "a (k)")},
	"migrations/0003_b_k.up.sql":    {Data: markedBuildText("b_k", "b (k)")},
}

//nolint:paralleltest // logtest.SetDefault swaps the process logger, and concurrent load can break the two-second budget assertion.
func TestASmallBuildWithALeftoverIsOwedAtOnceUnderTheBudget(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()

	store, leftover, endHeldLock := leftoverDatabase(t)
	loaded, err := pgmigrate.LoadBuilt(leftoverSet, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	store.migrations = loaded
	store.budget = 2 * time.Second
	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	started := time.Now()
	err = store.Migrate(bounded)
	took := time.Since(started)
	if err != nil {
		t.Fatalf("migrate over the leftover under a budget of 2s = %v after %v, want nil", err, took)
	}
	if took >= 2*time.Second {
		t.Errorf("migrate over the leftover returned after %v, want within the budget, 2s", took)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2, 3}) {
		t.Errorf("schema_migrations records %v, want [1 2 3]", got)
	}
	if oid, valid, found := indexValidity(t, store, "a_k"); !found || valid || oid != leftover {
		t.Errorf("a_k is oid %d, valid %t, found %t; want the INVALID leftover %d still standing", oid, valid, found, leftover)
	}
	if _, valid, found := indexValidity(t, store, "b_k"); !found || !valid {
		t.Errorf("b_k found %t, valid %t; want a valid index, built within the budget the leftover left unspent", found, valid)
	}
	lines := loggedLines(records, owedByALeftover)
	if len(lines) != 1 {
		t.Fatalf("the run logged %d lines reading %q, want one", len(lines), owedByALeftover)
	}
	stepLine(t, lines[0], "0002_a_k", "public.a_k", "public.a")
	if spent := loggedLines(records, owedByTheBudget); len(spent) != 0 {
		t.Errorf("the run logged %d lines reading %q, want none: the leftover spent nothing of the budget", len(spent), owedByTheBudget)
	}
	if got, want := declarations(t, store), ([]declaration{
		{Version: 2, Schema: "public", Table: "a", Index: "a_k", OwedSinceApplied: true},
		{Version: 3, Schema: "public", Table: "b", Index: "b_k", OwedSinceApplied: true},
	}); !slices.Equal(got, want) {
		t.Errorf("index_build_declarations = %+v, want %+v", got, want)
	}
	if got := owedNames(t, store); !slices.Equal(got, []string{"public.a_k"}) {
		t.Errorf("OwedIndexes = %q, want [public.a_k]", got)
	}
	if got := declaredNames(t, store); !slices.Equal(got, []string{"public.a_k"}) {
		t.Errorf("DeclaredIndexes = %q, want [public.a_k]", got)
	}
	if drops := loggedLines(records, "pgmigrate: dropping an INVALID index of this migration's own name, then building it again"); len(drops) != 0 {
		t.Errorf("the budgeted run attempted %d leftover drops, want none", len(drops))
	}
	if err := endHeldLock(); err != nil {
		t.Fatalf("commit the transaction that held a: %v", err)
	}
	built, err := store.BuildOwedIndexes(ctx, nil, nil)
	if err != nil || !slices.Equal(built, []string{"public.a_k"}) {
		t.Fatalf("BuildOwedIndexes after the holder committed = %q, %v; want [public.a_k], nil", built, err)
	}
	if oid, valid, found := indexValidity(t, store, "a_k"); !found || !valid || oid == leftover {
		t.Errorf("after the job a_k is oid %d, valid %t, found %t; want a valid replacement for leftover %d", oid, valid, found, leftover)
	}
	if got := owedNames(t, store); len(got) != 0 {
		t.Errorf("OwedIndexes after the job = %q, want none", got)
	}

	plain, plainLeftover, commit := leftoverDatabase(t)
	plainBounded, plainCancel := context.WithTimeout(ctx, time.Minute)
	defer plainCancel()
	plainStarted := time.Now()
	committed := make(chan error, 1)
	timer := time.AfterFunc(time.Second, func() { committed <- commit() })
	defer timer.Stop()
	if err := plain.migrate(plainBounded, leftoverSet); err != nil {
		t.Fatalf("migrate over the leftover with no budget = %v, want nil", err)
	}
	if took := time.Since(plainStarted); took < time.Second {
		t.Errorf("migrate with no budget returned %v after it started, before H committed at 1s: the leftover's drop did not wait for its lock", took)
	}
	if err := testwait.Receive(t, "H's commit", committed); err != nil {
		t.Fatalf("commit H: %v", err)
	}
	if oid, valid, found := indexValidity(t, plain, "a_k"); !found || !valid || oid == plainLeftover {
		t.Errorf("with no budget a_k is oid %d, valid %t, found %t; want a valid index built in place of the leftover %d", oid, valid, found, plainLeftover)
	}
}

// A run's statement that waits for a relation lock the background job's build holds cancels that
// build: S, a session of the job's application_name, builds an index of t and waits for H's
// snapshot, holding SHARE UPDATE EXCLUSIVE on t, and the run's alter table t add column d int
// waits for it at its first lock. The run's lock watch gives way to S (pgmigrate.Locking.GiveWayTo,
// IndexBuildApplication on the run's Locking), so Migrate returns nil within 5 s and S's statement
// fails with 57014. The control is a run whose Locking gives way to nobody, whose first lock times
// out at each attempt behind S until the test's bound ends the run.
func TestAJobsBuildGivesWayToTheStepThatAltersItsTable(t *testing.T) {
	// Not parallel: it holds Migrate to 5 s of wall time.
	ctx := context.Background()
	store, _ := openStepTestStore(t)
	tables := fstest.MapFS{"migrations/0001_t.up.sql": {Data: []byte("create table t (id integer)")}}
	if err := store.migrate(ctx, tables); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	holdSnapshot(t, store)
	job := connectAs(t, store, IndexBuildApplication)
	built := startStatement(t, job, store, "create index concurrently t_job on t (id)")
	waitForInvalidIndex(t, store, "t_job")
	set := fstest.MapFS{
		"migrations/0001_t.up.sql": tables["migrations/0001_t.up.sql"],
		"migrations/0002_d.up.sql": {Data: []byte("alter table t add column d int")},
	}
	bounded, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	started := time.Now()
	err := store.migrate(bounded, set)
	took := time.Since(started)
	if err != nil {
		t.Fatalf("migrate of the alter behind S = %v after %v, want nil", err, took)
	}
	if took >= 5*time.Second {
		t.Errorf("migrate of the alter behind S returned after %v, want within 5s", took)
	}
	if err := testwait.Receive(t, "S's build to end", built); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Errorf("S's build returned %v, want SQLSTATE 57014: the run's watch cancels it", err)
	}
}

// A migration's lock taken with NOWAIT outside the statements the lock watch reads gives way to
// the background job too: S builds an index of document_blocks behind H's snapshot, holding SHARE
// UPDATE EXCLUSIVE on it, while the pending document block position migration, which locks
// document_blocks with NOWAIT before its statements (pgmigrate.Locking.LockTableGivingWay), adds a
// column to it. Where S carries the job's application_name, the run cancels S at the refused lock
// (pgmigrate.Locking.GiveWayOn) and applies the migration on its next attempt, within 5 s, and S's
// build fails with 57014. The control is the same build in a session of another application_name,
// which the run does not cancel: each attempt's lock is refused until the test's bound ends the
// run, and S still builds.
func TestAJobsBuildGivesWayToAMigrationsNowaitLock(t *testing.T) {
	// Not parallel: it holds Migrate to 5 s of wall time.
	for _, row := range giveWayRows {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			store, _ := openStepTestStore(t)
			tables := fstest.MapFS{"migrations/0001_document_blocks.up.sql": {Data: []byte("create table document_blocks (id integer)")}}
			if err := store.migrate(ctx, tables); err != nil {
				t.Fatalf("migrate through 0001: %v", err)
			}
			built := startBuildBehindSnapshot(t, store, row.application, "document_blocks_job", "document_blocks (id)")
			set := fstest.MapFS{
				"migrations/0001_document_blocks.up.sql":       tables["migrations/0001_document_blocks.up.sql"],
				"migrations/" + documentBlockPositionMigration: {Data: []byte("alter table document_blocks add column p int")},
			}
			bounded, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			started := time.Now()
			err := store.migrate(bounded, set)
			took := time.Since(started)
			checkGaveWay(t, row, "migrate of the position migration", err, took, built)
			if row.givesWay && took >= 5*time.Second {
				t.Errorf("migrate of the position migration beside S returned after %v, want within 5s", took)
			}
		})
	}
}

type giveWayRow struct {
	name, application string
	givesWay          bool
}

var giveWayRows = []giveWayRow{
	{name: "a build of the job's application gives way", application: IndexBuildApplication, givesWay: true},
	{name: "control: a build of another application keeps the table", application: "dispatch-test-other"},
}

// startBuildBehindSnapshot holds H's snapshot and has S, a session of application, build index on
// on behind it: once the index stands INVALID, S holds SHARE UPDATE EXCLUSIVE on its table until H
// lets the snapshot go. It answers the end of S's statement.
func startBuildBehindSnapshot(t *testing.T, store *Store, application, index, on string) <-chan error {
	t.Helper()
	holdSnapshot(t, store)
	builder := connectAs(t, store, application)
	built := startStatement(t, builder, store, "create index concurrently "+index+" on "+on)
	waitForInvalidIndex(t, store, index)
	return built
}

// checkGaveWay checks what of the run, which took took, answered beside S's build: where S is the
// job's, nil, and S's build ends with 57014; else an error, and S still builds.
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

// The run holds MigrationRunLockKey in shared mode, from before its guard reads to its last
// migration, on a connection outside every pool that idles while the migrations run: read on the
// last migration's own connection once its marked build has run, the key is held, granted, in
// ShareLock mode, by one session in state idle whose pid is neither that connection's nor any
// other of the store's pool; once Migrate returns, nobody holds it. Two runs on two stores of one
// database, each with migrations pending, each hold the key at once (each waits for the other to
// take it before it goes on), and both finish. The controls: a run that takes no key fails the
// first read; one that takes it on a connection of its pool fails the pid's; one that takes it
// exclusively fails the second store's run.
func TestTheRunHoldsTheRunKeyFromTheGuardToItsLastMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, databaseURL := openStepTestStore(t)
	set := fstest.MapFS{
		"migrations/0001_things.up.sql":      thingsBase["migrations/0001_things.up.sql"],
		"migrations/0002_things_kind.up.sql": {Data: markedBuildText("things_kind", "things (kind)")},
	}
	var during []runKeyLock
	var poolPIDs []uint32
	store.afterNonTransactionalStatement = func(ctx context.Context, conn *pgx.Conn) error {
		locks, err := runKeyLocks(ctx, conn)
		if err != nil {
			return err
		}
		during = locks
		poolPIDs = append(poolPIDs, conn.PgConn().PID())
		for _, idle := range store.Pool.pool.AcquireAllIdle(ctx) {
			poolPIDs = append(poolPIDs, idle.Conn().PgConn().PID())
			idle.Release()
		}
		return nil
	}
	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(during) != 1 || !during[0].Granted || during[0].Mode != "ShareLock" || during[0].State != "idle" {
		t.Fatalf("during the run's last migration MigrationRunLockKey's locks were %+v; want one granted ShareLock of an idle session", during)
	}
	if slices.Contains(poolPIDs, uint32(during[0].PID)) {
		t.Errorf("the session holding MigrationRunLockKey, pid %d, is a connection of the store's pool %v; want one outside every pool", during[0].PID, poolPIDs)
	}
	after, err := runKeyLocks(ctx, store.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) > 0 {
		t.Errorf("once migrate returned, MigrationRunLockKey is still held: %+v", after)
	}

	other, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open a second store on the database: %v", err)
	}
	withTestDeadline(t, other)
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the second store's pool to come back, so the pool closes", other.Pool.Close)
	})
	store.afterNonTransactionalStatement = nil
	both := fstest.MapFS{
		"migrations/0001_things.up.sql":      set["migrations/0001_things.up.sql"],
		"migrations/0002_things_kind.up.sql": set["migrations/0002_things_kind.up.sql"],
		"migrations/0003_things_id.up.sql":   {Data: markedBuildText("things_id", "things (id)")},
	}
	stores := []*Store{store, other}
	arrived := []chan struct{}{make(chan struct{}), make(chan struct{})}
	finished := []chan struct{}{make(chan struct{}), make(chan struct{})}
	for i, s := range stores {
		s.afterRunKey = func(context.Context) error {
			close(arrived[i])
			select {
			case <-arrived[1-i]:
				return nil
			case <-finished[1-i]:
				return errors.New("the other run ended before it held the run key")
			}
		}
	}
	results := make(chan error, len(stores))
	for i, s := range stores {
		go func() {
			err := s.migrate(ctx, both)
			close(finished[i])
			results <- err
		}()
	}
	for range stores {
		if err := testwait.Receive(t, "both runs to finish", results); err != nil {
			t.Errorf("a run beside another = %v, want nil", err)
		}
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2, 3}) {
		t.Errorf("schema_migrations records %v, want [1 2 3]", got)
	}
}

func versionBefore(t *testing.T, version int) int {
	t.Helper()
	embedded, err := embeddedMigrations()
	if err != nil {
		t.Fatalf("the embedded set: %v", err)
	}
	before := 0
	for _, migration := range embedded {
		if migration.Version < version {
			before = migration.Version
		}
	}
	return before
}

// The embeddings window's two marked builds are built in the step whatever embeddings' size while
// the transactional drops of their indexes, 20261124011837 and 20261124011838, are pending, since
// those drops name each index with no if exists: an empty database migrated to the version before
// 20261118011208, embeddings filled past a bound the test sets above every other table's size,
// and MigrateThrough(20261124011838) returns nil, with one built line for each of the two. The
// control is a runner with no such exception, which records both as owed by their size, so the
// drop of 20261124011837 fails on an index that does not exist.
func TestTheEmbeddingsWindowIndexesBuildInTheStepWhileTheirDropsArePending(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the step's lines.
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	store := openMigratedTestStore(t, versionBefore(t, 20261118011208))
	var largest int64
	if err := store.Pool.QueryRow(ctx, `select coalesce(max(pg_total_relation_size(c.oid)), 0) from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p') and c.relname <> 'embeddings'`).Scan(&largest); err != nil {
		t.Fatalf("read the largest table's size: %v", err)
	}
	store.largeTableBytes = 2*largest + 1<<20
	for batch := 0; ; batch++ {
		var bytes int64
		if err := store.Pool.QueryRow(ctx, "select pg_total_relation_size('embeddings')").Scan(&bytes); err != nil {
			t.Fatalf("read embeddings' size: %v", err)
		}
		if bytes > store.largeTableBytes {
			break
		}
		if _, err := store.Pool.Exec(ctx, `insert into embeddings (kind, id, text_snapshot, content_hash)
			select 'issue', 'IB-' || $1::int || '-' || i, repeat('window text ', 20), 'h' || i from generate_series(1, 5000) i`, batch); err != nil {
			t.Fatalf("fill embeddings: %v", err)
		}
	}
	if err := store.MigrateThrough(ctx, 20261124011838); err != nil {
		t.Fatalf("MigrateThrough(20261124011838) over a large embeddings = %v, want nil", err)
	}
	built := loggedLines(records, builtInTheStep)
	for _, prefix := range []string{"20261118011208_", "20261118011258_"} {
		count := 0
		for _, record := range built {
			if strings.HasPrefix(loggedAttr(t, record, "migration").String(), prefix) {
				count++
			}
		}
		if count != 1 {
			t.Errorf("the run logged %d built lines for %s, want one", count, prefix)
		}
	}
}

func TestTheOwableIndexesLeaveOutTheRetiredAndTheDroppedLater(t *testing.T) {
	t.Parallel()
	names := func(t *testing.T, store *Store) []string {
		t.Helper()
		owable, err := store.OwableIndexes()
		if err != nil {
			t.Fatalf("OwableIndexes: %v", err)
		}
		var names []string
		for _, index := range owable {
			names = append(names, index.Schema+"."+index.Index)
		}
		return names
	}
	embedded := names(t, &Store{})
	if !slices.Contains(embedded, "public.graph_tuples_current_in") {
		t.Errorf("the embedded set's owable indexes %v do not hold public.graph_tuples_current_in", embedded)
	}
	for _, dropped := range []string{"issues_in_flight", "delivery_run_jobs_failed", "embeddings_window_embedded", "embeddings_window_unembedded"} {
		if slices.Contains(embedded, "public."+dropped) {
			t.Errorf("the embedded set's owable indexes hold public.%s, whose index a later migration drops", dropped)
		}
	}
	var graph OwableIndex
	owable, err := (&Store{}).OwableIndexes()
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range owable {
		if index.Index == "graph_tuples_current_in" {
			graph = index
		}
	}
	if graph.Table != "graph_tuples" || graph.Version != 20261220000107 || !strings.HasPrefix(graph.Migration, "20261220000107_") || graph.Unique {
		t.Errorf("graph_tuples_current_in reads as %+v, want its table graph_tuples, its version 20261220000107 and its migration's name, not unique", graph)
	}

	listed, _ := openStepTestStore(t,
		WithExtraMigrations(fstest.MapFS{"29991231000003_retired_cosine.up.sql": {Data: markedBuildText("embeddings_cosine", "embeddings using hnsw (embedding vector_cosine_ops) where embedding is not null")}}),
		WithNoLongerOwedIndexes("public.graph_tuples_current_in"))
	held := names(t, listed)
	for _, left := range []string{"public.graph_tuples_current_in", "public.embeddings_cosine"} {
		if slices.Contains(held, left) {
			t.Errorf("the owable indexes of a store whose set retires embeddings_cosine and lists graph_tuples_current_in as no longer owed hold %s", left)
		}
	}
	if len(held) != len(embedded)-1 {
		t.Errorf("that store owes %d indexes, want the embedded set's %d less graph_tuples_current_in", len(held), len(embedded))
	}
	for _, row := range []struct{ index, drop string }{
		{index: "ib_spelled", drop: "DROP INDEX IF EXISTS IB_SPELLED"},
		{index: "ib_spelled", drop: `drop index if exists "ib_spelled"`},
		{index: "ib_spelled", drop: `drop index if exists U&"ib\005Fspelled"`},
		{index: "ib_spelled", drop: "drop /* the build of an earlier release */ index if exists ib_spelled"},
		{index: `ib"quoted`, drop: `drop index if exists "ib""quoted"`},
		{index: `Ib"Quoted`, drop: `drop index if exists "Ib""Quoted"`},
		{index: `ib"quoted`, drop: `drop index if exists "public"."ib""quoted"`},
		{index: `ib"quoted`, drop: `drop index if exists ib_other, "ib""quoted"`},
		{index: "ib_spelled", drop: "do $$ begin execute format('dr'\n'op index ib_spelled'); end $$"},
		{index: "ib_spelled", drop: "do $$ begin execute format('drop index ib_'\n'spelled'); end $$"},
		{index: "ib_spelled", drop: "do 'begin drop index ib_spelled; end'"},
		{index: "ib_spelled", drop: "do 'begin dr'\n'op index ib_spelled; end'"},
		{index: "ib_spelled", drop: `do 'begin drop index U&"ib\005Fspelled"; end'`},
		{index: "ib_spelled", drop: "do $$ begin execute format('dr'\n-- 'a continued literal'\n'op index ib_'\n'spelled'); end $$"},
	} {
		set, err := extendedMigrations(fstest.MapFS{
			"29991231000004_spelled.up.sql": {Data: markedBuildText(pgx.Identifier{row.index}.Sanitize(), "issues (title)")},
			"29991231000005_owed.up.sql":    {Data: markedBuildText(`"ib""quoted_other"`, "issues (title)")},
			"29991231000006_drop.up.sql":    {Data: []byte(row.drop)},
			"29991231000007_other.up.sql":   {Data: []byte("drop index if exists ib_spelled_other")},
		})
		if err != nil {
			t.Fatal(err)
		}
		store := &Store{migrations: set}
		held := names(t, store)
		if slices.Contains(held, "public."+row.index) {
			t.Errorf("the owable indexes of a set that drops %q later as %q hold that index", row.index, row.drop)
		}
		if !slices.Contains(held, `public.ib"quoted_other`) {
			t.Errorf("the owable indexes of a set that drops %q later as %q do not hold public.ib\"quoted_other", row.index, row.drop)
		}
		for _, migration := range set {
			if migration.Version != 29991231000004 && migration.Version != 29991231000005 {
				continue
			}
			want := migration.Version == 29991231000005
			if got := store.declares(context.Background(), set, migration); got != want {
				t.Errorf("a set that drops %q later as %q declares %s: %v, want %v", row.index, row.drop, migration.Name, got, want)
			}
		}
	}
	set, err := extendedMigrations(fstest.MapFS{
		"29991231000004_spelled.up.sql": {Data: markedBuildText("ib_spelled", "issues (title)")},
		"29991231000005_other.up.sql":   {Data: []byte("drop index if exists ib_spelled_other")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if held := names(t, &Store{migrations: set}); !slices.Contains(held, "public.ib_spelled") {
		t.Errorf("the owable indexes of a set that drops only ib_spelled_other later do not hold public.ib_spelled")
	}
}

// A database migrated from empty through the embedded set, with no transaction held open, so every
// marked build is built in the step, declares each marked build its set owes and none it drops:
// index_build_declarations holds graph_tuples_current_in's row and none for the four indexes later
// migrations drop. The control is a step that inserts a row for each marked build, which leaves
// those four rows here.
func TestAMigrationFromEmptyDeclaresNoIndexItsSetDrops(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	held := map[string]declaration{}
	for _, row := range declarations(t, store) {
		held[row.Index] = row
	}
	if row, ok := held["graph_tuples_current_in"]; !ok || row.Version != 20261220000107 || row.Schema != "public" || row.Table != "graph_tuples" || !row.OwedSinceApplied {
		t.Errorf("index_build_declarations holds %+v for graph_tuples_current_in (%t), want its version, schema, table, owed since its version's applied_at", row, ok)
	}
	for _, dropped := range []string{"embeddings_window_embedded", "embeddings_window_unembedded", "issues_in_flight", "delivery_run_jobs_failed"} {
		if row, ok := held[dropped]; ok {
			t.Errorf("index_build_declarations holds %+v, whose index a later migration of the set drops", row)
		}
	}
}

// A run fails, naming the holder, where a session holds MigrationRunLockKey exclusively, which no
// runner takes: its try in shared mode answers false, and the error names the holder's pid and
// application_name, and nothing applies. On a database with nothing pending the same Migrate takes
// no run key and returns nil. The control is a runner that takes no run key, which applies 0002.
func TestARunFailsNamingAnExclusiveHolderOfTheRunKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := openStepTestStore(t)
	applied := fstest.MapFS{"migrations/0001_things.up.sql": thingsBase["migrations/0001_things.up.sql"]}
	if err := store.migrate(ctx, applied); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	const application = "ib-run-key-holder"
	holder := connectAs(t, store, application)
	if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", MigrationRunLockKey); err != nil {
		t.Fatalf("hold MigrationRunLockKey exclusively: %v", err)
	}
	if err := store.migrate(ctx, applied); err != nil {
		t.Errorf("migrate with nothing pending beside an exclusive holder of the run key = %v, want nil", err)
	}
	pending := fstest.MapFS{
		"migrations/0001_things.up.sql":  applied["migrations/0001_things.up.sql"],
		"migrations/0002_refused.up.sql": {Data: []byte("create table refused (id integer)")},
	}
	err := store.migrate(ctx, pending)
	pid := fmt.Sprint(holder.PgConn().PID())
	if err == nil || !strings.Contains(err.Error(), pid) || !strings.Contains(err.Error(), application) {
		t.Fatalf("migrate beside an exclusive holder of the run key = %v, want an error naming its pid %s and %s", err, pid, application)
	}
	t.Logf("the refusal: %v", err)
	if left := existingTables(t, store, "refused"); len(left) > 0 {
		t.Errorf("the refused run created %v", left)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1}) {
		t.Errorf("schema_migrations records %v, want [1]", got)
	}
}

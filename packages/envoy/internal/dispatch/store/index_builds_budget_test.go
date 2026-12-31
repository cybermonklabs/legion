package store

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// A run whose budget ends on its last migration, a small marked build that H holds in its wait
// for older snapshots, records that build as owed and returns nil. The control is the runner
// before the budget, which waits for H until the test's bound ends the run.
func TestTheBudgetEndingOnTheLastMigrationRecordsItsBuildOwed(t *testing.T) {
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
}

// The small builds of one run share one budget: the first waits for H, which stays open through
// the run, until the budget's end, and is cancelled there and recorded as owed, and the two after
// it are recorded as owed at once, so Migrate returns at least 3 s and less than 6 s after it
// starts with no index valid. A second run, once H has committed, has a budget of its own and
// builds a fourth small table's marked build. The control is a runner that gives each build a
// budget of its own, whose run takes at least 9 s.
//
//nolint:paralleltest // it holds Migrate to a span of wall time, at least 3 s and less than 6 s.
func TestTheStepsSmallBuildsShareOneBudget(t *testing.T) {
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

func TestASmallBuildWhoseCallerLeavesIsNotRecorded(t *testing.T) {
	t.Parallel()
	store, _ := openStepTestStore(t)
	store.budget = time.Hour
	set := fstest.MapFS{"migrations/0001_tables.up.sql": {Data: []byte("create table t1 (k integer)")}}
	if err := store.migrate(t.Context(), set); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	set["migrations/0002_t1_k.up.sql"] = &fstest.MapFile{Data: markedBuildText("t1_k", "t1 (k)")}
	end, _ := holdSnapshot(t, store)
	caller, leave := context.WithCancel(t.Context())
	defer leave()
	migrated := make(chan error, 1)
	go func() { migrated <- store.migrate(caller, set) }()
	testwait.UntilBeforeAnswer(t, "the build to wait for the snapshot", "the migration", migrated, func() (int, bool) {
		var waiting int
		if err := store.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_progress_create_index
			where datname = current_database() and phase like 'waiting for%'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 1
	})
	leave()
	if err := testwait.Receive(t, "the migration to end with its caller", migrated); err == nil {
		t.Error("a migration whose caller left during its build answered no error")
	}
	if err := end(); err != nil {
		t.Fatalf("end the snapshot: %v", err)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1}) {
		t.Errorf("schema_migrations records %v, want [1]: nobody spent the build's budget", got)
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
// job's application_name that holds OwedIndexLockKey, as the job's session does, builds a partial
// index of t, held in its table scan by a predicate that sleeps for each row, and the run's marked
// partial build of the empty table u waits for S's snapshot at a virtualxid, which
// pg_blocking_pids ties to S. The lock watch cancels a session of the job's application only at a
// relation lock, so u's build spends the budget, 2 s, and is recorded as owed, Migrate returns nil
// no sooner, and S still runs its build in the same backend. The control is a watch that cancels
// the job's session at any wait, which ends S.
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
	job := connectWithTheJobsKey(t, store, IndexBuildApplication)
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
//
//nolint:paralleltest // it holds Migrate to 4 s of wall time.
func TestTheBudgetsStatementTimeoutEndsASmallBuildInItsTableScan(t *testing.T) {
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
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the step's lines, and it holds Migrate to 2 s of wall time.
func TestASmallBuildWhoseBudgetEndsInItsSetupIsOwedUnstarted(t *testing.T) {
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
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the step's lines, and it holds Migrate to 5 s of wall time.
func TestASmallBuildThatWaitedForItsTableLockIsEndedAtTheBudgetsEnd(t *testing.T) {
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
	if err != nil || !slices.Equal(built, publicIndexes("a_k")) {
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

// A small build that deadlocks with a session other than the job's is recorded as owed, as one the
// budget ends, and the run goes on: S, a session of no job's application_name, builds u_s on u and
// waits for W's open write of u, holding SHARE UPDATE EXCLUSIVE on u, and the run's marked build of
// u_k, under a budget of 20 s, takes its snapshot and queues behind that lock. Once W commits, S's
// last wait waits for the build's snapshot, and the build's own deadlock check, which runs first
// since the build waited first, ends it with 40P01. Migrate returns nil within 10 s, half the
// budget, with u_k's version and the later 0003 recorded, u_k owed, and one budget line naming
// u_k, and S builds u_s. The control is a runner that records a deadlock as owed only where it is
// the job's (*pgmigrate.GiveWayDeadlockError): its run tries the build again, as it tries every
// attempt that lost a deadlock, and u_k is built rather than owed.
//
//nolint:paralleltest // logtest.SetDefault swaps the process logger, and which backend Postgres ends depends on whose deadlock check finds the cycle first, which other tests' load on the server can change.
func TestASmallBuildThatDeadlocksWithASessionOtherThanTheJobsIsOwed(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	store, _ := openStepTestStore(t)
	store.budget = 20 * time.Second
	set := fstest.MapFS{
		"migrations/0001_u.up.sql":   {Data: []byte("create table u (id integer); insert into u select generate_series(1, 10)")},
		"migrations/0002_u_k.up.sql": {Data: markedBuildText("u_k", "u (id)")},
		"migrations/0003_v.up.sql":   {Data: []byte("create table v (id integer)")},
	}
	loaded, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	store.migrations = loaded
	if err := store.migrate(ctx, fstest.MapFS{"migrations/0001_u.up.sql": set["migrations/0001_u.up.sql"]}); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	writer := connectForTest(t, ctx, store)
	w, err := writer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	var committed error
	commit := func() error {
		once.Do(func() { committed = w.Commit(context.Background()) })
		return committed
	}
	t.Cleanup(func() { _ = commit() })
	if _, err := w.Exec(ctx, "insert into u values (11)"); err != nil {
		t.Fatal(err)
	}
	s := connectForTest(t, ctx, store)
	sPID, writerPID := s.PgConn().PID(), writer.PgConn().PID()
	built := startStatement(t, s, store, "create index concurrently u_s on u (id)")
	testwait.Until(t, "S's build of u_s to wait for W", func() (struct{}, bool) {
		var waits bool
		err := store.Pool.QueryRow(ctx, "select $2::int = any(pg_blocking_pids($1))", sPID, writerPID).Scan(&waits)
		return struct{}{}, err == nil && waits
	})
	bounded, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	migrated := make(chan error, 1)
	started := time.Now()
	go func() { migrated <- store.migrate(bounded, set) }()
	testwait.UntilBeforeAnswer(t, "the run's build of u_k to queue behind S's lock on u", "Migrate", migrated, func() (struct{}, bool) {
		var queued bool
		err := store.Pool.QueryRow(ctx, `select exists (select from pg_locks l
			where l.locktype = 'relation' and not l.granted and l.relation = to_regclass('u') and l.pid <> $1
				and l.database = (select oid from pg_database where datname = current_database()))`, sPID).Scan(&queued)
		return struct{}{}, err == nil && queued
	})
	if err := commit(); err != nil {
		t.Fatalf("commit W: %v", err)
	}
	err = testwait.Receive(t, "migrate of u_k's build to return", migrated)
	took := time.Since(started)
	if err != nil {
		t.Fatalf("migrate of u_k's build, deadlocked with S, = %v after %v, want nil", err, took)
	}
	if took >= 10*time.Second {
		t.Errorf("migrate of u_k's build returned after %v, want within 10s, half the budget: the deadlock, not the budget, ends the build", took)
	}
	if err := testwait.Receive(t, "S's build of u_s to return", built); err != nil {
		t.Fatalf("S's build of u_s = %v, want nil once the run's build has ended", err)
	}
	if _, valid, found := indexValidity(t, store, "u_s"); !found || !valid {
		t.Errorf("u_s found %t, valid %t; want S's index valid", found, valid)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2, 3}) {
		t.Errorf("schema_migrations records %v, want [1 2 3]", got)
	}
	if oid, valid, found := indexValidity(t, store, "u_k"); found && valid {
		t.Errorf("u_k is a valid index (oid %d), want it owed", oid)
	}
	if got := owedNames(t, store); !slices.Equal(got, []string{"public.u_k"}) {
		t.Errorf("OwedIndexes = %q, want [public.u_k]", got)
	}
	lines := loggedLines(records, owedByTheBudget)
	if len(lines) != 1 {
		t.Fatalf("the run logged %d lines reading %q, want one", len(lines), owedByTheBudget)
	}
	stepLine(t, lines[0], "0002_u_k", "public.u_k", "public.u")
}

package store

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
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
// the run, until the budget's end, and is cancelled there and recorded as owed, which leaves its
// INVALID index unless the session's setup alone spent the budget, and the two after it are
// recorded as owed at once, with no statement sent, so no index of their names stands. A second
// run, once H has committed, has a budget of its own and builds a fourth small table's marked
// build. The control is a runner that gives each build a budget of its own, whose cancelled
// second and third builds leave an INVALID index each.
func TestTheStepsSmallBuildsShareOneBudget(t *testing.T) {
	t.Parallel()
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
	started := time.Now()
	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("migrate three small builds under one budget of 3s = %v, want nil", err)
	}
	if took, least := time.Since(started), store.budget-indexBuildBudgetFloor; took < least {
		t.Errorf("migrate of three stalled small builds returned after %v, want at least %v, the budget less the remainder at which the step sends no build", took, least)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2, 3, 4}) {
		t.Errorf("schema_migrations records %v, want [1 2 3 4]", got)
	}
	for index, maySend := range map[string]bool{"t1_k": true, "t2_k": false, "t3_k": false} {
		if _, valid, found := indexValidity(t, store, index); valid || found && !maySend {
			t.Errorf("%s stands %t, valid %t; want no valid index, and none at all of the builds after the first, which spent the budget", index, found, valid)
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

func TestASmallBuildEndsWithItsCaller(t *testing.T) {
	t.Parallel()
	store, _ := openStepTestStore(t)
	letSitIdle(t, store)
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
		t.Fatalf("the build outlived its caller: the snapshot that it waited for ended first: %v", err)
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

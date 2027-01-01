//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

// The job defers while a session holds SearchIndexLockKey, as a search build does, or the meaning
// vector index build's key, MVECIDXB: BuildOwedIndexes of an owed partial build answers
// ErrIndexBuildDeferred naming that key and starts no build; once the key is free, the next call
// builds it. The control is a job that reads no key, or reads only the search key.
func TestTheJobDefersWhileASearchOrMeaningVectorIndexBuildHoldsItsKey(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, why string
		key       int64
	}{
		{"search", "SearchIndexLockKey", SearchIndexLockKey},
		{"meaning vector", "MVECIDXB", meaningVectorsIndexLockKey},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store, _ := owedStore(t, map[string]string{
				"0001_t.up.sql":      "create table t (k integer); insert into t select generate_series(1, 100)",
				"0002_t_part.up.sql": markedSQL("t_part", "t (k) where k > 0"),
			})
			free := holdKey(t, store, row.key, false)
			built, err := store.BuildOwedIndexes(ctx, nil, nil)
			requireDeferred(t, built, err, row.why)
			if _, _, found := indexValidity(t, store, "t_part"); found {
				t.Fatal("t_part stands after the deferred call, want no build started")
			}
			free()
			if built, err := store.BuildOwedIndexes(ctx, nil, nil); err != nil || !slices.Equal(built, publicIndexes("t_part")) {
				t.Fatalf("BuildOwedIndexes once the key was free answered %q, %v; want [public.t_part]", built, err)
			}
			if _, valid, _ := indexValidity(t, store, "t_part"); !valid {
				t.Error("t_part is not valid after its build")
			}
		})
	}
}

// A retryable failure holds no later owed index behind it: a_k, the earlier by version, waits for
// H's lock on a past its build's lock bound, shortened to 1 s, so the first call answers an
// *OwedIndexRetry naming it and builds nothing more; the next call, whose last names a_k, builds
// b_k first and then tries a_k, which fails the same way; once H commits, a_k builds. The control
// is a job that ignores last, which never reaches b_k.
func TestARetryableFailureLetsLaterOwedIndexesBuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_tables.up.sql": "create table a (k integer); insert into a select generate_series(1, 10); create table b (k integer); insert into b select generate_series(1, 10)",
		"0002_a_k.up.sql":    markedSQL("a_k", "a (k)"),
		"0003_b_k.up.sql":    markedSQL("b_k", "b (k)"),
	})
	store.owedIndexBuildTimeout = time.Second
	commit := lockTable(t, store, "a", "share")
	built, err := store.BuildOwedIndexes(ctx, nil, nil)
	var retry *OwedIndexRetry
	if !errors.As(err, &retry) || retry.Index != (IndexName{"public", "a_k"}) || len(built) != 0 {
		t.Fatalf("the first call answered %q, %v; want nothing built and an *OwedIndexRetry of public.a_k", built, err)
	}
	if _, _, found := indexValidity(t, store, "b_k"); found {
		t.Fatal("b_k stands after the first call, which was to stop at a_k")
	}
	built, err = store.BuildOwedIndexes(ctx, nil, publicIndexes("a_k"))
	if !errors.As(err, &retry) || retry.Index != (IndexName{"public", "a_k"}) || !slices.Equal(built, publicIndexes("b_k")) {
		t.Fatalf("the call with a_k last answered %q, %v; want [public.b_k] built and an *OwedIndexRetry of public.a_k", built, err)
	}
	if err := commit(); err != nil {
		t.Fatal(err)
	}
	if built, err := store.BuildOwedIndexes(ctx, nil, publicIndexes("a_k")); err != nil || !slices.Equal(built, publicIndexes("a_k")) {
		t.Fatalf("the call once H committed answered %q, %v; want [public.a_k]", built, err)
	}
}

func TestTheIndexesThatWaitingWritesNeedAreBuiltBeforeTheOthers(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"0001_tables.up.sql":            "create table t (k integer); insert into t select generate_series(1, 10)",
		"0002_early.up.sql":             markedSQL("early", "t (k)"),
		"20991231000000_late.up.sql":    markedSQL("late", "t (k)"),
		"20991231000001_failing.up.sql": markedSQL("failing", "t (k)"),
	}
	shipped, first := shippedMigrations(t), []string{"check_states_artifact", "events_pull_request_finalized"}
	if len(buildFirst) != len(first) {
		t.Fatalf("the job builds %v before the others, want the migrations of %q", buildFirst, first)
	}
	for i, version := range buildFirst {
		at := slices.IndexFunc(shipped, func(m pgmigrate.Migration) bool { return m.Version == version })
		if at < 0 {
			t.Fatalf("the shipped set holds no migration %d", version)
		}
		if index, owable := indexBuildOf(shipped[at]); !owable || index.Name() != (IndexName{"public", first[i]}) {
			t.Fatalf("migration %d builds %v, owable %t; want public.%s, which the job can build", version, index.Name(), owable, first[i])
		}
		files[shipped[at].Name+".up.sql"] = markedSQL(first[i], "t (k)")
	}
	for _, row := range []struct {
		name string
		last []IndexName
		want []IndexName
	}{
		{"no index failed before", nil, publicIndexes("check_states_artifact", "events_pull_request_finalized", "early", "late", "failing")},
		{"one of the two failed before", publicIndexes("check_states_artifact", "early"), publicIndexes("events_pull_request_finalized", "late", "failing", "check_states_artifact", "early")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			store, _ := owedStore(t, files)
			built, err := store.BuildOwedIndexes(context.Background(), nil, row.last)
			if err != nil || !slices.Equal(built, row.want) {
				t.Errorf("BuildOwedIndexes built %v, %v; want %v", built, err, row.want)
			}
		})
	}
}

// BuildOwedIndexes builds each owed index, in version order, and answers each by its schema and
// name: both are valid after it, and it logs the building line, with the index, its table and
// owed_since, and the built line, with the index, its table and took, for each. A second call,
// with nothing owed, builds nothing.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the job's lines.
func TestBuildOwedIndexesBuildsEachOwedIndex(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_things.up.sql":      thingsRows,
		"0002_things_kind.up.sql": markedSQL("things_kind", "things (kind)"),
		"0003_things_id.up.sql":   markedSQL("things_id", "things (id)"),
	})
	built, err := store.BuildOwedIndexes(ctx, nil, nil)
	if err != nil || !slices.Equal(built, publicIndexes("things_kind", "things_id")) {
		t.Fatalf("BuildOwedIndexes answered %q, %v; want [public.things_kind public.things_id]", built, err)
	}
	for _, index := range []string{"things_kind", "things_id"} {
		if _, valid, _ := indexValidity(t, store, index); !valid {
			t.Errorf("%s is not valid after the call", index)
		}
	}
	building, finished := loggedLines(records, owedIndexBuildingLine), loggedLines(records, owedIndexBuiltLine)
	if len(building) != 2 || len(finished) != 2 {
		t.Fatalf("the call logged %d building and %d built lines, want two each", len(building), len(finished))
	}
	for i, index := range []string{"public.things_kind", "public.things_id"} {
		for _, line := range []slog.Record{building[i], finished[i]} {
			if got := loggedAttr(t, line, "index").String(); got != index {
				t.Errorf("the line %q names the index %q, want %q", line.Message, got, index)
			}
			if got := loggedAttr(t, line, "table").String(); got != "public.things" {
				t.Errorf("the line %q names the table %q, want public.things", line.Message, got)
			}
		}
		if since := loggedAttr(t, building[i], "owed_since").Time(); since.IsZero() {
			t.Errorf("the building line of %s names no owed_since", index)
		}
		if took := loggedAttr(t, finished[i], "took").Duration(); took <= 0 {
			t.Errorf("the built line of %s names took %v, want the build's time", index, took)
		}
	}
	if built, err := store.BuildOwedIndexes(ctx, nil, nil); err != nil || len(built) != 0 {
		t.Errorf("the second call answered %q, %v; want nothing built", built, err)
	}
}

// BuildOwedIndexes builds nothing while another session holds OwedIndexLockKey: it answers
// ErrOwedIndexBuildHeld; once the key is free, the next call builds.
func TestBuildOwedIndexesBuildsNothingWhileAnotherSessionHoldsItsKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_things.up.sql":      thingsRows,
		"0002_things_kind.up.sql": markedSQL("things_kind", "things (kind)"),
	})
	free := holdKey(t, store, OwedIndexLockKey, false)
	if built, err := store.BuildOwedIndexes(ctx, nil, nil); !errors.Is(err, ErrOwedIndexBuildHeld) || len(built) != 0 {
		t.Fatalf("BuildOwedIndexes beside a holder of its key answered %q, %v; want nothing built and ErrOwedIndexBuildHeld", built, err)
	}
	if _, _, found := indexValidity(t, store, "things_kind"); found {
		t.Fatal("things_kind stands, want no build started")
	}
	free()
	if built, err := store.BuildOwedIndexes(ctx, nil, nil); err != nil || !slices.Equal(built, publicIndexes("things_kind")) {
		t.Fatalf("BuildOwedIndexes once the key was free answered %q, %v; want [public.things_kind]", built, err)
	}
}

// The job's reads keep to its own database: a second database on the same server whose session
// holds SearchIndexLockKey and whose other session builds a partial index held in its scan defers
// nothing here, and BuildOwedIndexes builds the owed t_k. The control is a read of pg_locks and
// pg_stat_progress_create_index over every database, which defers it.
func TestTheJobIgnoresASearchKeyAndAPartialBuildOfAnotherDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_t.up.sql":   "create table t (k integer); insert into t select generate_series(1, 10)",
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	})
	other, _ := openStepTestStore(t)
	holdKey(t, other, SearchIndexLockKey, false)
	fillScanned(t, other)
	_, end := startPartialScan(t, other, "scanned", "id")
	defer end()
	if built, err := store.BuildOwedIndexes(ctx, nil, nil); err != nil || !slices.Equal(built, publicIndexes("t_k")) {
		t.Fatalf("BuildOwedIndexes beside another database's search key and partial build answered %q, %v; want [public.t_k]", built, err)
	}
}

// The job defers to another session's build of a partial index of the same database, which its own
// build's last wait would wait for: S builds a partial index of scanned, held in its table scan,
// and BuildOwedIndexes answers ErrIndexBuildDeferred naming S's pid and starts no build; once S has
// ended, the next call builds t_k.
func TestBuildOwedIndexesDefersToAPartialBuildOfAnotherSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_t.up.sql":   "create table t (k integer); insert into t select generate_series(1, 10)",
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	})
	fillScanned(t, store)
	pid, end := startPartialScan(t, store, "scanned", "id")
	built, err := store.BuildOwedIndexes(ctx, nil, nil)
	requireDeferred(t, built, err, fmt.Sprintf("pid %d", pid))
	if _, _, found := indexValidity(t, store, "t_k"); found {
		t.Fatal("t_k stands, want no build started beside S")
	}
	end()
	if built, err := store.BuildOwedIndexes(ctx, nil, nil); err != nil || !slices.Equal(built, publicIndexes("t_k")) {
		t.Fatalf("BuildOwedIndexes once S ended answered %q, %v; want [public.t_k]", built, err)
	}
}

// The job leaves a build of its index's table alone: S builds t_k itself and waits for H's
// snapshot. BuildOwedIndexes answers ErrIndexBuildDeferred naming S's pid, S's INVALID t_k stands
// under its oid and S still runs, and once H commits S's index turns valid. The control is a job
// that drops the leftover, which ends S's build with a deadlock.
func TestTheJobLeavesABuildOfTheTableInProgressAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_t.up.sql":   "create table t (k integer); insert into t select generate_series(1, 10)",
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	})
	end, _ := holdSnapshot(t, store)
	s := connectForTest(t, ctx, store)
	built := startStatement(t, s, store, "create index concurrently t_k on t (k)")
	pid := waitForBuild(t, store, "t", "waiting for old snapshots")
	oid, valid, found := indexValidity(t, store, "t_k")
	if !found || valid {
		t.Fatalf("t_k found %t, valid %t while S builds it; want INVALID", found, valid)
	}
	answer, err := store.BuildOwedIndexes(ctx, nil, nil)
	requireDeferred(t, answer, err, fmt.Sprintf("pid %d", pid))
	if now, valid, found := indexValidity(t, store, "t_k"); !found || valid || now != oid {
		t.Fatalf("t_k is oid %d, valid %t, found %t after the call; want S's INVALID index %d", now, valid, found, oid)
	}
	if state := backendState(t, store, pid); state != "active" {
		t.Fatalf("S (pid %d) is %q after the call, want still active", pid, state)
	}
	if err := end(); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "S's build to end once H committed", built); err != nil {
		t.Fatalf("S's build: %v", err)
	}
	if now, valid, _ := indexValidity(t, store, "t_k"); !valid || now != oid {
		t.Errorf("t_k is oid %d, valid %t; want S's index %d valid", now, valid, oid)
	}
}

// The job drops an INVALID leftover of an owed name itself, on its own session, before it builds:
// with H holding t in share mode, the drop waits on the session whose application_name is
// IndexBuildApplication, before any build of t; once H commits, the call answers t_k built, valid
// under a new oid, and pgmigrate's own drop of a leftover logs nothing. With H holding t again over
// a new leftover and the drop's lock bound shortened to 1 s, the drop times out: the call answers
// ErrIndexBuildDeferred with the drop's *pgmigrate.LockTimeoutError, and the leftover stands
// unbuilt. The control is a job that leaves the leftover to the build's own drop
// (pgmigrate's dropOwnLeftover), which logs its line.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read pgmigrate's line.
func TestTheJobDropsALeftoverUnderTheDropsBoundBeforeItBuilds(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_t.up.sql":   "create table t (k integer); insert into t select generate_series(1, 10)",
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	})
	leftover := leaveInvalidIndex(t, store, "t_k", "t", "k")
	commit := lockTable(t, store, "t", "share")
	answered := startBuildOwedIndexes(ctx, store, nil, nil)
	dropping := testwait.Until(t, "the job's drop of t_k to wait for H's lock on t", func() (int32, bool) {
		var pid int32
		err := store.Pool.QueryRow(ctx, `select pid from pg_stat_activity
			where datname = current_database() and application_name = $1 and starts_with(query, 'drop index concurrently')
			  and `+lockwaittest.WaitingOn("relation"), IndexBuildApplication).Scan(&pid)
		return pid, err == nil
	})
	if builds := buildsOf(t, store, "t"); len(builds) != 0 {
		t.Errorf("while the job's drop waits, pids %v build an index of t, want none", builds)
	}
	if err := commit(); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "BuildOwedIndexes to answer once H committed", answered)
	if got.err != nil || !slices.Equal(got.built, publicIndexes("t_k")) {
		t.Fatalf("BuildOwedIndexes answered %q, %v; want [public.t_k]", got.built, got.err)
	}
	t.Logf("the job dropped the leftover on pid %d", dropping)
	if oid, valid, _ := indexValidity(t, store, "t_k"); !valid || oid == leftover {
		t.Errorf("t_k is oid %d, valid %t; want a valid index built in place of the leftover %d", oid, valid, leftover)
	}
	for _, record := range records.Records() {
		if strings.HasPrefix(record.Message, "pgmigrate: dropping an INVALID index") {
			t.Errorf("pgmigrate logged %q, want its leftover drop to find none", record.Message)
		}
	}

	if _, err := store.Pool.Exec(ctx, "drop index t_k"); err != nil {
		t.Fatal(err)
	}
	leftover = leaveInvalidIndex(t, store, "t_k", "t", "k")
	lockTable(t, store, "t", "share")
	store.owedIndexDropTimeout = time.Second
	built, err := store.BuildOwedIndexes(ctx, nil, nil)
	requireDeferred(t, built, err, "public.t_k")
	var timedOut *pgmigrate.LockTimeoutError
	if !errors.As(err, &timedOut) {
		t.Errorf("the deferral %v holds no *pgmigrate.LockTimeoutError", err)
	}
	if oid, valid, found := indexValidity(t, store, "t_k"); !found || valid || oid != leftover {
		t.Errorf("t_k is oid %d, valid %t, found %t; want the INVALID leftover %d standing", oid, valid, found, leftover)
	}
}

// A job's build runs on past its context: H holds a snapshot, so t_k's build waits in its last
// phase, and ctx ends once pg_stat_progress_create_index lists it there waiting for H, with t_k in
// the catalog. The call answers ctx's error, the same backend still builds t_k, which OwedIndexes
// reads as building, a second call answers ErrOwedIndexBuildHeld, and once H commits t_k turns
// valid under the oid it was built as. The control is a build under ExecNonTransactional, which
// ctx's end cancels.
func TestAJobsBuildRunsOnPastItsContext(t *testing.T) {
	t.Parallel()
	store, _ := owedStore(t, map[string]string{
		"0001_t.up.sql":   "create table t (k integer); insert into t select generate_series(1, 10)",
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	})
	end, holder := holdSnapshot(t, store)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := startBuildOwedIndexes(ctx, store, nil, nil)
	pid := testwait.UntilBeforeAnswer(t, "t_k's build to wait in its last phase for H's snapshot", "BuildOwedIndexes", answered, func() (int32, bool) {
		var pid int32
		err := store.Pool.QueryRow(context.Background(), `select p.pid from pg_stat_progress_create_index p join pg_class c on c.oid = p.index_relid
			where p.relid = to_regclass('t') and c.relname = 't_k' and p.phase = 'waiting for old snapshots' and p.current_locker_pid = $1
			  and p.datid = (select oid from pg_database where datname = current_database())`, holder).Scan(&pid)
		return pid, err == nil
	})
	cancel()
	got := testwait.Receive(t, "BuildOwedIndexes to answer once its context ended", answered)
	if !errors.Is(got.err, context.Canceled) || len(got.built) != 0 {
		t.Fatalf("BuildOwedIndexes answered %q, %v; want nothing built and the context's end", got.built, got.err)
	}
	if builds := buildsOf(t, store, "t"); !slices.Equal(builds, []int32{pid}) {
		t.Fatalf("once the call answered, pids %v build t_k; want the same backend %d", builds, pid)
	}
	owed, err := store.OwedIndexes(context.Background())
	if err != nil || len(owed) != 1 || !owed[0].Building {
		t.Errorf("OwedIndexes answered %+v, %v; want t_k building", owed, err)
	}
	if built, err := store.BuildOwedIndexes(context.Background(), nil, nil); !errors.Is(err, ErrOwedIndexBuildHeld) || len(built) != 0 {
		t.Fatalf("a second call answered %q, %v; want ErrOwedIndexBuildHeld", built, err)
	}
	oid, _, _ := indexValidity(t, store, "t_k")
	if err := end(); err != nil {
		t.Fatal(err)
	}
	awaitIndexValid(t, store, "t_k", oid, pid)
}

// The job's application_name lives on its own session alone and leaves with its connection: on a
// database whose default statement_timeout is 1 s, while the job's drop of t_k's leftover waits for
// H's lock on t and then while its build of t_k waits for H2's snapshot, the one session of the
// database that carries IndexBuildApplication is that drop's and that build's; each waits 2 s and
// succeeds. Once the call has answered, no session of the database carries the name and no idle
// connection of the store's shared pool or of its background index builds' pool does. The control
// is a job that sets the name on a pooled connection it gives back.
func TestTheJobsApplicationNameLeavesWithItsConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files := map[string]string{
		"0001_t.up.sql":   "create table t (k integer); insert into t select generate_series(1, 10)",
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	}
	first, databaseURL := owedStore(t, files)
	leaveInvalidIndex(t, first, "t_k", "t", "k")
	var database string
	if err := first.Pool.QueryRow(ctx, "select current_database()").Scan(&database); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Pool.Exec(ctx, "alter database "+pgx.Identifier{database}.Sanitize()+" set statement_timeout = '1s'"); err != nil {
		t.Fatal(err)
	}
	store := openSecondStore(t, databaseURL, files)
	var timeout string
	if err := store.Pool.QueryRow(ctx, "show statement_timeout").Scan(&timeout); err != nil || timeout != "1s" {
		t.Fatalf("the store's sessions read statement_timeout %q, %v; want the database's 1s", timeout, err)
	}
	commitLock := lockTable(t, store, "t", "share")
	endSnapshot, _ := holdSnapshot(t, store)
	answered := startBuildOwedIndexes(ctx, store, nil, nil)
	dropping := testwait.Until(t, "the job's drop of t_k to wait for H's lock on t", func() (int32, bool) {
		var pid int32
		err := store.Pool.QueryRow(ctx, `select pid from pg_stat_activity
			where datname = current_database() and application_name = $1 and starts_with(query, 'drop index concurrently')
			  and `+lockwaittest.WaitingOn("relation"), IndexBuildApplication).Scan(&pid)
		return pid, err == nil
	})
	if sessions := jobSessions(t, store); !slices.Equal(sessions, []int32{dropping}) {
		t.Errorf("during the drop the sessions carrying %s are %v, want the drop's alone, %d", IndexBuildApplication, sessions, dropping)
	}
	committed := make(chan error, 1)
	commitTimer := time.AfterFunc(2*time.Second, func() { committed <- commitLock() })
	defer commitTimer.Stop()
	building := waitForBuild(t, store, "t", "waiting for old snapshots")
	if building != dropping {
		t.Errorf("pid %d builds t_k, want the job's session %d that dropped its leftover", building, dropping)
	}
	if sessions := jobSessions(t, store); !slices.Equal(sessions, []int32{building}) {
		t.Errorf("during the build the sessions carrying %s are %v, want the build's alone, %d", IndexBuildApplication, sessions, building)
	}
	ended := make(chan error, 1)
	endTimer := time.AfterFunc(2*time.Second, func() { ended <- endSnapshot() })
	defer endTimer.Stop()
	got := testwait.Receive(t, "BuildOwedIndexes to answer once H2 committed", answered)
	if got.err != nil || !slices.Equal(got.built, publicIndexes("t_k")) {
		t.Fatalf("BuildOwedIndexes answered %q, %v; want [public.t_k]", got.built, got.err)
	}
	for what, ch := range map[string]chan error{"H's commit": committed, "H2's commit": ended} {
		if err := testwait.Receive(t, what, ch); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	testwait.Until(t, "no session of the database to carry "+IndexBuildApplication, func() (struct{}, bool) {
		return struct{}{}, len(jobSessions(t, store)) == 0
	})
	builds, err := store.Pool.IndexBuilds()
	if err != nil {
		t.Fatal(err)
	}
	for _, idle := range append(store.Pool.pool.AcquireAllIdle(ctx), builds.AcquireAllIdle(ctx)...) {
		var application string
		err := idle.Conn().QueryRow(ctx, "select current_setting('application_name')").Scan(&application)
		idle.Release()
		if err != nil || application == IndexBuildApplication {
			t.Errorf("an idle connection of the store's pools reads application_name %q, %v", application, err)
		}
	}
}

// The builds a step's budget records as owed are the job's: the run of
// TestTheStepsSmallBuildsShareOneBudget records t1_k, t2_k and t3_k owed while H stays open, the
// first cancelled at the budget's end; once H has committed, BuildOwedIndexes drops t1_k's leftover
// and builds all three, in version order.
func TestTheStepsOwedBuildsAreBuiltOnceTheTransactionEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := openStepTestStore(t)
	store.budget = 3 * time.Second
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
	if err := store.migrate(bounded, set); err != nil {
		t.Fatalf("migrate three small builds under one budget of 3s = %v, want nil", err)
	}
	for _, index := range []string{"t1_k", "t2_k", "t3_k"} {
		if _, valid, _ := indexValidity(t, store, index); valid {
			t.Fatalf("%s is valid after the run, want it owed", index)
		}
	}
	if err := end(); err != nil {
		t.Fatal(err)
	}
	loaded, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	store.migrations = loaded
	built, err := store.BuildOwedIndexes(ctx, nil, nil)
	if err != nil || !slices.Equal(built, publicIndexes("t1_k", "t2_k", "t3_k")) {
		t.Fatalf("BuildOwedIndexes once H committed answered %q, %v; want all three", built, err)
	}
	for _, index := range []string{"t1_k", "t2_k", "t3_k"} {
		if _, valid, _ := indexValidity(t, store, index); !valid {
			t.Errorf("%s is not valid after the job's call", index)
		}
	}
}

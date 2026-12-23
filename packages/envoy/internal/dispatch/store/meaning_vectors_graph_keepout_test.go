package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// graphTestBuild makes table, rows rows of three-dimension vectors whose kind k is 'a' and 'b' in
// turn, and answers the build of a graph named <table>_graph on it, as a pass lists one: sized to
// need needMB (testGraphKind), at m 16 and ef_construction 64, partial on predicate where it is not
// empty.
func graphTestBuild(t *testing.T, ctx context.Context, s *Store, table string, rows int, needMB int64, predicate string) MeaningGraphBuild {
	t.Helper()
	if _, err := s.Pool.Exec(ctx, fmt.Sprintf(`create table %s (v vector(3), k text);
		insert into %[1]s select array[random(), random(), random()]::vector(3), case when g %% 2 = 0 then 'a' else 'b' end
		from generate_series(1, %d) g`, table, rows)); err != nil {
		t.Fatalf("make %s: %v", table, err)
	}
	definition := "using hnsw (v vector_l2_ops) with (m = 16, ef_construction = 64)"
	if predicate != "" {
		definition += " where " + predicate
	}
	return MeaningGraphBuild{Partition: table, Kind: testGraphKind, Rows: 4 * needMB / 5, Index: pgmigrate.IndexBuild{
		Name: "meaning graph " + table + "_graph", Schema: "public", Table: table, Index: table + "_graph", Definition: definition}}
}

// readyMeaningFill marks the meaning vector fill done and unpaused, the state in which a pass
// builds.
func readyMeaningFill(t *testing.T, ctx context.Context, s *Store) {
	t.Helper()
	if _, err := s.Pool.Exec(ctx, `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`); err != nil {
		t.Fatal(err)
	}
}

// graphIndex reads the OID of b's index and whether it is valid, ready and live; OID 0 where there
// is none.
func graphIndex(t *testing.T, ctx context.Context, s *Store, b MeaningGraphBuild) (oid uint32, valid bool) {
	t.Helper()
	err := s.Pool.QueryRow(ctx, `select i.indexrelid, `+searchIndexReadable+` from pg_index i where i.indexrelid = to_regclass($1)`,
		"public."+b.Index.Index).Scan(&oid, &valid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return oid, valid
}

// requirePassEnded holds a pass that started nothing to its end: no session holds the coordinator
// key or MeaningGraphBuildsKey, and no backend of the store's index builds remains, so the pass freed
// its connection too.
func requirePassEnded(t *testing.T, ctx context.Context, s *Store) {
	t.Helper()
	for _, key := range []int64{meaningVectorsIndexLockKey, MeaningGraphBuildsKey} {
		if held, err := advisoryKeyHeld(ctx, s.Pool, key); err != nil || held {
			t.Errorf("after the pass a session holds key %#x (%v), want it free", key, err)
		}
	}
	testwait.Until(t, "the pass's connections to end", func() (int, bool) {
		var n int
		if err := s.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and application_name = $1`,
			MaintenanceIndexBuildApplication).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n, n == 0
	})
}

// holdKey takes key on a connection of the test's own, session-level, in shared mode where shared,
// with an open snapshot where snapshot, as a partial graph build in its build phase holds one, and
// answers the function that gives both back.
func holdKey(t *testing.T, ctx context.Context, s *Store, lock string, snapshot bool) func() {
	t.Helper()
	conn, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, lock); err != nil {
		t.Fatalf("%s: %v", lock, err)
	}
	if snapshot {
		if _, err := conn.Exec(ctx, `begin isolation level repeatable read; select 1`); err != nil {
			t.Fatalf("open the holder's snapshot: %v", err)
		}
	}
	released := false
	return func() {
		t.Helper()
		if released {
			return
		}
		released = true
		if snapshot {
			if _, err := conn.Exec(ctx, `rollback`); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := conn.Exec(ctx, `select pg_advisory_unlock_all()`); err != nil {
			t.Fatal(err)
		}
	}
}

// TestSearchIndexBuildStopsWhileGraphBuildsRun: while a session holds MeaningGraphBuildsKey, as a
// graph build's does, with an open snapshot, as a partial graph build in its build phase holds one,
// BuildSearchIndexes builds nothing and answers ErrMeaningGraphBuildsRunning; where the key is taken
// after its first build, it stops before its next one, answering the one it built. Once the key is
// free it builds the rest. The store's concurrent builds wait 1 s, so a build sent beside the
// snapshot would time out behind it.
func TestSearchIndexBuildStopsWhileGraphBuildsRun(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := withoutSearchIndexes(t)
	s.locking.IndexBuildTimeout = time.Second
	takeShared := fmt.Sprintf(`select pg_advisory_lock_shared(%d)`, MeaningGraphBuildsKey)
	release := holdKey(t, ctx, s, takeShared, true)
	built, err := s.BuildSearchIndexes(ctx)
	if !errors.Is(err, ErrMeaningGraphBuildsRunning) || len(built) != 0 {
		t.Fatalf("BuildSearchIndexes beside graph builds built %v and answered %v, want nothing and ErrMeaningGraphBuildsRunning", built, err)
	}
	release()

	var releaseLater func()
	first := searchIndexStatement(searchIndexes[0].Name, "")
	s.searchIndexHooks.afterStatement = func(ctx context.Context, statement string) error {
		if releaseLater == nil && strings.HasPrefix(statement, first) {
			releaseLater = holdKey(t, ctx, s, takeShared, true)
		}
		return nil
	}
	built, err = s.BuildSearchIndexes(ctx)
	if !errors.Is(err, ErrMeaningGraphBuildsRunning) || !slices.Equal(built, []string{searchIndexes[0].Name}) {
		t.Fatalf("BuildSearchIndexes with graph builds starting after its first build built %v and answered %v, want %s alone and ErrMeaningGraphBuildsRunning",
			built, err, searchIndexes[0].Name)
	}
	if releaseLater == nil {
		t.Fatal("the hook never saw the first build")
	}
	releaseLater()
	s.searchIndexHooks.afterStatement = nil
	built, err = s.BuildSearchIndexes(ctx)
	if err != nil || len(built) != len(searchIndexes)-1 {
		t.Fatalf("BuildSearchIndexes once graph builds ended built %v and answered %v, want the other %d", built, err, len(searchIndexes)-1)
	}
}

// TestGraphPassStartsNothingWhileASearchIndexBuildRuns: while a session holds SearchIndexLockKey, as
// BuildSearchIndexes does for its whole run, a graph pass starts no build: it answers nothing built
// and no error, and frees its coordinator key and its connection. Once the key is free, the next
// pass builds the graph.
func TestGraphPassStartsNothingWhileASearchIndexBuildRuns(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	readyMeaningFill(t, ctx, s)
	graph := graphTestBuild(t, ctx, s, "gb_beside_search", 200, 65, "")
	release := holdKey(t, ctx, s, fmt.Sprintf(`select pg_advisory_lock(%d)`, SearchIndexLockKey), false)
	built, err := s.runMeaningGraphBuilds(ctx, GraphBuildBudget{}, []MeaningGraphBuild{graph})
	if err != nil || len(built) != 0 {
		t.Fatalf("the pass beside a search index build built %v and answered %v, want nothing and no error", built, err)
	}
	if oid, _ := graphIndex(t, ctx, s, graph); oid != 0 {
		t.Fatalf("the pass beside a search index build made %s", graph.Index.Index)
	}
	requirePassEnded(t, ctx, s)
	release()
	if built, err := s.runMeaningGraphBuilds(ctx, GraphBuildBudget{}, []MeaningGraphBuild{graph}); err != nil || !slices.Equal(built, []string{graph.Index.Index}) {
		t.Fatalf("the pass once the search index build ended built %v and answered %v, want %s", built, err, graph.Index.Index)
	}
}

// TestAGraphPassEndsWhileTheIndexUpkeepHoldsItsKey: on a store opened with WithGiveWay, while a
// session holds the give-way's key (giveWayKey, 0), as each of the index upkeep's maintenance
// statements does, a graph pass starts no build, answers nothing built and no error, and frees its
// coordinator key and its connection. Once the key is free, the next pass builds the graph.
func TestAGraphPassEndsWhileTheIndexUpkeepHoldsItsKey(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openGiveWayStore(t, openTestStore(t), &gaveWays{})
	readyMeaningFill(t, ctx, s)
	graph := graphTestBuild(t, ctx, s, "gb_beside_upkeep", 200, 65, "")
	release := holdKey(t, ctx, s, fmt.Sprintf(`select pg_advisory_lock(%d, 0)`, giveWayKey), false)
	built, err := s.runMeaningGraphBuilds(ctx, GraphBuildBudget{}, []MeaningGraphBuild{graph})
	if err != nil || len(built) != 0 {
		t.Fatalf("the pass beside the index upkeep built %v and answered %v, want nothing and no error", built, err)
	}
	if oid, _ := graphIndex(t, ctx, s, graph); oid != 0 {
		t.Fatalf("the pass beside the index upkeep made %s", graph.Index.Index)
	}
	requirePassEnded(t, ctx, s)
	release()
	if built, err := s.runMeaningGraphBuilds(ctx, GraphBuildBudget{}, []MeaningGraphBuild{graph}); err != nil || !slices.Equal(built, []string{graph.Index.Index}) {
		t.Fatalf("the pass once the index upkeep's key was free built %v and answered %v, want %s", built, err, graph.Index.Index)
	}
}

// TestAGraphPassThatGetsNoConnectionEnds: on a shared pool of two, the decisions step holds one
// connection for its session lock, and a graph pass takes the other for its coordinator. With no
// build in flight, the pass waits for a build connection only the store's Timeout, on the store's
// clock, then ends, answering nothing built and no error, and frees its connection, so the step's
// transaction gets one.
func TestAGraphPassThatGetsNoConnectionEnds(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStoreWithPool(t, poolOf(2))
	readyMeaningFill(t, ctx, s)
	graph := graphTestBuild(t, ctx, s, "gb_no_connection", 200, 65, "")
	fake := underLocking(s, 5*time.Second)
	step, err := s.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer step.Release()
	type answer struct {
		built []string
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		built, err := s.runMeaningGraphBuilds(ctx, GraphBuildBudget{}, []MeaningGraphBuild{graph})
		done <- answer{built, err}
	}()
	armed := fake.AwaitArmed(t, "the pass's wait for a build connection", 1)
	fake.Advance(armed[0].Sub(fake.Now()))
	got := testwait.Receive(t, "the pass that got no build connection", done)
	if got.err != nil || len(got.built) != 0 {
		t.Fatalf("the pass with no build connection built %v and answered %v, want nothing and no error", got.built, got.err)
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("the step's transaction once the pass ended: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestAPassStartsNothingBesideAnotherProcesssBuilds: process A's pass sends a graph build, which a
// writer of its table holds in its wait for writers, and A stops: the build runs on in its backend
// and holds MeaningGraphBuildsKey. Process B's pass then builds nothing beside it: it answers
// ErrMeaningVectorIndexBuildHeld, leaves A's index as it stands, not valid, builds no other graph,
// and frees the coordinator key. Once the writer ends, A's backend finishes its graph, and the next
// pass builds the rest. B's builds wait 2 s, so one sent beside A's would fail.
func TestAPassStartsNothingBesideAnotherProcesssBuilds(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	a := openTestStore(t)
	readyMeaningFill(t, ctx, a)
	outlived := graphTestBuild(t, ctx, a, "gb_outlived", 200, 65, "")
	rest := graphTestBuild(t, ctx, a, "gb_rest", 200, 130, "")
	b := openGiveWayStore(t, a, nil)

	writer, err := pgx.ConnectConfig(ctx, a.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { writer.Close(context.Background()) })
	if _, err := writer.Exec(ctx, `begin; insert into gb_outlived values (array[1, 2, 3]::vector(3), 'a')`); err != nil {
		t.Fatal(err)
	}
	stopping, stop := context.WithCancel(ctx)
	defer stop()
	stopped := make(chan error, 1)
	go func() {
		_, err := a.runMeaningGraphBuilds(stopping, GraphBuildBudget{}, []MeaningGraphBuild{outlived})
		stopped <- err
	}()
	testwait.Until(t, "A's build to wait for the writer", func() (bool, bool) {
		var waiting bool
		if err := a.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database()
			and query ilike 'create index concurrently%gb_outlived_graph%' and $1 = any(pg_blocking_pids(pid)))`, writer.PgConn().PID()).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	leftover, _ := graphIndex(t, ctx, a, outlived)
	stop()
	if err := testwait.Receive(t, "A's stopped pass", stopped); !errors.Is(err, context.Canceled) {
		t.Fatalf("A's stopped pass answered %v, want context.Canceled with its build left to run on", err)
	}

	built, err := b.runMeaningGraphBuilds(ctx, GraphBuildBudget{lockTimeout: 2 * time.Second}, []MeaningGraphBuild{outlived, rest})
	if !errors.Is(err, ErrMeaningVectorIndexBuildHeld) || len(built) != 0 {
		t.Fatalf("B's pass beside A's build built %v and answered %v, want nothing and ErrMeaningVectorIndexBuildHeld", built, err)
	}
	if oid, valid := graphIndex(t, ctx, a, outlived); oid != leftover || valid {
		t.Fatalf("after B's pass A's index is %d, valid %t; want %d, not valid, as A's build left it", oid, valid, leftover)
	}
	if oid, _ := graphIndex(t, ctx, a, rest); oid != 0 {
		t.Fatalf("B's pass beside A's build made %s", rest.Index.Index)
	}
	if held, err := advisoryKeyHeld(ctx, a.Pool, meaningVectorsIndexLockKey); err != nil || held {
		t.Fatalf("after B's pass a session holds the coordinator key (%v)", err)
	}

	if _, err := writer.Exec(ctx, `rollback`); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "A's backend to finish its graph and free MeaningGraphBuildsKey", func() (bool, bool) {
		_, valid := graphIndex(t, ctx, a, outlived)
		held, err := advisoryKeyHeld(ctx, a.Pool, MeaningGraphBuildsKey)
		if err != nil {
			t.Fatal(err)
		}
		return valid && !held, valid && !held
	})
	built, err = b.runMeaningGraphBuilds(ctx, GraphBuildBudget{}, []MeaningGraphBuild{outlived, rest})
	if err != nil || !slices.Equal(built, []string{rest.Index.Index}) {
		t.Fatalf("the next pass built %v and answered %v, want %s alone", built, err, rest.Index.Index)
	}
}

// TestOverlappingGraphBuildsWaitOutEachOther: two partial graph builds run at once, each partial on
// a predicate that sleeps a millisecond a row, so the slow one's build phase lasts seconds. The
// quick one, past its build phase, waits for the slow one's snapshot longer than the store's own
// bound for a concurrent build's lock waits, 1 s here, whether the slow one started before it or
// just after it, still in its build phase when the quick one's wait began; both turn valid under
// the graph builds' bound, a minute here.
func TestOverlappingGraphBuildsWaitOutEachOther(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		slowMB, quickMB int64
	}{
		{"the slow build started first", 130, 65},
		{"the slow build started just after", 65, 130},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openTestStore(t)
			readyMeaningFill(t, ctx, s)
			s.locking.IndexBuildTimeout = time.Second
			if _, err := s.Pool.Exec(ctx, `create function slow_kind(k text) returns boolean language plpgsql immutable
				as $$ begin perform pg_sleep(0.001); return k = 'a'; end $$`); err != nil {
				t.Fatal(err)
			}
			slow := graphTestBuild(t, ctx, s, "gb_slow", 4000, row.slowMB, "slow_kind(k)")
			quick := graphTestBuild(t, ctx, s, "gb_quick", 600, row.quickMB, "slow_kind(k)")
			sampling, stopSampling := context.WithCancel(ctx)
			waited := make(chan time.Duration, 1)
			go func() { waited <- sampleSnapshotWait(sampling, s, quick.Index.Index) }()
			built, err := s.runMeaningGraphBuilds(ctx, GraphBuildBudget{CPUs: 2, lockTimeout: time.Minute}, []MeaningGraphBuild{slow, quick})
			stopSampling()
			wait := testwait.Receive(t, "the sampler of the quick build's wait", waited)
			if err != nil || len(built) != 2 {
				t.Fatalf("the overlapping builds built %v and answered %v, want both", built, err)
			}
			for _, b := range []MeaningGraphBuild{slow, quick} {
				if _, valid := graphIndex(t, ctx, s, b); !valid {
					t.Errorf("%s is not valid", b.Index.Index)
				}
			}
			if wait <= time.Second {
				t.Errorf("the quick build waited for old snapshots for %s, want longer than the store's 1 s bound, or the test proves nothing", wait)
			}
		})
	}
}

// sampleSnapshotWait reads pg_stat_progress_create_index every 50 ms until ctx ends and answers how
// long the build of index was seen waiting for old snapshots, from the first reading that saw it so
// to the last.
func sampleSnapshotWait(ctx context.Context, s *Store, index string) time.Duration {
	conn, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig.Copy())
	if err != nil {
		return 0
	}
	defer conn.Close(context.Background())
	var first, last time.Time
	for ctx.Err() == nil {
		var waiting bool
		if err := conn.QueryRow(ctx, `select exists (select from pg_stat_progress_create_index p join pg_class c on c.oid = p.index_relid
			where p.datname = current_database() and c.relname = $1 and p.phase = 'waiting for old snapshots')`, index).Scan(&waiting); err == nil && waiting {
			if first.IsZero() {
				first = time.Now()
			}
			last = time.Now()
		}
		select {
		case <-ctx.Done():
		case <-time.After(50 * time.Millisecond):
		}
	}
	return last.Sub(first)
}

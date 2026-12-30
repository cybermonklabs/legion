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

	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

func awaiting(builds ...MeaningGraphBuild) func(context.Context, *pgx.Conn) ([]MeaningGraphBuild, error) {
	return func(context.Context, *pgx.Conn) ([]MeaningGraphBuild, error) { return builds, nil }
}

func readyMeaningFill(t *testing.T, ctx context.Context, s *Store) {
	t.Helper()
	if _, err := s.Pool.Exec(ctx, `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`); err != nil {
		t.Fatal(err)
	}
}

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

func holdSessionLock(t *testing.T, ctx context.Context, s *Store, lock string, snapshot bool) func() {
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
// BuildSearchIndexes builds nothing and answers ErrIndexBuildDeferred; where the key is taken
// after its first build, it stops before its next one, answering the one it built. Once the key is
// free it builds the rest. The store's concurrent builds wait 1 s, so a build sent beside the
// snapshot would time out behind it.
func TestSearchIndexBuildStopsWhileGraphBuildsRun(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := withoutSearchIndexes(t)
	s.locking.IndexBuildTimeout = time.Second
	takeShared := fmt.Sprintf(`select pg_advisory_lock_shared(%d)`, MeaningGraphBuildsKey)
	release := holdSessionLock(t, ctx, s, takeShared, true)
	built, err := s.BuildSearchIndexes(ctx)
	if !errors.Is(err, ErrIndexBuildDeferred) || len(built) != 0 {
		t.Fatalf("BuildSearchIndexes beside graph builds built %v and answered %v, want nothing and ErrIndexBuildDeferred", built, err)
	}
	release()

	var releaseLater func()
	first := searchIndexStatement(searchIndexes[0].Name, "")
	s.searchIndexHooks.afterStatement = func(ctx context.Context, statement string) error {
		if releaseLater == nil && strings.HasPrefix(statement, first) {
			releaseLater = holdSessionLock(t, ctx, s, takeShared, true)
		}
		return nil
	}
	built, err = s.BuildSearchIndexes(ctx)
	if !errors.Is(err, ErrIndexBuildDeferred) || !slices.Equal(built, []SearchIndexBuildResult{{Name: searchIndexes[0].Name, Outcome: SearchIndexBuilt}}) {
		t.Fatalf("BuildSearchIndexes with graph builds starting after its first build returned %+v and %v, want %s built alone and ErrIndexBuildDeferred",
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
	release := holdSessionLock(t, ctx, s, fmt.Sprintf(`select pg_advisory_lock(%d)`, SearchIndexLockKey), false)
	built, err := s.runMeaningGraphBuilds(ctx, GraphBuildBudget{}, awaiting(graph))
	if err != nil || len(built) != 0 {
		t.Fatalf("the pass beside a search index build built %v and answered %v, want nothing and no error", built, err)
	}
	if oid, _ := graphIndex(t, ctx, s, graph); oid != 0 {
		t.Fatalf("the pass beside a search index build made %s", graph.Index.Index)
	}
	release()
	if built, err := s.runMeaningGraphBuilds(ctx, GraphBuildBudget{}, awaiting(graph)); err != nil || !slices.Equal(built, []string{graph.Index.Index}) {
		t.Fatalf("the pass once the search index build ended built %v and answered %v, want %s", built, err, graph.Index.Index)
	}
}

// TestAGraphPassThatGetsNoConnectionEnds: on the smallest shared pool that serves a graph pass, the
// decisions step holds one connection for its session lock and other callers hold all the others,
// but the one that the pass takes for its own session where the roles leave out worker. With no
// build in flight, the pass waits for a build connection only the store's Timeout, on the store's
// clock, then ends, answering nothing built and no error, and gives its session's connection back
// to the pool it came from, so without worker the step's transaction gets it.
func TestAGraphPassThatGetsNoConnectionEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		roles roles.Set
		pool  int32
	}{
		{roles.All, minimumPoolSizes.Shared},
		{roles.Of(roles.API), minimumPoolSizes.Shared + 1},
	} {
		t.Run(tc.roles.String(), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openTestStoreWithPool(t, poolOf(tc.pool))
			readyMeaningFill(t, ctx, s)
			graph := graphTestBuild(t, ctx, s, "gb_no_connection", 200, 65, "")
			s.Pool.roles = tc.roles
			fake := underLocking(s, 5*time.Second)
			for range minimumPoolSizes.Shared {
				held, err := s.Pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer held.Release()
			}
			type answer struct {
				built []string
				err   error
			}
			done := make(chan answer, 1)
			go func() {
				built, err := s.runMeaningGraphBuilds(ctx, GraphBuildBudget{}, awaiting(graph))
				done <- answer{built, err}
			}()
			armed := fake.AwaitArmed(t, "the pass's wait for a build connection", 1)
			fake.Advance(armed[0].Sub(fake.Now()))
			got := testwait.Receive(t, "the pass that got no build connection", done)
			if got.err != nil || len(got.built) != 0 {
				t.Fatalf("the pass with no build connection built %v and answered %v, want nothing and no error", got.built, got.err)
			}
			if tc.roles.Has(roles.Worker) {
				builds, err := s.Pool.IndexBuilds()
				if err != nil {
					t.Fatal(err)
				}
				testwait.Until(t, "the index builds' pool to have its connection back", func() (int32, bool) {
					held := builds.Stat().AcquiredConns()
					return held, held == 0
				})
				return
			}
			tx, err := s.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("the step's transaction once the pass ended: %v", err)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestAGraphPassLeavesTwoConnectionsOfEachPool: while graphs build, held in their wait for a writer
// of their tables, the pass, the builds and their lock watches together leave two connections of the
// shared pool to all other callers: of the smallest pool, under a budget for one build at a time and
// under one for two, of one with room for the second build, and of one that also holds the pass's
// own session, where the roles leave out worker. The clock has passed the
// first tick of a build's lock watch, which is when a watch takes its connection. Once the writer
// ends, the pass builds both graphs.
func TestAGraphPassLeavesTwoConnectionsOfEachPool(t *testing.T) {
	t.Parallel()
	const lockTimeout, left = time.Hour, 2
	for _, tc := range []struct {
		roles roles.Set
		pool  int32
		cpus  int
	}{
		{roles.All, minimumPoolSizes.Shared, 1},
		{roles.All, minimumPoolSizes.Shared, 2},
		{roles.All, minimumPoolSizes.Shared + 1, 2},
		{roles.Of(roles.API), minimumPoolSizes.Shared + 1, 2},
	} {
		t.Run(fmt.Sprintf("roles %s, a pool of %d and %d CPUs", tc.roles, tc.pool, tc.cpus), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openTestStoreWithPool(t, poolOf(tc.pool))
			readyMeaningFill(t, ctx, s)
			first := graphTestBuild(t, ctx, s, "gb_first", 200, 130, "")
			second := graphTestBuild(t, ctx, s, "gb_second", 200, 65, "")
			s.Pool.roles = tc.roles
			writer := connectForTest(t, ctx, s)
			if _, err := writer.Exec(ctx, `begin; insert into gb_first values (array[1, 2, 3]::vector(3), 'a');
				insert into gb_second values (array[1, 2, 3]::vector(3), 'a')`); err != nil {
				t.Fatal(err)
			}
			fake := underLocking(s, 5*time.Second)
			type answer struct {
				built []string
				err   error
			}
			done := make(chan answer, 1)
			go func() {
				built, err := s.runMeaningGraphBuilds(ctx, GraphBuildBudget{CPUs: tc.cpus, lockTimeout: lockTimeout}, awaiting(first, second))
				done <- answer{built, err}
			}()
			serves := func(when string) {
				t.Helper()
				if stat := s.Pool.Stat(); stat.MaxConns()-stat.AcquiredConns() < left {
					t.Fatalf("%s the pass holds %d of the pool's %d connections, want %d left for all other callers", when, stat.AcquiredConns(), stat.MaxConns(), left)
				}
				for range left {
					taken, err := s.Pool.Acquire(ctx)
					if err != nil {
						t.Fatalf("a caller %s: %v", when, err)
					}
					defer taken.Release()
				}
			}
			tick := lockTimeout / 25
			fake.AwaitArmedAt(t, "a build's lock watch", fake.Now().Add(tick))
			fake.AwaitArmedAt(t, "the pass to start every build it may", fake.Now().Add(graphPhaseRead))
			serves("beside every build it may start")
			fake.Advance(tick)
			fake.AwaitArmedAt(t, "the lock watch to end its first tick", fake.Now().Add(tick))
			serves("beside every build it may start and their lock watches")
			if _, err := writer.Exec(ctx, `rollback`); err != nil {
				t.Fatal(err)
			}
			got := testwait.Receive(t, "the pass once the writer ended", done)
			slices.Sort(got.built)
			if got.err != nil || !slices.Equal(got.built, []string{first.Index.Index, second.Index.Index}) {
				t.Fatalf("the pass once the writer ended built %v and answered %v, want both graphs", got.built, got.err)
			}
		})
	}
}

// TestAGraphBuildHoldsBackNoSearchAtAPastTime: a search is answered for a time after a running graph
// build began, since a build writes no event. The build is held at its first row, by a predicate
// that waits for a session's lock, so no other transaction is open. A transaction with the build's
// name alone, or with the graph builds' key alone, still ends the reach at its start, since it may
// write an event that carries that time.
func TestAGraphBuildHoldsBackNoSearchAtAPastTime(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	s.TextVersionsReachMargin = 10 * time.Millisecond
	readyMeaningFill(t, ctx, s)
	seedSearchItemsExec(t, s, "a fill with nothing left to write", `
		insert into search_text_versions_fill (id, event_id, reach, rules)
		select 1, coalesce(max(id), 0), now() - interval '1 hour', $1 from events`, TextVersionsRules)
	seedSearchItemsExec(t, s, "a predicate that waits for a session's lock", `create function held_kind(k text) returns boolean language plpgsql immutable
		as $$ begin perform pg_advisory_xact_lock_shared(4242); return k = 'a'; end $$`)
	graph := graphTestBuild(t, ctx, s, "gb_past_time", 20, 65, "held_kind(k)")
	release := holdSessionLock(t, ctx, s, `select pg_advisory_lock(4242)`, false)
	cutAfter := func(start time.Time) time.Time {
		t.Helper()
		cut := start.Add(time.Millisecond)
		testwait.Eventually(t, "the database's clock to pass the cut and the margin", func() bool {
			return databaseNow(t, s.Pool).After(cut.Add(10 * s.TextVersionsReachMargin))
		})
		return cut
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.runMeaningGraphBuilds(ctx, GraphBuildBudget{}, awaiting(graph))
		done <- err
	}()
	started := testwait.Until(t, "the graph build to wait at its first row", func() (*time.Time, bool) {
		var started *time.Time
		if err := s.Pool.QueryRow(ctx, `select (select a.xact_start from pg_stat_activity a join pg_locks l on l.pid = a.pid
			where a.datname = current_database() and l.locktype = 'advisory' and not l.granted and a.query ilike 'create index concurrently%gb_past_time_graph%')`).Scan(&started); err != nil {
			t.Fatal(err)
		}
		return started, started != nil
	})
	cut := cutAfter(*started)
	if _, err := s.TextVersionsAt(ctx, cut, time.Minute); err != nil {
		t.Errorf("a search at %s beside a graph build that began at %s: %v, want an answer", cut, started, err)
	}
	release()
	if err := testwait.Receive(t, "the graph build", done); err != nil {
		t.Fatalf("the graph build: %v", err)
	}

	for what, take := range map[string]string{
		"the build's name and not its key": `set local application_name = ` + QuoteLiteral(MaintenanceIndexBuildApplication),
		"the build's key and not its name": fmt.Sprintf(`select pg_advisory_xact_lock_shared(%d)`, MeaningGraphBuildsKey),
	} {
		writer, err := connectForTest(t, ctx, s).Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Exec(ctx, take); err != nil {
			t.Fatal(err)
		}
		var start time.Time
		if err := writer.QueryRow(ctx, `select now()`).Scan(&start); err != nil {
			t.Fatal(err)
		}
		var refused *TextVersionsNotReachedError
		if _, err := s.TextVersionsAt(ctx, cutAfter(start), time.Minute); !errors.As(err, &refused) || refused.Reach.After(start) {
			t.Errorf("a search after the start of a transaction with %s: %v, want a refusal that names a reach no later than %s", what, err, start)
		}
		if err := writer.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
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
	b, err := Open(ctx, a.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open process B's store: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of process B's pool to come back, so the pool closes", b.Pool.Close)
	})
	withTestDeadline(t, b)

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
		_, err := a.runMeaningGraphBuilds(stopping, GraphBuildBudget{}, awaiting(outlived))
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

	built, err := b.runMeaningGraphBuilds(ctx, GraphBuildBudget{lockTimeout: 2 * time.Second}, awaiting(outlived, rest))
	if !errors.Is(err, ErrMeaningVectorIndexBuildHeld) || len(built) != 0 {
		t.Fatalf("B's pass beside A's build built %v and answered %v, want nothing and ErrMeaningVectorIndexBuildHeld", built, err)
	}
	if oid, valid := graphIndex(t, ctx, a, outlived); oid != leftover || valid {
		t.Fatalf("after B's pass A's index is %d, valid %t; want %d, not valid, as A's build left it", oid, valid, leftover)
	}
	if oid, _ := graphIndex(t, ctx, a, rest); oid != 0 {
		t.Fatalf("B's pass beside A's build made %s", rest.Index.Index)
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
	built, err = b.runMeaningGraphBuilds(ctx, GraphBuildBudget{}, awaiting(outlived, rest))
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
			built, err := s.runMeaningGraphBuilds(ctx, GraphBuildBudget{CPUs: 2, lockTimeout: time.Minute}, awaiting(slow, quick))
			if err != nil || len(built) != 2 {
				t.Fatalf("the overlapping builds built %v and answered %v, want both", built, err)
			}
			for _, b := range []MeaningGraphBuild{slow, quick} {
				if _, valid := graphIndex(t, ctx, s, b); !valid {
					t.Errorf("%s is not valid", b.Index.Index)
				}
			}
		})
	}
}

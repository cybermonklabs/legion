//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/roles/rolestest"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
		{rolestest.Of(roles.API), minimumPoolSizes.Shared + 1},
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
		{rolestest.Of(roles.API), minimumPoolSizes.Shared + 1, 2},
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

// TestNoOtherIndexBuildStartsBesideAGraphBuildWhoseProcessStopped: a pass sends a graph build, which
// a writer of its table holds in its wait for writers, and its process stops, so the pass's own key
// is free and the build runs on in its backend with MeaningGraphBuildsKey. The search index build,
// the owed index build and the index retirement then each start nothing and name that key, beside a
// graph that is partial, as an issue, ask or message graph is, and beside one with no predicate, as
// a document or comment graph is, which the read of partial builds passes over. Once the writer
// ends and the graph is built, each does its work.
func TestNoOtherIndexBuildStartsBesideAGraphBuildWhoseProcessStopped(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, predicate string }{
		{"a partial graph", "k = 'a'"}, {"a graph with no predicate", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openTestStore(t)
			readyMeaningFill(t, ctx, s)
			graph := graphTestBuild(t, ctx, s, "gb_outlived", 200, 65, row.predicate)
			retired := requireRetiredGraphStands(t, s, "before the graph build")
			set, err := extendedMigrations(fstest.MapFS{
				"29991231000010_ib_t.up.sql":   {Data: []byte("create table ib_t (k integer); insert into ib_t select generate_series(1, 100)")},
				"29991231000011_ib_t_k.up.sql": {Data: markedBuildText("ib_t_k", "ib_t (k)")},
			})
			if err != nil {
				t.Fatal(err)
			}
			s.migrations = set
			s.largeTableBytes = -1
			if err := s.Migrate(ctx); err != nil {
				t.Fatalf("migrate the extra set, recording ib_t_k owed: %v", err)
			}
			if _, err := s.Pool.Exec(ctx, `drop index search_items_kind_written_at`); err != nil {
				t.Fatal(err)
			}

			writer := connectForTest(t, ctx, s)
			if _, err := writer.Exec(ctx, `begin; insert into gb_outlived values (array[1, 2, 3]::vector(3), 'a')`); err != nil {
				t.Fatal(err)
			}
			stopping, stop := context.WithCancel(ctx)
			defer stop()
			stopped := make(chan error, 1)
			go func() {
				_, err := s.runMeaningGraphBuilds(stopping, GraphBuildBudget{}, awaiting(graph))
				stopped <- err
			}()
			testwait.Until(t, "the graph build to wait for the writer", func() (bool, bool) {
				var waiting bool
				if err := s.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database()
					and query ilike 'create index concurrently%gb_outlived_graph%' and $1 = any(pg_blocking_pids(pid)))`, writer.PgConn().PID()).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return waiting, waiting
			})
			stop()
			if err := testwait.Receive(t, "the stopped pass", stopped); !errors.Is(err, context.Canceled) {
				t.Fatalf("the stopped pass answered %v, want context.Canceled with its build left to run on", err)
			}

			requireTheSearchBuildDefers(t, ctx, s, "MeaningGraphBuildsKey")
			owed, err := s.BuildOwedIndexes(ctx, nil, nil)
			if !errors.Is(err, ErrIndexBuildDeferred) || !strings.Contains(err.Error(), "MeaningGraphBuildsKey") || len(owed) != 0 {
				t.Fatalf("the owed index build beside the graph build built %v and answered %v, want nothing and ErrIndexBuildDeferred naming MeaningGraphBuildsKey", owed, err)
			}
			dropped, err := s.RetireIndexes(ctx)
			if !errors.Is(err, ErrIndexRetirementBehindBuild) || !strings.Contains(err.Error(), "MeaningGraphBuildsKey") || len(dropped) != 0 {
				t.Fatalf("the retirement beside the graph build dropped %q and answered %v, want nothing and ErrIndexRetirementBehindBuild naming MeaningGraphBuildsKey", dropped, err)
			}
			if still := requireRetiredGraphStands(t, s, "after the deferred retirement"); still != retired {
				t.Fatalf("after the deferred retirement the index is %+v, want it as it was, %+v", still, retired)
			}

			if _, err := writer.Exec(ctx, `rollback`); err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "the backend to finish its graph and free MeaningGraphBuildsKey", func() (bool, bool) {
				_, valid := graphIndex(t, ctx, s, graph)
				held, err := advisoryKeyHeld(ctx, s.Pool, MeaningGraphBuildsKey)
				if err != nil {
					t.Fatal(err)
				}
				return valid && !held, valid && !held
			})
			requireTheSearchBuildBuilds(t, ctx, s)
			if owed, err := s.BuildOwedIndexes(ctx, nil, nil); err != nil || !slices.Equal(owed, []IndexName{{Schema: "public", Index: "ib_t_k"}}) {
				t.Fatalf("the owed index build once the graph was built built %v and answered %v, want ib_t_k", owed, err)
			}
			if dropped, err := s.RetireIndexes(ctx); err != nil || !slices.Contains(dropped, retiredGraph) {
				t.Fatalf("the retirement once the graph was built dropped %q and answered %v, want %s among them", dropped, err, retiredGraph)
			}
		})
	}
}

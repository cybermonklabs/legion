//go:build testhooks

package store

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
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

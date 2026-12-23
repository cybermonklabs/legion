package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A pass with nothing to build, while the fill is paused or once every partition has its graphs,
// reads that on a pooled connection and takes no build session: a session pins its connection and
// closes it at the end, so each such pass would make the pool dial a new one, every minute in
// every process. Between the two quiet stretches a pass builds LABL's graphs, which shows the pass
// still builds when a partition awaits them.
func TestMeaningVectorIndexPassWithNothingToBuildDialsNoConnection(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill set done = true, paused = true, requires_backup = false`); err != nil {
		t.Fatal(err)
	}
	quiet := func(stage string) {
		t.Helper()
		// A pooled read first, so an idle connection waits in the pool, as it does in a serving
		// process, and a build session closed before this stage costs it no dial.
		if _, err := db.Pool.Exec(ctx, `select 1`); err != nil {
			t.Fatal(err)
		}
		before := db.Pool.Stat().NewConnsCount()
		for range 5 {
			if built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil || len(built) != 0 {
				t.Fatalf("%s: a pass built %v (%v), want nothing", stage, built, err)
			}
		}
		if dialed := db.Pool.Stat().NewConnsCount() - before; dialed != 0 {
			t.Fatalf("%s: five passes made the pool dial %d connections, want none", stage, dialed)
		}
	}
	quiet("while the fill is paused")
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill set paused = false`); err != nil {
		t.Fatal(err)
	}
	built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
	slices.Sort(built)
	if want := partitionGraphs("meaning_vectors_p_labl"); err != nil || !slices.Equal(built, want) {
		t.Fatalf("the pass after the pause built %v (%v), want LABL's graphs %v", built, err, want)
	}
	quiet("once every graph is built")
}

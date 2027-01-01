package store

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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

package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A server makes each project's partition and, once the fill is done and unpaused, builds each
// partition's graphs on its own (api.RunMeaningVectorIndexBuild). MeaningVectorWorkSettled reads
// that work as owed until every graph of every partition is built, and reads a paused fill, which
// only an operator ends, as owing nothing more.
func TestMeaningVectorWorkSettledOwesEachPartitionAndGraphAServerWouldMake(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	settled := func(stage string, want bool) {
		t.Helper()
		got, err := db.MeaningVectorWorkSettled(ctx)
		if err != nil || got != want {
			t.Fatalf("%s: settled = %t (%v), want %t", stage, got, err, want)
		}
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
	settled("LABL has no partition", false)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	settled("LABL's partition awaits its graph", false)
	exec(`update meaning_vectors_fill set done = false`)
	settled("the fill runs", false)
	exec(`update meaning_vectors_fill set paused = true, requires_backup = true`)
	settled("the fill is paused", true)
	exec(`update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
	settled("the fill is done and the graph is not built", false)
	if _, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}
	settled("every graph is built", true)
	exec(`insert into projects (key, name, default_assignee) values ('LATE', 'Late', 'alice@d.example')`)
	settled("a new project has no partition", false)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	settled("the new project's partition awaits its graph", false)
	built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
	slices.Sort(built)
	if err != nil || !slices.Equal(built, partitionGraphs("meaning_vectors_p_late")) {
		t.Fatalf("built %v (%v), want LATE's graphs", built, err)
	}
	settled("every graph is built again", true)
	exec(`drop index ` + MeaningGraphName("meaning_vectors_p_labl", "comment"))
	settled("LABL's comment graph is gone", false)
}

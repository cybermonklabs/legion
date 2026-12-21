package freezetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The seeded corpus copies its vectors into each project's meaning-vector partition, and the
// first server builds each partition's graph on its own once that fill is done. A graph built
// between two reads of the HNSW heaps reads as a changed heap set with no frozen xid moved, so a
// control would fail although nothing froze. The barrier's probe owes that graph until it is
// built, and once it reads settled a server's next pass changes no heap.
func TestASeededPartitionGraphBuiltMidRunReadsAsChangedUntilTheBarrierOwesIt(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := testwait.Context(t)
	for _, sql := range []string{
		`insert into projects (key, name, default_assignee) values ('FRZM', 'Freeze meaning', 'alice@d.example')`,
		`update meaning_vectors_fill set done = true, paused = false, requires_backup = false`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	h := Harness{DB: db}
	before, err := h.sizes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if settled, err := store.MeaningVectorWorkSettled(ctx, db.Pool); err != nil || settled {
		t.Fatalf("a partition awaiting its graph read settled = %t (%v), want owed", settled, err)
	}
	// What a serving process's next pass does (api.RunMeaningVectorIndexBuild).
	if built, err := db.BuildMeaningVectorIndexes(ctx); err != nil || len(built) != 1 || built[0] != "meaning_vectors_p_frzm_hnsw" {
		t.Fatalf("built %v (%v), want FRZM's graph", built, err)
	}
	after, err := h.sizes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if unchanged(before, after) {
		t.Fatalf("the heap set read the same across a graph build: before %+v, after %+v", before, after)
	}
	for _, heap := range before {
		for _, later := range after {
			if later.Table == heap.Table && later.Frozen != heap.Frozen {
				t.Fatalf("%s's frozen xid moved from %s to %s; the change must be the new heap alone", heap.Table, heap.Frozen, later.Frozen)
			}
		}
	}
	if settled, err := store.MeaningVectorWorkSettled(ctx, db.Pool); err != nil || !settled {
		t.Fatalf("every graph built read settled = %t (%v), want settled", settled, err)
	}
	if built, err := db.BuildMeaningVectorIndexes(ctx); err != nil || len(built) != 0 {
		t.Fatalf("a pass after the barrier settled built %v (%v), want nothing", built, err)
	}
	again, err := h.sizes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !unchanged(after, again) {
		t.Fatalf("the heap set changed after the barrier settled: %+v, then %+v", after, again)
	}
}

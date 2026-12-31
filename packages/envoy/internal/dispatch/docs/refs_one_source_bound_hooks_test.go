//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

// overBound is the first of helds past bound, as text, or "" where none is.
func overBound(helds []time.Duration, bound time.Duration) string {
	for index, held := range helds {
		if held > bound {
			return fmt.Sprintf("batch %d of %d held %v, past %v", index, len(helds), held, bound)
		}
	}
	return ""
}

// Each batch of the one source seed holds no longer than its target (oneSourceSeedBatchTarget),
// whatever the size of the kind it reads: the seed sizes each batch by the time the one before it
// held (store.NextTimedBatch), doubling from one source while a batch holds under half the target.
// The control is the planted unbatched seed, one batch of each whole kind: on the same corpus its
// comment batch holds codeComments times the planted cost, past the bound, so the bound can fail.
// Both owe every comment.
func TestEachSeedBatchHoldsUnderItsBoundAndAnUnbatchedSeedDoesNot(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	storeCodeComments(t, database)

	var helds []time.Duration
	seeder := plantedSeeder(&helds)
	if _, err := service.seedOneSource(ctx, seeder, 0); err != nil || !seeder.done {
		t.Fatalf("run the seed to its end: done %t, %v", seeder.done, err)
	}
	if over := overBound(helds, oneSourceSeedBatchTarget); over != "" {
		t.Fatalf("the batched seed's %s", over)
	}
	if owed := owedRowsOf(t, database, refs.RefsOneSourceSeedOwed.Table()); len(owed) < codeComments {
		t.Fatalf("the batched seed owes %d sources, want at least the %d comments holding code", len(owed), codeComments)
	}
	if len(helds) < codeComments/int(oneSourceSeedBatchTarget/plantedSourceCost) {
		t.Fatalf("the batched seed ran %d batches, too few to have kept each under %v", len(helds), oneSourceSeedBatchTarget)
	}

	if _, err := database.Pool.Exec(ctx, `delete from refs_one_source_seed_owed`); err != nil {
		t.Fatalf("empty the bootstrap queue: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, storedBeforeTheRelease); err != nil {
		t.Fatalf("put the seed's cursor back at the start: %v", err)
	}
	var unbatched []time.Duration
	for range 10 {
		batch, err := refs.SeedOneSourceBatch(ctx, database.Pool.Begin, 1_000_000, testOrigins, clock.Real())
		if err != nil {
			t.Fatalf("run the planted unbatched seed: %v", err)
		}
		unbatched = append(unbatched, time.Duration(batch.Read)*plantedSourceCost)
		if batch.Done {
			break
		}
	}
	if over := overBound(unbatched, oneSourceSeedBatchTarget); over == "" {
		t.Fatalf("the planted unbatched seed's batches held %v, none past %v: the bound cannot fail", unbatched, oneSourceSeedBatchTarget)
	}
	if owed := owedRowsOf(t, database, refs.RefsOneSourceSeedOwed.Table()); len(owed) < codeComments {
		t.Fatalf("the planted unbatched seed owes %d sources, want at least %d", len(owed), codeComments)
	}
}

// One pass of the live one source queue ends once its rows have run for its budget, after the row
// that crossed it: on a clock that steps 100ms a reading and a budget of 500ms, the pass indexes
// five of twelve owed comments, reports more waiting, and leaves the rest owed for the next pass.
// The control removes the budget, and the pass indexes all twelve, as the batch limit alone allows.
// The one-source step shares oneSourceTickBudget; the other queues retain their batch bounds.
func TestAOneSourcePassEndsAtItsTimeBudget(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		budget        time.Duration
		indexed, left int
		more          bool
	}{
		{"with the budget", 500 * time.Millisecond, 5, 7, true},
		{"control without the budget", 0, 12, 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			ctx := context.Background()
			oweLiveComments(t, database, 12)
			drain := newFormsDrain(refs.RefsOneSourceOwed)
			more, _ := service.formsDrainPass(ctx, drain, row.budget, steppingClock(100*time.Millisecond))

			if left := len(owedRowsOf(t, database, refs.RefsOneSourceOwed.Table())); more != row.more || drain.logged.Texts != row.indexed || left != row.left {
				t.Fatalf("the pass indexed %d texts, left %d owed and reports more waiting %t, want %d, %d and %t",
					drain.logged.Texts, left, more, row.indexed, row.left, row.more)
			}
		})
	}
}

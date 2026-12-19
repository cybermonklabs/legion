package docs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// plantedSourceCost is the time a test plants for each source a seed batch reads (oneSourceSeeder.held),
// so the sizes and held times it checks are set by what the batches read and by no machine's speed.
const plantedSourceCost = time.Millisecond

// codeComments is how many comments writing a key in a code span the bound tests store: enough that
// a batch of all of them holds past oneSourceSeedBatchTarget at plantedSourceCost.
const codeComments = 600

// storeCodeComments writes codeComments comments that each write a key in a code span, which the
// one source seed owes, and puts the seed's cursor back at its start.
func storeCodeComments(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body, created_at)
		select 'CORE-1', '{"kind":"user","id":"alice"}', 'Run `+"`CORE-1`"+` ' || n || '.', $2
		from generate_series(1, $1::int) n
	`, codeComments, refsGrammarWritten); err != nil {
		t.Fatalf("write %d comments holding code: %v", codeComments, err)
	}
	if _, err := database.Pool.Exec(ctx, storedBeforeTheRelease); err != nil {
		t.Fatalf("put the seed's cursor back at the start: %v", err)
	}
}

// plantedSeeder is a seeder whose batches hold plantedSourceCost for each source they read, and
// which records what each held in helds.
func plantedSeeder(helds *[]time.Duration) *oneSourceSeeder {
	seeder := newOneSourceSeeder()
	seeder.held = func(batch refs.OneSourceSeedBatch) time.Duration {
		held := time.Duration(batch.Read) * plantedSourceCost
		*helds = append(*helds, held)
		return held
	}
	return seeder
}

// overBound is the first of helds past bound, as text, or "" where none is.
func overBound(helds []time.Duration, bound time.Duration) string {
	for index, held := range helds {
		if held > bound {
			return fmt.Sprintf("batch %d of %d held %v, past %v", index, len(helds), held, bound)
		}
	}
	return ""
}

// sumHeld is the total of helds.
func sumHeld(helds []time.Duration) time.Duration {
	var total time.Duration
	for _, held := range helds {
		total += held
	}
	return total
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
		batch, err := refs.SeedOneSourceBatch(ctx, database.Pool, 1_000_000, testOrigins, clock.Real())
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

// One pass of the one-source work seeds within its remaining budget and the batch that crosses
// it. The control removes the budget and seeds to the end.
func TestAOneSourcePassSeedsWithinItsBudget(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		budget bool
	}{
		{"with the budget", true},
		{"control without the budget", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			ctx := context.Background()
			storeCodeComments(t, database)
			work := newFormsDuty().one
			var helds []time.Duration
			work.seeder.held = plantedSeeder(&helds).held
			budget := oneSourceTickBudget
			if !row.budget {
				budget = 0
			}
			more := service.oneSourcePassOn(ctx, work, budget, steppingClock(0))
			spent := sumHeld(helds)
			if row.budget {
				if !more || work.seeder.done || spent < oneSourceTickBudget || spent > oneSourceTickBudget+oneSourceSeedBatchTarget {
					t.Fatalf("seed spent %v, done %t, more %t", spent, work.seeder.done, more)
				}
				return
			}
			if !work.seeder.done || spent <= oneSourceTickBudget {
				t.Fatalf("without budget seed spent %v, done %t", spent, work.seeder.done)
			}
		})
	}
}

// steppingClock is a clock whose every Now is step later than the one before it.
func steppingClock(step time.Duration) clock.Clock {
	at := time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC)
	return clocktest.WithNow(clock.Real(), func() time.Time {
		at = at.Add(step)
		return at
	})
}

// oweLiveComments writes count comments holding code and owes each to the live one source queue.
func oweLiveComments(t *testing.T, database *store.Store, count int) {
	t.Helper()
	for range count {
		comment := createRawComment(t, database, "Run `CORE-1` first.")
		if _, err := database.Pool.Exec(context.Background(), `insert into refs_one_source_owed (kind, id) values ('comment', $1::uuid)`, comment); err != nil {
			t.Fatalf("owe the comment: %v", err)
		}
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

// One tick's one source work, the live queue's drain, the seed and the bootstrap queue's drain
// together, stays within one oneSourceTickBudget and the row that crosses it: with twelve comments
// owed live, on a clock that steps 100ms a reading, the live drain indexes five rows and spends
// the budget, so the seed, which would hold 1ms a source, runs no batch and reports more waiting.
// The next tick is armed after this one returns, so the cycle includes blockIndexStep.
//
// The control gives the bootstrap queue a budget of its own, as the build before this one did:
// the same tick then seeds for another budget's worth too, so the tick's one source work passes
// one budget and one batch, and the bound can fail.
func TestOneSourceWorkSharesOneBudgetATick(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		separate bool
	}{
		{"one share a tick", false},
		{"control with a budget for each queue", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			ctx := context.Background()
			storeCodeComments(t, database)
			oweLiveComments(t, database, 12)
			work := newFormsDuty().one
			clk := steppingClock(100 * time.Millisecond)
			var helds []time.Duration
			work.seeder.held = plantedSeeder(&helds).held
			if row.separate {
				_, liveSpent := service.formsDrainPass(ctx, work.live, oneSourceTickBudget, clk)
				seeded, err := service.seedOneSource(ctx, work.seeder, oneSourceTickBudget)
				if err != nil {
					t.Fatal(err)
				}
				if len(helds) == 0 || liveSpent+seeded <= oneSourceTickBudget+oneSourceSeedBatchTarget {
					t.Fatalf("separate budgets spent %v in %d seed batches", liveSpent+seeded, len(helds))
				}
				return
			}
			if !service.oneSourcePassOn(ctx, work, oneSourceTickBudget, clk) {
				t.Fatal("one-source work did not report pending work")
			}
			if len(helds) != 0 || work.live.logged.Texts != 5 {
				t.Fatalf("live indexed %d, seed ran %d batches", work.live.logged.Texts, len(helds))
			}
		})
	}
}

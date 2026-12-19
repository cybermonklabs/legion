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

// One pass of the bootstrap drain seeds for no longer than the tick's budget (oneSourceTickBudget)
// and the one batch that crosses it, leaves the seed for the passes after it, and reports more
// waiting so the next comes after blockIndexStep. The control removes the budget: the pass seeds
// to the end, past the budget, so the bound can fail.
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
			drains := newFormsDrains()
			drain := drains[len(drains)-1]
			if drain.queue != refs.RefsOneSourceSeedOwed || drain.seeder == nil || drain.share == nil || drain.share.per != oneSourceTickBudget {
				t.Fatalf("the duty's last drain is %#v, want the one source bootstrap queue's, seeding, on a budget of %v a tick", drain, oneSourceTickBudget)
			}
			var helds []time.Duration
			planted := plantedSeeder(&helds)
			drain.seeder.held = planted.held
			if !row.budget {
				drain.share = nil
			}

			more := service.formsDrainPass(ctx, drain)

			spent := sumHeld(helds)
			if row.budget {
				if !more || drain.seeder.done || spent < oneSourceTickBudget || spent > oneSourceTickBudget+oneSourceSeedBatchTarget {
					t.Fatalf("the pass seeded for %v in %d batches, finished the seed %t and reports more waiting %t, want it to stop between %v and %v, unfinished, with more waiting",
						spent, len(helds), drain.seeder.done, more, oneSourceTickBudget, oneSourceTickBudget+oneSourceSeedBatchTarget)
				}
				return
			}
			if !drain.seeder.done || spent <= oneSourceTickBudget {
				t.Fatalf("without the budget the pass seeded for %v and finished the seed %t, want it finished past %v", spent, drain.seeder.done, oneSourceTickBudget)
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
// The duty gives both one source queues one share of oneSourceTickBudget between them, and the
// other queues none: their batch limits alone bound them.
func TestAOneSourcePassEndsAtItsTimeBudget(t *testing.T) {
	t.Parallel()
	var shared *tickShare
	for _, drain := range newFormsDrains() {
		if drain.queue != refs.RefsOneSourceOwed && drain.queue != refs.RefsOneSourceSeedOwed {
			if drain.share != nil {
				t.Fatalf("the duty's drain of %s holds a share of the tick's time, want its batch limits alone", drain.queue.Table())
			}
			continue
		}
		if drain.share == nil || drain.share.per != oneSourceTickBudget || shared != nil && drain.share != shared {
			t.Fatalf("the duty's drain of %s holds the share %#v, want the one share of %v both one source queues hold", drain.queue.Table(), drain.share, oneSourceTickBudget)
		}
		shared = drain.share
	}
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
			if row.budget > 0 {
				drain.share = &tickShare{per: row.budget, left: row.budget}
			}
			drain.clock = steppingClock(100 * time.Millisecond)

			more := service.formsDrainPass(ctx, drain)

			if left := len(owedRowsOf(t, database, refs.RefsOneSourceOwed.Table())); more != row.more || drain.logged.Texts != row.indexed || left != row.left {
				t.Fatalf("the pass indexed %d texts, left %d owed and reports more waiting %t, want %d, %d and %t",
					drain.logged.Texts, left, more, row.indexed, row.left, row.more)
			}
		})
	}
}

// One tick's one source work, the live queue's drain, the seed and the bootstrap queue's drain
// together, stays within one oneSourceTickBudget and the row that crosses it: with twelve comments
// owed live, on a clock that steps 100ms a reading, the live drain spends the share (five rows and
// the readings around them, 700ms), and the bootstrap drain, whose seed would hold 1ms a source,
// runs no batch that tick and reports more waiting. The duty arms the next tick only after this
// one returns, so the cycle is that work and blockIndexStep: about 0.5s in 2.5s.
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
			drains := newFormsDrains()
			var live, bootstrap *formsDrain
			for _, drain := range drains {
				switch drain.queue {
				case refs.RefsOneSourceOwed:
					live = drain
				case refs.RefsOneSourceSeedOwed:
					bootstrap = drain
				}
			}
			live.clock = steppingClock(100 * time.Millisecond)
			var helds []time.Duration
			bootstrap.seeder.held = plantedSeeder(&helds).held
			if row.separate {
				bootstrap.share = &tickShare{per: oneSourceTickBudget, left: oneSourceTickBudget}
			}

			if wait := service.refsFormsTick(ctx, drains); wait != blockIndexStep {
				t.Fatalf("the tick asks to wait %v, want %v: work is left", wait, blockIndexStep)
			}

			work := live.share.per - live.share.left
			if row.separate {
				work += bootstrap.share.per - bootstrap.share.left
			}
			step := 100 * time.Millisecond
			if !row.separate {
				if len(helds) != 0 || work > oneSourceTickBudget+2*step {
					t.Fatalf("the tick's one source work is %v, the seed's %d batches among it, want at most %v and no batch: the live drain spent the tick's share",
						work, len(helds), oneSourceTickBudget+2*step)
				}
				return
			}
			if len(helds) == 0 || work <= oneSourceTickBudget+oneSourceSeedBatchTarget {
				t.Fatalf("with a budget for each queue the tick's one source work is %v in %d seed batches, want it past %v", work, len(helds), oneSourceTickBudget+oneSourceSeedBatchTarget)
			}
		})
	}
}

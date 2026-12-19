package docs

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// oneSourceTickBudget is the time one tick of the forms duty may spend on the one source rule's
// work, the seed and both of its queues' drains together (tickShare, formsDrainPass): a quarter of
// blockIndexStep. The duty arms the next tick only after a tick returns
// (duty.RunLeasedAfterEachPassOn), so a tick that leaves work takes its work and blockIndexStep
// after it, and the one source work holds the database for at most the budget in every budget
// and blockIndexStep: 0.5 s in 2.5 s, a fifth of a core, sustained, however large the backlog,
// inside INFRA-4847's quarter (its ruling on #10408). A pass ends after the row or the batch that
// crossed the budget, so the work can run past it by that one row or batch (a batch is held near
// oneSourceSeedBatchTarget). The drain's time is therefore at least five times its work: an owed
// count times the time one source's index takes, times (oneSourceTickBudget + blockIndexStep) /
// oneSourceTickBudget.
// kept for one release: one-source-ref-repair
const oneSourceTickBudget = blockIndexStep / 4

// oneSourceSeedBatchTarget is how long one batch of the one source seed may run before the next
// reads fewer sources, and oneSourceSeedBatchMost the most sources a batch reads however fast the
// batches before it ran (store.NextTimedBatch). The target is the search items fill's
// (store.SearchItemsFillBatchTarget), for its reasons: a batch's time is set by its sources' text,
// which no count foresees, and a quarter of a second keeps a batch far inside the role's 30 s
// statement timeout whatever the corpus holds, while it still reads many sources a batch beside
// the fixed cost of its transaction. Two batches at the target fill one tick's budget.
// kept for one release: one-source-ref-repair
const (
	oneSourceSeedBatchTarget = store.SearchItemsFillBatchTarget
	oneSourceSeedBatchMost   = 5000
)

// oneSourceSeeder is the forms duty's state of the one source seed, the pass that owes
// refs_one_source_seed_owed each stored text the rule can change (refs.SeedOneSourceBatch): the
// size of its next batch, which every process starts at one source, as each kind does
// (store.NextTimedBatch), and whether the seed is finished, which a process learns from the cursor
// at its first batch. The cursor, not this, is what the seed has read: a process that starts later
// takes it up where the last committed batch left it.
// kept for one release: one-source-ref-repair
type oneSourceSeeder struct {
	size  int
	done  bool
	clock clock.Clock
	// held answers how long a batch held, in place of the batch's own time on clock, nil outside a
	// test: a test plants a cost for each source a batch reads, so the sizes it checks are set by
	// what the batches read and by no machine's speed.
	held func(refs.OneSourceSeedBatch) time.Duration
	// seeded is how many rows the seed has owed in this process, which its last line logs.
	seeded int64
}

func newOneSourceSeeder() *oneSourceSeeder {
	return &oneSourceSeeder{size: 1, clock: clock.Real()}
}

// seedOneSource runs batches of the one source seed until they have held budget, timed batch by
// batch, or the seed is finished, and answers the time they held. A zero budget runs the seed to
// its end. Each batch is one transaction of its own (refs.SeedOneSourceBatch), sized by the time the
// one before it held (store.NextTimedBatch), so no batch holds much past oneSourceSeedBatchTarget
// and the pass ends at most one batch past its budget.
//
// Why the duty seeds rather than a migration, and why before its drain. See refs.SeedOneSourceBatch
// for the first. The bootstrap queue holds nothing but what the seed owes, so its drain finishes
// only once the seed has: the pass seeds first, and drains with what the seed left of its budget
// (formsDrainPass).
// kept for one release: one-source-ref-repair
func (s *Service) seedOneSource(ctx context.Context, seeder *oneSourceSeeder, budget time.Duration) (time.Duration, error) {
	var spent time.Duration
	for !seeder.done && (budget == 0 || spent < budget) {
		if err := ctx.Err(); err != nil {
			return spent, err
		}
		batch, err := refs.SeedOneSourceBatch(ctx, s.store.Pool, seeder.size, s.origins, seeder.clock)
		if err != nil {
			return spent, err
		}
		held := batch.Held
		if seeder.held != nil {
			held = seeder.held(batch)
		}
		spent += held
		seeder.seeded += batch.Owed
		if batch.Done {
			seeder.done = true
			s.log().Info("dispatch: refs forms seed of the one source queue finished", "owed", seeder.seeded)
			break
		}
		seeder.size = store.NextTimedBatch(seeder.size, oneSourceSeedBatchMost, held, oneSourceSeedBatchTarget, batch.NewKind)
	}
	return spent, nil
}

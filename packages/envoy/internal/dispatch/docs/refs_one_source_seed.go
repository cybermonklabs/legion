package docs

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// oneSourceTickBudget is the time one tick of the forms duty may spend on the one source rule's
// work, the seed and both of its queues' drains together (oneSourcePass): a quarter of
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

type oneSourceBatchFunc func(context.Context, refs.Pool, int, text.Origins, clock.Clock) (refs.OneSourceSeedBatch, error)

// kept for one release: one-source-ref-repair
type oneSourceSeeder struct {
	size        int
	done        bool
	batch       oneSourceBatchFunc
	finishedLog string
	// held replaces a batch's measured duration in tests that plant a cost per source.
	held   func(refs.OneSourceSeedBatch) time.Duration
	seeded int64
}

func newOneSourceSeeder() *oneSourceSeeder {
	return &oneSourceSeeder{
		size:        1,
		batch:       refs.SeedOneSourceBatch,
		finishedLog: "dispatch: refs forms seed of the one source queue finished",
	}
}

func newOneSourceAskCatchUp() *oneSourceSeeder {
	return &oneSourceSeeder{
		size:        1,
		batch:       refs.CatchUpOneSourceAsksBatch,
		finishedLog: "dispatch: refs forms catch-up of the one source asks finished",
	}
}

// kept for one release: one-source-ref-repair
func (s *Service) seedOneSource(ctx context.Context, seeder *oneSourceSeeder, budget time.Duration) (time.Duration, error) {
	var spent time.Duration
	for !seeder.done && (budget == 0 || spent < budget) {
		if err := ctx.Err(); err != nil {
			return spent, err
		}
		batch, err := seeder.batch(ctx, s.store.Pool, seeder.size, s.origins, clock.Real())
		if err != nil {
			// Retry the uncommitted cursor position with the smallest batch.
			seeder.size = 1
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
			s.log().Info(seeder.finishedLog, "owed", seeder.seeded)
			break
		}
		seeder.size = store.NextTimedBatch(seeder.size, oneSourceSeedBatchMost, held, oneSourceSeedBatchTarget, batch.NewKind)
	}
	return spent, nil
}

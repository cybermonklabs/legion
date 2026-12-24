package docs

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// kept for one release: one-source-ref-repair
const oneSourceTickBudget = blockIndexStep / 4

// kept for one release: one-source-ref-repair
const (
	oneSourceSeedBatchTarget = store.SearchItemsFillBatchTarget
	oneSourceSeedBatchMost   = 5000
)

// kept for one release: one-source-ref-repair
type oneSourceSeeder struct {
	size   int
	done   bool
	held   func(refs.OneSourceSeedBatch) time.Duration
	seeded int64
}

func newOneSourceSeeder() *oneSourceSeeder {
	return &oneSourceSeeder{size: 1}
}

// kept for one release: one-source-ref-repair
func (s *Service) seedOneSource(ctx context.Context, seeder *oneSourceSeeder, budget time.Duration) (time.Duration, error) {
	var spent time.Duration
	for !seeder.done && (budget == 0 || spent < budget) {
		if err := ctx.Err(); err != nil {
			return spent, err
		}
		batch, err := refs.SeedOneSourceBatch(ctx, s.store.Pool, seeder.size, s.origins, clock.Real())
		if err != nil {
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
			s.log().Info("dispatch: refs forms seed of the one source queue finished", "owed", seeder.seeded)
			break
		}
		seeder.size = store.NextTimedBatch(seeder.size, oneSourceSeedBatchMost, held, oneSourceSeedBatchTarget, batch.NewKind)
	}
	return spent, nil
}

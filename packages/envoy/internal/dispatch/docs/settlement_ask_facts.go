package docs

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func (st *settlement) stateCopiesAndReadability(ctx context.Context, at time.Time, cause int64) error {
	who := st.credit.versionActor()
	copies, err := st.reconciliation.claimCopies(ctx, st.tx, st.room, who, at)
	if err != nil {
		return err
	}
	readability, err := asks.PlanInvalidReasons(ctx, st.tx, st.reconciliation.invalid, st.reconciliation.readable, who, at)
	if err != nil {
		return err
	}
	// kept for one release: decisions-step
	removals, err := st.reconciliation.planRemovalRetractions(ctx, st.tx, who, at)
	if err != nil || copies == nil && readability == nil && removals == nil {
		return err
	}
	return write(ctx, st.tx, func(b *store.WriteBatch) error {
		for _, step := range []func(*store.WriteBatch, int64) error{copies, readability, removals} {
			if step == nil {
				continue
			}
			if err := step(b, cause); err != nil {
				return err
			}
		}
		return nil
	})
}

package legion

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestObservationLocksExcludeThePreviousRelease(t *testing.T) {
	t.Parallel()
	storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
		{
			Name: "observations", Provenance: "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/legion/store.go:QueueLockObservations",
			Previous: `select pg_advisory_xact_lock($1, 0)`, Args: []any{int32(6901)},
			Current: func(ctx context.Context, tx pgx.Tx) error {
				batch := &store.LockBatch{}
				QueueLockObservations(batch)
				return store.SendBatch(ctx, tx, batch)
			},
			Bindings: storetest.LegacyAdvisory,
		},
	})
}

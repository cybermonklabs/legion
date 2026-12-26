package cievents

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCILocksExcludeIntegratedMain(t *testing.T) {
	t.Parallel()
	const provenance = "69fb9505be6f08b24993bef3f2ac4f61ff609cd4:packages/envoy/internal/dispatch/cievents/"
	storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
		{
			Name: "lane controls", Provenance: provenance + "lanestart.go:laneControlLock",
			Previous: `select pg_advisory_xact_lock(hashtext('ci_lane_controls'))`,
			Current:  lockLaneControls, Bindings: storetest.LegacyHashtext | storetest.LegacyAdvisory,
		},
		{
			Name: "repair receipt object", Provenance: provenance + "repair_receipts.go:lockReceiptObject",
			Previous: `select pg_advisory_xact_lock(hashtextextended($1,0))`, Args: []any{"ci-loss:1:binding"},
			Current:  func(ctx context.Context, tx pgx.Tx) error { return lockReceiptObject(ctx, tx, "ci-loss:1:binding") },
			Bindings: storetest.LegacyExtended | storetest.LegacyAdvisory | storetest.LegacySeedOverload,
		},
	})
}

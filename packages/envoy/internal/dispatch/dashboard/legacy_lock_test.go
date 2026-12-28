package dashboard

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestDashboardLocksExcludeThePreviousRelease(t *testing.T) {
	t.Parallel()
	const provenance = "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/dashboard/dashboard.go:"
	storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
		{
			Name: "prior prune current publish", Provenance: provenance + "Prune",
			Previous: `select pg_advisory_xact_lock(hashtext($1))`, Args: []any{lockName},
			Current: lockAssetsShared, Bindings: storetest.LegacyHashtext | storetest.LegacyAdvisory,
		},
		{
			Name: "prior publish current prune", Provenance: provenance + "Publish",
			Previous: `select pg_advisory_xact_lock_shared(hashtext($1))`, Args: []any{lockName},
			Current: lockAssets, Bindings: storetest.LegacyHashtext | storetest.LegacyAdvisory,
		},
	})
}

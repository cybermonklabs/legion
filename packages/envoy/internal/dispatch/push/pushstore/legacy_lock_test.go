package pushstore

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestPushWaitLocksExcludeIntegratedMain(t *testing.T) {
	t.Parallel()
	storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
		{
			Name: "push waits", Provenance: "69fb9505be6f08b24993bef3f2ac4f61ff609cd4:packages/envoy/internal/dispatch/push/pushstore/subscriptions.go:LockWaits",
			Previous: `select pg_advisory_xact_lock(hashtextextended('dispatch:push-waits', 0))`,
			Current:  LockWaits, Bindings: storetest.LegacyExtended | storetest.LegacyAdvisory | storetest.LegacySeedOverload,
		},
	})
}

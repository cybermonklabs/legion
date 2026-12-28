package processes

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestProcessRegistryLocksExcludeThePreviousRelease(t *testing.T) {
	t.Parallel()
	storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
		{
			Name: "process registry", Provenance: "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/processes/processes.go:tryRegister and Registration.renew",
			Previous: `select pg_advisory_xact_lock($1)`, Args: []any{int64(0x4450524F43524547)},
			Current: LockRegistry, Bindings: storetest.LegacyAdvisory,
		},
	})
}

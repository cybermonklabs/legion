package prioritystore

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestPriorityRankLocksExcludeThePreviousRelease(t *testing.T) {
	t.Parallel()
	storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
		{
			Name: "priority rank", Provenance: "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/prioritystore/rank.go:lockRankAllocation",
			Previous: `select pg_advisory_xact_lock(hashtext('priority-rank'))`,
			Current:  lockRankAllocation, Bindings: storetest.LegacyHashtext | storetest.LegacyAdvisory,
		},
	})
}

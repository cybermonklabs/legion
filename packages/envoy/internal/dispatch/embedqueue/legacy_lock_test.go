package embedqueue

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCoverageCountLocksExcludeThePreviousRelease(t *testing.T) {
	t.Parallel()
	storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
		{
			Name:       "coverage counts",
			Provenance: "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/embedqueue/counts.go:countsLock",
			Previous:   `select pg_advisory_xact_lock(hashtext('search-coverage-counts'))`,
			Current:    lockCounts, Bindings: storetest.LegacyHashtext | storetest.LegacyAdvisory,
		},
	})
}

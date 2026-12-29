//go:build testhooks

package documents_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAListsOwnFileHoldsTheRowsOfFrozenRoutesAlone(t *testing.T) {
	t.Parallel()
	for _, list := range []string{"scopedReadExclusions", "scopedReadForms"} {
		testserver.RequireFrozenRows(t, list, apitest.OwnKeys(list)...)
	}
	for _, read := range apitest.BeforeModules(scopedReadInventory(), scopedReadInventoryByModule, func(added func() []scopedRead) []scopedRead { return added() }) {
		testserver.RequireFrozenRows(t, "scopedReadInventory", "GET "+read.route)
	}
}

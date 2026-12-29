//go:build testhooks

package legion_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAListsOwnFileHoldsTheRowsOfFrozenRoutesAlone(t *testing.T) {
	t.Parallel()
	for _, list := range []string{"delegationComputationRows", "delegationOperationRows"} {
		testserver.RequireFrozenRows(t, list, apitest.OwnKeys(list)...)
	}
}

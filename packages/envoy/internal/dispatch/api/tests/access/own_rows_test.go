//go:build testhooks

package access_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAListsOwnFileHoldsTheRowsOfFrozenRoutesAlone(t *testing.T) {
	t.Parallel()
	for _, list := range []string{"sightBlindExempt", "sightKnownLeaks"} {
		testserver.RequireFrozenRows(t, list, apitest.OwnKeys(list)...)
	}
}

//go:build testhooks

package delivery_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAListsOwnFileHoldsTheRowsOfFrozenRoutesAlone(t *testing.T) {
	t.Parallel()
	testserver.RequireFrozenRows(t, "deliveryExemptions", apitest.OwnKeys("deliveryExemptions")...)
	rig := &inventoryRig{intentRig: &intentRig{readAsBeforeRig: &readAsBeforeRig{}}}
	for _, row := range apitest.BeforeModules(rig.Rows(), deliveryIntentRowsByModule, func(added func(*inventoryRig) []inventoryRow) []inventoryRow { return added(rig) }) {
		testserver.RequireFrozenRows(t, "deliveryIntentRows", row.routes...)
	}
}

//go:build testhooks

package routes_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAListsOwnFileHoldsTheRowsOfFrozenRoutesAlone(t *testing.T) {
	t.Parallel()
	testserver.RequireFrozenLibraryRows(t)
	for mount := range callerWrites() {
		if _, added := callerWriteRows[mount]; !added {
			testserver.RequireFrozenRows(t, "callerWrites", mount)
		}
	}
	routeProbeQueries(crossProject{})
	for _, list := range []string{
		"callerUnadmitted", "postCalls", "routeCacheControls", "routeProbeQueries", "routesNoSeedAnswers",
		"routesWithTheirOwnValidator", "v2CreateCalls",
	} {
		testserver.RequireFrozenRows(t, list, apitest.OwnKeys(list)...)
	}
	testserver.RequireFrozenRows(t, "callerDaemonMounts", apitest.OwnPart(&callerDaemonMounts)...)
	testserver.RequireFrozenRows(t, "callerIssuePlanMounts", apitest.OwnPart(&callerIssuePlanMounts)...)
	settings := controllerSettingsWrites("TEST")
	for _, write := range apitest.BeforeModules(settings, controllerSettingsWritesByModule, func(added func(string) []controllerSettingsWrite) []controllerSettingsWrite { return added("TEST") }) {
		testserver.RequireFrozenRows(t, "controllerSettingsWrites", write.route)
	}
}

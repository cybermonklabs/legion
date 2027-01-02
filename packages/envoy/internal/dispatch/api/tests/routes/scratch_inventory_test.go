//go:build testhooks

package routes_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/inventoryops"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func composeWithScratch(deps core.Deps) app.Composition {
	return app.BuildSets(append(app.Modules(), scratchInventory), append(humadoc.Sets(), inventoryops.Operations), deps)
}

func scratchDocument(t *testing.T) []byte {
	t.Helper()
	files, err := composeWithScratch(core.Deps{TestHooks: core.TestHooks{Enabled: true}}).RenderOpenAPI()
	if err != nil {
		t.Fatalf("render the documents of the composition with the scratch-inventory module: %v", err)
	}
	index := slices.IndexFunc(files, func(file api.OpenAPIFile) bool { return file.Version == int(core.ApiV2ForTest) })
	if index < 0 {
		t.Fatal("the composition renders no /api/v2 document")
	}
	return files[index].Bytes
}

// TestAScratchModuleRouteNeedsNoCentralList runs the inventory walks over every composed route with the scratch
// module's rows beside the table's. Each fails on a composed route that no row covers, and sends its requests to
// the scratch module's routes. The database layer puts each table as of the cut in front of a past read's
// statement, so a module's read that leaves its own cut out still answers right: a fault for the walk of past reads
// has to read a table as public.comments, which that layer leaves alone.
func TestAScratchModuleRouteNeedsNoCentralList(t *testing.T) {
	t.Parallel()
	routes := composed(t, apptest.WithModule(scratchInventory), apptest.WithSet(inventoryops.Operations))
	table := tableInventory(t, api.ComposedRoutesForTest(routes, nil))
	table.document = scratchDocument(t)
	table.composed = func(hooks bool) []app.ComposedRoute {
		return composeWithScratch(core.Deps{TestHooks: core.TestHooks{Enabled: hooks}}).Routes
	}
	table.register = func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
		return composeWithScratch(deps).MountForTest(mux, lifetime)
	}
	inventory := table.with(scratchInventory.Name, scratchInventoryRows)

	walks := []struct {
		test string
		walk func(*testing.T, routeInventory)
	}{
		{"TestV2RouteTour", v2RouteTour},
		{"TestAV2WriteLeavesNothingWhenItsFirstCommitIsRefused", func(t *testing.T, inventory routeInventory) { firstV2CommitsRefused(t, inventory, 0, 1) }},
		{"TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter", everyReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter},
		{"TestEveryCreateStoresItsNode", everyCreateStoresItsNode},
		{"TestEveryV2CreateStoresItsNode", everyV2CreateStoresItsNode},
		{"TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen1", func(t *testing.T, inventory routeInventory) {
			everyAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, inventory, 0, 1)
		}},
		{"TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends", aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends},
	}
	for _, each := range walks {
		t.Run(each.test, func(t *testing.T) {
			t.Parallel()
			each.walk(t, inventory)
		})
	}
}

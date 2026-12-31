//go:build testhooks

package routes_test

import (
	"context"
	"slices"
	"strings"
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

// Each inventory test runs over every composed route with the scratch module's rows beside the table's. It fails
// on a composed route that no row covers, and sends its requests to the scratch module's routes.
func TestAScratchModuleRouteNeedsNoCentralList(t *testing.T) {
	t.Parallel()
	module := []apptest.Option{apptest.WithModule(scratchInventory), apptest.WithSet(inventoryops.Operations)}
	hooked := composed(t, module...)
	served := composed(t, append(module, apptest.WithoutTestHooks())...)
	withRows := func(routes []core.Route) routeInventory {
		inventory := tableInventory(t, api.ComposedRoutesForTest(routes, nil))
		inventory.document = scratchDocument(t)
		inventory.composed = func(hooks bool) []app.ComposedRoute {
			return composeWithScratch(core.Deps{TestHooks: core.TestHooks{Enabled: hooks}}).Routes
		}
		inventory.register = func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
			return composeWithScratch(deps).MountForTest(mux, lifetime)
		}
		return inventory.with(t, scratchInventoryRows)
	}
	hookedInventory, servedInventory := withRows(hooked), withRows(served)

	walks := []struct {
		test string
		walk func(*testing.T)
	}{
		{"TestV2RouteTour", func(t *testing.T) { v2RouteTour(t, hookedInventory) }},
		{"TestV2RouteTourRefusalsAreListedOnTheirOperations", func(t *testing.T) { v2RouteTourRefusalsAreListedOnTheirOperations(t, hookedInventory) }},
		{"TestV2Refusals", func(t *testing.T) { v2Refusals(t, hookedInventory) }},
		{"TestEveryResolvingIDRouteAnswersTheNotFoundItNames", func(t *testing.T) { everyResolvingIDRouteAnswersTheNotFoundItNames(t, hookedInventory) }},
		{"TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter", func(t *testing.T) {
			everyReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter(t, hookedInventory)
		}},
		{"TestEveryGETThatWritesMakesItsWrite", func(t *testing.T) { everyGETThatWritesMakesItsWrite(t, hookedInventory) }},
		{"TestEveryCreateStoresItsNode", func(t *testing.T) { everyCreateStoresItsNode(t, hookedInventory) }},
		{"TestEveryV2CreateStoresItsNode", func(t *testing.T) { everyV2CreateStoresItsNode(t, hookedInventory) }},
		{"TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen", func(t *testing.T) {
			everyAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, hookedInventory)
		}},
		{"TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends1", func(t *testing.T) { aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t, hookedInventory, 0) }},
		{"TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends2", func(t *testing.T) { aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t, hookedInventory, 1) }},
		{"TestTheStoreAddsNoReachAndNoReadChangesShape", func(t *testing.T) { theStoreAddsNoReachAndNoReadChangesShape(t, servedInventory) }},
		{"TestEveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken", func(t *testing.T) {
			EveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken(t, served)
		}},
		{"TestTheV1ConditionalReadsAnswerAnETagAndA304", func(t *testing.T) { TheV1ConditionalReadsAnswerAnETagAndA304(t, served) }},
		{"TestASlugPathOfItsOwnKindReachesItsDocument", func(t *testing.T) { ASlugPathOfItsOwnKindReachesItsDocument(t, served) }},
		{"TestASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne", func(t *testing.T) {
			ASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne(t, served)
		}},
		{"TestTheV2GoingTableIsTheSuccessorsOfTheV1Table", func(t *testing.T) { TheV2GoingTableIsTheSuccessorsOfTheV1Table(t, served) }},
	}
	var called []string
	for _, each := range walks {
		called = append(called, each.test)
	}
	t.Logf("the inventory tests called over %d composed routes with the test hooks and %d without:\n\t%s",
		len(hooked), len(served), strings.Join(called, "\n\t"))
	for _, each := range walks {
		t.Run(each.test, func(t *testing.T) {
			t.Parallel()
			each.walk(t)
		})
	}
}

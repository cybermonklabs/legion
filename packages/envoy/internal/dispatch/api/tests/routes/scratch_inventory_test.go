//go:build testhooks

package routes_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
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

type scratchWalk struct {
	test string
	walk func(*testing.T)
}

// The inventory tests run over every composed route with the scratch module's rows beside the table's.
// Each fails on a composed route that no row covers, and sends its requests to the scratch module's
// routes. They are three tests because one would pass the 60 seconds that a test may take.
func walkWithScratch(t *testing.T, walks func(hooked, served routeInventory, routes []core.Route) []scratchWalk) {
	t.Helper()
	module := []apptest.Option{apptest.WithModule(scratchInventory), apptest.WithSet(inventoryops.Operations)}
	hooked := composed(t, module...)
	served := composed(t, append(module, apptest.WithoutTestHooks())...)
	withRows := func(routes []core.Route) routeInventory {
		inventory := tableInventory(t, api.ComposedRoutesForTest(routes, nil))
		// testserver.DeclaredReads names the made-up read whether or not the composition serves it.
		inventory.asOf = append(slices.Clone(inventory.asOf), testserver.MadeUpAsOfRow)
		inventory.document = scratchDocument(t)
		inventory.composed = func(hooks bool) []app.ComposedRoute {
			return composeWithScratch(core.Deps{TestHooks: core.TestHooks{Enabled: hooks}}).Routes
		}
		inventory.register = func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
			return composeWithScratch(deps).MountForTest(mux, lifetime)
		}
		return inventory.with(t, scratchInventoryRows)
	}
	var called []string
	each := walks(withRows(hooked), withRows(served), served)
	for _, one := range each {
		called = append(called, one.test)
	}
	t.Logf("the inventory tests called over %d composed routes with the test hooks and %d without:\n\t%s",
		len(hooked), len(served), strings.Join(called, "\n\t"))
	for _, one := range each {
		t.Run(one.test, func(t *testing.T) {
			t.Parallel()
			one.walk(t)
		})
	}
}

// The tour of each /api/v2 route and the refusals it meets.
func TestAScratchModuleRouteIsTouredFromNoCentralList(t *testing.T) {
	t.Parallel()
	walkWithScratch(t, func(hooked, _ routeInventory, _ []core.Route) []scratchWalk {
		return []scratchWalk{
			{"TestV2RouteTour", func(t *testing.T) { v2RouteTour(t, hooked) }},
			{"TestV2RouteTourRefusalsAreListedOnTheirOperations", func(t *testing.T) { v2RouteTourRefusalsAreListedOnTheirOperations(t, hooked, 0, 1) }},
			{"TestV2Refusals", func(t *testing.T) { v2Refusals(t, hooked) }},
			{"TestEveryResolvingIDRouteAnswersTheNotFoundItNames", func(t *testing.T) { everyResolvingIDRouteAnswersTheNotFoundItNames(t, hooked) }},
		}
	})
}

// What a read writes, and its answer as of a cut.
func TestAScratchModuleReadIsWalkedFromNoCentralList(t *testing.T) {
	t.Parallel()
	walkWithScratch(t, func(hooked, _ routeInventory, routes []core.Route) []scratchWalk {
		return []scratchWalk{
			{"TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter", func(t *testing.T) {
				everyReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter(t, hooked)
			}},
			{"TestEveryGETThatWritesMakesItsWrite", func(t *testing.T) { everyGETThatWritesMakesItsWrite(t, hooked) }},
			{"TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen", func(t *testing.T) {
				everyAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, hooked)
			}},
			{"TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends", func(t *testing.T) { aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t, hooked) }},
			{"TestTheV1ConditionalReadsAnswerAnETagAndA304", func(t *testing.T) { TheV1ConditionalReadsAnswerAnETagAndA304(t, routes) }},
		}
	})
}

// The node that a create stores, and the rules that hold a path or a credential.
func TestAScratchModuleWriteIsWalkedFromNoCentralList(t *testing.T) {
	t.Parallel()
	walkWithScratch(t, func(hooked, served routeInventory, routes []core.Route) []scratchWalk {
		return []scratchWalk{
			{"TestEveryCreateStoresItsNode", func(t *testing.T) { everyCreateStoresItsNode(t, hooked) }},
			{"TestEveryV2CreateStoresItsNode", func(t *testing.T) { everyV2CreateStoresItsNode(t, hooked) }},
			{"TestTheStoreAddsNoReachAndNoReadChangesShape", func(t *testing.T) { theStoreAddsNoReachAndNoReadChangesShape(t, served) }},
			{"TestEveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken", func(t *testing.T) {
				EveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken(t, routes)
			}},
			{"TestASlugPathOfItsOwnKindReachesItsDocument", func(t *testing.T) { ASlugPathOfItsOwnKindReachesItsDocument(t, routes) }},
			{"TestASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne", func(t *testing.T) {
				ASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne(t, routes)
			}},
			{"TestTheGoingTableHoldsOnlyRowsItCanCall", func(t *testing.T) { TheGoingTableHoldsOnlyRowsItCanCall(t, routes) }},
		}
	})
}

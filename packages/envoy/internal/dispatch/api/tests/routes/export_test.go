//go:build testhooks

package routes_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RouteDescription is the description the route's declaration states.
func RouteDescription(route core.Route) string { return core.RouteRouteForTest(&route).Description }

// CallerAuth is the auth the route indexes print for a caller rule.
func CallerAuth(rule routing.Caller) string { return requestkit.CallerRuleAuthForTest(rule) }

func declarationsOf(routes []core.ApiRouteForTest) []core.RouteDeclForTest {
	var declared []core.RouteDeclForTest
	seen := map[core.RouteRef]bool{}
	for _, route := range routes {
		ref := *core.ApiRouteRefForTest(&route)
		if ref.NamesOperation() {
			declared = append(declared, core.RouteDeclForTest{
				Method: route.Method, Pattern: route.Pattern, Caller: route.Caller, WriteClass: route.Scope, Read: route.Read,
			})
			continue
		}
		if ref.Row || seen[ref] {
			continue
		}
		seen[ref] = true
		declared = append(declared, core.PackageRegistriesForTest().Declaration(ref))
	}
	return declared
}

// visitsOfEntries is visits for a walk over core.RoutesAndEntries: the class judges each entry of a
// route with cases in the place of the route, and the walk adds the entry.
func (inventory routeInventory) visitsOfEntries(t *testing.T, hooks bool, inClass func(core.ApiRouteForTest) bool) *apptest.Visits {
	t.Helper()
	var answering []app.ComposedRoute
	for _, route := range inventory.composed(hooks) {
		answering = append(answering, route.Answering()...)
	}
	return apptest.VisitsAmong(t, answering, inClass)
}

// EveryEventStreamIsAsked is TestEveryEventStreamIsAskedForItsCaller's check.
func EveryEventStreamIsAsked(t *testing.T, hooked []core.Route) {
	everyEventStreamIsAsked(t, api.ComposedRoutesForTest(hooked, nil))
}

// EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen is
// TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen's walk.
func EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t *testing.T, hooked []core.Route) {
	everyAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, tableInventory(t, api.ComposedRoutesForTest(hooked, nil)))
}

// ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends is
// TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends's walk.
func ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t *testing.T, hooked []core.Route) {
	aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t, tableInventory(t, api.ComposedRoutesForTest(hooked, nil)))
}

// EveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken is
// TestEveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken's walk.
func EveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken(t *testing.T, served []core.Route) {
	everyRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken(t, api.ComposedRoutesForTest(served, nil))
}

// TheV1ConditionalReadsAnswerAnETagAndA304 is TestTheV1ConditionalReadsAnswerAnETagAndA304's walk.
func TheV1ConditionalReadsAnswerAnETagAndA304(t *testing.T, served []core.Route) {
	theV1ConditionalReadsAnswerAnETagAndA304(t, api.ComposedRoutesForTest(served, nil))
}

// ASlugPathOfItsOwnKindReachesItsDocument is TestASlugPathOfItsOwnKindReachesItsDocument's walk.
func ASlugPathOfItsOwnKindReachesItsDocument(t *testing.T, served []core.Route) {
	aSlugPathOfItsOwnKindReachesItsDocument(t, api.ComposedRoutesForTest(served, nil))
}

// ASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne is
// TestASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne's walk.
func ASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne(t *testing.T, served []core.Route) {
	aSlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne(t, api.ComposedRoutesForTest(served, nil))
}

// TheStoreAddsNoReachAndNoReadChangesShape is TestTheStoreAddsNoReachAndNoReadChangesShape's walk.
func TheStoreAddsNoReachAndNoReadChangesShape(t *testing.T, served []core.Route) {
	theStoreAddsNoReachAndNoReadChangesShape(t, tableInventory(t, api.ComposedRoutesForTest(served, nil)))
}

// TheGoingTableHoldsOnlyRowsItCanCall is TestTheGoingTableHoldsOnlyRowsItCanCall's walk.
func TheGoingTableHoldsOnlyRowsItCanCall(t *testing.T, served []core.Route) {
	theGoingTableHoldsOnlyRowsItCanCall(t, api.ComposedRoutesForTest(served, nil))
}

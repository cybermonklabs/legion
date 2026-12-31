//go:build testhooks

package routes_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RouteDescription is the description the route's declaration states.
func RouteDescription(route core.Route) string { return core.RouteRouteForTest(&route).Description }

// CallerAuth is the auth the route indexes print for a caller rule.
func CallerAuth(rule routing.Caller) string { return api.CallerRuleAuthForTest(rule) }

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
		if core.RouteRefRowForTest(&ref) || seen[ref] {
			continue
		}
		seen[ref] = true
		declared = append(declared, core.RouteRegistryDeclarationsForTest(core.RouteRegistriesOfForTest(core.PackageRegistriesForTest(), core.RouteRefModuleForTest(&ref)))[core.RouteRefIndexForTest(&ref)])
	}
	return declared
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

// ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends is the walk of
// TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends1 (half 0) and 2 (half 1).
func ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t *testing.T, hooked []core.Route, half int) {
	aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t, tableInventory(t, api.ComposedRoutesForTest(hooked, nil)), half)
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

// TheV2GoingTableIsTheSuccessorsOfTheV1Table is TestTheV2GoingTableIsTheSuccessorsOfTheV1Table's
// walk.
func TheV2GoingTableIsTheSuccessorsOfTheV1Table(t *testing.T, served []core.Route) {
	theV2GoingTableIsTheSuccessorsOfTheV1Table(t, api.ComposedRoutesForTest(served, nil))
}

//go:build testhooks

package routes_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// RouteDescription is the description the route's declaration states.
func RouteDescription(route core.Route) string { return core.RouteRouteForTest(&route).Description }

// CallerAuth is the auth the route indexes print for a caller rule.
func CallerAuth(rule core.Caller) string { return api.CallerRuleAuthForTest(rule) }

func declarationsOf(routes []core.ApiRouteForTest) []core.RouteDeclForTest {
	var declared []core.RouteDeclForTest
	seen := map[core.RouteRef]bool{}
	for _, route := range routes {
		if core.RouteRefRowForTest(core.ApiRouteRefForTest(&route)) || seen[(*core.ApiRouteRefForTest(&route))] {
			continue
		}
		seen[(*core.ApiRouteRefForTest(&route))] = true
		declared = append(declared, core.RouteRegistryDeclarationsForTest(core.RouteRegistriesOfForTest(core.PackageRegistriesForTest(), core.RouteRefModuleForTest(core.ApiRouteRefForTest(&route))))[core.RouteRefIndexForTest(core.ApiRouteRefForTest(&route))])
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
	everyAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, api.ComposedRoutesForTest(hooked, nil))
}

<<<<<<< refs/keep/pr19050
// ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends is the walk of
// TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends1 (walk 0) to 4 (walk 3).
func ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t *testing.T, hooked []core.Route, walk int) {
	aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t, api.ComposedRoutesForTest(hooked, nil), walk)
=======
// ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends is
// TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends's walk.
func ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t *testing.T, hooked []core.Route) {
	aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t, api.ComposedRoutesForTest(hooked, nil))
>>>>>>> origin/main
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
	theStoreAddsNoReachAndNoReadChangesShape(t, api.ComposedRoutesForTest(served, nil))
}

// TheV2GoingTableIsTheSuccessorsOfTheV1Table is TestTheV2GoingTableIsTheSuccessorsOfTheV1Table's
// walk.
func TheV2GoingTableIsTheSuccessorsOfTheV1Table(t *testing.T, served []core.Route) {
	theV2GoingTableIsTheSuccessorsOfTheV1Table(t, api.ComposedRoutesForTest(served, nil))
}

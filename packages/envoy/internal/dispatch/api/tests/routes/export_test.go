//go:build testhooks

package routes_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

// RouteDescription is the description the route's declaration states.
func RouteDescription(route api.Route) string { return api.RouteRouteForTest(&route).Description }

// CallerAuth is the auth the route indexes print for a caller rule.
func CallerAuth(rule api.Caller) string { return api.CallerRuleAuthForTest(rule) }

func declarationsOf(routes []api.ApiRouteForTest) []api.RouteDeclForTest {
	var declared []api.RouteDeclForTest
	seen := map[api.RouteRef]bool{}
	for _, route := range routes {
		if api.RouteRefRowForTest(api.ApiRouteRefForTest(&route)) || seen[(*api.ApiRouteRefForTest(&route))] {
			continue
		}
		seen[(*api.ApiRouteRefForTest(&route))] = true
		declared = append(declared, api.RouteRegistryDeclarationsForTest(api.RouteRegistriesOfForTest(api.PackageRegistriesForTest(), api.RouteRefModuleForTest(api.ApiRouteRefForTest(&route))))[api.RouteRefIndexForTest(api.ApiRouteRefForTest(&route))])
	}
	return declared
}

// EveryCreateStoresItsNode is TestEveryCreateStoresItsNode's walk.
func EveryCreateStoresItsNode(t *testing.T, hooked []api.Route) {
	everyCreateStoresItsNode(t, api.ComposedRoutesForTest(hooked, nil))
}

// EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen is
// TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen's walk.
func EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t *testing.T, hooked []api.Route) {
	everyAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, api.ComposedRoutesForTest(hooked, nil))
}

// ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends is
// TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends's walk.
func ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t *testing.T, hooked []api.Route) {
	aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t, api.ComposedRoutesForTest(hooked, nil))
}

// EveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken is
// TestEveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken's walk.
func EveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken(t *testing.T, served []api.Route) {
	everyRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken(t, api.ComposedRoutesForTest(served, nil))
}

// TheV1ConditionalReadsAnswerAnETagAndA304 is TestTheV1ConditionalReadsAnswerAnETagAndA304's walk.
func TheV1ConditionalReadsAnswerAnETagAndA304(t *testing.T, served []api.Route) {
	theV1ConditionalReadsAnswerAnETagAndA304(t, api.ComposedRoutesForTest(served, nil))
}

// ASlugPathOfItsOwnKindReachesItsDocument is TestASlugPathOfItsOwnKindReachesItsDocument's walk.
func ASlugPathOfItsOwnKindReachesItsDocument(t *testing.T, served []api.Route) {
	aSlugPathOfItsOwnKindReachesItsDocument(t, api.ComposedRoutesForTest(served, nil))
}

// ASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne is
// TestASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne's walk.
func ASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne(t *testing.T, served []api.Route) {
	aSlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne(t, api.ComposedRoutesForTest(served, nil))
}

// TheStoreAddsNoReachAndNoReadChangesShape is TestTheStoreAddsNoReachAndNoReadChangesShape's walk.
func TheStoreAddsNoReachAndNoReadChangesShape(t *testing.T, served []api.Route) {
	theStoreAddsNoReachAndNoReadChangesShape(t, api.ComposedRoutesForTest(served, nil))
}

// TheV2GoingTableIsTheSuccessorsOfTheV1Table is TestTheV2GoingTableIsTheSuccessorsOfTheV1Table's
// walk.
func TheV2GoingTableIsTheSuccessorsOfTheV1Table(t *testing.T, served []api.Route) {
	theV2GoingTableIsTheSuccessorsOfTheV1Table(t, api.ComposedRoutesForTest(served, nil))
}

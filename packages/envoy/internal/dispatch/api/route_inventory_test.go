package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/composedtest"
)

// composedServer is the server that package app composes, with its routes.
func composedServer(t *testing.T, testHooks bool) (composedtest.Server, []Route) {
	t.Helper()
	server := composedtest.New(t, testHooks)
	routes, ok := server.Routes.([]Route)
	if !ok || len(routes) == 0 {
		t.Fatalf("composedtest gave the routes as %T, %d of them; want at least one Route", server.Routes, len(routes))
	}
	return server, routes
}

// composed is the routes of composedServer as the walks below read them.
func composed(t *testing.T, testHooks bool) []apiRoute {
	t.Helper()
	_, routes := composedServer(t, testHooks)
	return composedRoutes(routes, nil)
}

// TestEveryCreateStoresItsNode calls every composed POST route a declaration classes as a write
// (everyCreateStoresItsNode).
func TestEveryCreateStoresItsNode(t *testing.T) {
	t.Parallel()
	everyCreateStoresItsNode(t, composed(t, true))
}

// TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen reads each row of the as_of harness at
// a composed route (everyAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen).
func TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t *testing.T) {
	t.Parallel()
	everyAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, composed(t, true))
}

// TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends reads every composed route of kind answers
// with a cut token (aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends).
func TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t *testing.T) {
	t.Parallel()
	aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t, composed(t, true))
}

// TestV2RouteTour tours every composed /api/v2 route (v2RouteTour).
func TestV2RouteTour(t *testing.T) {
	t.Parallel()
	v2RouteTour(t, composed(t, true))
}

// TestV2RouteTourRefusalsAreListedOnTheirOperations sends the tour's refusals to the composed
// routes (v2RouteTourRefusalsAreListedOnTheirOperations).
func TestV2RouteTourRefusalsAreListedOnTheirOperations(t *testing.T) {
	t.Parallel()
	v2RouteTourRefusalsAreListedOnTheirOperations(t, composed(t, true))
}

// TestV2Refusals holds the composed /api/v2 routes to their refusals (v2Refusals).
func TestV2Refusals(t *testing.T) {
	t.Parallel()
	v2Refusals(t, composed(t, true))
}

// TestEveryResolvingIDRouteAnswersTheNotFoundItNames drives every composed route that resolves an
// id (everyResolvingIDRouteAnswersTheNotFoundItNames).
func TestEveryResolvingIDRouteAnswersTheNotFoundItNames(t *testing.T) {
	t.Parallel()
	everyResolvingIDRouteAnswersTheNotFoundItNames(t, composed(t, true))
}

// TestEveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken sends each composed
// route that creates or approves a credential a box sign-in's approve token
// (everyRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken).
func TestEveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken(t *testing.T) {
	t.Parallel()
	everyRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken(t, composed(t, false))
}

// TestTheV1ConditionalReadsAnswerAnETagAndA304 reads each tagged /api/v1 read at its composed route
// (theV1ConditionalReadsAnswerAnETagAndA304).
func TestTheV1ConditionalReadsAnswerAnETagAndA304(t *testing.T) {
	t.Parallel()
	theV1ConditionalReadsAnswerAnETagAndA304(t, composed(t, false))
}

// TestASlugPathOfItsOwnKindReachesItsDocument sends every composed route that reaches a document by
// its slug (aSlugPathOfItsOwnKindReachesItsDocument).
func TestASlugPathOfItsOwnKindReachesItsDocument(t *testing.T) {
	t.Parallel()
	aSlugPathOfItsOwnKindReachesItsDocument(t, composed(t, false))
}

// TestASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne sends every
// composed route that reaches a document by its slug the other kind of key
// (aSlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne).
func TestASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne(t *testing.T) {
	t.Parallel()
	aSlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne(t, composed(t, false))
}

// TestTheStoreAddsNoReachAndNoReadChangesShape holds the composed routes without the test hooks to
// their reach (theStoreAddsNoReachAndNoReadChangesShape).
func TestTheStoreAddsNoReachAndNoReadChangesShape(t *testing.T) {
	t.Parallel()
	theStoreAddsNoReachAndNoReadChangesShape(t, composed(t, false))
}

// TestTheV2GoingTableIsTheSuccessorsOfTheV1Table builds the /api/v2 going catalogue on the composed
// routes (theV2GoingTableIsTheSuccessorsOfTheV1Table).
func TestTheV2GoingTableIsTheSuccessorsOfTheV1Table(t *testing.T) {
	t.Parallel()
	theV2GoingTableIsTheSuccessorsOfTheV1Table(t, composed(t, false))
}

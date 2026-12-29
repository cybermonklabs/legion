package api_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func composed(t *testing.T, options ...apptest.Option) []core.Route {
	t.Helper()
	server := apptest.New(t, options...)
	routes := make([]core.Route, len(server.Composed))
	for index, route := range server.Composed {
		routes[index] = route.Route
	}
	return routes
}

// TestEveryCreateStoresItsNode calls every composed POST route a declaration classes as a write
// (everyCreateStoresItsNode).
func TestEveryCreateStoresItsNode(t *testing.T) {
	t.Parallel()
	api.EveryCreateStoresItsNode(t, composed(t))
}

// TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen reads each row of the as_of harness at
// a composed route (everyAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen).
func TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t *testing.T) {
	t.Parallel()
	api.EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, composed(t))
}

// TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends reads every composed route of kind answers
// with a cut token (aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends).
func TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t *testing.T) {
	t.Parallel()
	api.ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t, composed(t))
}

// TestEveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken sends each composed
// route that creates or approves a credential a box sign-in's approve token
// (everyRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken).
func TestEveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken(t *testing.T) {
	t.Parallel()
	api.EveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken(t, composed(t, apptest.WithoutTestHooks()))
}

// TestTheV1ConditionalReadsAnswerAnETagAndA304 reads each tagged /api/v1 read at its composed route
// (theV1ConditionalReadsAnswerAnETagAndA304).
func TestTheV1ConditionalReadsAnswerAnETagAndA304(t *testing.T) {
	t.Parallel()
	api.TheV1ConditionalReadsAnswerAnETagAndA304(t, composed(t, apptest.WithoutTestHooks()))
}

// TestASlugPathOfItsOwnKindReachesItsDocument sends every composed route that reaches a document by
// its slug (aSlugPathOfItsOwnKindReachesItsDocument).
func TestASlugPathOfItsOwnKindReachesItsDocument(t *testing.T) {
	t.Parallel()
	api.ASlugPathOfItsOwnKindReachesItsDocument(t, composed(t, apptest.WithoutTestHooks()))
}

// TestASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne sends every
// composed route that reaches a document by its slug the other kind of key
// (aSlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne).
func TestASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne(t *testing.T) {
	t.Parallel()
	api.ASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne(t, composed(t, apptest.WithoutTestHooks()))
}

// TestTheStoreAddsNoReachAndNoReadChangesShape holds the composed routes without the test hooks to
// their reach (theStoreAddsNoReachAndNoReadChangesShape).
func TestTheStoreAddsNoReachAndNoReadChangesShape(t *testing.T) {
	t.Parallel()
	api.TheStoreAddsNoReachAndNoReadChangesShape(t, composed(t, apptest.WithoutTestHooks()))
}

// TestTheV2GoingTableIsTheSuccessorsOfTheV1Table builds the /api/v2 going catalogue on the composed
// routes (theV2GoingTableIsTheSuccessorsOfTheV1Table).
func TestTheV2GoingTableIsTheSuccessorsOfTheV1Table(t *testing.T) {
	t.Parallel()
	api.TheV2GoingTableIsTheSuccessorsOfTheV1Table(t, composed(t, apptest.WithoutTestHooks()))
}

//go:build testhooks

package routes_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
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

// TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen reads each row of the as_of harness at
// a composed route (everyAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen). Its world reserves a
// comment for its author, which no server stores, so it runs where the reads keep that kind's test.
func TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t *testing.T) {
	t.Parallel()
	if !testserver.InAProcessWhoseGateKeeps(t, 5*time.Minute, graphstore.KindComment) {
		return
	}
	EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, composed(t))
}

// TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends reads every composed route of kind answers
// with a cut token (aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends).
func TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t *testing.T) {
	t.Parallel()
	ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t, composed(t))
}

// TestEveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken sends each composed
// route that creates or approves a credential a box sign-in's approve token
// (everyRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken).
func TestEveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken(t *testing.T) {
	t.Parallel()
	EveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken(t, composed(t, apptest.WithoutTestHooks()))
}

// TestTheV1ConditionalReadsAnswerAnETagAndA304 reads each tagged /api/v1 read at its composed route
// (theV1ConditionalReadsAnswerAnETagAndA304).
func TestTheV1ConditionalReadsAnswerAnETagAndA304(t *testing.T) {
	t.Parallel()
	TheV1ConditionalReadsAnswerAnETagAndA304(t, composed(t, apptest.WithoutTestHooks()))
}

// TestASlugPathOfItsOwnKindReachesItsDocument sends every composed route that reaches a document by
// its slug (aSlugPathOfItsOwnKindReachesItsDocument).
func TestASlugPathOfItsOwnKindReachesItsDocument(t *testing.T) {
	t.Parallel()
	ASlugPathOfItsOwnKindReachesItsDocument(t, composed(t, apptest.WithoutTestHooks()))
}

// TestASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne sends every
// composed route that reaches a document by its slug the other kind of key
// (aSlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne).
func TestASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne(t *testing.T) {
	t.Parallel()
	ASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne(t, composed(t, apptest.WithoutTestHooks()))
}

// TestTheStoreAddsNoReachAndNoReadChangesShape holds the composed routes without the test hooks to
// their reach (theStoreAddsNoReachAndNoReadChangesShape).
func TestTheStoreAddsNoReachAndNoReadChangesShape(t *testing.T) {
	t.Parallel()
	TheStoreAddsNoReachAndNoReadChangesShape(t, composed(t, apptest.WithoutTestHooks()))
}

// TestTheV2GoingTableIsTheSuccessorsOfTheV1Table builds the /api/v2 going catalogue on the composed
// routes (theV2GoingTableIsTheSuccessorsOfTheV1Table).
func TestTheV2GoingTableIsTheSuccessorsOfTheV1Table(t *testing.T) {
	t.Parallel()
	TheV2GoingTableIsTheSuccessorsOfTheV1Table(t, composed(t, apptest.WithoutTestHooks()))
}

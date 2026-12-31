//go:build testhooks

package routes_test

import (
	"testing"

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

// TestEveryEventStreamIsAskedForItsCaller holds each composed route that declares an event stream,
// by its kind or by its content type, to a row of TestAnEventStreamEndsOnceItsCallersSignInDoes
// (everyEventStreamIsAsked). A stream with no row there could go on after its caller's sign-in ends
// with no test failing.
func TestEveryEventStreamIsAskedForItsCaller(t *testing.T) {
	t.Parallel()
	EveryEventStreamIsAsked(t, composed(t))
}

// TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen reads each row of the as_of harness at
// a composed route (everyAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen).
func TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t *testing.T) {
	t.Parallel()
	EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, composed(t))
}

<<<<<<< refs/keep/pr19050
// TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends1 reads the first composed route of kind
// answers, by name, and each fourth route after it, with a cut token
// (aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends).
func TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends1(t *testing.T) {
	t.Parallel()
	ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t, composed(t), 0)
}

// TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends2 reads the second of those routes and each
// fourth route after it.
func TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends2(t *testing.T) {
	t.Parallel()
	ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t, composed(t), 1)
=======
// TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends reads a composed route of kind answers of
// each API version with a cut token (aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends).
func TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t *testing.T) {
	t.Parallel()
	ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t, composed(t))
>>>>>>> origin/main
}

// TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends3 reads the third of those routes and each
// fourth route after it.
func TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends3(t *testing.T) {
	t.Parallel()
	ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t, composed(t), 2)
}

// TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends4 reads the fourth of those routes and each
// fourth route after it.
func TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends4(t *testing.T) {
	t.Parallel()
	ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t, composed(t), 3)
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

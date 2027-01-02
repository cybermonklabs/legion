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

func composedWithMadeUpCases() []core.Route { return apptest.Composed(true) }

// TestEachV1RouteNamesAServedSuccessor holds each route that the Link of an /api/v1 answer can name to
// the routes that a deployment of this build serves.
func TestEachV1RouteNamesAServedSuccessor(t *testing.T) {
	t.Parallel()
	mounted, served := apptest.Table(false), map[string]bool{}
	for _, route := range mounted {
		served[route.Method+" "+route.Pattern] = true
	}
	for _, route := range mounted {
		for _, pattern := range []string{route.Successor.Pattern, route.Successor.None, route.Successor.Threads} {
			if name := route.Successor.Method + " /api/v2" + pattern; pattern != "" && !served[name] {
				t.Errorf("the Successor of %s %s is %s, which this build does not serve: name the route that took its place", route.Method, route.Pattern, name)
			}
		}
	}
}

// TestEveryEventStreamIsAskedForItsCaller holds each composed route that declares an event stream,
// by its kind or by its content type, to a row of TestAnEventStreamEndsOnceItsCallersSignInDoes
// (everyEventStreamIsAsked). A stream with no row there could go on after its caller's sign-in ends
// with no test failing.
func TestEveryEventStreamIsAskedForItsCaller(t *testing.T) {
	t.Parallel()
	EveryEventStreamIsAsked(t, composed(t))
}

// TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen1 and the eight after it read each row of
// the as_of harness at a composed route, its share of the rows each
// (everyAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen). Its world reserves a comment for its author,
// which no server stores, so each runs where the reads keep that kind's test.
func TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen1(t *testing.T) {
	t.Parallel()
	if !testserver.InAProcessWhoseGateKeeps(t, 5*time.Minute, graphstore.KindComment) {
		return
	}
	EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, composedWithMadeUpCases(), 0)
}

func TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen2(t *testing.T) {
	t.Parallel()
	if !testserver.InAProcessWhoseGateKeeps(t, 5*time.Minute, graphstore.KindComment) {
		return
	}
	EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, composedWithMadeUpCases(), 1)
}

func TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen3(t *testing.T) {
	t.Parallel()
	if !testserver.InAProcessWhoseGateKeeps(t, 5*time.Minute, graphstore.KindComment) {
		return
	}
	EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, composedWithMadeUpCases(), 2)
}

func TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen4(t *testing.T) {
	t.Parallel()
	if !testserver.InAProcessWhoseGateKeeps(t, 5*time.Minute, graphstore.KindComment) {
		return
	}
	EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, composedWithMadeUpCases(), 3)
}

func TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen5(t *testing.T) {
	t.Parallel()
	if !testserver.InAProcessWhoseGateKeeps(t, 5*time.Minute, graphstore.KindComment) {
		return
	}
	EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, composedWithMadeUpCases(), 4)
}

func TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen6(t *testing.T) {
	t.Parallel()
	if !testserver.InAProcessWhoseGateKeeps(t, 5*time.Minute, graphstore.KindComment) {
		return
	}
	EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, composedWithMadeUpCases(), 5)
}

func TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen7(t *testing.T) {
	t.Parallel()
	if !testserver.InAProcessWhoseGateKeeps(t, 5*time.Minute, graphstore.KindComment) {
		return
	}
	EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, composedWithMadeUpCases(), 6)
}

func TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen8(t *testing.T) {
	t.Parallel()
	if !testserver.InAProcessWhoseGateKeeps(t, 5*time.Minute, graphstore.KindComment) {
		return
	}
	EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, composedWithMadeUpCases(), 7)
}

func TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen9(t *testing.T) {
	t.Parallel()
	if !testserver.InAProcessWhoseGateKeeps(t, 5*time.Minute, graphstore.KindComment) {
		return
	}
	EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, composedWithMadeUpCases(), 8)
}

// TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends reads a composed route of kind answers of
// each API version with a cut token (aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends).
func TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t *testing.T) {
	t.Parallel()
	ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t, composedWithMadeUpCases())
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

// TestTheGoingTableHoldsOnlyRowsItCanCall builds the /api/v2 going catalogue on the composed
// routes (theGoingTableHoldsOnlyRowsItCanCall).
func TestTheGoingTableHoldsOnlyRowsItCanCall(t *testing.T) {
	t.Parallel()
	TheGoingTableHoldsOnlyRowsItCanCall(t, composed(t, apptest.WithoutTestHooks()))
}

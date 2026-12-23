package api_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// The route inventory tests: each fails for a route of its kind with no entry in its list, so each
// walks the routes the composed server composed, every module's, which package api's own table
// does not hold once a module serves routes of its own. Each test's walk is package api's (its
// checker in export_test.go names the function that holds it, beside the list it reads).

// composed is the routes the composed server composed, every module's, with the test hooks in
// unless options leave them out (apptest.WithoutTestHooks).
func composed(t *testing.T, options ...apptest.Option) []api.Route {
	t.Helper()
	server := apptest.New(t, options...)
	routes := make([]api.Route, len(server.Composed))
	for index, route := range server.Composed {
		routes[index] = route.Route
	}
	return routes
}

// TestRoutesTablePinsEveryRegisteredRoute holds the composed routes, with and without the test
// hooks, to the table's registration (routesTablePinsEveryRegisteredRoute).
func TestRoutesTablePinsEveryRegisteredRoute(t *testing.T) {
	t.Parallel()
	api.RoutesTablePinsEveryRegisteredRoute(t, composed(t, apptest.WithoutTestHooks()), composed(t))
}

// TestOpenAPIDocumentMarksEveryTestHookAndNothingElse holds each document's marks to the composed
// routes the test hooks add (openAPIDocumentMarksEveryTestHookAndNothingElse).
func TestOpenAPIDocumentMarksEveryTestHookAndNothingElse(t *testing.T) {
	t.Parallel()
	api.OpenAPIDocumentMarksEveryTestHookAndNothingElse(t, composed(t, apptest.WithoutTestHooks()), composed(t))
}

// TestEveryGETRowHasADrive holds the drives to every composed GET route (everyGETRowHasADrive).
func TestEveryGETRowHasADrive(t *testing.T) {
	t.Parallel()
	api.EveryGETRowHasADrive(t, composed(t))
}

// TestEveryV2CreateStoresItsNode calls every composed /api/v2 create (everyV2CreateStoresItsNode).
func TestEveryV2CreateStoresItsNode(t *testing.T) {
	t.Parallel()
	api.EveryV2CreateStoresItsNode(t, composed(t))
}

// TestEveryCreateStoresItsNode calls every composed POST route a declaration classes as a write
// (everyCreateStoresItsNode).
func TestEveryCreateStoresItsNode(t *testing.T) {
	t.Parallel()
	api.EveryCreateStoresItsNode(t, composed(t))
}

// TestEveryAnswersRouteHasAnEqualityRow holds the as_of harness's rows to the composed routes of
// kind answers (everyAnswersRouteHasAnEqualityRow).
func TestEveryAnswersRouteHasAnEqualityRow(t *testing.T) {
	t.Parallel()
	api.EveryAnswersRouteHasAnEqualityRow(t, composed(t))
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

// TestEveryGETRowNamesItsAsOfKind holds every composed GET route to an as_of kind
// (everyGETRowNamesItsAsOfKind).
func TestEveryGETRowNamesItsAsOfKind(t *testing.T) {
	t.Parallel()
	api.EveryGETRowNamesItsAsOfKind(t, composed(t))
}

// TestTheAsOfKindsAreThePlansTable holds the composed routes of kind answers to the plan's table
// (theAsOfKindsAreThePlansTable).
func TestTheAsOfKindsAreThePlansTable(t *testing.T) {
	t.Parallel()
	api.TheAsOfKindsAreThePlansTable(t, composed(t))
}

// TestV2RouteTour tours every composed /api/v2 route (v2RouteTour).
func TestV2RouteTour(t *testing.T) {
	t.Parallel()
	api.V2RouteTour(t, composed(t))
}

// TestV2RouteTourRefusalsAreListedOnTheirOperations sends the tour's refusals to the composed
// routes (v2RouteTourRefusalsAreListedOnTheirOperations).
func TestV2RouteTourRefusalsAreListedOnTheirOperations(t *testing.T) {
	t.Parallel()
	api.V2RouteTourRefusalsAreListedOnTheirOperations(t, composed(t))
}

// TestV2Refusals holds the composed /api/v2 routes to their refusals (v2Refusals).
func TestV2Refusals(t *testing.T) {
	t.Parallel()
	api.V2Refusals(t, composed(t))
}

// TestEveryResolvingIDRouteAnswersTheNotFoundItNames drives every composed route that resolves an
// id (everyResolvingIDRouteAnswersTheNotFoundItNames).
func TestEveryResolvingIDRouteAnswersTheNotFoundItNames(t *testing.T) {
	t.Parallel()
	api.EveryResolvingIDRouteAnswersTheNotFoundItNames(t, composed(t))
}

// TestEveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken holds every composed
// route that creates or approves a credential to the inventory
// (everyRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken).
func TestEveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken(t *testing.T) {
	t.Parallel()
	api.EveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken(t, composed(t, apptest.WithoutTestHooks()))
}

// TestEveryRouteKeyedByADocumentHasItsDeletedAnswer holds every composed route keyed by a document
// to its deleted answer (everyRouteKeyedByADocumentHasItsDeletedAnswer).
func TestEveryRouteKeyedByADocumentHasItsDeletedAnswer(t *testing.T) {
	t.Parallel()
	api.EveryRouteKeyedByADocumentHasItsDeletedAnswer(t, composed(t, apptest.WithoutTestHooks()))
}

// TestTheTagLayerServesTheseV1Reads holds the composed /api/v1 reads the tag layer serves to its
// list (theTagLayerServesTheseV1Reads).
func TestTheTagLayerServesTheseV1Reads(t *testing.T) {
	t.Parallel()
	api.TheTagLayerServesTheseV1Reads(t, composed(t))
}

// TestTheV1ConditionalReadsAnswerAnETagAndA304 reads each tagged /api/v1 read at its composed route
// (theV1ConditionalReadsAnswerAnETagAndA304).
func TestTheV1ConditionalReadsAnswerAnETagAndA304(t *testing.T) {
	t.Parallel()
	api.TheV1ConditionalReadsAnswerAnETagAndA304(t, composed(t, apptest.WithoutTestHooks()))
}

// TestTheV2TableKeepsTheOneShape holds every composed /api/v2 route to the shape rules
// (theV2TableKeepsTheOneShape).
func TestTheV2TableKeepsTheOneShape(t *testing.T) {
	t.Parallel()
	api.TheV2TableKeepsTheOneShape(t, composed(t, apptest.WithoutTestHooks()))
}

// TestTheShapeRulesRefuseTheV1Rows runs the shape rules on the composed /api/v1 rows
// (theShapeRulesRefuseTheV1Rows).
func TestTheShapeRulesRefuseTheV1Rows(t *testing.T) {
	t.Parallel()
	api.TheShapeRulesRefuseTheV1Rows(t, composed(t, apptest.WithoutTestHooks()))
}

// TestTheBrokerCallsDeclareEveryRefusalTheBrokerAnswers holds every composed /api/v2 route that
// relays to the broker to its calls (theBrokerCallsDeclareEveryRefusalTheBrokerAnswers).
func TestTheBrokerCallsDeclareEveryRefusalTheBrokerAnswers(t *testing.T) {
	t.Parallel()
	api.TheBrokerCallsDeclareEveryRefusalTheBrokerAnswers(t, composed(t))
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

// TestTheStoreAddsNoReachAndNoReadChangesShape holds the composed routes, with and without the test
// hooks, to their reach and their shapes (theStoreAddsNoReachAndNoReadChangesShape).
func TestTheStoreAddsNoReachAndNoReadChangesShape(t *testing.T) {
	t.Parallel()
	api.TheStoreAddsNoReachAndNoReadChangesShape(t, composed(t, apptest.WithoutTestHooks()), composed(t))
}

// TestEveryRouteAnsweringAnIssueCarriesItsDueDate holds every composed route that answers an issue
// to its due date (everyRouteAnsweringAnIssueCarriesItsDueDate).
func TestEveryRouteAnsweringAnIssueCarriesItsDueDate(t *testing.T) {
	t.Parallel()
	api.EveryRouteAnsweringAnIssueCarriesItsDueDate(t, composed(t, apptest.WithoutTestHooks()))
}

// TestEveryProjectAddressHasAnAddressedWrite holds the address of every composed project write to a
// row of addressedWrites (everyProjectAddressHasAnAddressedWrite).
func TestEveryProjectAddressHasAnAddressedWrite(t *testing.T) {
	t.Parallel()
	api.EveryProjectAddressHasAnAddressedWrite(t, composed(t))
}

// TestEveryAnswerThatCanHoldAReplyBlockCarriesItsQuote holds every answer of a composed route that
// can hold a reply_block to its quote (everyAnswerThatCanHoldAReplyBlockCarriesItsQuote).
func TestEveryAnswerThatCanHoldAReplyBlockCarriesItsQuote(t *testing.T) {
	t.Parallel()
	api.EveryAnswerThatCanHoldAReplyBlockCarriesItsQuote(t, composed(t))
}

// TestAV1OnlyRowOutsideTheFrozenListFails holds the composed /api/v1-only rows to the frozen list
// (aV1OnlyRowOutsideTheFrozenListFails).
func TestAV1OnlyRowOutsideTheFrozenListFails(t *testing.T) {
	t.Parallel()
	api.AV1OnlyRowOutsideTheFrozenListFails(t, composed(t, apptest.WithoutTestHooks()))
}

// TestAwaitingV2RoutesMatchTheAwaitingList holds the composed /api/v1-only rows that name no
// successor to the awaiting list (awaitingV2RoutesMatchTheAwaitingList).
func TestAwaitingV2RoutesMatchTheAwaitingList(t *testing.T) {
	t.Parallel()
	api.AwaitingV2RoutesMatchTheAwaitingList(t, composed(t, apptest.WithoutTestHooks()))
}

// TestEveryV1RowNamesItsV2Route holds each composed /api/v1-only row to its /api/v2 route
// (everyV1RowNamesItsV2Route).
func TestEveryV1RowNamesItsV2Route(t *testing.T) {
	t.Parallel()
	api.EveryV1RowNamesItsV2Route(t, composed(t, apptest.WithoutTestHooks()))
}

// TestTheV2GoingTableIsTheSuccessorsOfTheV1Table holds the /api/v2 going table to the successors of
// the composed /api/v1 rows (theV2GoingTableIsTheSuccessorsOfTheV1Table).
//
//nolint:paralleltest // its subtests add a tool's rows to goingToolRoutesV2, the table every server of the package reads at Register.
func TestTheV2GoingTableIsTheSuccessorsOfTheV1Table(t *testing.T) {
	api.TheV2GoingTableIsTheSuccessorsOfTheV1Table(t, composed(t, apptest.WithoutTestHooks()))
}

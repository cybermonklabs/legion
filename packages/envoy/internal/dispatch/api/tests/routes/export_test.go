//go:build testhooks

package routes_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

// RouteDescription is the description the route's declaration states.
func RouteDescription(route core.Route) string { return core.RouteRouteForTest(&route).Description }

// CallerAuth is the auth the route indexes print for a caller rule.
func CallerAuth(rule core.Caller) string { return requestkit.CallerRuleAuthForTest(rule) }

// EveryEventStreamIsAsked is TestEveryEventStreamIsAskedForItsCaller's check.
func EveryEventStreamIsAsked(t *testing.T, hooked []core.Route) {
	everyEventStreamIsAsked(t, api.ComposedRoutesForTest(hooked, nil))
}

// EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen is the walk of
// TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen1 and the three after it.
func EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t *testing.T, hooked []core.Route, group int) {
	everyAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, tableInventory(t, api.ComposedRoutesForTest(hooked, nil)), group, equalityGroups)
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
	theStoreAddsNoReachAndNoReadChangesShape(t, api.ComposedRoutesForTest(served, nil))
}

// TheGoingTableHoldsOnlyRowsItCanCall is TestTheGoingTableHoldsOnlyRowsItCanCall's walk.
func TheGoingTableHoldsOnlyRowsItCanCall(t *testing.T, served []core.Route) {
	theGoingTableHoldsOnlyRowsItCanCall(t, api.ComposedRoutesForTest(served, nil))
}

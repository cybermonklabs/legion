//go:build testhooks

package api_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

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

// TestEveryKeyedCreateReplaysWithoutAnotherCreation sends every composed keyed route that creates
// something its create, the same create again and another body under the same key
// (everyKeyedCreateReplaysWithoutAnotherCreation).
func TestEveryKeyedCreateReplaysWithoutAnotherCreation(t *testing.T) {
	t.Parallel()
	api.EveryKeyedCreateReplaysWithoutAnotherCreation(t, composed(t, apptest.WithoutTestHooks()))
}

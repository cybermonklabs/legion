//go:build testhooks

package api

import (
	"testing"
)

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

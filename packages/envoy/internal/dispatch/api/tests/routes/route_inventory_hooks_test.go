//go:build testhooks

package routes_test

import (
	"testing"
)

// TestV2RouteTour tours every composed /api/v2 route (v2RouteTour).
func TestV2RouteTour(t *testing.T) {
	t.Parallel()
	V2RouteTour(t, composed(t))
}

// TestV2RouteTourRefusalsAreListedOnTheirOperations1 and the two after it send the tour's refusals
// to the composed routes, a third each (v2RouteTourRefusalsAreListedOnTheirOperations). They are
// tests of their own, since the clock of one test runs on while a part of it waits for a free slot.
func TestV2RouteTourRefusalsAreListedOnTheirOperations1(t *testing.T) {
	t.Parallel()
	V2RouteTourRefusalsAreListedOnTheirOperations(t, composed(t), 0)
}

// TestV2RouteTourRefusalsAreListedOnTheirOperations2 sends the second third.
func TestV2RouteTourRefusalsAreListedOnTheirOperations2(t *testing.T) {
	t.Parallel()
	V2RouteTourRefusalsAreListedOnTheirOperations(t, composed(t), 1)
}

// TestV2RouteTourRefusalsAreListedOnTheirOperations3 sends the last third.
func TestV2RouteTourRefusalsAreListedOnTheirOperations3(t *testing.T) {
	t.Parallel()
	V2RouteTourRefusalsAreListedOnTheirOperations(t, composed(t), 2)
}

// TestV2Refusals holds the composed /api/v2 routes to their refusals (v2Refusals).
func TestV2Refusals(t *testing.T) {
	t.Parallel()
	V2Refusals(t, composed(t))
}

// TestEveryResolvingIDRouteAnswersTheNotFoundItNames drives every composed route that resolves an
// id (everyResolvingIDRouteAnswersTheNotFoundItNames).
func TestEveryResolvingIDRouteAnswersTheNotFoundItNames(t *testing.T) {
	t.Parallel()
	EveryResolvingIDRouteAnswersTheNotFoundItNames(t, composed(t))
}

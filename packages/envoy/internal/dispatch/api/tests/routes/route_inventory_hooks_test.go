//go:build testhooks

package routes_test

import (
	"testing"
)

// TestV2RouteTourPart1 to TestV2RouteTourPart7 tour every composed /api/v2 route (v2RouteTour), each
// the steps of its part of the route tour (tourParts).
func TestV2RouteTourPart1(t *testing.T) {
	t.Parallel()
	V2RouteTour(t, composed(t))
}

func TestV2RouteTourPart2(t *testing.T) {
	t.Parallel()
	V2RouteTour(t, composed(t))
}

func TestV2RouteTourPart3(t *testing.T) {
	t.Parallel()
	V2RouteTour(t, composed(t))
}

func TestV2RouteTourPart4(t *testing.T) {
	t.Parallel()
	V2RouteTour(t, composed(t))
}

func TestV2RouteTourPart5(t *testing.T) {
	t.Parallel()
	V2RouteTour(t, composed(t))
}

func TestV2RouteTourPart6(t *testing.T) {
	t.Parallel()
	V2RouteTour(t, composed(t))
}

func TestV2RouteTourPart7(t *testing.T) {
	t.Parallel()
	V2RouteTour(t, composed(t))
}

// TestV2RouteTourRefusalsAreListedOnTheirOperationsPart1 to
// TestV2RouteTourRefusalsAreListedOnTheirOperationsPart7 send the tour's refusals to the composed
// routes (v2RouteTourRefusalsAreListedOnTheirOperations), each those of its part of the route tour
// (tourParts).
func TestV2RouteTourRefusalsAreListedOnTheirOperationsPart1(t *testing.T) {
	t.Parallel()
	V2RouteTourRefusalsAreListedOnTheirOperations(t, composed(t))
}

func TestV2RouteTourRefusalsAreListedOnTheirOperationsPart2(t *testing.T) {
	t.Parallel()
	V2RouteTourRefusalsAreListedOnTheirOperations(t, composed(t))
}

func TestV2RouteTourRefusalsAreListedOnTheirOperationsPart3(t *testing.T) {
	t.Parallel()
	V2RouteTourRefusalsAreListedOnTheirOperations(t, composed(t))
}

func TestV2RouteTourRefusalsAreListedOnTheirOperationsPart4(t *testing.T) {
	t.Parallel()
	V2RouteTourRefusalsAreListedOnTheirOperations(t, composed(t))
}

func TestV2RouteTourRefusalsAreListedOnTheirOperationsPart5(t *testing.T) {
	t.Parallel()
	V2RouteTourRefusalsAreListedOnTheirOperations(t, composed(t))
}

func TestV2RouteTourRefusalsAreListedOnTheirOperationsPart6(t *testing.T) {
	t.Parallel()
	V2RouteTourRefusalsAreListedOnTheirOperations(t, composed(t))
}

func TestV2RouteTourRefusalsAreListedOnTheirOperationsPart7(t *testing.T) {
	t.Parallel()
	V2RouteTourRefusalsAreListedOnTheirOperations(t, composed(t))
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

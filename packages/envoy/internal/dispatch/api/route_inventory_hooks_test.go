//go:build testhooks

package api_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

// TestV2RouteTourPart1 tours the composed /api/v2 routes of the route tour's first part
// (v2RouteTour, tourParts).
func TestV2RouteTourPart1(t *testing.T) {
	t.Parallel()
	api.V2RouteTour(t, composed(t))
}

// TestV2RouteTourPart2 tours the composed /api/v2 routes of the route tour's second part.
func TestV2RouteTourPart2(t *testing.T) {
	t.Parallel()
	api.V2RouteTour(t, composed(t))
}

// TestV2RouteTourPart3 tours the composed /api/v2 routes of the route tour's third part.
func TestV2RouteTourPart3(t *testing.T) {
	t.Parallel()
	api.V2RouteTour(t, composed(t))
}

// TestV2RouteTourPart4 tours the composed /api/v2 routes of the route tour's last part, every
// route no other part names.
func TestV2RouteTourPart4(t *testing.T) {
	t.Parallel()
	api.V2RouteTour(t, composed(t))
}

// TestV2RouteTourRefusalsAreListedOnTheirOperationsPart1 sends the tour's refusals to the composed
// routes of the route tour's first part (v2RouteTourRefusalsAreListedOnTheirOperations).
func TestV2RouteTourRefusalsAreListedOnTheirOperationsPart1(t *testing.T) {
	t.Parallel()
	api.V2RouteTourRefusalsAreListedOnTheirOperations(t, composed(t))
}

// TestV2RouteTourRefusalsAreListedOnTheirOperationsPart2 sends the tour's refusals to the composed
// routes of the route tour's second part.
func TestV2RouteTourRefusalsAreListedOnTheirOperationsPart2(t *testing.T) {
	t.Parallel()
	api.V2RouteTourRefusalsAreListedOnTheirOperations(t, composed(t))
}

// TestV2RouteTourRefusalsAreListedOnTheirOperationsPart3 sends the tour's refusals to the composed
// routes of the route tour's third part.
func TestV2RouteTourRefusalsAreListedOnTheirOperationsPart3(t *testing.T) {
	t.Parallel()
	api.V2RouteTourRefusalsAreListedOnTheirOperations(t, composed(t))
}

// TestV2RouteTourRefusalsAreListedOnTheirOperationsPart4 sends the tour's refusals to the composed
// routes of the route tour's last part.
func TestV2RouteTourRefusalsAreListedOnTheirOperationsPart4(t *testing.T) {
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

//go:build testhooks

package routes_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// V2RouteTour is TestV2RouteTour's walk.
func V2RouteTour(t *testing.T, hooked []core.Route) {
	v2RouteTour(t, tableInventory(t, api.ComposedRoutesForTest(hooked, nil)))
}

// V2RouteTourRefusalsAreListedOnTheirOperations is
// TestV2RouteTourRefusalsAreListedOnTheirOperations's walk.
func V2RouteTourRefusalsAreListedOnTheirOperations(t *testing.T, hooked []core.Route) {
	v2RouteTourRefusalsAreListedOnTheirOperations(t, tableInventory(t, api.ComposedRoutesForTest(hooked, nil)))
}

// V2Refusals is TestV2Refusals' walk.
func V2Refusals(t *testing.T, hooked []core.Route) {
	v2Refusals(t, tableInventory(t, api.ComposedRoutesForTest(hooked, nil)))
}

// EveryResolvingIDRouteAnswersTheNotFoundItNames is
// TestEveryResolvingIDRouteAnswersTheNotFoundItNames's walk.
func EveryResolvingIDRouteAnswersTheNotFoundItNames(t *testing.T, hooked []core.Route) {
	everyResolvingIDRouteAnswersTheNotFoundItNames(t, tableInventory(t, api.ComposedRoutesForTest(hooked, nil)))
}

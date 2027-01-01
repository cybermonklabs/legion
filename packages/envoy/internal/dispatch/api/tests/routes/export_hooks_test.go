//go:build testhooks

package routes_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// V2RouteTour is TestV2RouteTour's walk.
func V2RouteTour(t *testing.T, hooked []core.Route) {
	v2RouteTour(t, api.ComposedRoutesForTest(hooked, nil))
}

// V2RouteTourRefusalsAreListedOnTheirOperations is the walk of one of
// TestV2RouteTourRefusalsAreListedOnTheirOperations1 to 3.
func V2RouteTourRefusalsAreListedOnTheirOperations(t *testing.T, hooked []core.Route, group int) {
	v2RouteTourRefusalsAreListedOnTheirOperations(t, api.ComposedRoutesForTest(hooked, nil), group)
}

// V2Refusals is TestV2Refusals' walk.
func V2Refusals(t *testing.T, hooked []core.Route) {
	v2Refusals(t, api.ComposedRoutesForTest(hooked, nil))
}

// EveryResolvingIDRouteAnswersTheNotFoundItNames is
// TestEveryResolvingIDRouteAnswersTheNotFoundItNames's walk.
func EveryResolvingIDRouteAnswersTheNotFoundItNames(t *testing.T, hooked []core.Route) {
	everyResolvingIDRouteAnswersTheNotFoundItNames(t, api.ComposedRoutesForTest(hooked, nil))
}

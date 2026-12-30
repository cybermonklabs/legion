//go:build testhooks

package apptest

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
)

// RegisterModules mounts Dispatch's module list for a request-level test.
func RegisterModules(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
	return app.Build(app.Modules(), deps).MountForTest(mux, lifetime)
}

// Table lists every route of Dispatch's module list, for a test that covers the table's routes.
func Table(hooks bool) []core.ApiRouteForTest {
	composition := app.Build(app.Modules(), core.Deps{TestHooks: testHooks(hooks)})
	if len(composition.Faults) > 0 {
		panic("the composition refused the module list: " + strings.Join(composition.Faults, "; "))
	}
	routes := make([]core.ApiRouteForTest, len(composition.Routes))
	for index, route := range composition.Routes {
		routes[index] = route.Route.Route
	}
	return routes
}

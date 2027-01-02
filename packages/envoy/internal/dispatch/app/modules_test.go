//go:build testhooks

package app_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var everyRouteDeps = core.Deps{TestHooks: core.TestHooks{Enabled: true}}

// TestEveryRouteResolvesItsPolicy holds every route the module list composes, the test hooks
// among them, to a resolved policy: a GET states its read class and a write its write scope, with
// no module default deciding either, so the composition refuses none of them.
func TestEveryRouteResolvesItsPolicy(t *testing.T) {
	t.Parallel()
	composed, faults := app.Compose(app.Modules(), everyRouteDeps)
	if len(composed) == 0 {
		t.Fatal("the module list composes no route")
	}
	if len(faults) > 0 {
		t.Errorf("the composition refused %d routes:\n\t%s", len(faults), strings.Join(faults, "\n\t"))
	}
}

// TestTheCompositionRefusesARouteOfAnotherModule: the composition refuses a route two modules
// serve, and a module line that serves another module's routes, naming the route and the modules.
func TestTheCompositionRefusesARouteOfAnotherModule(t *testing.T) {
	t.Parallel()
	composed, _ := app.Compose(app.Modules(), everyRouteDeps)
	t.Run("a route two modules declare", func(t *testing.T) {
		claimed := routeOf(t, composed, "POST /api/v2/issues")
		_, faults := app.Compose(append(app.Modules(), app.Module{
			Name:     "scratch",
			Bindings: func(core.Deps) []core.Route { return []core.Route{claimed.Route} },
		}), everyRouteDeps)
		requireFault(t, faults, "POST /api/v2/issues is declared by api and by scratch")
	})
	t.Run("a line that serves another module's routes", func(t *testing.T) {
		renamed := app.Modules()
		renamed[0].Name = "scratch"
		_, faults := app.Compose(renamed, everyRouteDeps)
		requireFault(t, faults, "scratch: POST /api/v2/issues is a route of module api")
	})
}

// TestTheCompositionRefusesARouteThatLeavesAPartOut: the composition refuses a route with no handler,
// and one whose policy and module leave its write scope or its read class undecided.
func TestTheCompositionRefusesARouteThatLeavesAPartOut(t *testing.T) {
	t.Parallel()
	composed, _ := app.Compose(app.Modules(), everyRouteDeps)
	compose := func(key string, change func(*core.RouteRow)) []string {
		route := routeOf(t, composed, key).Route
		route.ModuleForAPI, route.Defaults = "scratch", routing.Policy{}
		change(&route.Route.RouteRow)
		_, faults := app.Compose([]app.Module{{Name: "scratch", Bindings: func(core.Deps) []core.Route { return []core.Route{route} }}}, everyRouteDeps)
		return faults
	}
	const write, read = "POST /api/v2/issues/{key}/handoffs", "GET /api/v2/issues"
	for _, key := range []string{write, read} {
		if faults := compose(key, func(*core.RouteRow) {}); len(faults) > 0 {
			t.Errorf("a route that states all is refused: %q", faults)
		}
	}
	faults := compose(write, func(row *core.RouteRow) { row.Handler, row.Scope = nil, "" })
	requireFault(t, faults, "scratch: "+write+" has no handler")
	requireFault(t, faults, "scratch: "+write+" is a write with no write scope")
	requireFault(t, compose(read, func(row *core.RouteRow) { row.Read = routing.Read{} }), "scratch: "+read+" is a GET with no read class")
}

func routeOf(t *testing.T, composed []app.ComposedRoute, key string) app.ComposedRoute {
	t.Helper()
	for _, route := range composed {
		if route.Key() == key {
			return route
		}
	}
	t.Fatalf("no module composes %s", key)
	return app.ComposedRoute{}
}

func requireFault(t *testing.T, faults []string, want string) {
	t.Helper()
	if !slices.Contains(faults, want) {
		t.Errorf("the faults are %q, want them to hold %q", faults, want)
	}
}

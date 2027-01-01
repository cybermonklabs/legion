//go:build testhooks

package app_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/app"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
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

func TestTheCompositionJudgesTheEntriesOfARouteWithCases(t *testing.T) {
	t.Parallel()
	composed, _ := app.Compose(app.Modules(), everyRouteDeps)
	served := routeOf(t, composed, "POST /api/v2/issues/{key}/handoffs").Route
	compose := func(entry core.RouteRow) []string {
		route := served
		route.ModuleForAPI, route.Defaults = "scratch", routing.Policy{}
		route.Route.RouteRow = core.RouteRow{
			Method: http.MethodPost, Pattern: "/api/v2/scratch-handoffs", Cases: core.Cases{"issue": {Entry: entry}},
		}
		route.Route.MountCases()
		_, faults := app.Compose([]app.Module{{Name: "scratch", Bindings: func(core.Deps) []core.Route { return []core.Route{route} }}}, everyRouteDeps)
		return faults
	}
	if faults := compose(served.Route.RouteRow); len(faults) > 0 {
		t.Errorf("a route whose entry states all is refused: %q", faults)
	}
	bare := served.Route.RouteRow
	bare.Handler, bare.Scope = nil, ""
	faults := compose(bare)
	requireFault(t, faults, "scratch: the case issue of POST /api/v2/scratch-handoffs has no handler")
	requireFault(t, faults, "scratch: the case issue of POST /api/v2/scratch-handoffs is a write with no write scope")
}

// What a read class is asked by is the name of a route, and the name of an entry that no address
// serves any more is such a name too.
func TestTheCompositionKnowsTheReadClassOfAnEntry(t *testing.T) {
	t.Parallel()
	composed, _ := app.Compose(app.Modules(), everyRouteDeps)
	route := routeOf(t, composed, "GET /api/v2/issues/{key}/comments").Route
	entry := route.Route.RouteRow
	entry.Pattern = "/issues/{key}/scratch-comments"
	route.ModuleForAPI, route.Defaults = "scratch", routing.Policy{}
	route.Route.RouteRow = core.RouteRow{
		Method: http.MethodGet, Pattern: "/api/v2/scratch-comments", Cases: core.Cases{"issue": {Entry: entry}},
	}
	route.Route.MountCases()
	deps := app.ComposedDepsForTest([]app.Module{{Name: "scratch", Bindings: func(core.Deps) []core.Route { return []core.Route{route} }}}, everyRouteDeps)
	if read := deps.Reads("GET /api/v2/issues/{key}/scratch-comments"); read != entry.Read || read == (routing.Read{}) {
		t.Errorf("the class of the entry reads %+v, want %+v", read, entry.Read)
	}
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

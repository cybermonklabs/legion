//go:build testhooks

package apptest

import (
	"cmp"
	"context"
	"flag"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	githubroutes "github.com/sjawhar/envoy/internal/dispatch/github/routes"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// RegisterModules mounts a test's server over the module list, as a deployment mounts it, and
// answers the server it mounted. One with the test hooks serves testserver.MadeUpCases too.
func RegisterModules(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
	if !deps.TestHooks.Enabled {
		return app.MountForTest(mux, lifetime, deps)
	}
	return app.MountTableForTest(hookedRegistries())(mux, lifetime, deps)
}

// RegisterWithGitHub is RegisterModules for a test that reads or changes the hot copies of the snippet
// operations: it puts in handlers what serves github's operations on the server it mounts.
func RegisterWithGitHub(handlers **githubroutes.Handlers) func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
	return func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
		modules := app.ModulesTellingGitHub(func(built *githubroutes.Handlers) { *handlers = built })
		return app.Build(modules, deps).MountForTest(mux, lifetime)
	}
}

var hookedRegistries = sync.OnceValue(func() core.RouteRegistriesForTest {
	return testserver.RegistriesWithRows(testserver.MadeUpCases()...)
})

// WithRows mounts a server as RegisterModules does, with the test hooks and rows beside the routes of
// its table, and is that table too.
func WithRows(rows ...func(*core.Server) core.RouteRow) (testserver.RegisterServer, []core.ApiRouteForTest) {
	registries := testserver.RegistriesWithRows(slices.Concat(testserver.MadeUpCases(), rows)...)
	return app.MountTableForTest(registries), tableOf(composedOf(app.ModulesForTest(registries), true))
}

func modules(hooks bool) []app.Module {
	if !hooks {
		return app.Modules()
	}
	return app.ModulesForTest(hookedRegistries())
}

// ComposedModules is each composed route with its module, testserver.MadeUpCases among them with the
// test hooks.
func ComposedModules(hooks bool) []app.ComposedRoute { return composedOf(modules(hooks), hooks) }

func composedOf(modules []app.Module, hooks bool) []app.ComposedRoute {
	composition := app.Build(modules, core.Deps{TestHooks: core.TestHooks{Enabled: hooks}})
	if len(composition.Faults) > 0 {
		panic("the composition refused the module list: " + strings.Join(composition.Faults, "; "))
	}
	return composition.Routes
}

// Composed is ComposedModules without the modules.
func Composed(hooks bool) []core.Route {
	composed := ComposedModules(hooks)
	routes := make([]core.Route, len(composed))
	for index, route := range composed {
		routes[index] = route.Route
	}
	return routes
}

// Table binds its routes to no server: a walk that runs a route's own handler takes
// testserver.ServedRoutes in its place.
func Table(hooks bool) []core.ApiRouteForTest { return tableOf(ComposedModules(hooks)) }

func tableOf(composed []app.ComposedRoute) []core.ApiRouteForTest {
	routes := make([]core.ApiRouteForTest, len(composed))
	for index, route := range composed {
		routes[index] = route.Route.Route
	}
	return routes
}

// ReadOnlyTable is every composed route, the test hooks among them: package api's in the order of
// its own table, since the caller walk deals its lanes by position, and then each route that table
// does not hold.
func ReadOnlyTable() []core.ApiRouteForTest {
	table := Table(true)
	SortAsServed(table, api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}}))
	return table
}

// SortAsServed puts routes in the order of package api's own table on server. A route that table
// does not hold comes last.
func SortAsServed(routes []core.ApiRouteForTest, server *api.ServerForTest) {
	own := map[string]int{}
	for index, route := range api.ServerRoutesForTest(server) {
		own[RouteName(route)] = index
	}
	position := func(route core.ApiRouteForTest) int {
		if index, held := own[RouteName(route)]; held {
			return index
		}
		return len(own)
	}
	slices.SortStableFunc(routes, func(a, b core.ApiRouteForTest) int { return cmp.Compare(position(a), position(b)) })
}

// TableRoute is the composed route of name, as RouteName spells it, bound to no server.
func TableRoute(t *testing.T, name string) core.ApiRouteForTest {
	t.Helper()
	for _, route := range Table(false) {
		if RouteName(route) == name {
			return route
		}
	}
	t.Fatalf("the composition holds no route %s", name)
	return core.ApiRouteForTest{}
}

// Visits is the routes a walk has reached.
type Visits struct {
	mu      sync.Mutex
	reached map[string]bool
}

// VisitsOf is VisitsAmong over Dispatch's module list.
func VisitsOf(t *testing.T, hooks bool, inClass func(core.ApiRouteForTest) bool) *Visits {
	t.Helper()
	return VisitsAmong(t, ComposedModules(hooks), inClass)
}

// VisitsAmong holds the walk of t to the routes of composed that inClass takes: at the test's end it fails
// naming each route of the class the walk did not add, and each it added that is not of the class.
// inClass must judge the route itself. A class read from the walk's own list loses each route the
// list lost, and the walk then passes. A walk adds a route once it has sent its request or made its
// check, so a route with no input counts as missed.
func VisitsAmong(t *testing.T, composed []app.ComposedRoute, inClass func(core.ApiRouteForTest) bool) *Visits {
	t.Helper()
	return visitsOf(t, composed, func(route core.ApiRouteForTest) []core.ApiRouteForTest { return []core.ApiRouteForTest{route} }, inClass)
}

// VisitsOfEntries is VisitsOf for a walk over core.RoutesAndEntries: the class judges each entry of a
// route with cases in the place of the route, and the walk adds the entry.
func VisitsOfEntries(t *testing.T, hooks bool, inClass func(core.ApiRouteForTest) bool) *Visits {
	t.Helper()
	return visitsOf(t, ComposedModules(hooks), func(route core.ApiRouteForTest) []core.ApiRouteForTest {
		return core.RoutesAndEntries([]core.ApiRouteForTest{route})
	}, inClass)
}

func visitsOf(t *testing.T, composed []app.ComposedRoute, judged func(core.ApiRouteForTest) []core.ApiRouteForTest, inClass func(core.ApiRouteForTest) bool) *Visits {
	t.Helper()
	walk := &Visits{reached: map[string]bool{}}
	testcleanup.Add(t, func() {
		if t.Skipped() {
			return
		}
		if selected := flag.Lookup("test.run").Value.String(); strings.Contains(selected, "/") {
			t.Logf("-test.run=%s selects subtests, so the count of the routes the walk visited was not judged", selected)
			return
		}
		walk.mu.Lock()
		defer walk.mu.Unlock()
		module := map[string]string{}
		for _, route := range composed {
			for _, one := range judged(route.Route.Route) {
				if inClass(one) {
					module[RouteName(one)] = route.Module
				}
			}
		}
		var missed, outside, ofModules []string
		for name, owner := range module {
			if !walk.reached[name] {
				missed = append(missed, name+" of module "+owner)
			}
			if owner != core.ModuleAPI && owner != core.ModuleV1Legacy {
				ofModules = append(ofModules, name+" of module "+owner)
			}
		}
		for name := range walk.reached {
			if _, held := module[name]; !held {
				outside = append(outside, name)
			}
		}
		slices.Sort(missed)
		slices.Sort(outside)
		slices.Sort(ofModules)
		if len(module) == 0 {
			t.Error("the composition holds no route of the walk's class")
		}
		if len(missed) > 0 {
			t.Errorf("the walk did not visit %d composed routes of its class:\n\t%s", len(missed), strings.Join(missed, "\n\t"))
		}
		if len(outside) > 0 {
			t.Errorf("the walk visited %d routes that are not of its class:\n\t%s", len(outside), strings.Join(outside, "\n\t"))
		}
		t.Logf("the walk visited %d of the %d composed routes of its class; of modules other than api and v1legacy: %v",
			len(walk.reached), len(module), ofModules)
	})
	return walk
}

// Add marks route reached.
func (v *Visits) Add(route core.ApiRouteForTest) { v.AddNamed(RouteName(route)) }

// AddNamed marks the route of name, as RouteName spells it, reached.
func (v *Visits) AddNamed(name string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.reached[name] = true
}

// EveryRoute is the class of every composed route.
func EveryRoute(core.ApiRouteForTest) bool { return true }

// RouteName is the route's method, a space and the pattern it is served at.
func RouteName(route core.ApiRouteForTest) string { return route.Method + " " + route.Pattern }

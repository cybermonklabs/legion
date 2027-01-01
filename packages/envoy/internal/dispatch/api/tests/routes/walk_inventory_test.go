//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

type routeInventory struct {
	routes   []core.ApiRouteForTest
	register testserver.RegisterServer
	composed func(hooks bool) []app.ComposedRoute
	document []byte
	own      map[string]bool
	moduleRows
}

// sends reports whether a walk sends the route its requests. With a module's rows, a walk holds its lists over
// every composed route and sends the module's own routes alone, since the walk of the table sends the others.
func (inventory routeInventory) sends(route string) bool {
	return inventory.own == nil || inventory.own[route]
}

func (inventory routeInventory) sentSteps() []testserver.TourStep {
	return slices.DeleteFunc(slices.Clone(inventory.tour), func(step testserver.TourStep) bool { return !inventory.sends(step.Route()) })
}

type moduleRows struct {
	tour      []testserver.TourStep
	drives    map[string]apitest.RowDrive
	asOf      []testserver.AsOfRow
	v1Creates map[string]postCall
	v2Creates map[string]createCall
}

func tableInventory(t *testing.T, routes []core.ApiRouteForTest) routeInventory {
	t.Helper()
	asOf := testserver.AsOfEqualityRows
	if slices.ContainsFunc(routes, testserver.MadeUp) {
		asOf = append(slices.Clone(asOf), testserver.MadeUpAsOfRow)
	}
	drives := maps.Clone(apitest.GetWriteDrives)
	maps.Copy(drives, testserver.ReadRowDrives)
	return routeInventory{
		routes:   routes,
		register: apptest.RegisterModules,
		composed: apptest.ComposedModules,
		document: testserver.CommittedOpenAPIOf(t, core.ApiV2ForTest),
		moduleRows: moduleRows{
			tour: testserver.TourSteps(), drives: drives, asOf: asOf,
			v1Creates: postCalls, v2Creates: v2CreateCalls,
		},
	}
}

func (inventory routeInventory) with(t *testing.T, rows moduleRows) routeInventory {
	t.Helper()
	var composed []string
	for _, route := range inventory.routes {
		composed = append(composed, route.Method+" "+route.Pattern)
	}
	var named []string
	for _, step := range rows.tour {
		named = append(named, step.Route())
	}
	for _, row := range rows.asOf {
		named = append(named, row.Route)
	}
	named = slices.AppendSeq(named, maps.Keys(rows.drives))
	named = slices.AppendSeq(named, maps.Keys(rows.v2Creates))
	for _, name := range named {
		if !slices.Contains(composed, name) {
			t.Fatalf("the module gives a row of %s, which the composition does not serve", name)
		}
	}
	creates := postsThatWrite(inventory.routes)
	for name := range rows.v1Creates {
		if !slices.Contains(creates, name) {
			t.Fatalf("the module gives a create call of %s, which is no composed POST route that declares a write class", name)
		}
	}
	inventory.own = map[string]bool{}
	for _, name := range slices.AppendSeq(named, maps.Keys(rows.v1Creates)) {
		inventory.own[name] = true
	}
	inventory.tour = slices.Concat(inventory.tour, rows.tour)
	inventory.asOf = slices.Concat(inventory.asOf, rows.asOf)
	inventory.drives = joined(inventory.drives, rows.drives)
	inventory.v1Creates = joined(inventory.v1Creates, rows.v1Creates)
	inventory.v2Creates = joined(inventory.v2Creates, rows.v2Creates)
	return inventory
}

func joined[V any](table, module map[string]V) map[string]V {
	both := maps.Clone(table)
	maps.Copy(both, module)
	return both
}

func (inventory routeInventory) routeTour(t *testing.T) *testserver.RouteTour {
	t.Helper()
	return testserver.NewRouteTourServing(t, inventory.register).Walking(inventory.routes)
}

func (inventory routeInventory) visits(t *testing.T, hooks bool, inClass func(core.ApiRouteForTest) bool) *apptest.Visits {
	t.Helper()
	return apptest.VisitsAmong(t, inventory.composed(hooks), inClass)
}

func (inventory routeInventory) asOfRig(t *testing.T, options testserver.TestServerOptions) *testserver.AsOfRig {
	t.Helper()
	options.Register = inventory.register
	return testserver.NewTracedAsOfRig(t, options)
}

func postsThatWrite(routes []core.ApiRouteForTest) []string {
	var posts []string
	for _, route := range declarationsOf(routes) {
		if route.Method == http.MethodPost && route.WriteClass != "" {
			posts = append(posts, route.Method+" "+route.Pattern)
		}
	}
	slices.Sort(posts)
	return posts
}

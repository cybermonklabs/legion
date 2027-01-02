//go:build testhooks

package routes_test

import (
	"maps"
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
	return routeInventory{
		routes:     routes,
		register:   apptest.RegisterModules,
		composed:   apptest.ComposedModules,
		document:   testserver.CommittedOpenAPIOf(t, core.ApiV2ForTest),
		moduleRows: moduleRows{tour: testserver.TourSteps(), asOf: asOf, v1Creates: postCalls, v2Creates: v2CreateCalls},
	}
}

func (inventory routeInventory) with(rows moduleRows) routeInventory {
	inventory.own = map[string]bool{}
	for _, step := range rows.tour {
		inventory.own[step.Route()] = true
	}
	for _, row := range rows.asOf {
		inventory.own[row.Route] = true
	}
	for _, names := range [][]string{slices.Collect(maps.Keys(rows.drives)), slices.Collect(maps.Keys(rows.v1Creates)), slices.Collect(maps.Keys(rows.v2Creates))} {
		for _, name := range names {
			inventory.own[name] = true
		}
	}
	inventory.tour = slices.Concat(inventory.tour, rows.tour)
	inventory.drives = rows.drives
	inventory.asOf = slices.Concat(inventory.asOf, rows.asOf)
	inventory.v1Creates = joined(inventory.v1Creates, rows.v1Creates)
	inventory.v2Creates = joined(inventory.v2Creates, rows.v2Creates)
	return inventory
}

func joined[V any](table, module map[string]V) map[string]V {
	both := maps.Clone(table)
	maps.Copy(both, module)
	return both
}

func (inventory routeInventory) sends(route string) bool {
	return inventory.own == nil || inventory.own[route]
}

func (inventory routeInventory) sentSteps() []testserver.TourStep {
	return slices.DeleteFunc(slices.Clone(inventory.tour), func(step testserver.TourStep) bool { return !inventory.sends(step.Route()) })
}

func (inventory routeInventory) routeTour(t *testing.T) *testserver.RouteTour {
	t.Helper()
	return testserver.NewRouteTourServing(t, inventory.register)
}

func (inventory routeInventory) asOfRig(t *testing.T, options testserver.TestServerOptions) *testserver.AsOfRig {
	t.Helper()
	options.Register = inventory.register
	return testserver.NewTracedAsOfRig(t, options)
}

func (inventory routeInventory) visits(t *testing.T, hooks bool, inClass func(core.ApiRouteForTest) bool) *apptest.Visits {
	t.Helper()
	return apptest.VisitsAmong(t, inventory.composed(hooks), inClass)
}

func (inventory routeInventory) visitsOfEntries(t *testing.T, hooks bool, inClass func(core.ApiRouteForTest) bool) *apptest.Visits {
	t.Helper()
	var answering []app.ComposedRoute
	for _, route := range inventory.composed(hooks) {
		answering = append(answering, route.Answering()...)
	}
	return apptest.VisitsAmong(t, answering, inClass)
}

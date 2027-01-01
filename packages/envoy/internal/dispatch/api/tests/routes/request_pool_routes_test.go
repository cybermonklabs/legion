//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const ownerPoolRoutes = "../../testdata/owner-pool-routes"

// TestEachRouteRunsOnTheRequestPoolOrIsListed takes every route from its own declaration. One whose sight class answers a
// limited member has to set OnRequestPool, or FullMembersOnly, or have a line in testdata/owner-pool-routes/, which has one
// file for each module. The lists only get shorter: a route that moves loses its line in the same change, and a new route or
// one that changes its class starts on the request pool. The one exception is a route that takes an Idempotency-Key. Such a
// route moves once the tables of the kept answers are closed to requests, so a new one gets a line.
func TestEachRouteRunsOnTheRequestPoolOrIsListed(t *testing.T) {
	t.Parallel()
	var routes []core.ApiRoute
	for _, route := range apptest.New(t, apptest.WithoutTestHooks()).Composed {
		routes = append(routes, route.Route.Route)
	}
	files, err := filepath.Glob(ownerPoolRoutes + "/*.txt")
	if err != nil || len(files) == 0 {
		t.Fatalf("read %s: %d files, %v", ownerPoolRoutes, len(files), err)
	}
	var listed []string
	for _, file := range files {
		lines, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		names := strings.Split(strings.TrimSuffix(string(lines), "\n"), "\n")
		if !slices.IsSorted(names) {
			t.Errorf("%s is not sorted: sort it with LC_ALL=C sort", file)
		}
		listed = append(listed, names...)
	}
	for _, fault := range requestPoolFaults(core.RoutesAndEntries(routes), listed) {
		t.Error(fault)
	}
}

func requestPoolFaults(routes []core.ApiRoute, listed []string) []string {
	var faults []string
	fault := func(name, what string) { faults = append(faults, name+" "+what) }
	waits := map[string]bool{}
	for _, name := range listed {
		if waits[name] {
			fault(name, "has two lines")
		}
		waits[name] = true
	}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		line := waits[name]
		delete(waits, name)
		switch answersLimited := slices.Contains([]routing.SightClass{routing.SightPath, routing.SightFiltered, routing.SightOwn, routing.SightProjectSettings}, route.Sight); {
		case route.OnRequestPool && route.FullMembersOnly:
			fault(name, "sets OnRequestPool and FullMembersOnly: a route that refuses every limited member stays where it is until it loses the mark")
		case route.OnRequestPool && usecases.KeyedMethodForTest(route):
			fault(name, "sets OnRequestPool and takes an Idempotency-Key: take the field out and give it a line. Such a route moves once the tables of "+
				"the kept answers are closed to requests")
		case route.OnRequestPool && line:
			fault(name, "sets OnRequestPool and has a line: take the line out")
		case line && (route.FullMembersOnly || !answersLimited):
			fault(name, fmt.Sprintf("needs no line (%s, FullMembersOnly %t): take it out", route.Sight, route.FullMembersOnly))
		case answersLimited && !route.OnRequestPool && !route.FullMembersOnly && !line && usecases.KeyedMethodForTest(route):
			fault(name, "answers a limited member and takes an Idempotency-Key: give it a line in the file of its module in "+
				"testdata/owner-pool-routes/. Such a route moves once the tables of the kept answers are closed to requests")
		case answersLimited && !route.OnRequestPool && !route.FullMembersOnly && !line:
			fault(name, "answers a limited member and runs its statements as the tables' owner: set OnRequestPool in its declaration, and ask "+
				"StoreOf for the store in its handler, as packages/envoy/ARCHITECTURE.md says (\"A route moves to the request pool\")")
		}
	}
	for name := range waits {
		fault(name, "has a line and is no route: take the line out")
	}
	slices.Sort(faults)
	return faults
}

// TestTheRequestPoolListRefusesEachFault gives the check one made-up route at a time.
func TestTheRequestPoolListRefusesEachFault(t *testing.T) {
	t.Parallel()
	route := func(method string, sight routing.SightClass, change func(*core.ApiRoute)) []core.ApiRoute {
		made := core.ApiRoute{RouteRow: core.RouteRow{Method: method, Pattern: "/api/v2/widgets", Sight: sight}}
		if change != nil {
			change(&made)
		}
		return []core.ApiRoute{made}
	}
	moved := func(route *core.ApiRoute) { route.OnRequestPool = true }
	marked := func(route *core.ApiRoute) { route.FullMembersOnly = true }
	both := func(route *core.ApiRoute) { moved(route); marked(route) }
	for _, row := range []struct {
		name   string
		routes []core.ApiRoute
		lines  int
		want   string
	}{
		{"none, a route that moved", route(http.MethodGet, routing.SightPath, moved), 0, ""},
		{"none, a route that waits", route(http.MethodGet, routing.SightPath, nil), 1, ""},
		{"none, a route for full members alone", route(http.MethodGet, routing.SightPath, marked), 0, ""},
		{"none, a class that refuses every limited member", route(http.MethodGet, routing.SightOpenOnly, nil), 0, ""},
		{"none, a write that takes no key", route(http.MethodPost, routing.SightOwn, func(route *core.ApiRoute) { moved(route); route.NoRequestKey = true }), 0, ""},
		{"a route by its path without a line", route(http.MethodGet, routing.SightPath, nil), 0, "set OnRequestPool in its declaration"},
		{"a filtered route without a line", route(http.MethodGet, routing.SightFiltered, nil), 0, "set OnRequestPool in its declaration"},
		{"a caller's own rows without a line", route(http.MethodGet, routing.SightOwn, nil), 0, "set OnRequestPool in its declaration"},
		{"a project's settings without a line", route(http.MethodGet, routing.SightProjectSettings, nil), 0, "set OnRequestPool in its declaration"},
		{"a write with a key without a line", route(http.MethodPost, routing.SightPath, nil), 0, "give it a line in the file of its module"},
		{"a write without a key and without a line", route(http.MethodPost, routing.SightPath, func(route *core.ApiRoute) { route.NoRequestKey = true }), 0, "set OnRequestPool in its declaration"},
		{"moved, with its line", route(http.MethodGet, routing.SightPath, moved), 1, "take the line out"},
		{"moved and for full members alone", route(http.MethodGet, routing.SightPath, both), 0, "sets OnRequestPool and FullMembersOnly"},
		{"moved, with a key", route(http.MethodPost, routing.SightPath, moved), 0, "take the field out and give it a line"},
		{"for full members alone, with a line", route(http.MethodGet, routing.SightPath, marked), 1, "needs no line"},
		{"a class that refuses, with a line", route(http.MethodGet, routing.SightOpenOnly, nil), 1, "needs no line"},
		{"two lines", route(http.MethodGet, routing.SightPath, nil), 2, "has two lines"},
		{"a line and no route", nil, 1, "is no route"},
	} {
		listed := slices.Repeat([]string{http.MethodGet + " /api/v2/widgets"}, row.lines)
		faults := requestPoolFaults(row.routes, listed)
		if row.want == "" && len(faults) > 0 || row.want != "" && (len(faults) != 1 || !strings.Contains(faults[0], row.want)) {
			t.Errorf("%s: the faults are %q, want one that says %q", row.name, faults, row.want)
		}
	}
}

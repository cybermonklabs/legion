//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var ownerPoolRoutes = routeList{dir: "../../testdata/owner-pool-routes", root: "/api"}

// TestEachRouteRunsOnTheRequestPoolOrIsListed takes every route from its own declaration. One whose sight class answers a
// limited member has to set OnRequestPool, or FullMembersOnly, or have an empty file in testdata/owner-pool-routes/, named as
// those of testdata/v1-routes/ are. A route that moves loses its file in the same change, and a new route gets none, which the
// test can't tell from an old one. The one exception is a route that takes an Idempotency-Key. Such a route moves once the
// tables of the kept answers are closed to requests, so a new one gets a file.
func TestEachRouteRunsOnTheRequestPoolOrIsListed(t *testing.T) {
	t.Parallel()
	var routes []core.ApiRoute
	for _, route := range apptest.New(t, apptest.WithoutTestHooks()).Composed {
		routes = append(routes, route.Route.Route)
	}
	for _, fault := range requestPoolFaults(core.RoutesAndEntries(routes), listedRoutes(t, ownerPoolRoutes)) {
		t.Error(fault)
	}
}

func requestPoolFaults(routes []core.ApiRoute, listed []string) []string {
	var faults []string
	fault := func(name, what string) { faults = append(faults, name+" "+what) }
	waits := map[string]bool{}
	for _, name := range listed {
		waits[name] = true
	}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		file := waits[name]
		delete(waits, name)
		switch answersLimited := slices.Contains([]routing.SightClass{routing.SightPath, routing.SightFiltered, routing.SightOwn, routing.SightProjectSettings}, route.Sight); {
		case route.OnRequestPool && route.FullMembersOnly:
			fault(name, "sets OnRequestPool and FullMembersOnly: a route that refuses every limited member stays where it is until it loses the mark")
		case route.OnRequestPool && usecases.KeyedMethodForTest(route):
			fault(name, "sets OnRequestPool and takes an Idempotency-Key: take the field out and add "+ownerPoolFile(name)+". Such a route moves once "+
				"the tables of the kept answers are closed to requests")
		case route.RunsNoStatement && !route.OnRequestPool:
			fault(name, "sets RunsNoStatement without OnRequestPool: the field says that a route on the request pool needs no connection of it")
		case route.OnRequestPool && file:
			fault(name, "sets OnRequestPool and has a file: delete "+ownerPoolFile(name))
		case file && (route.FullMembersOnly || !answersLimited):
			fault(name, fmt.Sprintf("needs no file (%s, FullMembersOnly %t): delete %s", route.Sight, route.FullMembersOnly, ownerPoolFile(name)))
		case answersLimited && !route.OnRequestPool && !route.FullMembersOnly && !file && usecases.KeyedMethodForTest(route):
			fault(name, "answers a limited member and takes an Idempotency-Key: add the empty file "+ownerPoolFile(name)+
				". Such a route moves once the tables of the kept answers are closed to requests")
		case answersLimited && !route.OnRequestPool && !route.FullMembersOnly && !file:
			fault(name, "answers a limited member and runs its statements as the tables' owner: set OnRequestPool in its declaration, and ask "+
				"StoreOf for the store in its handler, as packages/envoy/ARCHITECTURE.md says (\"A route moves to the request pool\")")
		}
	}
	for name := range waits {
		fault(name, "has a file and is no route: delete "+ownerPoolFile(name))
	}
	slices.Sort(faults)
	return faults
}

func ownerPoolFile(name string) string {
	return "testdata/owner-pool-routes/" + url.PathEscape(name)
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
		file   bool
		want   string
	}{
		{"none, a route that moved", route(http.MethodGet, routing.SightPath, moved), false, ""},
		{"none, a route that waits", route(http.MethodGet, routing.SightPath, nil), true, ""},
		{"none, a route for full members alone", route(http.MethodGet, routing.SightPath, marked), false, ""},
		{"none, a class that refuses every limited member", route(http.MethodGet, routing.SightOpenOnly, nil), false, ""},
		{"none, a write that takes no key", route(http.MethodPost, routing.SightOwn, func(route *core.ApiRoute) { moved(route); route.NoRequestKey = true }), false, ""},
		{"a route by its path without a file", route(http.MethodGet, routing.SightPath, nil), false, "set OnRequestPool in its declaration"},
		{"a filtered route without a file", route(http.MethodGet, routing.SightFiltered, nil), false, "set OnRequestPool in its declaration"},
		{"a caller's own rows without a file", route(http.MethodGet, routing.SightOwn, nil), false, "set OnRequestPool in its declaration"},
		{"a project's settings without a file", route(http.MethodGet, routing.SightProjectSettings, nil), false, "set OnRequestPool in its declaration"},
		{"a write with a key without a file", route(http.MethodPost, routing.SightPath, nil), false, "add the empty file"},
		{"a write without a key and without a file", route(http.MethodPost, routing.SightPath, func(route *core.ApiRoute) { route.NoRequestKey = true }), false, "set OnRequestPool in its declaration"},
		{"moved, with its file", route(http.MethodGet, routing.SightPath, moved), true, "has a file: delete"},
		{"moved and for full members alone", route(http.MethodGet, routing.SightPath, both), false, "sets OnRequestPool and FullMembersOnly"},
		{"moved, with a key", route(http.MethodPost, routing.SightPath, moved), false, "take the field out and add"},
		{"for full members alone, with a file", route(http.MethodGet, routing.SightPath, marked), true, "needs no file"},
		{"a class that refuses, with a file", route(http.MethodGet, routing.SightOpenOnly, nil), true, "needs no file"},
		{"without a statement, off the request pool", route(http.MethodGet, routing.SightOpenOnly, func(route *core.ApiRoute) { route.RunsNoStatement = true }), false, "sets RunsNoStatement without OnRequestPool"},
		{"a file and no route", nil, true, "is no route"},
	} {
		var listed []string
		if row.file {
			listed = []string{http.MethodGet + " /api/v2/widgets"}
		}
		faults := requestPoolFaults(row.routes, listed)
		if row.want == "" && len(faults) > 0 || row.want != "" && (len(faults) != 1 || !strings.Contains(faults[0], row.want)) {
			t.Errorf("%s: the faults are %q, want one that says %q", row.name, faults, row.want)
		}
	}
}

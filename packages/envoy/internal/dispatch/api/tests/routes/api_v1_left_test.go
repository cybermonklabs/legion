//go:build testhooks

package routes_test

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

// TestTheServedV1RoutesAreTheListedOnes holds the /api/v1 routes a deployment serves to the files
// of testdata/v1-routes/, one empty file for each route, named by the route's escaped method and
// pattern, so that two pull requests that delete different routes change different files. The file
// of a route that goes moves to testdata/v1-ended/, so that nobody brings the route back unseen.
func TestTheServedV1RoutesAreTheListedOnes(t *testing.T) {
	t.Parallel()
	listed, served, allowed := listedRoutes(t, v1Left), servedRoutes(t, "/api/v1"), goingAllowed(t)
	for _, name := range served {
		switch file := url.PathEscape(name); {
		case slices.Contains(routes.AwaitedAPIV1Routes, name):
			t.Errorf("%s is served now: take it off routes.AwaitedAPIV1Routes and list it as the empty file testdata/v1-routes/%s", name, file)
		case !slices.Contains(listed, name) && !slices.Contains(allowed, name):
			t.Errorf("%s is served and no file of testdata/v1-routes lists it: /api/v1 takes no new route, so serve it under /api/v2 alone", name)
		}
	}
	for _, fault := range movedFaults(v1Left, v1Ended, served, listed, listedRoutes(t, v1Ended), allowed, noEndedFile) {
		t.Error(fault)
	}
}

// TestTheLogNamesAnEndedRouteThatIsCalled holds that the access log keeps the fixed words of each route
// of testdata/v1-ended/ and routes/v2/ended/, so that a line shows which of them an old program calls.
func TestTheLogNamesAnEndedRouteThatIsCalled(t *testing.T) {
	t.Parallel()
	placeholder := regexp.MustCompile(`\{[^}]*\}`)
	for _, route := range slices.Concat(listedRoutes(t, v1Ended), listedRoutes(t, v2Ended)) {
		_, pattern, _ := strings.Cut(route, " ")
		called := placeholder.ReplaceAllLiteralString(pattern, "0190b6a1-7c3e-7d52-9f4e-2a1b3c4d5e6f")
		if logged := routes.LoggedPathForTest(called); logged != called {
			t.Errorf("a call of %s is logged as %s, want %s: endedV1Forms in routes/router.go takes the words that only an ended /api/v1 route had", route, logged, called)
		}
	}
	if logged := routes.LoggedPathForTest("/api/v2/a-planted-title"); logged != "/api/v2/{name}" {
		t.Errorf("a path that no route ever had is logged as %s, want /api/v2/{name}", logged)
	}
}

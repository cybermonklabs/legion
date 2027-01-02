//go:build testhooks

package routes_test

import (
	"slices"
	"testing"
)

// TestTheServedV1RoutesAreTheListedOnes holds the /api/v1 routes a deployment serves to the files
// of testdata/v1-routes/, one empty file for each route, named by the route's escaped method and
// pattern, so that two pull requests that delete different routes change different files. The file
// of a route that goes moves to testdata/v1-ended/, so that nobody brings the route back unseen.
func TestTheServedV1RoutesAreTheListedOnes(t *testing.T) {
	t.Parallel()
	listed, served, allowed := listedRoutes(t, v1Left), servedRoutes(t, "/api/v1"), goingAllowed(t)
	for _, name := range served {
		if !slices.Contains(listed, name) && !slices.Contains(allowed, name) {
			t.Errorf("%s is served and no file of testdata/v1-routes lists it: /api/v1 takes no new route, so serve it under /api/v2 alone", name)
		}
	}
	for _, fault := range movedFaults(v1Left, v1Ended, served, listed, listedRoutes(t, v1Ended), allowed, noEndedFile) {
		t.Error(fault)
	}
}

//go:build testhooks

package routes_test

import (
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
)

const v1RoutesDir = "../../testdata/v1-routes"

// TestTheServedV1RoutesAreTheListedOnes holds the /api/v1 routes a deployment serves to the files
// of testdata/v1-routes/, one empty file for each route, named by the route's escaped method and
// pattern, so that two pull requests that delete different routes change different files.
func TestTheServedV1RoutesAreTheListedOnes(t *testing.T) {
	t.Parallel()
	listed, served := listedRoutes(t, v1RoutesDir), servedRoutes(t, "/api/v1")
	for _, name := range served {
		switch file := url.PathEscape(name); {
		case slices.Contains(routes.AwaitedAPIV1Routes, name):
			t.Errorf("%s is served now: take it off routes.AwaitedAPIV1Routes and list it as the empty file testdata/v1-routes/%s", name, file)
		case !slices.Contains(listed, name):
			t.Errorf("%s is served and no file of testdata/v1-routes lists it: /api/v1 takes no new route, so serve it under /api/v2 alone", name)
		}
	}
	for _, name := range listed {
		if !slices.Contains(served, name) {
			t.Errorf("%s is listed and not served: delete testdata/v1-routes/%s", name, url.PathEscape(name))
		}
	}
}

func servedRoutes(t *testing.T, root string) []string {
	t.Helper()
	served := []string{}
	serve := func(method, pattern string) {
		if pattern == root || strings.HasPrefix(pattern, root+"/") {
			served = append(served, strings.TrimSpace(method+" "+pattern))
		}
	}
	for _, route := range composed(t, apptest.WithoutTestHooks()) {
		serve(route.Method(), route.Pattern())
	}
	for _, row := range routing.All() {
		serve(row.Method, row.Pattern)
	}
	return served
}

func listedRoutes(t *testing.T, dir string) []string {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	listed := make([]string, len(files))
	for index, file := range files {
		name, err := url.PathUnescape(file.Name())
		if err != nil || url.PathEscape(name) != file.Name() {
			t.Errorf("%s/%s is not the escaped name of a route, such as %s", dir, file.Name(), url.PathEscape(http.MethodGet+" /api/v1/issues"))
		}
		listed[index] = name
	}
	return listed
}

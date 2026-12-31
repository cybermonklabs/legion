//go:build testhooks

package routes_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

const v1RoutesDir = "../../testdata/v1-routes"

// TestTheServedV1RoutesAreTheListedOnes holds the /api/v1 routes a deployment serves to the lines
// of testdata/v1-routes/, one file for each directory that declares routes, so that two pull
// requests that delete the routes of different directories change different files.
func TestTheServedV1RoutesAreTheListedOnes(t *testing.T) {
	t.Parallel()
	listed := listedV1Routes(t)
	served := map[string]bool{}
	for _, route := range composed(t, apptest.WithoutTestHooks()) {
		if route.Pattern() != "/api/v1" && !strings.HasPrefix(route.Pattern(), "/api/v1/") {
			continue
		}
		name := route.Method() + " " + route.Pattern()
		served[name] = true
		if listed[name] == "" {
			t.Errorf("%s is served and no file of testdata/v1-routes lists it: /api/v1 takes no new route, so serve it under /api/v2 alone", name)
		}
	}
	for _, name := range routes.AwaitedAPIV1Routes {
		if served[name] {
			t.Errorf("%s is served and routes.AwaitedAPIV1Routes still holds it: take it off that list", name)
		}
	}
	for name, file := range listed {
		if !served[name] {
			t.Errorf("testdata/v1-routes/%s lists %s, which is not served: delete its line", file, name)
		}
	}
}

func listedV1Routes(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(v1RoutesDir, "*.txt"))
	if err != nil || len(files) == 0 {
		t.Fatalf("testdata/v1-routes holds %d lists of routes: %v", len(files), err)
	}
	listed := map[string]string{}
	for _, path := range files {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		file, lines := filepath.Base(path), strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
		if !slices.IsSorted(lines) {
			t.Errorf("testdata/v1-routes/%s is not in sorted order", file)
		}
		for _, name := range lines {
			if other, twice := listed[name]; twice {
				t.Errorf("testdata/v1-routes lists %s in %s and in %s: keep one line", name, other, file)
			}
			listed[name] = file
		}
	}
	return listed
}

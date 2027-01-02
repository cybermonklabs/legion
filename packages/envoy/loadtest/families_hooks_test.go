//go:build testhooks

package main

import (
	"net/http"
	"testing"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
)

func testHookMounts() map[dispatchapi.MountedRoute]bool { return dispatchapi.TestHookMountsForTest() }

// A mount is a test hook where the server declares it one, whatever its path: each mount the
// server declares a hook is no workload, and a mount whose path holds /_test that the server
// declares no hook is one.
func TestATestHookIsTheServersDeclarationNotItsPath(t *testing.T) {
	t.Parallel()
	declared := map[dispatchapi.MountedRoute]bool{}
	for _, route := range dispatchapi.DeclaredRoutes() {
		declared[route] = true
	}
	hooks := testHookMounts()
	if len(hooks) == 0 {
		t.Fatal("UNKNOWN: the server declares no test hook")
	}
	for route := range hooks {
		if !declared[route] {
			t.Errorf("%s %s is a test hook that the server does not mount", route.Method, route.Pattern)
		}
		if isWorkload(route) {
			t.Errorf("%s %s is a test hook the server declares, and isWorkload takes it for a workload route", route.Method, route.Pattern)
		}
	}
	unhooked := dispatchapi.MountedRoute{Method: http.MethodGet, Pattern: "/api/v2/projects/{key}/_test-plans"}
	if hooks[unhooked] {
		t.Fatalf("UNKNOWN: the server declares %s a test hook", unhooked.Pattern)
	}
	if !isWorkload(unhooked) {
		t.Errorf("isWorkload(GET %s) is false, and the server declares no hook of it", unhooked.Pattern)
	}
}

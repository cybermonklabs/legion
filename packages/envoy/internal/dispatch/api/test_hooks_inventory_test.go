//go:build testhooks

package api

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// baseHookRoutes is every test hook route of the base, 4e9b03a4, by method and pattern: each of
// its 16 hooks at its /api/v1 path and at its /api/v2/_test path, as INFRA-7385's base readings
// (hook-requests.md) sent them. dispatchd-test serves each, and the production build none.
var baseHookRoutes = []string{
	"POST /api/v1/agents/{session_id}/stream/_test/publish",
	"GET /api/v1/artifacts/_test/rooms",
	"GET /api/v1/artifacts/{id}/_test/ask-attributes",
	"GET /api/v1/artifacts/{id}/_test/room-counters",
	"POST /api/v1/artifacts/{id}/_test/hold-persistence",
	"PUT /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	"GET /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	"DELETE /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	"POST /api/v1/artifacts/_test/quiesce",
	"POST /api/v1/live/_test/disconnect",
	"POST /api/v1/live/_test/rotate",
	"GET /api/v1/messages/_test/queued",
	"POST /api/v1/settings/new-issue/_test",
	"POST /api/v1/writes/_test/slow",
	"POST /api/v1/artifacts/{id}/_test/newer-content",
	"POST /api/v1/artifacts/{id}/_test/outside-schema",
	"POST /api/v2/_test/agents/{session_id}/stream/publish",
	"GET /api/v2/_test/artifacts/rooms",
	"GET /api/v2/_test/artifacts/{id}/ask-attributes",
	"GET /api/v2/_test/artifacts/{id}/room-counters",
	"POST /api/v2/_test/artifacts/{id}/hold-persistence",
	"PUT /api/v2/_test/artifacts/{id}/live-write-pauses/{point}",
	"GET /api/v2/_test/artifacts/{id}/live-write-pauses/{point}",
	"DELETE /api/v2/_test/artifacts/{id}/live-write-pauses/{point}",
	"POST /api/v2/_test/artifacts/quiesce",
	"POST /api/v2/_test/live/disconnect",
	"POST /api/v2/_test/live/rotate",
	"GET /api/v2/_test/messages/queued",
	"POST /api/v2/_test/settings/new-issue",
	"POST /api/v2/_test/writes/slow",
	"POST /api/v2/_test/artifacts/{id}/newer-content",
	"POST /api/v2/_test/artifacts/{id}/outside-schema",
}

// testHookNamesAt is each hook of baseHookRoutes that version mounts, by its name there: at its
// /api/v1 path, or at its /api/v2/_test path.
func testHookNamesAt(version apiVersion) []string {
	prefix := versionPrefix(version) + "/"
	return slices.DeleteFunc(slices.Clone(baseHookRoutes), func(name string) bool {
		_, pattern, _ := strings.Cut(name, " ")
		return !strings.HasPrefix(pattern, prefix)
	})
}

// mountedHookRoutes names each route the table of a server built with deps mounts and the table
// of a server with the hooks off does not: the hooks deps mounts.
func mountedHookRoutes(deps Deps) map[string]bool {
	public := map[string]bool{}
	for _, route := range (&server{}).routes() {
		public[route.Method+" "+route.Pattern] = true
	}
	hooks := map[string]bool{}
	for _, route := range (&server{deps: deps}).routes() {
		if name := route.Method + " " + route.Pattern; !public[name] {
			hooks[name] = true
		}
	}
	return hooks
}

// routeNameMismatches names each route of want that got, the routes what names, does not hold,
// and each route got holds that want does not.
func routeNameMismatches(what string, got map[string]bool, want []string) []string {
	var mismatches []string
	wanted := make(map[string]bool, len(want))
	for _, name := range want {
		wanted[name] = true
		if !got[name] {
			mismatches = append(mismatches, fmt.Sprintf("%s: no %s", what, name))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if !wanted[name] {
			mismatches = append(mismatches, fmt.Sprintf("%s: %s, which the list does not name", what, name))
		}
	}
	return mismatches
}

// requireRouteNames fails t naming each mismatch of got and want (routeNameMismatches), so a set
// that loses one route and gains another fails naming both.
func requireRouteNames(t *testing.T, what string, got map[string]bool, want []string) {
	t.Helper()
	for _, mismatch := range routeNameMismatches(what, got, want) {
		t.Error(mismatch)
	}
}

// The test hooks a server with Deps.TestHooks.Enabled mounts are the base's 32 hook routes, each
// of its 16 hooks at its /api/v1 path and at its /api/v2/_test path, named one by one, and that
// server mounts every route a server with the hooks off does: a table that loses a hook and gains
// another fails naming both, where a count of its rows would pass. The sub-test is the negative
// control: a server with the hooks off mounts none of the list, and the walk names each.
func TestTheHookPathsAreEveryMountedHook(t *testing.T) {
	t.Parallel()
	if len(baseHookRoutes) != 32 {
		t.Fatalf("the list holds %d hook routes, want the base's 32", len(baseHookRoutes))
	}
	hooked := (&server{deps: Deps{TestHooks: TestHooks{Enabled: true}}}).routes()
	mounted := map[string]bool{}
	for _, route := range hooked {
		mounted[route.Method+" "+route.Pattern] = true
	}
	for _, route := range (&server{}).routes() {
		if name := route.Method + " " + route.Pattern; !mounted[name] {
			t.Errorf("the server with the test hooks on does not mount %s, which the server with them off does", name)
		}
	}
	requireRouteNames(t, "the test hooks the table mounts with Deps.TestHooks.Enabled",
		mountedHookRoutes(Deps{TestHooks: TestHooks{Enabled: true}}), baseHookRoutes)

	t.Run("a server with the hooks off mounts none of them, and the walk names each", func(t *testing.T) {
		if missed := routeNameMismatches("off", mountedHookRoutes(Deps{}), baseHookRoutes); len(missed) != len(baseHookRoutes) {
			t.Fatalf("the walk of a server with the hooks off named %d mismatches, want each of the %d hooks: %q",
				len(missed), len(baseHookRoutes), missed)
		}
	})
}

// hookCodeNames (openapi_public_test.go), the list the public documents are read against in both
// builds, is the names of the codes the testhooks build declares for its hooks alone
// (apicode.HookCodes), so a hook code added or renamed there cannot slip into a public document
// the list no longer names.
func TestTheHookCodeNamesAreTheHookCodes(t *testing.T) {
	t.Parallel()
	var declared []string
	for _, code := range apicode.HookCodes() {
		declared = append(declared, code.Name())
	}
	slices.Sort(declared)
	if listed := slices.Sorted(slices.Values(hookCodeNames)); !slices.Equal(listed, declared) {
		t.Fatalf("hookCodeNames is %q, and apicode.HookCodes names %q", listed, declared)
	}
}

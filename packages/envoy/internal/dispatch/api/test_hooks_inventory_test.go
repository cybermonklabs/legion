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

var baseHookRoutes = []string{
	"POST /api/v1/live/_test/disconnect",
	"POST /api/v1/live/_test/rotate",
	"POST /api/v1/artifacts/_test/quiesce",
	"POST /api/v1/artifacts/{id}/_test/outside-schema",
	"POST /api/v1/artifacts/{id}/_test/newer-content",
	"POST /api/v1/artifacts/{id}/_test/emptied-task",
	"POST /api/v1/artifacts/{id}/_test/stored-version",
	"POST /api/v1/artifacts/{id}/_test/block-cut",
	"POST /api/v1/agents/{session_id}/stream/_test/publish",
	"GET /api/v1/artifacts/_test/rooms",
	"GET /api/v1/artifacts/_test/schema-rechecks",
	"GET /api/v1/artifacts/{id}/_test/ask-attributes",
	"GET /api/v1/artifacts/{id}/_test/room-counters",
	"GET /api/v1/artifacts/{id}/_test/yjs-state",
	"POST /api/v1/artifacts/{id}/_test/hold-persistence",
	"PUT /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	"GET /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	"DELETE /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	"POST /api/v1/writes/_test/slow",
	"POST /api/v1/settings/new-issue/_test",
	"GET /api/v1/messages/_test/queued",
	"POST /api/v1/github/_test/age",
	"GET /api/v1/github/_test/authority",
	"POST /api/v1/issues/{key}/_test/ask-repair",
	"GET /api/v1/issues/_test/task-progress-worker",
	"PUT /api/v1/issues/_test/task-progress-worker/pause",
	"DELETE /api/v1/issues/_test/task-progress-worker/pause",
	"POST /api/v1/artifacts/{id}/_test/delete-mark",
	"GET /api/v1/artifacts/{id}/_test/hold-verdicts",
	"PUT /api/v1/artifacts/{id}/_test/socket-pauses/{point}",
	"GET /api/v1/artifacts/{id}/_test/socket-pauses/{point}",
	"DELETE /api/v1/artifacts/{id}/_test/socket-pauses/{point}",
	"PUT /api/v1/artifacts/{id}/_test/write-pauses/{point}",
	"GET /api/v1/artifacts/{id}/_test/write-pauses/{point}",
	"DELETE /api/v1/artifacts/{id}/_test/write-pauses/{point}",
	"PUT /api/v1/artifacts/_test/safe-delete",
	"POST /api/v1/issues/{key}/_test/events",
	"POST /api/v2/_test/live/disconnect",
	"POST /api/v2/_test/live/rotate",
	"POST /api/v2/_test/artifacts/quiesce",
	"POST /api/v2/_test/artifacts/{id}/outside-schema",
	"POST /api/v2/_test/artifacts/{id}/newer-content",
	"POST /api/v2/_test/artifacts/{id}/emptied-task",
	"POST /api/v2/_test/artifacts/{id}/stored-version",
	"POST /api/v2/_test/artifacts/{id}/block-cut",
	"POST /api/v2/_test/agents/{session_id}/stream/publish",
	"GET /api/v2/_test/artifacts/rooms",
	"GET /api/v2/_test/artifacts/schema-rechecks",
	"GET /api/v2/_test/artifacts/{id}/ask-attributes",
	"GET /api/v2/_test/artifacts/{id}/room-counters",
	"GET /api/v2/_test/artifacts/{id}/yjs-state",
	"POST /api/v2/_test/artifacts/{id}/hold-persistence",
	"PUT /api/v2/_test/artifacts/{id}/live-write-pauses/{point}",
	"GET /api/v2/_test/artifacts/{id}/live-write-pauses/{point}",
	"DELETE /api/v2/_test/artifacts/{id}/live-write-pauses/{point}",
	"POST /api/v2/_test/writes/slow",
	"POST /api/v2/_test/settings/new-issue",
	"GET /api/v2/_test/messages/queued",
	"POST /api/v2/_test/github/age",
	"GET /api/v2/_test/github/authority",
	"POST /api/v2/_test/issues/{key}/ask-repair",
	"GET /api/v2/_test/issues/task-progress-worker",
	"PUT /api/v2/_test/issues/task-progress-worker/pause",
	"DELETE /api/v2/_test/issues/task-progress-worker/pause",
	"POST /api/v2/_test/artifacts/{id}/delete-mark",
	"GET /api/v2/_test/artifacts/{id}/hold-verdicts",
	"PUT /api/v2/_test/artifacts/{id}/socket-pauses/{point}",
	"GET /api/v2/_test/artifacts/{id}/socket-pauses/{point}",
	"DELETE /api/v2/_test/artifacts/{id}/socket-pauses/{point}",
	"PUT /api/v2/_test/artifacts/{id}/write-pauses/{point}",
	"GET /api/v2/_test/artifacts/{id}/write-pauses/{point}",
	"DELETE /api/v2/_test/artifacts/{id}/write-pauses/{point}",
	"PUT /api/v2/_test/artifacts/safe-delete",
	"POST /api/v2/_test/issues/{key}/events",
}

func testHookNamesAt(version apiVersion) []string {
	prefix := versionPrefix(version) + "/"
	return slices.DeleteFunc(slices.Clone(baseHookRoutes), func(name string) bool {
		_, pattern, _ := strings.Cut(name, " ")
		return !strings.HasPrefix(pattern, prefix)
	})
}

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

// The test hooks a server with Deps.TestHooks.Enabled mounts are the list's 74 hook routes, each
// of its 37 hooks at its /api/v1 path and at its /api/v2/_test path, named one by one, and that
// server mounts every route a server with the hooks off does: a table that loses a hook and gains
// another fails naming both, where a count of its rows would pass. The negative control checks
// that the comparison reports both a missing route and an extra route.
func TestTheHookPathsAreEveryMountedHook(t *testing.T) {
	t.Parallel()
	if len(baseHookRoutes) != 74 {
		t.Fatalf("the list holds %d hook routes, want 74", len(baseHookRoutes))
	}
	hooksOn := (&server{deps: Deps{TestHooks: TestHooks{Enabled: true}}}).routes()
	hooksOff := (&server{}).routes()
	mounted := map[string]bool{}
	for _, route := range hooksOn {
		mounted[route.Method+" "+route.Pattern] = true
	}
	for _, route := range hooksOff {
		if name := route.Method + " " + route.Pattern; !mounted[name] {
			t.Errorf("the server with the test hooks on does not mount %s, which the server with them off does", name)
		}
	}
	hooks := map[string]bool{}
	for _, route := range openAPIHookDocumentRoutes(hooksOn) {
		hooks[route.Method+" "+route.Pattern] = true
	}
	requireRouteNames(t, "the test hooks the table mounts with Deps.TestHooks.Enabled",
		hooks, baseHookRoutes)

	t.Run("the comparison names a missing hook and an extra hook", func(t *testing.T) {
		const extra = "GET /api/v1/_test/not-a-hook"
		mutated := map[string]bool{extra: true}
		for _, name := range baseHookRoutes[1:] {
			mutated[name] = true
		}
		want := []string{
			"changed table: no " + baseHookRoutes[0],
			"changed table: " + extra + ", which the list does not name",
		}
		if got := routeNameMismatches("changed table", mutated, baseHookRoutes); !slices.Equal(got, want) {
			t.Fatalf("route mismatches = %q, want %q", got, want)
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

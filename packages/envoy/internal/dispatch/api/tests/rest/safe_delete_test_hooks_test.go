//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type safeDeleteHookRequest struct {
	method, path string
	body         any
}

func safeDeleteHookRequests(document, issue string) []safeDeleteHookRequest {
	var requests []safeDeleteHookRequest
	for _, hook := range []safeDeleteHookRequest{
		{http.MethodPut, "/api/v1/artifacts/_test/safe-delete", map[string]any{"capability_check_off": true}},
		{http.MethodPost, "/api/v1/artifacts/" + document + "/_test/delete-mark", map[string]any{"action": "mark"}},
		{http.MethodPut, "/api/v1/artifacts/" + document + "/_test/socket-pauses/before-token", nil},
		{http.MethodGet, "/api/v1/artifacts/" + document + "/_test/socket-pauses/before-token?wait=10ms", nil},
		{http.MethodDelete, "/api/v1/artifacts/" + document + "/_test/socket-pauses/before-token", nil},
		{http.MethodPost, "/api/v1/issues/" + issue + "/_test/events", map[string]any{"type": "artifact.removed", "payload": map[string]any{}}},
	} {
		path, query, _ := strings.Cut(hook.path, "?")
		v2 := core.TestHookV2PatternForTest(path)
		if query != "" {
			v2 += "?" + query
		}
		requests = append(requests, hook, safeDeleteHookRequest{hook.method, v2, hook.body})
	}
	return requests
}

func safeDeleteHookEventCount(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from events where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatalf("count the test events of %s: %v", issue, err)
	}
	return count
}

// The hooks of the safe delete's tests are routes of the test hooks alone: on a test server built
// without them (testHooks) neither their /api/v1 paths nor their /api/v2/_test paths are mounted, and
// each answers 404; with them, a caller with no identity is refused 401 at each, and a person's
// PUT of the switches sets the switches the server holds. Without the hooks, and before a person
// calls them, no hook marks the document, appends an event or turns a check off.
func TestTheSafeDeleteHooksAreMountedOnlyUnderTestHooks(t *testing.T) {
	t.Parallel()
	for _, hooks := range []bool{false, true} {
		handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: hooks})
		issue := apitest.CreateArtifactIssue(t, handler)
		document := testserver.CreateIssueDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nA line.\n")
		before := safeDeleteHookEventCount(t, database, issue.Key)
		for _, request := range safeDeleteHookRequests(document.ID, issue.Key) {
			name := request.method + " " + request.path
			if !hooks {
				if answer := apitest.DispatchRequest(t, handler, request.method, request.path, request.body, "alice"); answer.Code != http.StatusNotFound {
					t.Errorf("without the test hooks, %s answered %d %s, want 404", name, answer.Code, answer.Body.String())
				}
				continue
			}
			if answer := apitest.DispatchRequest(t, handler, request.method, request.path, request.body, ""); answer.Code != http.StatusUnauthorized {
				t.Errorf("with the test hooks, %s from a caller with no identity answered %d %s, want 401", name, answer.Code, answer.Body.String())
			}
		}
		if mark := apitest.ReadDeleteMark(t, database, document.ID); mark.Held {
			t.Fatalf("test hooks %v: artifact_deletions holds %+v for the document, want no row", hooks, mark)
		}
		if count := safeDeleteHookEventCount(t, database, issue.Key); count != before {
			t.Fatalf("test hooks %v: the issue holds %d events after refused requests, want the original %d", hooks, count, before)
		}
		if !deps.TestHooks.SafeDelete.CapabilityCheckOn() {
			t.Fatalf("test hooks %v: the capability check reads off before any person set it", hooks)
		}
		if !hooks {
			if deps.TestHooks.SafeDelete != nil {
				t.Fatal("without the test hooks the server holds switches, want production's nil")
			}
			continue
		}
		for _, path := range []string{"/api/v1/artifacts/_test/safe-delete", core.TestHookV2PatternForTest("/api/v1/artifacts/_test/safe-delete")} {
			set := apitest.DispatchRequest(t, handler, http.MethodPut, path,
				map[string]any{"capability_check_off": true, "generation_check_off": true, "store_delay_ms": 250}, "alice")
			if set.Code != http.StatusNoContent {
				t.Fatalf("PUT %s answered %d %s, want 204", path, set.Code, set.Body.String())
			}
			switches := deps.TestHooks.SafeDelete
			if switches.CapabilityCheckOn() || switches.GenerationCheckOn() || !switches.DeleteCountFenceOn() ||
				switches.StoreDelay() != 250*time.Millisecond {
				t.Fatalf("after PUT %s the switches read capability %t, generation %t, fence %t, delay %v; want the capability and generation checks off, the fence on, 250ms",
					path, switches.CapabilityCheckOn(), switches.GenerationCheckOn(), switches.DeleteCountFenceOn(), switches.StoreDelay())
			}
			if cleared := apitest.DispatchRequest(t, handler, http.MethodPut, path, map[string]any{}, "alice"); cleared.Code != http.StatusNoContent ||
				!switches.CapabilityCheckOn() || !switches.GenerationCheckOn() || switches.StoreDelay() != 0 {
				t.Fatalf("PUT %s of no switch answered %d %s and left capability %t, generation %t, delay %v; want 204 and every check on with no delay",
					path, cleared.Code, cleared.Body.String(), switches.CapabilityCheckOn(), switches.GenerationCheckOn(), switches.StoreDelay())
			}
		}
		if set := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/artifacts/_test/safe-delete",
			map[string]any{"capability_check_off": true}, "alice"); set.Code != http.StatusNoContent {
			t.Fatalf("PUT of the capability check off answered %d %s, want 204", set.Code, set.Body.String())
		}
		misspelled := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/artifacts/_test/safe-delete",
			map[string]any{"capability_check_of": true}, "alice")
		if code, text := testserver.RefusalOf(t, misspelled); misspelled.Code != http.StatusBadRequest || code != "INVALID_JSON" ||
			!strings.Contains(text, "capability_check_of") || deps.TestHooks.SafeDelete.CapabilityCheckOn() {
			t.Fatalf("PUT of a misspelled switch answered %d %s and left the capability check on %t; want 400 INVALID_JSON naming the member, and the check still off",
				misspelled.Code, misspelled.Body.String(), deps.TestHooks.SafeDelete.CapabilityCheckOn())
		}
	}
}

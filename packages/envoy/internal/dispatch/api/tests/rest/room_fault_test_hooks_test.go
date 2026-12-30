//go:build testhooks

package rest_test

import (
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const roomFaultsHook = "/api/v1/artifacts/_test/room-faults"

// Without DISPATCH_TEST_HOOKS neither path of the room faults is mounted, so no request can break
// the rooms of a deployment. With them, a caller with no identity is refused, and a document
// service built without its own hooks refuses the write.
func TestTheRoomFaultHooksAreMountedOnlyUnderTestHooks(t *testing.T) {
	t.Parallel()
	unmounted, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	mounted, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true})
	for _, path := range []string{roomFaultsHook, core.TestHookV2PatternForTest(roomFaultsHook)} {
		for _, method := range []string{http.MethodGet, http.MethodPut} {
			if answer := apitest.DispatchRequest(t, unmounted, method, path, nil, "alice"); answer.Code != http.StatusNotFound {
				t.Errorf("without the test hooks, %s %s answered %d %s, want 404", method, path, answer.Code, answer.Body.String())
			}
			if answer := apitest.DispatchRequest(t, mounted, method, path, nil, ""); answer.Code != http.StatusUnauthorized {
				t.Errorf("with the test hooks, %s %s from a caller with no identity answered %d %s, want 401", method, path, answer.Code, answer.Body.String())
			}
		}
		if answer := apitest.DispatchRequest(t, mounted, http.MethodPut, path, map[string]any{}, "alice"); answer.Code != http.StatusNotFound || apitest.ResponseCode(t, answer) != "TEST_HOOKS_OFF" {
			t.Errorf("on a document service built without its hooks, PUT %s answered %d %s, want 404 TEST_HOOKS_OFF", path, answer.Code, answer.Body.String())
		}
	}
}

// A PUT replaces every fault, so one that a test leaves out ends, and an empty PUT ends them all.
func TestARoomFaultsPutReplacesEveryFault(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true, DocumentTestHooks: true})
	for _, path := range []string{roomFaultsHook, core.TestHookV2PatternForTest(roomFaultsHook)} {
		for _, faults := range []map[string]any{
			{
				"drop_sent": []any{"relay", "owner"}, "drop_received": []any{"signal", "query"}, "hold": []any{"awareness"},
				"drop_legacy": []any{"dispatch_doc_awareness"}, "reread_off": true, "owner_closed": true,
			},
			{"hold": []any{"relay"}},
			{},
		} {
			if set := apitest.DispatchRequest(t, handler, http.MethodPut, path, faults, "alice"); set.Code != http.StatusNoContent {
				t.Fatalf("PUT %s %v answered %d %s, want 204", path, faults, set.Code, set.Body.String())
			}
			requireRoomFaults(t, handler, path, faults)
		}
	}
}

// A refused PUT changes no fault: the test that sent it would otherwise run on rooms that work
// while it took them to be broken.
func TestARefusedRoomFaultsPutChangesNothing(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true, DocumentTestHooks: true})
	kept := map[string]any{"drop_received": []any{"relay"}, "reread_off": true}
	if set := apitest.DispatchRequest(t, handler, http.MethodPut, roomFaultsHook, kept, "alice"); set.Code != http.StatusNoContent {
		t.Fatalf("PUT %v answered %d %s, want 204", kept, set.Code, set.Body.String())
	}
	for _, refused := range []struct {
		faults       map[string]any
		code, naming string
	}{
		{map[string]any{"drop_sent": []any{"relays"}}, "INVALID_BODY", "relays"},
		{map[string]any{"drop_received": []any{"heads"}}, "INVALID_BODY", "heads"},
		{map[string]any{"hold": []any{"query"}}, "INVALID_BODY", "query"},
		{map[string]any{"drop_legacy": []any{"dispatch_events"}}, "INVALID_BODY", "dispatch_events"},
		{map[string]any{"drop_legacy": []any{"dispatch_doc_head"}}, "INVALID_BODY", "dispatch_doc_head"},
		{map[string]any{"drop_legacy": []any{"dispatch_doc_awareness", "dispatch_issue_open_changed"}}, "INVALID_BODY", "dispatch_issue_open_changed"},
		{map[string]any{"reread": "off"}, "INVALID_JSON", "reread"},
	} {
		answer := apitest.DispatchRequest(t, handler, http.MethodPut, roomFaultsHook, refused.faults, "alice")
		if code, text := testserver.RefusalOf(t, answer); answer.Code != http.StatusBadRequest || code != refused.code || !strings.Contains(text, refused.naming) {
			t.Errorf("PUT %v answered %d %s, want 400 %s naming %s", refused.faults, answer.Code, answer.Body.String(), refused.code, refused.naming)
		}
		requireRoomFaults(t, handler, roomFaultsHook, kept)
	}
}

func requireRoomFaults(t *testing.T, handler http.Handler, path string, faults map[string]any) {
	t.Helper()
	want := maps.Clone(faults)
	want["held"] = float64(0)
	read := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("GET %s answered %d %s, want 200", path, read.Code, read.Body.String())
	}
	if got := apitest.DecodeBody[map[string]any](t, read); !reflect.DeepEqual(got, want) {
		t.Fatalf("GET %s answered %v, want %v", path, got, want)
	}
}

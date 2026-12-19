package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// serveAsAlice serves method and path with no body as alice@d.example.
func serveAsAlice(handler http.Handler, method, path string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "http://dispatch.test"+path, nil)
	request.Header.Set("X-Dispatch-User", "alice@d.example")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// The fault test hook's event-head point fails the read of the event log's head, so GET
// /auth/whoami answers what it answers for every failed read of it: 503 EVENT_HEAD_READ_FAILED
// "the event log's head could not be read", the answer the page's shell stops on. Clearing the
// point answers whoami 200 again.
func TestTheEventHeadFaultAnswersWhoamisOwnReadFailure(t *testing.T) {
	t.Parallel()
	// The test hooks are mounted, as the browser harness runs the server (DISPATCH_TEST_HOOKS=1).
	handler := storeRouter(t, storetest.Open(t), func(options *AppContextOptions) { options.TestHooksEnabled = true })
	askWhoami(t, handler)

	if set := serveAsAlice(handler, http.MethodPut, "/api/v1/_test/faults/event-head"); set.Code != http.StatusNoContent {
		t.Fatalf("PUT /api/v1/_test/faults/event-head: status=%d body=%s, want 204", set.Code, set.Body.String())
	}
	const words = "the event log's head could not be read"
	failed := requireCodedRefusal(t, "whoami with event-head set", serveWhoami(testwait.Context(t), handler),
		http.StatusServiceUnavailable, "EVENT_HEAD_READ_FAILED")
	if failed.Error != words {
		t.Fatalf("whoami with event-head set: error=%q, want %q", failed.Error, words)
	}

	if cleared := serveAsAlice(handler, http.MethodDelete, "/api/v1/_test/faults/event-head"); cleared.Code != http.StatusNoContent {
		t.Fatalf("DELETE /api/v1/_test/faults/event-head: status=%d body=%s, want 204", cleared.Code, cleared.Body.String())
	}
	askWhoami(t, handler)
}

// Without test hooks the router serves no fault hook: each of its routes answers the 404 every
// path no route serves answers, as another test hook's route does there, and whoami is unchanged.
func TestTheFaultHookIsNoRouteWithoutTestHooks(t *testing.T) {
	t.Parallel()
	people := newMemoryPeople()
	ctx, err := BuildAppContext(withDocuments(t, AppContextOptions{
		SigningKey: testSigningKey,
		People:     people,
		Identity:   identity.HeaderIdentity{People: people},
		Lifetime:   t.Context(),
	}))
	if err != nil {
		t.Fatalf("build context: %v", err)
	}
	standInEventLog(ctx, 7)
	handler, background := New(ctx)
	cleanupRouterBackground(t, background)
	for _, hook := range []struct{ method, path string }{
		{http.MethodPut, "/api/v1/_test/faults/event-head"},
		{http.MethodDelete, "/api/v1/_test/faults/event-head"},
		{http.MethodPut, "/api/v1/artifacts/a/_test/live-write-pauses/after-commit"},
	} {
		what := hook.method + " " + hook.path + " without test hooks"
		refusal := requireCodedRefusal(t, what, serveAsAlice(handler, hook.method, hook.path), http.StatusNotFound, "NOT_FOUND")
		if want := "no route for " + hook.method + " " + hook.path; refusal.Error != want {
			t.Fatalf("%s: error=%q, want %q, the NOT_FOUND of a path no route serves", what, refusal.Error, want)
		}
	}
	if answer := askWhoami(t, handler); answer.EventHead != "7" {
		t.Fatalf("whoami without test hooks: event_head = %q, want \"7\"", answer.EventHead)
	}
}

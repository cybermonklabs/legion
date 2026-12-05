package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// faultHookRouter is storeRouter with the test hooks mounted, as the browser harness runs the
// server (DISPATCH_TEST_HOOKS=1).
func faultHookRouter(t *testing.T, database *store.Store) http.Handler {
	t.Helper()
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker})
	t.Cleanup(func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	people := store.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	ctx, err := BuildAppContext(AppContextOptions{
		SigningKey:       testSigningKey,
		People:           people,
		Identity:         identity.HeaderIdentity{People: people},
		Store:            database,
		Docs:             documents,
		Events:           broker,
		Lifetime:         t.Context(),
		TestHooksEnabled: true,
	})
	if err != nil {
		t.Fatalf("build context: %v", err)
	}
	handler, background := New(ctx)
	cleanupRouterBackground(t, background)
	return handler
}

// serveAsAlice serves method and path with no body as alice@d.example.
func serveAsAlice(handler http.Handler, method, path string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "http://dispatch.test"+path, nil)
	request.Header.Set("X-Dispatch-User", "alice@d.example")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// codeAndWords is the code and the error of a refusal body, failing the test for a body that is
// no JSON object.
func codeAndWords(t *testing.T, response *httptest.ResponseRecorder) (code, words string) {
	t.Helper()
	var body struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode the refusal %s: %v", response.Body.String(), err)
	}
	return body.Code, body.Error
}

// The fault test hook's event-head point fails the read of the event log's head, so GET
// /auth/whoami answers what it answers for every failed read of it: 503 EVENT_HEAD_READ_FAILED
// "the event log's head could not be read", the answer the page's shell stops on. Clearing the
// point answers whoami 200 again.
func TestTheEventHeadFaultAnswersWhoamisOwnReadFailure(t *testing.T) {
	t.Parallel()
	handler := faultHookRouter(t, storetest.Open(t))
	askWhoami(t, handler)

	if set := serveAsAlice(handler, http.MethodPut, "/api/v1/_test/faults/event-head"); set.Code != http.StatusNoContent {
		t.Fatalf("PUT /api/v1/_test/faults/event-head: status=%d body=%s, want 204", set.Code, set.Body.String())
	}
	failed := serveWhoami(testwait.Context(t), handler)
	if code, words := codeAndWords(t, failed); failed.Code != http.StatusServiceUnavailable || code != "EVENT_HEAD_READ_FAILED" ||
		words != "the event log's head could not be read" {
		t.Fatalf("whoami with event-head set: status=%d body=%s, want 503 EVENT_HEAD_READ_FAILED %q",
			failed.Code, failed.Body.String(), "the event log's head could not be read")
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
		response := serveAsAlice(handler, hook.method, hook.path)
		if response.Code != http.StatusNotFound {
			t.Fatalf("%s %s without test hooks: status=%d body=%s, want 404", hook.method, hook.path, response.Code, response.Body.String())
		}
		if code, words := codeAndWords(t, response); code != "NOT_FOUND" || words != "no route for "+hook.method+" "+hook.path {
			t.Fatalf("%s %s without test hooks: body=%s, want the NOT_FOUND of a path no route serves",
				hook.method, hook.path, response.Body.String())
		}
	}
	if answer := askWhoami(t, handler); answer.EventHead != "7" {
		t.Fatalf("whoami without test hooks: event_head = %q, want \"7\"", answer.EventHead)
	}
}

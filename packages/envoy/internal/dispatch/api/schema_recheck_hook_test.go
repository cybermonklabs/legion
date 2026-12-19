package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// schemaRecheckHook is the path of the schema-admission re-check's hook at /api/v1; it answers
// at /api/v2/_test too (testHookV2Pattern).
const schemaRecheckHook = "/api/v1/artifacts/_test/schema-recheck"

// The schema-admission re-check's hook is a route of the test hooks alone: without
// DISPATCH_TEST_HOOKS it is not mounted, at its /api/v1 path or at its /api/v2/_test path, and
// answers 404. With them, a caller with no identity is refused 401, and a document service built
// without its own test hooks refuses the call 404 TEST_HOOKS_OFF.
func TestTheSchemaRecheckHookIsMountedOnlyUnderTestHooks(t *testing.T) {
	t.Parallel()
	unmounted, _, _ := newTestServer(t, testServerOptions{})
	mounted, _, _ := newTestServer(t, testServerOptions{testHooks: true})
	for _, path := range []string{schemaRecheckHook, testHookV2Pattern(schemaRecheckHook)} {
		if answer := dispatchRequest(t, unmounted, http.MethodPost, path, nil, "alice"); answer.Code != http.StatusNotFound {
			t.Errorf("without the test hooks, POST %s answered %d %s, want 404", path, answer.Code, answer.Body.String())
		}
		if answer := dispatchRequest(t, mounted, http.MethodPost, path, nil, ""); answer.Code != http.StatusUnauthorized {
			t.Errorf("with the test hooks, POST %s from a caller with no identity answered %d %s, want 401", path, answer.Code, answer.Body.String())
		}
		if answer := dispatchRequest(t, mounted, http.MethodPost, path, nil, "alice"); answer.Code != http.StatusNotFound || responseCode(t, answer) != "TEST_HOOKS_OFF" {
			t.Errorf("with the test hooks on a document service built without them, POST %s answered %d %s, want 404 TEST_HOOKS_OFF",
				path, answer.Code, answer.Body.String())
		}
	}
}

// scriptedRecheck is the document service with its schema-admission re-check's hook answering
// what a test scripted, and counting the calls the handler makes.
type scriptedRecheck struct {
	*docs.Service
	calls  atomic.Int32
	closed int
	err    error
}

func (s *scriptedRecheck) RecheckSchemaAdmission(context.Context) (int, error) {
	s.calls.Add(1)
	return s.closed, s.err
}

// With the test hooks on the router and on the document service, POST .../_test/schema-recheck
// runs the service's re-check once and answers 200 {"closed": n} with the count that pass
// returned, zero included, at its /api/v1 path and at its /api/v2/_test path; a pass that failed
// is answered 500 TEST_HOOK_FAILED, never a count; and a caller with no identity is refused 401
// before any pass runs.
func TestTheSchemaRecheckHookAnswersWhatOnePassOfTheServiceClosed(t *testing.T) {
	t.Parallel()
	var scripted *scriptedRecheck
	handler, _ := newInteractionHandler(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Dedicated: storetest.Dedicated(t, database.Pool), Events: events.NewBroker(), Settle: time.Hour, TestHooks: true})
		shutDownAtEnd(t, service)
		scripted = &scriptedRecheck{Service: service}
		return scripted
	}, func(input *DepsInput) { input.TestHooksEnabled = true })
	post := func(path, login string) (*httptest.ResponseRecorder, int32) {
		t.Helper()
		before := scripted.calls.Load()
		answer := dispatchRequest(t, handler, http.MethodPost, path, nil, login)
		return answer, scripted.calls.Load() - before
	}

	for _, path := range []string{schemaRecheckHook, testHookV2Pattern(schemaRecheckHook)} {
		for _, closed := range []int{2, 0} {
			scripted.closed, scripted.err = closed, nil
			answer, calls := post(path, "alice")
			if answer.Code != http.StatusOK || calls != 1 {
				t.Fatalf("POST %s answered %d %s after %d pass(es), want 200 after one", path, answer.Code, answer.Body.String(), calls)
			}
			if got := decodeBody[schemaRecheckAnswer](t, answer); got.Closed != closed {
				t.Fatalf("POST %s answered %s, want {\"closed\": %d}, what the pass closed", path, answer.Body.String(), closed)
			}
		}
	}

	scripted.closed, scripted.err = 3, errors.New("read the live processes: the pool is closed")
	if answer, calls := post(schemaRecheckHook, "alice"); answer.Code != http.StatusInternalServerError || responseCode(t, answer) != "TEST_HOOK_FAILED" || calls != 1 {
		t.Fatalf("POST %s with the pass failing answered %d %s after %d pass(es), want 500 TEST_HOOK_FAILED after one",
			schemaRecheckHook, answer.Code, answer.Body.String(), calls)
	}

	if answer, calls := post(schemaRecheckHook, ""); answer.Code != http.StatusUnauthorized || calls != 0 {
		t.Fatalf("POST %s from a caller with no identity answered %d %s after %d pass(es), want 401 after none",
			schemaRecheckHook, answer.Code, answer.Body.String(), calls)
	}
}

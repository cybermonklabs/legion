//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestACreateRefusedForItsBodyLeavesItsKeyFree: a create whose body cannot be read is refused before its
// handler runs, so the corrected body creates its issue under the same key, and a repeat of that
// answers the kept answer and writes nothing more.
func TestACreateRefusedForItsBodyLeavesItsKeyFree(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	testserver.CreateTestIssue(t, handler, "KEYS", "Keyed creates")
	for index, row := range []struct {
		name, title, code string
		refused           map[string]any
	}{
		{"a title that is a number", "Paint the garden gate", "INVALID_INPUT", map[string]any{"project": "KEYS", "title": 7}},
		{"no project", "Count every lantern", "INVALID_INPUT", map[string]any{"title": "Count every lantern"}},
		{"labels that are no list", "Mend a harbour bell", "INVALID_INPUT", map[string]any{"project": "KEYS", "labels": "bell"}},
		{"needs that are no list", "Sweep the observatory", "NEEDS_INPUT", map[string]any{"project": "KEYS", "needs": "KEYS-1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			key := "create-" + strconv.Itoa(index)
			refused := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/issues", row.refused, "alice", key)
			if code, text := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != row.code {
				t.Fatalf("the refused body: status=%d code=%s %s, want 400 %s", refused.Code, code, text, row.code)
			}
			corrected := map[string]any{"project": "KEYS", "title": row.title}
			created := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/issues", corrected, "alice", key)
			if created.Code != http.StatusCreated || apitest.Replayed(created) {
				t.Fatalf("the corrected body: status=%d replayed=%v body=%s", created.Code, apitest.Replayed(created), created.Body.String())
			}
			repeat := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/issues", corrected, "alice", key)
			if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) || repeat.Body.String() != created.Body.String() {
				t.Fatalf("its repeat: status=%d replayed=%v body=%s, want the first answer %s",
					repeat.Code, apitest.Replayed(repeat), repeat.Body.String(), created.Body.String())
			}
			if issues := apitest.CountRows(t, database, `select count(*) from issues where title = $1`, row.title); issues != 1 {
				t.Errorf("the key made %d issues, want one", issues)
			}
			if events := apitest.CountRows(t, database,
				`select count(*) from events join issues on issues.key = events.issue_key where type = 'issue.created' and title = $1`, row.title); events != 1 {
				t.Errorf("the key made %d issue.created events, want one", events)
			}
		})
	}
}

// TestACreateRefusedForItsBodyLeavesItsInvocationFree sends the corrected body of a command as the same
// invocation with another digest, which the server refuses once the invocation is bound to the first.
func TestACreateRefusedForItsBodyLeavesItsInvocationFree(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	testserver.CreateTestIssue(t, handler, "KEYS", "Keyed creates")
	for index, row := range []struct {
		name, title, code string
		refused           map[string]any
	}{
		{"a title that is a number", "Polish the brass telescope", "INVALID_INPUT", map[string]any{"project": "KEYS", "title": 7}},
		{"needs that are no list", "Water the rooftop orchard", "NEEDS_INPUT", map[string]any{"project": "KEYS", "title": "Water the rooftop orchard", "needs": "KEYS-1"}},
		{"blocked_by that holds a number", "Oil the drawbridge hinges", "INVALID_JSON", map[string]any{"project": "KEYS", "title": "Oil the drawbridge hinges", "blocked_by": []any{1}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			send := func(body map[string]any, digit string) *httptest.ResponseRecorder {
				request := apitest.JsonRequest(t, http.MethodPost, "/api/v2/issues", body, nil)
				request.Header.Set("X-Dispatch-User", "alice")
				request.Header.Set(contracts.IdempotencyKeyHeader, "invoked-create-"+strconv.Itoa(index)+digit)
				request.Header.Set(contracts.DispatchInvocationIDHeader, "invoked-create-"+strconv.Itoa(index))
				request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat(digit, 64))
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				return response
			}
			if refused := send(row.refused, "a"); refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), row.code) {
				t.Fatalf("the refused body: %d %s, want 400 %s", refused.Code, refused.Body, row.code)
			}
			if bound := apitest.CountRows(t, database, `select count(*) from request_invocations where invocation_id = $1`, "invoked-create-"+strconv.Itoa(index)); bound != 0 {
				t.Errorf("the refused body bound %d invocations, want none", bound)
			}
			if created := send(map[string]any{"project": "KEYS", "title": row.title}, "b"); created.Code != http.StatusCreated {
				t.Errorf("the corrected body: %d %s, want 201", created.Code, created.Body)
			}
		})
	}
}

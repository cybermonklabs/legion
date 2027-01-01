//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// A refusal's access-log line names the code its body carries: the version's own name of it, the
// name a keyed write was refused with on the write and on its repeat, and the name of the last
// answer where the body drain's 413 replaces a refusal. An answer of 200 names none, also where it
// holds the refusals of single reads.
func TestARefusalsAccessLogLineNamesTheCodeItsBodyCarries(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: logger, ParentStatusRuleProjects: []string{apitest.RuleProject}})
	parent := testserver.CreateTestIssue(t, handler, apitest.RuleProject, "A parent the status change refuses")

	answered := apitest.CreateChangeableAsk(t, handler, parent).ID
	apitest.AnswerAskForChange(t, handler, answered, "alice", "Ship", nil)

	answerAgain := func(method, path string, body map[string]any) func() *httptest.ResponseRecorder {
		body["selected"] = []string{"Hold"}
		return func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, method, path, body, "alice")
		}
	}
	read := func(path string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		}
	}
	keyedCreate := func(version string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/"+version+"/issues", map[string]any{"project": apitest.RuleProject}, "alice", "refused-"+version)
		}
	}
	reads := []string{"/api/v1/issues/NOPE-1/summary", "/api/v1/issues/" + parent, "/api/v1/issues/" + parent + "/summary"}
	otherLogin := func(size int64) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+parent+"/messages", apitest.EndlessBody(size))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("X-Dispatch-User", "alice")
			request.Header.Set(contracts.DispatchLoginHeader, "bob")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			return response
		}
	}
	for _, row := range []struct {
		name   string
		send   func() *httptest.ResponseRecorder
		status int
		code   string
	}{
		{"a missing issue on /api/v1", read("/api/v1/issues/NOPE-1"), http.StatusNotFound, "NOT_FOUND"},
		{"a missing issue on /api/v2", read("/api/v2/issues/NOPE-1"), http.StatusNotFound, "ISSUE_NOT_FOUND"},
		{"a keyed write on /api/v1", keyedCreate("v1"), http.StatusBadRequest, "INVALID_ISSUE"},
		{"a second answer on /api/v1, by the first name of a code with two", answerAgain(http.MethodPost, "/api/v1/asks/"+answered+"/answer", map[string]any{}), http.StatusConflict, "ASK_CLOSED"},
		{"a second answer on /api/v2, by the code's other name", answerAgain(http.MethodPut, "/api/v2/asks/"+answered+"/state", map[string]any{"state": "answered", "expected_edited_at": nil}), http.StatusConflict, "ASK_ANSWERED"},
		{"a keyed write on /api/v1, repeated", keyedCreate("v1"), http.StatusBadRequest, "INVALID_ISSUE"},
		{"a keyed write on /api/v2", keyedCreate("v2"), http.StatusBadRequest, "INVALID_ISSUE"},
		{"a keyed write on /api/v2, repeated", keyedCreate("v2"), http.StatusBadRequest, "INVALID_ISSUE"},
		{"a refusal whose body the drain read to its end", otherLogin(512), http.StatusConflict, "LOGIN_CHANGED"},
		{"the same refusal over a body past the bound", otherLogin(core.MaxJSONRequestBytesForTest + 1), http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE"},
		{"a status change", func() *httptest.ResponseRecorder {
			change := apitest.StatusChangeOf(parent, map[string]any{})
			return apitest.DispatchRequest(t, handler, change.Method, change.Path, change.Body, "alice")
		}, http.StatusBadRequest, "STATUS_CHANGE_INPUT"},
		{"several reads on /api/v1, two of them refused", read(apitest.ReferenceReadsOf("v1", reads...)), http.StatusOK, ""},
		{"several reads on /api/v2, two of them refused", read(apitest.ReferenceReadsOf("v2", reads...)), http.StatusOK, ""},
	} {
		before := len(apitest.AccessLines(t, logged))
		response := row.send()
		line := apitest.OneAccessLogLine(t, logged, before)
		if response.Code != row.status || apitest.RefusalCode(response.Body.Bytes()) != row.code {
			t.Errorf("%s: answered %d %s, want %d %q", row.name, response.Code, response.Body, row.status, row.code)
		}
		if replayed, repeat := response.Header().Get("Idempotency-Replayed") != "", strings.HasSuffix(row.name, ", repeated"); replayed != repeat {
			t.Errorf("%s: Idempotency-Replayed is %q, so replayed = %t, want %t", row.name, response.Header().Get("Idempotency-Replayed"), replayed, repeat)
		}
		if got := accesslogtest.Field(line, "code"); got != row.code {
			t.Errorf("%s: the access-log line names the code %q, want %q: %s", row.name, got, row.code, line)
		}
		if row.status == http.StatusOK {
			members := apitest.DecodeBody[core.PageForTest[graph.ReferenceReadForTest]](t, response).Items
			if len(members) != 3 || members[0].Status != http.StatusNotFound || members[1].Status != http.StatusBadRequest || members[2].Status != http.StatusOK {
				t.Errorf("%s: the members are %+v, want a 404, a 400 and a 200", row.name, members)
			}
		}
	}
}

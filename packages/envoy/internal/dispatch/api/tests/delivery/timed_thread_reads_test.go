//go:build testhooks

package delivery_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// The access log joins a timed request by the pattern the route table hands it, and only where the
// timing allowlist names that pattern. So each Inbox thread read and the answer to an ask go through
// the server's own routes, never a pattern written here: a route registered under a pattern the
// allowlist does not name fails this test.
func TestTheInboxThreadRequestsAnswerATimingIDThroughTheServersRoutes(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: logger})
	issue := apitest.CreateInteractionIssue(t, handler, "THREADTIME", "Timed thread reads", "A spec")
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "A comment thread.")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "A message thread."}, "alice")
	var asks [2]string
	for index := range asks {
		asks[index] = apitest.DecodeBody[apitest.OutsideAsk](t, apitest.OutsideSession("session-asking").Must(t, handler, http.MethodPost,
			"/api/v2/issues/"+issue.Key+"/asks", map[string]any{"question": "Timed?"}, http.StatusCreated)).ID
	}
	twice := func(target string) [2]string { return [2]string{target, target} }
	for _, read := range []struct {
		name, method string
		targets      [2]string
		body         any
	}{
		{"comment thread", http.MethodGet, twice("/api/v1/comments/" + comment.ID), nil},
		{"issue message thread", http.MethodGet, twice("/api/v1/issues/" + issue.Key + "/messages/" + message.ID), nil},
		{"ask thread on v2", http.MethodGet, twice("/api/v2/asks/" + asks[1] + "?include=thread"), nil},
		{"answer to an ask on v2", http.MethodPut, [2]string{"/api/v2/asks/" + asks[0] + "/state", "/api/v2/asks/" + asks[1] + "/state"},
			map[string]any{"state": "answered", "text": "Yes.", "expected_edited_at": nil}},
	} {
		t.Run(read.name, func(t *testing.T) {
			before := len(apitest.AccessLines(t, logged))
			untimed, timed := httptest.NewRecorder(), httptest.NewRecorder()
			handler.ServeHTTP(untimed, apitest.NewDispatchRequest(t, read.method, read.targets[0], read.body, "alice"))
			request := apitest.NewDispatchRequest(t, read.method, read.targets[1], read.body, "alice")
			request.Header.Set(contracts.DispatchTimingHeader, "1")
			handler.ServeHTTP(timed, request)
			for _, response := range []*httptest.ResponseRecorder{untimed, timed} {
				if response.Code != http.StatusOK {
					t.Fatalf("%s %s: status=%d body=%s, want 200", read.method, read.targets[1], response.Code, response.Body.String())
				}
			}
			lines := apitest.AccessLines(t, logged)[before:]
			if len(lines) != 2 {
				t.Fatalf("the requests %v wrote %d access-log lines: %v", read.targets, len(lines), lines)
			}
			if ids := untimed.Header().Values(contracts.DispatchTimingIDHeader); len(ids) != 0 || strings.Contains(lines[0], " request_id=") {
				t.Errorf("%s %s without Dispatch-Timing returned timing IDs %q or logged one: %s", read.method, read.targets[0], ids, lines[0])
			}
			ids := timed.Header().Values(contracts.DispatchTimingIDHeader)
			if len(ids) != 1 {
				t.Fatalf("%s %s with Dispatch-Timing: 1 returned timing IDs %q, want one: %s", read.method, read.targets[1], ids, lines[1])
			}
			id, err := uuid.Parse(ids[0])
			if err != nil || id.Version() != 4 || id.String() != ids[0] {
				t.Fatalf("%s %s returned timing ID %q, not a canonical v4 UUID", read.method, read.targets[1], ids[0])
			}
			if !slices.Contains(strings.Fields(lines[1]), "request_id="+ids[0]) {
				t.Errorf("%s %s returned timing ID %q, which its access-log line does not carry: %s", read.method, read.targets[1], ids[0], lines[1])
			}
		})
	}
}

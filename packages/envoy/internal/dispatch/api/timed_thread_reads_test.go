package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

// The access log joins a timed read by the pattern the route table hands it, and only where the
// timing allowlist names that pattern. So each Inbox thread read goes through the server's own
// routes, never a pattern written here: a route registered under a pattern the allowlist does not
// name fails this test.
func TestTheInboxThreadReadsAnswerATimingIDThroughTheServersRoutes(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	handler, _, _ := newTestServer(t, testServerOptions{logger: logger})
	issue := createInteractionIssue(t, handler, "THREADTIME", "Timed thread reads", "A spec")
	comment := createReferenceAPIComment(t, handler, issue.Key, "A comment thread.")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "A message thread."}, "alice")
	for _, read := range []struct{ name, target string }{
		{"comment thread", "/api/v1/comments/" + comment.ID},
		{"issue message thread", "/api/v1/issues/" + issue.Key + "/messages/" + message.ID},
	} {
		t.Run(read.name, func(t *testing.T) {
			before := len(accessLines(t, logged))
			untimed := listRead(t, handler, read.target, listReadOptions{})
			timed := listRead(t, handler, read.target, listReadOptions{timed: true})
			for _, response := range []*httptest.ResponseRecorder{untimed, timed} {
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s: status=%d body=%s, want 200", read.target, response.Code, response.Body.String())
				}
			}
			lines := accessLines(t, logged)[before:]
			if len(lines) != 2 {
				t.Fatalf("two reads of %s wrote %d access-log lines: %v", read.target, len(lines), lines)
			}
			if ids := untimed.Header().Values(contracts.DispatchTimingIDHeader); len(ids) != 0 || strings.Contains(lines[0], " request_id=") {
				t.Errorf("GET %s without Dispatch-Timing returned timing IDs %q or logged one: %s", read.target, ids, lines[0])
			}
			ids := timed.Header().Values(contracts.DispatchTimingIDHeader)
			if len(ids) != 1 {
				t.Fatalf("GET %s with Dispatch-Timing: 1 returned timing IDs %q, want one: %s", read.target, ids, lines[1])
			}
			id, err := uuid.Parse(ids[0])
			if err != nil || id.Version() != 4 || id.String() != ids[0] {
				t.Fatalf("GET %s returned timing ID %q, not a canonical v4 UUID", read.target, ids[0])
			}
			if !slices.Contains(strings.Fields(lines[1]), "request_id="+ids[0]) {
				t.Errorf("GET %s returned timing ID %q, which its access-log line does not carry: %s", read.target, ids[0], lines[1])
			}
		})
	}
}

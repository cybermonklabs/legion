//go:build testhooks

package conversations_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestEveryReadOfAnAsksThreadSaysADeletedReplyIsDeletedAndGivesNoneOfIt(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A thread with a withdrawn reply", "before")
	askID := testserver.OpenTurnAsk(t, handler, issue.Key, "Which auditor signs off?")
	const phrase = "zarquonwithdrawnanswer"
	reply := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": phrase + " as first written.\n\nThe second paragraph.", "ask_id": askID,
	}, "alice")
	apitest.EditThreadComment(t, handler, reply.ID, phrase+" as corrected.\n\nThe second paragraph.", "alice")
	apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "On the first paragraph.", "reply_to": reply.ID, "reply_to_block": "b1",
	}, "bob")

	post := postCopies{kind: "comment", id: reply.ID, by: "alice", posts: 1, quotes: 1, edited: true}
	rows := []struct{ read, path string }{
		{"1.13 GET /api/v1/issues/{key}/asks?thread=1", "/api/v1/issues/" + issue.Key + "/asks?thread=1"},
		{"1.14 GET /api/v1/asks/{id}", "/api/v1/asks/" + askID},
		{"1.15 GET /api/v1/inbox", "/api/v1/inbox"},
	}
	for _, row := range rows {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, row.path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s before the delete: status=%d body=%s", row.read, response.Code, response.Body.String())
		}
		requireStandingPostRead(t, row.read, response.Body.Bytes(), phrase, post)
	}

	apitest.DeleteThreadComment(t, handler, reply.ID, "alice")

	for _, row := range rows {
		t.Run(row.read, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, row.path, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s after the delete: status=%d body=%s", row.read, response.Code, response.Body.String())
			}
			requireDeletedPostRead(t, row.read, response.Body.Bytes(), phrase, post)
		})
	}
}

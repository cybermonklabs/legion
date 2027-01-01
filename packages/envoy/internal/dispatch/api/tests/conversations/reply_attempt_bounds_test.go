//go:build testhooks

package conversations_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// The attempt a reply names in its body is the caller's input, and comment_deliveries and
// message_deliveries keep attempts in integer columns, so an attempt above their range names no
// delivery any comment or message has. Each reply route answers it as it answers any attempt the
// item does not have, 404 COMMENT_NOT_FOUND or 404 MESSAGE_NOT_FOUND. This is a regression test of
// a 500. Since #4387, replyComment and replyMessage read the route of the attempt's role holder
// (roleHolderReplyOf) before their transaction, with the body's attempt. pgx could not encode an
// attempt above the column's range for that read, so the read failed and the route answered 500,
// and this test caught it. Now the bound (fitsIntegerColumn) acts twice in each route: it skips
// that read for such an attempt, and it answers the 404 before the read of the delivery in the
// transaction. The test pins that 404 against the 500. The largest number the column holds is no
// delivery either and is answered the same, and the control is the attempt that was delivered,
// which each route takes.
func TestAnAttemptNumberAReplyNamesAboveTheColumnsRangeIsNotFoundNotAFault(t *testing.T) {
	t.Parallel()
	listener, _ := apitest.ClosedIssueListener(t)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Reply attempts", "before")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Look at this.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	if settled := testserver.SettledCommentDeliveries(t, database, comment.ID); len(settled) != 1 || settled[0].State != "sent" {
		t.Fatalf("the mention's attempts = %#v, want attempt 1 sent", settled)
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Did this ship?", "target": "session:s1", "delivery": "btw",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("a message to s1: status=%d body=%s", created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)

	routes := []struct {
		path, v2Path, code string
		body               func(attempt int) map[string]any
	}{
		{
			path: "/api/v1/comments/" + comment.ID + "/reply", v2Path: "/api/v2/comments/" + comment.ID + "/replies", code: "COMMENT_NOT_FOUND",
			body: func(attempt int) map[string]any {
				return map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": attempt,
					"target": "session:s1", "body": "Looked."}
			},
		},
		{
			path: "/api/v1/messages/" + message.ID + "/reply", v2Path: "/api/v2/messages/" + message.ID + "/replies", code: "MESSAGE_NOT_FOUND",
			body: func(attempt int) map[string]any {
				return map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": attempt, "body": "It shipped."}
			},
		},
	}
	for _, route := range routes {
		for _, path := range []string{route.path, route.v2Path} {
			for _, attempt := range []int{2147483648, 3000000000, 2147483647} {
				response := apitest.BearerRequest(t, handler, http.MethodPost, path, route.body(attempt))
				if response.Code != http.StatusNotFound || apitest.ResponseCode(t, response) != route.code {
					t.Errorf("%s with attempt %d: status=%d body=%s, want 404 %s", path, attempt, response.Code, response.Body.String(), route.code)
				}
			}
		}
		if response := apitest.BearerRequest(t, handler, http.MethodPost, route.path, route.body(1)); response.Code != http.StatusCreated {
			t.Errorf("%s with attempt 1 (the control): status=%d body=%s, want 201", route.path, response.Code, response.Body.String())
		}
	}
}

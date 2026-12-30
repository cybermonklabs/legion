//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func assertCreatedOnClosedIssue(t *testing.T, name string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s on a closed issue: status=%d body=%s", name, response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `"issue_status":"done"`) {
		t.Fatalf("%s on a closed issue: advice does not report the done status: %s", name, response.Body.String())
	}
}

func TestClosedIssueTakesCommentsAndMessagesFromPeopleAndAgents(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Closed conversation", "before")
	apitest.CloseIssue(t, handler, issue.Key)

	person := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "A person's comment after the close.",
	}, "alice")
	assertCreatedOnClosedIssue(t, "a person's comment", person)
	agent := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "An agent's comment after the close.", "actor": apitest.SessionActor(),
	})
	assertCreatedOnClosedIssue(t, "an agent's comment", agent)
	reply := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "An agent's reply in the person's thread.", "reply_to": apitest.DecodeBody[model.Comment](t, person).ID,
		"actor": apitest.SessionActor(),
	})
	assertCreatedOnClosedIssue(t, "an agent's thread reply", reply)

	personMessage := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "A person's message after the close.",
	}, "alice")
	assertCreatedOnClosedIssue(t, "a person's message", personMessage)
	agentMessage := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "An agent's message after the close.", "actor": apitest.SessionActor(),
	})
	assertCreatedOnClosedIssue(t, "an agent's message", agentMessage)
	threadReply := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "A person's reply in the agent's thread.", "in_reply_to": apitest.DecodeBody[model.Message](t, agentMessage).ID,
	}, "alice")
	assertCreatedOnClosedIssue(t, "a person's message reply", threadReply)

	posts := map[string]string{
		apitest.DecodeBody[model.Comment](t, person).ID:        "a person's comment",
		apitest.DecodeBody[model.Comment](t, agent).ID:         "an agent's comment",
		apitest.DecodeBody[model.Comment](t, reply).ID:         "an agent's thread reply",
		apitest.DecodeBody[model.Message](t, personMessage).ID: "a person's message",
		apitest.DecodeBody[model.Message](t, agentMessage).ID:  "an agent's message",
		apitest.DecodeBody[model.Message](t, threadReply).ID:   "a person's message reply",
	}
	created := map[string]int{}
	for _, event := range apitest.DecodedIssueEvents(t, handler, issue.Key) {
		if id, _ := event.Payload["id"].(string); event.Type == "comment.created" && posts[id] != "" {
			created[posts[id]]++
		}
	}
	for _, name := range posts {
		if created[name] != 1 {
			t.Fatalf("the closed issue's events hold %d comment.created of %s, want one: %v", created[name], name, created)
		}
	}
}

func TestClosedIssueDeliversACommentMentionItsRetryAndTheAgentsReply(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, sends := apitest.ClosedIssueListenerOn(t, clock.Now)
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Closed mention", "before")
	apitest.CloseIssue(t, handler, issue.Key)

	created := apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Look at this after the close.", "mentions": []map[string]any{{"target": "session:s1"}},
	})
	assertCreatedOnClosedIssue(t, "a mentioning comment", created)
	comment := apitest.DecodeMentionedComment(t, created)
	if len(comment.Deliveries) != 1 || comment.Deliveries[0].State != "pending" || comment.Deliveries[0].Attempt != 1 ||
		comment.Deliveries[0].SessionID != nil {
		t.Fatalf("closed issue's mention delivery = %#v, want attempt 1 pending, naming no session yet", comment.Deliveries)
	}
	if settled := testserver.SettledCommentDeliveries(t, database, comment.ID); len(settled) != 1 || settled[0].State != "sent" {
		t.Fatalf("closed issue's mention attempts = %#v, want attempt 1 sent", settled)
	}
	if got := apitest.CommentAttemptRow(t, database, comment.ID, "session:s1", 1); !strings.HasPrefix(got, "sent/") {
		t.Fatalf("closed issue's mention attempt row = %q, want it recorded as sent", got)
	}

	retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries",
		map[string]any{"delivery": "steer"}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry a mention on a closed issue: status=%d body=%s", retry.Code, retry.Body.String())
	}
	if attempt := apitest.DecodeBody[apitest.CommentDeliveryRead](t, retry); attempt.Attempt != 2 {
		t.Fatalf("closed issue's mention retry = %#v, want its own attempt 2", attempt)
	}
	if state := testserver.AwaitAttemptSettled(t, database, comment.ID, "session:s1", 2); state != "sent" {
		t.Fatalf("closed issue's mention retry settled %s, want attempt 2 sent", state)
	}
	if got := sends.Load(); got != 2 {
		t.Fatalf("listener sends = %d, want the first attempt and the retry", got)
	}

	answered := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 2, "target": "session:s1",
		"body": "Answered on the closed issue.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("agent's reply to a mention on a closed issue: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if reply := apitest.DecodeBody[model.Comment](t, answered); reply.ReplyTo == nil || *reply.ReplyTo != comment.ID {
		t.Fatalf("agent's reply = %#v, want it in the mentioning comment's thread", reply)
	}
	if got := apitest.CommentAttemptRow(t, database, comment.ID, "session:s1", 2); !strings.HasPrefix(got, "sent/") {
		t.Fatalf("answered retry attempt row = %q, want it sent and answered", got)
	}
}

func TestClosedIssueDeliversAMessageItsRetryAndTheAgentsReply(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.ClosedIssueListener(t)
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Closed message", "before")
	apitest.CloseIssue(t, handler, issue.Key)

	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Did this ship?", "target": "session:s1", "delivery": "btw",
	}, "alice")
	assertCreatedOnClosedIssue(t, "a targeted message", created)
	message := apitest.DecodeBody[model.Message](t, created)
	if len(message.Deliveries) != 1 || message.Deliveries[0].Attempt != 1 || message.Deliveries[0].State != "sent" ||
		message.Deliveries[0].SessionID != "s1" {
		t.Fatalf("closed issue's message delivery = %#v, want attempt 1 sent to s1", message.Deliveries)
	}

	retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries",
		map[string]any{"delivery": "steer"}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry a message on a closed issue: status=%d body=%s", retry.Code, retry.Body.String())
	}
	if attempt := apitest.DecodeBody[model.MessageDelivery](t, retry); attempt.Attempt != 2 || attempt.State != "sent" {
		t.Fatalf("closed issue's message retry = %#v, want attempt 2 sent", attempt)
	}
	if got := sends.Load(); got != 2 {
		t.Fatalf("listener sends = %d, want the first attempt and the retry", got)
	}

	answered := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 2, "body": "It shipped.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("agent's reply to a message on a closed issue: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if reply := apitest.DecodeBody[model.Message](t, answered); reply.InReplyTo == nil || *reply.InReplyTo != message.ID {
		t.Fatalf("agent's reply = %#v, want it in the message's thread", reply)
	}
}

func TestClosedIssueTakesAnAnchoredCommentAndItsThread(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Closed anchors", "before the close")
	earlier := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Settled before the close.", "anchor": map[string]any{"artifact": "spec", "quote": "close"},
	}, "alice")
	if earlier.Code != http.StatusCreated {
		t.Fatalf("anchored comment before the close: status=%d body=%s", earlier.Code, earlier.Body.String())
	}
	resolvedRoot := apitest.DecodeBody[model.Comment](t, earlier)
	if resolved := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+resolvedRoot.ID+"/resolve", map[string]any{}, "alice"); resolved.Code != http.StatusOK {
		t.Fatalf("resolve before the close: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	apitest.CloseIssue(t, handler, issue.Key)

	anchored := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "About this line, after the close.", "anchor": map[string]any{"artifact": "spec", "quote": "before"},
	}, "alice")
	assertCreatedOnClosedIssue(t, "an anchored comment", anchored)
	root := apitest.DecodeBody[model.Comment](t, anchored)
	if root.Anchor == nil || root.Anchor.ArtifactID != issue.PrimaryArtifactID || root.Anchor.Quote != "before" || root.Anchor.MarkID == "" {
		t.Fatalf("anchored comment's anchor = %#v, want a mark on the spec's quote", root.Anchor)
	}
	threadReply := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "An agent's reply in the anchored thread.", "reply_to": root.ID, "actor": apitest.SessionActor(),
	})
	assertCreatedOnClosedIssue(t, "a reply in an anchored thread", threadReply)
	if reply := apitest.DecodeBody[model.Comment](t, threadReply); reply.ReplyTo == nil || *reply.ReplyTo != root.ID {
		t.Fatalf("anchored thread reply = %#v, want it under the anchored comment", reply)
	}

	reopening := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Not settled after all.", "reply_to": resolvedRoot.ID,
	}, "alice")
	assertCreatedOnClosedIssue(t, "a reply to a resolved anchored comment", reopening)
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+resolvedRoot.ID, nil, "alice")
	if read.Code != http.StatusOK || apitest.DecodeBody[model.Comment](t, read).Resolved {
		t.Fatalf("resolved root after a reply on the closed issue: status=%d body=%s, want it reopened", read.Code, read.Body.String())
	}
	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if !strings.Contains(events.Body.String(), `"type":"comment.reopened"`) {
		t.Fatalf("closed issue's events = %s, want the reply's comment.reopened", events.Body.String())
	}
}

func TestClosedIssueStillRefusesEveryOtherWriteUntilReopened(t *testing.T) {
	t.Parallel()
	listener, _ := apitest.ClosedIssueListener(t)
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Closed for other writes", "before")
	ask := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Open ask", "actor": apitest.SessionActor(),
	})
	if ask.Code != http.StatusCreated {
		t.Fatalf("ask before the close: status=%d body=%s", ask.Code, ask.Body.String())
	}
	askID := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, ask).ID
	comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Open comment",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("comment before the close: status=%d body=%s", comment.Code, comment.Body.String())
	}
	commentID := apitest.DecodeBody[model.Comment](t, comment).ID
	apitest.CloseIssue(t, handler, issue.Key)

	apitest.AssertRefusedOnClosedIssue(t, "a new ask", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Later ask", "actor": apitest.SessionActor(),
	}))
	apitest.AssertRefusedOnClosedIssue(t, "a suggestion", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Replace before.", "anchor": map[string]any{"artifact": "spec", "quote": "before"},
		"suggestion": map[string]string{"replace_with": "after"}, "actor": apitest.SessionActor(),
	}))
	apitest.AssertRefusedOnClosedIssue(t, "a document edit", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}}, "actor": apitest.SessionActor(),
	}))
	apitest.AssertRefusedOnClosedIssue(t, "an upload", apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "later.md",
	}, "later.md", "text/markdown", []byte("later"), "alice"))
	apitest.AssertRefusedOnClosedIssue(t, "a claim", apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/claim", map[string]any{
		"actor": apitest.ClaimActorBody("s1", "Implementer"),
	}))
	apitest.AssertRefusedOnClosedIssue(t, "an ask answer", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{}, "alice"))
	apitest.AssertRefusedOnClosedIssue(t, "a comment resolve", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+commentID+"/resolve", map[string]any{}, "alice"))

	text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"before\n"`) {
		t.Fatalf("closed issue's spec after the refused writes: status=%d body=%s, want it unchanged", text.Code, text.Body.String())
	}

	reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice")
	if reopened.Code != http.StatusOK || !strings.Contains(reopened.Body.String(), `"closed_at":null`) {
		t.Fatalf("reopen the closed issue: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Reopened ask", "actor": apitest.SessionActor(),
	}); created.Code != http.StatusCreated {
		t.Fatalf("ask after reopen: status=%d body=%s", created.Code, created.Body.String())
	}
}

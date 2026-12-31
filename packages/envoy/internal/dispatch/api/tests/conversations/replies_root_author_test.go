//go:build testhooks

package conversations_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestMyRepliesCarriesTheRootAuthor(t *testing.T) {
	t.Parallel()
	handler, _, _, _, _ := testserver.DirectConversationFrom(t, "alice")
	issue := apitest.CreateInteractionIssue(t, handler, "ACME", "Root authors", "A spec")
	apitest.GetMyReplies(t, handler, "bob", "")
	apitest.AssignIssue(t, handler, issue.Key, "bob")
	comments := "/api/v2/issues/" + issue.Key + "/comments"
	replier := apitest.SessionActor()

	asked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which region?",
	}, "bob")
	if asked.Code != http.StatusCreated {
		t.Fatalf("bob's ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, asked)
	apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "The one closest to the users?", "ask_id": ask.ID}, "alice")
	apitest.SessionComment(t, handler, comments, map[string]any{"body": "That is eu-west-1.", "ask_id": ask.ID})

	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Ship it on Friday?"}, "bob")
	apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Friday works for me.", "reply_to": root.ID}, "alice")
	apitest.SessionComment(t, handler, comments, map[string]any{"body": "Friday it is.", "reply_to": root.ID})

	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Status?"}, "bob")
	checking := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Still checking.", "in_reply_to": message.ID}, "alice")
	apitest.SessionMessage(t, handler, issue.Key, map[string]any{"body": "Green.", "in_reply_to": checking.ID, "actor": replier})

	daemon := apitest.DaemonSessionOf("ACME")
	lifecycle := apitest.SessionMessage(t, handler, issue.Key, map[string]any{
		"body": "Legion moved the issue to implement.", "actor": daemon,
	})
	why := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Why now?", "in_reply_to": lifecycle.ID}, "alice")
	apitest.SessionMessage(t, handler, issue.Key, map[string]any{"body": "The plan was approved.", "in_reply_to": why.ID, "actor": replier})

	page := apitest.GetMyReplies(t, handler, "alice", "?issue="+issue.Key+"&state=unread")
	if page.Total != 4 || len(page.Rows) != 4 {
		t.Fatalf("page = %#v, want the ask, the comment thread and the two message threads", page)
	}
	bob := map[string]any{"kind": "user", "id": "bob"}
	for _, want := range []struct {
		name, thread, kind string
		author             map[string]any
	}{
		{"the ask's asker", ask.ID, "ask", bob},
		{"the root comment's author", root.ID, "comment", bob},
		{"the root message's author", message.ID, "message", bob},
		{"the Legion daemon's session", lifecycle.ID, "message", daemon},
	} {
		row := apitest.ReplyRow(t, page, want.thread)
		if row.Kind != want.kind {
			t.Errorf("%s: row kind = %q, want %q", want.name, row.Kind, want.kind)
		}
		if row.Reply.Author.Kind != replier["kind"] || row.Reply.Author.ID != replier["id"] {
			t.Errorf("%s: the newest reply's author = %#v, want the replying session", want.name, row.Reply.Author)
		}
		if row.RootAuthor == nil || row.RootAuthor.Kind != want.author["kind"] || row.RootAuthor.ID != want.author["id"] {
			t.Errorf("%s: root_author = %#v, want %s %s", want.name, row.RootAuthor, want.author["kind"], want.author["id"])
		}
	}

	btw, _ := apitest.AgentThread(t, handler, "btw", "Deploy is tonight.", "Noted.")
	agents := apitest.GetMyReplies(t, handler, "alice", "?kind=agent")
	if row := apitest.ReplyRow(t, agents, btw.ID); row.Kind != "agent" || row.RootAuthor != nil {
		t.Fatalf("agent row = %#v, want an agent row with no root_author", row)
	}
	for _, row := range agents.Rows {
		if row.RootAuthor != nil {
			t.Fatalf("agent row %s carries root_author %#v, want none", row.ThreadID, row.RootAuthor)
		}
	}
}

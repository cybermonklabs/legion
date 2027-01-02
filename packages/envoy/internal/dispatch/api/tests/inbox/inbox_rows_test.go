//go:build testhooks

package inbox_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestInboxRowsCarryThePriorityProjectReadMarkCountAndAnchor(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Fields", "The quick brown fox.")
	apitest.SetIssuePriority(t, handler, issue.Key, 1)
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Which fox?", "anchor": map[string]any{"artifact": "spec", "quote": "brown fox"},
	}, "alice")
	comments := "/api/v1/issues/" + issue.Key + "/comments"
	apitest.SessionComment(t, handler, comments, map[string]any{"body": "The quick one.", "reply_to": root.ID})
	second := apitest.SessionComment(t, handler, comments, map[string]any{"body": "And the lazy dog.", "reply_to": root.ID})

	row := apitest.ThreadRowV2(t, apitest.GetMyThreadsV2(t, handler, "alice", ""), root.ID)
	if row.Priority == nil || *row.Priority != 1 {
		t.Fatalf("priority = %v, want 1", row.Priority)
	}
	if row.Project == nil || *row.Project != "TEST" {
		t.Fatalf("project = %v, want TEST", row.Project)
	}
	if row.ReadThrough == nil || !row.ReadThrough.Equal(root.CreatedAt) {
		t.Fatalf("read_through = %v, want alice's own write at %s", row.ReadThrough, root.CreatedAt)
	}
	if !row.Unread || row.UnreadCount != 2 {
		t.Fatalf("unread = %v, unread_count = %d, want true and the two session replies", row.Unread, row.UnreadCount)
	}
	if row.Anchor == nil || row.Anchor.Quote != "brown fox" || row.Anchor.ArtifactID == "" || row.Anchor.MarkID == "" || row.Anchor.Orphaned {
		t.Fatalf("anchor = %#v, want the root's mark on the issue's spec", row.Anchor)
	}
	if row.Session != nil || len(row.UnreadReplyIDs) != 0 {
		t.Fatalf("row = %#v, want no session and no reply ids on a Reply row", row)
	}

	if marked := apitest.MarkThreadReadV2(t, handler, "alice", root.ID, second.CreatedAt.Add(-time.Microsecond)); marked.Code != http.StatusOK {
		t.Fatalf("mark: status=%d body=%s", marked.Code, marked.Body.String())
	}
	if row := apitest.ThreadRowV2(t, apitest.GetMyThreadsV2(t, handler, "alice", ""), root.ID); row.UnreadCount != 1 || !row.Unread {
		t.Fatalf("after reading the first reply: unread_count = %d, unread = %v, want 1 and true", row.UnreadCount, row.Unread)
	}
}

func TestInboxRowsCarryTheirIssuesStatus(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Status", "The spec.")
	asked := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which way?", "asked_of": "alice", "actor": apitest.SessionActor(),
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	askID := apitest.DecodeBody[model.Ask](t, asked).ID
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Which fox?"}, "alice")
	apitest.SessionComment(t, handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "The quick one.", "reply_to": root.ID})

	for _, status := range []string{"todo", "in_progress"} {
		if moved := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": status}, "alice"); moved.Code != http.StatusOK {
			t.Fatalf("move to %s: status=%d body=%s", status, moved.Code, moved.Body.String())
		}
		got := map[string]string{}
		for _, item := range readUnifiedInboxAs(t, handler, "alice", "").Items {
			switch {
			case item.Ask != nil && item.Ask.ID == askID:
				got["unified ask"] = core.DerefForTest(item.Ask.Issue.Status)
			case item.Thread != nil && item.Thread.ThreadID == root.ID:
				got["unified thread"] = core.DerefForTest(item.Thread.IssueStatus)
			}
		}
		got["reply"] = core.DerefForTest(apitest.ThreadRowV2(t, apitest.GetMyThreadsV2(t, handler, "alice", ""), root.ID).IssueStatus)
		listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
		if listed.Code != http.StatusOK {
			t.Fatalf("inbox: status=%d body=%s", listed.Code, listed.Body.String())
		}
		for _, ask := range apitest.DecodeBody[[]inbox.InboxAskForTest](t, listed) {
			if ask.ID == askID {
				got["v1 ask"] = core.DerefForTest(ask.Issue.Status)
			}
		}
		read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+askID, nil, "alice")
		if read.Code != http.StatusOK {
			t.Fatalf("read ask: status=%d body=%s", read.Code, read.Body.String())
		}
		got["v2 ask"] = core.DerefForTest(apitest.DecodeBody[displaymodel.AskV2](t, read).Issue.Status)
		want := map[string]string{"unified ask": status, "unified thread": status, "reply": status, "v1 ask": status, "v2 ask": status}
		if !maps.Equal(got, want) {
			t.Fatalf("issue status on the rows = %v, want %v", got, want)
		}
	}
}

func TestInboxRowsCountEveryUnreadMessageInAThread(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Messages", "A spec")
	root := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Status?"}, "alice")
	first := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Green.", "in_reply_to": root.ID, "actor": apitest.SessionActor(),
	})
	if first.Code != http.StatusCreated {
		t.Fatalf("session reply: status=%d body=%s", first.Code, first.Body.String())
	}
	deeper := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "And deploying.", "in_reply_to": apitest.DecodeBody[model.Message](t, first).ID, "actor": apitest.SessionActor(),
	})
	if deeper.Code != http.StatusCreated {
		t.Fatalf("deeper session reply: status=%d body=%s", deeper.Code, deeper.Body.String())
	}
	if row := apitest.ThreadRowV2(t, apitest.GetMyThreadsV2(t, handler, "alice", ""), root.ID); row.UnreadCount != 2 {
		t.Fatalf("unread_count = %d, want the reply and the reply under it", row.UnreadCount)
	}
}

func TestInboxRowsListDirectAgentThreadsIncludingAcceptedSend(t *testing.T) {
	t.Parallel()
	handler, _, accepted, acceptedReply, _ := testserver.DirectConversationFrom(t, "alice")
	if response := apitest.AcceptDelivery(t, handler, accepted.ID, 1, "s1"); response.Code != http.StatusOK {
		t.Fatalf("accept: status=%d body=%s", response.Code, response.Body.String())
	}
	if replied := acceptedReply("A card is open."); replied.Code != http.StatusCreated {
		t.Fatalf("reply to the accepted send: status=%d body=%s", replied.Code, replied.Body.String())
	}

	btw, btwReply := apitest.AgentThread(t, handler, "btw", "Deploy is tonight.", "Noted.")
	send, _ := apitest.AgentThread(t, handler, "aside", "Where is the runbook?", "In the spec.")

	broadcast := apitest.PostBroadcast(t, handler, map[string]any{
		"body": "Stand down.", "delivery": "btw", "session_ids": []string{"s1"},
	}, "alice")
	if broadcast.Code != http.StatusCreated {
		t.Fatalf("broadcast: status=%d body=%s", broadcast.Code, broadcast.Body.String())
	}
	recipients := apitest.DecodeBody[apitest.BroadcastResponse](t, broadcast).Recipients
	if len(recipients) != 1 {
		t.Fatalf("broadcast recipients = %#v, want s1 alone", recipients)
	}
	copied := recipients[0].Message.ID
	if replied := apitest.ReplyTo(t, handler, copied, "Standing down."); replied.Code != http.StatusCreated {
		t.Fatalf("reply to the broadcast's copy: status=%d body=%s", replied.Code, replied.Body.String())
	}

	page := apitest.GetMyThreadsV2(t, handler, "alice", "?kind=agent")
	if apitest.ThreadsTotalV2(t, page) != 4 || len(page.Items) != 4 {
		t.Fatalf("page = %#v, want the BTW, broadcast, accepted send and unaccepted send", page)
	}
	for _, want := range []string{btw.ID, send.ID, copied, accepted.ID} {
		if !apitest.ListsThreadV2(page, want) {
			t.Fatalf("thread %s is not listed: %#v", want, page.Items)
		}
	}
	row := apitest.ThreadRowV2(t, page, btw.ID)
	if row.Kind != "agent" || row.Ref != "/agents/s1/live" || row.Subject != "Deploy is tonight." {
		t.Fatalf("agent row = %#v, want the BTW named by its body, linking the live view", row)
	}
	if row.Session == nil || row.Session.ID != "s1" || row.Session.Name == "" {
		t.Fatalf("agent row's session = %#v, want s1 by name", row.Session)
	}
	if row.Issue != nil || row.Document != nil || row.Priority != nil || row.Project != nil || row.ReadThrough != nil {
		t.Fatalf("agent row = %#v, want no owner, no priority, no project and no read mark", row)
	}
	if !row.Unread || row.UnreadCount != 1 || len(row.UnreadReplyIDs) != 1 || row.UnreadReplyIDs[0] != btwReply.ID {
		t.Fatalf("agent row = %#v, want its one unread reply %s", row, btwReply.ID)
	}
	if row.Reply.ID != btwReply.ID || row.Reply.Author.Kind != "session" || row.Reply.FirstLine != "Noted." {
		t.Fatalf("agent row's reply = %#v, want the session's reply", row.Reply)
	}

	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Narrowed", "A spec")
	if narrowed := apitest.GetMyThreadsV2(t, handler, "alice", "?kind=agent&issue="+issue.Key); apitest.ThreadsTotalV2(t, narrowed) != 0 || len(narrowed.Items) != 0 {
		t.Fatalf("?issue= page = %#v, want no Agent row", narrowed)
	}
}

func TestInboxAgentRowCutsNoReferenceInHalf(t *testing.T) {
	t.Parallel()
	handler, _, _, _, _ := testserver.DirectConversationFrom(t, "alice")
	lead := strings.Repeat("x", 151) + " "
	root, _ := apitest.AgentThread(t, handler, "btw", lead+"CORE-1234 ships tonight.\nMore.", lead+"dispatch://CORE-1/spec holds it.")

	row := apitest.ThreadRowV2(t, apitest.GetMyThreadsV2(t, handler, "alice", "?kind=agent"), root.ID)
	want := strings.Repeat("x", 151) + "…"
	if row.Subject != want {
		t.Fatalf("agent row's subject = %q, want %q: the key the cut falls inside left out whole", row.Subject, want)
	}
	if row.Reply.FirstLine != want {
		t.Fatalf("agent row's reply = %q, want %q: the address the cut falls inside left out whole", row.Reply.FirstLine, want)
	}
}

func TestAgentStateStillCountsAnAcceptedSendsUnreadReply(t *testing.T) {
	t.Parallel()
	handler, _, root, reply, _ := testserver.DirectConversationFrom(t, "alice")
	if response := apitest.AcceptDelivery(t, handler, root.ID, 1, "s1"); response.Code != http.StatusOK {
		t.Fatalf("accept: status=%d body=%s", response.Code, response.Body.String())
	}
	if replied := reply("Taken as a turn."); replied.Code != http.StatusCreated {
		t.Fatalf("reply: status=%d body=%s", replied.Code, replied.Body.String())
	}
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks/agent/s1", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read alice's mark on s1: status=%d body=%s", read.Code, read.Body.String())
	}
	if got := apitest.DecodeBody[inbox.MarkV2ForTest](t, read).UnreadReplies; got == nil || *got != 1 {
		t.Fatalf("the mark on s1 is %s, want 1 unread reply: the badge still counts an accepted Send's reply", read.Body.String())
	}
	if page := apitest.GetMyThreadsV2(t, handler, "alice", "?kind=agent"); apitest.ThreadsTotalV2(t, page) != 1 || len(page.Items) != 1 || page.Items[0].ThreadID != root.ID {
		t.Fatalf("agent page = %#v, want the accepted Send's reply", page)
	}
}

func TestAnAgentThatIsOnlyPinnedKeepsItsRepliesUnread(t *testing.T) {
	t.Parallel()
	handler, _, root, reply, _ := testserver.DirectConversationFrom(t, "alice")
	if replied := reply("On it."); replied.Code != http.StatusCreated {
		t.Fatalf("reply: status=%d body=%s", replied.Code, replied.Body.String())
	}
	if pinned := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/agents/s1/state", map[string]any{"pinned": true}, "alice"); pinned.Code != http.StatusOK {
		t.Fatalf("pin s1: status=%d body=%s", pinned.Code, pinned.Body.String())
	}
	if got := testserver.UnreadReplies(t, handler, "alice", "s1"); got.UnreadReplies != 1 || got.PinnedAt == nil || got.ReadThrough != nil || got.ClearedBefore != nil {
		t.Errorf("the state of s1 is %#v, want one unread reply and the pin alone", got)
	}
	for _, state := range []string{"unread", "inbox"} {
		page := apitest.GetMyThreadsV2(t, handler, "alice", "?kind=agent&state="+state)
		if apitest.ThreadsTotalV2(t, page) != 1 || len(page.Items) != 1 {
			t.Fatalf("the state %s lists %#v, want the conversation with s1 alone", state, page)
		}
		apitest.ThreadRowV2(t, page, root.ID)
	}
}

func TestInboxRowsMergeReplyAndAgentRowsNewestFirst(t *testing.T) {
	t.Parallel()
	handler, _, _, _, _ := testserver.DirectConversationFrom(t, "alice")
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Merged", "A spec")
	older := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Ready?"}, "alice")
	apitest.SessionComment(t, handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Yes.", "reply_to": older.ID})
	newer, _ := apitest.AgentThread(t, handler, "btw", "One more thing.", "On it.")

	page := apitest.GetMyThreadsV2(t, handler, "alice", "?kind=reply,agent")
	if apitest.ThreadsTotalV2(t, page) != 2 || len(page.Items) != 2 {
		t.Fatalf("page = %#v, want the Reply row and the Agent row", page)
	}
	if page.Items[0].ThreadID != newer.ID || page.Items[0].Kind != "agent" || page.Items[1].ThreadID != older.ID {
		t.Fatalf("rows = %#v, want the newest reply first", page.Items)
	}
	if only := apitest.GetMyThreadsV2(t, handler, "alice", ""); apitest.ThreadsTotalV2(t, only) != 1 || len(only.Items) != 1 || only.Items[0].ThreadID != older.ID {
		t.Fatalf("default page = %#v, want the Reply row alone", only)
	}
	one := apitest.GetMyThreadsV2(t, handler, "alice", "?kind=reply,agent&limit=1")
	if apitest.ThreadsTotalV2(t, one) != 2 || len(one.Items) != 1 || one.Items[0].ThreadID != newer.ID || one.Limit != 1 {
		t.Fatalf("limit=1 page = %#v, want the newest row and both kinds in total", one)
	}
	if second := apitest.GetMyThreadsV2(t, handler, "alice", "?kind=reply,agent&limit=1&offset=1"); len(second.Items) != 1 || second.Items[0].ThreadID != older.ID {
		t.Fatalf("offset=1 page = %#v, want the Reply row", second)
	}
}

func TestInboxRowsUnderStateInboxListReadThreads(t *testing.T) {
	t.Parallel()
	handler, _, _, _, _ := testserver.DirectConversationFrom(t, "alice")
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Read", "A spec")
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Ready?"}, "alice")
	reply := apitest.SessionComment(t, handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Yes.", "reply_to": root.ID})
	if marked := apitest.MarkThreadReadV2(t, handler, "alice", root.ID, reply.CreatedAt); marked.Code != http.StatusOK {
		t.Fatalf("mark the thread: status=%d body=%s", marked.Code, marked.Body.String())
	}
	agentRoot, agentReply := apitest.AgentThread(t, handler, "btw", "Deploy is tonight.", "Noted.")
	readReplies := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/agent/s1", map[string]any{
		"read_replies": []string{agentReply.ID},
	}, "alice")
	if readReplies.Code != http.StatusOK {
		t.Fatalf("mark the agent reply read: status=%d body=%s", readReplies.Code, readReplies.Body.String())
	}

	if unread := apitest.GetMyThreadsV2(t, handler, "alice", "?kind=reply,agent"); apitest.ThreadsTotalV2(t, unread) != 0 || len(unread.Items) != 0 {
		t.Fatalf("unread page = %#v, want nothing once both are read", unread)
	}
	inbox := apitest.GetMyThreadsV2(t, handler, "alice", "?kind=reply,agent&state=inbox")
	if apitest.ThreadsTotalV2(t, inbox) != 2 || len(inbox.Items) != 2 {
		t.Fatalf("state=inbox page = %#v, want both read threads", inbox)
	}
	if row := apitest.ThreadRowV2(t, inbox, root.ID); row.Unread || row.UnreadCount != 0 || row.DismissedAt != nil {
		t.Fatalf("read Reply row = %#v, want it drawn as read and undismissed", row)
	}
	if row := apitest.ThreadRowV2(t, inbox, agentRoot.ID); row.Unread || row.UnreadCount != 0 ||
		len(row.UnreadReplyIDs) != 0 || row.Reply.ID != agentReply.ID || row.DismissedAt != nil {
		t.Fatalf("read Agent row = %#v, want it drawn as read and undismissed with its newest reply", row)
	}
	refused := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/threads?state=all", nil, "alice")
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"code":"INVALID_QUERY"`) {
		t.Fatalf("state=all: status=%d body=%s, want 400 INVALID_QUERY", refused.Code, refused.Body.String())
	}
}

func TestInboxRowsKeepAnOpenAskNobodyElsesInboxRowCovers(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateInteractionIssue(t, handler, "TEST", "Asks", "A spec")
	document := testserver.CreateProjectDocument(t, handler, "TEST", "Runbook", "# Runbook\n\nStep one.\n")
	apitest.GetMyThreadsV2(t, handler, "bob", "")
	if moved := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/TEST",
		map[string]any{"default_assignee": "bob"}, "alice"); moved.Code != http.StatusOK {
		t.Fatalf("move TEST's default to bob: status=%d body=%s", moved.Code, moved.Body.String())
	}

	mine := apitest.CreateAnswerListIssue(t, handler, "Mine")
	apitest.AssignIssue(t, handler, mine.Key, "alice")
	bobs := apitest.CreateAnswerListIssue(t, handler, "Bob's")
	apitest.AssignIssue(t, handler, bobs.Key, "bob")
	nobodys := apitest.CreateAnswerListIssue(t, handler, "Nobody's")
	apitest.AssignIssue(t, handler, nobodys.Key, "")

	asks := map[string]string{}
	for key, issueKey := range map[string]string{"mine": mine.Key, "bobs": bobs.Key, "nobodys": nobodys.Key} {
		ask := apitest.CreateAnswerListAsk(t, handler, issueKey, "Which way on "+key+"?")
		apitest.CreateThreadComment(t, handler, issueKey, map[string]any{"body": "Why ask?", "ask_id": ask.ID}, "alice")
		apitest.SessionComment(t, handler, "/api/v1/issues/"+issueKey+"/comments", map[string]any{"body": "Because.", "ask_id": ask.ID})
		asks[key] = ask.ID
	}
	onDocument := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Is step one current?", "actor": apitest.SessionActor(),
	})
	if onDocument.Code != http.StatusCreated {
		t.Fatalf("document ask: status=%d body=%s", onDocument.Code, onDocument.Body.String())
	}
	documentAsk := apitest.DecodeBody[model.Ask](t, onDocument)
	alicesReply := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{
		"body": "Why?", "ask_id": documentAsk.ID,
	}, "alice")
	if alicesReply.Code != http.StatusCreated {
		t.Fatalf("alice's reply on the document ask: status=%d body=%s", alicesReply.Code, alicesReply.Body.String())
	}
	apitest.SessionComment(t, handler, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{
		"body": "Because.", "ask_id": documentAsk.ID,
	})

	page := apitest.GetMyThreadsV2(t, handler, "alice", "")
	if apitest.ListsThreadV2(page, asks["mine"]) {
		t.Fatalf("an open ask on alice's own open issue is listed: %#v", page.Items)
	}
	for name, id := range map[string]string{
		"bob's issue":                     asks["bobs"],
		"an issue nobody holds":           asks["nobodys"],
		"a document of bob's own project": documentAsk.ID,
	} {
		if !apitest.ListsThreadV2(page, id) {
			t.Fatalf("the open ask on %s is not listed: %#v", name, page.Items)
		}
	}
	if apitest.ThreadsTotalV2(t, page) != 3 {
		t.Fatalf("total = %d, want the three asks no Inbox row of alice's covers", apitest.ThreadsTotalV2(t, page))
	}
}

func TestInboxRowsAnswerWithTheSnapshotsOwnTime(t *testing.T) {
	t.Parallel()
	handler, database, _, _, _ := testserver.DirectConversationFrom(t, "alice")
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "As of", "A spec")
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Ready?"}, "alice")
	apitest.SessionComment(t, handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Yes.", "reply_to": root.ID})
	apitest.AgentThread(t, handler, "btw", "Deploy is tonight.", "Noted.")

	before := testserver.DatabaseNow(t, database.Pool)
	page := apitest.GetMyThreadsV2(t, handler, "alice", "?kind=reply,agent")
	if page.AsOf.IsZero() || len(page.Items) != 2 {
		t.Fatalf("page = %#v, want both rows and an as_of", page)
	}
	for _, row := range page.Items {
		if page.AsOf.Before(row.Reply.CreatedAt) {
			t.Fatalf("as_of %s is before %s's reply at %s", page.AsOf, row.ThreadID, row.Reply.CreatedAt)
		}
	}
	if after := testserver.DatabaseNow(t, database.Pool); page.AsOf.Before(before) || page.AsOf.After(after) {
		t.Fatalf("as_of = %s, want the database's own clock between %s and %s", page.AsOf, before, after)
	}
}

func TestInboxRowsWithNoLimitAnswerEveryThread(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Every row", "A spec")
	const threads = 51
	for index := range threads {
		var root string
		if err := database.Pool.QueryRow(context.Background(), `
			insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', $2)
			returning id::text
		`, issue.Key, fmt.Sprintf("Thread %d", index)).Scan(&root); err != nil {
			t.Fatalf("seed thread %d: %v", index, err)
		}
		if _, err := database.Pool.Exec(context.Background(), `
			insert into comments (issue_key, author, body, reply_to)
			values ($1, '{"kind":"session","id":"s1"}', $2, $3::uuid)
		`, issue.Key, fmt.Sprintf("Reply %d", index), root); err != nil {
			t.Fatalf("seed reply %d: %v", index, err)
		}
	}

	page := apitest.GetMyReplies(t, handler, "alice", "")
	if page.Total != threads || len(page.Rows) != page.Total || page.Limit != 0 {
		t.Fatalf("unpaged page = %d rows of %d (limit %d), want every one of %d", len(page.Rows), page.Total, page.Limit, threads)
	}
	paged := apitest.GetMyReplies(t, handler, "alice", "?limit=50")
	if paged.Total != threads || len(paged.Rows) != 50 || paged.Limit != 50 {
		t.Fatalf("limit=50 page = %d rows of %d, want 50", len(paged.Rows), paged.Total)
	}
	last := apitest.GetMyReplies(t, handler, "alice", "?limit=50&offset=50")
	if len(last.Rows) != 1 || last.Rows[0].ThreadID != page.Rows[50].ThreadID {
		t.Fatalf("offset=50 page = %#v, want the row the first page left", last.Rows)
	}
}

func TestInboxRowsRefuseAKindStateOrPageTheyCannotRead(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Refusals", "A spec")
	document := testserver.CreateProjectDocument(t, handler, "TEST", "Runbook", "# Runbook\n")
	for query, code := range map[string]string{
		"?kind=":             "INVALID_QUERY",
		"?kind=asks":         "INVALID_QUERY",
		"?kind=reply,agents": "INVALID_QUERY",
		"?state=":            "INVALID_QUERY",
		"?state=read":        "INVALID_QUERY",
		"?limit=0":           "INVALID_LIMIT",
		"?limit=201":         "INVALID_LIMIT",
		"?issue=" + issue.Key + "&artifact=" + document.ID: "INVALID_QUERY",
		"?artifact=not-a-uuid":                             "INVALID_QUERY",
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/threads"+query, nil, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+code+`"`) {
			t.Fatalf("%s: status=%d body=%s, want 400 %s", query, response.Code, response.Body.String(), code)
		}
	}
}

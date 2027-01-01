//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model/payloadcases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestMyRepliesListsACommentThreadASessionRepliedIn(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Replies", "A spec")
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Ship it on Friday?\nOr wait."}, "alice")
	if page := apitest.GetMyReplies(t, handler, "alice", ""); page.Total != 0 || len(page.Rows) != 0 {
		t.Fatalf("before any reply: %#v, want an empty page", page)
	}
	reply := apitest.SessionComment(t, handler, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Friday works.\nDetails below.", "reply_to": root.ID,
	})

	page := apitest.GetMyReplies(t, handler, "alice", "")
	if page.Total != 1 || len(page.Rows) != 1 || page.Limit != 0 || page.Offset != 0 {
		t.Fatalf("page = %#v, want one row of an unpaged read", page)
	}
	row := page.Rows[0]
	if row.ThreadID != root.ID || row.Kind != "comment" || row.Ref != "/issues/"+issue.Key+"/comments/"+root.ID {
		t.Fatalf("row = %#v, want the comment thread's root and its item route", row)
	}
	if row.Issue == nil || row.Issue.Key != issue.Key || row.Issue.Title != "Replies" || row.Document != nil {
		t.Fatalf("row owner = %#v, want the issue", row)
	}
	if row.Subject != "Ship it on Friday?" {
		t.Fatalf("subject = %q, want the root's first line", row.Subject)
	}
	if row.Reply.ID != reply.ID || row.Reply.Author.Kind != "session" || row.Reply.FirstLine != "Friday works." || !row.Reply.CreatedAt.Equal(reply.CreatedAt) {
		t.Fatalf("reply = %#v, want the session's reply %s", row.Reply, reply.ID)
	}
	if bob := apitest.GetMyReplies(t, handler, "bob", ""); bob.Total != 0 || len(bob.Rows) != 0 {
		t.Fatalf("bob's page = %#v, want none of alice's rows", bob)
	}
}

func TestMyRepliesCutsNoReferenceInHalf(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Long lines", "A spec")
	lead := strings.Repeat("x", 151) + " "
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": lead + "CORE-1234 decides it.\nOr wait.",
	}, "alice")
	apitest.SessionComment(t, handler, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{
		"body": lead + "[the spec](dispatch://" + issue.Key + "/spec) agrees.", "reply_to": root.ID,
	})

	row := apitest.ReplyRow(t, apitest.GetMyReplies(t, handler, "alice", ""), root.ID)
	want := strings.Repeat("x", 151) + "…"
	if row.Subject != want {
		t.Fatalf("subject = %q, want %q: the key the cut falls inside left out whole", row.Subject, want)
	}
	if row.Reply.FirstLine != want {
		t.Fatalf("reply's first line = %q, want %q: the link the cut falls inside left out whole", row.Reply.FirstLine, want)
	}
}

func TestMyRepliesKeepsWhatTheInboxDoesNotShow(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Open ask", "A spec")
	closing := apitest.CreateAnswerListIssue(t, handler, "Closing")
	answered := apitest.CreateAnswerListIssue(t, handler, "Answered")
	apitest.AssignIssue(t, handler, issue.Key, "alice")
	apitest.AssignIssue(t, handler, closing.Key, "alice")

	open := apitest.CreateAnswerListAsk(t, handler, issue.Key, "Which way?")
	apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Why ask?", "ask_id": open.ID}, "alice")
	apitest.SessionComment(t, handler, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{"body": "Because.", "ask_id": open.ID})

	onClosed := apitest.CreateAnswerListAsk(t, handler, closing.Key, "Still need this?")
	apitest.CreateThreadComment(t, handler, closing.Key, map[string]any{"body": "Maybe.", "ask_id": onClosed.ID}, "alice")
	apitest.SessionComment(t, handler, "/api/v2/issues/"+closing.Key+"/comments", map[string]any{"body": "Noted.", "ask_id": onClosed.ID})

	decided := apitest.CreateAnswerListAsk(t, handler, answered.Key, "Ship?")
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+decided.ID+"/answer", map[string]any{"text": "Yes."}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("answer: status=%d body=%s", response.Code, response.Body.String())
	}
	after := apitest.SessionComment(t, handler, "/api/v2/issues/"+answered.Key+"/comments", map[string]any{"body": "Shipped, thanks.", "ask_id": decided.ID})

	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Resolve me"}, "alice")
	apitest.SessionComment(t, handler, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{"body": "Done.", "reply_to": root.ID})
	if response := apitest.PutCommentState(t, handler, root.ID, "resolved", "alice"); response.Code != http.StatusOK {
		t.Fatalf("resolve: status=%d body=%s", response.Code, response.Body.String())
	}

	page := apitest.GetMyReplies(t, handler, "alice", "")
	if apitest.ListsThread(page, open.ID) || apitest.ListsThread(page, onClosed.ID) {
		t.Fatalf("page = %#v, want neither open ask while both issues are open", page.Rows)
	}
	if row := apitest.ReplyRow(t, page, decided.ID); row.Kind != "ask" || row.Ref != "/issues/"+answered.Key+"/asks/"+decided.ID || row.Subject != "Ship?" || row.Reply.ID != after.ID {
		t.Fatalf("answered ask row = %#v", row)
	}
	apitest.ReplyRow(t, page, root.ID)
	if page.Total != 2 {
		t.Fatalf("total = %d, want 2", page.Total)
	}

	if closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+closing.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close issue: status=%d body=%s", closed.Code, closed.Body.String())
	}
	page = apitest.GetMyReplies(t, handler, "alice", "")
	if apitest.ListsThread(page, open.ID) {
		t.Fatalf("the open ask on an open issue is listed: %#v", page.Rows)
	}
	if row := apitest.ReplyRow(t, page, onClosed.ID); row.Kind != "ask" {
		t.Fatalf("open ask on a closed issue = %#v", row)
	}
	if page.Total != 3 {
		t.Fatalf("total = %d, want 3", page.Total)
	}
}

func TestMyRepliesListsAnAnswerSomeoneElseGave(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Regions", "A spec")
	asked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which region?",
		"options":  []map[string]string{{"label": "eu-west-1"}, {"label": "us-east-1"}},
	}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("alice's ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, asked)
	if page := apitest.GetMyReplies(t, handler, "alice", ""); page.Total != 0 {
		t.Fatalf("before the answer: %#v, want nothing (an open ask the Inbox lists)", page)
	}
	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
		"selected": []string{"eu-west-1"}, "text": "Closest to the users.",
	}, "bob")
	if answered.Code != http.StatusOK {
		t.Fatalf("bob's answer: status=%d body=%s", answered.Code, answered.Body.String())
	}
	answer := apitest.DecodeBody[model.Ask](t, answered).Answer

	row := apitest.ReplyRow(t, apitest.GetMyReplies(t, handler, "alice", ""), ask.ID)
	if row.Kind != "ask" || row.Subject != "Which region?" || row.Reply.Kind != "answer" || row.Reply.ID != ask.ID {
		t.Fatalf("row = %#v, want the ask with its answer as the reply", row)
	}
	if row.Reply.Author != (model.Actor{Kind: "user", ID: "bob"}) || row.Reply.FirstLine != "eu-west-1 - Closest to the users." {
		t.Fatalf("reply = %#v, want bob's answer with its option and text", row.Reply)
	}
	if bob := apitest.GetMyReplies(t, handler, "bob", ""); bob.Total != 0 {
		t.Fatalf("bob's page = %#v, want his own answer read", bob)
	}

	if marked := apitest.MarkThreadRead(t, handler, "alice", ask.ID, answer.At); marked.Code != http.StatusNoContent {
		t.Fatalf("mark: status=%d body=%s", marked.Code, marked.Body.String())
	}
	if page := apitest.GetMyReplies(t, handler, "alice", ""); page.Total != 0 {
		t.Fatalf("after a mark through the answer's own time: %#v, want it read", page)
	}
}

// If this test fails because it is brittle, delete it.
func TestMyRepliesListsDocumentAndMessageThreads(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Documents", "The quick brown fox.")
	other := apitest.CreateAnswerListIssue(t, handler, "Other")
	document := testserver.CreateProjectDocument(t, handler, "TEST", "Runbook", "# Runbook\n\nStep one.\n")

	anchored := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Which fox?", "anchor": map[string]any{"artifact": "spec", "quote": "brown fox"},
	}, "alice")
	apitest.SessionComment(t, handler, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{"body": "The quick one.", "reply_to": anchored.ID})

	onDocument := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{"body": "Is step one current?"}, "alice")
	if onDocument.Code != http.StatusCreated {
		t.Fatalf("document comment: status=%d body=%s", onDocument.Code, onDocument.Body.String())
	}
	documentRoot := apitest.DecodeBody[model.Comment](t, onDocument)
	apitest.SessionComment(t, handler, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{"body": "Yes.", "reply_to": documentRoot.ID})

	message := apitest.CreateIssueMessage(t, handler, other.Key, map[string]any{"body": "Status?"}, "alice")
	answer := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+other.Key+"/messages", map[string]any{
		"body": "Green.", "in_reply_to": message.ID, "actor": apitest.SessionActor(),
	})
	if answer.Code != http.StatusCreated {
		t.Fatalf("session message reply: status=%d body=%s", answer.Code, answer.Body.String())
	}
	messageReply := apitest.DecodeBody[model.Message](t, answer)

	page := apitest.GetMyReplies(t, handler, "alice", "")
	if page.Total != 3 {
		t.Fatalf("total = %d, want 3: %#v", page.Total, page.Rows)
	}
	if row := apitest.ReplyRow(t, page, anchored.ID); row.Kind != "comment" || row.Ref != "/issues/"+issue.Key+"/comments/"+anchored.ID {
		t.Fatalf("anchored comment row = %#v", row)
	}
	row := apitest.ReplyRow(t, page, documentRoot.ID)
	if row.Document == nil || row.Document.Project != "TEST" || row.Document.Slug != document.Slug || row.Issue != nil ||
		row.Ref != "/projects/TEST/documents/"+document.Slug+"?comment="+documentRoot.ID {
		t.Fatalf("project document row = %#v", row)
	}
	if row := apitest.ReplyRow(t, page, message.ID); row.Kind != "message" || row.Ref != "/issues/"+other.Key+"/messages/"+message.ID ||
		row.Subject != "Status?" || row.Reply.ID != messageReply.ID || row.Reply.FirstLine != "Green." {
		t.Fatalf("message row = %#v", row)
	}

	byIssue := apitest.GetMyReplies(t, handler, "alice", "?issue="+issue.Key)
	if byIssue.Total != 1 || len(byIssue.Rows) != 1 || byIssue.Rows[0].ThreadID != anchored.ID {
		t.Fatalf("?issue= page = %#v", byIssue)
	}
	byDocument := apitest.GetMyReplies(t, handler, "alice", "?artifact="+document.ID)
	if byDocument.Total != 1 || len(byDocument.Rows) != 1 || byDocument.Rows[0].ThreadID != documentRoot.ID {
		t.Fatalf("?artifact= page = %#v", byDocument)
	}
	for _, query := range []string{"?issue=" + issue.Key + "&artifact=" + document.ID, "?limit=0", "?artifact=not-a-uuid"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/replies"+query, nil, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_QUERY"`) {
			t.Fatalf("%s: status=%d body=%s", query, response.Code, response.Body.String())
		}
	}
	if bearer := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v1/me/replies", nil); bearer.Code != http.StatusForbidden ||
		!strings.Contains(bearer.Body.String(), `"code":"`+apicode.OAuthScopeRequired.V1Name()+`"`) {
		t.Fatalf("the shared token's reply page: status=%d body=%s, want 403 %s", bearer.Code, bearer.Body.String(), apicode.OAuthScopeRequired.V1Name())
	}
	own := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/me/replies", nil,
		testserver.PersonalTokenHolding(t, database, model.ScopePerson))
	if own.Code != http.StatusOK {
		t.Fatalf("Alice's own token reading her reply page: status=%d body=%s", own.Code, own.Body.String())
	}
	if read := apitest.DecodeBody[displaymodel.MyRepliesResponse](t, own); read.Total != 3 {
		t.Fatalf("Alice's own token read %d threads, want her three", read.Total)
	}
}

func TestMyRepliesCountsASessionUnderThePersonsOwnToken(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Own token", "A spec")
	minted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]string{"name": "mine"}, "alice")
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint token: status=%d body=%s", minted.Code, minted.Body.String())
	}
	token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token

	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Can you check?"}, "alice")
	reply := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Checked.", "reply_to": root.ID, "actor": map[string]any{"kind": "session", "id": "alices-session"},
	}, token)
	if reply.Code != http.StatusCreated {
		t.Fatalf("reply under alice's token: status=%d body=%s", reply.Code, reply.Body.String())
	}
	if row := apitest.ReplyRow(t, apitest.GetMyReplies(t, handler, "alice", ""), root.ID); row.Reply.Author.ID != "alices-session" {
		t.Fatalf("row = %#v, want the session's reply", row)
	}

	var cased string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"Alice"}', 'Cased.')
		returning id::text
	`, issue.Key).Scan(&cased); err != nil {
		t.Fatalf("insert a cased comment: %v", err)
	}
	apitest.SessionComment(t, handler, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{"body": "Seen.", "reply_to": cased})
	apitest.ReplyRow(t, apitest.GetMyReplies(t, handler, "ALICE", ""), cased)
}

func TestMarkThreadReadClearsTheRowUntilTheNextReply(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Mark", "A spec")
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Ready?"}, "alice")
	first := apitest.SessionComment(t, handler, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{"body": "Yes.", "reply_to": root.ID})

	if response := apitest.MarkThreadRead(t, handler, "alice", root.ID, first.CreatedAt); response.Code != http.StatusNoContent {
		t.Fatalf("mark: status=%d body=%s", response.Code, response.Body.String())
	}
	if apitest.ListsThread(apitest.GetMyReplies(t, handler, "alice", ""), root.ID) {
		t.Fatalf("a read thread is still listed")
	}
	if got := apitest.CountEvents(t, database, "user_thread_state.updated"); got != 1 {
		t.Fatalf("%d user_thread_state.updated events, want 1", got)
	}
	var login, thread, project string
	var notify bool
	if err := database.Pool.QueryRow(context.Background(), `
		select payload->>'login', payload->>'thread_id', project_key, notify from events where type = 'user_thread_state.updated'
	`).Scan(&login, &thread, &project, &notify); err != nil {
		t.Fatalf("read the event: %v", err)
	}
	if login != "alice" || thread != root.ID || project != "TEST" || notify {
		t.Fatalf("event = %s %s %s notify=%v, want alice's mark on %s owned by TEST, not notifying", login, thread, project, notify, root.ID)
	}
	payloadcases.RequireNewest(t, database.Pool, apitest.RecordedPayloads+"user_thread_state.updated-writer.json", map[string]any{
		"login": "alice", "thread_id": root.ID,
	})
	if response := apitest.MarkThreadRead(t, handler, "alice", root.ID, first.CreatedAt); response.Code != http.StatusNoContent {
		t.Fatalf("repeat mark: status=%d body=%s", response.Code, response.Body.String())
	}
	if got := apitest.CountEvents(t, database, "user_thread_state.updated"); got != 1 {
		t.Fatalf("a repeat mark appended an event: %d, want 1", got)
	}

	apitest.SessionComment(t, handler, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{"body": "One more thing.", "reply_to": root.ID})
	apitest.ReplyRow(t, apitest.GetMyReplies(t, handler, "alice", ""), root.ID)

	if closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	if response := apitest.MarkThreadRead(t, handler, "alice", root.ID, testserver.DatabaseNow(t, database.Pool)); response.Code != http.StatusNoContent {
		t.Fatalf("mark on a closed issue: status=%d body=%s", response.Code, response.Body.String())
	}
	if apitest.ListsThread(apitest.GetMyReplies(t, handler, "alice", ""), root.ID) {
		t.Fatalf("a thread marked on a closed issue is still listed")
	}

	if response := apitest.MarkThreadRead(t, handler, "bob", root.ID, time.Now()); response.Code != http.StatusNoContent {
		t.Fatalf("bob's mark: status=%d body=%s", response.Code, response.Body.String())
	}
	var bobRows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from user_threads where login = 'bob'`).Scan(&bobRows); err != nil || bobRows != 0 {
		t.Fatalf("bob's rows = %d (%v), want none", bobRows, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestMarkThreadReadRefusesWhatItCannotStore(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now().Add(-time.Hour))
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Refusals", "A spec")
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Root"}, "alice")
	if response := apitest.MarkThreadRead(t, handler, "alice", root.ID, fake.Now().Add(time.Minute+time.Second)); response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_STATE"`) {
		t.Fatalf("future mark: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := apitest.MarkThreadRead(t, handler, "alice", "not-a-uuid", fake.Now()); response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"THREAD_ID_INPUT"`) {
		t.Fatalf("non-uuid thread: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/threads/"+root.ID+"/read", map[string]string{}, "alice"); response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_STATE"`) {
		t.Fatalf("missing read_through: status=%d body=%s", response.Code, response.Body.String())
	}
	if bearer := apitest.SessionRequest(t, handler, http.MethodPut, "/api/v1/me/threads/"+root.ID+"/read", map[string]string{"read_through": fake.Now().UTC().Format(time.RFC3339)}); bearer.Code != http.StatusForbidden {
		t.Fatalf("bearer mark: status=%d body=%s", bearer.Code, bearer.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestMarkThreadReadRacingASessionReply(t *testing.T) {
	t.Parallel()
	t.Run("comment thread", func(t *testing.T) {
		t.Parallel()
		handler, database := testserver.NewTestHandlerWithStore(t)
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Race", "A spec")
		root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Racing"}, "alice")
		for round := range apitest.RaceRounds {
			mark := testserver.DatabaseNow(t, database.Pool)
			marked, replied := apitest.Race(t, round,
				func() *httptest.ResponseRecorder { return apitest.MarkThreadRead(t, handler, "alice", root.ID, mark) },
				func() *httptest.ResponseRecorder {
					return apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{
						"body": "Reply", "reply_to": root.ID, "actor": apitest.SessionActor(),
					})
				})
			if marked.Code != http.StatusNoContent || replied.Code != http.StatusCreated {
				t.Fatalf("round %d: mark %d %s, reply %d %s", round, marked.Code, marked.Body.String(), replied.Code, replied.Body.String())
			}
			reply := apitest.DecodeBody[model.Comment](t, replied)
			through, repliedAt := apitest.ReadThrough(t, database, root.ID)
			if through.Before(mark) {
				t.Fatalf("round %d: read mark %s lost the mark %s", round, through, mark)
			}
			if repliedAt == nil || repliedAt.Before(reply.CreatedAt) {
				t.Fatalf("round %d: replied_at %v lost the reply at %s", round, repliedAt, reply.CreatedAt)
			}
		}
	})
	t.Run("message thread", func(t *testing.T) {
		t.Parallel()
		live := true
		sent := []map[string]any{}
		listener := apitest.SessionListener(t, &live, &sent)
		defer listener.Close()
		handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Message race", "A spec")
		root := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
			"body": "Racing", "target": "session:s1", "delivery": "btw",
		}, "alice")
		for round := range apitest.RaceRounds {
			mark := testserver.DatabaseNow(t, database.Pool)
			body := "Reply " + time.Now().Format(time.RFC3339Nano)
			marked, replied := apitest.Race(t, round,
				func() *httptest.ResponseRecorder { return apitest.MarkThreadRead(t, handler, "alice", root.ID, mark) },
				func() *httptest.ResponseRecorder {
					return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/messages/"+root.ID+"/replies?follow_up=true", map[string]any{
						"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": body,
					})
				})
			if marked.Code != http.StatusNoContent || replied.Code != http.StatusCreated {
				t.Fatalf("round %d: mark %d %s, reply %d %s", round, marked.Code, marked.Body.String(), replied.Code, replied.Body.String())
			}
			reply := apitest.DecodeBody[model.Message](t, replied)
			through, repliedAt := apitest.ReadThrough(t, database, root.ID)
			if through.Before(mark) {
				t.Fatalf("round %d: read mark %s lost the mark %s", round, through, mark)
			}
			if repliedAt == nil || repliedAt.Before(reply.CreatedAt) {
				t.Fatalf("round %d: replied_at %v lost the reply at %s", round, repliedAt, reply.CreatedAt)
			}
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestMarkThreadReadRacingABlockAskAnswerThatRefreshesAnAnchor(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockAskHandler(t)
	issue, askID := apitest.SeedBlockAsk(t, handler, "Block race", "decision", apitest.TransportAsk, "Which transport?")
	anchored := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Say which.", "anchor": map[string]any{"artifact": "spec", "quote": "Which transport"},
	}, "bob")
	first := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{"selected": []string{"REST"}}, "alice")
	if first.Code != http.StatusOK {
		t.Fatalf("first answer: status=%d body=%s", first.Code, first.Body.String())
	}
	answerAt := apitest.DecodeBody[model.Ask](t, first).Answer.At
	refreshes := apitest.CountEvents(t, database, "comment.anchor_refreshed")
	for round := range apitest.RaceRounds {
		if _, err := database.Pool.Exec(context.Background(), `
			update comments set anchor = jsonb_set(anchor, '{quote}', to_jsonb('stale'::text)) where id = $1
		`, anchored.ID); err != nil {
			t.Fatalf("round %d: stale the anchor: %v", round, err)
		}
		apitest.SessionComment(t, handler, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{"body": "Reply", "ask_id": askID})
		selected := []string{"REST", "gRPC"}[round%2]
		mark := testserver.DatabaseNow(t, database.Pool)
		marked, answered := apitest.Race(t, round,
			func() *httptest.ResponseRecorder { return apitest.MarkThreadRead(t, handler, "alice", askID, mark) },
			func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
					"selected": []string{selected}, "expected_answer_at": apiform.Timestamp(answerAt),
				}, "alice")
			})
		if marked.Code != http.StatusNoContent || answered.Code != http.StatusOK {
			t.Fatalf("round %d: mark %d %s, answer %d %s", round, marked.Code, marked.Body.String(), answered.Code, answered.Body.String())
		}
		answerAt = apitest.DecodeBody[model.Ask](t, answered).Answer.At
		through, _ := apitest.ReadThrough(t, database, askID)
		if through.Before(mark) {
			t.Fatalf("round %d: read mark %s lost the mark %s", round, through, mark)
		}
	}
	if got := apitest.CountEvents(t, database, "comment.anchor_refreshed"); got < refreshes+apitest.RaceRounds {
		t.Fatalf("%d anchor refreshes over %d rounds, want one a round: the race never took the refresh path", got-refreshes, apitest.RaceRounds)
	}
}

func TestReplyEventsNameTheThreadsParticipants(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Participants", "A spec")
	comments := "/api/v2/issues/" + issue.Key + "/comments"

	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Who reviews this?"}, "alice")
	apitest.RequireThreadLogins(t, database, "comment.created", root.ID, "alice")
	sessionReply := apitest.SessionComment(t, handler, comments, map[string]any{"body": "I will.", "reply_to": root.ID})
	apitest.RequireThreadLogins(t, database, "comment.created", sessionReply.ID, "alice")
	bobReply := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Me too.", "reply_to": root.ID}, "bob")
	apitest.RequireThreadLogins(t, database, "comment.created", bobReply.ID, "alice", "bob")
	elsewhere := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Unrelated."}, "bob")
	apitest.RequireThreadLogins(t, database, "comment.created", elsewhere.ID, "bob")

	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Status?"}, "alice")
	apitest.RequireThreadLogins(t, database, "message.created", message.ID, "alice")
	answered := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Green.", "in_reply_to": message.ID, "actor": apitest.SessionActor(),
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("session reply: status=%d body=%s", answered.Code, answered.Body.String())
	}
	answer := apitest.DecodeBody[model.Message](t, answered)
	apitest.RequireThreadLogins(t, database, "message.answered", answer.ID, "alice")
	deeper := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Thanks.", "in_reply_to": answer.ID}, "bob")
	apitest.RequireThreadLogins(t, database, "message.answered", deeper.ID, "alice", "bob")

	ask := apitest.CreateAnswerListAsk(t, handler, issue.Key, "Ship on Friday?")
	apitest.RequireThreadLogins(t, database, "ask.opened", ask.ID)
	storetest.LetThreadRowsLackAPart(t, database)
	storetest.PlantSnoozeAlone(t, database, "carol", "ask", ask.ID)
	clarifying := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Why Friday?", "ask_id": ask.ID}, "alice")
	apitest.RequireThreadLogins(t, database, "comment.created", clarifying.ID, "alice")
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{"text": "Yes."}, "bob"); response.Code != http.StatusOK {
		t.Fatalf("answer: status=%d body=%s", response.Code, response.Body.String())
	}
	apitest.RequireThreadLogins(t, database, "ask.answered", ask.ID, "alice", "bob")

	opened := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{"question": "Need a review?"}, "bob")
	if opened.Code != http.StatusCreated {
		t.Fatalf("bob's ask: status=%d body=%s", opened.Code, opened.Body.String())
	}
	bobsAsk := apitest.DecodeBody[model.Ask](t, opened)
	apitest.RequireThreadLogins(t, database, "ask.opened", bobsAsk.ID, "bob")
	if response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+bobsAsk.ID+"/resolve", map[string]any{
		"kind": "resolved", "reason": "Reviewed already.", "actor": apitest.SessionActor(),
	}); response.Code != http.StatusOK {
		t.Fatalf("resolve: status=%d body=%s", response.Code, response.Body.String())
	}
	apitest.RequireThreadLogins(t, database, "ask.resolved", bobsAsk.ID, "bob")
}

func TestDirectMessagesNameTheThreadRootsAuthor(t *testing.T) {
	t.Parallel()
	handler, database, root, reply, _ := testserver.DirectConversationFrom(t, "Alice")
	apitest.RequireThreadLogins(t, database, "message.created", root.ID, "alice")
	direct := reply("On it.")
	if direct.Code != http.StatusCreated {
		t.Fatalf("direct reply: status=%d body=%s", direct.Code, direct.Body.String())
	}
	apitest.RequireThreadLogins(t, database, "message.answered", apitest.DecodeBody[model.Message](t, direct).ID, "alice")

	if _, err := database.Pool.Exec(context.Background(), `
		update messages set author = jsonb_build_object('kind', 'session', 'id', 's0') where id = $1
	`, root.ID); err != nil {
		t.Fatalf("rewrite the thread root's author: %v", err)
	}
	followUp := reply("And the logs are clean.")
	if followUp.Code != http.StatusCreated {
		t.Fatalf("follow-up reply: status=%d body=%s", followUp.Code, followUp.Body.String())
	}
	apitest.RequireThreadLogins(t, database, "message.answered", apitest.DecodeBody[model.Message](t, followUp).ID)

	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Targeted", "A spec")
	targeted := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Can you check the deploy?", "target": "session:s1", "delivery": "aside",
	}, "alice")
	answered := apitest.ReplyTo(t, handler, targeted.ID, "Checked.")
	if answered.Code != http.StatusCreated {
		t.Fatalf("issue reply: status=%d body=%s", answered.Code, answered.Body.String())
	}
	apitest.RequireThreadLogins(t, database, "message.answered", apitest.DecodeBody[model.Message](t, answered).ID, "alice")
}

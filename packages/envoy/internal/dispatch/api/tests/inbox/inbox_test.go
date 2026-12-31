//go:build testhooks

package inbox_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveInbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestInboxCarriesDocumentForDocumentAsks(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create CORE project: status=%d body=%s", response.Code, response.Body.String())
	}
	issueResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "Issue",
	}, "alice")
	if issueResponse.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", issueResponse.Code, issueResponse.Body.String())
	}
	issue := apitest.DecodeBody[model.Issue](t, issueResponse)
	issueAsk := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Issue question", "actor": apitest.SessionActor(),
	})
	if issueAsk.Code != http.StatusCreated {
		t.Fatalf("create issue ask: status=%d body=%s", issueAsk.Code, issueAsk.Body.String())
	}
	artifact := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")
	documentAsk := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifact.ID+"/asks", map[string]any{
		"question": "Document question", "actor": apitest.SessionActor(),
	})
	if documentAsk.Code != http.StatusCreated {
		t.Fatalf("create document ask: status=%d body=%s", documentAsk.Code, documentAsk.Body.String())
	}

	var issueRow, documentRow *core.InboxAskForTest
	inbox := readUnifiedInboxAs(t, handler, "alice", "?waiting_on=anyone")
	if len(inbox.Items) != 2 {
		t.Fatalf("inbox items = %#v, want issue and document asks", inbox.Items)
	}
	for _, item := range inbox.Items {
		if item.Ask == nil {
			t.Fatalf("inbox item = %#v, want an ask", item)
		}
		switch item.Ask.Question {
		case "Issue question":
			issueRow = &item.Ask.InboxAsk
		case "Document question":
			documentRow = &item.Ask.InboxAsk
		}
	}
	if issueRow == nil || issueRow.Issue == nil || issueRow.Issue.Key != issue.Key || issueRow.Issue.Title != "Issue" || issueRow.Document != nil {
		t.Fatalf("issue inbox row = %#v", issueRow)
	}
	if documentRow == nil || documentRow.Document == nil || documentRow.Document.Project != "CORE" || documentRow.Document.Slug != "design-notes" || documentRow.Document.Name != "Design notes" || documentRow.Issue != nil {
		t.Fatalf("document inbox row = %#v", documentRow)
	}

	if asks := readAsksV2(t, handler, "alice", "?project=OPS"); len(asks.Items) != 0 {
		t.Fatalf("asks of OPS = %#v, want none", asks.Items)
	}
	if asks := readAsksV2(t, handler, "alice", "?project=CORE"); len(asks.Items) != 2 {
		t.Fatalf("asks of CORE = %#v, want issue and document asks", asks.Items)
	}
}

func readAsksV2(t *testing.T, handler http.Handler, login, query string) askroutes.AskListV2 {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks"+query, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/asks%s as %s: status=%d body=%s", query, login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[askroutes.AskListV2](t, response)
}

// If this test fails because it is brittle, delete it.
func TestInboxHydratesTheSameThreadsAsAskReads(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Inbox threads", "A spec")
	edited := apitest.CreateEditableAsk(t, handler, issue.Key)
	apitest.ReplyToAskAs(t, handler, issue.Key, edited.ID, "session-replier", "The reply stays visible.")
	if response := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+edited.ID, map[string]any{
		"question": "Which transport is ready?",
		"actor":    apitest.SessionActor(),
	}); response.Code != http.StatusOK {
		t.Fatalf("edit ask: status=%d body=%s", response.Code, response.Body.String())
	}
	untouched := testserver.OpenAskAs(t, handler, issue.Key, "session-untouched", "Which release?")

	inbox := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox?waiting_on=anyone", nil, "alice")
	if inbox.Code != http.StatusOK {
		t.Fatalf("read inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
	}
	type thread struct {
		Replies     []model.Comment     `json:"replies"`
		Edits       []model.AskEdit     `json:"edits"`
		Followers   []model.AskFollower `json:"followers"`
		Claimant    *string             `json:"claimant"`
		Route       *string             `json:"route"`
		RouteStatus *string             `json:"route_status"`
		RouteHolder *string             `json:"route_holder"`
	}
	type askThread struct {
		ID     string `json:"id"`
		Thread thread `json:"thread"`
	}
	rows := apitest.DecodeBody[struct {
		Items []struct {
			Ask askThread `json:"ask"`
		} `json:"items"`
	}](t, inbox).Items
	threads := make(map[string]thread, len(rows))
	for _, row := range rows {
		threads[row.Ask.ID] = row.Ask.Thread
	}
	if held := threads[edited.ID]; len(held.Replies) != 1 || len(held.Edits) != 1 {
		t.Fatalf("inbox thread for %q = %#v, want its reply and its edit", edited.ID, held)
	}

	for _, askID := range []string{edited.ID, untouched} {
		read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+askID+"?include=thread", nil, "alice")
		if read.Code != http.StatusOK {
			t.Fatalf("read ask %q: status=%d body=%s", askID, read.Code, read.Body.String())
		}
		expected := apitest.DecodeBody[askThread](t, read).Thread
		if actual, ok := threads[askID]; !ok || !reflect.DeepEqual(actual, expected) {
			t.Fatalf("inbox thread for %q = %#v, want ask read %#v", askID, actual, expected)
		}
	}
}

func TestInboxCarriesAnchorDocumentForIssueAsk(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Anchored inbox", "A quoted passage.")
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"anchor":   map[string]string{"artifact": "spec", "quote": "quoted passage"},
		"question": "What does this mean?",
		"actor":    apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create anchored issue ask: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, created)

	inbox := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox?waiting_on=anyone", nil, "alice")
	if inbox.Code != http.StatusOK {
		t.Fatalf("read inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
	}
	type inboxAnchorAsk struct {
		ID             string `json:"id"`
		AnchorArtifact *struct {
			Project string `json:"project"`
			Slug    string `json:"slug"`
			Name    string `json:"name"`
			Primary bool   `json:"primary"`
		} `json:"anchor_artifact,omitempty"`
	}
	rows := apitest.DecodeBody[struct {
		Items []struct {
			Ask *inboxAnchorAsk `json:"ask"`
		} `json:"items"`
	}](t, inbox).Items
	var row *inboxAnchorAsk
	for _, item := range rows {
		if item.Ask != nil && item.Ask.ID == ask.ID {
			row = item.Ask
			break
		}
	}
	if row == nil || row.AnchorArtifact == nil || row.AnchorArtifact.Project != "TEST" ||
		row.AnchorArtifact.Slug != "spec" || row.AnchorArtifact.Name != "spec.md" ||
		!row.AnchorArtifact.Primary {
		t.Fatalf("inbox anchor document = %#v, want TEST/spec spec.md primary", row)
	}
}

func TestInboxFiltersByAssignee(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create CORE project: status=%d body=%s", response.Code, response.Body.String())
	}
	createIssueWithAsk := func(title string, body map[string]any, login string) string {
		t.Helper()
		body["project"] = "CORE"
		body["title"] = title
		var response *httptest.ResponseRecorder
		if login != "" {
			response = apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, login)
		} else {
			body["actor"] = apitest.SessionActor()
			response = apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "agent-token")
		}
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", title, response.Code, response.Body.String())
		}
		issue := apitest.DecodeBody[model.Issue](t, response)
		ask := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
			"question": title + " question", "actor": apitest.SessionActor(),
		})
		if ask.Code != http.StatusCreated {
			t.Fatalf("create ask on %s: status=%d body=%s", title, ask.Code, ask.Body.String())
		}
		return issue.Key
	}
	aliceKey := createIssueWithAsk("Alice's", map[string]any{}, "alice")
	bobKey := createIssueWithAsk("Bob's", map[string]any{}, "bob")
	nobodyKey := createIssueWithAsk("Nobody's", map[string]any{}, "")
	artifact := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")
	if documentAsk := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifact.ID+"/asks", map[string]any{
		"question": "Document question", "actor": apitest.SessionActor(),
	}); documentAsk.Code != http.StatusCreated {
		t.Fatalf("create document ask: status=%d body=%s", documentAsk.Code, documentAsk.Body.String())
	}

	questions := func(inbox apiMoveInbox.MeInboxForTest) map[string]*core.InboxAskForTest {
		byQuestion := map[string]*core.InboxAskForTest{}
		for _, item := range inbox.Items {
			if item.Ask != nil {
				byQuestion[item.Ask.Question] = &item.Ask.InboxAsk
			}
		}
		return byQuestion
	}

	mine := questions(readUnifiedInboxAs(t, handler, "Alice", "?waiting_on=me"))
	if len(mine) != 3 || mine["Alice's question"] == nil || mine["Alice's question"].Issue == nil || mine["Alice's question"].Issue.Key != aliceKey {
		t.Fatalf("alice's ?waiting_on=me = %#v, want the three questions that reach her", mine)
	}
	if got := mine["Alice's question"].Issue.Assignee; got == nil || *got != "alice" {
		t.Fatalf("inbox row assignee = %v, want alice", got)
	}
	if row := mine["Nobody's question"]; row == nil || row.Issue == nil || row.Issue.Key != nobodyKey {
		t.Fatalf("the question on the shared token's issue = %#v, want %s's, which CORE defaults to alice",
			row, nobodyKey)
	}
	if row, listed := mine["Document question"]; !listed || row.Issue != nil || row.Document == nil {
		t.Fatalf("the project document's question = %#v (listed=%t), want it in alice's list and owned by no issue",
			row, listed)
	}
	byLogin := questions(readUnifiedInboxAs(t, handler, "alice", "?waiting_on=Bob"))
	if len(byLogin) != 1 || byLogin["Bob's question"] == nil || byLogin["Bob's question"].Issue == nil || byLogin["Bob's question"].Issue.Key != bobKey {
		t.Fatalf("?waiting_on=Bob = %#v, want only bob's issue's ask", byLogin)
	}
	if nobody := readAsksV2(t, handler, "alice", "?waiting_on=none"); len(nobody.Items) != 0 {
		t.Fatalf("?waiting_on=none = %#v, want nothing: every question reaches a person", nobody.Items)
	}
	if everything := questions(readUnifiedInboxAs(t, handler, "alice", "?waiting_on=anyone")); len(everything) != 4 {
		t.Fatalf("the Inbox of anyone has %d rows, want 4: %#v", len(everything), everything)
	}
	if combined := readAsksV2(t, handler, "alice", "?waiting_on=me&project=OPS"); len(combined.Items) != 0 {
		t.Fatalf("?waiting_on=me&project=OPS = %#v, want nothing", combined.Items)
	}
	refused := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox?waiting_on=mallory", nil, "alice")
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"code":"ASSIGNEE_NOT_ALLOWED"`) {
		t.Fatalf("?waiting_on=mallory: status=%d body=%s", refused.Code, refused.Body.String())
	}
}

func TestAskThreadReadsTerminateOnACyclicReplyChain(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Cyclic ask thread", "A spec")
	askID := testserver.OpenAskAs(t, handler, issue.Key, "session-asker", "Which approach?")
	replyID := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "The second approach.", "ask_id": askID,
		"actor": map[string]any{"kind": "session", "id": "session-replier"},
	}, "").ID
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body, reply_to)
		values ($1, '{"kind":"user","id":"alice"}', 'And the deadline?', $2)
	`, issue.Key, replyID); err != nil {
		t.Fatalf("seed a legacy reply below the ask reply: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update comments set reply_to = $1 where id = $1`, replyID); err != nil {
		t.Fatalf("make the ask reply self-referential: %v", err)
	}

	for _, read := range []struct {
		name string
		path string
	}{
		{"ask card", "/api/v2/asks/" + askID + "?include=thread"},
		{"inbox", "/api/v2/me/inbox?waiting_on=anyone"},
	} {
		response := func() *httptest.ResponseRecorder {
			bounded, cancel := context.WithCancel(ctx)
			defer cancel()
			request := httptest.NewRequestWithContext(bounded, http.MethodGet, read.path, nil)
			request.Header.Set("X-Dispatch-User", "alice")
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				answered <- response
			}()
			return testwait.Receive(t, "the answer of the "+read.name+" read over a cyclic thread", answered)
		}()
		if response.Code != http.StatusOK {
			t.Fatalf("%s read over a cyclic thread: status=%d body=%s", read.name, response.Code, response.Body.String())
		}
		for _, body := range []string{"The second approach.", "And the deadline?"} {
			if !strings.Contains(response.Body.String(), body) {
				t.Fatalf("%s read over a cyclic thread lost %q: %s", read.name, body, response.Body.String())
			}
		}
	}
}

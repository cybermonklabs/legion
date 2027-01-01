//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

type askIdentity struct {
	ID            string `json:"id"`
	OpenedEventID int64  `json:"opened_event_id"`
}

func TestAskReadsAttachCanonicalOpenedEventID(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Ask read identity", "A spec")
	openResponse := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Keep open?",
		"options":  []map[string]string{{"label": "Yes"}},
		"actor":    apitest.SessionActor(),
	})
	if openResponse.Code != http.StatusCreated {
		t.Fatalf("create open ask: status=%d body=%s", openResponse.Code, openResponse.Body.String())
	}
	openAsk := apitest.DecodeBody[askIdentity](t, openResponse)
	legacyResponse := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Answer for fallback?",
		"options":  []map[string]string{{"label": "Yes"}},
		"actor":    apitest.SessionActor(),
	})
	if legacyResponse.Code != http.StatusCreated {
		t.Fatalf("create fallback ask: status=%d body=%s", legacyResponse.Code, legacyResponse.Body.String())
	}
	legacyAsk := apitest.DecodeBody[askIdentity](t, legacyResponse)
	answered := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+legacyAsk.ID+"/state", map[string]any{
		"state": "answered", "expected_edited_at": nil, "selected": []string{"Yes"},
	}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer fallback ask: status=%d body=%s", answered.Code, answered.Body.String())
	}

	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK {
		t.Fatalf("list events: status=%d body=%s", events.Code, events.Body.String())
	}
	rows := apitest.DecodeBody[[]struct {
		ID      int64 `json:"id"`
		Payload struct {
			ID string `json:"id"`
		} `json:"payload"`
		Type string `json:"type"`
	}](t, events)
	var opened, answeredEvent int64
	for _, row := range rows {
		if row.Payload.ID != legacyAsk.ID {
			continue
		}
		if row.Type == "ask.opened" {
			opened = row.ID
		}
		if row.Type == "ask.answered" {
			answeredEvent = row.ID
		}
	}
	if opened == 0 || answeredEvent == 0 {
		t.Fatalf("missing fallback events: opened=%d answered=%d", opened, answeredEvent)
	}
	if _, err := database.Pool.Exec(context.Background(), `delete from events where id = $1`, opened); err != nil {
		t.Fatalf("delete legacy opened event: %v", err)
	}

	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+legacyAsk.ID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("get ask: status=%d body=%s", read.Code, read.Body.String())
	}
	readAsk := apitest.DecodeBody[askIdentity](t, read)
	if readAsk.OpenedEventID != answeredEvent {
		t.Fatalf("get ask opened_event_id=%d, want legacy fallback %d", readAsk.OpenedEventID, answeredEvent)
	}

	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/asks?state=all&limit=200", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list asks: status=%d body=%s", listed.Code, listed.Body.String())
	}
	listedLegacy := false
	for _, ask := range apitest.DecodeBody[core.PageForTest[askIdentity]](t, listed).Items {
		if ask.ID == legacyAsk.ID {
			listedLegacy = true
			if ask.OpenedEventID != answeredEvent {
				t.Fatalf("listed ask opened_event_id=%d, want legacy fallback %d", ask.OpenedEventID, answeredEvent)
			}
		}
	}
	if !listedLegacy {
		t.Fatal("fallback ask missing from issue ask list")
	}

	detail := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice")
	if detail.Code != http.StatusOK {
		t.Fatalf("get issue: status=%d body=%s", detail.Code, detail.Body.String())
	}
	detailOpen := false
	for _, ask := range apitest.DecodeBody[struct {
		OpenAsks []askIdentity `json:"open_asks"`
	}](t, detail).OpenAsks {
		if ask.ID == openAsk.ID {
			detailOpen = true
			if ask.OpenedEventID != openAsk.OpenedEventID {
				t.Fatalf("issue open ask opened_event_id=%d, want %d", ask.OpenedEventID, openAsk.OpenedEventID)
			}
		}
	}
	if !detailOpen {
		t.Fatal("open ask missing from issue detail")
	}

	inboxOpen := false
	for _, ask := range inboxAsks[askIdentity](t, handler, "alice") {
		if ask.ID == openAsk.ID {
			inboxOpen = true
			if ask.OpenedEventID != openAsk.OpenedEventID {
				t.Fatalf("inbox ask opened_event_id=%d, want %d", ask.OpenedEventID, openAsk.OpenedEventID)
			}
		}
	}
	if !inboxOpen {
		t.Fatal("open ask missing from inbox")
	}
}

func listOpenAsks(t *testing.T, handler http.Handler, query string) askroutes.AskListV2 {
	t.Helper()
	response := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v2/asks?include=thread&"+query, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("list open asks %q: status=%d body=%s", query, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[askroutes.AskListV2](t, response)
}

func humanReplied(ask displaymodel.AskV2) bool {
	return slices.ContainsFunc(ask.Thread.Replies, func(reply displaymodel.ShapedComment) bool { return reply.Author.Kind == "user" })
}

func TestListOpenAsksForSession(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Open-ask owner", "A spec")
	document := testserver.CreateProjectDocument(t, handler, "TEST", "Runbook", "# Runbook\n")
	const ownerSession = "session-open-asks"
	baseline := time.Now()

	createAsk := func(target, question, sessionID string) model.Ask {
		t.Helper()
		response := apitest.SessionRequest(t, handler, http.MethodPost, target, map[string]any{
			"question": question,
			"actor":    map[string]any{"kind": "session", "id": sessionID},
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("create ask %q: status=%d body=%s", question, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Ask](t, response)
	}

	if empty := listOpenAsks(t, handler, "author_session=session-with-no-asks"); empty.Count != 0 || len(empty.Items) != 0 {
		t.Fatalf("empty open asks = %#v, want no asks", empty)
	}

	issueAsk := createAsk("/api/v2/issues/"+issue.Key+"/asks", "Issue question", ownerSession)
	priorityIssueResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "TEST", "title": "Priority owner", "priority": 0,
	}, "alice")
	if priorityIssueResponse.Code != http.StatusCreated {
		t.Fatalf("create priority issue: status=%d body=%s", priorityIssueResponse.Code, priorityIssueResponse.Body.String())
	}
	priorityIssue := apitest.DecodeBody[model.Issue](t, priorityIssueResponse)
	priorityAsk := createAsk("/api/v2/issues/"+priorityIssue.Key+"/asks", "Priority question", ownerSession)
	documentAsk := createAsk("/api/v2/artifacts/"+document.ID+"/asks", "Document question", ownerSession)
	otherSessionAsk := createAsk("/api/v2/issues/"+issue.Key+"/asks", "Other session", "session-other")
	answered := createAsk("/api/v2/issues/"+issue.Key+"/asks", "Answered question", ownerSession)
	if response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+answered.ID+"/state", map[string]any{
		"state": "answered", "expected_edited_at": nil, "text": "Done",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("answer ask: status=%d body=%s", response.Code, response.Body.String())
	}
	retracted := createAsk("/api/v2/issues/"+issue.Key+"/asks", "Retracted question", ownerSession)
	if response := apitest.SessionRequest(t, handler, http.MethodPut, "/api/v2/asks/"+retracted.ID+"/state", map[string]any{
		"state": "retracted", "reason": "No longer needed",
		"actor": map[string]any{"kind": "session", "id": ownerSession},
	}); response.Code != http.StatusOK {
		t.Fatalf("retract ask: status=%d body=%s", response.Code, response.Body.String())
	}

	humanReply := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Could you clarify?", "ask_id": issueAsk.ID,
	}, "alice")
	if humanReply.Code != http.StatusCreated {
		t.Fatalf("human reply: status=%d body=%s", humanReply.Code, humanReply.Body.String())
	}
	agentReply := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Here is the clarification.", "ask_id": issueAsk.ID,
		"actor": map[string]any{"kind": "session", "id": ownerSession},
	})
	if agentReply.Code != http.StatusCreated {
		t.Fatalf("agent reply: status=%d body=%s", agentReply.Code, agentReply.Body.String())
	}
	documentReply := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{
		"body": "What is the rollout?", "ask_id": documentAsk.ID,
	}, "alice")
	if documentReply.Code != http.StatusCreated {
		t.Fatalf("document human reply: status=%d body=%s", documentReply.Code, documentReply.Body.String())
	}

	first := listOpenAsks(t, handler, "author_session="+ownerSession)
	if first.AsOf == "" || slices.ContainsFunc(first.Items, func(ask displaymodel.AskV2) bool {
		return ask.Author.ID != ownerSession || ask.CreatedAt.Before(baseline)
	}) {
		t.Fatalf("open asks = %#v, want as_of and asks that %s opened since %s", first, ownerSession, baseline)
	}
	if first.Count != 3 || first.WaitingOnHuman != 2 || first.WaitingOnAgent != 1 || len(first.Items) != 3 {
		t.Fatalf("open ask counts = %#v, want three split between human and agent", first)
	}
	if first.Items[0].ID != priorityAsk.ID || first.Items[0].Priority == nil || *first.Items[0].Priority != 0 {
		t.Fatalf("open asks first row = %#v, want the later P0 ask", first.Items[0])
	}
	var gotIssue, gotDocument, gotPriority bool
	for _, ask := range first.Items {
		switch ask.ID {
		case issueAsk.ID:
			gotIssue = ask.Question == "Issue question" &&
				ask.Issue != nil && ask.Issue.Key == issue.Key && ask.Issue.Title == "Open-ask owner" &&
				ask.Document == nil && humanReplied(ask) && ask.WaitingOn == "human" &&
				ask.LastReply != nil && ask.LastReply.Author.Kind == "session" && ask.LastReply.Author.ID == ownerSession &&
				ask.Ref == "dispatch://"+issue.Key+"/ask/"+issueAsk.ID
		case documentAsk.ID:
			gotDocument = ask.Question == "Document question" && ask.Issue == nil &&
				ask.Document != nil && ask.Document.Project == "TEST" && ask.Document.Slug == "runbook" &&
				ask.Document.Name == "Runbook" && humanReplied(ask) && ask.WaitingOn == "agent" &&
				ask.LastReply != nil && ask.LastReply.Author.Kind == "user" && ask.LastReply.Author.ID == "alice" &&
				ask.Ref == "dispatch://TEST/artifact/runbook/ask/"+documentAsk.ID
		case priorityAsk.ID:
			gotPriority = ask.Question == "Priority question" && ask.Priority != nil && *ask.Priority == 0 &&
				ask.Issue != nil && ask.Issue.Key == priorityIssue.Key && ask.WaitingOn == "human"
		}
	}
	if !gotIssue || !gotDocument || !gotPriority {
		t.Fatalf("open ask ownership/replies = %#v", first.Items)
	}

	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{
		"status": "done",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close issue: status=%d body=%s", response.Code, response.Body.String())
	}
	closed := listOpenAsks(t, handler, "author_session="+ownerSession)
	if closed.Count != 2 || len(closed.Items) != 2 || closed.Items[0].ID != priorityAsk.ID || closed.Items[1].ID != documentAsk.ID {
		t.Fatalf("closed issue open asks = %#v, want priority and document asks", closed)
	}
	for _, id := range []string{issueAsk.ID, otherSessionAsk.ID} {
		testserver.RequireWithdrawn(t, handler, issue.Key, id, model.Actor{Kind: "user", ID: "alice", Proven: true})
	}
	if got := testserver.ReadBlockAsk(t, handler, answered.ID); got.State != "answered" {
		t.Fatalf("answered ask after the close = %s, want answered", got.State)
	}
	if got := testserver.ReadBlockAsk(t, handler, retracted.ID); got.State != "resolved" || got.Resolution == nil || got.Resolution.Kind != "retracted" {
		t.Fatalf("retracted ask after the close = %s %#v, want retracted", got.State, got.Resolution)
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{
		"status": "todo",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("reopen issue: status=%d body=%s", response.Code, response.Body.String())
	}
	reopened := listOpenAsks(t, handler, "author_session="+ownerSession)
	restored := false
	for _, ask := range reopened.Items {
		restored = restored || ask.ID == issueAsk.ID
	}
	if reopened.Count != 3 || !restored {
		t.Fatalf("reopened issue open asks = %#v, want all active asks", reopened)
	}
}

func TestListOpenAsksRejectsInvalidSelectors(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const target = "/api/v1/asks/open?author_session=session&since=not-a-timestamp"
	response := apitest.SessionRequest(t, handler, http.MethodGet, target, nil)
	if response.Code != http.StatusBadRequest {
		t.Errorf("%s: status=%d body=%s, want 400", target, response.Code, response.Body.String())
	}
}

// Project scope covers both ownership paths — an ask on an issue (issues.project_key) and an
// ask on an unlinked project document (artifacts.project_key) — for every author, and stops at
// the project boundary.
func TestListOpenAsksForProject(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Project-scope owner", "A spec")
	document := testserver.CreateProjectDocument(t, handler, "TEST", "Runbook", "# Runbook\n")
	otherIssue := apitest.CreateInteractionIssue(t, handler, "OTHER", "Other project", "A spec")

	createAsk := func(target, question, sessionID string) model.Ask {
		t.Helper()
		response := apitest.SessionRequest(t, handler, http.MethodPost, target, map[string]any{
			"question": question,
			"actor":    map[string]any{"kind": "session", "id": sessionID},
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("create ask %q: status=%d body=%s", question, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Ask](t, response)
	}

	issueAsk := createAsk("/api/v2/issues/"+issue.Key+"/asks", "Issue question", "session-a")
	documentAsk := createAsk("/api/v2/artifacts/"+document.ID+"/asks", "Document question", "session-b")
	createAsk("/api/v2/issues/"+otherIssue.Key+"/asks", "Other project question", "session-a")

	listed := listOpenAsks(t, handler, "project=TEST&sort=created_at")
	if listed.Count != 2 || len(listed.Items) != 2 {
		t.Fatalf("project open asks = %#v, want the issue ask and the document ask", listed)
	}
	if listed.Items[0].ID != issueAsk.ID || listed.Items[1].ID != documentAsk.ID {
		t.Fatalf("project open ask order = %#v, want the issue ask then the document ask", listed.Items)
	}
	if listed.Items[0].Issue == nil || listed.Items[0].Issue.Key != issue.Key {
		t.Fatalf("issue-owned row = %#v, want issue %s", listed.Items[0], issue.Key)
	}
	if listed.Items[0].WaitingOn != "human" || listed.Items[1].WaitingOn != "human" {
		t.Fatalf("project open asks waiting_on = %#v, want human on both", listed.Items)
	}
	document1 := listed.Items[1].Document
	if document1 == nil || document1.Project != "TEST" || document1.Slug != "runbook" {
		t.Fatalf("document-owned row = %#v, want the TEST runbook document", listed.Items[1])
	}

	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{
		"status": "done",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close issue: status=%d body=%s", response.Code, response.Body.String())
	}
	closed := listOpenAsks(t, handler, "project=TEST&sort=created_at")
	if closed.Count != 1 || len(closed.Items) != 1 || closed.Items[0].ID != documentAsk.ID {
		t.Fatalf("project open asks after close = %#v, want only the document ask", closed)
	}
	testserver.RequireWithdrawn(t, handler, issue.Key, issueAsk.ID, model.Actor{Kind: "user", ID: "alice", Proven: true})
}

func TestListOpenAsksRequiresExactlyOneScope(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for _, test := range []struct {
		target string
		code   string
	}{
		{"/api/v1/asks/open", "AUTHOR_SESSION_OR_PROJECT_REQUIRED"},
		{"/api/v1/asks/open?author_session=%20%20", "AUTHOR_SESSION_OR_PROJECT_REQUIRED"},
		{"/api/v1/asks/open?author_session=session&project=TEST", "AUTHOR_SESSION_OR_PROJECT_CONFLICT"},
	} {
		response := apitest.SessionRequest(t, handler, http.MethodGet, test.target, nil)
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s: status=%d body=%s, want 400", test.target, response.Code, response.Body.String())
			continue
		}
		body := apitest.DecodeBody[struct {
			Code string `json:"code"`
		}](t, response)
		if body.Code != test.code {
			t.Errorf("%s: code=%q, want %q", test.target, body.Code, test.code)
		}
	}
}

func TestTargetedReadsRejectNonUUIDIDsWithA400(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Short ids", "A spec")
	for _, test := range []struct {
		target string
		code   string
		text   string
	}{
		{target: "/api/v1/asks/7430fab", code: "ASK_ID_INPUT", text: "ask id must be a whole uuid or a unique prefix of 8 characters or more"},
		{target: "/api/v1/comments/7430fab", code: "COMMENT_ID_INPUT", text: "comment id must be a whole uuid or a unique prefix of 8 characters or more"},
		{target: "/api/v1/issues/" + issue.Key + "/messages/7430fab", code: "MESSAGE_ID_INPUT", text: "message id must be a whole uuid or a unique prefix of 8 characters or more"},
	} {
		response := apitest.SessionRequest(t, handler, http.MethodGet, test.target, nil)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+test.code+`"`) || !strings.Contains(response.Body.String(), test.text) {
			t.Errorf("%s: status=%d body=%s, want 400 %s", test.target, response.Code, response.Body.String(), test.code)
		}
	}
}

// An id written in RFC 4122's URN form is a whole uuid to Go's uuid.Parse, so requireUUIDPath
// lets it through and the prefix layer leaves it as written (mentions.IsIDPrefix refuses the colons).
// What the route must not do is send those characters to Postgres, which refuses them
// ("invalid input syntax for type uuid", SQLSTATE 22P02) and makes the read answer 500. The same
// defect was fixed for a document's reference key in this change by sending the canonical uuid;
// an ask's, a comment's and a message's own routes must answer as the canonical id answers — the
// item when it exists, and that route's own 404 when nothing carries it.
func TestTargetedReadsReadAUrnUuidIDAsTheCanonicalID(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "URN ids", "A spec")
	askID := apitest.CreateIssueAsk(t, handler, issue.Key, "Which store do we use?")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "A message to read by its id.", "actor": apitest.SessionActor(),
	}, "alice")
	const unknown = "00000000-0000-4000-8000-000000000000"
	for _, test := range []struct {
		target string
		want   int
	}{
		{target: "/api/v2/asks/urn:uuid:" + askID, want: http.StatusOK},
		{target: "/api/v1/messages/urn:uuid:" + message.ID, want: http.StatusOK},
		{target: "/api/v2/asks/urn:uuid:" + unknown, want: http.StatusNotFound},
		{target: "/api/v1/comments/urn:uuid:" + unknown, want: http.StatusNotFound},
	} {
		response := apitest.SessionRequest(t, handler, http.MethodGet, test.target, nil)
		if response.Code != test.want {
			t.Errorf("%s: status=%d body=%s, want %d", test.target, response.Code, response.Body.String(), test.want)
		}
	}
}

// The same spelling on a route the prefix layer does not wrap. canonicalizeUUIDPath runs only
// for the 48 routes whose ID names a kind to resolve, so a handoff's, a broadcast's and a Delivery
// session group's id still reaches Postgres as written and answers 500 where the canonical
// spelling answers that route's own refusal. Each pair below is measured over live HTTP: the
// canonical id's answer first, which is what the URN spelling must give too.
func TestRoutesThatResolveNoPrefixReadAUrnUuidIDAsTheCanonicalID(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const unknown = "00000000-0000-4000-8000-000000000000"
	if response := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v2/handoffs/urn:uuid:"+unknown, nil); response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "handoff "+unknown+" not found") {
		t.Errorf("handoff by urn:uuid: status=%d body=%s, want 404 naming handoff %s, as the canonical id answers", response.Code, response.Body.String(), unknown)
	}
	for _, test := range []struct {
		method string
		target string
		body   any
	}{
		{method: http.MethodGet, target: "/api/v1/broadcasts/urn:uuid:" + unknown},
	} {
		response := apitest.DispatchRequest(t, handler, test.method, test.target, test.body, "alice")
		if response.Code != http.StatusNotFound {
			t.Errorf("%s %s: status=%d body=%s, want 404 as the canonical id answers", test.method, test.target, response.Code, response.Body.String())
		}
	}
}

func TestResolveAskRejectsNumberedIDWithClientGuidance(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/asks/3/resolve", map[string]any{
		"kind": "resolved", "reason": "Resolved elsewhere", "actor": apitest.SessionActor(),
	})
	const want = "ask id must be a whole uuid or a unique prefix of 8 characters or more"
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"ASK_ID_INPUT"`) || !strings.Contains(response.Body.String(), want) {
		t.Fatalf("resolve numbered ask: status=%d body=%s, want 400 ASK_ID_INPUT %q", response.Code, response.Body.String(), want)
	}
}

// Every ask indexed from a document block names that document on the wire, however many
// asks the issue detail lists at once.
func TestIssueDetailAttachesTheBlockArtifactToEveryBlockAsk(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: 20 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Three decisions", strings.Join([]string{
		"Context\n",
		":::ask{#ask-one urgency=\"med\" multiple=\"false\"}\nShip one?\n:::\n",
		":::ask{#ask-two urgency=\"med\" multiple=\"false\"}\nShip two?\n:::\n",
		":::ask{#ask-three urgency=\"med\" multiple=\"false\"}\nShip three?\n:::\n",
	}, "\n"))
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "ask-one", "Ship one?")
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "ask-two", "Ship two?")
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "ask-three", "Ship three?")

	detail := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice")
	if detail.Code != http.StatusOK {
		t.Fatalf("get issue: status=%d body=%s", detail.Code, detail.Body.String())
	}
	openAsks := apitest.DecodeBody[struct {
		OpenAsks []model.Ask `json:"open_asks"`
	}](t, detail).OpenAsks
	if len(openAsks) != 3 {
		t.Fatalf("issue detail lists %d open asks, want 3: %s", len(openAsks), detail.Body.String())
	}
	for _, ask := range openAsks {
		if ask.BlockID == nil || ask.BlockArtifact == nil {
			t.Fatalf("open ask %s: block_id=%v block_artifact=%v, want both", ask.ID, ask.BlockID, ask.BlockArtifact)
		}
		want := model.AskBlockArtifact{ID: issue.PrimaryArtifactID, Slug: "spec", Primary: true}
		if *ask.BlockArtifact != want {
			t.Fatalf("open ask %s block_artifact = %#v, want %#v", *ask.BlockID, *ask.BlockArtifact, want)
		}
	}
}

//go:build testhooks

package asks_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

func TestEveryReadOfAnAnswerReadsTheAsksNodeNotItsRow(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.BlockAskHandlerWithDocuments(t)
	issue, askID := apitest.SeedBlockAsk(t, handler, "Readers of the ask node", "decision", apitest.TransportAsk, "Which transport?")
	ctx := context.Background()
	words := "REST, as the platform speaks."
	answer := model.AskAnswer{User: "alice", Selected: []string{"REST"}, Text: &words, At: time.Date(2026, 11, 21, 9, 30, 0, 0, time.UTC)}
	change := asks.Recorded(asks.StateAnswered, &answer, nil)
	change.Who, change.At, change.Event = model.Actor{Kind: "user", ID: "alice"}, answer.At, graphstore.NoEvent
	apitest.SettleAskAsTheCatchUp(t, database, askID, change)
	facts.LetRowsDiffer(t, database.Pool)
	if tag, err := database.Pool.Exec(ctx, `update asks set state = 'open', answer = null where id = $1`, askID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("reopen the row of ask %s alone, as the release before writes it: %v", askID, err)
	}
	if state, held, err := graphstoretest.CurrentValue(ctx, database.Pool, graphstore.KindAsk, askID, graphstore.TupleAnswerState); err != nil || !held || state != asks.StateAnswered {
		t.Fatalf("the node of ask %s holds answer_state %q (held %t, %v), want answered: the readers below would prove nothing", askID, state, held, err)
	}

	nodes := func(reader string, state string, read *model.AskAnswer) {
		t.Helper()
		if state != asks.StateAnswered || read == nil || read.User != answer.User || !slices.Equal(read.Selected, answer.Selected) ||
			read.Text == nil || *read.Text != words || !read.At.Equal(answer.At) {
			t.Errorf("%s reads ask %s %s with answer %s, want answered with alice's answer as its node holds it, %s",
				reader, askID, state, apitest.DescribedAnswer(read), apitest.DescribedAnswer(&answer))
		}
	}

	const rows = "the document page's ask rows (GET /api/v2/issues/{key}/asks, askReadColumns)"
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/asks?state=all&limit=200", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", rows, listed.Code, listed.Body.String())
	}
	found := false
	for _, ask := range apitest.DecodeBody[core.PageForTest[model.Ask]](t, listed).Items {
		if ask.ID == askID {
			found = true
			nodes(rows, ask.State, ask.Answer)
		}
	}
	if !found {
		t.Errorf("%s list no ask %s", rows, askID)
	}

	one := singleAsk(t, handler, askID)
	nodes("one ask (GET /api/v2/asks/{id}, askReadColumns)", one.State, one.Answer)

	const workflow = "the asks of the issue's workflow (GET /api/v2/issues/{key}/workflow, workflowAsksOf)"
	snapshot := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, "alice")
	if snapshot.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", workflow, snapshot.Code, snapshot.Body.String())
	}
	shown := false
	for _, ask := range apitest.DecodeBody[apitest.PeopleSnapshotRead](t, snapshot).Asks {
		if ask.ID == askID {
			shown = true
			nodes(workflow, ask.State, ask.Answer)
		}
	}
	if !shown {
		t.Errorf("%s hold no ask %s", workflow, askID)
	}

	const questions = "the spec's open questions (GET /api/v2/issues/{key}/decisions?include=open_questions, openIssueAsksV2)"
	decided := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/decisions?include=open_questions", nil, "alice")
	if decided.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", questions, decided.Code, decided.Body.String())
	}
	open := apitest.DecodeBody[struct {
		OpenQuestions *[]model.Ask `json:"open_questions"`
	}](t, decided).OpenQuestions
	if open == nil {
		t.Fatalf("%s: body=%s, want the open_questions that include names", questions, decided.Body.String())
	}
	for _, question := range *open {
		if question.ID == askID {
			t.Errorf("%s hold ask %s, %s, which its node holds answered by alice", questions, askID, question.State)
		}
	}

	const hit = "a search hit's ask (GET /api/v1/search, asks.QueueEndings)"
	searched := apitest.RawHitAsk(t, apitest.RawSearchHit(t, apitest.RawSearchResults(t, apitest.SearchRequest(t, handler, "q=transport&limit=50")), "ask", askID))
	var state string
	var read *model.AskAnswer
	if err := json.Unmarshal(searched["state"], &state); err != nil {
		t.Fatalf("%s: decode the state %s: %v", hit, searched["state"], err)
	}
	if raw, held := searched["answer"]; held {
		read = new(model.AskAnswer)
		if err := json.Unmarshal(raw, read); err != nil {
			t.Fatalf("%s: decode the answer %s: %v", hit, raw, err)
		}
	}
	nodes(hit, state, read)

	for _, list := range []struct {
		reader, state string
		holds         bool
	}{
		{"the issue's open asks (GET /api/v2/issues/{key}/asks?state=open)", "open", false},
		{"the issue's answered asks (GET /api/v2/issues/{key}/asks?state=answered)", "answered", true},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/asks?limit=200&state="+list.state, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", list.reader, response.Code, response.Body.String())
		}
		held := false
		for _, ask := range apitest.DecodeBody[core.PageForTest[model.Ask]](t, response).Items {
			if ask.ID == askID {
				held = true
				nodes(list.reader, ask.State, ask.Answer)
			}
		}
		if held != list.holds {
			t.Errorf("%s hold ask %s: %t, want %t: its node holds it answered, though its row reads open", list.reader, askID, held, list.holds)
		}
	}
	for _, page := range []struct {
		reader, state string
		holds         bool
	}{
		{"the issue's open ask page (GET /api/v1/issues/{key}/asks?order=activity&state=open)", "open", false},
		{"the issue's answered ask page (GET /api/v1/issues/{key}/asks?order=activity&state=answered)", "answered", true},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks?order=activity&state="+page.state, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", page.reader, response.Code, response.Body.String())
		}
		held := false
		for _, ask := range apitest.DecodeBody[struct {
			Threads []model.Ask `json:"threads"`
		}](t, response).Threads {
			if ask.ID == askID {
				held = true
				nodes(page.reader, ask.State, ask.Answer)
			}
		}
		if held != page.holds {
			t.Errorf("%s hold ask %s: %t, want %t: its node holds it answered, though its row reads open", page.reader, askID, held, page.holds)
		}
	}

	const detail = "the issue detail's open asks (GET /api/v1/issues/{key} open_asks)"
	detailed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice")
	if detailed.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", detail, detailed.Code, detailed.Body.String())
	}
	for _, ask := range apitest.DecodeBody[struct {
		OpenAsks []model.Ask `json:"open_asks"`
	}](t, detailed).OpenAsks {
		if ask.ID == askID {
			t.Errorf("%s hold ask %s, %s, which its node holds answered by alice", detail, askID, ask.State)
		}
	}

	const inbox = "the Inbox's open asks (GET /api/v2/me/inbox)"
	for _, ask := range inboxAsks[model.Ask](t, handler, "alice") {
		if ask.ID == askID {
			t.Errorf("%s hold ask %s, %s, which its node holds answered by alice", inbox, askID, ask.State)
		}
	}
}

func TestEveryAnswerAPersonsPagesShowReadsTheAsksNode(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "NODES", "Answers on their nodes", "A spec")
	created := func(what string, response *httptest.ResponseRecorder) string {
		t.Helper()
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Ask](t, response).ID
	}
	regions := []map[string]string{{"label": "eu-west-1"}, {"label": "us-east-1"}}
	issueAsk := created("bob's ask", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which region?", "options": regions,
	}, "bob"))
	aliceAsk := created("alice's ask", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which zone?", "options": regions,
	}, "alice"))
	sessionAsk := created("the session's ask", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which cache?", "actor": apitest.SessionActor(),
	}))
	document := testserver.CreateProjectDocument(t, handler, "NODES", "Runbook", "# Runbook\n")
	documentAsk := created("alice's ask on the document", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Which shelf?", "options": []map[string]string{{"label": "Top"}, {"label": "Bottom"}},
	}, "alice"))
	requested := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("the session's approval request: status=%d body=%s", requested.Code, requested.Body.String())
	}
	approvalAsk := apitest.DecodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, requested).Ask.ID
	facts.LetRowsDiffer(t, database.Pool)
	for _, answer := range []struct {
		id, by string
		body   map[string]any
	}{
		{issueAsk, "alice", map[string]any{"state": "answered", "expected_edited_at": nil, "selected": []string{"eu-west-1"}, "text": "Closest to the users."}},
		{aliceAsk, "bob", map[string]any{"state": "answered", "expected_edited_at": nil, "selected": []string{"us-east-1"}}},
		{sessionAsk, "alice", map[string]any{"state": "answered", "expected_edited_at": nil, "text": "The page cache."}},
		{documentAsk, "alice", map[string]any{"state": "answered", "expected_edited_at": nil, "selected": []string{"Top"}, "text": "Within reach."}},
		{approvalAsk, "alice", map[string]any{"state": "answered", "expected_edited_at": nil, "selected": []string{"Request changes"}, "text": "Say which shelf."}},
	} {
		if answered := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+answer.id+"/state", answer.body, answer.by); answered.Code != http.StatusOK {
			t.Fatalf("%s's answer to ask %s: status=%d body=%s", answer.by, answer.id, answered.Code, answered.Body.String())
		}
		if tag, err := database.Pool.Exec(ctx, `update asks set state = 'open', answer = null where id = $1`, answer.id); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("reopen the row of ask %s alone, as the release before writes it: %v", answer.id, err)
		}
	}

	const mine = "a person's answers (GET /api/v1/me/answers)"
	page := testserver.GetMyAnswers(t, handler, "alice", "")
	for _, id := range []string{issueAsk, documentAsk} {
		found := false
		for _, row := range page.Rows {
			if row.Kind == "answer" && row.AskID == id {
				found = true
				if row.AskState != asks.StateAnswered || !row.Current {
					t.Errorf("%s show ask %s %s with alice's answer current %t, want answered with her answer current, as its node holds it",
						mine, id, row.AskState, row.Current)
				}
			}
		}
		if !found {
			t.Errorf("%s hold no answer of alice's to ask %s", mine, id)
		}
	}

	const reply = "the Reply row whose newest write is the ask's answer (GET /api/v1/me/replies, answerReply)"
	row := apitest.ReplyRow(t, apitest.GetMyReplies(t, handler, "bob", ""), issueAsk)
	if row.Reply.Kind != "answer" || row.Reply.Author != (model.Actor{Kind: "user", ID: "alice"}) || row.Reply.FirstLine != "eu-west-1 - Closest to the users." {
		t.Errorf("%s shows %#v on ask %s, want alice's answer as its node holds it, %q", reply, row.Reply, issueAsk, "eu-west-1 - Closest to the users.")
	}
	const unread = "the Reply row's unread count (GET /api/v1/me/replies unread_count, inboxsql.MyRepliesPageRestFor)"
	if row.UnreadCount != 1 {
		t.Errorf("%s reads %d on ask %s, want 1: alice's answer, as its node holds it", unread, row.UnreadCount, issueAsk)
	}
	const leftOut = "the open asks the Replies list leaves out for the Inbox (GET /api/v1/me/replies, inboxsql.MyRepliesOwner)"
	if !apitest.ListsThread(apitest.GetMyReplies(t, handler, "alice", ""), aliceAsk) {
		t.Errorf("%s leave out alice's ask %s, which its node holds answered by bob, though its row reads open", leftOut, aliceAsk)
	}

	const project = "a project's open asks (GET /api/v2/asks?project=)"
	opened := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks?project=NODES&limit=200", nil, "alice")
	if opened.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", project, opened.Code, opened.Body.String())
	}
	for _, ask := range apitest.DecodeBody[askroutes.AskListV2](t, opened).Items {
		if slices.Contains([]string{issueAsk, aliceAsk, sessionAsk, documentAsk, approvalAsk}, ask.ID) {
			t.Errorf("%s hold ask %s, which its node holds answered, though its row reads open", project, ask.ID)
		}
	}

	const approval = "a document's open approval request (GET /api/v1/artifacts/{id} approval, openApprovalAsksStatement)"
	if state := apitest.ApprovalStateOf(t, handler, document.ID); state != "changes_requested" {
		t.Errorf("%s reads document %s %s, want changes_requested: alice answered request %s, as its node holds it, though its row reads open",
			approval, document.ID, state, approvalAsk)
	}

	const advised = "a session's open asks a write advises it of (advice your_open_asks)"
	message := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{"body": "Noted.", "actor": apitest.SessionActor()})
	for _, ask := range testserver.AdviceFromResponse(t, message.Code, message.Body.String()).YourOpenAsks {
		if ask.ID == sessionAsk {
			t.Errorf("%s hold ask %s, which its node holds answered by alice, though its row reads open", advised, sessionAsk)
		}
	}

	for _, list := range []struct {
		reader, state string
		holds         bool
	}{
		{"a document's open asks (GET /api/v2/artifacts/{id}/asks?state=open)", "open", false},
		{"a document's answered asks (GET /api/v2/artifacts/{id}/asks?state=answered)", "answered", true},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+document.ID+"/asks?limit=200&state="+list.state, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", list.reader, response.Code, response.Body.String())
		}
		held := false
		for _, ask := range apitest.DecodeBody[core.PageForTest[model.Ask]](t, response).Items {
			if ask.ID == documentAsk {
				held = true
				if ask.State != asks.StateAnswered || ask.Answer == nil || ask.Answer.User != "alice" {
					t.Errorf("%s read ask %s %s with answer %s, want answered by alice as its node holds it", list.reader, documentAsk, ask.State, apitest.DescribedAnswer(ask.Answer))
				}
			}
		}
		if held != list.holds {
			t.Errorf("%s hold ask %s: %t, want %t: its node holds it answered, though its row reads open", list.reader, documentAsk, held, list.holds)
		}
	}
}

func TestTheAnsweredQuestionsOfOtherProjectsAreReadOffTheirNodes(t *testing.T) {
	t.Parallel()
	embedder := apitest.NewCrossProjectEmbedder()
	for _, text := range apitest.CrossProjectQueryTexts() {
		embedder.Vectors[text] = apitest.QueryVector()
	}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}, Clock: clocktest.Held()})
	testserver.CrossProjectAsker(t, handler, database, embedder, "XASKN")
	apitest.CreateSuggestionProject(t, handler, "XNODE")
	owner := apitest.CreateSearchIssue(t, handler, "XNODE", "Backlog runbook", "What to do when the backlog grows.")
	const words = "Empty the page store first; the index store costs more to rebuild."
	offered := testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?", words, 0.9, 2)
	apitest.ProcessAllPending(t, database, embedder)
	facts.LetRowsDiffer(t, database.Pool)
	if tag, err := database.Pool.Exec(context.Background(), `update asks set state = 'open', answer = null where id = $1`, offered); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("reopen the row of ask %s alone, as the release before writes it: %v", offered, err)
	}

	const leg = "the answered questions of other projects (relatedOtherProjects)"
	suggestions := testserver.CrossProjectCheckHeld(t, deps, "XASKN")
	if !slices.Contains(apitest.CrossProjectItemIDs(suggestions.OtherProjects), offered) {
		t.Fatalf("%s offered %v, want ask %s, which its node holds answered though its row reads open",
			leg, apitest.CrossProjectItemIDs(suggestions.OtherProjects), offered)
	}
}

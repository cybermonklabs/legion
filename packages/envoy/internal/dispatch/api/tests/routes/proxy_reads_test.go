//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestInboxFiltersWaitingItems(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Clock: clock.Real(), EnvoyURL: apitest.NewAsOfListener(t), Relay: true,
	})
	live := apitest.CreateInteractionIssue(t, handler, "LIVE", "Ready for release", "A release spec")
	off := apitest.CreateInteractionIssue(t, handler, "OFF", "Outside scope", "Another spec")
	const asker = "session-0123456789abcdef"
	request := apitest.RequestApproval(t, handler, live.PrimaryArtifactID)
	question := testserver.OpenAskAs(t, handler, live.Key, asker, "Should the export ship?")
	graph := testserver.OpenAskAs(t, handler, live.Key, asker, "Owner proxy graph item: controller change")
	agentTurn := testserver.OpenAskAs(t, handler, live.Key, asker, "Still preparing")
	otherPerson := testserver.OpenAskAs(t, handler, live.Key, asker, "A question for Bob")
	otherProject := testserver.OpenAskAs(t, handler, off.Key, asker, "An off-project question")
	apitest.HandAskOn(t, handler, otherPerson, "bob", "alice")
	handedOnCut := apitest.DatabaseCut(t, database)
	apitest.RequireTaken(t, "hand the turn to the agent", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+live.Key+"/comments", map[string]any{
		"body": "I am still investigating.", "ask_id": agentTurn, "turn": "agent", "actor": apitest.SessionActor(),
	}), http.StatusCreated)
	closed := testserver.OpenAskAs(t, handler, live.Key, asker, "Already answered")
	apitest.RequireTaken(t, "answer the closed question", apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+closed+"/state",
		map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}, "alice"), http.StatusOK)

	read := func(login, query string, wantIDs ...string) []map[string]json.RawMessage {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox"+query, nil, login)
		apitest.RequireTaken(t, "read Inbox "+query+" as "+login, response, http.StatusOK)
		rows := apitest.DecodeBody[[]map[string]json.RawMessage](t, response)
		got := make([]string, len(rows))
		for i, row := range rows {
			if err := json.Unmarshal(row["id"], &got[i]); err != nil {
				t.Fatalf("read Inbox id: %v", err)
			}
		}
		slices.Sort(got)
		slices.Sort(wantIDs)
		if !slices.Equal(got, wantIDs) {
			t.Errorf("%s as %s listed %v, want %v", query, login, got, wantIDs)
		}
		return rows
	}

	const filter = "?assignee=me&kind=ask&waiting_on=human&exclude_question_prefix=Owner+proxy+graph+item%3A+"
	read("alice", filter+"&exclude_project=OTHER&exclude_project=OFF", question)
	read("alice", filter+"&project=LIVE&project=OFF", question, otherProject)
	read("alice", "?assignee=me&kind=ask&waiting_on=agent&project=LIVE", agentTurn)
	read("alice", "?assignee=me&kind=approval&waiting_on=human&project=OFF&project=LIVE", request.ID)
	for _, row := range read("alice", filter+"&project=LIVE", question) {
		if string(row["question"]) != `"Should the export ship?"` || len(row["thread"]) == 0 {
			t.Errorf("a filtered full read lost the question or thread: %v", row)
		}
		if len(row["approval_gate"]) != 0 {
			t.Errorf("a question-only read exposed an approval gate: %s", row["approval_gate"])
		}
	}
	for _, row := range read("alice", "?project=LIVE", request.ID, question, graph, agentTurn, otherPerson) {
		if string(row["id"]) == strconv.Quote(question) && len(row["approval_gate"]) == 0 {
			t.Errorf("the default read lost the question's approval gate: %v", row)
		}
	}
	bobQuery := filter + "&project=LIVE"
	bobInbox := "/api/v1/inbox" + bobQuery
	bobDetail := "/api/v2/asks/" + otherPerson
	detail := apitest.DispatchRequest(t, handler, http.MethodGet, bobDetail, nil, "bob")
	apitest.RequireTaken(t, "read the question handed to Bob", detail, http.StatusOK)
	bobAsk := apitest.DecodeBody[map[string]json.RawMessage](t, detail)
	var handedOn, created time.Time
	if err := json.Unmarshal(bobAsk["asked_of_at"], &handedOn); err != nil {
		t.Fatalf("read Bob's hand-on timestamp: %v", err)
	}
	if err := json.Unmarshal(bobAsk["created_at"], &created); err != nil || !created.Before(handedOn) {
		t.Fatalf("Bob's question needs a hand-on after creation: %s", detail.Body)
	}
	testserver.AwaitBackgroundWrites(t, served)
	testserver.SafeHorizon(t, served)
	for _, cut := range []string{"", handedOnCut.String()} {
		query := bobQuery
		if cut != "" {
			query = strings.TrimPrefix(testserver.WithAsOf(t, bobInbox, handedOnCut), "/api/v1/inbox")
		}
		for _, row := range read("bob", query, otherPerson) {
			var inboxCreated, inboxHandedOn time.Time
			if err := json.Unmarshal(row["created_at"], &inboxCreated); err != nil || !inboxCreated.Equal(created) {
				t.Errorf("Bob's Inbox at %q changed creation time: %s", cut, row["created_at"])
			}
			if err := json.Unmarshal(row["asked_of_at"], &inboxHandedOn); err != nil || !inboxHandedOn.Equal(handedOn) {
				t.Errorf("Bob's Inbox at %q has hand-on %s, want %s", cut, row["asked_of_at"], handedOn)
			}
		}
	}
	read("alice", filter+"&project=OFF", otherProject)

	apitest.RequireTaken(t, "answer the last scoped question", apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+question+"/state",
		map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}, "alice"), http.StatusOK)
	read("alice", filter+"&project=LIVE")
	for _, query := range []string{"kind=thread", "waiting_on=unknown"} {
		apitest.RequireTaken(t, "reject "+query, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox?"+query, nil, "alice"), http.StatusBadRequest)
	}
}

func TestProjectDocumentAskEventKeepsOriginalAssigneeAndSlug(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateInteractionIssue(t, handler, "LIVE", "Set up the project", "Issue content")
	document := testserver.CreateProjectDocument(t, handler, "LIVE", "Release notes", "Unpublished notes")
	question, err := askroutes.NewAskOf(askroutes.CreateAskInput{
		Kind: "question", Question: "Can we publish these notes?",
	}, true)
	if err != nil {
		t.Fatalf("build the project document question: %v", err)
	}
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v2/asks", nil)
	request.Header.Set("Authorization", "Bearer agent-token")
	request = testserver.WithAdmittedCaller(t, served, request)
	caller, human, admitted := core.AdmittedCallerOf(request)
	if !admitted {
		t.Fatal("the session caller was not admitted")
	}
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	writer, _, err := served.ResolveRecordedActor(request, caller, human, &actor)
	if err != nil {
		t.Fatalf("resolve the question's session writer: %v", err)
	}
	conversations := conversationkit.Of(served.Server)
	question.Owner = conversations.AskOwner(core.DocumentOwner(document.ID)).Owner
	question.Sent = &actor
	opened, err := conversations.AskUses().Open(request.Context(), question, writer, nil,
		conversationkit.KeepOpenedAsk(core.RecoveryHandle[core.AskRecovery]{}))
	if err != nil {
		t.Fatalf("open the project document question: %v", err)
	}
	served.PublishAt(request.Context(), opened.CommittedAt, opened.Events...)
	apitest.RequireTaken(t, "change the project default after opening the document question",
		apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/LIVE/default-assignee",
			map[string]string{"assignee": "bob"}, "alice"), http.StatusOK)
	testserver.SettleServed(t, served)
	if opened.Ask.OpenedEventID == nil || *opened.Ask.OpenedEventID <= 0 {
		t.Fatalf("created document question %s has no event id", opened.Ask.ID)
	}
	path := "/api/v2/events/" + strconv.FormatInt(*opened.Ask.OpenedEventID, 10) + "?assignee=me&kind=ask&project=LIVE"
	detail := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	apitest.RequireTaken(t, "read the document question event as the original project default", detail, http.StatusOK)
	got := apitest.DecodeBody[struct {
		Payload struct {
			ArtifactSlug string `json:"artifact_slug"`
		} `json:"payload"`
	}](t, detail)
	if got.Payload.ArtifactSlug != "release-notes" {
		t.Errorf("document question event has no document slug for the first wake: %s", detail.Body)
	}
	apitest.RequireTaken(t, "exclude the new project default from the earlier turn",
		apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "bob"), http.StatusNotFound)
}

func TestScopedEventDetailPreservesAskRouting(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	live := apitest.CreateInteractionIssue(t, handler, "LIVE", "Ready for release", "A release spec")
	request := apitest.RequestApproval(t, handler, live.PrimaryArtifactID)
	tree := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+live.Key+"/asks",
		map[string]any{"question": "Can the agent explain the release?", "under": "dispatch://" + live.Key}, "alice")
	apitest.RequireTaken(t, "open a question for the agent", tree, http.StatusCreated)
	treeAsk := apitest.DecodeBody[model.Ask](t, tree)
	apitest.RequireTaken(t, "hand that question to the issue's assignee", apitest.HandAskTo(t, handler, treeAsk.ID, "alice", "alice"), http.StatusOK)
	const asker = "session-0123456789abcdef"
	question := testserver.OpenAskAs(t, handler, live.Key, asker, "The question with an answer")
	graph := testserver.OpenAskAs(t, handler, live.Key, asker, "Owner proxy graph item: controller change")
	agentTurn := testserver.OpenAskAs(t, handler, live.Key, asker, "First wait for Alice")
	apitest.RequireTaken(t, "hand the question to the agent", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+live.Key+"/comments", map[string]any{
		"body": "I am still investigating.", "ask_id": agentTurn, "turn": "agent", "actor": apitest.SessionActor(),
	}), http.StatusCreated)
	apitest.RequireTaken(t, "edit the question while it waits on the agent", apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+agentTurn,
		map[string]any{"question": "Still waiting on the agent", "actor": apitest.SessionActor()}), http.StatusOK)
	apitest.RequireTaken(t, "answer approval", apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+request.ID+"/state",
		map[string]any{"state": "answered", "selected": []string{"Approve"}, "expected_edited_at": nil}, "alice"), http.StatusOK)
	apitest.RequireTaken(t, "answer question", apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+question+"/state",
		map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}, "alice"), http.StatusOK)
	closed := testserver.OpenAskAs(t, handler, live.Key, asker, "Closed by the asker")
	apitest.RequireTaken(t, "retract open question", apitest.SessionRequest(t, handler, http.MethodPut, "/api/v2/asks/"+closed+"/state",
		map[string]any{"state": "retracted", "reason": "No longer needed", "actor": apitest.SessionActor()}), http.StatusOK)
	apitest.RequireTaken(t, "reassign the issue after all turns", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+live.Key,
		map[string]any{"assignee": "bob"}, "alice"), http.StatusOK)
	testserver.SettleServed(t, served)

	full := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log", nil, "alice")
	apitest.RequireTaken(t, "read the default event log", full, http.StatusOK)
	events := apitest.DecodeBody[[]model.Event](t, full)
	for _, event := range events {
		if event.Type == "issue.created" {
			path := "/api/v2/events/" + strconv.FormatInt(event.ID, 10) + "?assignee=me&kind=ask"
			apitest.RequireTaken(t, "exclude non-ask event detail", apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusNotFound)
		}
	}
	for _, item := range []struct {
		ask, event, queryKind, question string
	}{
		{question, "ask.opened", "ask", "The question with an answer"},
		{question, "ask.answered", "ask", "The question with an answer"},
		{request.ID, "ask.answered", "approval", "Approve spec.md (version 1)?"},
		{closed, "ask.resolved", "ask", "Closed by the asker"},
		{graph, "ask.opened", "ask", "Owner proxy graph item: controller change"},
		{treeAsk.ID, "ask.asked_of", "ask", "Can the agent explain the release?"},
	} {
		position := slices.IndexFunc(events, func(event model.Event) bool {
			payload, _ := event.Payload.(map[string]any)
			return event.Type == item.event && payload["id"] == item.ask
		})
		if position < 0 {
			t.Fatalf("the default log is missing %s for %s", item.event, item.ask)
		}
		event := events[position]
		path := "/api/v2/events/" + strconv.FormatInt(event.ID, 10)
		filter := "?assignee=me&kind=" + item.queryKind
		accepted := apitest.DispatchRequest(t, handler, http.MethodGet, path+filter+"&project=OFF&project=LIVE", nil, "alice")
		apitest.RequireTaken(t, "read the event routed to Alice before the issue was reassigned", accepted, http.StatusOK)
		if got := apitest.DecodeBody[model.Event](t, accepted); got.ID != event.ID ||
			!strings.Contains(accepted.Body.String(), strconv.Quote(item.question)) {
			t.Errorf("event detail does not match the requested id and body: %s", accepted.Body)
		}
		if item.queryKind == "approval" {
			detail := apitest.DecodeBody[struct {
				Payload struct {
					Approval struct {
						Documents []struct {
							ID   string `json:"artifact_id"`
							Slug string `json:"slug"`
						} `json:"documents"`
					} `json:"approval"`
				} `json:"payload"`
			}](t, accepted)
			docs := detail.Payload.Approval.Documents
			if len(docs) != 1 || docs[0].ID != live.PrimaryArtifactID || docs[0].Slug != "spec" {
				t.Errorf("approval event does not identify its document by slug: %s", accepted.Body)
			}
		}
		wrongKind := "approval"
		if item.queryKind == "approval" {
			wrongKind = "ask"
		}
		for _, wrong := range []struct{ login, query string }{
			{"bob", filter},
			{"alice", filter + "&project=OFF"},
			{"alice", filter + "&exclude_project=OFF&exclude_project=LIVE"},
			{"alice", "?assignee=me&kind=" + wrongKind},
		} {
			apitest.RequireTaken(t, "refuse event detail outside its scope", apitest.DispatchRequest(t, handler, http.MethodGet, path+wrong.query, nil, wrong.login), http.StatusNotFound)
		}
		if item.ask == graph {
			apitest.RequireTaken(t, "exclude asks with the graph question prefix", apitest.DispatchRequest(t, handler, http.MethodGet,
				path+filter+"&exclude_question_prefix=Owner+proxy+graph+item%3A+", nil, "alice"), http.StatusNotFound)
		}
	}

	opening := slices.IndexFunc(events, func(event model.Event) bool {
		payload, _ := event.Payload.(map[string]any)
		return event.Type == "ask.opened" && payload["id"] == treeAsk.ID
	})
	if opening < 0 {
		t.Fatal("the default log is missing the question placed in the conversation tree")
	}
	openingPath := "/api/v2/events/" + strconv.FormatInt(events[opening].ID, 10) + "?assignee=me&kind=ask"
	apitest.RequireTaken(t, "keep the opening event on the agent's turn after hand-off",
		apitest.DispatchRequest(t, handler, http.MethodGet, openingPath, nil, "alice"), http.StatusNotFound)

	position := slices.IndexFunc(events, func(event model.Event) bool {
		payload, _ := event.Payload.(map[string]any)
		return event.Type == "ask.edited" && payload["id"] == agentTurn
	})
	if position < 0 {
		t.Fatalf("the default log is missing the edit on the agent's turn for %s", agentTurn)
	}
	path := "/api/v2/events/" + strconv.FormatInt(events[position].ID, 10)
	apitest.RequireTaken(t, "keep edits that waited on agents out of the person's feed",
		apitest.DispatchRequest(t, handler, http.MethodGet, path+"?assignee=me&kind=ask", nil, "alice"), http.StatusNotFound)
	for _, query := range []string{"", "?assignee=bob&kind=ask", "?assignee=me&kind=unknown"} {
		apitest.RequireTaken(t, "reject absent or unknown scope "+query,
			apitest.DispatchRequest(t, handler, http.MethodGet, path+query, nil, "alice"), http.StatusBadRequest)
	}
	after := "/api/v1/events/log?after=" + strconv.FormatInt(events[len(events)-1].ID, 10)
	empty := apitest.DispatchRequest(t, handler, http.MethodGet, after, nil, "alice")
	apitest.RequireTaken(t, "read after the last visible event", empty, http.StatusOK)
	if strings.TrimSpace(empty.Body.String()) != "[]" {
		t.Errorf("event page after the head = %s, want []", empty.Body)
	}
}

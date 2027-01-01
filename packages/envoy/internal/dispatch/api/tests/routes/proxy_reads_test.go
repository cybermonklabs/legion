//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func checkInboxKeys(t *testing.T, row map[string]json.RawMessage, extras ...string) {
	t.Helper()
	keys := append([]string{"id", "issue_key", "artifact_id", "project", "kind", "created_at", "edited_at", "revision"}, extras...)
	for key := range row {
		if !slices.Contains(keys, key) {
			t.Errorf("Inbox keys exposed %q: %s", key, row[key])
		}
	}
	for _, key := range keys {
		if _, ok := row[key]; !ok {
			t.Errorf("Inbox keys omitted %q", key)
		}
	}
}

func TestInboxCanReadOnlyWaitingItemKeys(t *testing.T) {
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
	apitest.RequireTaken(t, "answer the closed question", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+closed+"/answer",
		map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}, "alice"), http.StatusOK)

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
	for _, row := range read("alice", filter+"&exclude_project=OTHER&exclude_project=OFF&view=keys", question) {
		checkInboxKeys(t, row)
		if string(row["kind"]) != `"question"` || string(row["project"]) != `"LIVE"` ||
			string(row["issue_key"]) != strconv.Quote(live.Key) || string(row["artifact_id"]) != `null` ||
			string(row["edited_at"]) != `null` || len(row["created_at"]) == 0 || len(row["revision"]) == 0 {
			t.Errorf("Inbox keys must carry only the question's identity, revision, and arrival: %v", row)
		}
	}
	read("alice", filter+"&project=LIVE&project=OFF&view=keys", question, otherProject)
	read("alice", "?assignee=me&kind=ask&waiting_on=agent&project=LIVE&view=keys", agentTurn)
	for _, row := range read("alice", "?assignee=me&kind=approval&waiting_on=human&project=OFF&project=LIVE&view=keys", request.ID) {
		const version = `1`
		checkInboxKeys(t, row, "approval", "approval_requested_at", "approval_request_seq")
		if string(row["kind"]) != `"approval"` {
			t.Errorf("approval keys are not a body-free projection: %v", row)
		}
		var approval map[string]json.RawMessage
		if err := json.Unmarshal(row["approval"], &approval); err != nil {
			t.Errorf("decode approval keys: %v", err)
			continue
		}
		if len(approval) != 3 || string(approval["artifact_id"]) != strconv.Quote(live.PrimaryArtifactID) || string(approval["version"]) != version {
			t.Errorf("approval keys do not identify the requested version: %v", approval)
		}
		var documents []map[string]json.RawMessage
		if err := json.Unmarshal(approval["documents"], &documents); err != nil || len(documents) != 1 || len(documents[0]) != 3 ||
			string(documents[0]["artifact_id"]) != strconv.Quote(live.PrimaryArtifactID) ||
			string(documents[0]["version"]) != version || string(documents[0]["slug"]) != `"spec"` {
			t.Errorf("approval keys do not identify the requested document without opening it: %s", approval["documents"])
		}
	}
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
	bobQuery := filter + "&project=LIVE&view=keys"
	bobKeys := "/api/v1/inbox" + bobQuery
	bobDetail := "/api/v1/asks/" + otherPerson
	detail := apitest.DispatchRequest(t, handler, http.MethodGet, bobDetail, nil, "bob")
	apitest.RequireTaken(t, "read the question handed to Bob", detail, http.StatusOK)
	bobAsk := apitest.DecodeBody[struct {
		Ask map[string]json.RawMessage `json:"ask"`
	}](t, detail).Ask
	var handedOn, created time.Time
	if err := json.Unmarshal(bobAsk["asked_of_at"], &handedOn); err != nil {
		t.Fatalf("read Bob's hand-on timestamp: %v", err)
	}
	if err := json.Unmarshal(bobAsk["created_at"], &created); err != nil || !created.Before(handedOn) {
		t.Fatalf("Bob's key fixture needs a hand-on after creation: %s", detail.Body)
	}
	testserver.AwaitBackgroundWrites(t, served)
	testserver.SafeHorizon(t, served)
	for _, cut := range []string{"", handedOnCut.String()} {
		query := bobQuery
		if cut != "" {
			query = strings.TrimPrefix(testserver.WithAsOf(t, bobKeys, handedOnCut), "/api/v1/inbox")
		}
		for _, row := range read("bob", query, otherPerson) {
			checkInboxKeys(t, row, "asked_of_at")
			var keyCreated, keyHandedOn time.Time
			if err := json.Unmarshal(row["created_at"], &keyCreated); err != nil || !keyCreated.Equal(created) {
				t.Errorf("Bob's key at %q changed creation time: %s", cut, row["created_at"])
			}
			if err := json.Unmarshal(row["asked_of_at"], &keyHandedOn); err != nil || !keyHandedOn.Equal(handedOn) {
				t.Errorf("Bob's key at %q has hand-on %s, want %s", cut, row["asked_of_at"], handedOn)
			}
		}
	}
	read("alice", filter+"&project=OFF&view=keys", otherProject)

	read("alice", filter+"&project=LIVE&view=keys&confirm_empty=true", question)
	apitest.RequireTaken(t, "answer the last scoped question", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+question+"/answer",
		map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}, "alice"), http.StatusOK)
	for _, view := range []string{"", "&view=keys"} {
		path := "/api/v1/inbox" + filter + "&project=LIVE" + view
		read("alice", filter+"&project=LIVE"+view)
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path+"&confirm_empty=true", nil, "alice")
		apitest.RequireTaken(t, "confirm the scoped Inbox is empty", response, http.StatusOK)
		var receipt struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &receipt); err != nil || receipt.Status != "none_waiting" {
			t.Errorf("expected explicit empty receipt from %s, got %s", path, response.Body.String())
		}
	}
	for _, query := range []string{"kind=thread", "waiting_on=unknown", "view=unknown"} {
		apitest.RequireTaken(t, "reject "+query, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox?"+query, nil, "alice"), http.StatusBadRequest)
	}
}

func TestInboxKeysIdentifyProjectDocumentWithoutOpeningIt(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateInteractionIssue(t, handler, "LIVE", "Set up the project", "Issue content")
	document := testserver.CreateProjectDocument(t, handler, "LIVE", "Release notes", "Unpublished notes")
	opened := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Can we publish these notes?", "actor": apitest.SessionActor(),
	})
	apitest.RequireTaken(t, "open a project document question", opened, http.StatusCreated)
	ask := apitest.DecodeBody[struct {
		ID            string `json:"id"`
		OpenedEventID int64  `json:"opened_event_id"`
	}](t, opened)
	response := apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v1/inbox?assignee=me&kind=ask&waiting_on=human&project=LIVE&view=keys", nil, "alice")
	apitest.RequireTaken(t, "list keys for a question on a project document", response, http.StatusOK)
	rows := apitest.DecodeBody[[]map[string]json.RawMessage](t, response)
	if len(rows) != 1 {
		t.Fatalf("document question keys = %s, want one row", response.Body)
	}
	row := rows[0]
	checkInboxKeys(t, row, "artifact_slug")
	if string(row["id"]) != strconv.Quote(ask.ID) || string(row["issue_key"]) != `null` ||
		string(row["artifact_id"]) != strconv.Quote(document.ID) || string(row["artifact_slug"]) != `"release-notes"` {
		t.Errorf("document question keys = %s, want the ask ID and the owner document's ID and slug with no body", response.Body)
	}

	apitest.RequireTaken(t, "change the project default after opening the document question",
		apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/LIVE/default-assignee",
			map[string]string{"assignee": "bob"}, "alice"), http.StatusOK)
	testserver.SettleServed(t, served)
	if ask.OpenedEventID <= 0 {
		t.Fatalf("created document question has no event id: %s", opened.Body)
	}
	path := "/api/v2/events/" + strconv.FormatInt(ask.OpenedEventID, 10) + "?assignee=me&kind=ask&project=LIVE"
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

func TestInboxKeysBindTheSameVersionApprovalHandBack(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Clock: clock.Real(), EnvoyURL: apitest.NewAsOfListener(t), Relay: true,
	})
	issue := apitest.CreateInteractionIssue(t, handler, "LIVE", "Ready for release", "A release spec")
	apitest.CreateInteractionIssue(t, handler, "DOCS", "Set up the project", "Issue content")
	document := testserver.CreateProjectDocument(t, handler, "DOCS", "Release notes", "Unpublished notes")
	testserver.SettlePendingDocuments(t, database, served)

	for _, scope := range []struct {
		project, artifact, owner, issueKey, artifactID, slug, text string
	}{
		{"LIVE", issue.PrimaryArtifactID, "/issues/" + issue.Key, strconv.Quote(issue.Key), "null", "spec", "A release spec"},
		{"DOCS", document.ID, "/artifacts/" + document.ID, "null", strconv.Quote(document.ID), "release-notes", "Unpublished notes"},
	} {
		t.Run(scope.project, func(t *testing.T) {
			ask := apitest.RequestApproval(t, handler, scope.artifact)
			path := "/api/v1/inbox?assignee=me&kind=approval&waiting_on=human&project=" + scope.project + "&view=keys"
			readKeys := func(path, cut string) map[string]json.RawMessage {
				t.Helper()
				response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
				apitest.RequireTaken(t, "read approval keys", response, http.StatusOK)
				if got := response.Header().Get(contracts.DispatchAsOfHeader); got != cut {
					t.Fatalf("Inbox cut = %q, want %q", got, cut)
				}
				rows := apitest.DecodeBody[[]map[string]json.RawMessage](t, response)
				if len(rows) != 1 {
					t.Fatalf("keys = %s, want the one waiting approval", response.Body)
				}
				row := rows[0]
				if string(row["id"]) != strconv.Quote(ask.ID) || string(row["project"]) != strconv.Quote(scope.project) ||
					string(row["issue_key"]) != scope.issueKey || string(row["artifact_id"]) != scope.artifactID {
					t.Fatalf("keys changed the approval or its scope: %s", response.Body)
				}
				return row
			}
			readAsk := func(path, cut string) map[string]json.RawMessage {
				t.Helper()
				response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
				apitest.RequireTaken(t, "read the approval ask", response, http.StatusOK)
				if got := response.Header().Get(contracts.DispatchAsOfHeader); got != cut {
					t.Fatalf("direct ask cut = %q, want %q", got, cut)
				}
				return apitest.DecodeBody[map[string]json.RawMessage](t, response)
			}
			readEvent := func(kind string) model.Event {
				t.Helper()
				response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2"+scope.owner+"/events?sort=-seq", nil, "alice")
				apitest.RequireTaken(t, "read the scoped event log", response, http.StatusOK)
				events := apitest.DecodeBody[struct {
					Items []model.Event `json:"items"`
				}](t, response).Items
				for _, event := range events {
					if payload, ok := event.Payload.(map[string]any); ok && event.Type == kind && payload["id"] == ask.ID {
						return event
					}
				}
				t.Fatalf("the scoped log has no %s for %s: %s", kind, ask.ID, response.Body)
				return model.Event{}
			}
			before := readKeys(path, "")
			opened := readEvent("ask.opened")
			cut := apitest.DatabaseCut(t, database)
			apitest.AwaitDatabasePast(t, database, cut.Time())
			apitest.RequireTaken(t, "give the request back to the agent",
				apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1"+scope.owner+"/comments",
					map[string]any{"ask_id": ask.ID, "body": "Please explain the rollout."}, "alice"), http.StatusCreated)
			if renewed := apitest.RequestApproval(t, handler, scope.artifact); renewed.ID != ask.ID {
				t.Fatalf("expected a hand-back of %s, got a new ask %s", ask.ID, renewed.ID)
			}
			after := readKeys(path, "")
			handedBack := readEvent("ask.handed_back")
			if opened.Seq >= handedBack.Seq || !opened.CreatedAt.Before(handedBack.CreatedAt) ||
				!handedBack.CreatedAt.After(cut.Time()) || int64(handedBack.Seq) == handedBack.ID {
				t.Fatalf("fixture needs distinct scoped sequence and event ID and a hand-back after the cut: opened = %#v, handed back = %#v, cut = %s",
					opened, handedBack, cut.String())
			}
			testserver.AwaitBackgroundWrites(t, served)
			testserver.SafeHorizon(t, served)
			historical := readKeys(testserver.WithAsOf(t, path, cut), cut.String())
			detail := "/api/v1/asks/" + ask.ID
			for _, check := range []struct {
				name  string
				row   map[string]json.RawMessage
				event model.Event
				keys  bool
			}{
				{"initial approval", before, opened, true},
				{"current hand-back", after, handedBack, true},
				{"before the hand-back at the cut", historical, opened, true},
				{"direct ask after the hand-back", readAsk(detail, ""), handedBack, false},
				{"direct ask before the hand-back at the cut", readAsk(testserver.WithAsOf(t, detail, cut), cut.String()), opened, false},
			} {
				if check.keys {
					checkInboxKeys(t, check.row, "approval", "approval_requested_at", "approval_request_seq")
					want := `{"artifact_id":` + strconv.Quote(scope.artifact) + `,"version":1,"documents":[{"artifact_id":` +
						strconv.Quote(scope.artifact) + `,"version":1,"slug":` + strconv.Quote(scope.slug) + `}]}`
					if got := string(check.row["approval"]); got != want {
						t.Errorf("%s approval keys = %s, want %s", check.name, got, want)
					}
				}
				var requestedAt time.Time
				if err := json.Unmarshal(check.row["approval_requested_at"], &requestedAt); err != nil ||
					!requestedAt.Equal(check.event.CreatedAt) || string(check.row["approval_request_seq"]) != strconv.Itoa(check.event.Seq) {
					t.Errorf("%s has request time %s and sequence %s, want %s and %d from %s", check.name,
						check.row["approval_requested_at"], check.row["approval_request_seq"], check.event.CreatedAt.Format(time.RFC3339Nano),
						check.event.Seq, check.event.Type)
				}
			}

			apitest.ReviseDocument(t, handler, scope.artifact, scope.text, "The second version", 2)
			moved := readKeys(strings.Replace(path, "waiting_on=human", "waiting_on=agent", 1), "")
			checkInboxKeys(t, moved, "approval")
			if !strings.Contains(string(moved["approval"]), `"version":2`) {
				t.Errorf("expected pending version 2 in the Inbox, got %s", moved["approval"])
			}
			movedDetail := readAsk(detail, "")
			for _, field := range []string{"approval_requested_at", "approval_request_seq"} {
				if got := movedDetail[field]; got != nil {
					t.Errorf("the ask requests no approval of version 2, but %s = %s", field, got)
				}
			}
		})
	}
}

func TestEventLogMetadataAndScopedDetailPreserveAskRouting(t *testing.T) {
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
	apitest.RequireTaken(t, "edit the question while it waits on the agent", apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+agentTurn,
		map[string]any{"question": "Still waiting on the agent", "actor": apitest.SessionActor()}), http.StatusOK)
	apitest.RequireTaken(t, "answer approval", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+request.ID+"/answer",
		map[string]any{"selected": []string{"Approve"}, "expected_edited_at": nil}, "alice"), http.StatusOK)
	apitest.RequireTaken(t, "answer question", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+question+"/answer",
		map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}, "alice"), http.StatusOK)
	closed := testserver.OpenAskAs(t, handler, live.Key, asker, "Closed by the asker")
	apitest.RequireTaken(t, "retract open question", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+closed+"/resolve",
		map[string]any{"kind": "retracted", "reason": "No longer needed", "actor": apitest.SessionActor()}), http.StatusOK)
	apitest.RequireTaken(t, "reassign the issue after all turns", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+live.Key,
		map[string]any{"assignee": "bob"}, "alice"), http.StatusOK)
	testserver.SettleServed(t, served)

	full := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log", nil, "alice")
	apitest.RequireTaken(t, "read the default event log", full, http.StatusOK)
	events := apitest.DecodeBody[[]model.Event](t, full)
	metadata := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log?view=ids", nil, "alice")
	apitest.RequireTaken(t, "read event ids without opening bodies", metadata, http.StatusOK)
	ids := apitest.DecodeBody[[]map[string]json.RawMessage](t, metadata)
	if len(ids) != len(events) {
		t.Fatalf("metadata listed %d events, want the same %d as the default feed", len(ids), len(events))
	}
	for i, row := range ids {
		if string(row["id"]) != strconv.FormatInt(events[i].ID, 10) || string(row["type"]) != strconv.Quote(events[i].Type) {
			t.Errorf("metadata row %d does not identify the event at the same log position: %v", i, row)
		}
		for key := range row {
			if key != "id" && key != "type" && key != "kind" && key != "project" {
				t.Errorf("metadata row %d exposes %q", i, key)
			}
		}
		if events[i].Type == "issue.created" {
			if len(row) != 2 {
				t.Errorf("non-ask event exposes more than its id and type: %v", row)
			}
			path := "/api/v2/events/" + strconv.FormatInt(events[i].ID, 10) + "?assignee=me&kind=ask"
			apitest.RequireTaken(t, "exclude non-ask event detail", apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusNotFound)
		}
	}
	for _, item := range []struct {
		ask, event, queryKind, wireKind, question string
	}{
		{question, "ask.opened", "ask", "question", "The question with an answer"},
		{question, "ask.answered", "ask", "question", "The question with an answer"},
		{request.ID, "ask.answered", "approval", "approval", "Approve spec.md (version 1)?"},
		{closed, "ask.resolved", "ask", "question", "Closed by the asker"},
		{graph, "ask.opened", "ask", "question", "Owner proxy graph item: controller change"},
		{treeAsk.ID, "ask.asked_of", "ask", "question", "Can the agent explain the release?"},
	} {
		position := slices.IndexFunc(events, func(event model.Event) bool {
			payload, _ := event.Payload.(map[string]any)
			return event.Type == item.event && payload["id"] == item.ask
		})
		if position < 0 {
			t.Fatalf("the default log is missing %s for %s", item.event, item.ask)
		}
		event := events[position]
		row := ids[position]
		if string(row["kind"]) != strconv.Quote(item.wireKind) || string(row["project"]) != `"LIVE"` {
			t.Errorf("metadata for %s / %s cannot scope the detail: %v", item.event, item.wireKind, row)
		}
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
	apitest.RequireTaken(t, "reject unknown event log view", apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v1/events/log?view=unknown", nil, "alice"), http.StatusBadRequest)
	after := "/api/v1/events/log?view=ids&after=" + strconv.FormatInt(events[len(events)-1].ID, 10)
	empty := apitest.DispatchRequest(t, handler, http.MethodGet, after, nil, "alice")
	apitest.RequireTaken(t, "read ids after the last visible event", empty, http.StatusOK)
	if strings.TrimSpace(empty.Body.String()) != "[]" {
		t.Errorf("metadata after the head = %s, want []", empty.Body)
	}
}

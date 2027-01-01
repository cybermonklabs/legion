//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAgentCreatesAskForNamedPerson(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, database, "bob@example.com")
	issue := apitest.CreateInteractionIssue(t, handler, "NAMED", "Named recipient", "A spec")
	response := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which option?", "asked_of": "bob@example.com", "actor": apitest.SessionActor(),
	}, "agent-token")
	if response.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", response.Code, response.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, response)
	if ask.AskedOf == nil || *ask.AskedOf != "bob@example.com" || ask.WaitingOnPerson != "bob@example.com" {
		t.Fatalf("created ask: asked_of=%v waiting_on_person=%q", ask.AskedOf, ask.WaitingOnPerson)
	}
	if waiting, stored := testserver.AskedOfPerson(t, handler, ask.ID); waiting != "bob@example.com" || stored == nil || *stored != "bob@example.com" {
		t.Fatalf("read ask: waiting=%q asked_of=%v", waiting, stored)
	}
	for _, tc := range []struct {
		person string
		want   bool
	}{{"bob@example.com", true}, {"alice", false}} {
		inbox := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox?assignee=me", nil, tc.person)
		if inbox.Code != http.StatusOK {
			t.Fatalf("%s inbox: %d %s", tc.person, inbox.Code, inbox.Body.String())
		}
		rows := apitest.DecodeBody[[]struct {
			ID string `json:"id"`
		}](t, inbox)
		found := false
		for _, row := range rows {
			found = found || row.ID == ask.ID
		}
		if found != tc.want {
			t.Fatalf("%s inbox contains ask = %v, want %v", tc.person, found, tc.want)
		}
	}
	payloads := apitest.AskEventPayloads(t, database, issue.Key)["ask.opened"]
	if len(payloads) != 1 {
		t.Fatalf("ask.opened events: %d", len(payloads))
	}
	var waiting string
	if err := json.Unmarshal(payloads[0]["asked_of"], &waiting); err != nil || waiting != "bob@example.com" {
		t.Fatalf("event asked_of=%q, err=%v", waiting, err)
	}
}

func TestExplicitRecipientRemainsPinnedWhenIssueAssigneeChanges(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, database, "bob@example.com")
	issue := apitest.CreateInteractionIssue(t, handler, "PINNED", "Pinned recipient", "A spec")
	assigned := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"assignee": "bob@example.com"}, "alice")
	if assigned.Code != http.StatusOK {
		t.Fatalf("assign: %d %s", assigned.Code, assigned.Body.String())
	}
	created := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Pinned?", "asked_of": "bob@example.com", "actor": apitest.SessionActor(),
	}, "agent-token")
	if created.Code != http.StatusCreated {
		t.Fatalf("ask: %d %s", created.Code, created.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, created)
	moved := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"assignee": "alice"}, "alice")
	if moved.Code != http.StatusOK {
		t.Fatalf("reassign: %d %s", moved.Code, moved.Body.String())
	}
	if waiting, stored := testserver.AskedOfPerson(t, handler, ask.ID); waiting != "bob@example.com" || stored == nil || *stored != "bob@example.com" {
		t.Fatalf("after reassignment: waiting=%q asked_of=%v", waiting, stored)
	}
}

func TestAgentCreateAskRejectsUnknownPersonWithoutWriting(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "UNKNOWN", "Unknown recipient", "A spec")
	response := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Who?", "asked_of": "unknown@example.com", "actor": apitest.SessionActor(),
	}, "agent-token")
	apitest.ExpectRefusal(t, "unknown recipient", response, http.StatusBadRequest, "ASSIGNEE_NOT_ALLOWED")
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from asks where issue_key=$1`, issue.Key).Scan(&count); err != nil || count != 0 {
		t.Fatalf("asks after refusal: count=%d err=%v", count, err)
	}
	if n := len(apitest.AskEventPayloads(t, database, issue.Key)["ask.opened"]); n != 0 {
		t.Fatalf("opened events after refusal: %d", n)
	}
}

func TestAgentCreatesUnassignedIssue(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateAssigneeProject(t, handler)
	response := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Nobody owns this", "unassigned": true, "actor": apitest.SessionActor(),
	}, "agent-token")
	if response.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", response.Code, response.Body.String())
	}
	issue := apitest.DecodeBody[apitest.AssigneeIssue](t, response)
	apitest.ExpectAssignee(t, issue.Assignee, "")
	apitest.SeedPeople(t, database, "bob@example.com")
	named := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Named recipient?", "asked_of": "bob@example.com", "actor": apitest.SessionActor(),
	}, "agent-token")
	if named.Code != http.StatusCreated {
		t.Fatalf("named ask: %d %s", named.Code, named.Body.String())
	}
	if got := apitest.DecodeBody[model.Ask](t, named).WaitingOnPerson; got != "bob@example.com" {
		t.Fatalf("named ask waits on %q", got)
	}
	ask := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Default recipient?", "actor": apitest.SessionActor(),
	}, "agent-token")
	if ask.Code != http.StatusCreated {
		t.Fatalf("ask: %d %s", ask.Code, ask.Body.String())
	}
	if got := apitest.DecodeBody[model.Ask](t, ask).WaitingOnPerson; got != "alice" {
		t.Fatalf("ask waits on %q, want project default alice", got)
	}
	defaulted := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Default assignment remains", "unassigned": false, "actor": apitest.SessionActor(),
	}, "agent-token")
	if defaulted.Code != http.StatusCreated {
		t.Fatalf("defaulted issue: %d %s", defaulted.Code, defaulted.Body.String())
	}
	apitest.ExpectAssignee(t, apitest.DecodeBody[apitest.AssigneeIssue](t, defaulted).Assignee, "alice")
}

func TestUnassignedAndExplicitAssigneeAreRejected(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateAssigneeProject(t, handler)
	response := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Conflicting assignment", "unassigned": true, "assignee": "bob", "actor": apitest.SessionActor(),
	}, "agent-token")
	apitest.ExpectRefusal(t, "unassigned with assignee", response, http.StatusBadRequest, "INVALID_ISSUE")
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from issues where project_key='CORE'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("issues after refusal: count=%d err=%v", count, err)
	}
}

func TestUnassignedIssueAcceptsNullAssignee(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAssigneeProject(t, handler)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			response := apitest.AgentRequest(t, handler, http.MethodPost, "/api/"+version+"/issues", map[string]any{
				"project": "CORE", "title": "Null assignee " + version,
				"unassigned": true, "assignee": nil, "actor": apitest.SessionActor(),
			}, "agent-token")
			if response.Code != http.StatusCreated {
				t.Fatalf("%s null assignee: %d %s", version, response.Code, response.Body.String())
			}
			apitest.ExpectAssignee(t, apitest.DecodeBody[apitest.AssigneeIssue](t, response).Assignee, "")
		})
	}
}

func TestUnassignedConflictIsRefusedForAnExistingExternalIssue(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateAssigneeProject(t, handler)
	apitest.SeedPeople(t, database, "bob@example.com")
	base := map[string]any{"project": "CORE", "external": "owner/repo#41", "actor": apitest.SessionActor()}
	first := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues", base, "agent-token")
	if first.Code != http.StatusCreated {
		t.Fatalf("first import: %d %s", first.Code, first.Body.String())
	}
	key := apitest.DecodeBody[apitest.AssigneeIssue](t, first).Key
	base["unassigned"], base["assignee"] = true, "bob@example.com"
	conflict := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues", base, "agent-token")
	apitest.ExpectRefusal(t, "conflicting re-import", conflict, http.StatusBadRequest, "INVALID_ISSUE")
	base["assignee"] = nil
	unchanged := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues", base, "agent-token")
	if unchanged.Code != http.StatusOK || apitest.DecodeBody[apitest.AssigneeIssue](t, unchanged).Key != key {
		t.Fatalf("null re-import: %d %s", unchanged.Code, unchanged.Body.String())
	}
	base["unassigned"], base["assignee"] = false, "unknown@example.com"
	existing := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues", base, "agent-token")
	if existing.Code != http.StatusOK || apitest.DecodeBody[apitest.AssigneeIssue](t, existing).Key != key {
		t.Fatalf("ordinary re-import: %d %s", existing.Code, existing.Body.String())
	}
}

func TestAgentReadsThePeopleDirectory(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	for _, path := range []string{"/api/v1/people", "/api/v2/users"} {
		if response := apitest.AgentRequest(t, handler, http.MethodGet, path, nil, "agent-token"); response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, response.Code, response.Body.String())
		}
	}
	if _, err := database.Pool.Exec(context.Background(), `insert into people (email, name) values ('sam.one@example.com','Sam One'), ('sam.two@example.com','Sam Two')`); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []struct {
		path, email string
		people      func(*httptest.ResponseRecorder) []map[string]any
	}{
		{"/api/v1/people", "email", func(r *httptest.ResponseRecorder) []map[string]any {
			return apitest.DecodeBody[[]map[string]any](t, r)
		}},
		{"/api/v2/users", "login", func(r *httptest.ResponseRecorder) []map[string]any {
			return apitest.DecodeBody[core.PageForTest[map[string]any]](t, r).Items
		}},
	} {
		t.Run(directory.path, func(t *testing.T) {
			response := apitest.AgentRequest(t, handler, http.MethodGet, directory.path, nil, "agent-token")
			if response.Code != http.StatusOK {
				t.Fatalf("people after sign-ins: %d %s", response.Code, response.Body.String())
			}
			requirePeopleDirectory(t, directory.people(response), directory.email)
			anonymous := apitest.DispatchRequest(t, handler, http.MethodGet, directory.path, nil, "")
			if anonymous.Code != http.StatusUnauthorized {
				t.Fatalf("anonymous people: %d %s", anonymous.Code, anonymous.Body.String())
			}
		})
	}
}

func requirePeopleDirectory(t *testing.T, people []map[string]any, emailMember string) {
	t.Helper()
	if len(people) == 0 {
		t.Fatal("people directory is empty")
	}
	found := map[string]bool{}
	for _, person := range people {
		if len(person) != 2 {
			t.Fatalf("directory entry: %#v", person)
		}
		email, ok := person[emailMember].(string)
		if !ok {
			t.Fatalf("email missing: %#v", person)
		}
		if _, ok := person["name"]; !ok {
			t.Fatalf("name missing: %#v", person)
		}
		if email == "alice" && person["name"] != nil {
			t.Fatalf("person without a name claim = %#v", person)
		}
		if email == "sam.one@example.com" && person["name"] == "Sam One" {
			found[email] = true
		}
		if email == "sam.two@example.com" && person["name"] == "Sam Two" {
			found[email] = true
		}
	}
	if len(found) != 2 {
		t.Fatalf("people with shared first name = %#v", people)
	}
}

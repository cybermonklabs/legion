//go:build testhooks

package projects_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A human who creates an issue is its assignee. Every identity names a person by lowercase
// email, so the assignee is lowercase even when the identity header that named them was not.
func TestCreateIssueByHumanAssignsCreatorLowercased(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAssigneeProject(t, handler)
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Mine",
	}, "Alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
	}
	apitest.ExpectAssignee(t, apitest.DecodeBody[apitest.AssigneeIssue](t, response).Assignee, "alice")
}

// A personal token acts for its owner: an issue it creates is assigned to that human.
func TestCreateIssueByPersonalTokenAssignsOwner(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAssigneeProject(t, handler)
	minted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]string{"name": "planner"}, "Bob")
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint token: status=%d body=%s", minted.Code, minted.Body.String())
	}
	token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	response := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "For Bob", "actor": apitest.SessionActor(),
	}, token)
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue with personal token: status=%d body=%s", response.Code, response.Body.String())
	}
	apitest.ExpectAssignee(t, apitest.DecodeBody[apitest.AssigneeIssue](t, response).Assignee, "bob")
}

// The shared token has no owner, so a root issue it creates takes the project's default, the
// chain's last step, and a child under a parent somebody holds inherits that person. Only a
// PATCH that clears the assignee leaves an issue nobody holds (unassignIssue), and a child of
// that issue reaches the default like any other create with nobody above it. An explicit
// assignee always wins.
func TestCreateIssueBySharedTokenInheritsParentOrTakesTheDefault(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAssigneeProject(t, handler)
	root := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Root", "actor": apitest.SessionActor(),
	}, "agent-token")
	if root.Code != http.StatusCreated {
		t.Fatalf("create root: status=%d body=%s", root.Code, root.Body.String())
	}
	apitest.ExpectAssignee(t, apitest.DecodeBody[apitest.AssigneeIssue](t, root).Assignee, "alice")

	unownedIssue := apitest.UnassignIssue(t, handler, createSharedTokenIssue(t, handler, map[string]any{
		"project": "CORE", "title": "Nobody's root",
	}).Key)
	apitest.ExpectAssignee(t, unownedIssue.Assignee, "")

	orphanChild := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Child of unassigned", "parent": unownedIssue.Key, "actor": apitest.SessionActor(),
	}, "agent-token")
	if orphanChild.Code != http.StatusCreated {
		t.Fatalf("create child: status=%d body=%s", orphanChild.Code, orphanChild.Body.String())
	}
	apitest.ExpectAssignee(t, apitest.DecodeBody[apitest.AssigneeIssue](t, orphanChild).Assignee, "alice")

	explicit := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Explicit", "assignee": " Bob ", "actor": apitest.SessionActor(),
	}, "agent-token")
	if explicit.Code != http.StatusCreated {
		t.Fatalf("create explicit: status=%d body=%s", explicit.Code, explicit.Body.String())
	}
	explicitIssue := apitest.DecodeBody[apitest.AssigneeIssue](t, explicit)
	apitest.ExpectAssignee(t, explicitIssue.Assignee, "bob")

	child := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Child of Bob", "parent": explicitIssue.Key, "actor": apitest.SessionActor(),
	}, "agent-token")
	if child.Code != http.StatusCreated {
		t.Fatalf("create child of bob: status=%d body=%s", child.Code, child.Body.String())
	}
	apitest.ExpectAssignee(t, apitest.DecodeBody[apitest.AssigneeIssue](t, child).Assignee, "bob")

	humanOverride := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Alice files for Bob", "assignee": "bob",
	}, "alice")
	if humanOverride.Code != http.StatusCreated {
		t.Fatalf("create with explicit assignee as human: status=%d body=%s", humanOverride.Code, humanOverride.Body.String())
	}
	apitest.ExpectAssignee(t, apitest.DecodeBody[apitest.AssigneeIssue](t, humanOverride).Assignee, "bob")
}

func TestIssueAssigneeRejectsUnlistedAndMalformedLogins(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAssigneeProject(t, handler)
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Target",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	key := apitest.DecodeBody[apitest.AssigneeIssue](t, created).Key

	for _, test := range []struct {
		name   string
		method string
		target string
		body   map[string]any
		code   string
	}{
		{name: "create unlisted", method: http.MethodPost, target: "/api/v1/issues", body: map[string]any{"project": "CORE", "title": "X", "assignee": "mallory"}, code: "ASSIGNEE_NOT_ALLOWED"},
		{name: "patch unlisted", method: http.MethodPatch, target: "/api/v1/issues/" + key, body: map[string]any{"assignee": "mallory"}, code: "ASSIGNEE_NOT_ALLOWED"},
		{name: "patch blank", method: http.MethodPatch, target: "/api/v1/issues/" + key, body: map[string]any{"assignee": "  "}, code: "ASSIGNEE_NOT_ALLOWED"},
		{name: "patch number", method: http.MethodPatch, target: "/api/v1/issues/" + key, body: map[string]any{"assignee": 7}, code: "INVALID_ISSUE"},
		{name: "create object", method: http.MethodPost, target: "/api/v1/issues", body: map[string]any{"project": "CORE", "title": "X", "assignee": map[string]any{"login": "bob"}}, code: "INVALID_ISSUE"},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, test.method, test.target, test.body, "alice")
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+test.code+`"`) {
				t.Fatalf("status=%d body=%s, want 400 %s", response.Code, response.Body.String(), test.code)
			}
			if test.code == "ASSIGNEE_NOT_ALLOWED" && test.name != "patch blank" && !strings.Contains(response.Body.String(), "mallory") {
				t.Fatalf("refusal does not name the login: %s", response.Body.String())
			}
		})
	}
	unchanged := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	apitest.ExpectAssignee(t, apitest.DecodeBody[apitest.AssigneeIssue](t, unchanged).Assignee, "alice")
}

// Anyone who has signed in may reassign; the update event carries the new assignee and PATCH
// null clears it. A PATCH that does not mention assignee (the daemon's status writes) leaves it.
// An assignee move names both logins in thread_logins, since the Inbox lists an open ask on an
// open issue only to the person it is assigned to; a write that moves neither the status nor the
// assignee carries no thread_logins at all.
func TestPatchIssueReassignsClearsAndLeavesAssigneeAlone(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateAssigneeProject(t, handler)
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Handoff",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	key := apitest.DecodeBody[apitest.AssigneeIssue](t, created).Key

	reassigned := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
		"assignee": "Bob",
	}, "bob")
	if reassigned.Code != http.StatusOK {
		t.Fatalf("reassign: status=%d body=%s", reassigned.Code, reassigned.Body.String())
	}
	apitest.ExpectAssignee(t, apitest.DecodeBody[apitest.AssigneeIssue](t, reassigned).Assignee, "bob")

	statusOnly := apitest.AgentRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
		"status": "in_progress", "actor": apitest.SessionActor(),
	}, "agent-token")
	if statusOnly.Code != http.StatusOK {
		t.Fatalf("status patch: status=%d body=%s", statusOnly.Code, statusOnly.Body.String())
	}
	apitest.ExpectAssignee(t, apitest.DecodeBody[apitest.AssigneeIssue](t, statusOnly).Assignee, "bob")
	titleOnly := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
		"title": "Handoff, renamed",
	}, "alice")
	if titleOnly.Code != http.StatusOK {
		t.Fatalf("title patch: status=%d body=%s", titleOnly.Code, titleOnly.Body.String())
	}

	eventsResponse := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/events", nil, "alice")
	if eventsResponse.Code != http.StatusOK {
		t.Fatalf("list events: status=%d body=%s", eventsResponse.Code, eventsResponse.Body.String())
	}
	var events []struct {
		Type    string `json:"type"`
		Actor   model.Actor
		Payload struct {
			Assignee     *string  `json:"assignee"`
			Changed      []string `json:"changed"`
			ThreadLogins []string `json:"thread_logins"`
		} `json:"payload"`
	}
	if err := json.NewDecoder(eventsResponse.Body).Decode(&events); err != nil {
		t.Fatalf("decode events: %v", err)
	}
	sawReassign, sawStatus, sawTitle := false, false, false
	for _, event := range events {
		if event.Type == "issue.updated" && event.Actor.Kind == "user" && event.Actor.ID == "bob" {
			sawReassign = true
			apitest.ExpectAssignee(t, event.Payload.Assignee, "bob")
			if !slices.Equal(event.Payload.Changed, []string{"assignee"}) || !slices.Equal(event.Payload.ThreadLogins, []string{"alice", "bob"}) {
				t.Fatalf("reassignment's issue.updated changed = %#v, thread_logins %#v; want [assignee] and [alice bob]", event.Payload.Changed, event.Payload.ThreadLogins)
			}
		}
		if event.Type == "issue.updated" && event.Actor.Kind == "user" && event.Actor.ID == "alice" {
			sawTitle = true
			if !slices.Equal(event.Payload.Changed, []string{"title"}) || event.Payload.ThreadLogins != nil {
				t.Fatalf("retitle's issue.updated changed = %#v, thread_logins %#v; want [title] and none", event.Payload.Changed, event.Payload.ThreadLogins)
			}
		}
		if event.Type == "issue.updated" && event.Actor.Kind == "session" {
			sawStatus = true
			if !slices.Equal(event.Payload.Changed, []string{"status"}) || event.Payload.ThreadLogins == nil || len(event.Payload.ThreadLogins) != 0 {
				t.Fatalf("status write's issue.updated changed = %#v, thread_logins %#v; want [status] and []", event.Payload.Changed, event.Payload.ThreadLogins)
			}
		}
		if event.Type == "issue.created" {
			apitest.ExpectAssignee(t, event.Payload.Assignee, "alice")
			if !slices.Contains(event.Payload.Changed, "assignee") {
				t.Fatalf("issue.created changed = %#v, want the defaulted assignee among them", event.Payload.Changed)
			}
		}
	}
	if !sawStatus {
		t.Fatalf("the status write did not emit issue.updated by its session: %#v", events)
	}
	if !sawReassign {
		t.Fatalf("reassignment did not emit issue.updated by bob: %#v", events)
	}
	if !sawTitle {
		t.Fatalf("the retitle did not emit issue.updated by alice: %#v", events)
	}

	cleared := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
		"assignee": nil,
	}, "alice")
	if cleared.Code != http.StatusOK {
		t.Fatalf("clear: status=%d body=%s", cleared.Code, cleared.Body.String())
	}
	apitest.ExpectAssignee(t, apitest.DecodeBody[apitest.AssigneeIssue](t, cleared).Assignee, "")
	clearedPayload := apitest.NewestEventPayload[apitest.IssueEventFields](t, database, "issue.updated", key)
	if !slices.Equal(clearedPayload.ThreadLogins, []string{"alice", "bob"}) {
		t.Fatalf("the clear's thread_logins = %#v, want [alice bob]", clearedPayload.ThreadLogins)
	}
}

// One PATCH that moves the status and the assignee together names the union of both sets,
// sorted. Through a request the status half is empty whenever an assignee rides with it: only a
// close or a reopen names anybody, a close withdraws the issue's open asks before this read, and
// a closed issue refuses an assignee, so a reopen carries none. The union of two sets that both
// have members is pinned on the read the event's own insert makes (events.IssueLoginsOf, the
// assignees the write moved unioned into the logins of the issue's open asks), over an issue
// whose open ask alice holds a Replies row on: alice is in both sets and is named once.
func TestPatchMovingStatusAndAssigneeNamesBothMovesLogins(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Handed over", "A spec")
	ask := apitest.CreateAnswerListAsk(t, handler, issue.Key, "Still needed?")
	apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Is this still needed?", "ask_id": ask.ID}, "alice")
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"status": "in_progress", "assignee": "bob",
	}, "bob"); response.Code != http.StatusOK {
		t.Fatalf("start and reassign: status=%d body=%s", response.Code, response.Body.String())
	}
	handed := apitest.NewestEventPayload[apitest.IssueEventFields](t, database, "issue.updated", issue.Key)
	if want := []string{"status", "assignee"}; !slices.Equal(handed.Changed, want) {
		t.Fatalf("the write's changed = %#v, want %#v", handed.Changed, want)
	}
	if want := []string{"alice", "bob"}; !slices.Equal(handed.ThreadLogins, want) {
		t.Fatalf("the write's thread_logins = %#v, want %#v: the status move names nobody and the issue went from alice to bob", handed.ThreadLogins, want)
	}

	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(context.Background())
	query, args := events.IssueLoginsOf(askrows.RowOpenAsksUnchecked, issue.Key, events.MovedLogins(nil, "alice", "carol")...).SQL(1)
	logins := []string{}
	if err := tx.QueryRow(context.Background(), query, args...).Scan(&logins); err != nil {
		t.Fatalf("read the write's logins: %v", err)
	}
	if want := []string{"alice", "carol"}; !slices.Equal(logins, want) {
		t.Fatalf("a close that left the ask open, handing the issue from alice to carol, names %#v; want %#v, alice once", logins, want)
	}
}

// An issue nobody holds is not an issue whose questions sit in nobody's Inbox: they reach the
// default assignee of its project, the chain's last step (askedOfPersonExpression). A write
// that gives such an issue an assignee takes those rows out of that person's list, so the event
// names them beside the new assignee; naming only the new one would leave the default's open
// Inbox holding a row the server no longer gives them.
func TestAssigningAnIssueNobodyHeldNamesTheProjectDefault(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateAssigneeProject(t, handler)
	unowned := apitest.UnassignIssue(t, handler, createSharedTokenIssue(t, handler, map[string]any{
		"project": "CORE", "title": "Nobody's",
	}).Key)
	apitest.ExpectAssignee(t, unowned.Assignee, "")
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+unowned.Key,
		map[string]any{"assignee": "bob"}, "bob"); response.Code != http.StatusOK {
		t.Fatalf("hand the issue to bob: status=%d body=%s", response.Code, response.Body.String())
	}
	assigned := apitest.NewestEventPayload[apitest.IssueEventFields](t, database, "issue.updated", unowned.Key)
	if want := []string{"alice", "bob"}; !slices.Equal(assigned.ThreadLogins, want) {
		t.Fatalf("the write's thread_logins = %#v, want %#v: the project's default loses the issue's questions and bob gains them",
			assigned.ThreadLogins, want)
	}
}

// A summary carries the assignee, including null for an issue nobody holds.
func TestListIssuesSummariesCarryAssignee(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAssigneeProject(t, handler)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Listed",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
	}
	apitest.UnassignIssue(t, handler, createSharedTokenIssue(t, handler, map[string]any{
		"project": "CORE", "title": "Nobody's",
	}).Key)
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CORE", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list issues: status=%d body=%s", listed.Code, listed.Body.String())
	}
	summaries := apitest.DecodeBody[[]struct {
		Title    string  `json:"title"`
		Assignee *string `json:"assignee"`
	}](t, listed)
	byTitle := map[string]*string{}
	for _, summary := range summaries {
		byTitle[summary.Title] = summary.Assignee
	}
	apitest.ExpectAssignee(t, byTitle["Listed"], "alice")
	if _, present := byTitle["Nobody's"]; !present {
		t.Fatalf("unassigned issue missing from listing: %#v", summaries)
	}
	apitest.ExpectAssignee(t, byTitle["Nobody's"], "")
}

// GET /users is the picker's option list: everyone who has signed in (`people`), sorted. It belongs
// to no project, so every credential reads it on both versions and reads the same list: a person's
// browser, the deployment's shared token, a personal token holding no scope and one holding the
// person scope.
func TestListUsersAnswersEveryCredential(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	unscoped := testserver.PersonalTokenHolding(t, database)
	personScoped := testserver.PersonalTokenHolding(t, database, model.ScopePerson)
	readers := []struct {
		name string
		read func(target string) *httptest.ResponseRecorder
	}{
		{"a person's browser", func(target string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		}},
		{"the shared token", func(target string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, handler, http.MethodGet, target, nil, "agent-token")
		}},
		{"a personal token holding no scope", func(target string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, handler, http.MethodGet, target, nil, unscoped)
		}},
		{"a personal token holding the person scope", func(target string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, handler, http.MethodGet, target, nil, personScoped)
		}},
	}
	for _, reader := range readers {
		v1 := reader.read("/api/v1/users")
		if v1.Code != http.StatusOK {
			t.Fatalf("%s lists users on /api/v1: status=%d body=%s, want 200", reader.name, v1.Code, v1.Body.String())
		}
		users := apitest.DecodeBody[access.ListUsersResponseForTest](t, v1).Users
		if len(users) != 2 || users[0].Login != "alice" || users[1].Login != "bob" {
			t.Fatalf("%s lists users on /api/v1: %#v, want alice then bob", reader.name, users)
		}
		v2 := reader.read("/api/v2/users")
		if v2.Code != http.StatusOK {
			t.Fatalf("%s lists users on /api/v2: status=%d body=%s, want 200", reader.name, v2.Code, v2.Body.String())
		}
		if got := apitest.DecodeBody[core.PageForTest[access.DispatchUserForTest]](t, v2).Items; !slices.Equal(got, users) {
			t.Fatalf("%s lists users on /api/v2: %#v, want the /api/v1 list %#v", reader.name, got, users)
		}
	}
}

// With nobody in `people`, GET /users is an empty list, never null: the picker maps over it.
func TestListUsersAnswersAnEmptyListWhenNobodyHasSignedIn(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	testcleanup.Add(t, api.Register(mux, t.Context(), core.Deps{
		Store:    storetest.Open(t),
		Identity: identity.HeaderIdentity{People: apitest.UnrecordedPeople{}},
	}).Wait)
	response := apitest.DispatchRequest(t, mux, http.MethodGet, "/api/v2/users", nil, "alice")
	if response.Code != http.StatusOK || string(apitest.DecodeBody[map[string]json.RawMessage](t, response)["items"]) != "[]" {
		t.Fatalf("list users with nobody signed in: status=%d body=%s", response.Code, response.Body.String())
	}
}

// GET /me tells a caller who the server takes it for: a human by lowercase email, whatever casing
// the identity header carried, a personal token by its owner, the shared token by a null person.
func TestWhoamiNamesHumanPersonalTokenOwnerAndSharedToken(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	type whoami struct {
		Kind   string  `json:"kind"`
		Person *string `json:"person"`
	}
	human := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me", nil, "Alice")
	if human.Code != http.StatusOK {
		t.Fatalf("human whoami: status=%d body=%s", human.Code, human.Body.String())
	}
	if got := apitest.DecodeBody[whoami](t, human); got.Kind != "user" || got.Person == nil || *got.Person != "alice" {
		t.Fatalf("human whoami = %#v", got)
	}
	minted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]string{"name": "planner"}, "Bob")
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint token: status=%d body=%s", minted.Code, minted.Body.String())
	}
	personal := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token)
	if personal.Code != http.StatusOK {
		t.Fatalf("personal whoami: status=%d body=%s", personal.Code, personal.Body.String())
	}
	if got := apitest.DecodeBody[whoami](t, personal); got.Kind != "agent" || got.Person == nil || *got.Person != "bob" {
		t.Fatalf("personal-token whoami = %#v, want agent owned by bob", got)
	}
	shared := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, "agent-token")
	if shared.Code != http.StatusOK {
		t.Fatalf("shared whoami: status=%d body=%s", shared.Code, shared.Body.String())
	}
	if got := apitest.DecodeBody[whoami](t, shared); got.Kind != "agent" || got.Person != nil {
		t.Fatalf("shared-token whoami = %#v, want agent with null person", got)
	}
	if anonymous := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, "wrong"); anonymous.Code != http.StatusUnauthorized {
		t.Fatalf("unknown bearer whoami: status=%d body=%s", anonymous.Code, anonymous.Body.String())
	}
}

// GET /me answers every caller the OAuth scopes its own credential holds, which is what
// decides the routes it may call (the caller gate, GateCallerRule): every scope of a person's own
// credential for a person at a browser, p0 among them, the set its own row names for a personal
// token, p0 where its maker gave it, none at all for the two credentials a deployment configures
// rather than a person, and legion-status alone for a Legion daemon's own broker token, whose
// broker granted it. Of the broker tokens only a Dispatch sign-in's holds p0, where its person
// ticked it, which consented_token_test.go answers; no shared token or service-account token
// holds it. A named broker token that names a person and no project holds none, even when its
// answer holds legion-status: Dispatch reads that scope only on a token scoped to one project. A
// credential holding none is answered an empty array and never null, so a reader need not tell "this
// credential holds no scope" from "this build does not say". A personal token holding the person
// scope is still kind `agent`, since the kind names the credential and person names the person
// it acts for. Only an access token the secrets broker issued is answered a project_scope, its
// own: the two broker rows answer named, and every other row answers none, which the dispatch
// command reads as the credential carrying none. The server reads broker tokens through a stub
// broker (newBrokerTokenRigOn), so one server answers every row.
func TestWhoamiAnswersTheScopesEachCredentialHolds(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})
	handler, database := rig.Handler, rig.Database
	for _, test := range []struct {
		name         string
		call         func() *httptest.ResponseRecorder
		kind         string
		scopes       []string
		projectScope string
	}{
		{
			name: "a person signed in at a browser",
			call: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me", nil, "alice")
			},
			kind:   "user",
			scopes: []string{model.ScopePerson, model.ScopeApprove, model.ScopeP0, model.ScopeSettings, model.ScopeIssueCreate},
		},
		{
			name: "a personal token holding both scopes",
			call: func() *httptest.ResponseRecorder {
				token := testserver.PersonalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove)
				return apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, token)
			},
			kind:   "agent",
			scopes: []string{model.ScopePerson, model.ScopeApprove},
		},
		{
			name: "a personal token holding the person scope alone",
			call: func() *httptest.ResponseRecorder {
				token := testserver.PersonalTokenHolding(t, database, model.ScopePerson)
				return apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, token)
			},
			kind:   "agent",
			scopes: []string{model.ScopePerson},
		},
		{
			name: "a personal token holding p0 alone",
			call: func() *httptest.ResponseRecorder {
				token := testserver.PersonalTokenHolding(t, database, model.ScopeP0)
				return apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, token)
			},
			kind:   "agent",
			scopes: []string{model.ScopeP0},
		},
		{
			name: "a personal token holding settings alone",
			call: func() *httptest.ResponseRecorder {
				token := testserver.PersonalTokenHolding(t, database, model.ScopeSettings)
				return apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, token)
			},
			kind:   "agent",
			scopes: []string{model.ScopeSettings},
		},
		{
			name: "a personal token holding issue-create alone",
			call: func() *httptest.ResponseRecorder {
				token := testserver.PersonalTokenHolding(t, database, model.ScopeIssueCreate)
				return apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, token)
			},
			kind:   "agent",
			scopes: []string{model.ScopeIssueCreate},
		},
		{
			name: "a personal token holding person, approve and p0",
			call: func() *httptest.ResponseRecorder {
				token := testserver.PersonalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove, model.ScopeP0)
				return apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, token)
			},
			kind:   "agent",
			scopes: []string{model.ScopePerson, model.ScopeApprove, model.ScopeP0},
		},
		{
			name: "the deployment's shared token",
			call: func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, "agent-token")
			},
			kind:   "agent",
			scopes: []string{},
		},
		{
			name: "a verified service-account token",
			call: func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, issuer.MintMethod(t, apitest.ServiceTokenAudience))
			},
			kind:   "agent",
			scopes: []string{},
		},
		{
			name: "a Legion daemon's own broker token, named, whose broker granted legion-status",
			call: func() *httptest.ResponseRecorder {
				caller := testserver.NewBrokerCaller(t)
				rig.Broker.Says("the-daemon-token", testserver.LiveDaemonToken(caller.Jkt))
				return rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", "the-daemon-token", nil))
			},
			kind:         "agent",
			scopes:       []string{"legion-status"},
			projectScope: ciphertoken.ProjectScopeNamed,
		},
		{
			name: "a named broker token whose answer holds legion-status and names a person and no project",
			call: func() *httptest.ResponseRecorder {
				caller := testserver.NewBrokerCaller(t)
				token := testserver.LiveDaemonToken(caller.Jkt)
				token.Projects = nil
				rig.Broker.Says("the-projectless-token", token)
				return rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", "the-projectless-token", nil))
			},
			kind:         "agent",
			scopes:       []string{},
			projectScope: ciphertoken.ProjectScopeNamed,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := test.call()
			if response.Code != http.StatusOK {
				t.Fatalf("whoami as %s: status=%d body=%s", test.name, response.Code, response.Body.String())
			}
			got := apitest.DecodeBody[struct {
				Kind         string    `json:"kind"`
				Scopes       *[]string `json:"scopes"`
				ProjectScope *string   `json:"project_scope"`
			}](t, response)
			if got.Kind != test.kind {
				t.Fatalf("whoami as %s = kind %q, want %q: %s", test.name, got.Kind, test.kind, response.Body.String())
			}
			if got.Scopes == nil {
				t.Fatalf("whoami as %s answered no scopes array: %s", test.name, response.Body.String())
			}
			if !slices.Equal(*got.Scopes, test.scopes) {
				t.Fatalf("whoami as %s = scopes %v, want %v", test.name, *got.Scopes, test.scopes)
			}
			switch {
			case test.projectScope == "" && got.ProjectScope != nil:
				t.Fatalf("whoami as %s = project_scope %q, want none: only a broker-issued token carries one: %s", test.name, *got.ProjectScope, response.Body.String())
			case test.projectScope != "" && (got.ProjectScope == nil || *got.ProjectScope != test.projectScope):
				t.Fatalf("whoami as %s = project_scope %v, want %q: %s", test.name, got.ProjectScope, test.projectScope, response.Body.String())
			}
		})
	}
}

// GET /me names read among the scopes of every read-only credential, read off the
// credential's read-only mark and never stored among the scopes it holds, and answers the cut it
// reads at, null for none: the read entry's token, a token narrowed from each kind of trade the
// broker narrows (the golden file the broker's own test holds its narrowed answers to), and among
// them the machine login's narrowed token with a cut, and a read-only personal token of each set
// such a token may hold (readOnlyPersonalTokens). A read-person token that names its person, and a
// personal token holding person beside read, are told person beside read, and no read-only token
// is told approve. No read-only token is told that a person must sign in (sign_in_required
// false), though several name a service and no person as a machine nobody signed in on does: no
// sign-in lets a read-only token write. The control is a token that writes, told neither read nor
// a cut.
//
// Each token is sent through the mounted handler, as a client sends it: the read-only gate lets
// every read-only token through to GET /me, a token that carries a cut included, and the request
// resolves its token once (DecideBrokerToken), so the sign-in decision whoami answers reads the
// same caller its scopes and cut are read from. A handler called with no such request would
// resolve the token a second time on a spent proof and read no caller there at all.
func TestWhoamiNamesReadAndTheCutOfEveryReadOnlyToken(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const session = "ses_narrowed"
	answers := ciphertokentest.NarrowedAnswers(t, caller.Jkt, session, time.Now().Add(time.Hour).Unix())
	read := []string{model.ScopeRead}
	personAndRead := []string{model.ScopePerson, model.ScopeRead}
	wantScopes := map[string][]string{
		"pod-entry":                     read,
		"pod-entry-no-person":           read,
		"read-entry":                    read,
		"workflow-entry":                read,
		"google-identity-no-person":     read,
		"google-identity-with-a-person": read,
		"person-sign-in":                personAndRead,
		"machine-login":                 personAndRead,
		"machine-login-with-a-cut":      personAndRead,
	}
	if kinds := slices.Sorted(maps.Keys(answers)); !slices.Equal(kinds, slices.Sorted(maps.Keys(wantScopes))) {
		t.Fatalf("the golden file answers for %v, and this test names the scopes of %v", kinds, slices.Sorted(maps.Keys(wantScopes)))
	}
	type row struct {
		name   string
		answer ciphertoken.Introspection
		bearer string
		scopes []string
		cut    string
	}
	rows := []row{
		{name: "the read entry's token", answer: apitest.ReadOnlyToken(caller.Jkt), scopes: read},
		{name: "a token that writes", answer: apitest.LiveNamedToken(caller.Jkt), scopes: []string{}},
	}
	for _, kind := range slices.Sorted(maps.Keys(answers)) {
		rows = append(rows, row{name: "a token narrowed from a " + kind, answer: answers[kind], scopes: wantScopes[kind], cut: answers[kind].AsOf})
	}
	if !slices.ContainsFunc(rows, func(r row) bool { return r.cut != "" }) {
		t.Fatal("no row names a cut, and one must")
	}
	for index, personal := range testserver.ReadOnlyPersonalTokens(t, rig) {
		rows = append(rows, row{name: personal.Name, bearer: personal.Token, scopes: apitest.ReadOnlyPersonalTokenSets[index].Whoami})
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			request := apitest.BrokerRequest(t, http.MethodGet, "/api/v2/me", nil, "Bearer "+row.bearer, "")
			if row.bearer == "" {
				token := "a-token-of-" + strings.ReplaceAll(row.name, " ", "-")
				rig.Broker.Says(token, row.answer)
				request = caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil)
			}
			response := rig.Serve(request)
			if response.Code != http.StatusOK {
				t.Fatalf("whoami: status=%d body=%s", response.Code, response.Body.String())
			}
			var members map[string]json.RawMessage
			if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil {
				t.Fatalf("decode whoami: %v: %s", err, response.Body.String())
			}
			var got struct {
				Kind   string    `json:"kind"`
				Scopes *[]string `json:"scopes"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode whoami: %v: %s", err, response.Body.String())
			}
			if got.Kind != "agent" || got.Scopes == nil || !slices.Equal(*got.Scopes, row.scopes) {
				t.Fatalf("whoami = %s, want kind agent and scopes %v", response.Body.String(), row.scopes)
			}
			wantCut := "null"
			if row.cut != "" {
				wantCut = `"` + row.cut + `"`
			}
			if answered, present := members["cut"]; !present || string(answered) != wantCut {
				t.Fatalf("whoami cut = %s (present %v), want %s: %s", answered, present, wantCut, response.Body.String())
			}
			if answered, present := members["sign_in_required"]; !present || string(answered) != "false" {
				t.Fatalf("whoami sign_in_required = %s (present %v), want false: %s", answered, present, response.Body.String())
			}
		})
	}
}

func createSharedTokenIssue(t *testing.T, handler http.Handler, body map[string]any) apitest.AssigneeIssue {
	t.Helper()
	body["actor"] = apitest.SessionActor()
	response := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "agent-token")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue %v: status=%d body=%s", body["title"], response.Code, response.Body.String())
	}
	return apitest.DecodeBody[apitest.AssigneeIssue](t, response)
}

// Every earlier step of the chain wins over the project's default, in order, and a create that
// sends a null assignee names nobody, so it reaches the default as one that sends none does.
func TestProjectDefaultAssigneeYieldsToEveryEarlierChainStep(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAssigneeProject(t, handler)
	apitest.PutDefaultAssignee(t, handler, "CORE", "bob")

	explicit := createSharedTokenIssue(t, handler, map[string]any{
		"project": "CORE", "title": "Naming someone wins", "assignee": "alice",
	})
	apitest.ExpectAssignee(t, explicit.Assignee, "alice")

	byHuman := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Filing it yourself",
	}, "alice")
	if byHuman.Code != http.StatusCreated {
		t.Fatalf("create as human: status=%d body=%s", byHuman.Code, byHuman.Body.String())
	}
	apitest.ExpectAssignee(t, apitest.DecodeBody[apitest.AssigneeIssue](t, byHuman).Assignee, "alice")

	parent := createSharedTokenIssue(t, handler, map[string]any{
		"project": "CORE", "title": "A parent with somebody", "assignee": "alice",
	})
	child := createSharedTokenIssue(t, handler, map[string]any{
		"project": "CORE", "title": "Inheriting from above", "parent": parent.Key,
	})
	apitest.ExpectAssignee(t, child.Assignee, "alice")

	nobody := createSharedTokenIssue(t, handler, map[string]any{
		"project": "CORE", "title": "Nobody at all", "assignee": nil,
	})
	apitest.ExpectAssignee(t, nobody.Assignee, "bob")
}

func TestWhoamiReportsTheProjectsVisibleToTheCredential(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	rig.MakePrivate(t)
	for _, row := range []struct {
		token string
		want  []string
	}{
		{apitest.ScopedToken, []string{apitest.BrokerTestProject}},
		{apitest.NamingToken, []string{apitest.BrokerTestProject, apitest.PrivateTestProject}},
	} {
		response := rig.Send(t, row.token, http.MethodGet, "/api/v1/whoami", nil)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", row.token, response.Code, response.Body)
		}
		got := apitest.DecodeBody[struct {
			Kind            string   `json:"kind"`
			Owner           string   `json:"owner"`
			VisibleProjects []string `json:"visible_projects"`
		}](t, response)
		if got.Kind != "agent" || got.Owner != apitest.BrokerTestPerson {
			t.Fatalf("%s: wrong principal %+v", row.token, got)
		}
		if !slices.Equal(got.VisibleProjects, row.want) {
			t.Errorf("%s: visible_projects=%v, want %v", row.token, got.VisibleProjects, row.want)
		}
	}
}

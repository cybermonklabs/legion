//go:build testhooks

package projects_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model/payloadcases"
)

const defaultAssigneesPath = "/api/v2/projects?include=default_assignee"

func listedDefaultAssignees(t *testing.T, response *httptest.ResponseRecorder) []apitest.ProjectDefaultAssigneeRow {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("list defaults: status=%d body=%s", response.Code, response.Body.String())
	}
	var rows []apitest.ProjectDefaultAssigneeRow
	for _, project := range apitest.DecodeBody[core.PageForTest[struct {
		Key             string `json:"key"`
		DefaultAssignee string `json:"default_assignee"`
	}]](t, response).Items {
		rows = append(rows, apitest.ProjectDefaultAssigneeRow{Project: project.Key, Assignee: project.DefaultAssignee})
	}
	return rows
}

// A patch sets and changes a project's default, answering it each time, and refuses to clear it: a
// project always names the person its unowned work lands on.
// If this test fails because it is brittle, delete it.
func TestPutProjectDefaultAssigneeSetsChangesAndRefusesClearing(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateDefaultAssigneeProject(t, handler, "CORE", "Core")

	set := apitest.PutDefaultAssignee(t, handler, "CORE", " Bob ")
	if set.Project != "CORE" || set.Assignee != "bob" {
		t.Fatalf("set = %#v, want CORE/bob", set)
	}
	changed := apitest.PutDefaultAssignee(t, handler, "CORE", "Alice")
	if changed.Assignee != "alice" {
		t.Fatalf("changed = %#v, want alice", changed)
	}
	cleared := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/CORE",
		map[string]any{"default_assignee": ""}, "alice")
	if cleared.Code != http.StatusBadRequest || !strings.Contains(cleared.Body.String(), `"code":"INVALID_PROJECT"`) {
		t.Fatalf("clearing the default: status=%d body=%s, want 400 INVALID_PROJECT", cleared.Code, cleared.Body.String())
	}
	var stored string
	if err := database.Pool.QueryRow(context.Background(),
		`select default_assignee from projects where key = 'CORE'`).Scan(&stored); err != nil {
		t.Fatalf("read stored default: %v", err)
	}
	if stored != "alice" {
		t.Fatalf("stored default = %q, want alice: a refused clear stores nothing", stored)
	}
}

// An unknown project is a 404, and a login nobody has signed in as is refused before anything is
// stored.
// If this test fails because it is brittle, delete it.
func TestPutProjectDefaultAssigneeRefusesUnknownProjectAndLogin(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateDefaultAssigneeProject(t, handler, "CORE", "Core")

	missing := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/NOPE",
		map[string]any{"default_assignee": "bob"}, "alice")
	if missing.Code != http.StatusNotFound || !strings.Contains(missing.Body.String(), `"code":"PROJECT_NOT_FOUND"`) {
		t.Fatalf("unknown project: status=%d body=%s", missing.Code, missing.Body.String())
	}
	unlisted := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/CORE",
		map[string]any{"default_assignee": "mallory"}, "alice")
	if unlisted.Code != http.StatusBadRequest || !strings.Contains(unlisted.Body.String(), `"code":"ASSIGNEE_NOT_ALLOWED"`) {
		t.Fatalf("unlisted login: status=%d body=%s", unlisted.Code, unlisted.Body.String())
	}
	defaults := listedDefaultAssignees(t, apitest.DispatchRequest(t, handler, http.MethodGet, defaultAssigneesPath, nil, "alice"))
	if len(defaults) != 1 || defaults[0].Project != "CORE" || defaults[0].Assignee != "alice" {
		t.Fatalf("a refused patch stored something: %#v, want CORE still defaulting to the person who created it", defaults)
	}
}

// A patch whose default_assignee is null names no assignee and leaves the stored one as it is, also
// where the patch writes another member: a project always names the person its unowned work lands on.
func TestAPatchWithANullDefaultAssigneeKeepsTheStoredOne(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateDefaultAssigneeProject(t, handler, "CORE", "Core")
	apitest.PutDefaultAssignee(t, handler, "CORE", "bob")

	patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/CORE",
		map[string]any{"default_assignee": nil, "proven_sessions": true}, "alice")
	if patched.Code != http.StatusOK || !strings.Contains(patched.Body.String(), `"proven_sessions":true`) {
		t.Fatalf("a patch with a null default_assignee: status=%d body=%s, want 200 with proven_sessions on", patched.Code, patched.Body.String())
	}
	defaults := listedDefaultAssignees(t, apitest.DispatchRequest(t, handler, http.MethodGet, defaultAssigneesPath, nil, "alice"))
	if len(defaults) != 1 || defaults[0].Project != "CORE" || defaults[0].Assignee != "bob" {
		t.Fatalf("a patch with a null default_assignee changed the stored default: %#v, want CORE/bob", defaults)
	}
}

// The project list with include=default_assignee answers every project with the person it defaults
// to, by key — every project names one, the person who created it until somebody moves it — and an
// empty list, never null, where there is no project at all.
// If this test fails because it is brittle, delete it.
func TestListProjectDefaultAssigneesOrdersByProjectKey(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)

	empty := apitest.DispatchRequest(t, handler, http.MethodGet, defaultAssigneesPath, nil, "alice")
	if empty.Code != http.StatusOK || string(apitest.DecodeBody[map[string]json.RawMessage](t, empty)["items"]) != "[]" {
		t.Fatalf("list with no project: status=%d body=%s", empty.Code, empty.Body.String())
	}

	apitest.CreateDefaultAssigneeProject(t, handler, "OPS", "Ops")
	apitest.CreateDefaultAssigneeProject(t, handler, "CORE", "Core")
	apitest.CreateDefaultAssigneeProject(t, handler, "WEB", "Web")
	apitest.PutDefaultAssignee(t, handler, "OPS", "bob")

	defaults := listedDefaultAssignees(t, apitest.DispatchRequest(t, handler, http.MethodGet, defaultAssigneesPath, nil, "alice"))
	want := []apitest.ProjectDefaultAssigneeRow{{Project: "CORE", Assignee: "alice"}, {Project: "OPS", Assignee: "bob"}, {Project: "WEB", Assignee: "alice"}}
	if !slices.Equal(defaults, want) {
		t.Fatalf("defaults = %#v, want %#v", defaults, want)
	}
}

// Reading the defaults needs the person scope and moving one needs the settings scope: a
// credential the deployment configured holds neither and is turned away from both, a person's own
// token holding person alone reads the defaults and is refused the move, and one holding settings
// beside it moves the default as the person's browser does.
func TestProjectDefaultAssigneeReadNeedsPersonAndWriteNeedsSettings(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateDefaultAssigneeProject(t, handler, "CORE", "Core")

	listed := apitest.AgentRequest(t, handler, http.MethodGet, defaultAssigneesPath, nil, "agent-token")
	if listed.Code != http.StatusForbidden || !strings.Contains(listed.Body.String(), `"code":"`+apicode.OAuthScopeRequired.Name()+`"`) {
		t.Fatalf("the shared token lists defaults: status=%d body=%s, want 403 %s", listed.Code, listed.Body.String(), apicode.OAuthScopeRequired.Name())
	}
	put := apitest.AgentRequest(t, handler, http.MethodPatch, "/api/v2/projects/CORE",
		map[string]any{"default_assignee": "bob", "actor": apitest.SessionActor()}, "agent-token")
	if put.Code != http.StatusForbidden || !strings.Contains(put.Body.String(), `"code":"`+apicode.OAuthScopeRequired.Name()+`"`) {
		t.Fatalf("the shared token sets a default: status=%d body=%s, want 403 %s", put.Code, put.Body.String(), apicode.OAuthScopeRequired.Name())
	}

	token := testserver.PersonalTokenHolding(t, database, model.ScopePerson)
	if refused := apitest.AgentRequest(t, handler, http.MethodPatch, "/api/v2/projects/CORE",
		map[string]any{"default_assignee": "bob"}, token); refused.Code != http.StatusForbidden ||
		refused.Header().Get("WWW-Authenticate") != core.InsufficientScopeChallengeForTest(model.ScopeSettings) {
		t.Fatalf("a person-scoped token sets a default: status=%d body=%s, want 403 naming settings", refused.Code, refused.Body.String())
	}
	writer := testserver.PersonalTokenHolding(t, database, model.ScopePerson, model.ScopeSettings)
	if own := apitest.AgentRequest(t, handler, http.MethodPatch, "/api/v2/projects/CORE",
		map[string]any{"default_assignee": "bob"}, writer); own.Code != http.StatusOK {
		t.Fatalf("a person's own token holding settings sets a default: status=%d body=%s", own.Code, own.Body.String())
	}
	if rows := listedDefaultAssignees(t, apitest.AgentRequest(t, handler, http.MethodGet, defaultAssigneesPath, nil, token)); len(rows) != 1 || rows[0].Project != "CORE" ||
		rows[0].Assignee != "bob" {
		t.Fatalf("a person's own token read %#v, want CORE defaulting to bob", rows)
	}
}

// A write of the default appends one quiet event on the project: settings, retained and streamed,
// waking nobody.
func TestPutProjectDefaultAssigneeAppendsAQuietEvent(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateDefaultAssigneeProject(t, handler, "CORE", "Core")
	apitest.PutDefaultAssignee(t, handler, "CORE", "bob")

	var project, assignee string
	var notify bool
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(project_key, ''), payload->>'assignee', notify from events
		where type = 'settings.project_default_assignee.updated' order by id desc limit 1
	`).Scan(&project, &assignee, &notify); err != nil {
		t.Fatalf("read default assignee event: %v", err)
	}
	if project != "CORE" || assignee != "bob" || notify {
		t.Fatalf("event = project %q assignee %q notify %t, want CORE/bob and quiet", project, assignee, notify)
	}
}

// The event names both people the move carried rows between: the default the project named
// before the write and the one it names after it, sorted and each named once, as a hand-on
// names its pair (api/ask_asked_of.go). A question without an explicit recipient on an unassigned
// issue follows the project's default, so this write moves it between Inboxes, and a
// reader who refreshes only the new default's list leaves the old one holding rows the server
// no longer gives them. A write naming the person the project already defaults to moves nobody
// and says so, as the one login it names once.
func TestPutProjectDefaultAssigneeNamesTheMovedLogins(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateDefaultAssigneeProject(t, handler, "CORE", "Core")

	namedLogins := func(t *testing.T) []string {
		t.Helper()
		var logins []string
		if err := database.Pool.QueryRow(context.Background(), `
			select payload->'thread_logins' from events
			where type = 'settings.project_default_assignee.updated' order by id desc limit 1
		`).Scan(&logins); err != nil {
			t.Fatalf("read the event's thread_logins: %v", err)
		}
		return logins
	}

	putBob := func(t *testing.T) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/CORE/default-assignee",
			map[string]any{"assignee": "bob"}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("put default assignee bob: status=%d body=%s", response.Code, response.Body.String())
		}
		if answer := apitest.DecodeBody[access.ProjectDefaultAssigneeForTest](t, response); answer.Project != "CORE" || answer.Assignee != "bob" {
			t.Fatalf("the put answered %#v, want CORE/bob", answer)
		}
	}

	putBob(t)
	if want := []string{"alice", "bob"}; !slices.Equal(namedLogins(t), want) {
		t.Fatalf("the move's thread_logins = %#v, want %#v", namedLogins(t), want)
	}
	payloadcases.RequireNewest(t, database.Pool, apitest.RecordedPayloads+"settings.project_default_assignee.updated-writer.json", map[string]any{
		"project": "CORE", "assignee": "bob", "thread_logins": []string{"alice", "bob"},
	})
	putBob(t)
	if want := []string{"bob"}; !slices.Equal(namedLogins(t), want) {
		t.Fatalf("a write naming the person already named has thread_logins %#v, want %#v",
			namedLogins(t), want)
	}
}

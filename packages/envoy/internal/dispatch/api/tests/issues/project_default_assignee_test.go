//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The PUT sets and changes a project's default, answering {project, assignee} each time, and
// refuses to clear it: a project always names the person its unowned work lands on.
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
	cleared := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/CORE/default-assignee",
		map[string]any{"assignee": nil}, "alice")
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

	missing := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/NOPE/default-assignee",
		map[string]any{"assignee": "bob"}, "alice")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("unknown project: status=%d body=%s", missing.Code, missing.Body.String())
	}
	unlisted := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/CORE/default-assignee",
		map[string]any{"assignee": "mallory"}, "alice")
	if unlisted.Code != http.StatusBadRequest || !strings.Contains(unlisted.Body.String(), `"code":"ASSIGNEE_NOT_ALLOWED"`) {
		t.Fatalf("unlisted login: status=%d body=%s", unlisted.Code, unlisted.Body.String())
	}
	list := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/project-default-assignees", nil, "alice")
	defaults := apitest.DecodeBody[[]apitest.ProjectDefaultAssigneeRow](t, list)
	if len(defaults) != 1 || defaults[0].Project != "CORE" || defaults[0].Assignee != "alice" {
		t.Fatalf("a refused put stored something: %#v, want CORE still defaulting to the person who created it", defaults)
	}
}

// A body that names no assignee at all is refused and stores nothing, as a body whose assignee
// is null is: the contract's ProjectDefaultAssigneeInput requires the field, and a project
// always names the person its unowned work lands on, so neither a PUT of `{}` nor one of
// `{"assignee": null}` may wipe it.
func TestPutProjectDefaultAssigneeRefusesABodyWithoutAssignee(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateDefaultAssigneeProject(t, handler, "CORE", "Core")
	apitest.PutDefaultAssignee(t, handler, "CORE", "bob")

	absent := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/CORE/default-assignee",
		map[string]any{}, "alice")
	if absent.Code != http.StatusBadRequest {
		t.Fatalf("a body without assignee: status=%d body=%s, want 400", absent.Code, absent.Body.String())
	}
	list := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/project-default-assignees", nil, "alice")
	defaults := apitest.DecodeBody[[]apitest.ProjectDefaultAssigneeRow](t, list)
	if len(defaults) != 1 || defaults[0].Project != "CORE" || defaults[0].Assignee != "bob" {
		t.Fatalf("a refused put changed the stored default: %#v, want CORE/bob", defaults)
	}
}

// The list route answers every project with the person it defaults to, by key — every project
// names one, the person who created it until somebody moves it — and an empty list, never null,
// where there is no project at all.
// If this test fails because it is brittle, delete it.
func TestListProjectDefaultAssigneesOrdersByProjectKey(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)

	empty := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/project-default-assignees", nil, "alice")
	if empty.Code != http.StatusOK || strings.TrimSpace(empty.Body.String()) != "[]" {
		t.Fatalf("list with no project: status=%d body=%s", empty.Code, empty.Body.String())
	}

	apitest.CreateDefaultAssigneeProject(t, handler, "OPS", "Ops")
	apitest.CreateDefaultAssigneeProject(t, handler, "CORE", "Core")
	apitest.CreateDefaultAssigneeProject(t, handler, "WEB", "Web")
	apitest.PutDefaultAssignee(t, handler, "OPS", "bob")

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/project-default-assignees", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list defaults: status=%d body=%s", response.Code, response.Body.String())
	}
	defaults := apitest.DecodeBody[[]apitest.ProjectDefaultAssigneeRow](t, response)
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

	listed := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/settings/project-default-assignees", nil, "agent-token")
	if listed.Code != http.StatusForbidden || !strings.Contains(listed.Body.String(), `"code":"`+apicode.OAuthScopeRequired.V1Name()+`"`) {
		t.Fatalf("the shared token lists defaults: status=%d body=%s, want 403 %s", listed.Code, listed.Body.String(), apicode.OAuthScopeRequired.V1Name())
	}
	put := apitest.AgentRequest(t, handler, http.MethodPut, "/api/v1/projects/CORE/default-assignee",
		map[string]any{"assignee": "bob", "actor": apitest.SessionActor()}, "agent-token")
	if put.Code != http.StatusForbidden || !strings.Contains(put.Body.String(), `"code":"`+apicode.OAuthScopeRequired.V1Name()+`"`) {
		t.Fatalf("the shared token sets a default: status=%d body=%s, want 403 %s", put.Code, put.Body.String(), apicode.OAuthScopeRequired.V1Name())
	}

	token := testserver.PersonalTokenHolding(t, database, model.ScopePerson)
	if refused := apitest.AgentRequest(t, handler, http.MethodPut, "/api/v1/projects/CORE/default-assignee",
		map[string]any{"assignee": "bob"}, token); refused.Code != http.StatusForbidden ||
		refused.Header().Get("WWW-Authenticate") != core.InsufficientScopeChallengeForTest(model.ScopeSettings) {
		t.Fatalf("a person-scoped token sets a default: status=%d body=%s, want 403 naming settings", refused.Code, refused.Body.String())
	}
	writer := testserver.PersonalTokenHolding(t, database, model.ScopePerson, model.ScopeSettings)
	if own := apitest.AgentRequest(t, handler, http.MethodPut, "/api/v1/projects/CORE/default-assignee",
		map[string]any{"assignee": "bob"}, writer); own.Code != http.StatusOK {
		t.Fatalf("a person's own token holding settings sets a default: status=%d body=%s", own.Code, own.Body.String())
	}
	read := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/settings/project-default-assignees", nil, token)
	if read.Code != http.StatusOK {
		t.Fatalf("a person's own token lists defaults: status=%d body=%s", read.Code, read.Body.String())
	}
	if rows := apitest.DecodeBody[[]apitest.ProjectDefaultAssigneeRow](t, read); len(rows) != 1 || rows[0].Project != "CORE" ||
		rows[0].Assignee != "bob" {
		t.Fatalf("a person's own token read %#v, want CORE defaulting to bob", rows)
	}
}

// The PUT appends one quiet event on the project: settings, retained and streamed, waking nobody.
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
// no longer gives them. A PUT naming the person the project already defaults to moves nobody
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

	apitest.PutDefaultAssignee(t, handler, "CORE", "bob")
	if want := []string{"alice", "bob"}; !slices.Equal(namedLogins(t), want) {
		t.Fatalf("the move's thread_logins = %#v, want %#v", namedLogins(t), want)
	}
	apitest.PutDefaultAssignee(t, handler, "CORE", "bob")
	if want := []string{"bob"}; !slices.Equal(namedLogins(t), want) {
		t.Fatalf("a write naming the person already named has thread_logins %#v, want %#v",
			namedLogins(t), want)
	}
}

// A limited member reads the default assignee of a project only where they may know that person: as its owner, or from
// an item that they can read, such as an open ask that waits on them. A full member reads each default.
func TestProjectDefaultAssigneePrivacyForLimitedMembers(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	const (
		unknownDefault = "hidden.default@example.com"
		knownDefault   = "known.default@example.com"
		waitDefault    = "waiting.default@example.com"
	)
	for _, email := range []string{unknownDefault, knownDefault, waitDefault} {
		testserver.SeedMember(t, f.Database, f.Deps, email, string(model.MemberFull), "")
	}
	apitest.SeedExec(t, f.Database, "projects with distinct default assignees", `
		insert into projects (key, name, owner, default_assignee) values
			('DEFUNK', 'Unknown default', $1, $2),
			('DEFKNOWN', 'Known default', $3, $3),
			('DEFWAIT', 'Waiting default', $1, $4),
			('DEFPRIV', 'Private project', $1, $2)`,
		apitest.AccessOwner, unknownDefault, knownDefault, waitDefault)
	apitest.SeedExec(t, f.Database, "the projects' delivery-rank settings", `
		insert into project_rank_orders (project_key) select key from projects on conflict do nothing`)
	apitest.SeedExec(t, f.Database, "the limited member's projects", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		select key, 'person', $1::text, '{"kind":"user","id":"owner@example.com"}'::jsonb from projects where key <> 'DEFPRIV'`, apitest.AccessRestricted)
	issue := apitest.CreatedIssue(t, "file an unassigned issue in DEFWAIT", f.Send(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "DEFWAIT", "title": "Waits on the default", "unassigned": true}, apitest.AccessOwner))
	apitest.RequireTaken(t, "open an ask that waits on DEFWAIT's default", f.Send(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		map[string]any{"question": "Who handles this?"}, apitest.AccessOwner), http.StatusCreated)

	wantDefaults := func(what, login string, want map[string]string) {
		t.Helper()
		response := f.Send(t, http.MethodGet, "/api/v2/projects?include=default_assignee", nil, login)
		apitest.RequireTaken(t, what, response, http.StatusOK)
		got := map[string]string{}
		for _, project := range apitest.DecodeBody[core.PageForTest[api.ProjectV2ForTest]](t, response).Items {
			got[project.Key] = core.DerefForTest(project.DefaultAssignee)
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: default assignees %v, want %v: %s", what, got, want, response.Body)
		}
	}
	limited := map[string]string{"DEFUNK": "", "DEFKNOWN": knownDefault, "DEFWAIT": waitDefault}
	wantDefaults("every project public, as a limited member", apitest.AccessRestricted, limited)
	wantDefaults("every project public, as a full member", apitest.AccessFull,
		map[string]string{"DEFUNK": unknownDefault, "DEFKNOWN": knownDefault, "DEFWAIT": waitDefault, "DEFPRIV": unknownDefault})
	f.MakePrivate(t, "DEFPRIV")
	wantDefaults("DEFPRIV private, as a limited member", apitest.AccessRestricted, limited)
	wantDefaults("DEFPRIV private, as a full member", apitest.AccessFull,
		map[string]string{"DEFUNK": unknownDefault, "DEFKNOWN": knownDefault, "DEFWAIT": waitDefault})
}

// An unassigned issue's billing owner is its project's default assignee, so a limited member reads it only where they may
// know that person. An assignee is named on the issue itself, so everybody who reads the issue reads them here too.
func TestAnUnassignedIssuesBillingOwnerIsHiddenLikeTheProjectsDefault(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	const (
		unknownDefault = "hidden.default@example.com"
		knownDefault   = "known.default@example.com"
	)
	for _, email := range []string{unknownDefault, knownDefault} {
		testserver.SeedMember(t, f.Database, f.Deps, email, string(model.MemberFull), "")
	}
	apitest.SeedExec(t, f.Database, "projects with a default that the limited member may and may not know", `
		insert into projects (key, name, owner, default_assignee) values ('DEFUNK', 'Unknown default', $1, $2), ('DEFKNOWN', 'Known default', $3, $3)`,
		apitest.AccessOwner, unknownDefault, knownDefault)
	apitest.SeedExec(t, f.Database, "the projects' delivery-rank settings", `
		insert into project_rank_orders (project_key) select key from projects on conflict do nothing`)
	apitest.SeedExec(t, f.Database, "the limited member's projects", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		select key, 'person', $1::text, '{"kind":"user","id":"owner@example.com"}'::jsonb from projects`, apitest.AccessRestricted)
	file := func(project string, fields map[string]any) string {
		t.Helper()
		fields["project"], fields["title"] = project, "An issue of "+project
		return apitest.CreatedIssue(t, "file an issue in "+project, f.Send(t, http.MethodPost, "/api/v1/issues", fields, apitest.AccessOwner)).Key
	}
	first, second := file("DEFUNK", map[string]any{"unassigned": true}), file("DEFUNK", map[string]any{"unassigned": true})
	assigned := file("DEFUNK", map[string]any{"assignee": apitest.AccessOwner})
	known := file("DEFKNOWN", map[string]any{"unassigned": true})

	type listed struct {
		Key   string          `json:"key"`
		Owner json.RawMessage `json:"billing_owner_email"`
	}
	for _, query := range []string{"include=billing_owner_email", "include=billing_owner_email,steps", "changed_after=0&include=billing_owner_email"} {
		for login, unknown := range map[string]string{apitest.AccessFull: `"` + unknownDefault + `"`, apitest.AccessRestricted: "null"} {
			response := f.Send(t, http.MethodGet, "/api/v2/issues?"+query, nil, login)
			apitest.RequireTaken(t, query+" as "+login, response, http.StatusOK)
			got := map[string]string{}
			for _, issue := range apitest.DecodeBody[core.PageForTest[listed]](t, response).Items {
				got[issue.Key] = string(issue.Owner)
			}
			want := map[string]string{first: unknown, second: unknown, assigned: `"` + apitest.AccessOwner + `"`, known: `"` + knownDefault + `"`}
			if !maps.Equal(got, want) {
				t.Errorf("%s answers %s the billing owners %v, want %v", query, login, got, want)
			}
		}
	}
}

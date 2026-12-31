//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func listedDefaultRepository(t *testing.T, handler http.Handler, project string) (string, bool) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list projects: status=%d body=%s", response.Code, response.Body.String())
	}
	projects := apitest.DecodeBody[[]model.Project](t, response)
	at := slices.IndexFunc(projects, func(row model.Project) bool { return row.Key == project })
	if at < 0 {
		t.Fatalf("project %s is not in the list: %s", project, response.Body.String())
	}
	_, present := apitest.DecodeBody[[]map[string]json.RawMessage](t, response)[at]["default_repo"]
	return core.DerefForTest(projects[at].DefaultRepo), present
}

// A project's default repository is set, read back off the project list, written again with the
// same value, and cleared. The value is stored in the canonical form an issue's own repository
// takes. A change appends one project.updated that carries the project row, and a write of the
// value the row holds appends none. A project with no default carries no default_repo member, in
// the list and in the event alike.
// If this test fails because it is brittle, delete it.
func TestAProjectsDefaultRepositoryIsSetAndCleared(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "CORE", "BARE")

	if answer := testserver.SetDefaultRepository(t, handler, "CORE", "Acme/Widgets.git"); answer.Project != "CORE" ||
		answer.Repo == nil || *answer.Repo != "acme/widgets" {
		t.Fatalf("the set answered %+v, want CORE holding acme/widgets", answer)
	}
	if listed, present := listedDefaultRepository(t, handler, "CORE"); !present || listed != "acme/widgets" {
		t.Fatalf("CORE lists default_repo %s (present %v), want \"acme/widgets\"", listed, present)
	}
	if listed, present := listedDefaultRepository(t, handler, "BARE"); present {
		t.Fatalf("BARE lists default_repo %s, want no member for a project with no default", listed)
	}
	if updates := apitest.ProjectUpdates(t, database, "CORE"); updates != 1 {
		t.Fatalf("the set appended %d project events, want one", updates)
	}
	event := apitest.LastProjectUpdate(t, database, "CORE")
	if string(event["key"]) != `"CORE"` || string(event["default_repo"]) != `"acme/widgets"` {
		t.Fatalf("the project event carries %v, want CORE's row holding acme/widgets", event)
	}
	if _, present := event["gated_steps"]; !present {
		t.Fatalf("the project event carries %v, want the whole project row with its gated_steps", event)
	}
	apitest.RequireProjectUpdateRecorded(t, database, "CORE")

	if answer := testserver.SetDefaultRepository(t, handler, "CORE", "acme/widgets"); answer.Repo == nil || *answer.Repo != "acme/widgets" {
		t.Fatalf("the unchanged write answered %+v, want CORE still holding acme/widgets", answer)
	}
	if updates := apitest.ProjectUpdates(t, database, "CORE"); updates != 1 {
		t.Fatalf("an unchanged write left %d project events, want the one already there", updates)
	}

	if answer := testserver.SetDefaultRepository(t, handler, "CORE", nil); answer.Project != "CORE" || answer.Repo != nil {
		t.Fatalf("the clear answered %+v, want CORE holding no default", answer)
	}
	if listed, present := listedDefaultRepository(t, handler, "CORE"); present {
		t.Fatalf("CORE lists default_repo %s after the clear, want no member", listed)
	}
	if updates := apitest.ProjectUpdates(t, database, "CORE"); updates != 2 {
		t.Fatalf("the clear left %d project events, want two", updates)
	}
	if cleared, present := apitest.LastProjectUpdate(t, database, "CORE")["default_repo"]; present {
		t.Fatalf("the clear's project event carries default_repo %s, want no member", cleared)
	}
	testserver.SetDefaultRepository(t, handler, "CORE", nil)
	if updates := apitest.ProjectUpdates(t, database, "CORE"); updates != 2 {
		t.Fatalf("a second clear left %d project events, want the two already there", updates)
	}
	if updates := apitest.ProjectUpdates(t, database, "BARE"); updates != 0 {
		t.Fatalf("BARE holds %d project events, want none: no write named it", updates)
	}
}

// A body that names no repository, or names something GitHub could hold no repository at, is
// refused, and the project keeps the default it had. A body without repo is not
// read as a clear, so a malformed write cannot remove a default. An unknown project is 404.
func TestADefaultRepositoryThatIsNoRepositoryIsRefused(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "CORE")
	testserver.SetDefaultRepository(t, handler, "CORE", "acme/widgets")

	for name, body := range map[string]map[string]any{
		"a body without repo":   {},
		"a name with no owner":  {"repo": "acme"},
		"a name with two slash": {"repo": "a/b/c"},
		"a path out of a tree":  {"repo": "../x"},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/CORE/default-repository", body, "alice")
		refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, response)
		if response.Code != http.StatusBadRequest || refusal.Code != "INVALID_PROJECT" {
			t.Errorf("%s: status=%d body=%s, want 400 INVALID_PROJECT", name, response.Code, response.Body.String())
		}
	}
	if listed, present := listedDefaultRepository(t, handler, "CORE"); !present || listed != "acme/widgets" {
		t.Fatalf("CORE lists default_repo %s (present %v) after the refusals, want \"acme/widgets\"", listed, present)
	}
	if updates := apitest.ProjectUpdates(t, database, "CORE"); updates != 1 {
		t.Fatalf("the refusals left %d project events, want the set's one", updates)
	}

	unknown := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/NOPE/default-repository",
		map[string]any{"repo": "acme/widgets"}, "alice")
	if refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, unknown); unknown.Code != http.StatusNotFound || refusal.Code != "PROJECT_NOT_FOUND" {
		t.Fatalf("an unknown project: status=%d body=%s, want 404 PROJECT_NOT_FOUND", unknown.Code, unknown.Body.String())
	}
}

// The default belongs to the deployment and is a setting: a credential that names one project holds
// no settings scope and is refused it, though the path names that very project, and so is the
// credential the deployment configured. A person writes it, and so does a token holding the
// settings scope that names no project, recorded as the session its body names.
func TestTheDefaultRepositoryIsADeploymentWrite(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-that-may-not-move-a-projects-default-repository"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	path := "/api/v1/projects/" + apitest.BrokerTestProject + "/default-repository"

	for what, refused := range map[string]*httptest.ResponseRecorder{
		"a project-scoped token": rig.Serve(caller.Presenting(t, http.MethodPut, path, token, map[string]any{"repo": "acme/widgets"})),
		"the shared token": apitest.AgentRequest(t, rig.Handler, http.MethodPut, path,
			map[string]any{"repo": "acme/widgets", "actor": apitest.SessionActor()}, "agent-token"),
	} {
		refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, refused)
		if refused.Code != http.StatusForbidden || refusal.Code != apicode.OAuthScopeRequired.V1Name() ||
			refused.Header().Get("WWW-Authenticate") != core.InsufficientScopeChallengeForTest(model.ScopeSettings) {
			t.Fatalf("%s: status=%d body=%s, want 403 %s naming settings", what, refused.Code, refused.Body.String(), apicode.OAuthScopeRequired.V1Name())
		}
	}
	if listed, present := listedDefaultRepository(t, rig.Handler, apitest.BrokerTestProject); present {
		t.Fatalf("the refused writes left default_repo %s, want none", listed)
	}

	person := rig.AsPerson(t, http.MethodPut, path, map[string]any{"repo": "acme/widgets"})
	if person.Code != http.StatusOK {
		t.Fatalf("a person: status=%d body=%s, want 200", person.Code, person.Body.String())
	}
	if answer := apitest.DecodeBody[access.ProjectDefaultRepositoryForTest](t, person); answer.Repo == nil || *answer.Repo != "acme/widgets" {
		t.Fatalf("a person's write answered %+v, want acme/widgets", answer)
	}

	deployment := apitest.AgentRequest(t, rig.Handler, http.MethodPut, path,
		map[string]any{"repo": "acme/gadgets", "actor": apitest.SessionActor()}, testserver.PersonalTokenHolding(t, rig.Database, model.ScopeSettings))
	if deployment.Code != http.StatusOK {
		t.Fatalf("a settings-scoped token: status=%d body=%s, want 200", deployment.Code, deployment.Body.String())
	}
	if listed, _ := listedDefaultRepository(t, rig.Handler, apitest.BrokerTestProject); listed != "acme/gadgets" {
		t.Fatalf("after the deployment's write the project lists default_repo %s, want \"acme/gadgets\"", listed)
	}
	var actor string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select actor->>'id' from events where project_key = $1 and type = 'project.updated'
		order by id desc limit 1
	`, apitest.BrokerTestProject).Scan(&actor); err != nil {
		t.Fatalf("read the deployment write's event: %v", err)
	}
	if actor != apitest.SessionActor()["id"] {
		t.Fatalf("the deployment write's event names actor %q, want the session it named", actor)
	}
}

// An issue that names no repository, under no issue that names one, resolves to its project's
// default; an issue that names its own keeps it; and a child takes the repository of the issue
// above it before the default. The resolution reads the default as it stands, so a moved default
// moves every issue that takes it and no other, and a cleared one leaves them with none.
func TestAnIssueResolvesToItsProjectsDefaultRepository(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateTestProject(t, handler, "CORE")
	testserver.SetDefaultRepository(t, handler, "CORE", "acme/widgets")

	create := func(body map[string]any) string {
		t.Helper()
		body["project"] = "CORE"
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %v: status=%d body=%s", body["title"], response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response).Key
	}
	plain := create(map[string]any{"title": "Names no repository"})
	plainChild := create(map[string]any{"title": "Under one that names none", "parent": plain})
	owning := create(map[string]any{"title": "Names its own", "repo": "acme/gadgets"})
	owningChild := create(map[string]any{"title": "Under one that names its own", "parent": owning})

	resolved := func(key string) string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
		return repoName(apitest.DecodeBody[model.Issue](t, response).ResolvedRepo)
	}
	listed := func() map[string]string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CORE", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list CORE: status=%d body=%s", response.Code, response.Body.String())
		}
		answers := map[string]string{}
		for _, issue := range apitest.DecodeBody[[]displaymodel.IssueSummary](t, response) {
			answers[issue.Key] = repoName(issue.ResolvedRepo)
		}
		return answers
	}
	for _, step := range []struct {
		name    string
		repo    any
		answers map[string]string
	}{
		{"the default set", "acme/widgets", map[string]string{
			plain: "acme/widgets", plainChild: "acme/widgets", owning: "acme/gadgets", owningChild: "acme/gadgets",
		}},
		{"the default moved", "acme/tools", map[string]string{
			plain: "acme/tools", plainChild: "acme/tools", owning: "acme/gadgets", owningChild: "acme/gadgets",
		}},
		{"the default cleared", nil, map[string]string{
			plain: "none", plainChild: "none", owning: "acme/gadgets", owningChild: "acme/gadgets",
		}},
	} {
		testserver.SetDefaultRepository(t, handler, "CORE", step.repo)
		list := listed()
		for key, want := range step.answers {
			if got := resolved(key); got != want {
				t.Errorf("%s: %s reads resolved_repo %s, want %s", step.name, key, got, want)
			}
			if got := list[key]; got != want {
				t.Errorf("%s: %s lists resolved_repo %s, want %s", step.name, key, got, want)
			}
		}
	}
}

func repoName(repo *string) string {
	if repo == nil {
		return "none"
	}
	return *repo
}

// An issue read at a cut resolves its project's default repository without the repository mapping
// table. With the table dropped, a cut before migration 20261119000230's applied_at answers 200
// with resolved_repo null because the default is unknown there. A cut at the present time answers
// 200 with the project's present default.
func TestAnIssueReadAtACutResolvesNoDefaultWithTheMappingTableDropped(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := t.Context()
	apitest.CreateTestProject(t, handler, "RESY")
	testserver.SetDefaultRepository(t, handler, "RESY", "acme/widgets")
	if _, err := database.Pool.Exec(ctx, `
		insert into repo_projects (repo, project, is_default, created_by)
		values ('acme/mapped', 'RESY', true, '{"kind":"user","id":"alice"}'::jsonb)
	`); err != nil {
		t.Fatalf("insert RESY's mapping: %v", err)
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RESY", "title": "An issue with no repository of its own"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create RESY-1: status=%d body=%s", created.Code, created.Body.String())
	}

	var appliedAt time.Time
	if err := database.Pool.QueryRow(ctx, `
		update schema_migrations set applied_at = clock_timestamp() where version = 20261119000230 returning applied_at
	`).Scan(&appliedAt); err != nil {
		t.Fatalf("move the migration's applied_at: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `drop table repo_projects`); err != nil {
		t.Fatalf("drop repo_projects: %v", err)
	}

	for _, row := range []struct {
		name string
		cut  asof.Cut
		want *string
	}{
		{"before the migration", asof.CutAt(appliedAt.Add(-time.Microsecond)), nil},
		{"at the present time", apitest.DatabaseCut(t, database), new("acme/widgets")},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue, _ := readAsAlice[model.Issue](t, handler, testserver.WithAsOf(t, "/api/v1/issues/RESY-1", row.cut))
			if !core.StringPointersEqualForTest(issue.ResolvedRepo, row.want) {
				t.Errorf("RESY-1 resolved_repo = %s, want %s", repoName(issue.ResolvedRepo), repoName(row.want))
			}
		})
	}
}

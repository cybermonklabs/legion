//go:build testhooks

package requests_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apicore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func patchDefaultRepositoryV2(t *testing.T, handler http.Handler, project string, value any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.KeyedRequest(t, handler, http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"default_repository": value}, "alice", uuid.NewString())
}

func patchedDefaultRepository(t *testing.T, what string, response *httptest.ResponseRecorder) (string, bool) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s, want 200", what, response.Code, response.Body.String())
	}
	raw, present := apitest.DecodeBody[map[string]json.RawMessage](t, response)["default_repository"]
	return string(raw), present
}

// "owner/name" sets the default, in the canonical form an issue's own repository takes, and the
// project read and the PATCH's answer carry it as default_repository, never as /api/v1's
// default_repo; a project with none carries no member. The value the project holds already,
// in another spelling, changes nothing and appends no event, and a change appends one
// project.updated. null clears it, and a second null appends nothing. A patch that names other
// members and not default_repository leaves it as it stands. A change to a repository reads that
// repository from GitHub once, and no other patch reads one.
// If this test fails because it is brittle, delete it.
func TestV2PatchSetsAndClearsAProjectsDefaultRepository(t *testing.T) {
	t.Parallel()
	github := apitest.SpecSourceFake("acme/widgets", "acme/gadgets")
	var reads []string
	options := testserver.ArchitectureAppOptions(t, github)
	options.GithubAPIBase = githubtest.Server(t, githubtest.Spec{Handle: github.Handler(t).ServeHTTP, Record: func(r *http.Request) {
		if repository, _ := path.Match("/repos/*/*", r.URL.Path); repository {
			reads = append(reads, r.URL.Path)
		}
	}})
	handler, database, _ := testserver.NewTestServer(t, options)
	apitest.CreateTestProject(t, handler, "CORE", "BARE")
	requireReads := func(what string, want ...string) {
		t.Helper()
		if !slices.Equal(reads, want) {
			t.Fatalf("after %s GitHub was asked for the repositories %q, want %q", what, reads, want)
		}
	}

	if got, present := patchedDefaultRepository(t, "the set", patchDefaultRepositoryV2(t, handler, "CORE", "Acme/Widgets.git")); !present || got != `"acme/widgets"` {
		t.Fatalf("the set answered default_repository %s (present %v), want \"acme/widgets\"", got, present)
	}
	requireReads("the set", "/repos/acme/widgets")
	var recorded bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select from project_repository_ids where project = 'CORE' and repo = 'acme/widgets')
			and exists (select from repository_default_branches where repo = 'acme/widgets')
	`).Scan(&recorded); err != nil || !recorded {
		t.Fatalf("the set recorded what GitHub answers of its repository: %v, %v, want true", recorded, err)
	}
	core := testserver.V2ProjectMembers(t, handler, "CORE")
	if got := string(core["default_repository"]); got != `"acme/widgets"` {
		t.Fatalf("GET /api/v2/projects lists CORE's default_repository %s, want \"acme/widgets\": %v", got, core)
	}
	if _, present := core["default_repo"]; present {
		t.Fatalf("GET /api/v2/projects lists CORE with /api/v1's default_repo member: %v", core)
	}
	if got, present := testserver.V2ProjectMembers(t, handler, "BARE")["default_repository"]; present {
		t.Fatalf("GET /api/v2/projects lists BARE's default_repository %s, want no member for a project with none", got)
	}
	if updates := apitest.ProjectUpdates(t, database, "CORE"); updates != 1 {
		t.Fatalf("the set appended %d project events, want one", updates)
	}
	if event := apitest.LastProjectUpdate(t, database, "CORE"); string(event["default_repo"]) != `"acme/widgets"` {
		t.Fatalf("the set's project event carries %v, want CORE's row holding acme/widgets", event)
	}

	if got, _ := patchedDefaultRepository(t, "the same value again", patchDefaultRepositoryV2(t, handler, "CORE", "acme/widgets")); got != `"acme/widgets"` {
		t.Fatalf("the unchanged patch answered default_repository %s, want \"acme/widgets\"", got)
	}
	if updates := apitest.ProjectUpdates(t, database, "CORE"); updates != 1 {
		t.Fatalf("the same value again left %d project events, want the set's one", updates)
	}
	requireReads("the same value again", "/repos/acme/widgets")

	if got, present := patchedDefaultRepository(t, "the clear", patchDefaultRepositoryV2(t, handler, "CORE", nil)); present {
		t.Fatalf("the clear answered default_repository %s, want no member", got)
	}
	if got, present := testserver.V2ProjectMembers(t, handler, "CORE")["default_repository"]; present {
		t.Fatalf("GET /api/v2/projects lists CORE's default_repository %s after the clear, want no member", got)
	}
	if updates := apitest.ProjectUpdates(t, database, "CORE"); updates != 2 {
		t.Fatalf("the clear left %d project events, want two", updates)
	}
	patchedDefaultRepository(t, "a second clear", patchDefaultRepositoryV2(t, handler, "CORE", nil))
	if updates := apitest.ProjectUpdates(t, database, "CORE"); updates != 2 {
		t.Fatalf("a second clear left %d project events, want the two already there", updates)
	}
	requireReads("the clears", "/repos/acme/widgets")

	patchedDefaultRepository(t, "a set before a patch of the gated steps", patchDefaultRepositoryV2(t, handler, "CORE", "acme/gadgets"))
	requireReads("the change", "/repos/acme/widgets", "/repos/acme/gadgets")
	if got, _ := patchedDefaultRepository(t, "a patch of the gated steps alone", apitest.DispatchRequest(t, handler, http.MethodPatch,
		"/api/v2/projects/CORE", map[string]any{"gated_steps": []string{"spec"}}, "alice")); got != `"acme/gadgets"` {
		t.Fatalf("a patch of the gated steps alone answered default_repository %s, want \"acme/gadgets\" as it stood", got)
	}
	requireReads("a patch of the gated steps alone", "/repos/acme/widgets", "/repos/acme/gadgets")
	if updates := apitest.ProjectUpdates(t, database, "BARE"); updates != 0 {
		t.Fatalf("BARE holds %d project events, want none: no write named it", updates)
	}
}

// A default_repository that is not a repository GitHub could hold, or no string and no null, is
// refused 400 INVALID_PROJECT naming default_repository, the code PATCH /api/v2/projects/{key}
// answers a body naming none of its fields, a blank default_assignee, a bad gated_steps and a bad
// default_repository with, and the one PUT /api/v1/projects/{key}/default-repository answers for
// the same values; the project keeps the default it had and no event is appended.
func TestV2PatchRefusesADefaultRepositoryThatIsNoRepository(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "CORE")
	patchedDefaultRepository(t, "the set", patchDefaultRepositoryV2(t, handler, "CORE", "acme/widgets"))

	for name, value := range map[string]any{
		"a name with no owner":  "acme",
		"a name with two slash": "a/b/c",
		"a path out of a tree":  "../x",
		"a dot name":            "acme/..",
		"a number":              42,
	} {
		response := patchDefaultRepositoryV2(t, handler, "CORE", value)
		code, _ := testserver.RefusalOf(t, response)
		if response.Code != http.StatusBadRequest || code != apicode.InvalidProject.Name() {
			t.Errorf("%s: status=%d body=%s, want 400 %s", name, response.Code, response.Body.String(), apicode.InvalidProject.Name())
		}
	}
	if got := string(testserver.V2ProjectMembers(t, handler, "CORE")["default_repository"]); got != `"acme/widgets"` {
		t.Fatalf("GET /api/v2/projects lists CORE's default_repository %s after the refusals, want \"acme/widgets\"", got)
	}
	if updates := apitest.ProjectUpdates(t, database, "CORE"); updates != 1 {
		t.Fatalf("the refusals left %d project events, want the set's one", updates)
	}
}

// The default belongs to the deployment and is a setting: a credential that may write one project
// holds no settings scope, so a patch naming default_repository is refused 403 OAUTH_SCOPE_REQUIRED
// naming settings and the member, though the path names that very project, and nothing is written. A
// token holding the settings scope that names no project writes it.
func TestV2PatchRefusesAProjectScopedCredentialTheDefaultRepository(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-that-may-not-move-a-projects-default-repository-on-v2"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	path := "/api/v2/projects/" + apitest.BrokerTestProject

	refused := rig.Serve(caller.Presenting(t, http.MethodPatch, path, token, map[string]any{"default_repository": "acme/widgets"}))
	if code, text := testserver.RefusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.Name() ||
		refused.Header().Get("WWW-Authenticate") != apicore.InsufficientScopeChallengeForTest(model.ScopeSettings) || !strings.Contains(text, "default_repository") {
		t.Fatalf("a project-scoped token: status=%d body=%s, want 403 %s naming settings and default_repository",
			refused.Code, refused.Body.String(), apicode.OAuthScopeRequired.Name())
	}
	if got, present := testserver.V2ProjectMembers(t, rig.Handler, apitest.BrokerTestProject)["default_repository"]; present {
		t.Fatalf("the refused patch left default_repository %s, want none", got)
	}

	deployment := apitest.AgentRequest(t, rig.Handler, http.MethodPatch, path,
		map[string]any{"default_repository": "acme/gadgets", "actor": apitest.SessionActor()}, testserver.PersonalTokenHolding(t, rig.Database, model.ScopeSettings))
	if got, _ := patchedDefaultRepository(t, "a settings-scoped token", deployment); got != `"acme/gadgets"` {
		t.Fatalf("a settings-scoped token answered default_repository %s, want \"acme/gadgets\"", got)
	}
}

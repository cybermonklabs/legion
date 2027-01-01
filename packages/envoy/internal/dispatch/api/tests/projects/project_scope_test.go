//go:build testhooks

package projects_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// TestEveryMutatingRouteIsClassed: UndecidableWrites, the walk register refuses a route table by,
// names a mutating row with no class and a row classed as a project's write whose address names
// no object.
func TestEveryMutatingRouteIsClassed(t *testing.T) {
	t.Parallel()
	served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}})

	t.Run("a mutating row with no class fails this walk", func(t *testing.T) {
		undecidable := api.ServerUndecidableWritesForTest(served, []core.ApiRouteForTest{
			*core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v1/widgets", Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}}}),
			*core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v1/widgets", Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}}}),
		})
		if len(undecidable) != 1 || !strings.HasPrefix(undecidable[0], "POST /api/v1/widgets:") {
			t.Fatalf("the walk answered %q, want the unclassed POST named and the GET left alone", undecidable)
		}
	})

	t.Run("a project row whose address names no object fails it too", func(t *testing.T) {
		undecidable := api.ServerUndecidableWritesForTest(served, []core.ApiRouteForTest{
			*core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v1/widgets/{id}/paint", Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}, Scope: core.ScopeProjectForTest}}),
		})
		if len(undecidable) != 1 || !strings.Contains(undecidable[0], "names no object") {
			t.Fatalf("the walk answered %q, want the unresolvable project row named", undecidable)
		}
	})
}

// The controller rule stands in for the settings scope alone, on a write of the one project a row
// addresses: register refuses a table where a route's caller rule (callerSettingsOrController,
// whose scopes are settings) or an authority rule names it on a GET or on a write of any other
// class, and an authority rule that names it beside scopes that are not exactly settings. The
// table as it stands names it nowhere else, and each misplaced row below is named while the two
// placed rows are not.
func TestTheControllerRuleStandsInOnlyForSettingsOnAProjectsWrite(t *testing.T) {
	t.Parallel()
	if faults := requestkit.ControllerRuleFaultsForTest(api.ServerRoutesForTest((api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}})))); len(faults) > 0 {
		t.Fatalf("the table names the controller rule where it may not:\n%s", strings.Join(faults, "\n"))
	}
	project := func(method, pattern string) core.RouteRowForTest {
		return core.RouteRowForTest{Method: method, Pattern: pattern, Scope: core.ScopeProjectForTest, ProjectOf: core.ProjectPathProjectForTest}
	}
	routeLevel := func(row core.RouteRowForTest) core.ApiRouteForTest {
		row.Caller = core.CallerRuleForTest{Kind: core.CallerSettingsOrControllerForTest}
		return *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: row})
	}
	fieldLevel := func(row core.RouteRowForTest, scopes core.RouteScopeSetForTest) core.ApiRouteForTest {
		row.Authorities = []core.AuthorityRuleForTest{{Where: core.AuthorityWhereForTest{In: core.PartBodyForTest, Name: "member"}, Scopes: scopes, Alternative: core.ControllerRuleForTest}}
		return *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: row})
	}
	deployment := project(http.MethodPut, "/api/v2/projects/{key}/deployment-wide")
	deployment.Scope, deployment.ProjectOf = core.ScopeDeploymentForTest, core.ProjectPathNoneForTest
	routes := []core.ApiRouteForTest{
		routeLevel(project(http.MethodPut, "/api/v2/projects/{key}/placed")),
		fieldLevel(project(http.MethodPatch, "/api/v2/projects/{key}/placed-member"), core.SettingsScopeForTest),
		routeLevel(project(http.MethodGet, "/api/v2/projects/{key}/a-read")),
		routeLevel(deployment),
		fieldLevel(project(http.MethodPatch, "/api/v2/projects/{key}/person-member"), core.V2PersonScopeForTest),
		fieldLevel(project(http.MethodPatch, "/api/v2/projects/{key}/settings-and-person-member"), core.RouteScopeSetForTest{model.ScopeSettings, model.ScopePerson}),
		fieldLevel(deployment, core.SettingsScopeForTest),
	}
	var named []string
	for _, fault := range requestkit.ControllerRuleFaultsForTest(routes) {
		named = append(named, strings.SplitN(fault, ":", 2)[0])
	}
	if want := []string{
		"GET /api/v2/projects/{key}/a-read",
		"PUT /api/v2/projects/{key}/deployment-wide",
		"PATCH /api/v2/projects/{key}/person-member member",
		"PATCH /api/v2/projects/{key}/settings-and-person-member member",
		"PUT /api/v2/projects/{key}/deployment-wide member",
	}; !slices.Equal(named, want) {
		t.Fatalf("controllerRuleFaults named %q, want %q", named, want)
	}
}

type addressedWrite struct {
	kind          string
	method        string
	path          func(p apitest.ProjectFixture, spell func(string) string) string
	body          any
	handlerAnswer int
	uuidAddressed bool
}

func addressedWrites() []addressedWrite {
	return []addressedWrite{
		{
			kind: "issue key", method: http.MethodPatch,
			path:          func(p apitest.ProjectFixture, _ func(string) string) string { return "/api/v1/issues/" + p.Issue },
			body:          map[string]any{"title": "Retitled by a scoped token"},
			handlerAnswer: http.StatusOK,
		},
		{
			kind: "project key", method: http.MethodPost,
			path: func(p apitest.ProjectFixture, _ func(string) string) string {
				return "/api/v1/projects/" + p.Key + "/artifacts"
			},
			body:          map[string]any{"name": "scoped.md", "content": "# Written by a scoped token"},
			handlerAnswer: http.StatusCreated,
		},
		{
			kind: "artifact id", method: http.MethodPost,
			path: func(p apitest.ProjectFixture, spell func(string) string) string {
				return "/api/v1/artifacts/" + spell(p.Document) + "/asks"
			},
			body:          map[string]any{"question": "Is this document right?"},
			handlerAnswer: http.StatusCreated,
			uuidAddressed: true,
		},
		{
			kind: "ask id", method: http.MethodPost,
			path: func(p apitest.ProjectFixture, spell func(string) string) string {
				return "/api/v1/asks/" + spell(p.Ask) + "/resolve"
			},
			body:          map[string]any{"kind": "resolved", "reason": "Answered elsewhere."},
			handlerAnswer: http.StatusOK,
			uuidAddressed: true,
		},
		{
			kind: "comment id", method: http.MethodPost,
			path: func(p apitest.ProjectFixture, spell func(string) string) string {
				return "/api/v1/comments/" + spell(p.Comment) + "/resolve"
			},
			body:          map[string]any{},
			uuidAddressed: true,
		},
		{
			kind: "message id", method: http.MethodPost,
			path: func(p apitest.ProjectFixture, spell func(string) string) string {
				return "/api/v1/messages/" + spell(p.Message) + "/deliveries"
			},
			body:          map[string]any{"delivery": "btw"},
			handlerAnswer: http.StatusNotFound,
			uuidAddressed: true,
		},
		{
			kind: "check result id", method: http.MethodPut,
			path: func(p apitest.ProjectFixture, spell func(string) string) string {
				return "/api/v2/results/" + spell(p.Result) + "/state"
			},
			body:          map[string]any{"state": "retracted", "reason": "The run was against the wrong commit."},
			handlerAnswer: http.StatusOK,
			uuidAddressed: true,
		},
	}
}

type uuidSpelling struct {
	name            string
	spell           func(string) string
	handlerAnswered bool
}

func uuidSpellings(write addressedWrite) []uuidSpelling {
	canonical := uuidSpelling{name: "canonical", spell: func(id string) string { return id }, handlerAnswered: true}
	if !write.uuidAddressed {
		return []uuidSpelling{canonical}
	}
	return []uuidSpelling{canonical, {name: "hyphens every four digits", spell: apitest.HyphenatedEveryFour}}
}

// TestAProjectScopedTokenWritesAnotherProjectsObjects: one real token, two projects. A credential
// that names one project writes another project's objects as a credential that names none does
// (INFRA-4799), so every addressing kind the check resolves reaches the handler in the other
// project and gets the handler's own answer, the one the same write gets in the token's own
// project, and never the project check's refusal. Each id-addressed kind runs under both
// spellings of its uuid, since the check and the handler have to read a path the same way.
func TestAProjectScopedTokenWritesAnotherProjectsObjects(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-scoped-to-one-project"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	own := testserver.SeedCheckResult(t, rig, testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker"))
	other := testserver.SeedCheckResult(t, rig, testserver.SeedProject(t, rig, "OTH", "Other"))

	for _, write := range addressedWrites() {
		for _, spelling := range uuidSpellings(write) {
			t.Run(write.kind+", "+spelling.name, func(t *testing.T) {
				for _, project := range []apitest.ProjectFixture{other, own} {
					answered := rig.Serve(caller.Presenting(t, write.method, write.path(project, spelling.spell), token, write.body))
					if answered.Code == http.StatusForbidden {
						if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answered); refusal.Code == apicode.ProjectScope.V1Name() {
							t.Fatalf("a write to %s was refused by the project check: %+v", project.Key, refusal)
						}
					}
					if spelling.handlerAnswered && write.handlerAnswer != 0 && answered.Code != write.handlerAnswer {
						t.Fatalf("a write to %s: status=%d body=%s, want %d from the handler",
							project.Key, answered.Code, answered.Body.String(), write.handlerAnswer)
					}
				}
			})
		}
	}
}

// TestATargetThatResolvesToNoProjectIsRefusedToAProjectScopedToken: the check fails closed, so
// a target it cannot resolve to a project is refused to a project-scoped token. No project holds
// such a target, or nothing does — an id nobody has, and an id that is no uuid in any spelling.
// A refusal does not repeat the token. It
// does not close the existence oracle. A write to an object that exists reaches its handler,
// and this refusal reads differently, so a scoped caller can tell an object that exists from an
// id nobody holds. Nothing is read out that way, since no GET route is project-scoped. What it
// learns is which of its own writes addressed something that exists.
//
// This replaces the assertion that such a target kept its handler's answer for every caller.
// It still does for a caller that names no project, which is every credential but a
// project-scoped broker token, and the second half holds that.
func TestATargetThatResolvesToNoProjectIsRefusedToAProjectScopedToken(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-addressing-nothing"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")

	const unknownUUID = "5d4a3b2c-1e0f-4a9b-8c7d-6e5f4a3b2c1d"
	for name, request := range map[string]struct {
		method string
		path   string
		body   any
	}{
		"an issue nobody has":   {http.MethodPatch, "/api/v1/issues/NONE-1", map[string]any{"title": "x"}},
		"an ask nobody has":     {http.MethodPost, "/api/v1/asks/" + unknownUUID + "/resolve", map[string]any{"kind": "resolved", "reason": "x"}},
		"an id that is no uuid": {http.MethodPost, "/api/v1/comments/not-a-uuid/resolve", map[string]any{}},
		"a project nobody has":  {http.MethodPost, "/api/v1/projects/NONE/artifacts", map[string]any{"name": "n.md", "content": "# N"}},
		"a document nobody has": {http.MethodPost, "/api/v1/artifacts/" + unknownUUID + "/asks", map[string]any{"question": "?"}},
		"a message nobody has":  {http.MethodPost, "/api/v1/messages/" + unknownUUID + "/deliveries", map[string]any{"delivery": "btw"}},
		"a comment nobody has, spelled with hyphens every four digits": {
			http.MethodPost, "/api/v1/comments/" + apitest.HyphenatedEveryFour(unknownUUID) + "/resolve", map[string]any{},
		},
	} {
		t.Run(name, func(t *testing.T) {
			refused := rig.Serve(caller.Presenting(t, request.method, request.path, token, request.body))
			if refused.Code != http.StatusForbidden {
				t.Fatalf("status=%d body=%s, want 403 from the project check", refused.Code, refused.Body.String())
			}
			refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, refused)
			if refusal.Code != apicode.ProjectScope.V1Name() {
				t.Fatalf("refusal = %+v, want %s", refusal, apicode.ProjectScope.V1Name())
			}
			if strings.Contains(refusal.Error, token) {
				t.Fatalf("the refusal repeats the token: %q", refusal.Error)
			}

			answered := rig.AsPerson(t, request.method, request.path, request.body)
			if answered.Code < http.StatusBadRequest {
				t.Fatalf("a person's same call: status=%d body=%s, want the handler's own refusal",
					answered.Code, answered.Body.String())
			}
			if answered.Code == http.StatusForbidden {
				if blocked := apitest.DecodeBody[apitest.RefusalAnswer](t, answered); blocked.Code == apicode.ProjectScope.V1Name() {
					t.Fatalf("a caller that names no project was refused by project scope: %+v", blocked)
				}
			}
		})
	}
}

// TestADeploymentWriteIsRefusedToAProjectScopedToken: a credential that names one project
// may not create another. The same write by a person and by a personal token, neither of which names a project,
// is untouched.
func TestADeploymentWriteIsRefusedToAProjectScopedToken(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-that-may-not-create-a-project"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))

	refused := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v2/projects", token, map[string]any{
		"key": "NEW", "name": "New",
	}))
	if refused.Code != http.StatusForbidden {
		t.Fatalf("a project create under a project-scoped token: status=%d body=%s, want 403", refused.Code, refused.Body.String())
	}
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, refused)
	if refusal.Code != apicode.ProjectScopeDeployment.Name() {
		t.Fatalf("refusal = %+v, want %s", refusal, apicode.ProjectScopeDeployment.Name())
	}

	person := rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{"key": "PRS", "name": "Person"})
	if person.Code != http.StatusCreated {
		t.Fatalf("a person creating a project: status=%d body=%s", person.Code, person.Body.String())
	}
}

// TestCredentialsThatNameNoProjectAreUnaffected: the check is a no-op for every credential that
// exists today. A person and a personal token write both projects, and the deployment-wide
// create too.
func TestCredentialsThatNameNoProjectAreUnaffected(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	own := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	other := testserver.SeedProject(t, rig, "OTH", "Other")

	for _, project := range []apitest.ProjectFixture{own, other} {
		comment := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+project.Issue+"/comments", map[string]any{
			"body": "A person writes here.",
		})
		if comment.Code != http.StatusCreated {
			t.Fatalf("a person commenting on %s: status=%d body=%s", project.Key, comment.Code, comment.Body.String())
		}
	}

	minted := rig.AsPerson(t, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{"name": "laptop"})
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint a personal token: status=%d body=%s", minted.Code, minted.Body.String())
	}
	personal := apitest.DecodeBody[struct {
		Token string `json:"token"`
	}](t, minted).Token
	asToken := func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body["actor"] = map[string]any{"kind": "session", "id": "ses_personal_token"}
		return rig.Serve(apitest.BrokerRequest(t, method, path, body, "Bearer "+personal, ""))
	}

	for _, project := range []apitest.ProjectFixture{own, other} {
		comment := asToken(t, http.MethodPost, "/api/v1/issues/"+project.Issue+"/comments", map[string]any{
			"body": fmt.Sprintf("A personal token writes on %s.", project.Key),
		})
		if comment.Code != http.StatusCreated {
			t.Fatalf("a personal token commenting on %s: status=%d body=%s", project.Key, comment.Code, comment.Body.String())
		}
	}
	created := asToken(t, http.MethodPost, "/api/v2/projects", map[string]any{"key": "TOK", "name": "Token"})
	if created.Code != http.StatusCreated {
		t.Fatalf("a personal token creating a project: status=%d body=%s", created.Code, created.Body.String())
	}
}

// TestAProjectScopedTokenCreatesAnIssueInAnotherProject: the one write whose project its address
// does not name, so its handler reads the project from the body. A credential that names one
// project creates an issue in another project as a credential that names none does
// (INFRA-4799), and in its own project as before.
func TestAProjectScopedTokenCreatesAnIssueInAnotherProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-creating-issues"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	testserver.SeedProject(t, rig, "OTH", "Other")

	for _, project := range []string{"OTH", apitest.BrokerTestProject} {
		created := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues", token, map[string]any{
			"project": project, "title": "Filed into " + project, "spec": "# Spec",
		}))
		if created.Code != http.StatusCreated {
			t.Fatalf("creating an issue in %s: status=%d body=%s, want 201", project, created.Code, created.Body.String())
		}
		if issue := apitest.DecodeBody[model.Issue](t, created); issue.Project != project || !strings.HasPrefix(issue.Key, project+"-") {
			t.Fatalf("the created issue is %s of project %q, want an issue of %s", issue.Key, issue.Project, project)
		}
	}

	unnamed := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues", token, map[string]any{
		"external": "owner/repo#1",
	}))
	if unnamed.Code != http.StatusBadRequest {
		t.Fatalf("importing an issue with no project: status=%d body=%s, want 400", unnamed.Code, unnamed.Body.String())
	}
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, unnamed); refusal.Code != "INVALID_ISSUE" || !strings.Contains(refusal.Error, "project is required when external is set") {
		t.Fatalf("refusal = %+v, want INVALID_ISSUE naming project", refusal)
	}
}

// TestAProjectScopedTokenCommentsOnAnotherProjectsIssue: a comment on another project's issue is
// written as a credential that names no project writes it (INFRA-4799). The answer is the
// comment on that issue, and a person reading that issue's comments reads it, written by the
// session the token proved.
func TestAProjectScopedTokenCommentsOnAnotherProjectsIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-commenting-across-projects"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	other := testserver.SeedProject(t, rig, "OTH", "Other")

	const body = "A remark from a token of the BRK project."
	created := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+other.Issue+"/comments", token, map[string]any{
		"body": body,
	}))
	if created.Code != http.StatusCreated {
		t.Fatalf("a comment on %s: status=%d body=%s, want 201", other.Issue, created.Code, created.Body.String())
	}
	comment := apitest.DecodeBody[model.Comment](t, created)
	if comment.IssueKey == nil || *comment.IssueKey != other.Issue {
		t.Fatalf("the comment answered is on %v, want %s", comment.IssueKey, other.Issue)
	}

	listed := rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+other.Issue+"/comments", nil)
	if listed.Code != http.StatusOK {
		t.Fatalf("read the comments of %s: status=%d body=%s", other.Issue, listed.Code, listed.Body.String())
	}
	comments := apitest.DecodeBody[[]model.Comment](t, listed)
	index := slices.IndexFunc(comments, func(read model.Comment) bool { return read.ID == comment.ID })
	if index < 0 {
		t.Fatalf("the comments of %s do not list %s: %s", other.Issue, comment.ID, listed.Body.String())
	}
	if read := comments[index]; read.Body != body || read.Author.Kind != "session" || read.Author.ID != apitest.BrokerTestSession {
		t.Fatalf("the comment read back is %q by %+v, want %q by session %s", read.Body, read.Author, body, apitest.BrokerTestSession)
	}
}

//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var settingsScopeChallenge = core.InsufficientScopeChallengeForTest(model.ScopeSettings)

type settingsWrite struct {
	name, method, path string
	body               any
	status             int
}

const settingsTokenSession = "settings-token-session"

func settingsActor() map[string]any {
	return map[string]any{"kind": "session", "id": settingsTokenSession}
}

func everySettingsWrite(project string) []settingsWrite {
	actor := settingsActor()
	v1 := "/api/v1/projects/" + project
	v2 := "/api/v2/projects/" + project
	session := "?session=" + settingsTokenSession
	delivery := map[string]any{
		"deploy_repo": "legion/arch", "deploy_workflow_path": ".github/workflows/deploy.yaml",
		"production_job_names": []string{"deploy"}, "pr_checks_workflow_path": ".github/workflows/ci.yaml",
		"population_authors": []string{apitest.BrokerTestPerson}, "actor": actor,
	}
	return []settingsWrite{
		{"v1 default assignee", http.MethodPut, v1 + "/default-assignee" + session, map[string]any{"assignee": apitest.BrokerTestPerson}, http.StatusOK},
		{"v1 default repository", http.MethodPut, v1 + "/default-repository", map[string]any{"repo": "acme/widgets", "actor": actor}, http.StatusOK},
		{"v1 proven sessions on", http.MethodPut, v1 + "/proven-sessions", map[string]any{"actor": actor}, http.StatusOK},
		{"v1 proven sessions off", http.MethodDelete, v1 + "/proven-sessions" + session, nil, http.StatusOK},
		{"v1 architecture source", http.MethodPut, v1 + "/architecture-sources/legion/arch", map[string]any{"branch": "main", "actor": actor}, http.StatusOK},
		{"v1 architecture source removal", http.MethodDelete, v1 + "/architecture-sources/legion/arch", map[string]any{"actor": actor}, http.StatusNoContent},
		{"v1 spec source", http.MethodPut, v1 + "/spec-sources/legion/arch", map[string]any{"branch": "main", "actor": actor}, http.StatusOK},
		{"v1 spec source removal", http.MethodDelete, v1 + "/spec-sources/legion/arch" + session, nil, http.StatusNoContent},
		{"v1 legion daemon", http.MethodPut, v1 + "/legion/daemon", map[string]any{"state_url": "http://daemon.example:8080", "actor": actor}, http.StatusOK},
		{"v1 legion daemon removal", http.MethodDelete, v1 + "/legion/daemon", map[string]any{"actor": actor}, http.StatusNoContent},
		{"v1 new-issue defaults", http.MethodPut, "/api/v1/settings/new-issue", map[string]any{"label": "", "session": "", "actor": actor}, http.StatusOK},
		{"v1 new-issue defaults removal", http.MethodDelete, "/api/v1/settings/new-issue", map[string]any{"actor": actor}, http.StatusNoContent},
		{"v1 delivery settings", http.MethodPut, "/api/v1/settings/delivery", delivery, http.StatusOK},
		{"v2 default assignee", http.MethodPatch, v2, map[string]any{"default_assignee": apitest.BrokerTestPerson, "actor": actor}, http.StatusOK},
		{"v2 default repository", http.MethodPatch, v2, map[string]any{"default_repository": "acme/gadgets", "actor": actor}, http.StatusOK},
		{"v2 proven sessions on", http.MethodPatch, v2, map[string]any{"proven_sessions": true, "actor": actor}, http.StatusOK},
		{"v2 proven sessions off", http.MethodPatch, v2, map[string]any{"proven_sessions": false, "actor": actor}, http.StatusOK},
		{"v2 architecture source", http.MethodPut, v2 + "/architecture-sources/legion/arch", map[string]any{"branch": "main", "actor": actor}, http.StatusOK},
		{"v2 architecture source removal", http.MethodDelete, v2 + "/architecture-sources/legion/arch", map[string]any{"actor": actor}, http.StatusNoContent},
		{"v2 spec source", http.MethodPut, v2 + "/spec-sources/legion/arch", map[string]any{"branch": "main", "actor": actor}, http.StatusOK},
		{"v2 spec source removal", http.MethodDelete, v2 + "/spec-sources/legion/arch" + session, nil, http.StatusNoContent},
		{"v2 legion daemon", http.MethodPut, v2 + "/legion/daemon", map[string]any{"state_url": "http://daemon.example:8081", "actor": actor}, http.StatusOK},
		{"v2 legion daemon removal", http.MethodDelete, v2 + "/legion/daemon", map[string]any{"actor": actor}, http.StatusNoContent},
		{"v2 new-issue defaults", http.MethodPut, "/api/v2/settings/new-issue", map[string]any{"label": "", "session": "", "actor": actor}, http.StatusOK},
		{"v2 new-issue defaults removal", http.MethodDelete, "/api/v2/settings/new-issue", map[string]any{"actor": actor}, http.StatusNoContent},
		{"v2 delivery settings", http.MethodPut, "/api/v2/settings/delivery", delivery, http.StatusOK},
	}
}

func requireSettingsRefusal(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusForbidden || response.Header().Get("WWW-Authenticate") != settingsScopeChallenge {
		t.Fatalf("%s: status=%d challenge=%q body=%s, want 403 under %q", what, response.Code,
			response.Header().Get("WWW-Authenticate"), response.Body.String(), settingsScopeChallenge)
	}
}

func newSettingsScopeRig(t *testing.T) *testserver.ControllerAPIRig {
	t.Helper()
	fake := apitest.TwoSourceFake()
	fake.Workflows = map[string]string{
		".github/workflows/deploy.yaml": ".github/workflows/deploy.yaml",
		".github/workflows/ci.yaml":     ".github/workflows/ci.yaml",
	}
	return testserver.NewControllerAPIRig(t, testserver.ArchitectureAppOptions(t, fake))
}

// Every write of a setting, in /api/v1 and /api/v2, refuses a credential that does not hold the
// settings scope, 403 OAUTH_SCOPE_REQUIRED under the challenge naming it, before it writes: a
// personal token holding person and approve, which is what these writes needed before, and the
// deployment's shared token. A personal token holding settings alone makes every one, so the
// scope replaces person and no handler asks for another. The PATCH of a project's gated steps,
// which the daemon publishes, needs no scope.
func TestEverySettingsWriteNeedsTheSettingsScope(t *testing.T) {
	t.Parallel()
	rig := newSettingsScopeRig(t)
	without := testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson, model.ScopeApprove)
	holding := testserver.PersonalTokenHolding(t, rig.Database, model.ScopeSettings)
	for _, write := range everySettingsWrite(apitest.BrokerTestProject) {
		t.Run(write.name, func(t *testing.T) {
			requireSettingsRefusal(t, "a person-scoped token", apitest.AgentRequest(t, rig.Handler, write.method, write.path, write.body, without))
			requireSettingsRefusal(t, "the shared token", apitest.AgentRequest(t, rig.Handler, write.method, write.path, write.body, "agent-token"))
			apitest.RequireTaken(t, "a settings-only token", apitest.AgentRequest(t, rig.Handler, write.method, write.path, write.body, holding), write.status)
		})
	}
	steps := apitest.AgentRequest(t, rig.Handler, http.MethodPatch, "/api/v2/projects/"+apitest.BrokerTestProject,
		map[string]any{"gated_steps": []string{"spec"}, "actor": settingsActor()}, without)
	apitest.RequireTaken(t, "the gated steps from a token without the settings scope", steps, http.StatusOK)
}

type controllerSettingsWrite struct {
	settingsWrite
	setup func(t *testing.T, rig *testserver.ControllerAPIRig)
	route string
}

func controllerSettingsWrites(project string) []controllerSettingsWrite {
	v1 := "/api/v1/projects/" + project
	v2 := "/api/v2/projects/" + project
	person := func(method, path string, body any, status int) func(*testing.T, *testserver.ControllerAPIRig) {
		return func(t *testing.T, rig *testserver.ControllerAPIRig) {
			t.Helper()
			apitest.RequireTaken(t, "the person's "+method+" "+path, rig.AsPerson(t, method, path, body), status)
		}
	}
	noSetup := func(*testing.T, *testserver.ControllerAPIRig) {}
	noSource := func(path string) func(*testing.T, *testserver.ControllerAPIRig) {
		return func(t *testing.T, rig *testserver.ControllerAPIRig) {
			t.Helper()
			if removed := rig.AsPerson(t, http.MethodDelete, path, nil); removed.Code != http.StatusNoContent && removed.Code != http.StatusNotFound {
				t.Fatalf("the person's DELETE %s: status=%d body=%s", path, removed.Code, removed.Body.String())
			}
		}
	}
	branch := map[string]any{"branch": "main"}
	const (
		v1Source     = "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}"
		v1SpecSource = "/api/v1/projects/{key}/spec-sources/{owner}/{repo}"
		v2Project    = "PATCH /api/v2/projects/{key} "
		v2Source     = "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}"
		v2SpecSource = "/api/v2/projects/{key}/spec-sources/{owner}/{repo}"
		put, del     = "PUT ", "DELETE "
	)
	return []controllerSettingsWrite{
		{settingsWrite{"v1 default assignee", http.MethodPut, v1 + "/default-assignee", map[string]any{"assignee": apitest.BrokerTestPerson}, http.StatusOK}, noSetup, "PUT /api/v1/projects/{key}/default-assignee"},
		{settingsWrite{"v1 proven sessions on", http.MethodPut, v1 + "/proven-sessions", nil, http.StatusOK}, person(http.MethodDelete, v1+"/proven-sessions", nil, http.StatusOK), "PUT /api/v1/projects/{key}/proven-sessions"},
		{settingsWrite{"v1 proven sessions off", http.MethodDelete, v1 + "/proven-sessions", nil, http.StatusOK}, person(http.MethodPut, v1+"/proven-sessions", nil, http.StatusOK), "DELETE /api/v1/projects/{key}/proven-sessions"},
		{settingsWrite{"v1 architecture source", http.MethodPut, v1 + "/architecture-sources/legion/arch", branch, http.StatusOK}, noSetup, put + v1Source},
		{settingsWrite{"v1 architecture source removal", http.MethodDelete, v1 + "/architecture-sources/legion/arch", nil, http.StatusNoContent}, person(http.MethodPut, v1+"/architecture-sources/legion/arch", branch, http.StatusOK), del + v1Source},
		{settingsWrite{"v1 spec source", http.MethodPut, v1 + "/spec-sources/legion/arch", branch, http.StatusOK}, noSetup, put + v1SpecSource},
		{settingsWrite{"v1 spec source removal", http.MethodDelete, v1 + "/spec-sources/legion/arch", nil, http.StatusNoContent}, person(http.MethodPut, v1+"/spec-sources/legion/arch", branch, http.StatusOK), del + v1SpecSource},
		{settingsWrite{"v2 default assignee", http.MethodPatch, v2, map[string]any{"default_assignee": apitest.BrokerTestPerson}, http.StatusOK}, noSetup, v2Project + "default_assignee"},
		{settingsWrite{"v2 proven sessions on", http.MethodPatch, v2, map[string]any{"proven_sessions": true}, http.StatusOK}, person(http.MethodDelete, v1+"/proven-sessions", nil, http.StatusOK), v2Project + "proven_sessions"},
		{settingsWrite{"v2 proven sessions off", http.MethodPatch, v2, map[string]any{"proven_sessions": false}, http.StatusOK}, person(http.MethodPut, v1+"/proven-sessions", nil, http.StatusOK), v2Project + "proven_sessions"},
		{settingsWrite{"v2 architecture source", http.MethodPut, v2 + "/architecture-sources/legion/arch", branch, http.StatusOK}, noSource(v2 + "/architecture-sources/legion/arch"), put + v2Source},
		{settingsWrite{"v2 architecture source removal", http.MethodDelete, v2 + "/architecture-sources/legion/arch", nil, http.StatusNoContent}, person(http.MethodPut, v1+"/architecture-sources/legion/arch", branch, http.StatusOK), del + v2Source},
		{settingsWrite{"v2 spec source", http.MethodPut, v2 + "/spec-sources/legion/arch", branch, http.StatusOK}, noSource(v2 + "/spec-sources/legion/arch"), put + v2SpecSource},
		{settingsWrite{"v2 spec source removal", http.MethodDelete, v2 + "/spec-sources/legion/arch", nil, http.StatusNoContent}, person(http.MethodPut, v2+"/spec-sources/legion/arch", branch, http.StatusOK), del + v2SpecSource},
	}
}

func controllerRuleRoutes(routes []core.ApiRouteForTest) []string {
	var named []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		if api.CallerRuleAlternativeForTest(route.Caller) == core.ControllerRuleForTest {
			named = append(named, name)
		}
		for _, rule := range route.Authorities {
			if rule.Alternative == core.ControllerRuleForTest {
				named = append(named, name+" "+rule.Where.Name)
			}
		}
	}
	return named
}

func uncoveredControllerRoutes(routes []core.ApiRouteForTest, writes []controllerSettingsWrite) []string {
	named := controllerRuleRoutes(routes)
	var faults []string
	for _, name := range named {
		if !slices.ContainsFunc(writes, func(write controllerSettingsWrite) bool { return write.route == name }) {
			faults = append(faults, name+": names the controller rule and has no case")
		}
	}
	for _, write := range writes {
		if !slices.Contains(named, write.route) {
			faults = append(faults, write.name+": its route "+write.route+" names no controller rule")
		}
	}
	return faults
}

func settingsEvents(t *testing.T, rig *testserver.ControllerAPIRig, project string) int64 {
	t.Helper()
	return apitest.CountRows(t, rig.Database, `select count(*) from events where project_key = $1 and type <> 'project.controller_changed'`, project)
}

// The project's registered Legion controller, published with its P0 binding (controller_p0 on), on its broker credential that proves the
// controller's session and holds no settings or p0 scope, writes every setting of its own project
// the controller rule admits, in /api/v1 and /api/v2, and makes its own project's work P0 in both.
// The same credential is refused both on another public project, the one it is not named for,
// even where that project binds the same session as its controller: settings writes 403 naming
// settings, P0 writes 403 naming p0. A deployment-wide setting stays refused to it.
func TestTheControllerWritesItsOwnProjectsSettingsAndP0Only(t *testing.T) {
	t.Parallel()
	rig := newSettingsScopeRig(t)
	rig.SaySession("controller", apitest.BrokerTestProject, apitest.BrokerTestSession)
	rig.PublishRevision(t, apitest.BrokerTestProject, new(apitest.BrokerTestSession), 1)
	rig.PublishRevision(t, apitest.OtherControllerProject, new(apitest.BrokerTestSession), 1)

	for _, write := range controllerSettingsWrites(apitest.BrokerTestProject) {
		t.Run("own/"+write.name, func(t *testing.T) {
			write.setup(t, rig)
			apitest.RequireTaken(t, "the controller's "+write.name, rig.Send(t, "controller", write.method, write.path, write.body), write.status)
		})
	}
	for _, write := range controllerSettingsWrites(apitest.OtherControllerProject) {
		t.Run("other/"+write.name, func(t *testing.T) {
			write.setup(t, rig)
			before := settingsEvents(t, rig, apitest.OtherControllerProject)
			requireSettingsRefusal(t, "the controller on another project", rig.Send(t, "controller", write.method, write.path, write.body))
			if after := settingsEvents(t, rig, apitest.OtherControllerProject); after != before {
				t.Fatalf("the refused write appended %d events to %s", after-before, apitest.OtherControllerProject)
			}
		})
	}
	t.Run("deployment setting", func(t *testing.T) {
		refused := rig.Send(t, "controller", http.MethodPut, "/api/v2/settings/new-issue", map[string]any{"label": "", "session": ""})
		requireSettingsRefusal(t, "the controller on a deployment-wide setting", refused)
	})

	for _, version := range []string{"/api/v1/issues/", "/api/v2/issues/"} {
		t.Run("p0 "+version, func(t *testing.T) {
			own := rig.Issue(t, apitest.BrokerTestProject, "Own project work at two "+version, map[string]any{"priority": 2})
			landed := rig.Send(t, "controller", http.MethodPatch, version+own.Key, map[string]any{"priority": 0})
			apitest.RequireTaken(t, "the controller's P0 in its own project", landed, http.StatusOK)
			if got := apitest.ReadP0Issue(t, rig.Database, own.Key); !apitest.IsP0(got.Priority) {
				t.Fatalf("own project issue after the controller's P0 = %+v, want priority 0", got)
			}
			other := rig.Issue(t, apitest.OtherControllerProject, "Other project work at two "+version, map[string]any{"priority": 2})
			before := apitest.ReadP0Issue(t, rig.Database, other.Key)
			apitest.RequireP0Refusal(t, rig.Send(t, "controller", http.MethodPatch, version+other.Key, map[string]any{"priority": 0}))
			apitest.RequireP0IssueKept(t, rig.Database, other.Key, before)
		})
	}
}

// A controller whose daemon publishes its status binding alone (controller_p0 off: status_session
// names it and session is null) still reopens a closed child of its own project, and is refused
// every settings write the controller rule admits, 403 naming settings: the settings exception
// follows the P0 binding, which controller_p0 publishes.
func TestAStatusOnlyControllerReopensAChildButWritesNoSetting(t *testing.T) {
	t.Parallel()
	options := testserver.ArchitectureAppOptions(t, apitest.TwoSourceFake())
	options.ParentStatusRuleProjects = []string{apitest.BrokerTestProject}
	rig := testserver.NewControllerAPIRig(t, options)
	rig.SaySession("controller", apitest.BrokerTestProject, apitest.BrokerTestSession)
	apitest.RequireTaken(t, "publish the status binding alone", rig.Send(t, "daemon-"+apitest.BrokerTestProject, http.MethodPut,
		apitest.ControllerAPIPath(apitest.BrokerTestProject), map[string]any{"session": nil, "status_session": apitest.BrokerTestSession, "revision": 1}), http.StatusOK)
	parent := rig.Issue(t, apitest.BrokerTestProject, "Keep the release notes current", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "Check the changelog links", map[string]any{"parent": parent.Key})
	childPath := "/api/v1/issues/" + child.Key
	apitest.RequireTaken(t, "close the child", rig.AsPerson(t, http.MethodPatch, childPath, map[string]any{"status": "done"}), http.StatusOK)
	apitest.RequireTaken(t, "the status-only controller's reopen", rig.Send(t, "controller", http.MethodPatch, childPath, map[string]any{"status": "todo"}), http.StatusOK)
	for _, write := range controllerSettingsWrites(apitest.BrokerTestProject) {
		t.Run(write.name, func(t *testing.T) {
			write.setup(t, rig)
			requireSettingsRefusal(t, "a status-only controller", rig.Send(t, "controller", write.method, write.path, write.body))
		})
	}
}

// A settings write the controller rule admitted reads the binding again inside its transaction,
// under the share lock, just before it commits (recheckAdmittedController): the project's daemon replaces
// the controller after the gate admitted the request and before the write, and every route that
// names the rule, in /api/v1 and /api/v2, refuses the write 403 naming settings and commits
// nothing. Each case has a twin that lands: the same write with the binding left alone. The cases
// are held to the routes the table names the rule on (controllerRuleRoutes), so a route that names
// it later fails this test until it has a case.
func TestASettingsWriteRefusesAControllerReplacedAfterAdmission(t *testing.T) {
	t.Parallel()
	writes := controllerSettingsWrites(apitest.BrokerTestProject)
	routes := api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}}))
	if faults := uncoveredControllerRoutes(routes, writes); len(faults) > 0 {
		t.Fatalf("the cases do not match the routes that name the controller rule:\n%s", strings.Join(faults, "\n"))
	}
	invented := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPut, Pattern: "/api/v2/projects/{key}/invented", Caller: core.CallerRuleForTest{Kind: core.CallerSettingsOrControllerForTest}}})
	stray := controllerSettingsWrite{settingsWrite: settingsWrite{name: "a stray case"}, route: "PUT /api/v2/projects/{key}/stray"}
	if faults, want := uncoveredControllerRoutes(append(slices.Clone(routes), invented), append(slices.Clone(writes), stray)), []string{
		"PUT /api/v2/projects/{key}/invented: names the controller rule and has no case",
		"a stray case: its route PUT /api/v2/projects/{key}/stray names no controller rule",
	}; !slices.Equal(faults, want) {
		t.Fatalf("the coverage check with an invented route and a stray case reported %q, want %q", faults, want)
	}

	rig := newSettingsScopeRig(t)
	rig.SaySession("controller", apitest.BrokerTestProject, apitest.BrokerTestSession)
	revision := int64(1)
	rig.PublishRevision(t, apitest.BrokerTestProject, new(apitest.BrokerTestSession), revision)
	for _, write := range writes {
		t.Run(write.name, func(t *testing.T) {
			write.setup(t, rig)
			apitest.RequireTaken(t, "the same write with the binding left alone", rig.Send(t, "controller", write.method, write.path, write.body), write.status)

			write.setup(t, rig)
			before := settingsEvents(t, rig, apitest.BrokerTestProject)
			defer func() {
				revision++
				rig.PublishRevision(t, apitest.BrokerTestProject, new(apitest.BrokerTestSession), revision)
			}()
			replaced := false
			(*api.ServerAfterControllerAdmittedForTest(rig.Served)) = func(context.Context) {
				if replaced {
					return
				}
				replaced = true
				revision++
				rig.PublishRevision(t, apitest.BrokerTestProject, new("replacement-controller-session"), revision)
			}
			refused := rig.Send(t, "controller", write.method, write.path, write.body)
			(*api.ServerAfterControllerAdmittedForTest(rig.Served)) = nil
			if !replaced {
				t.Fatalf("the controller rule admitted nothing: status=%d body=%s", refused.Code, refused.Body.String())
			}
			requireSettingsRefusal(t, "the write of a replaced controller", refused)
			if after := settingsEvents(t, rig, apitest.BrokerTestProject); after != before {
				t.Fatalf("the refused write appended %d events", after-before)
			}
		})
	}
}

func TestControllerReplacementDoesNotDiscardRateLimit(t *testing.T) {
	t.Parallel()
	rig := newSettingsScopeRig(t)
	rig.SaySession("controller", apitest.BrokerTestProject, apitest.BrokerTestSession)
	rig.PublishRevision(t, apitest.BrokerTestProject, new(apitest.BrokerTestSession), 1)
	limits := ratelimit.New(rig.Database.Pool)
	var recordErr error
	marked := false
	(*api.ServerAfterControllerAdmittedForTest(rig.Served)) = func(ctx context.Context) {
		rig.PublishRevision(t, apitest.BrokerTestProject, new("replacement-controller-session"), 2)
		ctx = store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error {
			marked = true
			return nil
		})
		_, recordErr = limits.Record(ctx, "controller-replacement-test", time.Minute, githubrate.CauseSecondaryLimit)
	}
	refused := rig.Send(t, "controller", http.MethodPut, "/api/v1/projects/"+apitest.BrokerTestProject+"/default-assignee", map[string]any{"assignee": "bob"})
	(*api.ServerAfterControllerAdmittedForTest(rig.Served)) = nil
	requireSettingsRefusal(t, "replaced controller's setting", refused)
	if recordErr != nil {
		t.Fatalf("recording the rate limit failed: %v", recordErr)
	}
	if marked {
		t.Fatal("the rate-limit record ran the request's before-commit step, which marks an Idempotency-Key committed")
	}
	if _, found, err := limits.Get(context.Background(), "controller-replacement-test"); err != nil || !found {
		t.Fatalf("rate limit found=%t error=%v; want the recorded limit", found, err)
	}
}

// A keyed v2 PATCH installs its own before-commit step. It must not replace the controller's
// recheck, whether the binding stays in place or changes after admission.
func TestKeyedControllerSettingsWriteRechecksTheBinding(t *testing.T) {
	t.Parallel()
	rig := newSettingsScopeRig(t)
	rig.SaySession("controller", apitest.BrokerTestProject, apitest.BrokerTestSession)
	rig.PublishRevision(t, apitest.BrokerTestProject, new(apitest.BrokerTestSession), 1)
	path := "/api/v2/projects/" + apitest.BrokerTestProject
	send := func(key string, assignee string) *httptest.ResponseRecorder {
		req := rig.Caller.Presenting(t, http.MethodPatch, path, "controller", map[string]any{"default_assignee": assignee})
		req.Header.Set("Idempotency-Key", key)
		return rig.Serve(req)
	}
	apitest.RequireTaken(t, "keyed write with the controller unchanged", send("controller-control", apitest.BrokerTestPerson), http.StatusOK)
	var committed bool
	if err := rig.Database.Pool.QueryRow(context.Background(),
		`select committed_at is not null from request_keys where idempotency_key = $1`, "controller-control",
	).Scan(&committed); err != nil || !committed {
		t.Fatalf("the keyed controller write's commit mark = %t, error %v; want true", committed, err)
	}
	before := settingsEvents(t, rig, apitest.BrokerTestProject)
	(*api.ServerAfterControllerAdmittedForTest(rig.Served)) = func(context.Context) {
		rig.PublishRevision(t, apitest.BrokerTestProject, new("replacement-controller-session"), 2)
	}
	refused := send("controller-replaced", "bob")
	(*api.ServerAfterControllerAdmittedForTest(rig.Served)) = nil
	requireSettingsRefusal(t, "keyed write after controller replacement", refused)
	if after := settingsEvents(t, rig, apitest.BrokerTestProject); after != before {
		t.Fatalf("the refused keyed write appended %d events", after-before)
	}
}

// A credential named for one project that is no controller still makes an ordinary write in
// another public project, as it did before the controller rule: the rule narrows nothing but the
// settings writes and P0 writes it admits.
func TestANamedCredentialStillWritesAnotherPublicProject(t *testing.T) {
	t.Parallel()
	rig := newSettingsScopeRig(t)
	rig.SaySession("no-role", apitest.BrokerTestProject, "roleless-session")
	created := rig.Send(t, "no-role", http.MethodPost, "/api/v1/issues", apitest.ControllerIssueBody(apitest.OtherControllerProject, "Ordinary work filed across projects", nil))
	issue := apitest.CreatedIssue(t, "an ordinary create in another public project", created)
	if issue.Project != apitest.OtherControllerProject {
		t.Fatalf("created issue %+v, want one in %s", issue, apitest.OtherControllerProject)
	}
	commented := rig.Send(t, "no-role", http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"title": "Ordinary work renamed across projects"})
	apitest.RequireTaken(t, "an ordinary update in another public project", commented, http.StatusOK)
}

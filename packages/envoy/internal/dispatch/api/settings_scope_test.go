package api

import (
	"context"
	"github.com/jackc/pgx/v5"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// settingsScopeChallenge is the WWW-Authenticate header of a refusal for the settings scope.
var settingsScopeChallenge = insufficientScopeChallenge(model.ScopeSettings)

// settingsWrite is one write of a Dispatch setting a test sends: its method and path, its body,
// and the status it answers once it lands.
type settingsWrite struct {
	name, method, path string
	body               any
	status             int
}

// settingsTokenSession is the session a settings-only personal token names, in a body's actor or
// in the session query parameter where the route reads no body actor.
const settingsTokenSession = "settings-token-session"

func settingsActor() map[string]any {
	return map[string]any{"kind": "session", "id": settingsTokenSession}
}

// everySettingsWrite is every write of a setting DISPATCH_SETTINGS declares, in /api/v1 and
// /api/v2, against project, in an order in which each lands: a source is saved before it is
// removed, a daemon named before it is dropped. Each body names the acting session, which a
// credential that proves none and holds no person scope must.
func everySettingsWrite(project string) []settingsWrite {
	actor := settingsActor()
	v1 := "/api/v1/projects/" + project
	v2 := "/api/v2/projects/" + project
	session := "?session=" + settingsTokenSession
	delivery := map[string]any{
		"deploy_repo": "legion/arch", "deploy_workflow_path": ".github/workflows/deploy.yaml",
		"production_job_names": []string{"deploy"}, "pr_checks_workflow_path": ".github/workflows/ci.yaml",
		"population_authors": []string{brokerTestPerson}, "actor": actor,
	}
	return []settingsWrite{
		{"v1 default assignee", http.MethodPut, v1 + "/default-assignee" + session, map[string]any{"assignee": brokerTestPerson}, http.StatusOK},
		{"v1 default repository", http.MethodPut, v1 + "/default-repository", map[string]any{"repo": "acme/widgets", "actor": actor}, http.StatusOK},
		{"v1 proven sessions on", http.MethodPut, v1 + "/proven-sessions", map[string]any{"actor": actor}, http.StatusOK},
		{"v1 proven sessions off", http.MethodDelete, v1 + "/proven-sessions" + session, nil, http.StatusOK},
		{"v1 architecture source", http.MethodPut, v1 + "/architecture-sources/legion/arch", map[string]any{"branch": "main", "actor": actor}, http.StatusOK},
		{"v1 architecture source removal", http.MethodDelete, v1 + "/architecture-sources/legion/arch", map[string]any{"actor": actor}, http.StatusNoContent},
		{"v1 spec source", http.MethodPut, v1 + "/spec-sources/legion/arch", map[string]any{"branch": "main", "actor": actor}, http.StatusOK},
		{"v1 spec source removal", http.MethodDelete, v1 + "/spec-sources/legion/arch" + session, nil, http.StatusNoContent},
		{"v1 delivery rank order", http.MethodPut, v1 + "/delivery-rank-order", map[string]any{"rank_order": "board_rank_alone", "actor": actor}, http.StatusOK},
		{"v1 delivery rank order reset", http.MethodDelete, v1 + "/delivery-rank-order", map[string]any{"actor": actor}, http.StatusOK},
		{"v1 legion daemon", http.MethodPut, v1 + "/legion/daemon", map[string]any{"state_url": "http://daemon.example:8080", "actor": actor}, http.StatusOK},
		{"v1 legion daemon removal", http.MethodDelete, v1 + "/legion/daemon", map[string]any{"actor": actor}, http.StatusNoContent},
		{"v1 new-issue defaults", http.MethodPut, "/api/v1/settings/new-issue", map[string]any{"label": "", "session": "", "actor": actor}, http.StatusOK},
		{"v1 new-issue defaults removal", http.MethodDelete, "/api/v1/settings/new-issue", map[string]any{"actor": actor}, http.StatusNoContent},
		{"v1 delivery settings", http.MethodPut, "/api/v1/settings/delivery", delivery, http.StatusOK},
		{"v2 default assignee", http.MethodPatch, v2, map[string]any{"default_assignee": brokerTestPerson, "actor": actor}, http.StatusOK},
		{"v2 default repository", http.MethodPatch, v2, map[string]any{"default_repository": "acme/gadgets", "actor": actor}, http.StatusOK},
		{"v2 proven sessions on", http.MethodPatch, v2, map[string]any{"proven_sessions": true, "actor": actor}, http.StatusOK},
		{"v2 proven sessions off", http.MethodPatch, v2, map[string]any{"proven_sessions": false, "actor": actor}, http.StatusOK},
		{"v2 architecture source", http.MethodPut, v2 + "/architecture-sources/legion/arch", map[string]any{"branch": "main", "actor": actor}, http.StatusOK},
		{"v2 architecture source removal", http.MethodDelete, v2 + "/architecture-sources/legion/arch", map[string]any{"actor": actor}, http.StatusNoContent},
		{"v2 delivery rank order", http.MethodPut, v2 + "/delivery-rank-order", map[string]any{"rank_order": "board_rank_alone", "actor": actor}, http.StatusOK},
		{"v2 delivery rank order reset", http.MethodDelete, v2 + "/delivery-rank-order", map[string]any{"actor": actor}, http.StatusOK},
		{"v2 legion daemon", http.MethodPut, v2 + "/legion/daemon", map[string]any{"state_url": "http://daemon.example:8081", "actor": actor}, http.StatusOK},
		{"v2 legion daemon removal", http.MethodDelete, v2 + "/legion/daemon", map[string]any{"actor": actor}, http.StatusNoContent},
		{"v2 new-issue defaults", http.MethodPut, "/api/v2/settings/new-issue", map[string]any{"label": "", "session": "", "actor": actor}, http.StatusOK},
		{"v2 new-issue defaults removal", http.MethodDelete, "/api/v2/settings/new-issue", map[string]any{"actor": actor}, http.StatusNoContent},
		{"v2 delivery settings", http.MethodPut, "/api/v2/settings/delivery", delivery, http.StatusOK},
	}
}

// requireSettingsRefusal holds response to the 403 OAUTH_SCOPE_REQUIRED of a credential that lacks
// the settings scope, under the challenge naming it.
func requireSettingsRefusal(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusForbidden || response.Header().Get("WWW-Authenticate") != settingsScopeChallenge {
		t.Fatalf("%s: status=%d challenge=%q body=%s, want 403 under %q", what, response.Code,
			response.Header().Get("WWW-Authenticate"), response.Body.String(), settingsScopeChallenge)
	}
}

// newSettingsScopeRig is the server the settings-scope tests drive: a broker, the two projects
// of the controller rig, and a GitHub App that reads legion/arch, which a source's save and the
// delivery settings' save prove they read.
func newSettingsScopeRig(t *testing.T) *controllerAPIRig {
	t.Helper()
	return newControllerAPIRig(t, architectureAppOptions(t, twoSourceFake()))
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
	without := personalTokenHolding(t, rig.database, model.ScopePerson, model.ScopeApprove)
	holding := personalTokenHolding(t, rig.database, model.ScopeSettings)
	for _, write := range everySettingsWrite(brokerTestProject) {
		t.Run(write.name, func(t *testing.T) {
			requireSettingsRefusal(t, "a person-scoped token", agentRequest(t, rig.handler, write.method, write.path, write.body, without))
			requireSettingsRefusal(t, "the shared token", agentRequest(t, rig.handler, write.method, write.path, write.body, "agent-token"))
			requireTaken(t, "a settings-only token", agentRequest(t, rig.handler, write.method, write.path, write.body, holding), write.status)
		})
	}
	steps := agentRequest(t, rig.handler, http.MethodPatch, "/api/v2/projects/"+brokerTestProject,
		map[string]any{"gated_steps": []string{"spec"}, "actor": settingsActor()}, without)
	requireTaken(t, "the gated steps from a token without the settings scope", steps, http.StatusOK)
}

// controllerSettingsWrite is one write of the project's own settings the controller rule admits,
// with the person's write that puts the project where the controller's write changes something,
// and the route of the table it writes through, as controllerRuleRoutes names it.
type controllerSettingsWrite struct {
	settingsWrite
	setup func(t *testing.T, rig *controllerAPIRig)
	route string
}

// controllerSettingsWrites is every route that names the controller rule, in /api/v1 and /api/v2,
// against project, each after the person's write that makes it change the project.
// uncoveredControllerRoutes holds it to the routes the table names.
func controllerSettingsWrites(project string) []controllerSettingsWrite {
	v1 := "/api/v1/projects/" + project
	v2 := "/api/v2/projects/" + project
	person := func(method, path string, body any, status int) func(*testing.T, *controllerAPIRig) {
		return func(t *testing.T, rig *controllerAPIRig) {
			t.Helper()
			requireTaken(t, "the person's "+method+" "+path, rig.asPerson(t, method, path, body), status)
		}
	}
	noSetup := func(*testing.T, *controllerAPIRig) {}
	// The /api/v2 save of a source the project already holds on its branch writes nothing, so its
	// case starts from no source: the person removes it, which answers 404 where there is none.
	noSource := func(t *testing.T, rig *controllerAPIRig) {
		t.Helper()
		if removed := rig.asPerson(t, http.MethodDelete, v1+"/architecture-sources/legion/arch", nil); removed.Code != http.StatusNoContent && removed.Code != http.StatusNotFound {
			t.Fatalf("the person's removal of the source: status=%d body=%s", removed.Code, removed.Body.String())
		}
	}
	branch := map[string]any{"branch": "main"}
	const (
		v1Source     = "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}"
		v1SpecSource = "/api/v1/projects/{key}/spec-sources/{owner}/{repo}"
		v1RankOrder  = "/api/v1/projects/{key}/delivery-rank-order"
		v2Project    = "PATCH /api/v2/projects/{key} "
		v2Source     = "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}"
		v2RankOrder  = "/api/v2/projects/{key}/delivery-rank-order"
		put, del     = "PUT ", "DELETE "
	)
	return []controllerSettingsWrite{
		{settingsWrite{"v1 default assignee", http.MethodPut, v1 + "/default-assignee", map[string]any{"assignee": brokerTestPerson}, http.StatusOK}, noSetup, "PUT /api/v1/projects/{key}/default-assignee"},
		{settingsWrite{"v1 proven sessions on", http.MethodPut, v1 + "/proven-sessions", nil, http.StatusOK}, person(http.MethodDelete, v1+"/proven-sessions", nil, http.StatusOK), "PUT /api/v1/projects/{key}/proven-sessions"},
		{settingsWrite{"v1 proven sessions off", http.MethodDelete, v1 + "/proven-sessions", nil, http.StatusOK}, person(http.MethodPut, v1+"/proven-sessions", nil, http.StatusOK), "DELETE /api/v1/projects/{key}/proven-sessions"},
		{settingsWrite{"v1 architecture source", http.MethodPut, v1 + "/architecture-sources/legion/arch", branch, http.StatusOK}, noSetup, put + v1Source},
		{settingsWrite{"v1 architecture source removal", http.MethodDelete, v1 + "/architecture-sources/legion/arch", nil, http.StatusNoContent}, person(http.MethodPut, v1+"/architecture-sources/legion/arch", branch, http.StatusOK), del + v1Source},
		{settingsWrite{"v1 spec source", http.MethodPut, v1 + "/spec-sources/legion/arch", branch, http.StatusOK}, noSetup, put + v1SpecSource},
		{settingsWrite{"v1 spec source removal", http.MethodDelete, v1 + "/spec-sources/legion/arch", nil, http.StatusNoContent}, person(http.MethodPut, v1+"/spec-sources/legion/arch", branch, http.StatusOK), del + v1SpecSource},
		{settingsWrite{"v1 delivery rank order", http.MethodPut, v1 + "/delivery-rank-order", map[string]any{"rank_order": "board_rank_alone"}, http.StatusOK}, person(http.MethodDelete, v1+"/delivery-rank-order", nil, http.StatusOK), put + v1RankOrder},
		{settingsWrite{"v1 delivery rank order reset", http.MethodDelete, v1 + "/delivery-rank-order", nil, http.StatusOK}, person(http.MethodPut, v1+"/delivery-rank-order", map[string]any{"rank_order": "board_rank_alone"}, http.StatusOK), del + v1RankOrder},
		{settingsWrite{"v2 default assignee", http.MethodPatch, v2, map[string]any{"default_assignee": brokerTestPerson}, http.StatusOK}, noSetup, v2Project + "default_assignee"},
		{settingsWrite{"v2 proven sessions on", http.MethodPatch, v2, map[string]any{"proven_sessions": true}, http.StatusOK}, person(http.MethodDelete, v1+"/proven-sessions", nil, http.StatusOK), v2Project + "proven_sessions"},
		{settingsWrite{"v2 proven sessions off", http.MethodPatch, v2, map[string]any{"proven_sessions": false}, http.StatusOK}, person(http.MethodPut, v1+"/proven-sessions", nil, http.StatusOK), v2Project + "proven_sessions"},
		{settingsWrite{"v2 architecture source", http.MethodPut, v2 + "/architecture-sources/legion/arch", branch, http.StatusOK}, noSource, put + v2Source},
		{settingsWrite{"v2 architecture source removal", http.MethodDelete, v2 + "/architecture-sources/legion/arch", nil, http.StatusNoContent}, person(http.MethodPut, v1+"/architecture-sources/legion/arch", branch, http.StatusOK), del + v2Source},
		{settingsWrite{"v2 delivery rank order", http.MethodPut, v2 + "/delivery-rank-order", map[string]any{"rank_order": "board_rank_alone"}, http.StatusOK}, person(http.MethodDelete, v1+"/delivery-rank-order", nil, http.StatusOK), put + v2RankOrder},
		{settingsWrite{"v2 delivery rank order reset", http.MethodDelete, v2 + "/delivery-rank-order", nil, http.StatusOK}, person(http.MethodPut, v1+"/delivery-rank-order", map[string]any{"rank_order": "board_rank_alone"}, http.StatusOK), del + v2RankOrder},
	}
}

// controllerRuleRoutes names each route of routes that names the controller rule: its method and
// pattern where the route names it, and those with the member where an authority rule names it.
func controllerRuleRoutes(routes []apiRoute) []string {
	var named []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		if route.OAuthAlternative == controllerRule {
			named = append(named, name)
		}
		for _, rule := range route.Authorities {
			if rule.Alternative == controllerRule {
				named = append(named, name+" "+rule.Where.Name)
			}
		}
	}
	return named
}

// uncoveredControllerRoutes is each route of routes that names the controller rule with no case of
// writes, then each case whose route names no rule of routes.
func uncoveredControllerRoutes(routes []apiRoute, writes []controllerSettingsWrite) []string {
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

// settingsEvents counts the events of project other than its controller's publications: a
// settings write that commits appends one, and a refused one appends none.
func settingsEvents(t *testing.T, rig *controllerAPIRig, project string) int64 {
	t.Helper()
	return countRows(t, rig.database, `select count(*) from events where project_key = $1 and type <> 'project.controller_changed'`, project)
}

// The project's registered Legion controller, on its broker credential that proves the
// controller's session and holds no settings or p0 scope, writes every setting of its own project
// the controller rule admits, in /api/v1 and /api/v2, and makes its own project's work P0 in both.
// The same credential is refused both on another public project, the one it is not named for,
// even where that project binds the same session as its controller: settings writes 403 naming
// settings, P0 writes 403 naming p0. A deployment-wide setting stays refused to it.
func TestTheControllerWritesItsOwnProjectsSettingsAndP0Only(t *testing.T) {
	t.Parallel()
	rig := newSettingsScopeRig(t)
	rig.saySession("controller", brokerTestProject, brokerTestSession)
	rig.publishRevision(t, brokerTestProject, new(brokerTestSession), 1)
	rig.publishRevision(t, otherControllerProject, new(brokerTestSession), 1)

	for _, write := range controllerSettingsWrites(brokerTestProject) {
		t.Run("own/"+write.name, func(t *testing.T) {
			write.setup(t, rig)
			requireTaken(t, "the controller's "+write.name, rig.send(t, "controller", write.method, write.path, write.body), write.status)
		})
	}
	for _, write := range controllerSettingsWrites(otherControllerProject) {
		t.Run("other/"+write.name, func(t *testing.T) {
			write.setup(t, rig)
			before := settingsEvents(t, rig, otherControllerProject)
			requireSettingsRefusal(t, "the controller on another project", rig.send(t, "controller", write.method, write.path, write.body))
			if after := settingsEvents(t, rig, otherControllerProject); after != before {
				t.Fatalf("the refused write appended %d events to %s", after-before, otherControllerProject)
			}
		})
	}
	t.Run("deployment setting", func(t *testing.T) {
		refused := rig.send(t, "controller", http.MethodPut, "/api/v2/settings/new-issue", map[string]any{"label": "", "session": ""})
		requireSettingsRefusal(t, "the controller on a deployment-wide setting", refused)
	})

	for _, version := range []string{"/api/v1/issues/", "/api/v2/issues/"} {
		t.Run("p0 "+version, func(t *testing.T) {
			own := rig.issue(t, brokerTestProject, "Own project work at two "+version, map[string]any{"priority": 2})
			landed := rig.send(t, "controller", http.MethodPatch, version+own.Key, map[string]any{"priority": 0})
			requireTaken(t, "the controller's P0 in its own project", landed, http.StatusOK)
			if got := readP0Issue(t, rig.database, own.Key); !isP0(got.priority) {
				t.Fatalf("own project issue after the controller's P0 = %+v, want priority 0", got)
			}
			other := rig.issue(t, otherControllerProject, "Other project work at two "+version, map[string]any{"priority": 2})
			before := readP0Issue(t, rig.database, other.Key)
			requireP0Refusal(t, rig.send(t, "controller", http.MethodPatch, version+other.Key, map[string]any{"priority": 0}))
			requireP0IssueKept(t, rig.database, other.Key, before)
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
	writes := controllerSettingsWrites(brokerTestProject)
	routes := (&server{}).routes()
	if faults := uncoveredControllerRoutes(routes, writes); len(faults) > 0 {
		t.Fatalf("the cases do not match the routes that name the controller rule:\n%s", strings.Join(faults, "\n"))
	}
	// The control: a route that names the rule and has no case is reported, and so is a case whose
	// route names none.
	invented := apiRoute{routeRow: routeRow{Method: http.MethodPut, Pattern: "/api/v2/projects/{key}/invented", OAuthAlternative: controllerRule}}
	stray := controllerSettingsWrite{settingsWrite: settingsWrite{name: "a stray case"}, route: "PUT /api/v2/projects/{key}/stray"}
	if faults, want := uncoveredControllerRoutes(append(slices.Clone(routes), invented), append(slices.Clone(writes), stray)), []string{
		"PUT /api/v2/projects/{key}/invented: names the controller rule and has no case",
		"a stray case: its route PUT /api/v2/projects/{key}/stray names no controller rule",
	}; !slices.Equal(faults, want) {
		t.Fatalf("the coverage check with an invented route and a stray case reported %q, want %q", faults, want)
	}

	rig := newSettingsScopeRig(t)
	rig.saySession("controller", brokerTestProject, brokerTestSession)
	revision := int64(1)
	rig.publishRevision(t, brokerTestProject, new(brokerTestSession), revision)
	for _, write := range writes {
		t.Run(write.name, func(t *testing.T) {
			write.setup(t, rig)
			requireTaken(t, "the same write with the binding left alone", rig.send(t, "controller", write.method, write.path, write.body), write.status)

			write.setup(t, rig)
			before := settingsEvents(t, rig, brokerTestProject)
			// The binding comes back whatever the case's answer, so a failed case leaves the next
			// one the controller it starts from.
			defer func() {
				revision++
				rig.publishRevision(t, brokerTestProject, new(brokerTestSession), revision)
			}()
			replaced := false
			rig.served.afterControllerAdmitted = func(context.Context) {
				if replaced {
					return
				}
				replaced = true
				revision++
				rig.publishRevision(t, brokerTestProject, new("replacement-controller-session"), revision)
			}
			refused := rig.send(t, "controller", write.method, write.path, write.body)
			rig.served.afterControllerAdmitted = nil
			if !replaced {
				t.Fatalf("the controller rule admitted nothing: status=%d body=%s", refused.Code, refused.Body.String())
			}
			requireSettingsRefusal(t, "the write of a replaced controller", refused)
			if after := settingsEvents(t, rig, brokerTestProject); after != before {
				t.Fatalf("the refused write appended %d events", after-before)
			}
		})
	}
}

func TestControllerReplacementDoesNotDiscardRateLimit(t *testing.T) {
	t.Parallel()
	rig := newSettingsScopeRig(t)
	rig.saySession("controller", brokerTestProject, brokerTestSession)
	rig.publishRevision(t, brokerTestProject, new(brokerTestSession), 1)
	limits := ratelimit.New(rig.database.Pool)
	var recordErr error
	marked := false
	rig.served.afterControllerAdmitted = func(ctx context.Context) {
		rig.publishRevision(t, brokerTestProject, new("replacement-controller-session"), 2)
		ctx = store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error {
			marked = true
			return nil
		})
		recordErr = limits.Record(ctx, "controller-replacement-test", time.Minute)
	}
	refused := rig.send(t, "controller", http.MethodPut, "/api/v1/projects/"+brokerTestProject+"/default-assignee", map[string]any{"assignee": "bob"})
	rig.served.afterControllerAdmitted = nil
	requireSettingsRefusal(t, "replaced controller's setting", refused)
	if recordErr != nil {
		t.Fatalf("recording the rate limit failed: %v", recordErr)
	}
	if !marked {
		t.Fatal("the rate-limit record did not run the ordinary before-commit step")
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
	rig.saySession("controller", brokerTestProject, brokerTestSession)
	rig.publishRevision(t, brokerTestProject, new(brokerTestSession), 1)
	path := "/api/v2/projects/" + brokerTestProject
	send := func(key string, assignee string) *httptest.ResponseRecorder {
		req := rig.caller.presenting(t, http.MethodPatch, path, "controller", map[string]any{"default_assignee": assignee})
		req.Header.Set("Idempotency-Key", key)
		return rig.serve(req)
	}
	requireTaken(t, "keyed write with the controller unchanged", send("controller-control", brokerTestPerson), http.StatusOK)
	var committed bool
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select committed_at is not null from request_keys where idempotency_key = $1`, "controller-control",
	).Scan(&committed); err != nil || !committed {
		t.Fatalf("the keyed controller write's commit mark = %t, error %v; want true", committed, err)
	}
	before := settingsEvents(t, rig, brokerTestProject)
	rig.served.afterControllerAdmitted = func(context.Context) {
		rig.publishRevision(t, brokerTestProject, new("replacement-controller-session"), 2)
	}
	refused := send("controller-replaced", "bob")
	rig.served.afterControllerAdmitted = nil
	requireSettingsRefusal(t, "keyed write after controller replacement", refused)
	if after := settingsEvents(t, rig, brokerTestProject); after != before {
		t.Fatalf("the refused keyed write appended %d events", after-before)
	}
}

func TestUnchangedRankOrderStillRechecksTheController(t *testing.T) {
	t.Parallel()
	rig := newSettingsScopeRig(t)
	rig.saySession("controller", brokerTestProject, brokerTestSession)
	rig.publishRevision(t, brokerTestProject, new(brokerTestSession), 1)
	path := "/api/v2/projects/" + brokerTestProject + "/delivery-rank-order"
	body := map[string]any{"rank_order": "board_rank_alone"}
	requireTaken(t, "set initial order", rig.send(t, "controller", http.MethodPut, path, body), http.StatusOK)
	before := settingsEvents(t, rig, brokerTestProject)
	rig.served.afterControllerAdmitted = func(context.Context) {
		rig.publishRevision(t, brokerTestProject, new("replacement-controller-session"), 2)
	}
	refused := rig.send(t, "controller", http.MethodPut, path, body)
	rig.served.afterControllerAdmitted = nil
	requireSettingsRefusal(t, "unchanged order after controller replacement", refused)
	if after := settingsEvents(t, rig, brokerTestProject); after != before {
		t.Fatalf("the unchanged write appended %d events", after-before)
	}
}

// A credential named for one project that is no controller still makes an ordinary write in
// another public project, as it did before the controller rule: the rule narrows nothing but the
// settings writes and P0 writes it admits.
func TestANamedCredentialStillWritesAnotherPublicProject(t *testing.T) {
	t.Parallel()
	rig := newSettingsScopeRig(t)
	rig.saySession("no-role", brokerTestProject, "roleless-session")
	created := rig.send(t, "no-role", http.MethodPost, "/api/v1/issues", controllerIssueBody(otherControllerProject, "Ordinary work filed across projects", nil))
	issue := createdIssue(t, "an ordinary create in another public project", created)
	if issue.Project != otherControllerProject {
		t.Fatalf("created issue %+v, want one in %s", issue, otherControllerProject)
	}
	commented := rig.send(t, "no-role", http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"title": "Ordinary work renamed across projects"})
	requireTaken(t, "an ordinary update in another public project", commented, http.StatusOK)
}

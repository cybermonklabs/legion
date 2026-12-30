//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	veiledProject = "VEILED"
	keptProject   = "KEPT"
	secretProject = "SECRET"

	lossFullMember    = "loss-full@example.com"
	lossLimitedMember = "loss-limited@example.com"
	lossWorkflow      = "example-org/example-repo/.github/workflows/nightly.yaml@refs/heads/main"
)

type projectLoss struct {
	name         string
	answer       func(jkt string) ciphertoken.Introspection
	listed, lost []string
}

func (loss projectLoss) before(answer ciphertoken.Introspection) ciphertoken.Introspection {
	answer.Projects, answer.OmittedProjects = loss.listed, nil
	return answer
}

func (loss projectLoss) after(answer ciphertoken.Introspection) ciphertoken.Introspection {
	answer.Projects, answer.OmittedProjects = nil, loss.lost
	for _, project := range loss.listed {
		if !slices.Contains(loss.lost, project) {
			answer.Projects = append(answer.Projects, project)
		}
	}
	return answer
}

func personsToken(person, scope string) func(string) ciphertoken.Introspection {
	return func(jkt string) ciphertoken.Introspection {
		answer := apitest.LiveNamedToken(jkt)
		answer.Person, answer.ProjectScope = person, scope
		return answer
	}
}

func projectLosses() []projectLoss {
	one, two := []string{veiledProject}, []string{keptProject, veiledProject}
	return []projectLoss{
		{name: "a workflow's named token", listed: one, lost: one, answer: func(jkt string) ciphertoken.Introspection {
			answer := apitest.LiveJobNamedToken(jkt)
			answer.Service = lossWorkflow
			return answer
		}},
		{name: "a cluster account's named token", listed: one, lost: one, answer: apitest.LiveJobNamedToken},
		{name: "a full member's named token", listed: one, lost: one, answer: personsToken(lossFullMember, ciphertoken.ProjectScopeNamed)},
		{name: "a limited member's named token", listed: one, lost: one, answer: personsToken(lossLimitedMember, ciphertoken.ProjectScopeNamed)},
		{name: "a full member's person token", listed: one, lost: one, answer: personsToken(lossFullMember, ciphertoken.ProjectScopePerson)},
		{name: "a limited member's person token", listed: one, lost: one, answer: personsToken(lossLimitedMember, ciphertoken.ProjectScopePerson)},
		{name: "a limited member's person token that keeps a project", listed: two, lost: one, answer: personsToken(lossLimitedMember, ciphertoken.ProjectScopePerson)},
		{name: "a limited member's person token that lost both its projects", listed: two, lost: two, answer: personsToken(lossLimitedMember, ciphertoken.ProjectScopePerson)},
	}
}

func lossNamed(t *testing.T, name string) projectLoss {
	t.Helper()
	losses := projectLosses()
	at := slices.IndexFunc(losses, func(loss projectLoss) bool { return loss.name == name })
	if at < 0 {
		t.Fatalf("no loss is named %q", name)
	}
	return losses[at]
}

func (loss projectLoss) of(project string) projectLoss {
	loss.listed, loss.lost = []string{project}, []string{project}
	return loss
}

func seedLossMembers(t *testing.T, database *store.Store, deps core.Deps, public string) {
	t.Helper()
	testserver.SeedMember(t, database, deps, lossFullMember, "full", veiledProject)
	testserver.SeedMember(t, database, deps, lossLimitedMember, "restricted", veiledProject)
	if public != "" {
		testserver.SeedMember(t, database, deps, lossLimitedMember, "restricted", public)
	}
}

type gateAnswer struct {
	status  int
	code    string
	reached bool
}

func (answer gateAnswer) String() string {
	if answer.reached {
		return "the handler"
	}
	return fmt.Sprintf("%d %s", answer.status, answer.code)
}

func refusalCode(response *httptest.ResponseRecorder) string {
	var body struct {
		Code string `json:"code"`
	}
	if response.Code < http.StatusBadRequest || json.Unmarshal(response.Body.Bytes(), &body) != nil {
		return ""
	}
	return body.Code
}

type gateTarget struct {
	name string
	ids  map[string]string
}

type gateWalk struct {
	rig     *testserver.PrivateProjectRig
	routes  []core.ApiRouteForTest
	targets []gateTarget
}

func newGateWalk(t *testing.T) *gateWalk {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	walk := &gateWalk{rig: rig, routes: api.ServerRoutesForTest(rig.Served)}
	for _, project := range []string{veiledProject, keptProject, secretProject} {
		if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
	}
	for _, project := range []string{apitest.BrokerTestProject, veiledProject, keptProject, secretProject, ""} {
		target := gateTarget{name: project, ids: map[string]string{}}
		for _, kind := range sweepKinds {
			switch {
			case project != "":
				target.ids[kind] = rig.SweepMake(t, project, kind)[0]
			case kind == "issues":
				target.ids[kind] = apitest.MissingIssue
			case kind == "projects":
				target.ids[kind] = apitest.MissingProject
			default:
				target.ids[kind] = uuid.NewString()
			}
		}
		if project == "" {
			target.name = "nothing"
		}
		walk.targets = append(walk.targets, target)
	}
	seedLossMembers(t, rig.Database, rig.Deps, apitest.BrokerTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, lossLimitedMember, "restricted", keptProject)
	for _, project := range []string{veiledProject, keptProject, secretProject} {
		testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, project)
	}
	return walk
}

func (walk *gateWalk) each(t *testing.T, visit func(route core.ApiRouteForTest, target gateTarget, send func(token string) gateAnswer)) {
	t.Helper()
	for _, route := range walk.routes {
		name := route.Method + " " + route.Pattern
		route.Handler = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Reached", "yes")
			w.WriteHeader(http.StatusNoContent)
		}
		mux := http.NewServeMux()
		mux.Handle(name, api.ServerRouteHandlerForTest(walk.rig.Served, route))
		kind := sweepKind(strings.Replace(route.Pattern, "/api/v2/", "/api/v1/", 1))
		targets := walk.targets
		if kind == "" {
			targets = []gateTarget{{name: "no object"}}
		}
		for _, target := range targets {
			path := route.Pattern
			if kind != "" {
				path = sweepPath(path, target.ids[kind])
			}
			path = testserver.ReadOnlyProbePath(path)
			visit(route, target, func(token string) gateAnswer {
				request := walk.rig.Caller.Presenting(t, route.Method, path, token, testserver.RouteProbePayload(route))
				request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
				response := httptest.NewRecorder()
				mux.ServeHTTP(response, request)
				return gateAnswer{status: response.Code, code: refusalCode(response), reached: response.Header().Get("Reached") != ""}
			})
		}
	}
}

func TestALostProjectOpensNoRouteForAWorkflow(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, lossNamed(t, "a workflow's named token"))
}

func TestALostProjectOpensNoRouteForAClusterAccount(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, lossNamed(t, "a cluster account's named token"))
}

func TestALostProjectOpensNoRouteForAFullMembersNamedToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, lossNamed(t, "a full member's named token"))
}

func TestALostProjectOpensNoRouteForALimitedMembersNamedToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, lossNamed(t, "a limited member's named token"))
}

func TestALostProjectOpensNoRouteForAFullMembersPersonToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, lossNamed(t, "a full member's person token"))
}

func TestALostProjectOpensNoRouteForALimitedMembersPersonToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, lossNamed(t, "a limited member's person token"))
}

func TestALostProjectOpensNoRouteForALimitedMemberWhoKeepsAProject(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, lossNamed(t, "a limited member's person token that keeps a project"))
}

func TestALostProjectOpensNoRouteForALimitedMemberWhoLostBothProjects(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, lossNamed(t, "a limited member's person token that lost both its projects"))
}

func walkTheRoutesAfterALoss(t *testing.T, loss projectLoss) {
	t.Helper()
	walk := newGateWalk(t)
	deployments, projects := 0, 0
	for _, route := range walk.routes {
		switch route.Scope {
		case core.ScopeDeploymentForTest:
			deployments++
		case core.ScopeProjectForTest:
			projects++
		}
	}
	if deployments == 0 || projects == 0 {
		t.Fatalf("the table holds %d writes of the deployment and %d of a project, so the walk proves nothing", deployments, projects)
	}
	const held, lost = "before-the-loss", "after-the-loss"
	walk.rig.Broker.Says(held, loss.before(loss.answer(walk.rig.Caller.Jkt)))
	walk.rig.Broker.Says(lost, loss.after(loss.answer(walk.rig.Caller.Jkt)))
	reached, refused := 0, 0
	walk.each(t, func(route core.ApiRouteForTest, target gateTarget, send func(string) gateAnswer) {
		before, after := send(held), send(lost)
		if before.reached {
			reached++
		} else {
			refused++
		}
		ofTheLost := slices.Contains(loss.lost, target.name)
		if after == before || ofTheLost && !after.reached {
			return
		}
		t.Errorf("%s: %s %s at %s: %s before the loss and %s after it", loss.name, route.Method, route.Pattern, target.name, before, after)
	})
	if reached == 0 || refused == 0 {
		t.Fatalf("before the loss %d requests of %s reached a handler and %d were refused, so the walk proves nothing", reached, loss.name, refused)
	}
	t.Logf("before the loss %d requests of %s reached a handler and %d were refused", reached, loss.name, refused)
}

func TestATokenThatNeverNamedAProjectIsHeldToNone(t *testing.T) {
	t.Parallel()
	walk := newGateWalk(t)
	person := personsToken(lossFullMember, ciphertoken.ProjectScopeNamed)(walk.rig.Caller.Jkt)
	person.Projects = nil
	walk.rig.Broker.Says("account", apitest.PersonlessAccountToken(walk.rig.Caller.Jkt))
	walk.rig.Broker.Says("person", person)
	held := func(answer gateAnswer) bool {
		return answer.code == apicode.ProjectScope.V1Name() || answer.code == apicode.ProjectScopeDeployment.V1Name()
	}
	bound, deployments := map[core.ApiVersionForTest]int{}, 0
	walk.each(t, func(route core.ApiRouteForTest, target gateTarget, send func(string) gateAnswer) {
		if held(send(apitest.ScopedToken)) {
			bound[route.Version]++
		}
		for _, caller := range []string{"account", "person"} {
			answer := send(caller)
			if held(answer) {
				t.Errorf("%s %s at %s answers the %s that never named a project %s", route.Method, route.Pattern, target.name, caller, answer)
			}
			if answer.reached && route.Scope == core.ScopeDeploymentForTest {
				deployments++
			}
		}
	})
	if bound[core.ApiV1] == 0 || bound[core.ApiV2] == 0 || deployments == 0 {
		t.Fatalf("a token of one project was held to it %d times on v1 and %d on v2, and %d writes of the deployment were allowed, so the walk proves nothing",
			bound[core.ApiV1], bound[core.ApiV2], deployments)
	}
	t.Logf("a token of one project was held to it %d times on v1 and %d on v2; %d writes of the deployment were allowed", bound[core.ApiV1], bound[core.ApiV2], deployments)
}

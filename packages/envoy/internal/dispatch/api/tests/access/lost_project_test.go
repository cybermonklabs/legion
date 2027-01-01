//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	answer.Projects, answer.IssuedProjects = loss.listed, nil
	return answer
}

func (loss projectLoss) after(answer ciphertoken.Introspection) ciphertoken.Introspection {
	answer.Projects, answer.IssuedProjects = []string{}, loss.listed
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
		{name: "a full member's named token", listed: one, lost: one, answer: personsToken(lossFullMember, cipheroauth.ProjectScopeNamed)},
		{name: "a limited member's named token", listed: one, lost: one, answer: personsToken(lossLimitedMember, cipheroauth.ProjectScopeNamed)},
		{name: "a full member's person token", listed: one, lost: one, answer: personsToken(lossFullMember, cipheroauth.ProjectScopePerson)},
		{name: "a limited member's person token", listed: one, lost: one, answer: personsToken(lossLimitedMember, cipheroauth.ProjectScopePerson)},
		{name: "a limited member's person token that keeps a project", listed: two, lost: one, answer: personsToken(lossLimitedMember, cipheroauth.ProjectScopePerson)},
		{name: "a limited member's person token that lost both its projects", listed: two, lost: two, answer: personsToken(lossLimitedMember, cipheroauth.ProjectScopePerson)},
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

// OpenFilled publishes the fixture through the storetest template's sync.Once.
// The targets and digest are read only after it returns.
var lossGateFixture struct {
	targets []gateTarget
	digest  string
}

func newGateWalk(t *testing.T, version core.ApiVersionForTest) *gateWalk {
	t.Helper()
	if apitest.InSideBySideRun() {
		rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
		targets := fillGateTargets(t, rig)
		seedGateAccess(t, rig)
		return gateWalkFrom(t, rig, targets, version)
	}
	database := storetest.OpenFilled(t, storetest.Filled{
		Key: "access cases' lost-project route targets",
		Fill: storetest.WithFillTurnChecks(t, func(ctx context.Context, database *store.Store) error {
			testserver.FillPrivateProjectFixture(t, database, func(rig *testserver.PrivateProjectRig) {
				lossGateFixture.targets = fillGateTargets(t, rig)
				seedGateAccess(t, rig)
				testserver.AwaitSettledDocuments(t, database)
			})
			if t.Failed() {
				return fmt.Errorf("the lost-project fixture server did not stop cleanly")
			}
			var err error
			lossGateFixture.digest, err = gateFixtureDigest(ctx, database)
			return err
		}),
	})
	rig := testserver.NewPrivateProjectRigOnFixture(t, database)
	got, err := gateFixtureDigest(t.Context(), database)
	if err != nil {
		t.Fatalf("read the lost-project fixture copy: %v", err)
	}
	if got != lossGateFixture.digest {
		t.Fatalf("lost-project fixture copy digest %s differs from fill digest %s", got, lossGateFixture.digest)
	}
	t.Logf("lost-project fixture copy matches fill digest %s", got)
	return gateWalkFrom(t, rig, lossGateFixture.targets, version)
}

func gateFixtureDigest(ctx context.Context, database *store.Store) (string, error) {
	// Tables and populated materialized views have composite rows. Sequences
	// expose their current value and called flag as individual columns.
	var tables string
	err := database.Pool.QueryRow(ctx, `
		select coalesce(string_agg(format(
			$sql$select %L as relation, coalesce(jsonb_agg(body order by body::text collate "C"), '[]'::jsonb) as rows
				from (%s) as relation_rows$sql$,
			format('%I.%I', n.nspname, c.relname),
			case c.relkind
				when 'S' then format(
					$sequence$select jsonb_build_object('last_value', last_value, 'is_called', is_called) as body
					from %I.%I$sequence$, n.nspname, c.relname)
				else format(
					$table$select to_jsonb(fixture_row.*) as body from only %I.%I as fixture_row$table$,
					n.nspname, c.relname)
			end
		), ' union all ' order by n.nspname, c.relname), '')
		from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'm', 'S') and c.relispopulated
		  and left(n.nspname, 3) <> 'pg_' and n.nspname <> 'information_schema'
	`).Scan(&tables)
	if err != nil {
		return "", fmt.Errorf("list the loss fixture relations: %w", err)
	}
	if tables == "" {
		return "", fmt.Errorf("the loss fixture contains no relations")
	}
	var digest string
	err = database.Pool.QueryRow(ctx, `
		select encode(sha256(convert_to(jsonb_object_agg(relation, rows)::text, 'UTF8')), 'hex')
		from (`+tables+`) as fixture_rows
	`).Scan(&digest)
	if err != nil {
		return "", fmt.Errorf("digest the loss fixture rows: %w", err)
	}
	return digest, nil
}

func gateWalkFrom(t *testing.T, rig *testserver.PrivateProjectRig, targets []gateTarget, version core.ApiVersionForTest) *gateWalk {
	t.Helper()
	walk := &gateWalk{rig: rig}
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		switch route.Version {
		case version:
			walk.routes = append(walk.routes, route)
		case core.ApiV1, core.ApiV2:
		default:
			t.Fatalf("%s %s is of version %d, which no test walks", route.Method, route.Pattern, route.Version)
		}
	}
	missing := gateTarget{name: "nothing", ids: make(map[string]string, len(sweepKinds))}
	for _, kind := range sweepKinds {
		switch kind {
		case "issues":
			missing.ids[kind] = apitest.MissingIssue
		case "projects":
			missing.ids[kind] = apitest.MissingProject
		default:
			missing.ids[kind] = uuid.NewString()
		}
	}
	walk.targets = append(slices.Clone(targets), missing)
	return walk
}

func seedGateAccess(t *testing.T, rig *testserver.PrivateProjectRig) {
	t.Helper()
	seedLossMembers(t, rig.Database, rig.Deps, apitest.BrokerTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, lossLimitedMember, "restricted", keptProject)
	for _, project := range []string{veiledProject, keptProject, secretProject} {
		testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, project)
	}
}

func fillGateTargets(t *testing.T, rig *testserver.PrivateProjectRig) []gateTarget {
	t.Helper()
	for _, project := range []string{veiledProject, keptProject, secretProject} {
		if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
	}
	var targets []gateTarget
	for _, project := range []string{apitest.BrokerTestProject, veiledProject, keptProject, secretProject} {
		target := gateTarget{name: project, ids: map[string]string{}}
		for _, kind := range sweepKinds {
			target.ids[kind] = rig.SweepMake(t, project, kind)[0]
		}
		targets = append(targets, target)
	}
	return targets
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

func TestALostProjectOpensNoV1RouteForAWorkflow(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV1, lossNamed(t, "a workflow's named token"))
}

func TestALostProjectOpensNoV2RouteForAWorkflow(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV2, lossNamed(t, "a workflow's named token"))
}

func TestALostProjectOpensNoV1RouteForAClusterAccount(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV1, lossNamed(t, "a cluster account's named token"))
}

func TestALostProjectOpensNoV2RouteForAClusterAccount(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV2, lossNamed(t, "a cluster account's named token"))
}

func TestALostProjectOpensNoV1RouteForAFullMembersNamedToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV1, lossNamed(t, "a full member's named token"))
}

func TestALostProjectOpensNoV2RouteForAFullMembersNamedToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV2, lossNamed(t, "a full member's named token"))
}

func TestALostProjectOpensNoV1RouteForALimitedMembersNamedToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV1, lossNamed(t, "a limited member's named token"))
}

func TestALostProjectOpensNoV2RouteForALimitedMembersNamedToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV2, lossNamed(t, "a limited member's named token"))
}

func TestALostProjectOpensNoV1RouteForAFullMembersPersonToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV1, lossNamed(t, "a full member's person token"))
}

func TestALostProjectOpensNoV2RouteForAFullMembersPersonToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV2, lossNamed(t, "a full member's person token"))
}

func TestALostProjectOpensNoV1RouteForALimitedMembersPersonToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV1, lossNamed(t, "a limited member's person token"))
}

func TestALostProjectOpensNoV2RouteForALimitedMembersPersonToken(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV2, lossNamed(t, "a limited member's person token"))
}

func TestALostProjectOpensNoV1RouteForALimitedMemberWhoKeepsAProject(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV1, lossNamed(t, "a limited member's person token that keeps a project"))
}

func TestALostProjectOpensNoV2RouteForALimitedMemberWhoKeepsAProject(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV2, lossNamed(t, "a limited member's person token that keeps a project"))
}

func TestALostProjectOpensNoV1RouteForALimitedMemberWhoLostBothProjects(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV1, lossNamed(t, "a limited member's person token that lost both its projects"))
}

func TestALostProjectOpensNoV2RouteForALimitedMemberWhoLostBothProjects(t *testing.T) {
	t.Parallel()
	walkTheRoutesAfterALoss(t, core.ApiV2, lossNamed(t, "a limited member's person token that lost both its projects"))
}

func walkTheRoutesAfterALoss(t *testing.T, version core.ApiVersionForTest, loss projectLoss) {
	t.Helper()
	walk := newGateWalk(t, version)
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
	planted := false
	reached, refused := 0, 0
	walk.each(t, func(route core.ApiRouteForTest, target gateTarget, send func(string) gateAnswer) {
		before, after := send(held), send(lost)
		if !planted && target.name == "nothing" && !before.reached {
			planted = true
			after.status, after.code = http.StatusTeapot, "access-response-control"
		}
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

func TestAnAccountThatNeverNamedAProjectIsHeldToNoneOnV1(t *testing.T) {
	t.Parallel()
	holdATokenWithoutAProjectToNone(t, newGateWalk(t, core.ApiV1), apitest.PersonlessAccountToken)
}

func TestAnAccountThatNeverNamedAProjectIsHeldToNoneOnV2(t *testing.T) {
	t.Parallel()
	holdATokenWithoutAProjectToNone(t, newGateWalk(t, core.ApiV2), apitest.PersonlessAccountToken)
}

func TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV1Part1(t *testing.T) {
	t.Parallel()
	holdAPersonsTokenWithoutAProjectToNone(t, core.ApiV1)
}

func TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV1Part2(t *testing.T) {
	t.Parallel()
	holdAPersonsTokenWithoutAProjectToNone(t, core.ApiV1)
}

func TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV2Part1(t *testing.T) {
	t.Parallel()
	holdAPersonsTokenWithoutAProjectToNone(t, core.ApiV2)
}

func TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV2Part2(t *testing.T) {
	t.Parallel()
	holdAPersonsTokenWithoutAProjectToNone(t, core.ApiV2)
}

func TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV2Part3(t *testing.T) {
	t.Parallel()
	holdAPersonsTokenWithoutAProjectToNone(t, core.ApiV2)
}

func personsTokenWalkTests(version core.ApiVersionForTest) []func(*testing.T) {
	if version == core.ApiV1 {
		return []func(*testing.T){
			TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV1Part1,
			TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV1Part2,
		}
	}
	return []func(*testing.T){
		TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV2Part1,
		TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV2Part2,
		TestAPersonsTokenThatNeverNamedAProjectIsHeldToNoneOnV2Part3,
	}
}

func holdAPersonsTokenWithoutAProjectToNone(t *testing.T, version core.ApiVersionForTest) {
	t.Helper()
	tests := personsTokenWalkTests(version)
	part := testPartOf(t, len(tests), tests)
	walk := newGateWalk(t, version)
	share := make([]core.ApiRouteForTest, 0, len(walk.routes)/len(tests)+1)
	for at := part; at < len(walk.routes); at += len(tests) {
		share = append(share, walk.routes[at])
	}
	walk.routes = share
	holdATokenWithoutAProjectToNone(t, walk, personsToken(lossFullMember, cipheroauth.ProjectScopeNamed))
}

func holdATokenWithoutAProjectToNone(t *testing.T, walk *gateWalk, token func(jkt string) ciphertoken.Introspection) {
	t.Helper()
	const never = "a-token-that-never-named-a-project"
	answer := token(walk.rig.Caller.Jkt)
	answer.Projects = nil
	walk.rig.Broker.Says(never, answer)
	held := func(answer gateAnswer) bool {
		return answer.code == apicode.ProjectScope.V1Name() || answer.code == apicode.ProjectScopeDeployment.V1Name()
	}
	planted := false
	bound, deployments := 0, 0
	walk.each(t, func(route core.ApiRouteForTest, target gateTarget, send func(string) gateAnswer) {
		if held(send(apitest.ScopedToken)) {
			bound++
		}
		answer := send(never)
		if !planted && route.Scope != core.ScopeDeploymentForTest {
			planted = true
			answer = gateAnswer{status: http.StatusTeapot, code: apicode.ProjectScope.V1Name()}
		}
		if held(answer) {
			t.Errorf("%s %s at %s answers a token that never named a project %s", route.Method, route.Pattern, target.name, answer)
		}
		if answer.reached && route.Scope == core.ScopeDeploymentForTest {
			deployments++
		}
	})
	if bound == 0 || deployments == 0 {
		t.Fatalf("a token of one project was held to it %d times, and %d writes of the deployment were allowed, so the walk proves nothing", bound, deployments)
	}
	t.Logf("a token of one project was held to it %d times; %d writes of the deployment were allowed", bound, deployments)
}

//go:build testhooks

package access_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const veiledTitle = "Bramblecote is not for everyone"

type lossTour struct {
	*testserver.RouteTour
	caller *testserver.BrokerCaller
	deps   core.Deps
	told   int
	open   map[string]bool
}

func newLossTour(t *testing.T) *lossTour {
	t.Helper()
	tour := testserver.NewRouteTour(t)
	walk := &lossTour{RouteTour: tour, caller: testserver.NewBrokerCaller(t), deps: *api.ServerDepsForTest(tour.Served), open: map[string]bool{}}
	for _, filed := range []struct {
		path string
		body map[string]any
	}{
		{"/api/v1/projects", map[string]any{"key": veiledProject, "name": veiledTitle}},
		{"/api/v1/issues", map[string]any{"project": veiledProject, "title": veiledTitle}},
	} {
		if created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, filed.path, filed.body, "alice"); created.Code != http.StatusCreated {
			t.Fatalf("POST %s: status=%d body=%s", filed.path, created.Code, created.Body.String())
		}
	}
	seedLossMembers(t, tour.Database, walk.deps, "")
	return walk
}

func (walk *lossTour) setUp(t *testing.T, step testserver.TourStep) testserver.TourRequest {
	t.Helper()
	apitest.AccessWrite(t, walk.Database, "make "+veiledProject+" public", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, walk.deps.Events, veiledProject, model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	_, request := step.SetupMethod(t, walk.RouteTour)
	testserver.MakeProjectPrivate(t, walk.Database, walk.deps, veiledProject)
	return request
}

func lossTourSteps() []testserver.TourStep {
	return slices.DeleteFunc(testserver.TourSteps(), func(step testserver.TourStep) bool { return step.SetupIsolated != nil })
}

func (walk *lossTour) send(t *testing.T, route core.ApiRouteForTest, request testserver.TourRequest, caller *testserver.BrokerCaller, answer ciphertoken.Introspection) *httptest.ResponseRecorder {
	t.Helper()
	walk.told++
	token := fmt.Sprintf("a-token-of-the-loss-%d", walk.told)
	walk.BrokerSays(token, answer)
	request.As = testserver.TourCaller{Token: token, Broker: caller}
	key := ""
	if route.Method != http.MethodGet {
		key = uuid.NewString()
	}
	return walk.Send(t, route, request, key)
}

func (walk *lossTour) compare(t *testing.T, step testserver.TourStep, loss projectLoss, tokenOf func(testserver.TourRequest) (*testserver.BrokerCaller, ciphertoken.Introspection)) (allowed, named bool) {
	t.Helper()
	route := walk.StepRoute(t, step)
	request := walk.setUp(t, step)
	caller, answer := tokenOf(request)
	after := walk.send(t, route, request, caller, loss.after(answer))
	if after.Code < http.StatusBadRequest && route.Method != http.MethodGet {
		request = walk.setUp(t, step)
		caller, answer = tokenOf(request)
	}
	before := walk.send(t, route, request, caller, loss.before(answer))
	if before.Code != after.Code || refusalCode(before) != refusalCode(after) {
		t.Errorf("%s by %s: %d %s before the loss and %d %s after it", step.NameMethod(), loss.name,
			before.Code, strings.TrimSpace(before.Body.String()), after.Code, strings.TrimSpace(after.Body.String()))
	}
	names := func(answered *httptest.ResponseRecorder) bool {
		return strings.Contains(answered.Body.String(), veiledProject) || strings.Contains(answered.Body.String(), veiledTitle)
	}
	switch {
	case !names(after):
	case route.Sight == core.SightUntilPrivateForTest && names(before):
		walk.open[route.Method+" "+route.Pattern] = true
	default:
		t.Errorf("%s by %s names the lost project after the loss: %d %s", step.NameMethod(), loss.name, after.Code, strings.TrimSpace(after.Body.String()))
	}
	return before.Code < http.StatusBadRequest, names(before)
}

func walkTheHandlersAfterALoss(t *testing.T, name string) {
	t.Helper()
	losses := projectLosses()
	at := slices.IndexFunc(losses, func(loss projectLoss) bool { return loss.name == name })
	if at < 0 {
		t.Fatalf("the walk knows no loss of %s", name)
	}
	loss, walk := losses[at], newLossTour(t)
	allowed, refused, named := 0, 0, 0
	for _, step := range lossTourSteps() {
		passed, told := walk.compare(t, step, loss, func(testserver.TourRequest) (*testserver.BrokerCaller, ciphertoken.Introspection) {
			return walk.caller, loss.answer(walk.caller.Jkt)
		})
		if passed {
			allowed++
		} else {
			refused++
		}
		if told {
			named++
		}
	}
	if allowed == 0 || refused == 0 || named == 0 {
		t.Fatalf("before the loss %d requests were allowed, %d refused, and %d answers named the project, so the walk proves nothing", allowed, refused, named)
	}
	t.Logf("before the loss %d requests were allowed, %d refused, and %d answers named the project; %d routes that hold no row to a project name it before and after: %q",
		allowed, refused, named, len(walk.open), slices.Sorted(maps.Keys(walk.open)))
}

func TestTheHandlersTreatAWorkflowThatLostItsProjectAsBefore(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t, "a workflow's named token")
}

func TestTheHandlersTreatAFullMembersNamedTokenThatLostItsProjectAsBefore(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t, "a full member's named token")
}

func TestTheHandlersTreatALimitedMembersNamedTokenThatLostItsProjectAsBefore(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t, "a limited member's named token")
}

func TestTheHandlersTreatAFullMembersPersonTokenThatLostItsProjectAsBefore(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t, "a full member's person token")
}

func TestTheHandlersTreatALimitedMembersPersonTokenThatLostItsProjectAsBefore(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t, "a limited member's person token")
}

func TestTheHandlersGiveAStepsOwnTokenNoMoreAfterALoss(t *testing.T) {
	t.Parallel()
	walk := newLossTour(t)
	loss := projectLoss{name: "the step's own token", listed: []string{veiledProject}, lost: []string{veiledProject}}
	compared, daemons := 0, 0
	for _, step := range lossTourSteps() {
		route := walk.StepRoute(t, step)
		request := walk.setUp(t, step)
		own, told := walk.BrokerAnswer(request.As.Token)
		if request.As.Broker == nil || !told || own.ProjectScope != ciphertoken.ProjectScopeNamed && own.ProjectScope != ciphertoken.ProjectScopePerson {
			continue
		}
		compared++
		walk.compare(t, step, loss, func(request testserver.TourRequest) (*testserver.BrokerCaller, ciphertoken.Introspection) {
			answer, _ := walk.BrokerAnswer(request.As.Token)
			return request.As.Broker, answer
		})
		if route.Method == http.MethodGet || !slices.Contains(strings.Fields(own.Scope), ciphertoken.ScopeLegionStatus) {
			continue
		}
		daemons++
		lost := own
		lost.Projects, lost.OmittedProjects = nil, own.Projects
		if answered := walk.send(t, route, request, request.As.Broker, lost); answered.Code < http.StatusBadRequest {
			t.Errorf("%s by a daemon that lost its own project: %d %s, want a refusal", step.NameMethod(), answered.Code, strings.TrimSpace(answered.Body.String()))
		}
	}
	if compared == 0 || daemons == 0 {
		t.Fatalf("the tour holds %d steps under a broker token, %d of them a daemon's writes, so the walk proves nothing", compared, daemons)
	}
	t.Logf("compared %d steps, %d of them a daemon's writes; %d routes that hold no row to a project name it before and after: %q",
		compared, daemons, len(walk.open), slices.Sorted(maps.Keys(walk.open)))
}

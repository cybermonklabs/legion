//go:build testhooks

package access_test

import (
	"fmt"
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
	caller *testserver.BrokerCaller
	ready  map[*testserver.RouteTour]bool
	told   int
}

func newLossTour(t *testing.T) *lossTour {
	t.Helper()
	return &lossTour{caller: testserver.NewBrokerCaller(t), ready: map[*testserver.RouteTour]bool{}}
}

func (walk *lossTour) setUp(t *testing.T, step testserver.TourStep, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
	t.Helper()
	if walk.ready[tour] {
		apitest.AccessWrite(t, tour.Database, "make "+veiledProject+" public", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, api.ServerDepsForTest(tour.Served).Events, veiledProject, model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
			return err
		})
	}
	tour, request := step.SetupMethod(t, tour)
	if !walk.ready[tour] {
		walk.ready[tour] = true
		for _, filed := range []struct{ path, project, title string }{{"/api/v1/projects", "", ""}, {"/api/v1/issues", veiledProject, veiledTitle}} {
			body := map[string]any{"key": veiledProject, "name": veiledTitle}
			if filed.project != "" {
				body = map[string]any{"project": filed.project, "title": filed.title}
			}
			if created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, filed.path, body, "alice"); created.Code != http.StatusCreated {
				t.Fatalf("POST %s: status=%d body=%s", filed.path, created.Code, created.Body.String())
			}
		}
		seedLossMembers(t, tour.Database, *api.ServerDepsForTest(tour.Served), "")
	}
	testserver.MakeProjectPrivate(t, tour.Database, *api.ServerDepsForTest(tour.Served), veiledProject)
	return tour, request
}

func (walk *lossTour) send(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest, request testserver.TourRequest, caller *testserver.BrokerCaller, answer ciphertoken.Introspection) *httptest.ResponseRecorder {
	t.Helper()
	walk.told++
	token := fmt.Sprintf("a-token-of-the-loss-%d", walk.told)
	tour.BrokerSays(token, answer)
	request.As = testserver.TourCaller{Token: token, Broker: caller}
	key := ""
	if route.Method != http.MethodGet {
		key = uuid.NewString()
	}
	return tour.Send(t, route, request, key)
}

func (walk *lossTour) compare(t *testing.T, step testserver.TourStep, tour *testserver.RouteTour, loss projectLoss, tokenOf func(testserver.TourRequest, *testserver.RouteTour) (*testserver.BrokerCaller, ciphertoken.Introspection)) (allowed, named bool) {
	t.Helper()
	route := tour.StepRoute(t, step)
	stepTour, request := walk.setUp(t, step, tour)
	caller, answer := tokenOf(request, stepTour)
	after := walk.send(t, stepTour, route, request, caller, loss.after(answer))
	if after.Code < http.StatusBadRequest && route.Method != http.MethodGet {
		stepTour, request = walk.setUp(t, step, tour)
		caller, answer = tokenOf(request, stepTour)
	}
	before := walk.send(t, stepTour, route, request, caller, loss.before(answer))
	if before.Code != after.Code || refusalCode(before) != refusalCode(after) {
		t.Errorf("%s by %s: %d %s before the loss and %d %s after it", step.NameMethod(), loss.name,
			before.Code, strings.TrimSpace(before.Body.String()), after.Code, strings.TrimSpace(after.Body.String()))
	}
	names := func(answered *httptest.ResponseRecorder) bool {
		return strings.Contains(answered.Body.String(), veiledProject) || strings.Contains(answered.Body.String(), veiledTitle)
	}
	if names(after) {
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
	loss, walk, tour := losses[at], newLossTour(t), testserver.NewRouteTour(t)
	allowed, refused, named := 0, 0, 0
	for _, step := range testserver.TourSteps() {
		passed, told := walk.compare(t, step, tour, loss, func(testserver.TourRequest, *testserver.RouteTour) (*testserver.BrokerCaller, ciphertoken.Introspection) {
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
	t.Logf("before the loss %d requests were allowed, %d refused, and %d answers named the project", allowed, refused, named)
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
	walk, tour := newLossTour(t), testserver.NewRouteTour(t)
	loss := projectLoss{name: "the step's own token", listed: []string{veiledProject}, lost: []string{veiledProject}}
	compared, daemons := 0, 0
	for _, step := range testserver.TourSteps() {
		route := tour.StepRoute(t, step)
		stepTour, request := walk.setUp(t, step, tour)
		own, told := stepTour.BrokerAnswer(request.As.Token)
		if request.As.Broker == nil || !told || own.ProjectScope != ciphertoken.ProjectScopeNamed && own.ProjectScope != ciphertoken.ProjectScopePerson {
			continue
		}
		compared++
		walk.compare(t, step, tour, loss, func(request testserver.TourRequest, tour *testserver.RouteTour) (*testserver.BrokerCaller, ciphertoken.Introspection) {
			answer, _ := tour.BrokerAnswer(request.As.Token)
			return request.As.Broker, answer
		})
		if route.Method == http.MethodGet || !slices.Contains(strings.Fields(own.Scope), ciphertoken.ScopeLegionStatus) {
			continue
		}
		daemons++
		lost := own
		lost.Projects, lost.OmittedProjects = nil, own.Projects
		if answered := walk.send(t, stepTour, route, request, request.As.Broker, lost); answered.Code < http.StatusBadRequest {
			t.Errorf("%s by a daemon that lost its own project: %d %s, want a refusal", step.NameMethod(), answered.Code, strings.TrimSpace(answered.Body.String()))
		}
	}
	if compared == 0 || daemons == 0 {
		t.Fatalf("the tour holds %d steps under a broker token, %d of them a daemon's writes, so the walk proves nothing", compared, daemons)
	}
	t.Logf("compared %d steps, %d of them a daemon's writes", compared, daemons)
}

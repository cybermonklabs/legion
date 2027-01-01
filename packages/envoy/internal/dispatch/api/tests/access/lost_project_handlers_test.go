//go:build testhooks

package access_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const veiledTitle = "Bramblecote is not for everyone"

const lossTourParts = 24

type lossTally struct {
	allowed, refused, named int
	open                    map[string]bool
}

type lossTour struct {
	*testserver.RouteTour
	caller  *testserver.BrokerCaller
	deps    core.Deps
	told    int
	tallies map[string]*lossTally
}

type lossToken func(testserver.TourRequest) (*testserver.BrokerCaller, ciphertoken.Introspection)

// OpenFilled publishes this digest after the template's original setup has finished.
var lossTourFixtureDigest string

func newLossTour(t *testing.T) *lossTour {
	t.Helper()
	if apitest.InSideBySideRun() {
		tour := testserver.NewRouteTour(t)
		fillLossTour(t, tour)
		return lossTourFrom(t, tour)
	}
	database := storetest.OpenFilled(t, storetest.Filled{
		Key: "access cases' lost-project handler fixture",
		Fill: storetest.WithFillTurnChecks(t, func(ctx context.Context, database *store.Store) error {
			testserver.FillRouteTourFixture(t, database, func(tour *testserver.RouteTour) {
				fillLossTour(t, tour)
				testserver.AwaitSettledDocuments(t, database)
			})
			if t.Failed() {
				return fmt.Errorf("the lost-project fixture server did not stop cleanly")
			}
			var err error
			lossTourFixtureDigest, err = gateFixtureDigest(ctx, database)
			if err != nil {
				return err
			}
			changed, err := database.Pool.Exec(ctx, `update projects set name = name || ' changed' where key = $1`, veiledProject)
			if err != nil || changed.RowsAffected() != 1 {
				return fmt.Errorf("fixture control changed %d rows: %v", changed.RowsAffected(), err)
			}
			return nil
		}),
	})
	tour := testserver.NewRouteTourOnFixture(t, database, func(serving *store.Store) {
		got, err := gateFixtureDigest(t.Context(), serving)
		if err != nil {
			t.Fatalf("read the lost-project handler fixture copy: %v", err)
		}
		if got != lossTourFixtureDigest {
			t.Fatalf("lost-project handler fixture copy digest %s differs from fill digest %s", got, lossTourFixtureDigest)
		}
		t.Logf("lost-project handler fixture copy matches fill digest %s", got)
	})
	return lossTourFrom(t, tour)
}

func lossTourFrom(t *testing.T, tour *testserver.RouteTour) *lossTour {
	t.Helper()
	return &lossTour{RouteTour: tour, caller: testserver.NewBrokerCaller(t), deps: *api.ServerDepsForTest(tour.Served), tallies: map[string]*lossTally{}}
}

func fillLossTour(t *testing.T, tour *testserver.RouteTour) {
	t.Helper()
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
	seedLossMembers(t, tour.Database, *api.ServerDepsForTest(tour.Served), "")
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

func (walk *lossTour) visit(t *testing.T, step testserver.TourStep, losses []projectLoss) {
	t.Helper()
	route, request, fresh := walk.StepRoute(t, step), walk.setUp(t, step), true
	send := func(token lossToken, told func(ciphertoken.Introspection) ciphertoken.Introspection) *httptest.ResponseRecorder {
		if !fresh {
			request = walk.setUp(t, step)
		}
		caller, answer := token(request)
		answered := walk.send(t, route, request, caller, told(answer))
		fresh = answered.Code >= http.StatusBadRequest || route.Method == http.MethodGet
		return answered
	}
	for _, loss := range losses {
		token := func(testserver.TourRequest) (*testserver.BrokerCaller, ciphertoken.Introspection) {
			return walk.caller, loss.answer(walk.caller.Jkt)
		}
		after, before := send(token, loss.after), send(token, loss.before)
		walk.compare(t, step, route, loss.name, before, after)
	}
	if request.As.Broker == nil {
		return
	}
	own, told := walk.BrokerAnswer(request.As.Token)
	if !told {
		t.Fatalf("%s: the auth service knows nothing of the step's own token", step.NameMethod())
	}
	if own.ProjectScope != cipheroauth.ProjectScopeNamed && own.ProjectScope != cipheroauth.ProjectScopePerson {
		return
	}
	token := func(request testserver.TourRequest) (*testserver.BrokerCaller, ciphertoken.Introspection) {
		answer, _ := walk.BrokerAnswer(request.As.Token)
		return request.As.Broker, answer
	}
	loss := projectLoss{listed: []string{veiledProject}, lost: []string{veiledProject}}
	after := send(token, loss.after)
	if route.Method == http.MethodGet || !slices.Contains(strings.Fields(own.Scope), cipheroauth.ScopeLegionStatus) {
		walk.compare(t, step, route, "the step's own token", send(token, loss.before), after)
		return
	}
	lostItsOwn := send(token, func(answer ciphertoken.Introspection) ciphertoken.Introspection {
		answer.Projects, answer.IssuedProjects = []string{}, answer.Projects
		return answer
	})
	for _, answered := range []*httptest.ResponseRecorder{after, lostItsOwn} {
		if answered.Code < http.StatusBadRequest {
			t.Errorf("%s by a daemon that lost its project: %d %s, want a refusal", step.NameMethod(), answered.Code, strings.TrimSpace(answered.Body.String()))
		}
	}
}

func (walk *lossTour) compare(t *testing.T, step testserver.TourStep, route core.ApiRouteForTest, token string, before, after *httptest.ResponseRecorder) {
	t.Helper()
	tally := walk.tallies[token]
	if tally == nil {
		tally = &lossTally{open: map[string]bool{}}
		walk.tallies[token] = tally
	}
	names := func(answered *httptest.ResponseRecorder) bool {
		return strings.Contains(answered.Body.String(), veiledProject) || strings.Contains(answered.Body.String(), veiledTitle)
	}
	if refusalCode(before) == apicode.BrokerTokenNotASession.Name() {
		t.Fatalf("%s by %s: %s before the loss, so the walk proves nothing", step.NameMethod(), token, strings.TrimSpace(before.Body.String()))
	}
	if before.Code < http.StatusBadRequest {
		tally.allowed++
	} else {
		tally.refused++
	}
	if names(before) {
		tally.named++
	}
	readsEveryProject := slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool {
		return refusal.Condition == apicode.SearchCoverageOutOfReach
	})
	switch {
	case readsEveryProject:
		if after.Code != http.StatusNotFound || refusalCode(after) != apicode.NotFound.Name() {
			t.Errorf("%s by %s counts the items of every project after the loss: %d %s, want 404 %s", step.NameMethod(), token,
				after.Code, strings.TrimSpace(after.Body.String()), apicode.NotFound.Name())
		}
	case refusalCode(before) == apicode.SearchRecordNotYours.Name() && refusalCode(after) == apicode.SearchRecordNotFound.Name():
	case before.Code != after.Code || refusalCode(before) != refusalCode(after):
		t.Errorf("%s by %s: %d %s before the loss and %d %s after it", step.NameMethod(), token,
			before.Code, strings.TrimSpace(before.Body.String()), after.Code, strings.TrimSpace(after.Body.String()))
	}
	switch {
	case !names(after):
	case route.Sight == core.SightUntilPrivateForTest && names(before):
		tally.open[route.Method+" "+route.Pattern] = true
	default:
		t.Errorf("%s by %s names the lost project after the loss: %d %s", step.NameMethod(), token, after.Code, strings.TrimSpace(after.Body.String()))
	}
}

func walkTheHandlersAfterALoss(t *testing.T) {
	t.Helper()
	part := testPartOf(t, lossTourParts, lossTourTests())
	walk := newLossTour(t)
	losses := slices.DeleteFunc(projectLosses(), func(loss projectLoss) bool { return !slices.Equal(loss.listed, []string{veiledProject}) })
	visited := 0
	for index, step := range testserver.TourSteps() {
		if index%lossTourParts != part || step.SetupIsolated != nil {
			continue
		}
		visited++
		walk.visit(t, step, losses)
	}
	var all lossTally
	for name, tally := range walk.tallies {
		all.allowed, all.refused, all.named = all.allowed+tally.allowed, all.refused+tally.refused, all.named+tally.named
		t.Logf("%s, before the loss: %d requests allowed, %d refused, %d answers named the project; %d routes that hold no row to a project name it before and after: %q",
			name, tally.allowed, tally.refused, tally.named, len(tally.open), slices.Sorted(maps.Keys(tally.open)))
	}
	if all.allowed == 0 || all.refused == 0 || all.named == 0 {
		t.Fatalf("before the loss the %d steps had %d requests allowed, %d refused and %d answers that named the project, so the walk proves nothing", visited, all.allowed, all.refused, all.named)
	}
	t.Logf("visited %d steps", visited)
}

func TestTheHandlersTreatALostProjectAsBeforePart1(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart2(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart3(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart4(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart5(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart6(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart7(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart8(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart9(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart10(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart11(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart12(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart13(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart14(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart15(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart16(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart17(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart18(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart19(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart20(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart21(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart22(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart23(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func TestTheHandlersTreatALostProjectAsBeforePart24(t *testing.T) {
	t.Parallel()
	walkTheHandlersAfterALoss(t)
}

func lossTourTests() []func(*testing.T) {
	return []func(*testing.T){
		TestTheHandlersTreatALostProjectAsBeforePart1,
		TestTheHandlersTreatALostProjectAsBeforePart2,
		TestTheHandlersTreatALostProjectAsBeforePart3,
		TestTheHandlersTreatALostProjectAsBeforePart4,
		TestTheHandlersTreatALostProjectAsBeforePart5,
		TestTheHandlersTreatALostProjectAsBeforePart6,
		TestTheHandlersTreatALostProjectAsBeforePart7,
		TestTheHandlersTreatALostProjectAsBeforePart8,
		TestTheHandlersTreatALostProjectAsBeforePart9,
		TestTheHandlersTreatALostProjectAsBeforePart10,
		TestTheHandlersTreatALostProjectAsBeforePart11,
		TestTheHandlersTreatALostProjectAsBeforePart12,
		TestTheHandlersTreatALostProjectAsBeforePart13,
		TestTheHandlersTreatALostProjectAsBeforePart14,
		TestTheHandlersTreatALostProjectAsBeforePart15,
		TestTheHandlersTreatALostProjectAsBeforePart16,
		TestTheHandlersTreatALostProjectAsBeforePart17,
		TestTheHandlersTreatALostProjectAsBeforePart18,
		TestTheHandlersTreatALostProjectAsBeforePart19,
		TestTheHandlersTreatALostProjectAsBeforePart20,
		TestTheHandlersTreatALostProjectAsBeforePart21,
		TestTheHandlersTreatALostProjectAsBeforePart22,
		TestTheHandlersTreatALostProjectAsBeforePart23,
		TestTheHandlersTreatALostProjectAsBeforePart24,
	}
}

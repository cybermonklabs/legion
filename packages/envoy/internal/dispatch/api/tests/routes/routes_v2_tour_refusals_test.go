//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var tourRefusals = map[string][]testserver.TourRefusal{}

func v2RouteTourRefusalsAreListedOnTheirOperations(t *testing.T, table []core.ApiRouteForTest) {
	first := map[string]testserver.TourStep{}
	for _, step := range testserver.TourSteps() {
		if _, seen := first[step.Route()]; !seen {
			first[step.Route()] = step
		}
	}
	inTourWalkGroups(t, func(t *testing.T, group int, _ []testserver.TourStep) {
		tour := testserver.NewRouteTourServing(t, apptest.RegisterModules).Walking(table)
		contract := testserver.NewTourContract(t)
		tour.WalkRefusals(t, "tourRefusals", refusalGroup(tourRefusals, group, tourWalkGroups), first, tour.StepRoute, func(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest, request testserver.TourRequest, refusal testserver.TourRefusal) {
			if refusal.ExplicitResponse && apitest.OpenAPIAt(contract.At(route.Pattern).Document, "paths", route.Pattern,
				strings.ToLower(route.Method), "responses", strconv.Itoa(refusal.Code.Status())) == nil {
				t.Errorf("%s %s does not declare a response at %d", route.Method, route.Pattern, refusal.Code.Status())
			}
			contract.HoldRefusal(t, route, tour, request, refusal.Code)
		})
	})
}

func refusalGroup(refusals map[string][]testserver.TourRefusal, group, groups int) map[string][]testserver.TourRefusal {
	routes := slices.Sorted(maps.Keys(refusals))
	walk := map[string][]testserver.TourRefusal{}
	for index := group; index < len(routes); index += groups {
		walk[routes[index]] = refusals[routes[index]]
	}
	return walk
}

func refusalCommandPersonalToken(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	request.As = testserver.TourBearer(testserver.PersonalTokenOwnedBy(t, tour.Database, apitest.CommandWitnessAlice, model.ScopePerson, model.ScopeApprove))
	return request
}

func refusalWholeBody(body map[string]any) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		request.Body = body
		return request
	}
}

func refusalPath(name, value string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		request.Path = maps.Clone(request.Path)
		request.Path[name] = value
		return request
	}
}

func refusalQuery(name, value string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		request.Query = apitest.WithQueryValue(request.Query, name, value)
		return request
	}
}

func refusalReversedWindow(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	query := url.Values{}
	for key, values := range request.Query {
		query[key] = slices.Clone(values)
	}
	now := time.Now().UTC()
	query.Set("from", now.Add(-time.Hour).Format(time.RFC3339))
	query.Set("to", now.Add(-2*time.Hour).Format(time.RFC3339))
	request.Query = query
	return request
}

func refusalQueryReplaced(name, value string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		query := url.Values{name: {value}}
		for key, values := range request.Query {
			if key != name {
				query[key] = slices.Clone(values)
			}
		}
		request.Query = query
		return request
	}
}

func refusalAsBob(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request.As = testserver.TourPerson("bob")
	return request
}

func refusalUnprovenSession(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request.As = testserver.TourBearer("agent-token")
	request.Body = map[string]any{"actor": map[string]any{"kind": "session", "id": request.Path["session_id"]}}
	return request
}

func refusalHeader(name, value string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		request.Header = request.Header.Clone()
		if request.Header == nil {
			request.Header = http.Header{}
		}
		request.Header.Set(name, value)
		return request
	}
}

func refusalAnotherSession(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	token := "a-tour-token-for-a-person-" + uuid.NewString()
	tour.BrokerSays(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
	request.As = testserver.TourCaller{Token: token, Broker: caller}
	request.Query = apitest.WithQueryValue(request.Query, "session", "session-tour-another")
	return request
}

func refusalSessionOfAnotherPerson(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	session := "session-tour-of-another-person-" + uuid.NewString()
	if _, err := access.TieSession(t.Context(), tour.Database.Pool, session, "another-person-of-the-tour@d.example", access.ProofHeld); err != nil {
		t.Fatalf("tie %s to another person: %v", session, err)
	}
	request.Query = apitest.WithQueryValue(request.Query, "session", session)
	return request
}

func eventIDsPastCap() string {
	ids := make([]string, core.MaxEventIDsForTest+1)
	for i := range ids {
		ids[i] = strconv.Itoa(i + 1)
	}
	return strings.Join(ids, ",")
}

const tourHeldPlan = "# Plan\n\nThe step the tour plans.\n\nA step the tour suggests.\n"

func refusalWriteToHeldPlan(aim func(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue, plan model.Artifact) (map[string]string, any)) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		issue := tour.Issue(t)
		plan := tour.IssueDocument(t, issue.Key, "plan.md", tourHeldPlan)
		request.Path, request.Body = aim(t, tour, issue, plan)
		request.As = testserver.TourPerson("alice")
		testserver.ActivateTaskTeam(t, testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As})
		return request
	}
}

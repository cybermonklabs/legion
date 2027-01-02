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

const tourRefusalGroups = 3

// TestV2RouteTourRefusalsAreListedOnTheirOperations1 and the two after it send the tour's refusals
// to the composed routes, a third each (v2RouteTourRefusalsAreListedOnTheirOperations). They are
// tests of their own, since the clock of one test runs on while a part of it waits for a free slot.
func TestV2RouteTourRefusalsAreListedOnTheirOperations1(t *testing.T) {
	t.Parallel()
	v2RouteTourRefusalsAreListedOnTheirOperations(t, tableInventory(t, apptest.ReadOnlyTable()), 0, tourRefusalGroups)
}

// TestV2RouteTourRefusalsAreListedOnTheirOperations2 sends the second third.
func TestV2RouteTourRefusalsAreListedOnTheirOperations2(t *testing.T) {
	t.Parallel()
	v2RouteTourRefusalsAreListedOnTheirOperations(t, tableInventory(t, apptest.ReadOnlyTable()), 1, tourRefusalGroups)
}

// TestV2RouteTourRefusalsAreListedOnTheirOperations3 sends the last third.
func TestV2RouteTourRefusalsAreListedOnTheirOperations3(t *testing.T) {
	t.Parallel()
	v2RouteTourRefusalsAreListedOnTheirOperations(t, tableInventory(t, apptest.ReadOnlyTable()), 2, tourRefusalGroups)
}

func v2RouteTourRefusalsAreListedOnTheirOperations(t *testing.T, inventory routeInventory, group, groups int) {
	refusals := maps.Clone(tourRefusals)
	maps.DeleteFunc(refusals, func(route string, _ []testserver.TourRefusal) bool { return !inventory.sends(route) })
	first := map[string]testserver.TourStep{}
	for _, step := range inventory.sentSteps() {
		if _, seen := first[step.Route()]; !seen {
			first[step.Route()] = step
		}
	}
	tour := inventory.routeTour(t)
	contract := testserver.NewTourContractOver(t, inventory.document)
	tour.WalkRefusals(t, "tourRefusals", refusalGroup(refusals, group, groups), first, tour.StepRoute, func(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest, request testserver.TourRequest, refusal testserver.TourRefusal) {
		if refusal.ExplicitResponse && apitest.OpenAPIAt(contract.At(route.Pattern).Document, "paths", route.Pattern,
			strings.ToLower(route.Method), "responses", strconv.Itoa(refusal.Code.Status())) == nil {
			t.Errorf("%s %s does not declare a response at %d", route.Method, route.Pattern, refusal.Code.Status())
		}
		contract.HoldRefusal(t, route, tour, request, refusal.Code)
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

func refusalAfterInTheOrderOfHeartbeats(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request.Query = apitest.WithQueryValue(apitest.WithQueryValue(request.Query, "sort", "-last_seen"), "after", "ses_tour")
	return request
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

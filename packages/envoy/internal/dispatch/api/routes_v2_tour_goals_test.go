package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("goals", goalTourSteps) }

func goalTourSteps() []tourStep {
	missing := []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	start := func(t *testing.T, tour *routeTour) tourRequest {
		issue := tour.issue(t)
		return tourRequest{
			Path: map[string]string{"key": issue.Key},
			Body: goalStartInput{SessionID: new("goal-tour-" + issue.Key)},
			As:   tourPerson("alice"),
		}
	}
	startGoal := func(t *testing.T, tour *routeTour) (tourRequest, goalAnswer) {
		t.Helper()
		req := start(t, tour)
		put := tour.stepRoute(t, tourStep{Method: http.MethodPut, Pattern: "/issues/{key}/goal"})
		got := tour.send(t, put, req, "")
		if got.Code != http.StatusOK {
			t.Fatalf("start goal in route tour: %d %s", got.Code, got.Body)
		}
		return req, decodeBody[goalAnswer](t, got)
	}
	return []tourStep{
		{Method: http.MethodPut, Pattern: "/issues/{key}/goal", Status: http.StatusOK, Setup: start, Missing: missing},
		{Method: http.MethodGet, Pattern: "/issues/{key}/goal", Status: http.StatusOK, Missing: missing,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				req, _ := startGoal(t, tour)
				return tourRequest{Path: req.Path, As: req.As}
			},
		},
		{Method: http.MethodDelete, Pattern: "/issues/{key}/goal", Status: http.StatusOK, Missing: missing,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				req, goal := startGoal(t, tour)
				return tourRequest{Path: req.Path, Query: url.Values{"goal_id": {goal.Goal.ID}}, As: req.As}
			},
		},
		{Method: http.MethodGet, Pattern: "/sessions/{id}/goals", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				_, goal := startGoal(t, tour)
				return tourRequest{Path: map[string]string{"id": *goal.Goal.Holder.SessionID}, As: tourPerson("alice")}
			},
		},
		{Method: http.MethodPost, Pattern: "/goals/{goal_id}/local-ends", Status: http.StatusOK,
			Missing: []tourMissing{{Param: "goal_id", Value: "894fdce0-e8b1-4660-94e6-8fbfc7d97f76", Code: apicode.GoalNotFound}},
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				_, goal := startGoal(t, tour)
				caller := newBrokerCaller(t)
				answer := personScopedTokenAnswer(caller.jkt)
				answer.Session = *goal.Goal.Holder.SessionID
				token := "tour-goal-holder-" + goal.Goal.ID
				tour.brokerTokens.Says(token, answer)
				return tourRequest{
					Path: map[string]string{"goal_id": goal.Goal.ID},
					Body: goalLocalEndInput{SessionID: answer.Session, Kind: "drop", HostGoalID: "tour-host-goal"},
					As:   tourCaller{Token: token, Broker: caller},
				}
			},
		},
	}
}

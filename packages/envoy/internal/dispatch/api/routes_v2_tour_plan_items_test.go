package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("plan-items", planItemsTourSteps) }

func planItemsTourSteps() []tourStep {
	missing := []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	setup := func(t *testing.T, tour *routeTour) tourRequest {
		issue := tour.issue(t)
		plan := createIssueDocument(t, tour.handler, issue.Key, "plan.md", ":::plan_task{#check}\nCheck the output.\n:::\n")
		awaitSettled(t, tour.database, plan.ID)
		return tourRequest{Path: map[string]string{"key": issue.Key}, As: tourPerson("alice")}
	}
	write := func(t *testing.T, tour *routeTour) tourRequest {
		request := setup(t, tour)
		request.Key = uuid.NewString()
		request.Body = planUpdateInput{Note: new("Verified the output."), Changes: []planItemChange{{BlockID: "check", Revision: 1}}}
		return request
	}
	history := func(t *testing.T, tour *routeTour) tourRequest {
		request := write(t, tour)
		route := tour.stepRoute(t, tourStep{Method: http.MethodPost, Pattern: "/issues/{key}/plan-updates"})
		if got := tour.send(t, route, request, ""); got.Code != http.StatusOK {
			t.Fatalf("write check-in: %d %s", got.Code, got.Body)
		}
		return tourRequest{Path: request.Path, As: request.As}
	}
	return []tourStep{
		{Method: http.MethodGet, Pattern: "/issues/{key}/items", Status: http.StatusOK, Setup: history, Missing: missing},
		{Method: http.MethodGet, Pattern: "/issues/{key}/plan-updates", Status: http.StatusOK, Setup: history, Missing: missing},
		{Method: http.MethodPost, Pattern: "/issues/{key}/plan-updates", Status: http.StatusOK, Setup: write, Missing: missing},
	}
}

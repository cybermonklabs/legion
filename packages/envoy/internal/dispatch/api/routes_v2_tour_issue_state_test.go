//go:build testhooks

package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("issue-state", issueStateTourSteps) }

func issueStateTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodPut, Pattern: "/issues/{key}/state", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			return tourRequest{Path: map[string]string{"key": issue.Key}, Body: map[string]any{
				"state": "backlog", "reason": "Keep the state and its reason together.",
			}, As: tourPerson("alice")}
		},
		Missing: []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
	}}
}

//go:build testhooks

package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { addTourSteps("node-operations", nodeOperationsTourSteps) }

func nodeOperationsTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodPost, Pattern: "/issues/{key}/node-operations", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			sent := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
				map[string]any{"body": "Every write keeps its order."}, "alice")
			if sent.Code != http.StatusCreated {
				t.Fatalf("seed the requirement's source for the tour: %d %s", sent.Code, sent.Body.String())
			}
			return tourRequest{
				Path: map[string]string{"key": issue.Key},
				Body: map[string]any{"ops": []map[string]any{{
					"op": "create", "kind": "requirement", "text": "Writes keep their order.",
					"under": "dispatch://" + issue.Key + "/message/" + decodeBody[model.Message](t, sent).ID,
				}}},
				As: tourPerson("alice"),
			}
		},
		Missing: []tourMissing{{Param: "key", Value: "NOPE-9", Code: apicode.IssueNotFound}},
	}, {
		Method: http.MethodGet, Pattern: "/issues/{key}/requirements", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"key": tour.issue(t).Key}, As: tourPerson("alice")}
		},
		Missing: []tourMissing{{Param: "key", Value: "NOPE-9", Code: apicode.IssueNotFound}},
	}}
}

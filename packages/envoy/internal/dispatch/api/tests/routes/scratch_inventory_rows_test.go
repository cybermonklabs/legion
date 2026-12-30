//go:build testhooks

package routes_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var scratchInventoryRows = moduleRows{
	tour: []testserver.TourStep{
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/scratch-remarks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"key": tour.Project(t)}, As: testserver.TourPerson("alice")}
			},
			Missing: []testserver.TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}},
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/scratch-remarks", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{
					Path: map[string]string{"key": tour.Issue(t).Key}, Body: map[string]any{"body": "A remark of the tour."}, As: testserver.TourPerson("alice"),
				}
			},
			Missing: []testserver.TourMissing{{Param: "key", Value: "NOPE-9", Code: apicode.IssueNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/scratch-name", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{
					Path: map[string]string{"key": tour.Project(t)}, Body: map[string]any{"name": "A project the tour names"}, As: testserver.TourPerson("alice"),
				}
			},
			Missing: []testserver.TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}},
		},
	},
	drives: map[string]apitest.RowDrive{
		"GET /api/v1/projects/{key}/scratch-remarks": {Target: "/api/v1/projects/$project/scratch-remarks", Statement: apitest.StatementOf(`\bfrom\s+comments\b`)},
		"GET /api/v2/projects/{key}/scratch-remarks": {Target: "/api/v2/projects/$project/scratch-remarks", Statement: apitest.StatementOf(`\bfrom\s+comments\b`)},
	},
	asOf: []testserver.AsOfRow{
		{Route: "GET /api/v1/projects/{key}/scratch-remarks", Reads: func(*testserver.AsOfWorld) []apitest.AsOfRead {
			return []apitest.AsOfRead{{Target: "/api/v1/projects/" + apitest.AsOfProject + "/scratch-remarks"}}
		}},
		{Route: "GET /api/v2/projects/{key}/scratch-remarks", Reads: func(*testserver.AsOfWorld) []apitest.AsOfRead {
			return []apitest.AsOfRead{{Target: "/api/v2/projects/" + apitest.AsOfProject + "/scratch-remarks"}}
		}},
	},
	v1Creates: map[string]postCall{"POST /api/v1/issues/{key}/scratch-remarks": scratchRemark},
	v2Creates: map[string]v2CreateCall{"POST /api/v2/issues/{key}/scratch-remarks": {postCall: scratchRemark}},
}

var scratchRemark = postCall{succeeds: true, body: map[string]any{"body": "A remark whose node names its project."}}

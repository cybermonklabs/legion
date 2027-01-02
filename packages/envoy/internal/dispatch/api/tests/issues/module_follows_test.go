//go:build testhooks

package issues_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = issueKeyPathRowsByModule.Add("issueKeyPathRowsByModule", map[string][]issueKeyRow{
	"follows": {
		{
			route: "PUT /api/v2/follows/{follower}/{node}", field: "{node}", status: http.StatusNotFound, code: "ISSUE_NOT_FOUND",
			setup: func(_ *testing.T, _ *testserver.RouteTour, unborn string) testserver.TourRequest {
				return testserver.TourRequest{
					Path: map[string]string{"follower": apitest.TourSession, "node": unborn},
					Body: map[string]any{"kind": "issue", "state": "stopped"}, As: testserver.TourPerson("alice"),
				}
			},
		},
	},
})

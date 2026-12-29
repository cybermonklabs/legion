//go:build testhooks

package issues_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(issueKeyPathRowsByModule, "issueKeyPathRowsByModule", map[string]func() []issueKeyRow{
	"posts": func() []issueKeyRow {
		return []issueKeyRow{
			issueKeyPathRow("POST /api/v2/issues/{key}/notice-comments", http.StatusForbidden, "PROJECT_SCOPE", func(t *testing.T, tour *testserver.RouteTour, unborn string) testserver.TourRequest {
				request := testserver.OutageByItsDaemon(t, tour, projectOfKey(t, unborn), map[string]any{
					"body": "A notice on an issue not yet created.\n\n<!-- legion-outbox:7 -->", "actor": issueKeyDaemon(unborn),
				})
				request.Path = issueKeyPath(unborn)
				return request
			}),
		}
	},
})

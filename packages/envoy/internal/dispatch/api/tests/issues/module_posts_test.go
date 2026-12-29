//go:build testhooks

package issues_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(storedTextReads, "storedTextReads", map[string]storedTextRead{
	"GET /api/v2/comments/{id}": {also: []string{
		"/api/v2/comments/$blockReply?include=blocks", "/api/v2/comments/$footerComment?include=blocks",
		"/api/v2/comments/$pieceComment?include=blocks", "/api/v2/comments/$pieceReply",
	}, why: "the drive names a thread root, which answers no reply_block, and a comment that carries no footer"},
	"GET /api/v2/comments/{id}/corrections": {also: []string{"/api/v2/comments/$footerComment/corrections"},
		why: "the drive names a corrected comment whose kept body holds no HTML, which reads alike in both modes"},
})

var _ = issueKeyPathRowsByModule.Add("issueKeyPathRowsByModule", map[string][]issueKeyRow{
	"posts": {
		issueKeyPathRow("POST /api/v2/issues/{key}/notice-comments", http.StatusForbidden, "PROJECT_SCOPE", func(t *testing.T, tour *testserver.RouteTour, unborn string) testserver.TourRequest {
			request := testserver.OutageByItsDaemon(t, tour, projectOfKey(t, unborn), map[string]any{
				"body": "A notice on an issue not yet created.\n\n<!-- legion-outbox:7 -->", "actor": issueKeyDaemon(unborn),
			})
			request.Path = issueKeyPath(unborn)
			return request
		}),
	},
})

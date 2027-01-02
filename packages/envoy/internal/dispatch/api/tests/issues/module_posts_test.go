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
		"/api/v2/comments/$pieceComment?include=blocks", "/api/v2/comments/$pieceReply", "/api/v2/comments/$suggestion",
	}, why: "the drive names a thread root, which answers no reply_block and suggests no replacement, and a comment that carries no footer"},
	"GET /api/v2/comments/{id}/body": {also: []string{"/api/v2/comments/$footerComment/body", "/api/v2/comments/$pieceComment/body"},
		why: "the drive names a comment whose body holds no HTML and no U+FEFF, which reads alike in both modes and as a whole text or a piece"},
	"GET /api/v2/comments/{id}/corrections": {also: []string{"/api/v2/comments/$footerComment/corrections"},
		why: "the drive names a corrected comment whose kept body holds no HTML, which reads alike in both modes"},
})

var _ = apitest.AddRows(issueKeyPathAnswers, "issueKeyPathAnswers", map[string]issueKeyPathAnswer{
	"POST /api/v2/issues/{key}/notice-comments": {http.StatusForbidden, "NOTICE_DAEMON_REQUIRED"},
	"POST /api/internal/issues/{key}/notices":   {http.StatusForbidden, "NOTICE_DAEMON_REQUIRED"},
})

func noticeOnAnUnbornIssue(t *testing.T, tour *testserver.RouteTour, unborn string) testserver.TourRequest {
	request := testserver.OutageByItsDaemon(t, tour, projectOfKey(t, unborn), map[string]any{
		"body": "A notice on an issue not yet created.\n\n<!-- legion-outbox:7 -->", "actor": issueKeyDaemon(unborn),
	})
	request.Path = issueKeyPath(unborn)
	return request
}

var _ = issueKeyPathRowsByModule.Add("issueKeyPathRowsByModule", map[string][]issueKeyRow{
	"posts": {
		issueKeyPathRow("POST /api/v2/issues/{key}/notice-comments", http.StatusForbidden, "PROJECT_SCOPE", noticeOnAnUnbornIssue),
		issueKeyPathRow("POST /api/internal/issues/{key}/notices", http.StatusForbidden, "PROJECT_SCOPE", noticeOnAnUnbornIssue),
	},
})

var _ = issueKeyBodyRowsByModule.Add("issueKeyBodyRowsByModule", map[string][]issueKeyRow{
	"posts": {
		issueKeyAnswered("POST /api/v2/issues/{key}/comments", "under", http.StatusBadRequest, "UNDER_INPUT", fromStep("", pathIssueProject),
			setting(map[string]any{"under": "dispatch://$"})),
		issueKeyAnswered("POST /api/v2/artifacts/{id}/comments", "under", http.StatusBadRequest, "INVALID_COMMENT", fromStep("", noProject),
			setting(map[string]any{"under": "dispatch://$"})),
		issueKeyAnswered("POST /api/v2/issues/{key}/comments", "responds_to", http.StatusBadRequest, "UNDER_INPUT", fromStep("", pathIssueProject),
			setting(map[string]any{"responds_to": "dispatch://$"})),
		issueKeyAnswered("POST /api/v2/artifacts/{id}/comments", "responds_to", http.StatusBadRequest, "INVALID_COMMENT", fromStep("", noProject),
			setting(map[string]any{"responds_to": "dispatch://$"})),
		issueKeyAnswered("POST /api/v2/issues/{key}/comments", "after", http.StatusBadRequest, "INVALID_COMMENT", fromStep("", pathIssueProject),
			setting(map[string]any{"after": "dispatch://$"})),
		issueKeyAnswered("POST /api/v2/artifacts/{id}/comments", "after", http.StatusBadRequest, "INVALID_COMMENT", fromStep("", noProject),
			setting(map[string]any{"after": "dispatch://$"})),
	},
})

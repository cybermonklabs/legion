//go:build testhooks

package issues_test

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = issueKeyBodyRowsByModule.Add("issueKeyBodyRowsByModule", map[string][]issueKeyRow{
	"comments": {
		issueKeyAnswered("POST /api/v2/comments", "issue", http.StatusNotFound, "ISSUE_NOT_FOUND", fromStep("", bodyIssueProject),
			setting(map[string]any{"issue": "$"})),
		issueKeyAnswered("POST /api/v2/comments", "under", http.StatusBadRequest, "INVALID_INPUT", fromStep("", bodyIssueProject),
			setting(map[string]any{"under": "dispatch://$"})),
		issueKeyAnswered("POST /api/v2/comments", "responds_to", http.StatusBadRequest, "INVALID_INPUT", fromStep("", bodyIssueProject),
			setting(map[string]any{"responds_to": "dispatch://$"})),
		issueKeyAnswered("POST /api/v2/comments", "after", http.StatusBadRequest, "INVALID_INPUT", fromStep("", bodyIssueProject),
			setting(map[string]any{"after": "dispatch://$"})),
	},
})

func bodyIssueProject(request testserver.TourRequest) string {
	key := request.Body.(map[string]any)["issue"].(string)
	return key[:strings.LastIndex(key, "-")]
}

//go:build testhooks

package issues_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(issueKeyPathAnswers, "issueKeyPathAnswers", map[string]issueKeyPathAnswer{
	"PUT /api/v2/issues/{key}/runs/{run}/launches/{number}":             {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"DELETE /api/v2/issues/{key}/runs/{run}/launches/{number}":          {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"POST /api/v2/issues/{key}/runs/{run}/launches/{number}/task-text":  {http.StatusNotFound, "ISSUE_NOT_FOUND"},
	"PUT /api/v2/issues/{key}/runs/{run}/reports":                       {http.StatusNotFound, "ISSUE_NOT_FOUND"},
	"PUT /api/v2/issues/{key}/runs/{run}/report-returns/{receipt}":      {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"PUT /api/v2/issues/{key}/runs/{run}/report-applications/{receipt}": {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
})

var _ = issueKeyBodyRowsByModule.Add("issueKeyBodyRowsByModule", map[string][]issueKeyRow{
	"legion": {
		issueKeyAnswered("POST /api/v2/issues/{key}/parent-approvals", "divides", http.StatusConflict, "PARENT_APPROVAL_NEEDS_PERSON", fromStep("", pathIssueProject), setting(map[string]any{
			"divides": map[string]any{"r1": "dispatch://$/spec#b-r1"},
		})),
		issueKeyAnswered("POST /api/v2/issues/{key}/parent-approvals", "carries", http.StatusConflict, "PARENT_APPROVAL_NEEDS_PERSON", withVerification(fromStep("", pathIssueProject)), setting(map[string]any{
			"verification_version": 1, "carries": map[string]any{"c1": "dispatch://$/verification-md#b-c1"},
		})),
	},
})

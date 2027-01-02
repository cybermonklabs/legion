//go:build testhooks

package issues_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = issueKeyBodyRowsByModule.Add("issueKeyBodyRowsByModule", map[string][]issueKeyRow{
	"api": {
		issueKeyAnswered("PATCH /api/v2/me/marks", "items[].id", http.StatusNotFound, "ISSUE_NOT_FOUND", fromStep("named marks of several kinds", noProject),
			issueKeyOnly(map[string]any{"items": []any{map[string]any{"kind": "issue", "id": "$", "pinned": true}}})),
		issueKeyAnswered("PATCH /api/v2/me/marks", "filter.issue", http.StatusOK, "", fromStep("the narrowing read", noProject), setting(map[string]any{"filter.issue": "$"})),
		issueKeyWriting(issueKeyAnswered("POST /api/v2/projects/{key}/test-reports", "inventory.declarations[].checks[].issue", http.StatusCreated, "", fromStep("", pathProject),
			func(body map[string]any, unborn string) {
				report := apitest.TestReportBody(apitest.SpecResultsCommit, "main", "push", nil, apitest.TestReportDeclared{
					TestID: "TestACheckOfAnIssueNotYetCreated", File: "census_test.go", Issue: unborn, Block: "b-k1", Revision: 1, Outcome: "pass",
				})
				body["inventory"], body["outcomes"] = report["inventory"], report["outcomes"]
			}), "test_reports"),
	},
})

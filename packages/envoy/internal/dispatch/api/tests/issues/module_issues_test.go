//go:build testhooks

package issues_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(storedTextReads, "storedTextReads", map[string]storedTextRead{
	"GET /api/v2/issues/{key}": {
		atTheCut: []string{"/api/v2/issues/$issue?include=blocks,comment_count,open_asks,children,progress,approval_gate"},
		why:      "a past time answers none of the members that the drive asks for",
	},
	"GET /api/v2/projects/{key}/issues": {
		also:     []string{"/api/v2/projects/$project/issues?include=plan_facts&status=done&limit=50"},
		atTheCut: []string{"/api/v2/projects/$project/issues?limit=50"},
		why:      "a page carries the plans of its issues on request alone, and a past time answers no continued list, which the drive reads",
	},
	"GET /api/v2/issues": {also: []string{"/api/v2/issues?advances=$priority&limit=50", "/api/v2/issues?project=$project&include=plan_facts&status=done&limit=50"},
		atTheCut: []string{"/api/v2/issues?project=$project&limit=50", "/api/v2/issues?advances=$priority&limit=50"},
		why: "the drive reads the listing of a project, and a page of one priority's issues takes its keys from the stored membership; " +
			"a page carries the plans of its issues on request alone; " +
			"a past time answers no continued list, which the drive reads"},
	"GET /api/v2/issues/{key}/events": {also: []string{"/api/v2/issues/$closedIssue/events"},
		why: "the drive names an issue that stands open and was created with no reason for its components"},
	"GET /api/v2/issues/{key}/tree": {
		also: []string{"/api/v2/issues/$issue/tree?kind=issue", "/api/v2/issues/$issue/tree?view=plan", "/api/v2/issues/$issue/tree?view=conversation"},
		why:  "issue children, the Plan view and the conversation view answer their stored texts through reads of their own",
	},
})

var _ = issueKeyBodyRowsByModule.Add("issueKeyBodyRowsByModule", map[string][]issueKeyRow{
	"issues": {
		issueKeyAnswered("POST /api/v1/projects/{key}/delivery-rank", "returned[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"returned": []any{"$"}})),
		issueKeyAnswered("POST /api/v1/projects/{key}/delivery-rank", "starting[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"starting": []any{"$"}, "waiting": []any{"$"}})),
		issueKeyAnswered("POST /api/v1/projects/{key}/delivery-rank", "holding[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"holding": []any{"$"}})),
		issueKeyAnswered("POST /api/v1/projects/{key}/delivery-rank", "waiting[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"starting": []any{"$"}, "waiting": []any{"$"}})),
		issueKeyAnswered("POST /api/v1/delivery-rank", "issues[]", http.StatusOK, "", fromStep("", noProject), setting(map[string]any{"issues": []any{"$"}})),
		issueKeyRefused("POST /api/v2/issues", "parent", http.StatusBadRequest, "PARENT_INPUT", fromStep("", noProject), setting(map[string]any{"parent": "$"})),
		issueKeyRefused("POST /api/v2/issues", "needs", http.StatusBadRequest, "NEEDS_INPUT", fromStep("", noProject), setting(map[string]any{"needs": []any{"$"}})),
		issueKeyRefused("POST /api/v2/issues", "blocked_by", http.StatusBadRequest, "BLOCKED_BY_INPUT", fromStep("", noProject), setting(map[string]any{"blocked_by": []any{"$"}})),
		issueKeyRefused("PATCH /api/v2/issues/{key}", "parent", http.StatusBadRequest, "PARENT_INPUT", fromStep("", pathIssueProject), issueKeyOnly(map[string]any{"parent": "$"})),
		issueKeyAnswered("PATCH /api/v2/issues/{key}", "rank.after", http.StatusBadRequest, "RANK_INPUT", fromStep("", pathIssueProject), issueKeyOnly(map[string]any{"rank": map[string]any{"after": "$"}})),
		issueKeyAnswered("PATCH /api/v2/issues/{key}", "rank.before", http.StatusBadRequest, "RANK_INPUT", fromStep("", pathIssueProject), issueKeyOnly(map[string]any{"rank": map[string]any{"before": "$"}})),
		issueKeyRefused("PATCH /api/v2/issues/{key}", "needs", http.StatusBadRequest, "NEEDS_INPUT", fromStep("", pathIssueProject), issueKeyOnly(map[string]any{"needs": []any{"$"}})),
		issueKeyRefused("PATCH /api/v2/issues/{key}", "blocked_by", http.StatusBadRequest, "BLOCKED_BY_INPUT", fromStep("", pathIssueProject), issueKeyOnly(map[string]any{"blocked_by": []any{"$"}})),
		issueKeyRefused("PATCH /api/v2/issues/{key}", "milestones", http.StatusNotFound, "ISSUE_NOT_FOUND", fromStep("", pathIssueProject),
			issueKeyOnly(milestonePatch(firstMilestone, map[string]any{"name": "Evaluation", "issues": []any{"$"}}))),
		issueKeyRefused("PATCH /api/v2/issues/{key}", "needs_add[]", http.StatusBadRequest, "BLOCKED_BY_INPUT", fromStep("", pathIssueProject), issueKeyOnly(map[string]any{"needs_add": []any{"$"}})),
		issueKeyAnswered("PATCH /api/v2/issues/{key}", "needs_remove[]", http.StatusOK, "", fromStep("", pathIssueProject), issueKeyOnly(map[string]any{"needs_remove": []any{"$"}})),
		issueKeyAnswered("PATCH /api/v2/issues/{key}", "folded_into", http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED", fromStep("", pathIssueProject), issueKeyOnly(map[string]any{
			"status": "done", "folded_into": "$", "fold_reason": "The other issue holds this work.", "expected_sequence": 1,
		})),
		issueKeyValid(issueKeyRefused("PATCH /api/v2/issues/{key}", "folded_into", http.StatusBadRequest, "INVALID_ISSUE", foldTargetBase, setting(map[string]any{"folded_into": "$"}))),
		issueKeyAnswered("POST /api/v2/projects/{key}/delivery-rank", "returned[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"returned": []any{"$"}})),
		issueKeyAnswered("POST /api/v2/projects/{key}/delivery-rank", "starting[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"starting": []any{"$"}, "waiting": []any{"$"}})),
		issueKeyAnswered("POST /api/v2/projects/{key}/delivery-rank", "holding[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"holding": []any{"$"}})),
		issueKeyAnswered("POST /api/v2/projects/{key}/delivery-rank", "waiting[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"starting": []any{"$"}, "waiting": []any{"$"}})),
		issueKeyAnswered("POST /api/v2/delivery-rank", "issues[]", http.StatusOK, "", fromStep("", noProject), setting(map[string]any{"issues": []any{"$"}})),
		issueKeyRefused("POST /api/v2/issues/{key}/role-failures", "task_issue", http.StatusBadRequest, "INVALID_BODY", fromStep("", pathIssueProject),
			setting(map[string]any{"task": "@plan", "task_issue": "$"})),
		issueKeyRefused("POST /api/v2/issues/{key}/role-failures", "task", http.StatusBadRequest, "INVALID_BODY", fromStep("", pathIssueProject),
			setting(map[string]any{"task": "$/plan-md#produce@1"})),
		{route: "PUT /api/v2/issues/{key}/role-holder-session-set", field: "holders[].claim", status: http.StatusBadRequest, code: "INVALID_ROLE_HOLDER", base: fromStep("", pathIssueProject), mutate: func(body map[string]any, unborn string) {
			holders, _ := body["holders"].([]any)
			if len(holders) > 0 {
				holder, _ := holders[0].(map[string]any)
				holder["claim"] = testserver.ClaimTokenOf(unborn, "implementer")
			}
		}},
	},
})

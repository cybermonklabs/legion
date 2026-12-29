//go:build testhooks

package issues_test

import "net/http"

var _ = issueKeyBodyRowsByModule.Add("issueKeyBodyRowsByModule", map[string][]issueKeyRow{
	"api": {
		issueKeyAnswered("PATCH /api/v2/me/marks", "items[].id", http.StatusNotFound, "ISSUE_NOT_FOUND", fromStep("named marks of several kinds", noProject),
			issueKeyOnly(map[string]any{"items": []any{map[string]any{"kind": "issue", "id": "$", "pinned": true}}})),
		issueKeyAnswered("PATCH /api/v2/me/marks", "filter.issue", http.StatusOK, "", fromStep("the narrowing read", noProject), setting(map[string]any{"filter.issue": "$"})),
	},
})

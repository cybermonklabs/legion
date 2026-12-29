//go:build testhooks

package issues_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(issueKeyBodyRowsByModule, "issueKeyBodyRowsByModule", map[string]func() []issueKeyRow{
	"search": func() []issueKeyRow {
		return []issueKeyRow{
			issueKeyAnswered("POST /api/v1/search-records/{id}/opened-hits", "id", http.StatusConflict, "OPENED_HIT_NOT_AT_RANK", fromStep("", noProject),
				setting(map[string]any{"kind": "issue", "id": "$"})),
			issueKeyAnswered("POST /api/v2/search-records/{id}/opened-hits", "id", http.StatusConflict, "OPENED_HIT_NOT_AT_RANK", fromStep("", noProject),
				setting(map[string]any{"kind": "issue", "id": "$"})),
			issueKeyRefused("POST /api/v2/projects/{key}/related-searches", "exclude_issue", http.StatusBadRequest, "EXCLUDE_ISSUE_INPUT", fromStep("", pathProject), setting(map[string]any{"exclude_issue": "$"})),
			issueKeyRefused("POST /api/v2/projects/{key}/related-searches", "exclude_issues[]", http.StatusBadRequest, "EXCLUDE_ISSUE_INPUT", fromStep("", pathProject), setting(map[string]any{"exclude_issues": []any{"$"}})),
		}
	},
})

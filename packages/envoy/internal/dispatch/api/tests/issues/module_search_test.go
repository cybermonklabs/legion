//go:build testhooks

package issues_test

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(storedTextReads, "storedTextReads", map[string]storedTextRead{
	apitest.RelatedSearchesRead: {
		target: "/api/v2/projects/$project/related-searches",
		body:   relatedAsked,
		why:    "a read served over POST, which the read drive's registry of GET rows does not hold",
	},
})

var _ = issueKeyBodyRowsByModule.Add("issueKeyBodyRowsByModule", map[string][]issueKeyRow{
	"search": {
		issueKeyAnswered("POST /api/v1/search-records/{id}/opened-hits", "id", http.StatusConflict, "OPENED_HIT_NOT_AT_RANK", fromStep("", noProject),
			setting(map[string]any{"kind": "issue", "id": "$"})),
		issueKeyAnswered("POST /api/v2/search-records/{id}/opened-hits", "id", http.StatusConflict, "OPENED_HIT_NOT_AT_RANK", fromStep("", noProject),
			setting(map[string]any{"kind": "issue", "id": "$"})),
		issueKeyRefused("POST /api/v2/projects/{key}/related-searches", "exclude_issue", http.StatusBadRequest, "EXCLUDE_ISSUE_INPUT", fromStep("", pathProject), setting(map[string]any{"exclude_issue": "$"})),
		issueKeyRefused("POST /api/v2/projects/{key}/related-searches", "exclude_issues[]", http.StatusBadRequest, "EXCLUDE_ISSUE_INPUT", fromStep("", pathProject), setting(map[string]any{"exclude_issues": []any{"$"}})),
	},
})

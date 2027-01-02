//go:build testhooks

package issues_test

import "net/http"

var _ = issueKeyBodyRowsByModule.Add("issueKeyBodyRowsByModule", map[string][]issueKeyRow{
	"documents": {
		issueKeyRefused("POST /api/v2/folders", "issue", http.StatusNotFound, "ISSUE_NOT_FOUND", fromStep("", noProject), setting(map[string]any{"issue": "$"})),
	},
})

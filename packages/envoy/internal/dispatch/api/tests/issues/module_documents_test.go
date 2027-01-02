//go:build testhooks

package issues_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = issueKeyBodyRowsByModule.Add("issueKeyBodyRowsByModule", map[string][]issueKeyRow{
	"documents": {
		issueKeyRefused("POST /api/v2/folders", "issue", http.StatusNotFound, "ISSUE_NOT_FOUND", fromStep("", noProject), setting(map[string]any{"issue": "$"})),
	},
})

var _ = apitest.AddRows(storedTextReads, "storedTextReads", map[string]storedTextRead{
	"GET /api/v2/agents/{session_id}/artifacts": {
		atTheCut: []string{"/api/v2/agents/$session/artifacts?slug=$fileSlug"},
		why:      "a past time answers one file of a conversation, named by its slug",
	},
})

//go:build testhooks

package issues_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(storedTextReads, "storedTextReads", map[string]storedTextRead{
	"GET /api/v2/agents/{session_id}/artifacts": {
		atTheCut: []string{"/api/v2/agents/$session/artifacts?slug=$fileSlug"},
		why:      "a past time answers one file of a conversation, named by its slug",
	},
})

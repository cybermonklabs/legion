//go:build testhooks

package issues_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(storedTextReads, "storedTextReads", map[string]storedTextRead{
	"GET /api/v2/agents/{session_id}/listed-artifacts": {
		target: "/api/v2/agents/$session/listed-artifacts?slug=$fileSlug",
		why:    "at a past time the list of a conversation reads one file, which slug names",
	},
})

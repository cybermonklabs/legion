//go:build testhooks

package access_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/agents/{session_id}/messages": "HIDDEN's agent has no message in the walk's data; " + sightAgentRoutesHeldBy,
})

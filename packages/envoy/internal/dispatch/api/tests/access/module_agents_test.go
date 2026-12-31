//go:build testhooks

package access_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v1/agents/states":                      "the walk's server has no listener to list an agent; " + sightAgentRoutesHeldBy,
	"GET /api/v1/agents/pods":                        "the walk's server has no listener to list an agent; " + sightAgentRoutesHeldBy,
	"GET /api/v2/agents/states":                      "the walk's server has no listener to list an agent; " + sightAgentRoutesHeldBy,
	"GET /api/v2/agents/pods":                        "the walk's server has no listener to list an agent; " + sightAgentRoutesHeldBy,
	"GET /api/v1/agents/{session_id}/stream/history": "the walk's server has no agent conversation relay; " + sightAgentRoutesHeldBy,
	"GET /api/v2/agents/{session_id}/stream/history": "the walk's server has no agent conversation relay; " + sightAgentRoutesHeldBy,
})

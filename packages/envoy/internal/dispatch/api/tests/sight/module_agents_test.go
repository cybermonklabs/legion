//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AppendRows(&sendsARow, "sendsARow", apitest.Itself, []string{
	"GET /api/v2/agents/{session_id}/check-ins",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/v2/agents",
	"GET /api/v2/agents/pods",
	"GET /api/v2/agents/states",
	"GET /api/v2/agents/{session_id}/answers",
	"GET /api/v2/agents/{session_id}/stream/history",
	"GET /api/v2/known-sessions",
	"PATCH /api/v2/agents/{session_id}",
	"PATCH /api/v2/agents/{session_id}: a person's change of the model",
	"POST /api/v2/agents/{session_id}/interrupts",
	"POST /api/v2/agents/{session_id}/interrupts: a stop that withdraws a message",
	"POST /api/v2/agents/{session_id}/rewinds",
	"POST /api/v2/agents/{session_id}/rewinds: a take back that withdraws a message",
})

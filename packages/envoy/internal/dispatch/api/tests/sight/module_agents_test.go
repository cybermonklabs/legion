//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sendsARow, "sendsARow", map[string]bool{
	"GET /api/v2/agents/{session_id}/check-ins":                                    true,
	"GET /api/v2/agents":                                                           false,
	"GET /api/v2/agents/pods":                                                      false,
	"GET /api/v2/agents/states":                                                    false,
	"GET /api/v2/agents/{session_id}/answers":                                      false,
	"GET /api/v2/agents/{session_id}/stream/history":                               false,
	"GET /api/v2/known-sessions":                                                   false,
	"PATCH /api/v2/agents/{session_id}":                                            false,
	"POST /api/v2/agents/{session_id}/interrupts":                                  false,
	"POST /api/v2/agents/{session_id}/interrupts: a stop that withdraws a message": false,
})

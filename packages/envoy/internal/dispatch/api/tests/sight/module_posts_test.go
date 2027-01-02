//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sendsARow, "sendsARow", map[string]bool{
	"GET /api/v2/agents/{session_id}/comments":                  false,
	"GET /api/v2/agents/{session_id}/messages":                  false,
	"GET /api/v2/agents/{session_id}/messages: the unread ones": false,
	"POST /api/v2/agents/{session_id}/comments":                 false,
	"POST /api/v2/agents/{session_id}/messages":                 false,
	"POST /api/v2/broadcasts":                                   false,
})

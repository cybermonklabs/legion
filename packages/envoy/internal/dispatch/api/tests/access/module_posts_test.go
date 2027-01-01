//go:build testhooks

package access_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/v2/agents/{session_id}/comments",
	"GET /api/v2/agents/{session_id}/messages",
	"GET /api/v2/agents/{session_id}/messages: the unread ones",
	"POST /api/v2/agents/{session_id}/comments",
	"POST /api/v2/agents/{session_id}/messages",
	"POST /api/v2/broadcasts",
})

//go:build testhooks

package access_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/me/approval-mode":    "the caller's own approval mode for new command-bar conversations, no project's row",
	"GET /api/v2/settings/text-model": "the server's own setup, the same for every caller: no project's row",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/v2/going-conversations",
	"GET /api/v2/going-conversations/{id}",
	"GET /api/v2/going-requests/{id}/stream",
	"GET /api/v2/going-runs/{id}",
	"GET /api/v2/going-runs/{id}/events",
	"GET /api/v2/going-runs/{id}/plan: the owner's run has no plan",
	"GET /api/v2/me/approval-mode",
	"GET /api/v2/settings/text-model",
	"POST /api/v2/going-lines",
	"POST /api/v2/going-requests",
	"POST /api/v2/going-runs",
	"PUT /api/v2/going-requests/{id}/cancellation",
	"PUT /api/v2/going-runs/{id}/state",
	"PUT /api/v2/me/approval-mode",
})

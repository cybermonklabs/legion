//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/going-actions":       "the tools of the command bar, no project's row",
	"GET /api/v2/settings/text-model": "the server's own setup, the same for every caller: no project's row",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/v2/assistant-runs/{id}",
	"GET /api/v2/assistant-runs/{id}: a run",
	"GET /api/v2/going-actions",
	"GET /api/v2/going-actions: a page of it",
	"GET /api/v2/going-requests/{id}/stream",
	"GET /api/v2/going-runs/{id}",
	"GET /api/v2/going-runs/{id}/events",
	"GET /api/v2/going-runs/{id}/plan: the owner's run has no plan",
	"GET /api/v2/settings/text-model",
	"PATCH /api/v2/assistant-runs/{id}",
	"PATCH /api/v2/assistant-runs/{id}: a run",
	"POST /api/v2/assistant-runs",
	"POST /api/v2/assistant-runs: a run",
	"POST /api/v2/going-requests",
	"POST /api/v2/going-runs",
	"PUT /api/v2/going-requests/{id}/cancellation",
	"PUT /api/v2/going-runs/{id}/state",
})

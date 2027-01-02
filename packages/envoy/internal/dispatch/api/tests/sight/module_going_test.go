//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/going-actions":       "the tools of the command bar, no project's row",
	"GET /api/v2/settings/text-model": "the server's own setup, the same for every caller: no project's row",
})

var _ = apitest.AddRows(sendsARow, "sendsARow", map[string]bool{
	"GET /api/v2/going-requests/{id}/stream":                        false,
	"GET /api/v2/going-runs/{id}":                                   false,
	"GET /api/v2/going-runs/{id}/events":                            false,
	"GET /api/v2/going-runs/{id}/plan: the owner's run has no plan": false,
	"POST /api/v2/going-requests":                                   false,
	"POST /api/v2/going-runs":                                       false,
	"PUT /api/v2/going-requests/{id}/cancellation":                  false,
	"PUT /api/v2/going-runs/{id}/state":                             false,
})

//go:build testhooks

package access_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/going-actions":       "the tools of the command bar, no project's row",
	"GET /api/v2/settings/text-model": "the server's own setup, the same for every caller: no project's row",
})

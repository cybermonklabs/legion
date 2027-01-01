//go:build testhooks

package access_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/internal/openapi":       "the description of the server's internal calls, no project's row",
	"GET /api/v2":                     "the list of the server's routes, no project's row",
	"GET /api/v2/me/invocations/{id}": "whether the caller's own earlier call ran and with what status, no project's row",
	"GET /api/v2/openapi":             "the description of the server's routes, no project's row",
})

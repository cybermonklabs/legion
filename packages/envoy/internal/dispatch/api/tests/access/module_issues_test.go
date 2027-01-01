//go:build testhooks

package access_test

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"DELETE /api/v2/settings/new-issue",
	"GET /api/v2/issues: cut after the route_status filter",
	"GET /api/v2/issues: the caller's pins",
	"GET /api/v2/settings/new-issue",
	"PUT /api/v2/settings/new-issue",
})

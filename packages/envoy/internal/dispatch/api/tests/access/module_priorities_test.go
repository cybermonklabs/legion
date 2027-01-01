//go:build testhooks

package access_test

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"DELETE /api/v2/priorities/{id}",
	"GET /api/v2/priorities/{id}/acts",
	"GET /api/v2/priorities: the counts alone",
	"PATCH /api/v2/priorities/{id}",
	"POST /api/v2/priorities",
})

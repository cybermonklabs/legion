//go:build testhooks

package access_test

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/lens-kinds":          "the kinds of lens, no project's row",
	"GET /api/v2/reference-row-count": "the number of rows of /reference-rows, which this walk reads; TestReferencedByRouteAnswersEachSurfacesPages holds the two together",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/v2/definitions",
	"GET /api/v2/lens-kinds",
	"GET /api/v2/nodes",
})

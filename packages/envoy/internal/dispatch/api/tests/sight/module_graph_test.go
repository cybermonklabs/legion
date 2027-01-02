//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/lens-kinds":          "the kinds of lens, no project's row",
	"GET /api/v2/reference-row-count": "the number of rows of /reference-rows, which this walk reads; TestReferencedByRouteAnswersEachSurfacesPages holds the two together",
})

var _ = apitest.AppendRows(&sendsARow, "sendsARow", apitest.Itself, []string{
	"GET /api/v2/block-links",
	"GET /api/v2/lenses: on a node",
	"GET /api/v2/lenses: whole chain of a lens",
	"GET /api/v2/nodes: by its address",
	"GET /api/v2/nodes: the decisions of an issue",
	"GET /api/v2/nodes: the lenses on a node",
	"GET /api/v2/reference-reads",
	"GET /api/v2/reference-row-count",
	"GET /api/v2/reference-rows",
	"GET /api/v2/reference-rows: a page past the first on the new page",
	"GET /api/v2/reference-targets",
	"GET /api/v2/references",
	"GET /api/v2/references: the mentions above a source_seq",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/v2/definitions",
	"GET /api/v2/nodes",
})

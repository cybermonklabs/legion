//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/lens-kinds":          "the kinds of lens, no project's row",
	"GET /api/v2/reference-row-count": "the number of rows of /reference-rows, which this walk reads; TestReferencedByRouteAnswersEachSurfacesPages holds the two together",
})

var _ = apitest.AddRows(sendsARow, "sendsARow", map[string]bool{
	"GET /api/v2/block-links":                                           true,
	"GET /api/v2/lenses: on a node":                                     true,
	"GET /api/v2/lenses: whole chain of a lens":                         true,
	"GET /api/v2/reference-reads":                                       true,
	"GET /api/v2/reference-row-count":                                   true,
	"GET /api/v2/reference-rows":                                        true,
	"GET /api/v2/reference-rows: a page past the first on the new page": true,
	"GET /api/v2/reference-targets":                                     true,
	"GET /api/v2/references":                                            true,
	"GET /api/v2/references: the mentions above a source_seq":           true,
	"GET /api/v2/definitions":                                           false,
	"GET /api/v2/nodes":                                                 false,
})

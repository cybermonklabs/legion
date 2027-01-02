//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/related-check-stats": "how often the search for near work ran for the one project that the call names, in numbers",
	"GET /api/v2/search-coverage":     "the number of searchable items of every project: whoever may not read every project, and every limited member, is refused 404 before anything is read",
})

var _ = apitest.AppendRows(&sendsARow, "sendsARow", apitest.Itself, []string{
	"GET /api/v2/search-records: the newest page below a position",
	"GET /api/v2/search-results: several projects within a window",
	"GET /api/v2/search: several projects within a window",
	"POST /api/v2/search-records/{id}/opened-hits",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/v2/search-coverage",
	"GET /api/v2/search-records",
	"GET /api/v2/search-results",
	"GET /api/v2/search-results: narrowed to two kinds",
	"GET /api/v2/search",
	"GET /api/v2/search: narrowed to two kinds",
})

//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/related-check-stats": "how often the search for near work ran for the one project that the call names, in numbers",
	"GET /api/v2/search-coverage":     "the number of searchable items of every project: whoever may not read every project, and every limited member, is refused 404 before anything is read",
})

var _ = apitest.AddRows(sendsARow, "sendsARow", map[string]bool{
	"GET /api/v2/search-records: the newest page below a position": true,
	"GET /api/v2/search-results: several projects within a window": true,
	"POST /api/v2/search-records/{id}/opened-hits":                 true,
	"GET /api/v2/search-coverage":                                  false,
	"GET /api/v2/search-records":                                   false,
	"GET /api/v2/search-results":                                   false,
	"GET /api/v2/search-results: narrowed to two kinds":            false,
})

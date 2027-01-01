package search

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/search-results", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:       core.SightFilteredForAPI,
		Read:        s.DeclaredRead("GET /api/v1/search/results"),
		Description: searchResultsV2Description,
		Handler:     (&Server{Server: s}).searchResultsV2,
		Resource:    "search-results", Kind: core.KindCollectionForAPI,
		TimeFields: []string{"written_at"}, CrossProject: true,
		Query: searchResultsV2Query{},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: searchResultsV2{},
			NoETag: "Each read records a search of its own: its search_id is a new id for each read " +
				"(newSearchTrace, searchResultsV2), and its took_ms is the time that read's search took " +
				"(runKeywordSearch, runMeaningSearch).",
		},
		List: core.ListBoundsForAPI{Default: searchkit.SearchDefaultLimit, Max: searchMaxLimit},
		Refusals: core.ListRefusals(core.QueryProjectMalformedRefusal, numberProjectMalformedRefusal, core.IssueStatusInvalidRefusal,
			searchAuthorInvalidRefusal, core.ValuePastBoundRefusal, searchTimedOutRefusal, searchBusyRefusal,
			apicode.Refusal{Condition: apicode.SearchResultsQueryInvalid, Code: apicode.InvalidQuery}),
	}
})

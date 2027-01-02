package search

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/search-results", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:         routing.SightFiltered,
		OnRequestPool: true,
		OwnerRules:    []store.OwnerRule{store.OwnerPicksSearchCandidates, store.OwnerWalksMeaningVectors},
		Read:          s.DeclaredRead("GET /api/v1/search/results"),
		Description:   searchResultsV2Description,
		Handler:       (&Server{Server: s}).searchResultsV2,
		Resource:      "search-results", Kind: routing.KindCollection,
		TimeFields: []string{"written_at"}, CrossProject: true,
		Query: searchResultsV2Query{},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: searchResultsV2{},
			NoETag: "Each read records a search of its own: its search_id is a new id for each read " +
				"(newSearchTrace, searchResultsV2), and its took_ms is the time that read's search took " +
				"(runKeywordSearch, runMeaningSearch).",
		},
		List: routing.ListBounds{Default: searchkit.SearchDefaultLimit, Max: searchMaxLimit},
		Refusals: core.ListRefusals(core.QueryProjectMalformedRefusal, numberProjectMalformedRefusal, core.IssueStatusInvalidRefusal,
			searchAuthorInvalidRefusal, core.ValuePastBoundRefusal, searchTimedOutRefusal, searchBusyRefusal,
			apicode.Refusal{Condition: apicode.SearchResultsQueryInvalid, Code: apicode.InvalidQuery}),
	}
})

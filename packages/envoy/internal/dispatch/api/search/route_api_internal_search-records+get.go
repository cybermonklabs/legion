package search

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const includeSearchCoverage = "coverage"

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/search-records", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.SearchMeasure}},
		Sight:    core.SightFilteredForAPI,
		Read:     core.ReadNoHistory,
		Description: "The record of each search that Dispatch handled in a window of time. The items, the filters, the window, " +
			"the pages and the refusals are those of GET /api/v2/search-records. With include=coverage, coverage is in the " +
			"same answer: what GET /api/v2/search-coverage answers, how much of what can be searched has a current vector. " +
			"It counts the items of every project. So a caller that may not read every project gets 404 NOT_FOUND for a " +
			"request with include=coverage, and gets the list for the same request without it. Where the counts cannot be " +
			"read, a request with include=coverage gets the 503 of GET /api/v2/search-coverage.",
		Handler:  (&Server{Server: s}).listSearchRecordsWithCoverage,
		Resource: "search-records", Kind: core.KindLogForAPI, Key: "{id}", Position: searchedAtPosition,
		TimeFields: []string{"searched_at"},
		Query:      searchRecordsWithCoverageQuery{},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: searchRecordsWithCoverage{},
			NoETag: "With include=coverage it answers what GET /api/v2/search-coverage does, whose " +
				"oldest_lacking_seconds moves each second while any item waits for a vector.",
		},
		List: searchRecordsList,
		Refusals: core.ListRefusals(core.PositionRefusal, searchRecordsWindowRefusal, searchCoverageTimedOutRefusal,
			searchCoverageNotFilledRefusal, searchCoverageFoldBehindRefusal,
			apicode.Refusal{Condition: apicode.SearchCoverageOutOfReach, Code: apicode.NotFound}),
	}
})

type searchRecordsWithCoverageQuery struct {
	searchRecordsQuery `dispatch:"private"`
	Include            []string `query:"include,comma" enum:"coverage"`
}

type searchRecordsWithCoverage struct {
	core.Page[searchRecordRead] `dispatch:"private"`
	Coverage                    *model.SearchCoverage `json:"coverage,omitempty"`
}

func (s *Server) listSearchRecordsWithCoverage(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	query := core.V2Query[searchRecordsWithCoverageQuery](r)
	page, err := s.searchRecordsAnswer(r, caller, query.searchRecordsQuery)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := searchRecordsWithCoverage{Page: page}
	if slices.Contains(query.Include, includeSearchCoverage) {
		coverage, err := s.searchCoverage(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		answer.Coverage = &coverage
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

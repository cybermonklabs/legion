package search

import (
	"net/http"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/dispatchops/searches"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	least, fallback, most := searchRecordsList.Limits()
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/search-records", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightFiltered, OnRequestPool: true,
		Read: core.ReadNoHistory,
		Description: "The record of each search Dispatch handled whose searched_at is within from and to, RFC3339, from " +
			"inclusive and to exclusive, each from GET /api/v1/search, GET /api/v1/search/results, GET " +
			"/api/v2/search-results or the answerer searching for an answer run (its source: one of those paths, " +
			"or answerer); a record is kept 90 days after its search. from and to are required and at most " +
			strconv.Itoa(core.WholeDurationUnits(searches.RecordsWindowMax, time.Hour)) + " hours apart: a request without both, or with a wider window, is 400 " +
			apicode.SearchRecordsWindowOver24Hours.Name() + ". " + searches.RecordText + " Position: searched_at,id, each bound " +
			"<RFC3339 time>,<id>, the searched_at and id of an item a page answered: after keeps the records " +
			"searched after that item, oldest first, and before those searched before it, newest first where " +
			"no after is given; with neither, the records come oldest first. An after or a before that is no " +
			"time and id, and an after above the newest record the caller may see, are 400 POSITION_INVALID naming the parameter " +
			"and searched_at,id. limit " + strconv.Itoa(least) + " to " + strconv.Itoa(most) +
			" (default " + strconv.Itoa(fallback) + ") and offset; total " +
			"the exact count of the records the window and the filters keep, whatever the position. searched_at " +
			"is when the search began, and its record is stored once it has answered, up to " +
			searchkit.SearchRecordStoreTimeout.String() + " after that answer, so a read that pages to the end of a window " +
			"should end that window at least the search's own time plus that long before now." +
			" The response is {items, total, limit, offset}. A read-only token with a cut gets 403 " +
			contracts.DispatchAsOfTokenNotServed + ".",
		Handler:  (&Server{Server: s}).listSearchRecords,
		Resource: "search-records", Kind: routing.KindLog, Key: "{id}", Position: searchedAtPosition,
		TimeFields: []string{"searched_at"},
		Query:      searchRecordsQuery{},
		Shape:      core.RouteShape{Status: http.StatusOK, Response: core.Page[searches.SearchRecordRead]{}},
		List:       searchRecordsList,
		Refusals:   core.ListRefusals(core.PositionRefusal, searchRecordsWindowRefusal),
	}
})

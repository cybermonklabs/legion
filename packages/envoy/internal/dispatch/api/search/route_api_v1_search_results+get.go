package search

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:     http.MethodGet,
	Pattern:    "/api/v1/search/results",
	Caller:     routing.Caller{Kind: routing.CallerSignedIn},
	Sight:      routing.SightFiltered,
	OwnerRules: []store.OwnerRule{store.OwnerWalksMeaningVectors},
	Description: searchDescription(searchDeclaresTen) +
		" In v1 this route declares all ten search parameters. Clients send number_project, status, author, " +
		"updated_since, and keywords_only here. A build before those parameters returns 404 NOT_FOUND for " +
		"this path. On the older search path it may ignore the parameter and return unfiltered rows. The " +
		"server retrieves candidates only for the requested kinds, including at an as_of cut.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).search(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/search-results"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: asOfSearchAtACut, WriteNote: searchRecordWriteNote},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: displaymodel.SearchResponse{}, Params: searchResultsRouteQuery{},
	},
	OwnerRules:   []store.OwnerRule{store.OwnerPicksSearchCandidates},
	AbsentFields: asof.SearchFields(),
})

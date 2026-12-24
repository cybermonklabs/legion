package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
)

func (s *server) bindSearchRoutes() {
	s.searchRoutes = searchroutes.New(searchroutes.Dependencies{
		Store:   s.deps.Store,
		Origins: s.deps.Origins,
		EmbedderIdentity: func() string {
			if s.deps.Embedder == nil {
				return ""
			}
			return s.deps.Embedder.Identity()
		},
		RequireAuthenticated:     s.requireAuthenticated,
		CallerViewer:             s.callerViewer,
		WriteHandlerError:        s.writeHandlerError,
		WriteError:               writeError,
		Errorf:                   apiErrorf,
		OpenedHitInput:           v2Body[searchroutes.SearchOpenedHitInput],
		Begin:                    s.begin,
		WriteJSON:                WriteJSON,
		LookupActor:              s.optionalActor,
		WriteAuthenticationError: s.writeAuthenticationError,
		RecordsQuery:             v2Query[searchroutes.SearchRecordsQuery],
		ViewerAt:                 s.viewerAt,
		PositionRefusalCode: func(r *http.Request) apicode.Code {
			if requestAPIVersion(r) == apiV2 {
				return apicode.PositionInvalid
			}
			return apicode.InvalidQuery
		},
		WriteRecordsPage: func(w http.ResponseWriter, records []searchroutes.SearchRecordRead, total, limit, offset int) {
			WriteJSON(w, http.StatusOK, newPage(records, total, pageQuery{Limit: limit, Offset: offset}))
		},
	})
}

func (s *server) searchCoverage(w http.ResponseWriter, r *http.Request) {
	s.searchRoutes.Coverage(w, r)
}

func apiErrorf(code apicode.Code, message string, args ...any) error {
	return errorf(code, message, args...)
}

var _ = declareRow(func(s *server) routeRow {
	row := bindDomainRow(searchroutes.CoverageRoute(s.searchRoutes.Coverage))
	row.Read = declaredRead("GET /api/v1/search/coverage")
	row.Refusals = append([]apicode.Refusal{undeclaredKeyRefusal}, row.Refusals...)
	return row
})

var _ = declareRow(func(s *server) routeRow {
	row := bindDomainRow(searchroutes.OpenedHitsRoute(s.searchRoutes.CreateOpenedHit))
	row.Refusals = append([]apicode.Refusal{undeclaredKeyRefusal}, row.Refusals...)
	return row
})

var _ = declareRow(func(s *server) routeRow {
	row := bindDomainRow(searchroutes.RecordsRoute(s.searchRoutes.ListRecords))
	row.Shape.Response = page[searchroutes.SearchRecordRead]{}
	row.Refusals = append(listRefusals(positionRefusal), row.Refusals...)
	return row
})

package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
)

var searchCoverageReaderSQL = `select ` + access.EveryProjectClause("$1")

func writeNoSearchCoverage(w http.ResponseWriter, r *http.Request) {
	core.WriteError(w, r, apicode.NotFound,
		"no search coverage report is this credential's to read: the report counts the items of every project, so it answers only an open caller who may read every project, and never a restricted member")
}

func (s *server) searchCoverage(w http.ResponseWriter, r *http.Request) {
	viewer, err := s.CallerViewer(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var everyProject bool
	if err := s.Deps.Store.Pool.QueryRow(r.Context(), searchCoverageReaderSQL, access.VisibilityArgument(viewer)).Scan(&everyProject); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !everyProject || !(viewer.Open || viewer.All) {
		writeNoSearchCoverage(w, r)
		return
	}
	identity := ""
	if s.Deps.Embedder != nil {
		identity = s.Deps.Embedder.Identity()
	}
	report, err := embedqueue.CoverageFor(r.Context(), s.Deps.Store, identity, viewer)
	switch {
	case errors.Is(err, embedqueue.ErrCoverageNotForCaller):
		writeNoSearchCoverage(w, r)
	case errors.Is(err, embedqueue.ErrCoverageTimedOut):
		s.WriteHandlerError(w, r, core.Errorf(apicode.SearchCoverageTimeout,
			"the search coverage statement did not finish within its %s bound, so its counts are unknown: this is not a count of zero; try again later", embedqueue.CoverageStatementTimeout()))
	case errors.Is(err, embedqueue.ErrCoverageNotFilled):
		s.WriteHandlerError(w, r, core.Errorf(apicode.SearchCoverageNotFilled,
			"%s; try again later", embedqueue.ErrCoverageNotFilled))
	case errors.Is(err, embedqueue.ErrCoverageFoldBehind):
		s.WriteHandlerError(w, r, core.Errorf(apicode.SearchCoverageFoldBehind,
			"%s; try again later", embedqueue.ErrCoverageFoldBehind))
	case err != nil:
		s.WriteHandlerError(w, r, err)
	default:
		core.WriteJSON(w, http.StatusOK, report)
	}
}

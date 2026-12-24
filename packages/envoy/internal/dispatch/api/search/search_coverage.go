package search

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
)

var searchCoverageReaderSQL = `select ` + access.EveryProjectClause("$1")

func (s *Service) Coverage(w http.ResponseWriter, r *http.Request) {
	if !s.deps.RequireAuthenticated(w, r) {
		return
	}
	viewer, err := s.deps.CallerViewer(r)
	if err != nil {
		s.deps.WriteHandlerError(w, r, err)
		return
	}
	var everyProject bool
	if err := s.deps.Store.Pool.QueryRow(r.Context(), searchCoverageReaderSQL, access.VisibilityArgument(viewer)).Scan(&everyProject); err != nil {
		s.deps.WriteHandlerError(w, r, err)
		return
	}
	if !everyProject {
		s.deps.WriteError(w, r, apicode.NotFound,
			"no search coverage report is this credential's to read: the report counts the items of every project, and this credential may not read every project")
		return
	}
	report, err := embedqueue.Coverage(r.Context(), s.deps.Store, s.deps.EmbedderIdentity())
	switch {
	case errors.Is(err, embedqueue.ErrCoverageTimedOut):
		s.deps.WriteHandlerError(w, r, s.deps.Errorf(apicode.SearchCoverageTimeout,
			"the search coverage statement did not finish within its %s bound, so its counts are unknown: this is not a count of zero; try again later", embedqueue.CoverageStatementTimeout()))
	case errors.Is(err, embedqueue.ErrCoverageNotFilled):
		s.deps.WriteHandlerError(w, r, s.deps.Errorf(apicode.SearchCoverageNotFilled,
			"%s; try again later", embedqueue.ErrCoverageNotFilled))
	case errors.Is(err, embedqueue.ErrCoverageFoldBehind):
		s.deps.WriteHandlerError(w, r, s.deps.Errorf(apicode.SearchCoverageFoldBehind,
			"%s; try again later", embedqueue.ErrCoverageFoldBehind))
	case err != nil:
		s.deps.WriteHandlerError(w, r, err)
	default:
		s.deps.WriteJSON(w, http.StatusOK, report)
	}
}

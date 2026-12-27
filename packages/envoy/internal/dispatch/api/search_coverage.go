package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
)

var searchCoverageReaderSQL = `select ` + access.EveryProjectClause("$1")

func (s *server) searchCoverage(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var everyProject bool
	stop := authTimeOf(r.Context()).span()
	err = s.deps.Store.Pool.QueryRow(r.Context(), searchCoverageReaderSQL, access.VisibilityArgument(viewer)).Scan(&everyProject)
	stop()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !everyProject {
		writeError(w, r, apicode.NotFound,
			"no search coverage report is this credential's to read: the report counts the items of every project, and this credential may not read every project")
		return
	}
	identity := ""
	if s.deps.Embedder != nil {
		identity = s.deps.Embedder.Identity()
	}
	report, err := embedqueue.Coverage(r.Context(), s.deps.Store, identity)
	switch {
	case errors.Is(err, embedqueue.ErrCoverageTimedOut):
		s.writeHandlerError(w, r, errorf(apicode.SearchCoverageTimeout,
			"the search coverage statement did not finish within its %s bound, so its counts are unknown: this is not a count of zero; try again later", embedqueue.CoverageStatementTimeout()))
	case errors.Is(err, embedqueue.ErrCoverageNotFilled):
		s.writeHandlerError(w, r, errorf(apicode.SearchCoverageNotFilled,
			"%s; try again later", embedqueue.ErrCoverageNotFilled))
	case errors.Is(err, embedqueue.ErrCoverageFoldBehind):
		s.writeHandlerError(w, r, errorf(apicode.SearchCoverageFoldBehind,
			"%s; try again later", embedqueue.ErrCoverageFoldBehind))
	case err != nil:
		s.writeHandlerError(w, r, err)
	default:
		WriteJSON(w, http.StatusOK, report)
	}
}

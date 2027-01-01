package search

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var searchCoverageReaderSQL = `select ` + access.EveryProjectClause("$1")

func (s *Server) getSearchCoverage(w http.ResponseWriter, r *http.Request) {
	report, err := s.searchCoverage(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, report)
}

func (s *Server) searchCoverage(r *http.Request) (model.SearchCoverage, error) {
	none := model.SearchCoverage{}
	viewer, err := s.CallerViewer(r)
	if err != nil {
		return none, err
	}
	var everyProject bool
	stop := core.AuthTimeOf(r.Context()).Span()
	err = s.Deps.Store.Pool.QueryRow(r.Context(), searchCoverageReaderSQL, access.VisibilityArgument(viewer)).Scan(&everyProject)
	stop()
	if err != nil {
		return none, err
	}
	if !everyProject {
		return none, core.Errorf(apicode.NotFound,
			"no search coverage report is this credential's to read: the report counts the items of every project, and this credential may not read every project")
	}
	identity := ""
	if s.Deps.Embedder != nil {
		identity = s.Deps.Embedder.Identity()
	}
	report, err := embedqueue.Coverage(r.Context(), s.Deps.Store, identity)
	switch {
	case errors.Is(err, embedqueue.ErrCoverageTimedOut):
		err = core.Errorf(apicode.SearchCoverageTimeout,
			"the search coverage statement did not finish within its %s bound, so its counts are unknown: this is not a count of zero; try again later", embedqueue.CoverageStatementTimeout())
	case errors.Is(err, embedqueue.ErrCoverageNotFilled):
		err = core.Errorf(apicode.SearchCoverageNotFilled, "%s; try again later", embedqueue.ErrCoverageNotFilled)
	case errors.Is(err, embedqueue.ErrCoverageFoldBehind):
		err = core.Errorf(apicode.SearchCoverageFoldBehind, "%s; try again later", embedqueue.ErrCoverageFoldBehind)
	}
	return report, err
}

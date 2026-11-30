package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
)

// searchCoverage answers GET /api/v1/search/coverage and GET /api/v2/search-coverage: how much of
// what meaning search ranks has a current vector in the current embedder's vector set, and how many
// items each kind search covers nothing of holds, then, with a next embedder configured, the same
// counts of the next set alone, and the record of the newest move of search from one set to the
// next (embedqueue.SetsCoverage), read from the counts the writes keep in one snapshot. The
// identity is Deps.Embedder's, the client cmd/dispatch builds and never wraps for search, and the
// sets are Deps.VectorSets', the ones this process registered; with no embedder configured the
// identity is empty, the report's identity, place and model are null and nothing counts as current.
//
// The statements run under a statement_timeout of their own (embedqueue.CoverageStatementTimeout,
// 10 s), which ends them while the caller still waits - the coverage probe waits 30 s - and holds
// where the cancel pgx sends when a caller leaves cannot arrive: that CancelRequest needs a
// connection of its own, which a saturated server may refuse. A statement ended at that bound
// counted nothing, and the route answers it 503 SEARCH_COVERAGE_TIMEOUT. Until the counts loop's
// first fill ends (embedqueue.RunCounts) there are no counts to read, and while the current set is
// a set of the new store that is not filled yet its counts are not whole: the route answers either
// 503 SEARCH_COVERAGE_NOT_FILLED. With more delta rows waiting for the fold than the read reads
// (embedqueue's coverageDeltaBound) it answers 503 SEARCH_COVERAGE_FOLD_BEHIND. Each tells a caller
// to ask again later rather than read a failure; every other error answers as the handler's errors
// do.
func (s *server) searchCoverage(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	identity := ""
	if s.deps.Embedder != nil {
		identity = s.deps.Embedder.Identity()
	}
	var state *vectorsets.State
	if s.deps.VectorSets != nil {
		state = s.deps.VectorSets.State()
	}
	report, err := embedqueue.SetsCoverage(r.Context(), s.deps.Store, identity, state)
	switch {
	case errors.Is(err, embedqueue.ErrCoverageTimedOut):
		s.writeHandlerError(w, r, errorf(apicode.SearchCoverageTimeout,
			"the search coverage statement ran past its %s bound, so nothing was counted; try again later", embedqueue.CoverageStatementTimeout()))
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

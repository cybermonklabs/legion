package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
)

// searchCoverageReaderSQL is whether the viewer bound at $1 may read every project there is: the
// one reader the coverage report, which counts the items of every project, can answer.
var searchCoverageReaderSQL = `select ` + access.EveryProjectClause("$1")

// searchCoverage answers GET /api/v1/search/coverage and GET /api/v2/search-coverage: how much of
// what meaning search ranks has a current vector in the current embedder's vector set, and how many
// items each kind search covers nothing of holds, then, with a next embedder configured, the same
// counts of the next set alone, and the record of the newest move of search from one set to the
// next (embedqueue.SetsCoverage), read from the counts the writes keep in one snapshot. The
// identity is the current embedder's, as this process registered it
// (vectorsets.Sets.CurrentIdentity), and the sets are Deps.VectorSets', the ones this process
// registered; with no embedder configured the identity is empty, the report's identity, place
// and model are null and nothing counts as current.
//
// The statements run under a statement_timeout of their own (embedqueue.CoverageStatementTimeout,
// 10 s), which ends them while the caller still waits - the coverage probe waits 30 s - and holds
// where the cancel pgx sends when a caller leaves cannot arrive: that CancelRequest needs a
// connection of its own, which a saturated server may refuse. A statement ended at that bound
// did not finish, so its counts are unknown, and the route answers it 503 SEARCH_COVERAGE_TIMEOUT
// in words that say so, so that a reader does not take it for counts of zero. Until the counts
// loop's first fill ends (embedqueue.RunCounts) there are no counts to read, and while the current
// set is a set of the new store that is not filled yet its counts are not whole: in both the route
// answers 503 SEARCH_COVERAGE_NOT_FILLED. With more delta rows waiting for the fold than the read
// reads (embedqueue's coverageDeltaBound) it answers 503 SEARCH_COVERAGE_FOLD_BEHIND. Each tells a
// caller to ask again later rather than read a failure; every other error answers as the
// handler's errors do.
//
// The report counts the items of every project, and a count holds what a private project holds,
// so it is answered only to a caller that may read every project now (callerViewer,
// searchCoverageReaderSQL). Any other caller is answered 404 NOT_FOUND, as a read nobody holds,
// before any count is read. While no project is private, a caller such as a restricted member or
// a login with no people row is refused if it cannot see every public project.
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
	if err := s.deps.Store.Pool.QueryRow(r.Context(), searchCoverageReaderSQL, access.VisibilityArgument(viewer)).Scan(&everyProject); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !everyProject {
		writeError(w, r, apicode.NotFound,
			"no search coverage report is this credential's to read: the report counts the items of every project, and this credential may not read every project")
		return
	}
	identity := ""
	var state *vectorsets.State
	if s.deps.VectorSets != nil {
		identity, state = s.deps.VectorSets.CurrentIdentity(), s.deps.VectorSets.State()
	}
	report, err := embedqueue.SetsCoverage(r.Context(), s.deps.Store, identity, state)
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

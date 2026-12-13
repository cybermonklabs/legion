package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// completeReaderSQL is whether the viewer bound at $1 may read every project there is: the one
// reader a report that counts the items of every project can answer.
var completeReaderSQL = `select ` + access.EveryProjectClause("$1")

// completeReader answers the request's viewer, or the caller's (callerViewer) where the context
// holds none, when that viewer may read every project there is (completeReaderSQL), and false
// after answering the request otherwise. The test runs on the system store, so row security on
// projects cannot hide from it a project the viewer cannot read. Any other caller is answered 404
// NOT_FOUND in notReadable's words, as a read nobody holds. The search coverage report and the
// merge bot's reports admit their reader through it before they read anything else.
func (s *server) completeReader(w http.ResponseWriter, r *http.Request, notReadable string) (model.Viewer, bool) {
	viewer, present := store.ViewerFrom(r.Context())
	if !present {
		var err error
		viewer, err = s.callerViewer(r)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return model.Viewer{}, false
		}
	}
	var everyProject bool
	if err := s.deps.System.Pool.QueryRow(r.Context(), completeReaderSQL, access.VisibilityArgument(viewer)).Scan(&everyProject); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Viewer{}, false
	}
	if !everyProject {
		writeError(w, r, apicode.NotFound, notReadable)
		return model.Viewer{}, false
	}
	return viewer, true
}

// searchCoverage answers GET /api/v1/search/coverage and GET /api/v2/search-coverage: how much of
// what meaning search ranks has a current vector from the embedder search embeds its queries with,
// and how many items each kind search covers nothing of holds (embedqueue.Coverage), read in one
// statement from the counts the writes keep, so every number reads one snapshot. The identity is
// Deps.Embedder's, the client cmd/dispatch builds and never wraps for search, so it is the identity
// search filters candidates by; with no embedder configured it is empty, the report's identity,
// place and model are null and nothing counts as current.
//
// The statement runs under a statement_timeout of its own (embedqueue.CoverageStatementTimeout,
// 10 s), which ends it while the caller still waits - the coverage probe waits 30 s - and holds
// where the cancel pgx sends when a caller leaves cannot arrive: that CancelRequest needs a
// connection of its own, which a saturated server may refuse. A statement ended at that bound
// did not finish, so its counts are unknown, and the route answers it 503 SEARCH_COVERAGE_TIMEOUT
// in words that say so, so that a reader does not take it for counts of zero. Until the counts
// loop's first fill ends (embedqueue.RunCounts) there are no counts to read, and the route answers
// 503 SEARCH_COVERAGE_NOT_FILLED; with more delta rows waiting for the fold than the read reads
// (embedqueue's coverageDeltaBound) it answers 503 SEARCH_COVERAGE_FOLD_BEHIND. Each tells a caller
// to ask again later rather than read a failure; every other error answers as the handler's errors
// do.
//
// The report counts the items of every project, and a count holds what a private project holds,
// so it is answered only to a caller that may read every project now (completeReader). Any other
// caller is answered 404 NOT_FOUND, as a read nobody holds, before any count is read. While no
// project is private, a caller such as a restricted member or a login with no people row is
// refused if it cannot see every public project.
func (s *server) searchCoverage(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	viewer, admitted := s.completeReader(w, r,
		"no search coverage report is this credential's to read: the report counts the items of every project, and this credential may not read every project")
	if !admitted {
		return
	}
	identity := ""
	if s.deps.Embedder != nil {
		identity = s.deps.Embedder.Identity()
	}
	// The counters' row security applies in addition to the every-project admission refusal above.
	report, err := embedqueue.Coverage(store.WithViewer(r.Context(), viewer), s.deps.Store, identity)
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

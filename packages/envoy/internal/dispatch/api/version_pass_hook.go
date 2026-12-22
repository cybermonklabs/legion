package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

// versionPassHookAnswer is what the version pass's test hook answers: the sums, over its calls of
// versions.Pass, of the documents each call reached, the rows it changed, the members a repoint
// moved among them, and the documents it skipped and failed.
type versionPassHookAnswer struct {
	Documents int `json:"documents"`
	Changed   int `json:"changed"`
	Repointed int `json:"repointed"`
	Skipped   int `json:"skipped"`
	Failed    int `json:"failed"`
}

// noLiveProcessWaited is the hook's gate: it names no process, so the pass writes delta rows
// whatever the registry holds, as a test's server is the only build that reads them.
func noLiveProcessWaited(context.Context, versions.Querier) ([]string, error) { return nil, nil }

// runVersionPassHook answers POST /api/v1/artifacts/_test/version-pass: it calls versions.Pass with
// versions.DefaultPassLimits until no document is owed and the sweep has finished, and answers the
// sums of its calls. Test-only: mounted by routes() only when Deps.TestHooksEnabled is set, so a
// test that reads the stored versions after the pass runs it to its end, which no loop of the API's
// test server does. It runs in this process alone: the pass reads and writes only the database,
// under its claims and each document's room lock. A call that changes no row, reaches no document
// and marks none owed while a document is owed or the sweep is unfinished ends it with a 500 that
// names each document its calls failed: a failed document's claim holds for minutes, so the next
// call would find the same.
func (s *server) runVersionPassHook(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	ctx := poolguard.WithTransactionTracking(r.Context())
	pool := s.deps.Store.Pool
	var answer versionPassHookAnswer
	var failed []string
	for {
		report, err := versions.Pass(ctx, pool, noLiveProcessWaited, versions.DefaultPassLimits, s.log())
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		answer.Documents += report.Documents
		answer.Changed += report.Changed
		answer.Repointed += report.Repointed
		answer.Skipped += report.Skipped
		answer.Failed += report.Failed
		failed = append(failed, report.FailedArtifacts...)
		var swept bool
		if err := pool.QueryRow(ctx, `select finished_at is not null from artifact_version_pass_sweep`).Scan(&swept); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("read whether the version pass's sweep has finished: %w", err))
			return
		}
		if report.OwedLeft == 0 && swept {
			WriteJSON(w, http.StatusOK, answer)
			return
		}
		if report.Changed == 0 && report.Documents == 0 && report.SweepMarked == 0 {
			writeError(w, r, apicode.InternalError, fmt.Sprintf(
				"the version pass stopped with work left (owed documents: %d, sweep finished: %t); the documents its calls failed: %s",
				report.OwedLeft, swept, cmp.Or(strings.Join(failed, ", "), "none")))
			return
		}
	}
}

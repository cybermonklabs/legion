package embedqueue

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ShortenCoverageBoundForTest points the bound Coverage holds its statement to
// (coverageStatementTimeout) at timeout until restore is called, rounded as a statement_timeout
// holds it (store.StatementTimeout: whole milliseconds, never under one) so that the message
// naming the bound names the one in force. Tests in package api shorten it to see the search
// coverage route answer a statement Postgres ended at its bound, without waiting production's ten
// seconds out; they cannot reach the unexported var. It is set and restored while nothing else
// reads it: the tests that shorten it (TestSearchCoverageRefusesAtItsBound in api,
// TestACoveragePassWhoseReportRunsPastItsBoundFailsNothing here) are serial and restore it in
// t.Cleanup, and Go starts no parallel test of a package until its serial tests have finished, so
// no parallel test that reads the coverage report runs while it is shortened.
// cmd/dispatch calls it too, only under DISPATCH_TEST_HOOKS=1 with
// DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT set, before it serves, and never restores it.
func ShortenCoverageBoundForTest(timeout time.Duration) (restore func()) {
	healthy := coverageStatementTimeout
	coverageStatementTimeout = store.StatementTimeout(timeout)
	return func() { coverageStatementTimeout = healthy }
}

// ShortenCoverageFillTimeoutForTest points the bound of the first attempt of the fill of the
// coverage counts (coverageFirstFillTimeout) at timeout; the attempts after it keep
// coverageFillTimeout. cmd/dispatch calls it, and only under DISPATCH_TEST_HOOKS=1 with
// DISPATCH_TEST_COVERAGE_FILL_TIMEOUT set, so a test can start a server whose fill reaches its
// timeout without waiting a deployment's out; the server sets it before the counts loop starts.
func ShortenCoverageFillTimeoutForTest(timeout time.Duration) {
	coverageFirstFillTimeout = timeout
}

// ShortenCoverageBackoffForTest points the first bound of the wait after a failed fill or recount
// (coverageFirstBackoff) at d; the doubling, the ceiling and the full jitter stay. cmd/dispatch
// calls it, and only under DISPATCH_TEST_HOOKS=1 with DISPATCH_TEST_COVERAGE_FILL_BACKOFF set,
// before the counts loop starts, so a test sees a failed fill retried without waiting a
// deployment's ten seconds out.
func ShortenCoverageBackoffForTest(d time.Duration) {
	coverageFirstBackoff = d
}

// FailCoverageFillsForTest makes the next failures fills of the coverage counts fail before their
// first statement (errFillMadeToFail), as a fill that fails does. cmd/dispatch calls it, and only
// under DISPATCH_TEST_HOOKS=1 with DISPATCH_TEST_COVERAGE_FILL_FAILURES set, before the counts
// loop starts; a test of this package sets the count itself.
func FailCoverageFillsForTest(failures int) {
	coverageFillFailures.Store(int64(failures))
}

// PaceIntervalForTest is the interval of d's pace (Deps.pace, which Paced sets), and 0 for a d with
// no pace. Tests in package api read it to see the background drain back off from a throttled call
// past the floor it starts at; they cannot reach the unexported field.
func (d Deps) PaceIntervalForTest() time.Duration {
	if d.pace == nil {
		return 0
	}
	return d.pace.Interval()
}

// ClaimPendingForTest claims at most limit pending rows on s as a scan of this build claims them
// (claimBound, claimUpTo), under the development embedder's identity, and answers each row it
// claimed as its kind and its id. Package main's two-build test claims through it beside the
// statements of the release before, which claims through next_attempt_at; it cannot reach the
// unexported scan.
func ClaimPendingForTest(ctx context.Context, s *store.Store, limit int) ([][2]string, error) {
	deps := Deps{Store: s, Embedder: embed.NewDev()}
	end, err := claimBound(ctx, deps, limit)
	if err != nil {
		return nil, err
	}
	rows, _, err := claimUpTo(ctx, deps, end)
	if err != nil {
		return nil, err
	}
	claimed := make([][2]string, len(rows))
	for i, row := range rows {
		claimed[i] = [2]string{row.kind, row.id}
	}
	return claimed, nil
}

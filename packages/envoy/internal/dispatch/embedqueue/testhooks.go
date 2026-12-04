//go:build testhooks

package embedqueue

import (
	"errors"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// coverageFillFailures is how many fills from now on fail before their first statement
// (errFillMadeToFail): 0 but under cmd/dispatch's DISPATCH_TEST_COVERAGE_FILL_FAILURES
// (FailCoverageFillsForTest), which a test of a failed fill sets.
var coverageFillFailures atomic.Int64

// errFillMadeToFail is what a fill answers while coverageFillFailures is above 0.
var errFillMadeToFail = errors.New("the search coverage counts fill was made to fail (DISPATCH_TEST_COVERAGE_FILL_FAILURES)")

// fillMadeToFail is errFillMadeToFail, taking one from coverageFillFailures, while that count is
// above 0, and nil otherwise: CountsDeps.fill answers it before its first statement. The
// production build's twin answers nil.
func fillMadeToFail() error {
	if coverageFillFailures.Load() > 0 && coverageFillFailures.Add(-1) >= 0 {
		return errFillMadeToFail
	}
	return nil
}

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
// dispatchd-test's main calls it too, only with DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT set,
// before it serves, and never restores it.
func ShortenCoverageBoundForTest(timeout time.Duration) (restore func()) {
	healthy := coverageStatementTimeout
	coverageStatementTimeout = store.StatementTimeout(timeout)
	return func() { coverageStatementTimeout = healthy }
}

// ShortenCoverageFillTimeoutForTest points the bound of the whole fill of the coverage counts
// (coverageFillTimeout) at timeout. dispatchd-test's main calls it, and only with
// DISPATCH_TEST_COVERAGE_FILL_TIMEOUT set, so a test can start a server whose fill reaches
// its timeout without waiting a deployment's out; the server sets it before the counts loop
// starts.
func ShortenCoverageFillTimeoutForTest(timeout time.Duration) {
	coverageFillTimeout = timeout
}

// ShortenCoverageBackoffForTest points the first bound of the wait after a failed fill or recount
// (coverageFirstBackoff) at d; the doubling, the ceiling and the full jitter stay. dispatchd-test's
// main calls it, and only with DISPATCH_TEST_COVERAGE_FILL_BACKOFF set, before the counts loop
// starts, so a test sees a failed fill retried without waiting a deployment's ten seconds out.
func ShortenCoverageBackoffForTest(d time.Duration) {
	coverageFirstBackoff = d
}

// FailCoverageFillsForTest makes the next failures fills of the coverage counts fail before their
// first statement (errFillMadeToFail), as a fill that fails does. dispatchd-test's main calls it,
// and only with DISPATCH_TEST_COVERAGE_FILL_FAILURES set, before the counts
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

// PaceForTest is d's pace (Deps.pace, which Paced sets), and nil for a d with no pace.
// dispatchd-test's main registers it with the test reset hook (embed.RateLimitedEmbedder's
// ResetForTest), so a throttle one test met does not pace the next; main cannot reach the
// unexported field.
func (d Deps) PaceForTest() *embed.RateLimitedEmbedder {
	return d.pace
}

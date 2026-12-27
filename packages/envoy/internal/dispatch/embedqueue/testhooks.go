//go:build testhooks

package embedqueue

import (
	"errors"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// coverageFillFailures is how many fills from now on fail before their first statement
// (errFillMadeToFail): 0 but under cmd/dispatch's DISPATCH_TEST_COVERAGE_FILL_FAILURES
// (FailCoverageFillsForTest), which a test of a failed fill sets.
var coverageFillFailures atomic.Int64

// errFillMadeToFail is what a fill answers while coverageFillFailures is above 0.
var errFillMadeToFail = errors.New("the search coverage counts fill was made to fail (DISPATCH_TEST_COVERAGE_FILL_FAILURES)")

func fillMadeToFail() error {
	if coverageFillFailures.Load() > 0 && coverageFillFailures.Add(-1) >= 0 {
		return errFillMadeToFail
	}
	return nil
}

func ShortenCoverageBoundForTest(timeout time.Duration) (restore func()) {
	healthy := coverageStatementTimeout
	coverageStatementTimeout = store.StatementTimeout(timeout)
	return func() { coverageStatementTimeout = healthy }
}

func ShortenCoverageFillTimeoutForTest(timeout time.Duration) {
	coverageFillTimeout = timeout
}

func ShortenCoverageBackoffForTest(d time.Duration) {
	coverageFirstBackoff = d
}

func FailCoverageFillsForTest(failures int) {
	coverageFillFailures.Store(int64(failures))
}

func (d Deps) PaceIntervalForTest() time.Duration {
	if d.pace == nil {
		return 0
	}
	return d.pace.Interval()
}

package embedqueue

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func ShortenCoverageBoundForTest(timeout time.Duration) (restore func()) {
	healthy := coverageStatementTimeout
	coverageStatementTimeout = store.StatementTimeout(timeout)
	return func() { coverageStatementTimeout = healthy }
}

func (d Deps) PaceIntervalForTest() time.Duration {
	if d.pace == nil {
		return 0
	}
	return d.pace.Interval()
}

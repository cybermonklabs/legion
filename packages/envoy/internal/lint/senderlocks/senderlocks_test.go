package senderlocks_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/senderlocks"
)

// apiPackage is the package the rule reads.
const apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"

// A census name no function takes the lock under (claimKnown, renamed claimKnownRenamed), a
// function taking the lock that the census does not name (the renamed one, through a local alias,
// a plain function, and lockedCount), a lock in a function literal and in one inside another, the
// mutex handed to a helper and its Lock taken as a value, a lock in a range over a function (and
// over slices.Values, a value whose type rests on an import), a deferred lock, one started on a
// goroutine, one in a generic function, a scheduleRetry that is not a lane's, and an entry whose
// key the rule cannot read, are reported; listed methods and functions locking directly, through
// an alias and a copy of it, in parentheses and in a range over a map, an Unlock, a blank
// assignment, a write of the field, another type's mu, and a test file's locks are not.
func TestALockSiteTheCensusDoesNotNameIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, analysistest.TestData(), senderlocks.Analyzer, apiPackage)
}

// A test pass of package api with no census, one with no mentionSender holding mu, and one in
// which no Lock of the mutex is left (each entry stale, scheduleRetry unnamed) are each reported.
func TestAGoneCensusSenderOrLockIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"nocensus", "nosender", "nolock"} {
		linttest.RunTestPass(t, filepath.Join(analysistest.TestData(), tree), senderlocks.Analyzer, apiPackage)
	}
}

// A census that names every lock site, scheduleRetry among them as a lane's, is reported nowhere.
func TestACensusThatNamesScheduleRetryAsALanesPasses(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, filepath.Join(analysistest.TestData(), "laneretry"), senderlocks.Analyzer, apiPackage)
}

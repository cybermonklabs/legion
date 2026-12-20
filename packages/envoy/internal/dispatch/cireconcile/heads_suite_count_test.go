package cireconcile

import (
	"testing"
	"time"

	"github.com/google/go-github/v93/github"
)

// A suite the read writes keeps GitHub's latest_check_runs_count (contracts.CIObservation's
// SuiteLatestRuns): a newer write of a suite whose count it dropped would turn the listener's
// short-suite rule off for that suite.
func TestAReadSuiteKeepsItsRunCount(t *testing.T) {
	suite := &github.CheckSuite{
		ID: github.Ptr[int64](900), HeadSHA: github.Ptr(headSHA), Status: github.Ptr("completed"), Conclusion: github.Ptr("success"),
		App: &github.App{ID: github.Ptr[int64](15368)}, LatestCheckRunsCount: github.Ptr[int64](46),
		UpdatedAt: &github.Timestamp{Time: time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)},
	}
	observation, ok := githubCheckSuiteObservation(suite, gitHubOwner, gitHubName, pullNumber)
	if !ok || observation.SuiteLatestRuns != 46 {
		t.Fatalf("the read suite maps to %+v, %t; want its 46 runs counted", observation, ok)
	}
}

package testprereq

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fixtureenv"
)

// A missing prerequisite fails the test on GitHub Actions, naming the prerequisite and the job
// that must give it, and skips it, naming the prerequisite, where GITHUB_ACTIONS is unset. A
// prerequisite that is there does neither, on GitHub Actions or off it. What Require asked of
// the test is read out of a Recorder, which keeps it instead of ending this one.
func TestRequireFailsOnGitHubActionsAndSkipsElsewhere(t *testing.T) {
	const reason = "DISPATCH_TEST_DATABASE_URL is unset"
	t.Run("on GitHub Actions", func(t *testing.T) {
		t.Setenv("GITHUB_ACTIONS", "true")
		missing := &Recorder{TB: t}
		Require(missing, false, "envoy-go", "%s", reason)
		if !strings.Contains(missing.FailedWith, reason) || !strings.Contains(missing.FailedWith, "ci.yaml's envoy-go job") || missing.SkippedWith != "" {
			t.Errorf("a missing prerequisite under GITHUB_ACTIONS=true failed with %q and skipped with %q, want a failure naming %q and the envoy-go job, and no skip", missing.FailedWith, missing.SkippedWith, reason)
		}
		present := &Recorder{TB: t}
		Require(present, true, "envoy-go", "%s", reason)
		if present.FailedWith != "" || present.SkippedWith != "" {
			t.Errorf("a prerequisite that is there failed with %q and skipped with %q, want neither", present.FailedWith, present.SkippedWith)
		}
	})
	t.Run("off GitHub Actions", func(t *testing.T) {
		fixtureenv.Unset(t, "GITHUB_ACTIONS")
		missing := &Recorder{TB: t}
		Require(missing, false, "envoy-go", "%s", reason)
		if missing.SkippedWith != reason || missing.FailedWith != "" {
			t.Errorf("a missing prerequisite with GITHUB_ACTIONS unset skipped with %q and failed with %q, want the skip %q and no failure", missing.SkippedWith, missing.FailedWith, reason)
		}
		present := &Recorder{TB: t}
		Require(present, true, "envoy-go", "%s", reason)
		if present.FailedWith != "" || present.SkippedWith != "" {
			t.Errorf("a prerequisite that is there failed with %q and skipped with %q, want neither", present.FailedWith, present.SkippedWith)
		}
	})
}

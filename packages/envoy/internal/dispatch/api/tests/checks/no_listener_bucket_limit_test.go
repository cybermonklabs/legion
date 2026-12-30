//go:build testhooks

// Limit: with no listener bucket, the ordinary results read of an installed parent's pull request
// holds no CI answer, where main read one from GitHub.
//
// A deployment that runs with NATS disabled has `deps.CIRecords` nil while `StagedCI` stays set
// (packages/envoy/cmd/dispatch/startup_message_bus.go:30-54,66-75,
// packages/envoy/cmd/dispatch/startup_application.go:32-40). Before the CI serving switch, an
// unscoped ordinary check at an installed parent's row reads the parent's key, and the read of
// that key is the listener's record alone: with no bucket it answers unread
// (api/check_states_ci.go:289-290, api/results_ci.go:549-587,640-658).
//
// Main answered the same read from GitHub: the ordinary read listed the parent's check runs,
// selection received RunsWhole true, and one unqualified run of a third-party App needs no
// GitHub Actions suite facts, so main returned the pass
// (main:api/results_ci.go:581-624, cichecks/select.go:217-274,277-316, cichecks/select_test.go:220-224).
//
// The Limit is named, not fixed: a deployment with no bucket has already given up the settler, the
// merge gate and the fallback writer, so the ordinary GET is the last of a set already given up
// there. A second route through this code for a configuration we do not run would be mechanism
// carried for ever. Production runs NATS.
//
// This test asserts what this code answers. No main-compatible variant is added: the row it needs,
// a parent's key with head_repo and head_repo_id, exists on this branch alone, so a file that
// compiles on main cannot write it.
package checks_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestWithNoListenerBucketTheResultsReadOfAnInstalledParentLosesAThirdPartyAppsRun: a writer's
// ordinary results GET at the head of an installed parent's pull request, the fork's commit, where
// GitHub lists one successful run of a third-party App for the check's job and Dispatch runs with
// no listener bucket, answers the check unread. Main answered it a pass from the same listing.
//
// The assertion is one-sided: it holds this code's answer, and main's answer is recorded above
// with its trace. A pass here means the Limit no longer holds.
func TestWithNoListenerBucketTheResultsReadOfAnInstalledParentLosesAThirdPartyAppsRun(t *testing.T) {
	t.Parallel()
	fake := apitest.NewCheckRunsFake()
	serving := testserver.ResultsGitHubOptions(t, map[string]bool{matrixFork: true, matrixParent: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, checkRunsRoute(fake.Serve))
	serving.StagedCI, serving.CiRecords = true, nil
	rig := testserver.NewBrokerTokenRigOn(t, serving)
	testserver.IssueInRepository(t, rig.Handler, "RESNB", matrixFork, "No listener bucket")
	key := apitest.IssueOfProject(t, rig.Handler, "RESNB", "a third-party App's run", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	apitest.WriteHead(t, rig.Database, matrixParent, 70, apitest.EachHeadH1, "open", key)
	if _, err := rig.Database.Pool.Exec(t.Context(),
		`update pull_request_heads set head_repo = $3, head_repo_id = 4242 where repo = $1 and number = $2`,
		matrixParent, 70, matrixFork); err != nil {
		t.Fatalf("key #70 under %s with its head in %s: %v", matrixParent, matrixFork, err)
	}
	run := apitest.CompletedRun(41, apitest.CiCheckRun, "success")
	run["app"] = map[string]any{"id": 99001, "slug": "buildkite"}
	fake.Set(apitest.EachHeadH1, run)

	answer := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, key), "c1")

	if answer.CI == nil {
		t.Fatalf("the check carries no ci answer, want one that is not a pass under the Limit")
	}
	if answer.CI.State == model.CIStatePass {
		t.Errorf("the check's CI answer is %s with no listener bucket; the Limit says this read loses main's pass, so a pass here means the Limit no longer holds and its note belongs with the change",
			answer.CI.State)
	}
	if len(answer.Results) != 0 {
		t.Errorf("the check holds %d derived results with no listener bucket, want none", len(answer.Results))
	}
}

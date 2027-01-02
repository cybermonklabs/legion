//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// The daemon names in a launch's confirmation the branch that its brief gives the task (Binding.Branch),
// once it has recorded that branch. Dispatch keeps the first branch that a confirmation names for a
// launch, and a report of the task that names no pull request takes the pull request of that branch.
// So where the answer to another launch of the issue was lost and Dispatch counts that launch first
// (report.TaskBranches), Dispatch still reads the branch that the daemon gave. Here the daemon gave the
// task work the branch legion/<issue>.build, and the branch that the id work gives holds another pull
// request at the reported commit. A later confirmation that names another branch does not move the
// launch.
func TestAReportThatNamesNoPullRequestTakesThePullRequestOfTheBranchThatTheDaemonNamedForItsLaunch(t *testing.T) {
	t.Parallel()
	const other = apitest.SettlementPull + 1
	f := branchPullFixture(t, "build", "open")
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, other, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	apitest.SeedExec(t, f.Database, "put a pull request on the branch of the id work",
		`update pull_request_heads set head_ref = $3 where repo = $1 and number = $2`, apitest.SettlementRepo, other, "legion/"+f.Issue.Key+".work")
	named := "legion/" + f.Issue.Key + ".build"
	work, producer := f.Take(t, "work", f.Team), f.Worker(t, "session-launch-branch-producer")
	binding := uuid.NewString()
	confirmWithBranch(t, f, work, producer, binding, "", http.StatusOK)
	confirmWithBranch(t, f, work, producer, binding, named, http.StatusOK)
	confirmWithBranch(t, f, work, producer, binding, "legion/"+f.Issue.Key+".work", http.StatusOK)
	receipt := f.ReportFor(t, work, binding, producer, report.Facts{Summary: "probe", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	if receipt.PullRequest != nil {
		t.Fatalf("the report that names no pull request was stored with %+v", receipt.PullRequest)
	}
	if repository, number := mergerPull(t, f, work); !strings.EqualFold(repository, apitest.SettlementRepo) || number != apitest.SettlementPull {
		t.Fatalf("the daemon named %s for the work's launch, and the work's merger names pull request %s#%d, want %s#%d, the pull request of %s",
			named, repository, number, apitest.SettlementRepo, apitest.SettlementPull, named)
	}
	var stored string
	if err := f.Database.Pool.QueryRow(t.Context(), `select coalesce(branch, '') from workflow_run_launches where issue_key = $1 and run_id = $2::uuid and launch = 1`,
		f.Issue.Key, work).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != named {
		t.Fatalf("the work's launch holds the branch %q, want %s, the first branch that a confirmation named", stored, named)
	}
}

// A launch's confirmation that names a branch that is no branch of the issue is refused, and Dispatch
// confirms nothing.
func TestALaunchThatNamesABranchOfAnotherIssueIsRefused(t *testing.T) {
	t.Parallel()
	f := branchPullFixture(t, "work", "open")
	work, producer := f.Take(t, "work", f.Team), f.Worker(t, "session-launch-branch-elsewhere")
	for _, branch := range []string{"legion/OTHER-1.work", "feature/work", "legion/" + f.Issue.Key + ".Work"} {
		apitest.WantCode(t, confirmWithBranch(t, f, work, producer, uuid.NewString(), branch, http.StatusBadRequest), apicode.RunReportInput.Name())
	}
	var launches int
	if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2::uuid`,
		f.Issue.Key, work).Scan(&launches); err != nil {
		t.Fatal(err)
	}
	if launches != 0 {
		t.Fatalf("after the refused confirmations, the work holds %d launches, want none", launches)
	}
}

// confirmWithBranch confirms the first launch of attempt at the fixture's commit with no pull request,
// as the daemon does, naming branch, and wants status.
func confirmWithBranch(t *testing.T, f testserver.TaskSettlementFixture, attempt string, worker testserver.TourCaller, binding, branch string, status int) *httptest.ResponseRecorder {
	t.Helper()
	response := f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, report.Binding{
		TeamRun: f.Team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding,
		Repository: apitest.SettlementRepo, Revision: apitest.TaskWorkflowHead, ReadinessRevision: f.LaunchRevision(t, attempt), Branch: branch,
	})
	apitest.WantStatus(t, "confirm the launch naming the branch "+branch, response, status)
	return response
}

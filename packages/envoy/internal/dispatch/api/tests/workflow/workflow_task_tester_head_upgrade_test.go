//go:build testhooks

package workflow_test

import (
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const testerUpgradeCheck = "upgrade-proof"

func TestLegacyWaitingTesterKeepsItsLaunchRevisionAfterAPush(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t)
	repositoryID, pullID := apitest.TestPullIDs(missingHeadRepo, missingHeadPull)
	forgetMissingHead(t, f)
	observe := startSignedPullIntakeWithBefore(t, f.TaskWorkflowRig)
	claim := "Dispatch: " + f.Issue.Key
	observe(missingHeadRepo, missingHeadPull, repositoryID, pullID, time.Now().UTC().Add(-time.Minute), "opened", claim, "")
	requireStoredMissingHeadPull(t, f, repositoryID, pullID, missingHeadLaunch)
	attempt, binding, tester := takeTesterBeforeHeadUpgrade(t, f)
	settle := missingHeadSettler(t, f)
	settle()
	receipt := submitTesterBeforeHeadUpgrade(t, f, attempt, binding, tester)
	initial := requireTesterHeadUpgradeState(t, f, receipt, report.TaskWaiting)
	if initial.TestedCommit != missingHeadLaunch {
		t.Fatalf("before restoring the pre-column shape, receipt %s stored tested commit %q, want %s", receipt.ID, initial.TestedCommit, missingHeadLaunch)
	}
	clearLegacyTesterCommit(t, f, receipt)

	pushAt := initial.Report.ReceivedAt.UTC().Truncate(time.Second).Add(time.Second)
	observe(missingHeadRepo, missingHeadPull, repositoryID, pullID, pushAt, "synchronize", claim, missingHeadLaunch,
		func(head map[string]any) { head["sha"] = missingHeadActual })
	requireStoredMissingHeadPull(t, f, repositoryID, pullID, missingHeadActual)
	t.Logf("signed push moved the pull to %s at %s after receipt %s arrived at %s", missingHeadActual, pushAt, receipt.ID, initial.Report.ReceivedAt)
	recordMissingHeadCheck(t, f, testerUpgradeCheck, "pass", missingHeadActual)
	requireMissingHeadCheck(t, settle(), missingHeadActual, missingHeadPull, testerUpgradeCheck, "yes")
	requireTesterHeadUpgradeState(t, f, receipt, report.TaskWaiting)

	recordMissingHeadCheck(t, f, testerUpgradeCheck, "pass", missingHeadLaunch)
	requireMissingHeadCheck(t, settle(), missingHeadLaunch, missingHeadPull, testerUpgradeCheck, "yes")
	settled := requireTesterHeadUpgradeState(t, f, receipt, report.TaskPass)
	if settled.TestedCommit != missingHeadLaunch || settled.CheckSerial <= 0 {
		t.Fatalf("receipt %s settled on %q with serial %d, want %s with a check serial", receipt.ID, settled.TestedCommit, settled.CheckSerial, missingHeadLaunch)
	}
	requireStoredMissingHeadPull(t, f, repositoryID, pullID, missingHeadActual)

	observe(missingHeadRepo, missingHeadPull, repositoryID, pullID, pushAt, "synchronize", claim, missingHeadLaunch,
		func(head map[string]any) { head["sha"] = missingHeadActual })
	settle()
	if got := requireTesterHeadUpgradeState(t, f, receipt, report.TaskPass); got.CheckSerial != settled.CheckSerial || got.TestedCommit != missingHeadLaunch {
		t.Fatalf("replayed push changed the tested commit or check serial of receipt %s: %q at %d", receipt.ID, got.TestedCommit, got.CheckSerial)
	}
	read := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "read the original tester receipt",
		f.Call(t, http.MethodGet, "/runs/"+attempt+"/reports/"+receipt.ID, tester, nil), http.StatusOK))
	if !reflect.DeepEqual(read, receipt) {
		t.Fatalf("original tester receipt = %+v, want %+v", read, receipt)
	}
	t.Logf("receipt %s settled once at launch revision %s, serial %d, while the pull was at %s", receipt.ID, settled.TestedCommit, settled.CheckSerial, missingHeadActual)
}

func takeTesterBeforeHeadUpgrade(t *testing.T, f testserver.TaskSettlementFixture) (attempt, binding string, tester testserver.TourCaller) {
	t.Helper()
	f.SetPlan(t,
		map[string]any{"id": "test", "role": "tester", "repository": missingHeadRepo, "pull_request": missingHeadPull},
		map[string]any{"id": "next", "role": "reviewer", "needs": []string{"test"}})
	attempt, tester = f.Take(t, "test", f.Team), f.Worker(t, "session-tester")
	binding = f.ConfirmAt(t, attempt, tester, missingHeadLaunch)
	confirmed := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
	placement := confirmed.LatestLaunch().Placement
	repositoryID, pullID := apitest.TestPullIDs(missingHeadRepo, missingHeadPull)
	if placement == nil || placement.Repository != missingHeadRepo || placement.PullRequest != missingHeadPull ||
		placement.RepositoryID != repositoryID || placement.PullID != pullID || placement.Revision != missingHeadLaunch {
		t.Fatalf("tester launch = %+v, want %s#%d (%d/%d) at %s", placement, missingHeadRepo, missingHeadPull, repositoryID, pullID, missingHeadLaunch)
	}
	testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
		apitest.CheckStatesBlock(testerUpgradeCheck, apitest.CiCheckOrdinary+` branches="legion/work"`, "Test the bound pull."))
	return attempt, binding, tester
}

func submitTesterBeforeHeadUpgrade(t *testing.T, f testserver.TaskSettlementFixture, attempt, binding string, tester testserver.TourCaller) report.Receipt {
	t.Helper()
	receipt := f.ReportFor(t, attempt, binding, tester, report.Facts{Summary: "Tested the bound pull", Body: "{}"})
	if receipt.Commit != "" {
		t.Fatalf("receipt = %+v, want an accepted report with no commit", receipt)
	}
	return receipt
}

func clearLegacyTesterCommit(t *testing.T, f testserver.TaskSettlementFixture, receipt report.Receipt) {
	t.Helper()
	count := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_reports where id = $1 and tested_commit = $2`, receipt.ID, missingHeadLaunch)
	if count != 1 {
		t.Fatalf("receipt %s must have stored its launch revision before modeling the pre-column shape", receipt.ID)
	}
	apitest.SeedExec(t, f.Database, "model an accepted report written before tested_commit existed",
		`update workflow_run_reports set tested_commit = null where id = $1`, receipt.ID)
}

func requireTesterHeadUpgradeState(t *testing.T, f testserver.TaskSettlementFixture, receipt report.Receipt, want report.TaskDecision) workflowstore.TaskAttempt {
	t.Helper()
	view := f.Workflow(t)
	got := apitest.TaskAttemptIn(t, view, receipt.Run)
	next := apitest.TaskSlotIn(t, view, "next")
	pass := want == report.TaskPass
	if got.Report == nil || got.Report.ID != receipt.ID || !got.Current || got.Decision != want || got.PassStands != pass ||
		next.Ready != pass || next.Attempt != "" || len(view.Attempts) != 1 || len(view.FailureRounds) != 0 {
		t.Fatalf("receipt %s: decision %q at %q, standing pass %t, dependent ready %t, dependent attempt %q, attempts %d, rounds %d; want original receipt with decision %q",
			receipt.ID, got.Decision, got.TestedCommit, got.PassStands, next.Ready, next.Attempt, len(view.Attempts), len(view.FailureRounds), want)
	}
	if got.Report.ReceivedAt == nil {
		t.Fatalf("workflow has no receipt timestamp for %s", receipt.ID)
	}
	if count := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`, f.Issue.Key, receipt.Run); count != 1 {
		t.Fatalf("tester attempt has %d receipts, want the original receipt only", count)
	}
	return got
}

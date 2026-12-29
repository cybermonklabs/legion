package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCustomTesterWaitsForTheCheckAtItsBoundRevisionNotCI(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "probe", "type": "testing"},
		map[string]any{"id": "next", "role": "reviewer", "needs": []string{"test"}})
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-probe")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	proof := checkStateAt{check: "proof", state: "no", reason: "no_result", version: 1}
	ci := checkStateAt{check: "build", state: "no", reason: "no_result", ciCase: "not_completed", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, proof, ci)

	facts := report.Facts{Summary: "Functional evidence from the probe", Commit: lifecycleNextHead}
	wantStatus(t, "refuse a report on a different revision", f.submit(t, attempt, binding, worker, facts), http.StatusConflict)
	facts.Commit = ""
	first := f.reportFor(t, attempt, binding, worker, facts)
	f.requireStoredDecision(t, first.ID, "waiting")
	if before := f.workflow(t); taskSlotIn(t, before, "next").Ready || len(before.FailureRounds) != 0 {
		t.Fatalf("a missing independent check changed readiness or opened a round: %+v", before)
	}

	yes := proof
	yes.state, yes.reason = "yes", ""
	writeHead(t, f.database, settlementRepo, settlementPull, lifecycleNextHead, "open", f.issue.Key)
	publishTesterHeads(t, f, taskTesterHead(taskWorkflowHead, settlementPull, proof, ci), taskTesterHead(lifecycleNextHead, settlementPull, yes, ci))
	f.requireStoredDecision(t, first.ID, "waiting")
	publishTesterHeads(t, f, taskTesterHead(taskWorkflowHead, settlementPull, yes, ci), taskTesterHead(lifecycleNextHead, settlementPull, yes, ci))
	f.requireStoredDecision(t, first.ID, "pass")
	if after := f.workflow(t); !taskSlotIn(t, after, "next").Ready || !taskAttemptIn(t, after, attempt).PassStands {
		t.Fatalf("the check pass did not advance the task: %+v", after)
	}
	if replay := f.reportFor(t, attempt, binding, worker, facts); replay.ID != first.ID || !replay.Facts.SameAs(facts) {
		t.Fatalf("replay lost the first receipt or author evidence: first %+v, replay %+v", first, replay)
	}
}

func TestTaskTesterReportRequiresAnApplicableCheckSet(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	pass := checkStateAt{check: "proof", state: "yes", version: 1}
	const otherPull = 71
	writeHead(t, f.database, settlementRepo, otherPull, taskWorkflowHead, "open", f.issue.Key)
	publishTesterHeads(t, f, taskTesterHead(taskWorkflowHead, otherPull, pass))
	receipt := f.reportFor(t, attempt, binding, worker, report.Facts{Summary: "Tested the bound pull request", Verdict: "pass", Body: "{}"})
	f.requireStoredDecision(t, receipt.ID, "waiting")
	publishTesterHeads(t, f, taskTesterHead(taskWorkflowHead, settlementPull, pass))
	f.requireStoredDecision(t, receipt.ID, "pass")
}

func TestNativeTesterIgnoresSubmittedFailureWhenChecksPass(t *testing.T) {
	for _, tc := range []struct {
		name  string
		check []checkStateAt
	}{
		{name: "empty_scope"},
		{name: "passing_check", check: []checkStateAt{{check: "proof", version: 1, state: "yes"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTaskSettlementFixture(t,
				map[string]any{"id": "test", "role": "tester"},
				map[string]any{"id": "review", "role": "reviewer", "needs": []string{"test"}})
			attempt := f.take(t, "test", f.team)
			worker := f.worker(t, "session-tester")
			binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
			f.publishAt(t, taskWorkflowHead, nil, tc.check...)

			facts := report.Facts{Summary: "Completed the test", Commit: taskWorkflowHead, Verdict: "fail", Body: "{}"}
			receipt := f.reportFor(t, attempt, binding, worker, facts)
			f.requireStoredDecision(t, receipt.ID, "pass")
			view := f.workflow(t)
			if !taskSlotIn(t, view, "review").Ready || len(view.FailureRounds) != 0 {
				t.Fatalf("the submitted verdict changed the successor or opened a failure round: %+v", view)
			}
			if replay := f.reportFor(t, attempt, binding, worker, facts); replay.ID != receipt.ID {
				t.Fatalf("replay returned receipt %s, want %s", replay.ID, receipt.ID)
			}
			notices := taskNoticeDeliveries(t, f)
			if len(notices) != 1 || notices[0].Target != "session:"+worker.Token || !strings.Contains(notices[0].Body, "VERDICT_NOT_TAKEN") {
				t.Fatalf("tester notices = %+v, want one unused-verdict notice to %s", notices, worker.Token)
			}
		})
	}
}

func TestNativeTesterWithoutReportedCommitUsesItsPullHeadAtCompletion(t *testing.T) {
	nativeTesterUsesCompletionHead(t, "")
}

func TestNativeTesterUsesItsReportedCommitAtCompletion(t *testing.T) {
	nativeTesterUsesCompletionHead(t, lifecycleNextHead)
}

func nativeTesterUsesCompletionHead(t *testing.T, commit string) {
	t.Helper()
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	if commit != "" {
		const other = "different/widgets"
		writeHead(t, f.database, other, settlementPull, commit, "open", f.issue.Key)
		verifyFixturePullRepository(t, f.database, other, settlementPull)
		unrelated := taskTesterHead(commit, settlementPull, checkStateAt{check: "proof", version: 1, state: "yes"})
		unrelated.repo = other
		publishTesterHeads(t, f, unrelated)
		wantStatus(t, "refuse the same number and reported revision from another repository",
			f.submit(t, attempt, binding, worker, report.Facts{Summary: "Tested a different pull", Commit: commit, Body: "{}"}), http.StatusConflict)
	}
	writeHead(t, f.database, settlementRepo, settlementPull, lifecycleNextHead, "open", f.issue.Key)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	failed := checkStateAt{check: "proof", version: 1, state: "no", reason: "fail"}
	passed := checkStateAt{check: "proof", version: 1, state: "yes"}
	publishTesterHeads(t, f, taskTesterHead(taskWorkflowHead, settlementPull, failed),
		taskTesterHead(lifecycleNextHead, settlementPull, passed))

	facts := report.Facts{Summary: "Completed after the pull advanced", Commit: commit, Body: "{}"}
	receipt := f.reportFor(t, attempt, binding, worker, facts)
	f.requireStoredDecision(t, receipt.ID, "pass")
	if !receipt.Facts.SameAs(facts) {
		t.Fatalf("the receipt changed the submitted facts: got %+v, want %+v", receipt.Facts, facts)
	}
	movedAgain := strings.Repeat("b", 40)
	writeHead(t, f.database, settlementRepo, settlementPull, movedAgain, "open", f.issue.Key)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	publishTesterHeads(t, f, taskTesterHead(lifecycleNextHead, settlementPull, passed),
		taskTesterHead(movedAgain, settlementPull, failed))
	if replay := f.reportFor(t, attempt, binding, worker, facts); replay.ID != receipt.ID || !replay.Facts.SameAs(facts) {
		t.Fatalf("replay selected a different subject: first %+v, replay %+v", receipt, replay)
	}
	if tested := taskAttemptIn(t, f.workflow(t), attempt); !tested.PassStands {
		t.Fatalf("the later pull head invalidated the test of its completion head: %+v", tested)
	}
}

func TestBoundNativeTesterRefusesTheSiblingPullAtTheSameHead(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	const sibling = settlementPull + 1
	f.serveTaskPullIdentity(settlementRepo, sibling)
	writeHead(t, f.database, settlementRepo, sibling, taskWorkflowHead, "open", f.issue.Key)
	verifyFixturePullRepository(t, f.database, settlementRepo, sibling)
	seedExec(t, f.database, "attribute the sibling pull independently",
		`update pull_request_heads set attribution_complete = true where repo = $1 and number = $2`,
		settlementRepo, sibling)

	wantStatus(t, "refuse a sibling pull named by a tester bound to a different pull",
		f.submit(t, attempt, binding, worker, report.Facts{Summary: "Tested the sibling pull", Commit: taskWorkflowHead, Body: "{}",
			PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: sibling}}), http.StatusConflict)
	got := taskAttemptIn(t, f.workflow(t), attempt)
	if got.LatestLaunch() == nil || got.LatestLaunch().Placement == nil ||
		got.LatestLaunch().Placement.PullRequest != settlementPull || got.Report != nil {
		t.Fatalf("expected a live launch still bound to pull %d with no report: %+v", settlementPull, got)
	}
}

func TestNativeTesterWithoutReportedCommitSatisfiesTheMergeGateAtItsTestedHead(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	seedExec(t, f.database, "attribute the exact pull to the issue", `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, settlementRepo, settlementPull, f.issue.Key)
	author := f.worker(t, "session-author")
	work := f.take(t, "work", f.team)
	f.reportFor(t, work, f.confirmAt(t, work, author, taskWorkflowHead), author, report.Facts{
		Summary: "Completed the work", Commit: taskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
	})
	gate := NewGateReader(f.served.deps, nil)
	verdict := func() []string {
		t.Helper()
		result, err := gate.ResultsAt(t.Context(), f.issue.Key, taskWorkflowHead, settlementRepo, "", settlementPull)
		if err != nil || !result.Read {
			t.Fatalf("read the managed merge gate for the exact pull: %+v, %v", result, err)
		}
		return result.Failing
	}
	if before := verdict(); !slices.Contains(before, "independent_pass:work") {
		t.Fatalf("the gate had no independent pass before the tester reported, got %v", before)
	}
	tester := f.worker(t, "session-tester")
	test := f.take(t, "test", f.team)
	binding := f.confirmAt(t, test, tester, taskWorkflowHead)
	f.publishAt(t, taskWorkflowHead, nil, checkStateAt{check: "proof", version: 1, state: "yes"})
	receipt := f.reportFor(t, test, binding, tester, report.Facts{Summary: "Checked the pull", Body: "{}"})
	f.requireStoredDecision(t, receipt.ID, "pass")
	if receipt.Commit != "" {
		t.Fatalf("the receipt acquired a commit the tester did not submit: %+v", receipt)
	}
	if after := verdict(); len(after) != 0 {
		t.Fatalf("the standing tester at %s should satisfy the managed gate, which still reports %v", taskWorkflowHead, after)
	}
}

func TestNativeTesterWithoutATestedHeadNotifiesTheArchitectOnce(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester", "workspace": "issue"})
	owner := f.worker(t, "session-architect")
	wantStatus(t, "register the issue architect", f.call(t, http.MethodPut, "/role-holder-session-set", f.daemon,
		map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-headless-tester")
	binding := f.confirmRevision(t, attempt, worker, "")
	f.publishAt(t, taskWorkflowHead, nil, checkStateAt{check: "unrelated-proof", version: 1, state: "yes"})

	facts := report.Facts{Summary: "The report has no tested commit", Body: "{}"}
	first := f.reportFor(t, attempt, binding, worker, facts)
	if replay := f.reportFor(t, attempt, binding, worker, facts); replay.ID != first.ID {
		t.Fatalf("replay returned receipt %s, want %s", replay.ID, first.ID)
	}
	if got := taskAttemptIn(t, f.workflow(t), attempt); got.Decision != report.TaskWaiting || got.CheckSerial != 0 {
		t.Fatalf("the headless report has decision %s and serial %d, want waiting and no serial", got.Decision, got.CheckSerial)
	}
	notices := taskNoticeDeliveries(t, f)
	if len(notices) != 1 || notices[0].Target != "session:"+owner.Token || !strings.Contains(notices[0].Body, first.ID) {
		t.Fatalf("headless report notices = %+v, want one notice of %s to %s", notices, first.ID, owner.Token)
	}
}

func TestNativeTesterHeadlessNoticeReachesTheArchitectWhoseWriteWasWaiting(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester", "workspace": "issue"})
	owner := f.worker(t, "session-arriving-architect")
	worker := f.worker(t, "session-headless-tester")
	attempt := f.take(t, "test", f.team)
	binding := f.confirmRevision(t, attempt, worker, "")
	reportRequest := f.reportRequest(t, attempt, worker, report.Submission{Launch: 1, BindingID: binding,
		Facts: report.Facts{Summary: "No checkout was available", Body: "{}"}}, uuid.NewString())
	roleRequest := f.requestFor(t, http.MethodPut, "/role-holder-session-set", f.daemon,
		map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: owner.Token}}})

	ctx := t.Context()
	held, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(ctx)
	if _, err := held.Exec(ctx, `lock table workflow_run_reports in share mode`); err != nil {
		t.Fatal(err)
	}
	waiter := func(blocker int, locktype string) (int, bool) {
		var pid int
		if err := f.database.Pool.QueryRow(ctx, `select coalesce(min(l.pid), 0)
			from pg_locks l join pg_stat_activity a on a.pid = l.pid
			where not l.granted and a.datname = current_database()
				and l.locktype = $2 and $1 = any(pg_blocking_pids(l.pid))`, blocker, locktype).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0
	}
	reports := make(chan *httptest.ResponseRecorder, 1)
	go func() { reports <- f.serve(reportRequest) }()
	reportPID := testwait.UntilBeforeAnswer(t, "the tester to hold the issue lock and wait for the receipt table",
		"the tester report", reports, func() (int, bool) { return waiter(int(held.Conn().PgConn().PID()), "relation") })
	roles := make(chan *httptest.ResponseRecorder, 1)
	go func() { roles <- f.serve(roleRequest) }()
	testwait.UntilBeforeAnswer(t, "the role publication transaction to wait on the tester's owner lock",
		"the architect publication", roles, func() (int, bool) { return waiter(reportPID, "advisory") })
	if err := held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	receipt := decodeBody[report.Receipt](t, wantStatus(t, "the tester commits while the architect is vacant",
		testwait.Receive(t, "the tester report", reports), http.StatusOK))
	wantStatus(t, "the architect claims the role after the tester commits",
		testwait.Receive(t, "the architect publication", roles), http.StatusOK)
	if notices := taskNoticeDeliveries(t, f); len(notices) != 1 || notices[0].Target != "session:"+owner.Token ||
		!strings.Contains(notices[0].Body, receipt.ID) {
		t.Fatalf("the queued architect's publication left notices %+v, want one to %s identifying %s", notices, owner.Token, receipt.ID)
	}
}

func TestNativeTesterWaitsForTheMissingCheckAndNamesEveryFailure(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	worker := f.worker(t, "session-tester")
	test := f.take(t, "test", f.team)
	binding := f.confirmAt(t, test, worker, taskWorkflowHead)
	failed := checkStateAt{check: "second-proof", state: "no", reason: "fail", version: 1}
	missing := checkStateAt{check: "first-proof", state: "no", reason: "no_result", version: 1}
	ci := checkStateAt{check: "declared-build", state: "no", reason: "fail", ciCase: "failure", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, failed, missing, ci)
	receipt := f.reportFor(t, test, binding, worker,
		report.Facts{Summary: "Testing is complete", Commit: taskWorkflowHead, Body: "{}"})
	f.requireStoredDecision(t, receipt.ID, "waiting")
	if before := f.workflow(t); taskSlotIn(t, before, "test").Attempt != test || len(before.FailureRounds) != 0 {
		t.Fatalf("the missing result started a failure round: %+v", before)
	}

	missing.reason = "fail"
	f.publishAt(t, taskWorkflowHead, nil, failed, missing, ci)
	f.requireStoredDecision(t, receipt.ID, "fail")
	after := f.workflow(t)
	if got := taskAttemptIn(t, after, test).FailedChecks; !slices.Equal(got, []string{"first-proof", "second-proof"}) {
		t.Fatalf("failed testing checks = %v, want both manual failures and no CI check", got)
	}
}

func TestNativeTesterSettlesAnAlreadyFailedCheckOnSubmission(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	f.publishAt(t, taskWorkflowHead, nil, checkStateAt{check: "failed-proof", state: "no", reason: "fail", version: 1})

	receipt := f.reportFor(t, attempt, binding, worker,
		report.Facts{Summary: "Checked the exact pull head", Commit: taskWorkflowHead, Body: "{}"})
	f.requireStoredDecision(t, receipt.ID, "fail")
	if got := taskAttemptIn(t, f.workflow(t), attempt).FailedChecks; !slices.Equal(got, []string{"failed-proof"}) {
		t.Fatalf("the immediate verdict named failed checks %v, want failed-proof", got)
	}
}

func TestLegacyWaitingTesterStillSettlesOnAKnownFailure(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-legacy-tester")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	pending := checkStateAt{check: "pending-proof", state: "no", reason: "no_result", version: 1}
	failure := checkStateAt{check: "other-proof", state: "no", reason: "no_result", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, pending, failure)
	receipt := f.reportFor(t, attempt, binding, worker, report.Facts{Summary: "Recorded by the earlier release",
		Commit: taskWorkflowHead, Body: "{}"})
	f.requireStoredDecision(t, receipt.ID, "waiting")
	seedExec(t, f.database, "retain the pre-native receipt shape",
		`update workflow_run_reports set tested_head = null, testing_notice_due_at = null where issue_key = $1 and id = $2`,
		f.issue.Key, receipt.ID)
	failure.reason = "fail"
	f.publishAt(t, taskWorkflowHead, nil, pending, failure)
	f.requireStoredDecision(t, receipt.ID, "fail")
}

func TestNativeTesterUsesAReportedFormerHeadOfItsBoundPull(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	writeHead(t, f.database, settlementRepo, settlementPull, lifecycleNextHead, "open", f.issue.Key)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	next := strings.Repeat("b", 40)
	pushed := time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, nil, withTestPullIDs(delivery.PullRequestHead{
		Repo: settlementRepo, Number: settlementPull, State: "open", HeadSHA: next, HeadRef: "legion/work", BaseRef: "main",
		VerifiedHeadRepository: settlementRepo, IssueKey: &f.issue.Key, AttributionSource: "title", AttributionComplete: true,
		EventAt: &pushed, FromEvent: true, Before: lifecycleNextHead,
	})); err != nil {
		t.Fatal(err)
	}
	current, err := workflowstore.ReadTaskPullHead(t.Context(), f.database.Pool, settlementRepo, settlementPull)
	repositoryID, pullID := testPullIDs(settlementRepo, settlementPull)
	if err != nil || current.Head != next || current.InRepository == nil || !*current.InRepository ||
		current.RepositoryID != repositoryID || current.PullRequestID != pullID {
		t.Fatalf("the synchronize event did not retain verified pull identity at %s: %+v, %v", next, current, err)
	}
	var former bool
	if err := f.database.Pool.QueryRow(t.Context(), `select exists(select from pull_request_former_heads
		where repo = $1 and number = $2 and head_sha = $3)`, settlementRepo, settlementPull, lifecycleNextHead).Scan(&former); err != nil || !former {
		t.Fatalf("the synchronize event did not retain %s as a former head of the bound pull: %t, %v", lifecycleNextHead, former, err)
	}
	publishTesterHeads(t, f,
		taskTesterHead(lifecycleNextHead, settlementPull, checkStateAt{check: "proof", state: "yes", version: 1}),
		taskTesterHead(next, settlementPull, checkStateAt{check: "proof", state: "no", reason: "fail", version: 1}))
	result := f.reportFor(t, attempt, binding, worker, report.Facts{
		Summary: "The test ran at the former head before the pull moved", Commit: lifecycleNextHead, Body: "{}"})
	f.requireStoredDecision(t, result.ID, "pass")
}

func TestNativeTesterLeavesTestDeclaredChecksToCI(t *testing.T) {
	for _, declared := range []checkStateAt{
		{check: "tagged-target", state: "no", reason: "no_result", ciCase: "test_not_run", version: 1},
		{check: "tagged-target", state: "no", reason: "fail", ciCase: "test_fail", version: 1},
		{check: "tagged-target", state: "unknown", reason: "pass_and_fail", ciCase: "test_unknown", version: 1},
	} {
		t.Run(declared.ciCase, func(t *testing.T) {
			f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
			worker := f.worker(t, "session-tester")
			attempt := f.take(t, "test", f.team)
			binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
			manual := checkStateAt{check: "manual-proof", state: "yes", version: 1}
			f.publishAt(t, taskWorkflowHead, nil, declared, manual)
			first := f.reportFor(t, attempt, binding, worker,
				report.Facts{Summary: "Completed the manual check", Commit: taskWorkflowHead, Body: "{}"})
			f.requireStoredDecision(t, first.ID, "pass")
			view := f.workflow(t)
			if len(view.Checks) != 1 || view.Checks[0].Head != taskWorkflowHead ||
				!slices.ContainsFunc(view.Checks[0].Checks, func(check workflowstore.TaskCheck) bool {
					return check.ID == declared.check && check.CI == declared.ciCase
				}) {
				t.Fatalf("published checks do not include the declared target's %s result: %+v", declared.ciCase, view.Checks)
			}
			if got := taskAttemptIn(t, view, attempt).CheckSerial; got != view.Checks[0].Serial {
				t.Fatalf("the report stores serial %d, want the published serial %d", got, view.Checks[0].Serial)
			}
			manual.state, manual.reason = "no", "fail"
			f.publishAt(t, taskWorkflowHead, nil, declared, manual)
			f.requireStoredDecision(t, first.ID, "fail")
			if got := taskAttemptIn(t, f.workflow(t), attempt).FailedChecks; !slices.Equal(got, []string{manual.check}) {
				t.Fatalf("the same scope named these failures %v, want %s alone", got, manual.check)
			}
		})
	}
}

func TestNativeTesterWaitNoticeSurvivesRestartAndDoesNotRepeat(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	owner := f.worker(t, "session-architect")
	wantStatus(t, "register the issue architect", f.call(t, http.MethodPut, "/role-holder-session-set", f.daemon,
		map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	worker := f.worker(t, "session-tester")
	attempt := f.take(t, "test", f.team)
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	missing := checkStateAt{check: "a-missing-proof", state: "no", reason: "no_result", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, missing)
	facts := report.Facts{Summary: "The independent check has yet to arrive", Commit: taskWorkflowHead, Body: "{}"}
	receipt := f.reportFor(t, attempt, binding, worker, facts)
	f.requireStoredDecision(t, receipt.ID, "waiting")
	// An older Dispatch settler can consume generic check marks during a rolling release.
	seedExec(t, f.database, "consume the old settler's generic marks",
		`delete from check_states_owed where issue_key = $1`, f.issue.Key)
	f.settler = newCheckStatesSettler(f.served.deps, nil, checkStatesTestSchedule, checkStatesHooks{})
	wait, scheduled, err := f.settler.nextDue(t.Context())
	if err != nil || !scheduled || wait.Seconds() <= 590 || wait.Seconds() > 600 {
		t.Fatalf("restarted settler schedules tester notice in %s, scheduled %t, error %v, want ten minutes from acceptance", wait, scheduled, err)
	}
	settle := func() {
		t.Helper()
		marks, failures, err := dueMarksOf(t.Context(), f.database.Pool, f.issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		set := taskTesterHead(taskWorkflowHead, settlementPull, missing)
		if _, err := f.settler.publish(t.Context(), f.issue.Key, marks, failures, checkStatesComputed{
			artifact: &f.issue.Document, pullScopeOwed: f.scopeMarks(t), heads: []headStates{set},
		}); err != nil {
			t.Fatal(err)
		}
	}
	settle()
	if notices := taskNoticeDeliveries(t, f); len(notices) != 0 {
		t.Fatalf("the architect got a notice before the deadline: %+v", notices)
	}
	seedExec(t, f.database, "advance only the persisted tester deadline",
		`update workflow_run_reports set testing_notice_due_at = clock_timestamp() where issue_key = $1 and id = $2`, f.issue.Key, receipt.ID)
	due, err := f.settler.owedIssues(t.Context())
	if err != nil || !slices.Contains(due, f.issue.Key) {
		t.Fatalf("tester notice after generic wake removal: due issues %v, error %v, want %s", due, err, f.issue.Key)
	}
	settle()
	if replay := f.reportFor(t, attempt, binding, worker, facts); replay.ID != receipt.ID {
		t.Fatalf("replay returned receipt %s, want %s", replay.ID, receipt.ID)
	}
	seedExec(t, f.database, "wake the same issue again", `select check_states_owe($1)`, f.issue.Key)
	settle()
	notices := taskNoticeDeliveries(t, f)
	if len(notices) != 1 || notices[0].Target != "session:"+owner.Token ||
		!strings.Contains(notices[0].Body, receipt.ID) || !strings.Contains(notices[0].Body, "a-missing-proof") {
		t.Fatalf("notices after deadline and replay = %+v, want one named check notice for receipt %s", notices, receipt.ID)
	}
	f.requireStoredDecision(t, receipt.ID, "waiting")
	missing.state, missing.reason = "yes", ""
	f.publishAt(t, taskWorkflowHead, nil, missing)
	f.requireStoredDecision(t, receipt.ID, "pass")
}

func TestNativeTesterDeadlineWakesWhenTheVacantArchitectRoleIsFilled(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	owner := f.worker(t, "session-architect-arrives")
	worker := f.worker(t, "session-tester")
	attempt := f.take(t, "test", f.team)
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	f.publishAt(t, taskWorkflowHead, nil, checkStateAt{check: "proof", state: "no", reason: "no_result", version: 1})
	receipt := f.reportFor(t, attempt, binding, worker, report.Facts{Summary: "Still waiting for the manual check",
		Commit: taskWorkflowHead, Body: "{}"})
	f.requireStoredDecision(t, receipt.ID, "waiting")
	seedExec(t, f.database, "consume any generic check marks", `delete from check_states_owed where issue_key = $1`, f.issue.Key)
	if wait, scheduled, err := f.settler.nextDue(t.Context()); err != nil || scheduled {
		t.Fatalf("vacancy schedules notice in %s, scheduled %t, error %v", wait, scheduled, err)
	}
	conn, err := f.database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(t.Context(), `listen `+CheckStatesOwedChannel); err != nil {
		t.Fatal(err)
	}
	defer conn.Exec(t.Context(), `unlisten `+CheckStatesOwedChannel)
	wantStatus(t, "register the architect before the tester deadline", f.call(t, http.MethodPut, "/role-holder-session-set", f.daemon,
		map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	bounded, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if notice, err := conn.Conn().WaitForNotification(bounded); err != nil || notice.Channel != CheckStatesOwedChannel {
		t.Fatalf("the new architect did not wake the sleeping check scheduler: %v %v", notice, err)
	}
	if wait, scheduled, err := f.settler.nextDue(t.Context()); err != nil || !scheduled || wait < 590*time.Second || wait > 600*time.Second {
		t.Fatalf("reawakened settler schedules notice in %s, scheduled %t, error %v", wait, scheduled, err)
	}
	if notices := taskNoticeDeliveries(t, f); len(notices) != 0 {
		t.Fatalf("the new architect got the notice before its deadline: %+v", notices)
	}
}

func TestTaskTesterWithoutPullUsesTheAttestedProducersChecks(t *testing.T) {
	f := newTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
	const sibling = settlementPull + 1
	writeHead(t, f.database, settlementRepo, sibling, taskWorkflowHead, "open", f.issue.Key)
	seedExec(t, f.database, "give the two pulls different check scopes", `
		update pull_request_heads set head_ref = case when number = $3 then 'original' else 'sibling' end
		where repo = $1 and issue_key = $2`, settlementRepo, f.issue.Key, settlementPull)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	verifyFixturePullRepository(t, f.database, settlementRepo, sibling)
	document := createIssueDocument(t, f.handler, f.issue.Key, "verification.md",
		checkStatesBlock("original-proof", ciCheckOrdinary+` branches="original"`, "Exercise the original work.")+"\n"+
			checkStatesBlock("sibling-proof", ciCheckOrdinary+` branches="sibling"`, "Exercise the sibling work."))
	work := f.take(t, "work", f.team)
	producer := f.worker(t, "session-attested-producer")
	f.reportFor(t, work, f.confirmAt(t, work, producer, taskWorkflowHead), producer, report.Facts{
		Summary: "Produced the original work", Commit: taskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
	})
	test := f.take(t, "test", f.team)
	worker := f.worker(t, "session-revision-only-tester")
	binding := f.confirmRevision(t, test, worker, taskWorkflowHead)
	bound := taskAttemptIn(t, f.workflow(t), test)
	if launch := bound.LatestLaunch(); launch == nil || launch.Placement == nil ||
		launch.Placement.PullRequest != 0 || launch.Placement.Revision != taskWorkflowHead ||
		len(bound.Inputs) != 1 || bound.Inputs[0] != (workflowstore.AttemptInput{Attempt: work, Attests: true}) {
		t.Fatalf("tester was not bound to the original work by revision and input: %+v", bound)
	}

	publish := func(original, other checkStateAt, includeOriginal bool) {
		t.Helper()
		set := headStates{repo: settlementRepo, head: taskWorkflowHead, verificationVersion: 1,
			pullRequests: []int{sibling}, checks: []string{"sibling-proof"}, states: []checkStateAt{other},
			pullChecks: []workflowstore.PullCheckScope{
				{Repository: settlementRepo, Number: sibling, Branch: "sibling", Checks: []string{"sibling-proof"}},
			}}
		if includeOriginal {
			set.pullRequests = append(set.pullRequests, settlementPull)
			set.checks = append(set.checks, "original-proof")
			set.states = append(set.states, original)
			set.pullChecks = append(set.pullChecks, workflowstore.PullCheckScope{
				Repository: settlementRepo, Number: settlementPull, Branch: "original", Checks: []string{"original-proof"},
			})
		}
		if _, err := f.settler.publish(t.Context(), f.issue.Key, nil, 0,
			checkStatesComputed{artifact: &document.ID, pullScopeOwed: f.scopeMarks(t), heads: []headStates{set}}); err != nil {
			t.Fatal(err)
		}
	}
	original := checkStateAt{check: "original-proof", version: 1, state: "no", reason: "no_result"}
	other := checkStateAt{check: "sibling-proof", version: 1, state: "no", reason: "fail"}
	publish(original, other, false)
	// A tester of a pull's merge names the head it tested, as a launched tester's report does.
	receipt := f.reportFor(t, test, binding, worker, report.Facts{Summary: "Reported the bound test", Verdict: "pass", Body: "{}", Commit: taskWorkflowHead})
	f.requireStoredDecision(t, receipt.ID, "waiting")
	publish(original, other, true)
	f.requireStoredDecision(t, receipt.ID, "waiting")
	if view := f.workflow(t); len(view.FailureRounds) != 0 || taskSlotIn(t, view, "work").Attempt != work {
		t.Fatalf("the sibling's failure returned the original work: %+v", view)
	}

	original.state, original.reason = "yes", ""
	publish(original, other, true)
	f.requireStoredDecision(t, receipt.ID, "pass")
	if got := taskAttemptIn(t, f.workflow(t), test); got.Report == nil || got.Report.ID != receipt.ID ||
		!got.Report.ForLaunch(f.issue.Key, test, 1, worker.Token) || !got.PassStands {
		t.Fatalf("the original check did not settle the bound tester's receipt: %+v", got)
	}

	original.state, original.reason = "no", "fail"
	other.state, other.reason = "yes", ""
	publish(original, other, true)
	f.requireStoredDecision(t, receipt.ID, "fail")
	before := f.workflow(t)
	if len(before.Attempts) != 2 || taskSlotIn(t, before, "work").Attempt != work ||
		len(before.FailureRounds) != 1 || !slices.Equal(before.FailureRounds[0].Failed, []string{work}) {
		t.Fatalf("publishing the failed check must keep the work selected and freeze its exact round: %+v", before)
	}
	architect := f.worker(t, "session-exact-testing-architect")
	wantStatus(t, "register the architect before taking the tested work's retry",
		f.call(t, http.MethodPut, "/role-holder-session-set", f.daemon,
			map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: architect.Token}}}), http.StatusOK)
	before = f.workflow(t)
	round := before.FailureRounds[0]
	grant := decodeBody[report.TaskGrant](t, wantStatus(t, "take the tested work's retry",
		f.retryAt(t, "work", architect.Token, before, report.TaskRetry{Attempt: work, Round: round.ID,
			Reports: []string{receipt.ID}}), http.StatusOK))
	after := f.workflow(t)
	next := taskSlotIn(t, after, "work").Attempt
	returned := taskAttemptIn(t, after, next)
	if len(after.Attempts) != 3 || next != grant.Attempt || next == work || returned.Previous != work ||
		!slices.Equal(returned.Findings, []string{receipt.ID}) || len(after.FailureRounds) != 0 ||
		taskSlotIn(t, after, "test").Attempt != test {
		t.Fatalf("the original check did not return exactly the attested attempt %s: %+v", work, after)
	}
	var rounds int
	var failed, members []string
	var finished bool
	if err := f.database.Pool.QueryRow(t.Context(), `select count(*) over (), failed::text[], members::text[], finished_at is not null
		from workflow_task_failure_rounds where issue_key = $1`, f.issue.Key).Scan(&rounds, &failed, &members, &finished); err != nil ||
		rounds != 1 || !finished || !slices.Equal(failed, []string{work}) || !slices.Equal(members, []string{test}) {
		t.Fatalf("the issue holds %d failure rounds, the first failing %v with members %v (finished=%t); want one finished round failing exactly %s, with the tester %s: %v",
			rounds, failed, members, finished, work, test, err)
	}
}

func (f taskSettlementFixture) confirmRevision(t *testing.T, attempt string, worker tourCaller, head string) string {
	t.Helper()
	binding := uuid.NewString()
	wantStatus(t, "confirm the task with a revision and no pull request",
		f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, f.daemon, report.Binding{
			TeamRun: f.team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding,
			Repository: settlementRepo, Revision: head, ReadinessRevision: f.launchRevision(t, attempt),
		}), http.StatusOK)
	return binding
}

func TestHistoricalTesterWithoutATestedHeadKeepsNoOtherHeadsPass(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester", "workspace": "issue"})
	owner := f.worker(t, "session-architect")
	wantStatus(t, "register the architect for an inconclusive report", f.call(t, http.MethodPut, "/role-holder-session-set", f.daemon,
		map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-headless-tester")
	binding := uuid.NewString()
	wantStatus(t, "confirm the issue workspace without inventing a tested head", f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, f.daemon,
		map[string]any{"team_run": f.team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
			"repository": settlementRepo, "readiness_revision": f.launchRevision(t, attempt)}), http.StatusOK)
	var head string
	if err := f.database.Pool.QueryRow(t.Context(), `select coalesce(placement->>'revision', '')
		from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`, f.issue.Key, attempt).Scan(&head); err != nil || head != "" {
		t.Fatalf("the launch has tested head %q, want none (%v)", head, err)
	}
	wantStatus(t, "retire the headless launch", f.call(t, http.MethodDelete, "/runs/"+attempt+"/launches/1", f.daemon, nil), http.StatusOK)
	publishTesterHeads(t, f, taskTesterHead(taskWorkflowHead, settlementPull, checkStateAt{check: "proof", state: "yes", version: 1}))
	before := f.workflow(t)
	facts := report.Facts{Summary: "The finished launch supplied no tested revision", Verdict: "pass", Body: "{}"}
	first := decodeBody[report.Receipt](t, wantStatus(t, "keep the report without borrowing the unrelated head", f.submit(t, attempt, binding, worker, facts), http.StatusOK))
	if first.ID == "" || first.Status != report.Historical {
		t.Fatalf("headless report receipt = %+v, want history", first)
	}
	replay := decodeBody[report.Receipt](t, wantStatus(t, "replay the headless report", f.submit(t, attempt, binding, worker, facts), http.StatusOK))
	publishTesterHeads(t, f, taskTesterHead(taskWorkflowHead, settlementPull, checkStateAt{check: "proof", state: "no", reason: "fail", version: 1}))
	after := f.workflow(t)
	if !reflect.DeepEqual(replay, first) || !reflect.DeepEqual(after.Attempts, before.Attempts) ||
		len(after.Defects) != 0 || len(after.FailureRounds) != 0 {
		t.Fatalf("the headless report changed standing work: first %+v, replay %+v, before %+v, after %+v", first, replay, before, after)
	}
	notices := taskNoticeDeliveries(t, f)
	if len(notices) != 1 || notices[0].Target != "session:"+owner.Token || !strings.Contains(notices[0].Body, first.ID) {
		t.Fatalf("headless report notices = %+v, want one notice to %s identifying receipt %s", notices, owner.Token, first.ID)
	}
}

// R34: the report of a retired launch is history only. A failure at a merged input records no
// defect, the same as a failure at an unmerged one.
func TestTaskTesterHistoricalReportTakesOnlyItsBoundRevisionOnce(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		state, reason, ci     string
		merged, tell, missing bool
	}{
		{name: "pass", state: "yes", merged: true},
		{name: "merged failure", state: "no", reason: "fail", merged: true},
		{name: "CI-only failure does not become a tester defect", state: "no", reason: "fail", ci: "failure", merged: true},
		{name: "unmerged failure", state: "no", reason: "fail"},
		{name: "CI still running does not make a tester report indecisive", state: "no", reason: "no_result", ci: "not_completed", merged: true},
		{name: "missing independent result", state: "no", reason: "no_result", merged: true, tell: true},
		{name: "one missing result alongside an independent failure", state: "no", reason: "fail", merged: true, tell: true, missing: true},
		{name: "missing check set", merged: true, tell: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTaskSettlementFixture(t, joinedTask(),
				map[string]any{"id": "late", "role": "tester", "attests": []string{"join"}},
				map[string]any{"id": "current", "role": "tester"})
			owner := f.worker(t, "session-architect")
			wantStatus(t, "register the issue architect", f.call(t, http.MethodPut, "/role-holder-session-set", f.daemon,
				map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
			producer := f.take(t, "join", f.team)
			f.reportJoin(t, producer, taskWorkflowHead, taskWorkflowHead)
			late := f.take(t, "late", f.team)
			worker := f.worker(t, "session-tester")
			binding := f.confirmRevision(t, late, worker, taskWorkflowHead)
			wantStatus(t, "retire the tester's report launch", f.call(t, http.MethodDelete, "/runs/"+late+"/launches/1", f.daemon, nil), http.StatusOK)

			if tc.merged {
				recordHistoricalDefectTestDelivery(t, f, taskWorkflowHead)
			} else {
				writeHead(t, f.database, settlementRepo, settlementPull, lifecycleNextHead, "open", f.issue.Key)
			}
			if got := taskAttemptIn(t, f.workflow(t), producer).Delivered; got != tc.merged {
				t.Fatalf("fixture delivery is %t, want %t", got, tc.merged)
			}
			otherHead := taskTesterHead(lifecycleNextHead, settlementPull, checkStateAt{check: "proof", state: "yes", version: 1})
			heads := []headStates{otherHead}
			if tc.state != "" {
				tested := taskTesterHead(taskWorkflowHead, settlementPull,
					checkStateAt{check: "proof", state: tc.state, reason: tc.reason, ciCase: tc.ci, version: 1})
				if tc.missing {
					tested.checks = append(tested.checks, "another-proof")
				}
				heads = append(heads, tested)
			}
			publishTesterHeads(t, f, heads...)
			current := f.take(t, "current", f.team)
			before := f.workflow(t)
			facts := report.Facts{Summary: "Evidence delivered after retirement", Verdict: "pass", Body: "{}"}
			if tc.name == "pass" {
				facts.Commit = taskWorkflowHead
				facts.Verdict, facts.FailedTasks = "fail", []string{"join"}
			}
			first := decodeBody[report.Receipt](t, wantStatus(t, "accept the bound late tester evidence", f.submit(t, late, binding, worker, facts), http.StatusOK))
			if first.ID == "" || first.Status != report.Historical || !first.ForLaunch(f.issue.Key, late, 1, worker.Token) || !first.Facts.SameAs(facts) {
				t.Fatalf("historical receipt lost the report facts: %+v", first)
			}
			check := func(compareReadiness bool) {
				t.Helper()
				after := f.workflow(t)
				if !reflect.DeepEqual(after.Attempts, before.Attempts) || !reflect.DeepEqual(after.FailureRounds, before.FailureRounds) ||
					compareReadiness && !reflect.DeepEqual(after.Tasks, before.Tasks) {
					t.Fatalf("history changed task %s or failure rounds: before %+v, after %+v", current, before, after)
				}
				if len(after.Defects) != 0 {
					t.Fatalf("history receipt %s added defects %+v, want none on %s", first.ID, after.Defects, producer)
				}
				notices := taskNoticeDeliveries(t, f)
				if tc.tell {
					if len(notices) != 1 || notices[0].Target != "session:"+owner.Token ||
						!strings.Contains(notices[0].Body, first.ID) || !strings.Contains(notices[0].Body, taskWorkflowHead) {
						t.Fatalf("inconclusive history owed %+v, want one owner message identifying %s at %s", notices, first.ID, taskWorkflowHead)
					}
				} else if len(notices) != 0 {
					t.Fatalf("conclusive history owed an unexpected owner message: %+v", notices)
				}
			}
			check(true)
			replayed := decodeBody[report.Receipt](t, wantStatus(t, "resend historical evidence", f.submit(t, late, binding, worker, facts), http.StatusOK))
			if !reflect.DeepEqual(first, replayed) {
				t.Fatalf("historical resend changed the first receipt: %+v, want %+v", replayed, first)
			}
			read := decodeBody[report.Receipt](t, wantStatus(t, "reload the exact historical receipt", f.call(t, http.MethodGet, "/runs/"+late+"/reports/"+first.ID, worker, nil), http.StatusOK))
			if !reflect.DeepEqual(first, read) {
				t.Fatalf("historical reload changed the first receipt: %+v, want %+v", read, first)
			}
			publishTesterHeads(t, f, otherHead, taskTesterHead(taskWorkflowHead, settlementPull, checkStateAt{check: "proof", state: "no", reason: "fail", version: 1}))
			check(false)
		})
	}
}

func TestTaskTesterHistoricalReportDoesNotSettleAnotherReportAtTheSameHead(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "late", "role": "tester"}, map[string]any{"id": "current", "role": "tester"})
	late := f.take(t, "late", f.team)
	current := f.take(t, "current", f.team)
	worker := f.worker(t, "session-tester")
	lateBinding := f.confirmAt(t, late, worker, taskWorkflowHead)
	currentBinding := f.confirmAt(t, current, worker, taskWorkflowHead)
	wantStatus(t, "retire the late launch", f.call(t, http.MethodDelete, "/runs/"+late+"/launches/1", f.daemon, nil), http.StatusOK)
	proof := checkStateAt{check: "proof", state: "no", reason: "no_result", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, proof)
	facts := report.Facts{Summary: "Test evidence", Commit: taskWorkflowHead, Body: "{}"}
	standing := f.reportFor(t, current, currentBinding, worker, facts)
	f.requireStoredDecision(t, standing.ID, "waiting")
	tag, err := f.database.Pool.Exec(t.Context(), `update check_states set state = 'yes', reason = ''
		where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = 'proof' and event_seq > 0`,
		f.issue.Key, settlementRepo, taskWorkflowHead)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the exact stored check state before settlement: %s, %v", tag, err)
	}
	result := decodeBody[report.Receipt](t, wantStatus(t, "take the late report on the same head",
		f.submit(t, late, lateBinding, worker, facts), http.StatusOK))
	if result.Status != report.Historical || result.ID == "" || result.ID == standing.ID {
		t.Fatalf("got %+v, want a separate historical receipt beside %s", result, standing.ID)
	}
	f.requireStoredDecision(t, standing.ID, "waiting")
	proof.state, proof.reason, proof.roles = "yes", "", []string{"tester"}
	f.publishAt(t, taskWorkflowHead, nil, proof)
	f.requireStoredDecision(t, standing.ID, "pass")
}

func TestTaskTesterMergedFailureSurvivesReload(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(),
		map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}})
	producer := f.take(t, "join", f.team)
	f.reportJoin(t, producer, taskWorkflowHead, taskWorkflowHead)
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	proof := checkStateAt{check: "proof", state: "no", reason: "no_result", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, proof)
	facts := report.Facts{Summary: "The tester's own findings", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}"}
	receipt := f.reportFor(t, attempt, binding, worker, facts)
	f.requireStoredDecision(t, receipt.ID, "waiting")
	recordHistoricalDefectTestDelivery(t, f, taskWorkflowHead)
	proof.reason = "fail"
	f.publishAt(t, taskWorkflowHead, nil, proof)
	f.publishAt(t, taskWorkflowHead, nil, proof)
	replay := f.reportFor(t, attempt, binding, worker, facts)
	if replay.ID != receipt.ID || !replay.Facts.SameAs(facts) {
		t.Fatalf("replay = %+v, want original tester evidence %+v", replay, receipt)
	}
	after := f.workflow(t)
	if !taskAttemptIn(t, after, attempt).PassStands || !taskAttemptIn(t, after, producer).Delivered ||
		len(after.Defects) != 1 || after.Defects[0] != (workflowstore.TaskDefect{Attempt: producer, Receipt: receipt.ID}) ||
		len(after.FailureRounds) != 0 || taskSlotIn(t, after, "join").Attempt != producer {
		t.Fatalf("failure on merged work did not leave one defect and the original standing attempts: %+v", after)
	}
}

func TestTaskTesterImportedSerialLessVerdictKeepsItsDisposition(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	f := taskSettlementFixture{taskWorkflowRig: rig, settler: newCheckStatesSettler(rig.served.deps, nil, checkStatesTestSchedule, checkStatesHooks{})}
	worker := f.worker(t, "session-imported-tester")
	importID, planID, attempt, binding := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	facts := report.Facts{Summary: "A test that completed before cutover", Verdict: "pass", Commit: taskWorkflowHead}
	old := report.Receipt{ID: uuid.NewString(), Issue: f.issue.Key, Run: attempt, Launch: 1,
		Session: worker.Token, Status: report.Applied, Facts: facts}
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "test", "role": "tester"}}},
		"attempts": []map[string]any{{"id": attempt, "task": "test", "team_run": uuid.NewString(), "current": true,
			"report": old, "decision": "pass",
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding,
				"placement": report.Placement{Workspace: "issue", PlaceKey: "default/test", Repository: settlementRepo, Revision: taskWorkflowHead}}}}},
	}
	checkImportReceipt(t, f.call(t, http.MethodPut, "/workflow/import", f.daemon, body), importID, planID, 1)
	f.publishAt(t, taskWorkflowHead, nil, checkStateAt{check: "proof", state: "no", reason: "fail", version: 1})
	requireImportedTaskReportReplay(t, f.taskWorkflowRig, binding, worker, old)
	current := taskAttemptIn(t, f.workflow(t), attempt)
	if current.Decision != "pass" || !current.PassStands || current.CheckSerial != 0 || current.Report == nil || current.Report.ID != old.ID {
		t.Fatalf("imported tester's serial-less decision was replaced: original %+v, attempt %+v", old, current)
	}
}

func TestTaskTesterReportReturnsOnlyItsNamedInputAfterFailure(t *testing.T) {
	testerReportsBeforeCheckFailure(t, []string{"left"}, false)
}

func TestNativeTesterSettlesACommonFailureWithoutNamingItsInputs(t *testing.T) {
	testerReportsBeforeCheckFailure(t, nil, true)
}

func TestNativeTesterCannotReturnWorkOutsideItsFailingPull(t *testing.T) {
	testNativeTesterReturnsItsActualFailedInput(t, false)
}

func TestNativeTesterUsesItsActualFailingPullAfterDelayedPublication(t *testing.T) {
	testNativeTesterReturnsItsActualFailedInput(t, true)
}

func testNativeTesterReturnsItsActualFailedInput(t *testing.T, delayed bool) {
	t.Helper()
	f := newTaskSettlementFixture(t,
		map[string]any{"id": "left", "role": "implementer", "merges": false},
		map[string]any{"id": "right", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"left", "right"}})
	const sibling = settlementPull + 1
	f.serveTaskPullIdentity(settlementRepo, sibling)
	writeHead(t, f.database, settlementRepo, sibling, taskWorkflowHead, "open", f.issue.Key)
	seedExec(t, f.database, "give the two same-head pulls separate check scopes", `
		update pull_request_heads set head_ref = case when number = $3 then 'left' else 'right' end
		where repo = $1 and issue_key = $2`, settlementRepo, f.issue.Key, settlementPull)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	verifyFixturePullRepository(t, f.database, settlementRepo, sibling)
	document := createIssueDocument(t, f.handler, f.issue.Key, "verification.md",
		checkStatesBlock("left-proof", ciCheckOrdinary+` branches="left"`, "Exercise the left work.")+"\n"+
			checkStatesBlock("right-proof", ciCheckOrdinary+` branches="right"`, "Exercise the right work."))

	producer := f.worker(t, "session-implementer")
	left := f.take(t, "left", f.team)
	f.reportFor(t, left, f.confirmAt(t, left, producer, taskWorkflowHead), producer, report.Facts{
		Summary: "Left work", Commit: taskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
	})
	right := f.take(t, "right", f.team)
	rightBinding := uuid.NewString()
	wantStatus(t, "confirm the right producer's own pull", f.call(t, http.MethodPut, "/runs/"+right+"/launches/1"+durableReportBind, f.daemon, report.Binding{
		TeamRun: f.team, Session: producer.Token, AgentKey: producer.Token, BindingID: rightBinding,
		Repository: settlementRepo, PullRequest: sibling, Revision: taskWorkflowHead, ReadinessRevision: f.launchRevision(t, right),
	}), http.StatusOK)
	f.reportFor(t, right, rightBinding, producer, report.Facts{
		Summary: "Right work", Commit: taskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: sibling},
	})
	attempt := f.take(t, "test", f.team)
	tester := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, tester, taskWorkflowHead)
	leftProof := checkStateAt{check: "left-proof", version: 1, state: "no", reason: "fail"}
	rightProof := checkStateAt{check: "right-proof", version: 1, state: "yes"}
	set := headStates{repo: settlementRepo, head: taskWorkflowHead, verificationVersion: 1,
		pullRequests: []int{settlementPull, sibling}, checks: []string{"left-proof", "right-proof"},
		states: []checkStateAt{leftProof, rightProof}, pullChecks: []workflowstore.PullCheckScope{
			{Repository: settlementRepo, Number: settlementPull, Branch: "left", Checks: []string{"left-proof"}},
			{Repository: settlementRepo, Number: sibling, Branch: "right", Checks: []string{"right-proof"}},
		}}
	publish := func() {
		t.Helper()
		if _, err := f.settler.publish(t.Context(), f.issue.Key, nil, 0,
			checkStatesComputed{artifact: &document.ID, pullScopeOwed: f.scopeMarks(t), heads: []headStates{set}}); err != nil {
			t.Fatal(err)
		}
	}
	facts := report.Facts{Summary: "Evidence from the left pull", Commit: taskWorkflowHead, Body: "{}", FailedTasks: []string{"right"}}
	var receipt report.Receipt
	if delayed {
		set.states[0].reason = "no_result"
		publish()
		receipt = f.reportFor(t, attempt, binding, tester, facts)
		f.requireStoredDecision(t, receipt.ID, "waiting")
		set.states[0] = leftProof
		publish()
	} else {
		publish()
		requireRefused(t, f.submit(t, attempt, binding, tester, facts), http.StatusBadRequest, "RUN_REPORT_INPUT")
		if view := f.workflow(t); taskAttemptIn(t, view, attempt).Report != nil ||
			taskSlotIn(t, view, "left").Attempt != left || taskSlotIn(t, view, "right").Attempt != right {
			t.Fatalf("an out-of-scope input nomination changed the work: %+v", view)
		}
		facts.FailedTasks = []string{"left"}
		receipt = f.reportFor(t, attempt, binding, tester, facts)
	}
	f.requireStoredDecision(t, receipt.ID, "fail")
	after := f.workflow(t)
	standing := taskAttemptIn(t, after, attempt)
	if standing.Report == nil || standing.Report.ID != receipt.ID || !standing.Report.Facts.SameAs(facts) {
		t.Fatalf("settlement changed the original tester receipt for %s: %+v", attempt, standing.Report)
	}
	if len(after.Attempts) != 3 || taskSlotIn(t, after, "left").Attempt != left ||
		taskSlotIn(t, after, "right").Attempt != right || len(after.Defects) != 0 {
		t.Fatalf("recording the test must keep both attempts selected: %+v", after)
	}
	if delayed {
		if standing.FailedInputs == nil || len(standing.FailedInputs) != 0 || len(after.FailureRounds) != 0 {
			t.Fatalf("the original right nomination established no authorized return: report %+v, rounds %+v", standing, after.FailureRounds)
		}
		return
	}
	if !slices.Equal(standing.FailedInputs, []string{left}) || len(after.FailureRounds) != 1 ||
		!slices.Equal(after.FailureRounds[0].Failed, []string{left}) {
		t.Fatalf("the left nomination must establish an exact return basis: report %+v, rounds %+v", standing, after.FailureRounds)
	}
	architect := f.worker(t, "session-scoped-test-architect")
	wantStatus(t, "register the architect for the left retry",
		f.call(t, http.MethodPut, "/role-holder-session-set", f.daemon,
			map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: architect.Token}}}), http.StatusOK)
	after = f.workflow(t)
	grant := decodeBody[report.TaskGrant](t, wantStatus(t, "take the left pull's exact retry",
		f.retryAt(t, "left", architect.Token, after, report.TaskRetry{
			Attempt: left, Round: after.FailureRounds[0].ID, Reports: []string{receipt.ID},
		}), http.StatusOK))
	final := f.workflow(t)
	replacement := taskAttemptIn(t, final, grant.Attempt)
	if len(final.Attempts) != 4 || replacement.Previous != left || !replacement.Current ||
		!slices.Equal(replacement.Findings, []string{receipt.ID}) || taskSlotIn(t, final, "right").Attempt != right {
		t.Fatalf("only the left pull's producer should be returned: %+v", final)
	}
}

func TestNativeTesterReceiptCannotBorrowAReplacementPullsChecks(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	proof := checkStateAt{check: "proof", version: 1, state: "no", reason: "no_result"}
	publishTesterHeads(t, f, taskTesterHead(taskWorkflowHead, settlementPull, proof))
	receipt := f.reportFor(t, attempt, binding, worker, report.Facts{
		Summary: "Tested the confirmed pull", Commit: taskWorkflowHead, Body: "{}",
	})
	f.requireStoredDecision(t, receipt.ID, "waiting")
	repositoryID, pullID := testPullIDs(settlementRepo, settlementPull)
	var storedRepo, storedPull int64
	if err := f.database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id
		from workflow_run_reports where id = $1`, receipt.ID).Scan(&storedRepo, &storedPull); err != nil ||
		storedRepo != repositoryID || storedPull != pullID {
		t.Fatalf("receipt started with repository/pull IDs %d/%d, want %d/%d: %v", storedRepo, storedPull, repositoryID, pullID, err)
	}
	setPullIdentity := func(id int64) {
		t.Helper()
		seedExec(t, f.database, "store the observed pull ID at the same name, number and head",
			`update pull_request_heads set pull_request_id = $3 where repo = $1 and number = $2`, settlementRepo, settlementPull, id)
		current, err := workflowstore.ReadTaskPullHead(t.Context(), f.database.Pool, settlementRepo, settlementPull)
		if err != nil || current.Head != taskWorkflowHead || current.RepositoryID != repositoryID || current.PullRequestID != id {
			t.Fatalf("current pull after recording ID %d: %+v, %v", id, current, err)
		}
	}
	setPullIdentity(pullID + 1)
	proof.state, proof.reason = "yes", ""
	publishTesterHeads(t, f, taskTesterHead(taskWorkflowHead, settlementPull, proof))
	f.requireStoredDecision(t, receipt.ID, "waiting")
	if current := taskAttemptIn(t, f.workflow(t), attempt); current.PassStands {
		t.Fatalf("the replacement pull's checks gave a pass to the prior pull's receipt: %+v", current)
	}

	var replacedEvent int64
	if err := f.database.Pool.QueryRow(t.Context(), `select event_seq from check_state_sets
		where issue_key = $1 and repo = $2 and head_sha = $3`, f.issue.Key, settlementRepo, taskWorkflowHead).Scan(&replacedEvent); err != nil {
		t.Fatal(err)
	}
	setPullIdentity(pullID)
	restored := checkStateAt{check: "original-pull-proof", version: 1, state: "yes"}
	publishTesterHeads(t, f, taskTesterHead(taskWorkflowHead, settlementPull, proof, restored))
	var restoredEvent int64
	if err := f.database.Pool.QueryRow(t.Context(), `select event_seq from check_state_sets
		where issue_key = $1 and repo = $2 and head_sha = $3`, f.issue.Key, settlementRepo, taskWorkflowHead).Scan(&restoredEvent); err != nil ||
		restoredEvent <= replacedEvent {
		t.Fatalf("the restored original did not publish a new check state: event %d after %d, error %v", restoredEvent, replacedEvent, err)
	}
	f.requireStoredDecision(t, receipt.ID, "pass")
}

func testerReportsBeforeCheckFailure(t *testing.T, named []string, returnBoth bool) {
	t.Helper()
	f := newTaskSettlementFixture(t,
		map[string]any{"id": "left", "role": "implementer", "merges": false},
		map[string]any{"id": "right", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"left", "right"}})
	producer := f.worker(t, "session-implementer")
	left := f.take(t, "left", f.team)
	f.reportFor(t, left, f.confirmAt(t, left, producer, taskWorkflowHead), producer,
		report.Facts{Summary: "Left input", Commit: taskWorkflowHead, Body: "{}"})
	right := f.take(t, "right", f.team)
	f.reportFor(t, right, f.confirmAt(t, right, producer, taskWorkflowHead), producer,
		report.Facts{Summary: "Right input", Commit: taskWorkflowHead, Body: "{}"})
	attempt := f.take(t, "test", f.team)
	tester := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, tester, taskWorkflowHead)
	proof := checkStateAt{check: "proof", state: "no", reason: "no_result", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, proof)
	facts := report.Facts{Summary: "Test evidence for the shared revision", Commit: taskWorkflowHead,
		FailedTasks: named, Body: "{}"}
	if len(named) != 0 {
		facts.Verdict = "pass"
	}
	first := f.reportFor(t, attempt, binding, tester, facts)
	f.requireStoredDecision(t, first.ID, "waiting")
	if before := f.workflow(t); taskSlotIn(t, before, "left").Attempt != left || taskSlotIn(t, before, "right").Attempt != right {
		t.Fatalf("a pending test returned named work: %+v", before.Tasks)
	}
	proof.reason = "fail"
	f.publishAt(t, taskWorkflowHead, nil, proof)
	f.requireStoredDecision(t, first.ID, "fail")
	after := f.workflow(t)
	next := taskSlotIn(t, after, "left").Attempt
	rightAfter := taskSlotIn(t, after, "right").Attempt
	if next == left || taskAttemptIn(t, after, next).Previous != left || (rightAfter != right) != returnBoth || len(after.Defects) != 0 {
		t.Fatalf("shared revision failure left wrong inputs for named targets %v: %+v", named, after)
	}
	if returnBoth && taskAttemptIn(t, after, rightAfter).Previous != right {
		t.Fatalf("the right input was not returned from its original attempt %s: %+v", right, after)
	}
	if failed := taskAttemptIn(t, after, attempt).FailedChecks; !slices.Equal(failed, []string{"proof"}) {
		t.Fatalf("the failed tester has checks %v, want proof", failed)
	}
	if replay := f.reportFor(t, attempt, binding, tester, facts); replay.ID != first.ID ||
		taskSlotIn(t, f.workflow(t), "left").Attempt != next {
		t.Fatalf("resend created another transition for %s: first %s, replay %+v", next, first.ID, replay)
	}
}

func taskTesterHead(head string, pull int, states ...checkStateAt) headStates {
	set := headStates{repo: settlementRepo, head: head, pullRequests: []int{pull}, states: states}
	for _, state := range states {
		set.checks = append(set.checks, state.check)
	}
	return set
}

func publishTesterHeads(t *testing.T, f taskSettlementFixture, heads ...headStates) {
	t.Helper()
	if _, err := f.settler.publish(t.Context(), f.issue.Key, nil, 0,
		checkStatesComputed{artifact: &f.issue.Document, pullScopeOwed: f.scopeMarks(t), heads: heads}); err != nil {
		t.Fatal(err)
	}
}

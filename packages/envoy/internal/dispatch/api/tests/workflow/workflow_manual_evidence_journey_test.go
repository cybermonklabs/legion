//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestOneDeliveryTakesAtEachHeadOnlyTheEvidenceThatQualifiesThere walks one delivery of one issue
// on one pull request through three heads, with one producer session, one assigned tester session,
// one reviewer and one architect. The manual check is selected by the pull request's branch, and
// DISPATCH_FORWARD_MERGE_MANUAL_RESULTS is on except where a step compares the older reader.
//
// At A the producer's accepted report selects the commit every decision is made for. A result the
// producer records for itself is stored with the session and role that made it, and it leaves the
// plan's one assignment of the check with the tester.
//
// Two ordinary pushes follow. They select no commit and start no check: the delivery goes back, no
// earlier decision releases the last push, and Dispatch stores no result there. The producer reports
// the last push B; a replay of that report under the same launch that names the other push is
// refused, a launch of the check at the push the producer did not report is refused, and the planned
// attestations, the acceptance and the manual check are made again at B, the check with its own
// negative control.
//
// C merges the destination branch, moved by an ordinary commit, into B. The worker judges each
// source separately: the range from B holds destination merges alone, the range from A does not.
// The records from B keep their standing at C and no producer report is asked for, while the manual
// check waits for a decision at C. A carry from A, and the producer's carry of its own work, are
// refused. A failing run blocks the merge and its author retracts it; a carry from B with its reason
// releases the gate, and its retraction blocks it again. The assigned tester's fresh run with its
// negative control at C releases the published check and the protected write, with no new producer
// report.
func TestOneDeliveryTakesAtEachHeadOnlyTheEvidenceThatQualifiesThere(t *testing.T) {
	t.Parallel()
	r := newApprovalCommitRigOf(t, true, approvalBranch, "proof")
	r.useRangeWorkerForResultWrites()
	f, a := r.f, r.reported
	producer := f.Worker(t, "session-journey-producer")
	tester := f.Worker(t, "session-journey-tester")
	apitest.WantStatus(t, "name the architect, the assigned tester and the producer", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{
			{Role: "architect", Session: r.owner.Token},
			{Role: "tester", Session: tester.Token},
			{Role: "implementer", Session: producer.Token},
		}}), http.StatusOK)

	atA := f.Workflow(t)
	if delivered := apitest.TaskAttemptIn(t, atA, r.join); delivered.Report == nil || delivered.Report.Commit != a {
		t.Fatalf("the delivery's accepted report is %+v; want the exact commit %s it reported", delivered.Report, a)
	}
	if held := approvalAttempts(atA, "test"); !slices.Equal(held, []string{r.test}) {
		t.Fatalf("the checker holds the assignments %q at %s; want the one assignment %s", held, a, r.test)
	}
	r.requireGate(t, "the delivery that reported A and was checked there", a, true)
	probe := recordRun(t, r, producer, "pass", a, "The producer exercised its own work at "+a+".",
		"Reverted the producer's change and the run failed.")
	if probe.Session != producer.Token || probe.Role != "implementer" {
		t.Fatalf("the producer's own result is stored as session %q and role %q; want %s and the role it holds", probe.Session, probe.Role, producer.Token)
	}
	if held := approvalAttempts(f.Workflow(t), "test"); !slices.Equal(held, []string{r.test}) {
		t.Fatalf("the producer's own result moved the check's assignment to %q; want it left with %s", held, r.test)
	}

	intermediate := r.h.Origin.Commit(t, r.worktree, a, "The producer's first push after its report", map[string]string{"t.txt": "half done\n"})
	r.readHead(t, intermediate, "main")
	b := r.h.Origin.Commit(t, r.worktree, intermediate, "The producer's second push after its report", map[string]string{"t.txt": "done at B\n"})
	r.readHead(t, b, "main")
	r.Settle(t)
	r.requireReturned(t, b)
	pushed := f.Workflow(t)
	if kept := apitest.TaskAttemptIn(t, pushed, r.join); kept.Report == nil || kept.Report.Commit != a {
		t.Fatalf("the pushes changed the selected report to %+v; want the report of %s kept until the producer reports again", kept.Report, a)
	}
	if held := approvalAttempts(pushed, "test"); !slices.Equal(held, []string{r.test}) {
		t.Fatalf("the pushes started checks %q; want the one assignment %s of the reported commit", held, r.test)
	}
	r.requireRangeResultCount(t, intermediate, 0)
	r.requireRangeResultCount(t, b, 0)

	rejoined := f.Take(t, "join", f.Team)
	binding := r.launch(t, rejoined, producer, b, true)
	reported := f.ReportFor(t, rejoined, binding, producer, report.Facts{Summary: "Reported the work at B", Verdict: "pass", Commit: b, Body: ""})
	replay := apitest.WantStatus(t, "refuse a replay of the accepted report that names another push",
		f.Submit(t, rejoined, binding, producer, report.Facts{Summary: "Reported the work at B", Verdict: "pass", Commit: intermediate, Body: ""}),
		http.StatusConflict)
	type problem struct{ Code, Error string }
	if got, want := apitest.DecodeBody[problem](t, replay), (problem{Code: "RUN_REPORT_CONFLICT", Error: "this submission already holds different report facts"}); got != want {
		t.Fatalf("the replay that names %s instead of %s was refused with %+v; want %+v", intermediate, b, got, want)
	}
	if kept := apitest.TaskAttemptIn(t, f.Workflow(t), rejoined).Report; kept == nil || kept.ID != reported.ID || kept.Commit != b {
		t.Fatalf("the replay replaced the accepted report with %+v; want %s at %s", kept, reported.ID, b)
	}
	r.receipt = reported.ID

	reviewed := f.Take(t, "review", f.Team)
	r.Run(t, reviewed, r.reviewer, b, true, "{}")
	recordRun(t, r, tester, "pass", b, "The check ran again at the ordinary push "+b+" and passed.",
		"Undid the pushed change and the run failed.")
	r.Settle(t)
	checking := f.Take(t, "test", f.Team)
	early := apitest.WantStatus(t, "refuse to start the check at a push its producer did not report",
		f.Call(t, http.MethodPut, "/runs/"+checking+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
			"team_run": f.Team, "session": tester.Token, "binding_id": uuid.NewString(), "agent_key": tester.Token,
			"repository": mergewindowtest.Repo, "pull_request": apitest.SettlementPull, "revision": intermediate,
			"readiness_revision": f.LaunchRevision(t, checking),
		}), http.StatusConflict)
	if code := apitest.DecodeBody[problem](t, early).Code; code != "RUN_REPORT_CONFLICT" {
		t.Fatalf("the check's launch at the unreported push %s was refused with %q; want the report conflict", intermediate, code)
	}
	tested := r.Run(t, checking, tester, b, true, "{}")
	r.Settle(t)
	if state, decision := r.reportRow(t, tested.ID); state != report.Accepted || decision != "pass" {
		t.Fatalf("the tester's receipt at %s is %s with decision %q; want accepted and pass", b, state, decision)
	}
	accepted := f.Take(t, "accept", f.Team)
	r.Run(t, accepted, r.owner, b, false, "")
	r.Settle(t)
	r.requireGate(t, "after the report, the attestations, the acceptance and the fresh run at B", b, true)
	atB := f.Workflow(t)
	if held := approvalAttempts(atB, "test"); !slices.Equal(held, []string{r.test, checking}) {
		t.Fatalf("the checker holds the assignments %q; want one for A and one for B", held)
	}
	r.requireRangeResultCount(t, b, 1)

	destination := r.advanceRangeDestination(t, "main", map[string]string{"destination.txt": "the destination moved\n"})
	c := r.pushRangeMerge(t, b, destination, r.git(t, "merge-tree", "--write-tree", b, destination))
	r.readHead(t, c, "main")
	r.setRangeBase(t, destination)
	answers := r.rangeAnswers(t, destination, conflicts.ForwardMergePair{From: a, To: c}, conflicts.ForwardMergePair{From: b, To: c})
	requireRangeAnswer(t, answers[0], false, false, nil)
	requireRangeAnswer(t, answers[1], true, true, nil)
	r.Settle(t)
	atC := f.Workflow(t)
	for _, id := range []string{rejoined, reviewed, checking, accepted} {
		if attempt := apitest.TaskAttemptIn(t, atC, id); !attempt.PassStands || attempt.Report == nil || attempt.Report.Commit != b {
			t.Fatalf("the record of %s from %s no longer stands at the destination merge %s: %+v", attempt.TaskKey, b, c, attempt)
		}
	}
	if held := approvalAttempts(atC, "join"); !slices.Equal(held, []string{r.join, rejoined}) {
		t.Fatalf("the delivery holds the reports %q at %s; want no report asked for the destination merge", held, c)
	}
	r.requireDecisions(t, "at the destination merge before any decision there", c, "proof")
	r.requireRangeResultCount(t, c, 0)
	requirePublishedChecks(t, r, c, false, "no decision was made at the destination merge")

	r.refuseRangeCarry(t, tester, a, c)
	apitest.RequireRefused(t, r.sendRangeCarry(t, producer, "", b, c, "The destination merge left my work unchanged."),
		http.StatusConflict, "CARRY_BY_IMPLEMENTER")
	r.requireRangeResultCount(t, c, 0)

	failed := recordRun(t, r, tester, "fail", c, "The check ran at the destination merge "+c+" and failed.",
		"Restored the input the merge changed and the run passed.")
	r.requireDecisions(t, "while the failing run stands at the destination merge", c, "proof")
	apitest.WantStatus(t, "let the session that recorded the failure withdraw it",
		apitest.RetractAsSession(t, f.Handler, failed.ID, tester.Token, "The run read a stale working copy."), http.StatusCreated)
	r.requireDecisions(t, "after the failing run was withdrawn", c, "proof")
	carried := r.carryRangeProof(t, tester, b, c, "The destination merge changed no input the check reads.")
	r.requireDecisions(t, "after the tester's carry from B", c)
	apitest.WantStatus(t, "let the tester withdraw its carry",
		apitest.RetractAsSession(t, f.Handler, carried, tester.Token, "The carry named the wrong reason."), http.StatusCreated)
	r.requireDecisions(t, "after the carry was withdrawn", c, "proof")
	r.recordRangeProof(t, tester, c, "Reverted the merged input and the run failed.")
	r.Settle(t)
	r.requireDecisions(t, "after the tester's fresh run at the destination merge", c)
	requirePublishedChecks(t, r, c, true, "after the tester's fresh run")
	squash := r.git(t, "commit-tree", c+"^{tree}", "-p", destination, "-m", "Land the pull request")
	r.h.Origin.Push(t, r.worktree, squash)
	apitest.WriteKnownMergeOnBase(t, f.Database, mergewindowtest.Repo, apitest.SettlementPull, c, f.Issue.Key, "main", squash)
	apitest.VerifyFixturePullRepository(t, f.Database, mergewindowtest.Repo, apitest.SettlementPull)
	r.Settle(t)
	landed := f.Workflow(t)
	if delivery := apitest.TaskAttemptIn(t, landed, rejoined); !delivery.Delivered {
		t.Fatalf("the protected write at %s did not deliver the work reported at %s: %+v", c, b, delivery)
	}
	if held := approvalAttempts(landed, "join"); !slices.Equal(held, []string{r.join, rejoined}) {
		t.Fatalf("the delivery holds the reports %q after the protected write; want no new producer report", held)
	}
}

// TestTheStrictReaderStopsCountingTheEarlierPassWithoutLosingTheReceipt compares the two readers on
// one store. The manual check is selected by the pull request's branch. The producer reports an
// ordinary commit B and its checks pass there again, and then only the destination branch is merged
// into B. With DISPATCH_FORWARD_MERGE_MANUAL_RESULTS off the reader counts the pass at B for
// readiness and saves its approval of the delivery's receipt at the merge, while Dispatch stores no
// result there and the published check does not pass. With the setting on, on the same rows, the
// reader blocks the merge though the approval stays stored, the published check still does not pass,
// and the receipt still stands for the assigned work. The assigned tester's run with its negative
// control at the merge then makes the approval good and the published check pass. Last, with the
// passes at B and at the merge withdrawn, the older reader counts none from A either: the ordinary
// commit B separates A from the merge, though the worker confirms the range from B.
func TestTheStrictReaderStopsCountingTheEarlierPassWithoutLosingTheReceipt(t *testing.T) {
	t.Parallel()
	r := newApprovalCommitRigOf(t, false, approvalBranch, "proof")
	r.useRangeWorkerForResultWrites()
	f := r.f
	tester := f.Worker(t, "session-rollback-tester")
	r.nameRangeTester(t, tester)
	b := r.h.Origin.Commit(t, r.worktree, r.reported, "Ordinary work after the report", map[string]string{"t.txt": "done at B\n"})
	r.readHead(t, b, "main")
	r.Settle(t)
	joined := r.requireRejoin(t, b)
	r.requireRerun(t, b, joined)
	receipt := apitest.TaskAttemptIn(t, f.Workflow(t), joined).Report.ID
	r.receipt = receipt
	destination := r.advanceRangeDestination(t, "main", map[string]string{"destination.txt": "the destination moved\n"})
	c := r.pushRangeMerge(t, b, destination, r.git(t, "merge-tree", "--write-tree", b, destination))
	r.readHead(t, c, "main")
	r.setRangeBase(t, destination)

	r.Settle(t)
	r.requireDecisions(t, "with the setting off at the destination merge", c)
	r.requireRangeResultCount(t, c, 0)
	requirePublishedChecks(t, r, c, false, "the older reader counted the pass at "+b)
	if carries, kept := r.sourceCarries(t, c); carries != 1 || kept != 0 {
		t.Fatalf("the older reader saved %d approvals of the receipt %s at %s, %d of them kept; want one", carries, receipt, c, kept)
	}
	if state, decision := r.reportRow(t, receipt); state != report.Accepted || decision != "pass" {
		t.Fatalf("the delivery's receipt %s is %s with decision %q under the older reader; want accepted and pass", receipt, state, decision)
	}

	r.setManualResults(true)
	r.requireDecisions(t, "with the setting on, on the same rows", c, "proof")
	if state, decision := r.reportRow(t, receipt); state != report.Accepted || decision != "pass" {
		t.Fatalf("the strict reader left the delivery's receipt %s %s with decision %q; want accepted and pass", receipt, state, decision)
	}
	r.Settle(t)
	r.requireDecisions(t, "with the setting on, after the settler read the merge again", c, "proof")
	r.requireRangeResultCount(t, c, 0)
	requirePublishedChecks(t, r, c, false, "the strict reader found no decision")
	if carries, _ := r.sourceCarries(t, c); carries != 1 {
		t.Fatalf("the strict reader left %d approvals of the receipt %s at %s; want the saved one kept", carries, receipt, c)
	}
	if attempt := apitest.TaskAttemptIn(t, f.Workflow(t), joined); !attempt.PassStands || attempt.Report == nil || attempt.Report.ID != receipt {
		t.Fatalf("the strict reader lost the delivery's receipt %s: %+v", receipt, attempt)
	}

	r.recordRangeProof(t, tester, c, "Reverted the merged input and the run failed.")
	r.Settle(t)
	r.requireDecisions(t, "after the tester's run at the destination merge", c)
	requirePublishedChecks(t, r, c, true, "after the tester's run")
	if carries, _ := r.sourceCarries(t, c); carries != 1 {
		t.Fatalf("after the tester's run the store holds %d approvals of the receipt %s at %s; want one", carries, receipt, c)
	}

	for _, head := range []string{b, c} {
		var id, session string
		if err := f.Database.Pool.QueryRow(t.Context(), `select id::text, coalesce(session, '') from check_results
			where issue_key = $1 and check_block_id = 'proof' and commit_sha = $2`, f.Issue.Key, head).Scan(&id, &session); err != nil {
			t.Fatalf("read proof's one result at %s: %v", head, err)
		}
		const reason = "The run was recorded against the wrong input."
		var withdrawn *httptest.ResponseRecorder
		if session == "" {
			withdrawn = apitest.RetractAsPerson(t, f.Handler, id, reason)
		} else {
			withdrawn = apitest.RetractAsSession(t, f.Handler, id, session, reason)
		}
		apitest.WantStatus(t, "let the recorder withdraw proof's pass at "+head, withdrawn, http.StatusCreated)
	}
	r.setManualResults(false)
	behind, err := r.gate.ResultsAt(t.Context(), f.Issue.Key, c, mergewindowtest.Repo, r.base, apitest.SettlementPull)
	if err != nil || !behind.Read || !behind.AcceptancePassed || !slices.Equal(behind.Failing, []string{"proof"}) {
		t.Fatalf("the older reader at %s = %+v, %v; want proof failing, as its only remaining pass is at %s, behind the ordinary commit %s",
			c, behind, err, r.reported, b)
	}
}

// TestTheWaiverOfAMissingManualResultFollowsTheSettingAndTheDocument reads one ordinary head of one
// delivery, where the manual check holds no result and no earlier pass qualifies, with both readers
// of merge readiness. Only the older reader passes the missing result over, and neither reader
// stores a result or lets the published check pass. A failure on another pull request of the issue
// leaves the waiver alone; a failure at the head, or at a head of the same pull request that a push
// replaced, ends it. A check of the document that names a branch ends it too: a check scoped to the
// branch of another, merged pull request of the issue, with a standing pass there, and then also the
// missing check scoped to the head's own branch. Each time both readers name the missing check as
// the only blocker. Restoring the document restores the waiver.
func TestTheWaiverOfAMissingManualResultFollowsTheSettingAndTheDocument(t *testing.T) {
	t.Parallel()
	r := newApprovalCommitRigOf(t, true, "", "proof")
	f, a := r.f, r.reported
	tester := f.Worker(t, "session-waiver-tester")
	r.nameRangeTester(t, tester)
	b := r.h.Origin.Commit(t, r.worktree, a, "An ordinary commit with no run of its own", map[string]string{"t.txt": "the work went on at B\n"})
	r.readHead(t, b, "main")
	r.Settle(t)

	read := func(stage string, waivedWhenOff bool) map[bool]mergebot.IssueResults {
		t.Helper()
		stored := apitest.CountRows(t, f.Database, `select count(*) from check_results where commit_sha = $1`, b)
		r.Settle(t)
		answers := make(map[bool]mergebot.IssueResults)
		for _, manualResults := range []bool{true, false} {
			r.setManualResults(manualResults)
			results, err := r.gate.ResultsAt(t.Context(), f.Issue.Key, b, mergewindowtest.Repo, r.base, apitest.SettlementPull)
			waived := waivedWhenOff && !manualResults
			if err != nil || !results.Read || !slices.Contains(results.Failing, "proof") || slices.Contains(results.NoBranchNoResult, "proof") != waived {
				t.Fatalf("%s, strict reader %t: the gate at %s = %+v, %v; want proof failing and passed over=%t", stage, manualResults, b, results, err, waived)
			}
			answers[manualResults] = results
		}
		if after := apitest.CountRows(t, f.Database, `select count(*) from check_results where commit_sha = $1`, b); after != stored {
			t.Fatalf("%s: the readers changed the results stored at %s from %d to %d", stage, b, stored, after)
		}
		if passes := apitest.CountRows(t, f.Database, `select count(*) from check_results where commit_sha = $1 and verdict = 'pass'`, b); passes != 0 {
			t.Fatalf("%s: Dispatch stores %d passes at %s", stage, passes, b)
		}
		requirePublishedChecks(t, r, b, false, stage)
		return answers
	}
	read("with no result at the head", true)

	const otherPull = apitest.SettlementPull + 1
	otherHead := r.h.Origin.Commit(t, r.worktree, r.base, "Another part of the issue", map[string]string{"other.txt": "another part\n"})
	f.ServeTaskPullIdentity(mergewindowtest.Repo, otherPull)
	apitest.WriteKnownMergeOnBase(t, f.Database, mergewindowtest.Repo, otherPull, otherHead, f.Issue.Key, "main", otherHead)
	r.h.Exec(`update pull_request_heads set head_ref = 'legion/another-part' where repo = $1 and number = $2`, mergewindowtest.Repo, otherPull)
	apitest.VerifyFixturePullRepository(t, f.Database, mergewindowtest.Repo, otherPull)
	elsewhere := recordRun(t, r, tester, "fail", otherHead, "The check failed on another pull request of the issue.", "Restored the input and the run passed.")
	read("with the newest failure on another pull request", true)
	retract(t, r, tester, elsewhere.ID)

	atHead := recordRun(t, r, tester, "fail", b, "The check ran at the head "+b+" and failed.", "Restored the input and the run passed.")
	read("with the newest failure at the head", false)
	retract(t, r, tester, atHead.ID)
	former := recordRun(t, r, tester, "fail", a, "The check ran at the replaced head "+a+" and failed.", "Restored the input and the run passed.")
	read("with the newest failure at a replaced head of the pull request", false)
	retract(t, r, tester, former.ID)
	read("once no failure stands", true)

	sibling := apitest.CheckStatesBlock("sibling", apitest.CiCheckOrdinary+` branches="legion/another-part"`, "Exercise the other part of the issue.")
	for i, document := range []struct{ name, blocks string }{
		{"a check of the document scoped to another merged branch", proofBlock(apitest.CiCheckOrdinary) + "\n" + sibling},
		{"the missing check also scoped to the head's own branch", proofBlock(apitest.CiCheckOrdinary+` branches="`+approvalBranch+`"`) + "\n" + sibling},
	} {
		uploadVerification(t, r, document.blocks)
		if i == 0 {
			recordRunOf(t, r, tester, "sibling", "pass", otherHead, "The other part passed on its own branch.", "Reverted the other part and the run failed.")
		}
		for manualResults, named := range read(document.name, false) {
			checks := slices.DeleteFunc(slices.Clone(named.Failing), func(id string) bool { return id != "proof" && id != "sibling" })
			if !slices.Equal(checks, []string{"proof"}) || len(named.NoBranchNoResult) != 0 {
				t.Fatalf("%s, strict reader %t: of the document's checks the gate at %s fails %q and passes over %q; want the missing check as the only blocker",
					document.name, manualResults, b, checks, named.NoBranchNoResult)
			}
		}
	}
	uploadVerification(t, r, proofBlock(apitest.CiCheckOrdinary))
	read("once no check of the document names a branch", true)
}

// proofBlock is the rig's manual check with attributes, in the rig's own words.
func proofBlock(attributes string) string {
	return apitest.CheckStatesBlock("proof", attributes, "Exercise the delivered work at the pull request head.")
}

func uploadVerification(t *testing.T, r *approvalCommitRig, blocks string) {
	t.Helper()
	uploaded := apitest.UploadDocument(t, r.f.Handler, "/api/v1/issues/"+r.f.Issue.Key, "verification.md", blocks)
	testserver.AwaitSettled(t, r.f.Database, uploaded.Artifact.ID)
}

// requirePublishedChecks requires that the checks published at the pull request's head let the
// merge through exactly when allow says so.
func requirePublishedChecks(t *testing.T, r *approvalCommitRig, head string, allow bool, stage string) {
	t.Helper()
	stored, err := workflowstore.ReadTaskWorkflow(t.Context(), r.f.Database.Pool, r.f.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	pull := stored.Pull(mergewindowtest.Repo, apitest.SettlementPull)
	if pull == nil || pull.Head != head {
		t.Fatalf("%s: the stored pull request is %+v; want its head at %s", stage, pull, head)
	}
	if got := stored.PullChecksAllowMerge(pull); got != allow {
		t.Fatalf("%s: the checks published at %s let the merge through=%t; want %t", stage, head, got, allow)
	}
}

func recordRun(t *testing.T, r *approvalCommitRig, worker testserver.TourCaller, verdict, head, observed, control string) displaymodel.CheckResult {
	t.Helper()
	return recordRunOf(t, r, worker, "proof", verdict, head, observed, control)
}

func recordRunOf(t *testing.T, r *approvalCommitRig, worker testserver.TourCaller, check, verdict, head, observed, control string) displaymodel.CheckResult {
	t.Helper()
	recorded := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record "+check+"'s "+verdict+" at "+head,
		r.f.Call(t, http.MethodPost, "/results", worker, apitest.ResultBody(check, verdict, head, map[string]any{
			"observed": observed, "negative_control": control,
		})), http.StatusCreated))
	if got := recorded.Result; got.CommitSHA != head || got.Verdict != verdict || got.Session != worker.Token || got.NegativeControl != control {
		t.Fatalf("the run recorded at %s is %+v; want %s's %s there with its negative control", head, got, worker.Token, verdict)
	}
	return recorded.Result
}

func retract(t *testing.T, r *approvalCommitRig, worker testserver.TourCaller, id string) {
	t.Helper()
	apitest.WantStatus(t, "let "+worker.Token+" withdraw its result "+id,
		apitest.RetractAsSession(t, r.f.Handler, id, worker.Token, "The run used a stale working copy."), http.StatusCreated)
}

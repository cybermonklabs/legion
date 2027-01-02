//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestARepairedInputAndADoneInputReturnFromOneTesterFailureAndTheRepairsConsumersRunAgain reads
// one issue with producers A and B on the fixture pull request, tester T that attests both and
// merges A, and a consumer that needs B. A reports and its task closes, so A is done but its work
// is not merged. B reports, the consumer starts on B's report, and T starts, while B's required
// job is pending. The job then fails at B's revision and the daemon takes B's repair. While the
// repair runs, T fails both A and B: B gets no second return, A returns although it was done, and
// the consumer keeps running on B's old report. The repair reports a new commit. The consumer's
// report for its original attempt stays readable and does not stand. The next tester and consumer
// take the repair and the returned A as inputs and launch at the repair's revision alone.
func TestARepairedInputAndADoneInputReturnFromOneTesterFailureAndTheRepairsConsumersRunAgain(t *testing.T) {
	t.Parallel()
	const head, repaired = apitest.TaskWorkflowHead, apitest.LifecycleNextHead
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "a", "role": "implementer", "merges": false},
		map[string]any{"id": "b", "role": "implementer", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"a", "b"}, "merges": true},
		map[string]any{"id": "consumer", "role": "reviewer", "needs": []string{"b"}})
	a := f.Take(t, "a", f.Team)
	aWorker := f.Worker(t, "session-done-implementer")
	aBinding := f.ConfirmAt(t, a, aWorker, head)
	doneA := f.ReportFor(t, a, aBinding, aWorker, report.Facts{Summary: "A is built", Commit: head, Body: "{}"})
	b := f.Take(t, "b", f.Team)
	bWorker := f.Worker(t, "session-repaired-implementer")
	firstB := f.ReportFor(t, b, f.ConfirmAt(t, b, bWorker, head), bWorker, report.Facts{Summary: "B is built", Commit: head, Body: "{}"})
	consumer := f.Take(t, "consumer", f.Team)
	consumerWorker := f.Worker(t, "session-consumer-of-b")
	consumerBinding := f.ConfirmAt(t, consumer, consumerWorker, head)
	test := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester-of-a-and-b")
	testBinding := f.ConfirmAt(t, test, tester, head)
	closed := testserver.CloseReportedTask(t, f, "a", a)
	f.PublishAt(t, head, nil, pendingBuildJob(), pendingProof())

	standing := f.Workflow(t)
	for _, input := range []report.Receipt{doneA, firstB} {
		if held := apitest.TaskAttemptIn(t, standing, input.Run); !held.PassStands || held.Report == nil || held.Report.ID != input.ID || held.Report.Commit != head {
			t.Fatalf("A and B stand while B's job is pending: attempt %s = %+v, want its pass %s at %s standing", input.Run, held, input.ID, head)
		}
	}
	if slot := apitest.TaskSlotIn(t, standing, "a"); slot.ClosedAt == nil || apitest.TaskAttemptIn(t, standing, a).Delivered {
		t.Fatalf("A is done and its work is not merged: slot %+v, attempt %+v", slot, apitest.TaskAttemptIn(t, standing, a))
	}
	if slot := apitest.TaskSlotIn(t, standing, "b"); slot.Attempt != b || len(standing.CIFailures) != 0 || !buildJobAt(standing, head, "no_result") {
		t.Fatalf("B's job is pending at B's current revision %s: slot %+v, failures %+v, checks %+v", head, slot, standing.CIFailures, standing.Checks)
	}

	f.PublishAt(t, head, nil, failedBuild(), pendingProof())
	requireFailureRecorded(t, f.Workflow(t), head)
	fix := f.TaskWorkflowRig.TakeReturned(t, "b", "", firstB, nil, "build")
	fixer := f.Worker(t, "session-repair-of-b")
	fixBinding := f.ConfirmAt(t, fix, fixer, head)
	repairing := f.Workflow(t)
	if len(repairing.CIFailures) != 1 || repairing.CIFailures[0].Source != b || repairing.CIFailures[0].Fix != fix || apitest.TaskSlotIn(t, repairing, "b").Attempt != fix {
		t.Fatalf("B's current failure starts one repair of B: failures %+v, slot %+v, want the repair %s of %s",
			repairing.CIFailures, apitest.TaskSlotIn(t, repairing, "b"), fix, b)
	}
	requireRunningOn(t, repairing, "the consumer keeps running on B's old report during the repair", consumer, b)

	failedBoth := report.Facts{Summary: "A and B fail the test", Verdict: "fail", FailedTasks: []string{"a", "b"}, Commit: head, Body: "{}"}
	failure := f.ReportFor(t, test, testBinding, tester, failedBoth)
	f.PublishAt(t, head, nil, failedBuild(), failedProof())
	f.RequireStoredDecision(t, failure.ID, "fail")
	held := f.Workflow(t)
	if kept := apitest.TaskAttemptIn(t, held, a); kept.PassStands || kept.Report == nil || kept.Report.ID != doneA.ID ||
		!slices.ContainsFunc(held.FailureRounds, func(round workflowstore.TaskFailureRound) bool { return slices.Contains(round.Failed, a) }) {
		t.Fatalf("A's done state does not bar its named return: attempt %s = %+v, rounds %+v, want its report %s kept, not standing and failed",
			a, kept, held.FailureRounds, doneA.ID)
	}
	if got := returnsOf(held, b); len(got) != 1 || got[0].ID != fix || apitest.TaskSlotIn(t, held, "b").Attempt != fix {
		t.Fatalf("T's failure of B goes to B's running repair and starts no second return: returns %+v, slot %+v", got, apitest.TaskSlotIn(t, held, "b"))
	}
	requireRunningOn(t, held, "the consumer keeps running on B's old report after T's failure", consumer, b)

	fixed := f.ReportFor(t, fix, fixBinding, fixer, report.Facts{Summary: "B is repaired", Verdict: "pass", Commit: repaired, Body: "{}"})
	late := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the consumer reports for its original attempt",
		f.Submit(t, consumer, consumerBinding, consumerWorker, report.Facts{Summary: "Consumed B", Verdict: "pass", Commit: head, Body: "{}"}), http.StatusOK))
	read := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "read the consumer's report back",
		f.Call(t, http.MethodGet, "/runs/"+consumer+"/reports/"+late.ID, consumerWorker, nil), http.StatusOK))
	settled := f.Workflow(t)
	if read.ID != late.ID || read.Run != consumer || read.Commit != head || apitest.TaskAttemptIn(t, settled, consumer).PassStands {
		t.Fatalf("the consumer's report for B's old input stays readable and does not stand: read %+v, attempt %+v", read, apitest.TaskAttemptIn(t, settled, consumer))
	}
	if len(settled.FailureRounds) != 0 {
		t.Fatalf("the repair's report and T's failure settle the round: %+v", settled.FailureRounds)
	}

	ended := slices.Clone(closed.Launches)
	ended[0].BindingID = aBinding
	apitest.WantStatus(t, "release done A after proving its launch ended", f.Call(t, http.MethodPost, "/tasks/a/release/open", f.Daemon,
		map[string]any{"team_run": f.Team, "release_id": closed.ReleaseID, "ended": ended}), http.StatusOK)
	returnedA := f.Take(t, "a", f.Team)
	if again := apitest.TaskAttemptIn(t, f.Workflow(t), returnedA); again.ID == a || again.Previous != a || !slices.Contains(again.Findings, failure.ID) {
		t.Fatalf("A returns once with T's finding although it was done: %+v, want a new attempt after %s with %s", again, a, failure.ID)
	}
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, repaired, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	aFixer := f.Worker(t, "session-return-of-a")
	fixedA := f.ReportFor(t, returnedA, f.ConfirmAt(t, returnedA, aFixer, repaired), aFixer,
		report.Facts{Summary: "A is repaired", Commit: repaired, Body: "{}"})

	for _, next := range []struct {
		task, label string
		inputs      []workflowstore.AttemptInput
	}{
		{"test", "the next test checks the returned A and B's repair", []workflowstore.AttemptInput{{Attempt: fixedA.Run, Attests: true}, {Attempt: fixed.Run, Attests: true}}},
		{"consumer", "the consumer's next attempt uses B's repair", []workflowstore.AttemptInput{{Attempt: fixed.Run}}},
	} {
		attempt := f.Take(t, next.task, f.Team)
		inputs := apitest.TaskAttemptIn(t, f.Workflow(t), attempt).Inputs
		if !sameInputs(inputs, next.inputs) {
			t.Fatalf("%s: attempt %s holds the inputs %+v, want %+v", next.label, attempt, inputs, next.inputs)
		}
		worker := f.Worker(t, "session-next-"+next.task)
		old, _ := f.LaunchAt(t, attempt, worker, head)
		apitest.WantStatus(t, next.label+" and refuses the revision before the repair", old, http.StatusConflict)
		f.ConfirmAt(t, attempt, worker, repaired)
		if launch := latestLaunchOf(t, f.Workflow(t), attempt); launch == nil || launch.Placement == nil || launch.Placement.Revision != repaired {
			t.Fatalf("%s at the accepted revision %s: launch %+v", next.label, repaired, launch)
		}
	}
}

// TestAReviewPassAtCandidateSStandsOnlyAtItsHeadAndARepeatThatPushesCannotPass starts from the
// approval-commit rig's passed candidate S. Its review pass stands until a behavior-neutral test
// edit moves the head. The first repeat review pushes a commit of its own: a pass naming that
// commit is refused, and its pass at the requested revision waits and never stands. Once join
// reports the pushed head, the review runs again without a pass of its own; the second repeat
// pushes nothing and its pass counts. A new ordinary commit then stales that sole final review,
// and once join reports it, the review can run again with no new pass of its own.
func TestAReviewPassAtCandidateSStandsOnlyAtItsHeadAndARepeatThatPushesCannotPass(t *testing.T) {
	t.Parallel()
	r := newApprovalCommitRig(t)
	f := r.f
	if passed := apitest.TaskAttemptIn(t, f.Workflow(t), r.review); !passed.PassStands || passed.Report == nil || passed.Report.ID != r.reviewReceipt || passed.Report.Commit != r.reported {
		t.Fatalf("S's review pass stands before its ordinary change: attempt %s = %+v, want the pass %s at %s", r.review, passed, r.reviewReceipt, r.reported)
	}
	neutral := r.h.Origin.Commit(t, r.worktree, r.reported, "A behavior-neutral test edit", map[string]string{"own_test.txt": "neutral\n"})
	r.readHead(t, neutral, "main")
	r.Settle(t)
	if lost := apitest.TaskAttemptIn(t, f.Workflow(t), r.review); lost.PassStands || r.Decision(t) != "stale" {
		t.Fatalf("S's ordinary change invalidates its earlier pass: review %s = %+v, join's receipt %q, want neither standing", r.review, lost, r.Decision(t))
	}
	r.Run(t, f.Take(t, "join", f.Team), f.Worker(t, "session-s-joiner"), neutral, true, "")

	review := f.Take(t, "review", f.Team)
	reviewer := f.Worker(t, "session-s-repeat-reviewer")
	binding := r.launch(t, review, reviewer, neutral, true)
	pushed := r.h.Origin.Commit(t, r.worktree, neutral, "The repeat reviewer's own commit", map[string]string{"own_test.txt": "pushed\n"})
	r.h.Origin.Push(t, r.worktree, pushed)
	r.readHead(t, pushed, "main")
	pass := func(commit string) report.Facts {
		return report.Facts{Summary: "Pass", Verdict: "pass", Commit: commit, Body: "{}"}
	}
	apitest.RequireRefused(t, f.Submit(t, review, binding, reviewer, pass(pushed)), http.StatusBadRequest, "RUN_REPORT_INPUT")
	waiting := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the pushing reviewer reports the requested revision",
		f.Submit(t, review, binding, reviewer, pass(neutral)), http.StatusOK))
	if _, decision := r.reportRow(t, waiting.ID); report.TaskDecision(decision) != report.TaskWaiting {
		t.Fatalf("a repeat that pushed cannot pass at the requested revision: the pass at %s, which the pull request left for %s, has decision %q; want %q",
			neutral, pushed, decision, report.TaskWaiting)
	}
	r.Settle(t)
	if a := apitest.TaskAttemptIn(t, f.Workflow(t), review); a.PassStands {
		t.Fatalf("a repeat that pushed cannot pass at the requested revision: review %s stands after pushing %s: %+v", review, pushed, a)
	}
	r.requireGate(t, "after the repeat reviewer pushed", pushed, false)

	r.Run(t, f.Take(t, "join", f.Team), f.Worker(t, "session-s-joiner-2"), pushed, true, "")
	if got := approvalReady(f.Workflow(t)); !slices.Equal(got, []string{"review", "test"}) {
		t.Fatalf("the final reviewer reruns without its own new pass: ready after join reported %s = %q; want review and test, not held by the waiting review %s",
			pushed, got, review)
	}
	again := f.Take(t, "review", f.Team)
	counted := r.Run(t, again, f.Worker(t, "session-s-repeat-reviewer-2"), pushed, true, "{}")
	if _, decision := r.reportRow(t, counted.ID); decision != "pass" || !apitest.TaskAttemptIn(t, f.Workflow(t), again).PassStands {
		t.Fatalf("a pass on the requested unchanged revision %s counts: decision %q, attempt %+v", pushed, decision, apitest.TaskAttemptIn(t, f.Workflow(t), again))
	}
	r.prove(t, pushed)
	r.Settle(t)
	r.Run(t, f.Take(t, "test", f.Team), f.Worker(t, "session-s-tester"), pushed, true, "{}")
	r.Settle(t)
	r.Run(t, f.Take(t, "accept", f.Team), r.owner, pushed, false, "")
	r.requireGate(t, "after the repeat review that did not push", pushed, true)

	ordinary := r.h.Origin.Commit(t, r.worktree, pushed, "An ordinary change after the final review", map[string]string{"own.txt": "changed\n"})
	r.readHead(t, ordinary, "main")
	r.Settle(t)
	stale := f.Workflow(t)
	if a := apitest.TaskAttemptIn(t, stale, again); a.PassStands || a.Report == nil || a.Report.ID != counted.ID {
		t.Fatalf("a new ordinary commit stales the sole final review: attempt %s = %+v, want its pass %s kept and not standing", again, a, counted.ID)
	}
	if got := approvalReady(stale); !slices.Equal(got, []string{"join"}) {
		t.Fatalf("ready after the ordinary commit %s = %q; want join alone", ordinary, got)
	}
	r.Run(t, f.Take(t, "join", f.Team), f.Worker(t, "session-s-joiner-3"), ordinary, true, "")
	if got := approvalReady(f.Workflow(t)); !slices.Contains(got, "review") {
		t.Fatalf("the sole final reviewer reruns without its own new pass: ready after join reported %s = %q; want review among them", ordinary, got)
	}
	if rerun := f.Take(t, "review", f.Team); rerun == again {
		t.Fatalf("the sole final review's rerun reused attempt %s", again)
	}
}

// TestCancellingANamedCheckerCommitsInEachCopyAndKeepsTheApprovedCheckAndTheIndependencePass
// starts the named checker of join's delivered pull request in three copies of one candidate and
// has the plan holder cancel it with a reason. Each copy reads the checker's running launch before
// the write, its cancelled task and recorded reason after each authorized write, and the launch's
// release, before it reads the required Dispatch check and the merge bot's decision with every
// other merge fact passing. Without another standing independent pass the merge stays blocked,
// and the sole checker's late report is kept as history apart from the current evidence. With
// another independent pass and every approved result standing the merge proceeds. An approved
// check that has not passed still holds the merge beside that independent pass.
func TestCancellingANamedCheckerCommitsInEachCopyAndKeepsTheApprovedCheckAndTheIndependencePass(t *testing.T) {
	t.Parallel()
	const reason = "The plan no longer waits for this checker."
	for _, c := range []struct {
		name          string
		other         bool
		proof         string
		before, after []string
	}{
		{"sole_checker_started", false, "", []string{"task_check:named", "independent_pass:join"}, []string{"independent_pass:join"}},
		{"another_pass_and_every_approved_result", true, "pass", []string{"task_check:named"}, nil},
		{"approved_check_not_passed", true, "fail", []string{"proof", "task_check:named"}, []string{"proof"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			const head = apitest.TaskWorkflowHead
			tasks := []map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("named")}
			if c.other {
				tasks = append(tasks, apitest.ReviewOfJoin("other"))
			}
			f := testserver.NewTaskSettlementFixture(t, tasks...)
			apitest.SeedExec(t, f.Database, "attribute the pull request to the issue", `update pull_request_heads set attribution_complete = true
				where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key)
			if c.proof != "" {
				verification := apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md",
					apitest.CheckStatesBlock("proof", apitest.CiCheckOrdinary, "Exercise the delivered work at the pull request head."))
				testserver.AwaitSettled(t, f.Database, verification.Artifact.ID)
				apitest.WantStatus(t, "record proof's result at the head", testserver.RecordResult(t, f.Handler, f.Issue.Key,
					apitest.ResultBody("proof", c.proof, head, map[string]any{"role": "", "observed": "The delivered work was exercised."})), http.StatusCreated)
				settleRounds(t, f.Settler, f.Issue.Key)
			}
			join := f.Take(t, "join", f.Team)
			f.ReportJoin(t, join, head, head)
			var other string
			if c.other {
				other = f.Take(t, "other", f.Team)
				reviewer := f.Worker(t, "session-other-reviewer")
				f.ReportReview(t, other, f.ConfirmAt(t, other, reviewer, head), reviewer, "pass")
			}
			named := f.Take(t, "named", f.Team)
			checker := f.Worker(t, "session-named-checker")
			checkerBinding := f.ConfirmAt(t, named, checker, head)
			launchPath := "/runs/" + named + "/launches/1?task=" + url.QueryEscape(apitest.TaskSlotIn(t, f.Workflow(t), "named").Key)
			if launch := latestLaunchOf(t, f.Workflow(t), named); launch == nil || launch.Placement == nil || launch.Placement.Revision != head {
				t.Fatalf("the named checker runs before its cancellation: launch %+v, want one at %s", launch, head)
			}
			apitest.WantStatus(t, "the named checker's launch is current before its cancellation", f.Call(t, http.MethodGet, launchPath, checker, nil), http.StatusOK)

			gate := apidelivery.NewGateReader((*api.ServerDepsForTest(f.Served)), nil)
			require := func(stage string, failing []string) mergebot.IssueResults {
				t.Helper()
				results, err := gate.ResultsAt(t.Context(), f.Issue.Key, head, apitest.SettlementRepo, "", apitest.SettlementPull)
				if err != nil || !results.Read || !results.AcceptancePassed || !sameIDs(results.Failing, failing...) {
					t.Fatalf("%s: the Dispatch check at %s = %+v, %v; want it read and failing exactly %q", stage, head, results, err, failing)
				}
				readiness := mergeBotReadiness(f.Issue.Key, head, apitest.SettlementPull, results)
				if want := len(failing) == 0; readiness.Ready != want || !want && readiness.Reason != mergebot.LeftOutIssueResultsNotPassed {
					t.Fatalf("%s: the merge bot decided %+v on the Dispatch check failing %q; want ready=%t", stage, readiness, failing, want)
				}
				return results
			}
			require("before the cancellation", c.before)

			remaining := []map[string]any{apitest.JoinedTask()}
			if c.other {
				remaining = append(remaining, apitest.ReviewOfJoin("other"))
			}
			cancellation := map[string]any{"source": "default", "generation": 2, "tasks": remaining,
				"cancellations": []map[string]string{{"task": "named", "reason": reason}}}
			path := "/plans/" + uuid.NewString()
			for _, write := range []string{"cancel the named checker", "replay the cancellation of the named checker"} {
				apitest.WantStatus(t, write, f.Call(t, http.MethodPut, path, f.Daemon, cancellation), http.StatusOK)
				if slot := apitest.TaskSlotIn(t, f.Workflow(t), "named"); !slot.Cancelled || slot.CancelReason == nil || *slot.CancelReason != reason || slot.Attempt != named {
					t.Fatalf("the authorized cancellation commits: after %q the named checker's slot is %+v, want attempt %s cancelled for %q", write, slot, named, reason)
				}
			}
			apitest.RequireRefused(t, f.Call(t, http.MethodGet, launchPath, checker, nil), http.StatusConflict, "RUN_REPORT_CONFLICT")
			settleRounds(t, f.Settler, f.Issue.Key)
			after := require("after the cancellation", c.after)
			if c.proof == "fail" && !slices.Contains(after.Failing, "proof") || slices.Contains(after.Failing, "task_check:named") {
				t.Fatalf("the cancellation removes the named checker's wait and keeps the approved check: failing %q", after.Failing)
			}
			w := f.Workflow(t)
			for _, id := range []string{join, other} {
				if id != "" && !apitest.TaskAttemptIn(t, w, id).PassStands {
					t.Fatalf("the cancellation keeps the standing result of %s: %+v", id, apitest.TaskAttemptIn(t, w, id))
				}
			}
			if c.other {
				return
			}

			late := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the cancelled checker reports late",
				f.Submit(t, named, checkerBinding, checker, report.Facts{Summary: "Review pass", Verdict: "pass", Commit: head, Body: "{}"}), http.StatusOK))
			kept := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "read the late report back by its ID",
				f.Call(t, http.MethodGet, "/runs/"+named+"/reports/"+late.ID, checker, nil), http.StatusOK))
			if late.Status != report.Historical || kept.ID != late.ID || kept.Status != report.Historical || kept.Commit != head {
				t.Fatalf("the cancelled checker's late report is kept as history: answered %+v, read back %+v", late, kept)
			}
			current := f.Workflow(t)
			if slot, attempt := apitest.TaskSlotIn(t, current, "named"), apitest.TaskAttemptIn(t, current, named); !slot.Cancelled || attempt.Report != nil || attempt.PassStands {
				t.Fatalf("the late report stays apart from the current evidence: slot %+v, attempt %+v", slot, attempt)
			}
			require("after the cancelled checker's late report", c.after)
		})
	}
}

func pendingBuildJob() apidelivery.CheckStateAtForTest {
	return *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "build", State: "no", Reason: "no_result", CiCase: "not_completed", Version: 1})
}

func failedProof() apidelivery.CheckStateAtForTest {
	return *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "fail", Version: 1})
}

// buildJobAt reports whether Dispatch holds the build job at head with reason.
func buildJobAt(w workflowstore.TaskWorkflow, head, reason string) bool {
	return slices.ContainsFunc(w.Checks, func(set workflowstore.TaskCheckSet) bool {
		return set.Head == head && slices.ContainsFunc(set.Checks, func(check workflowstore.TaskCheck) bool {
			return check.ID == "build" && check.Reason == reason
		})
	})
}

// requireRunningOn fails unless attempt is current with its one launch live on input alone.
func requireRunningOn(t *testing.T, w workflowstore.TaskWorkflow, label, attempt, input string) {
	t.Helper()
	a := apitest.TaskAttemptIn(t, w, attempt)
	if !a.Current || len(a.Launches) != 1 || a.LatestLaunch().Retired || !slices.Equal(a.Inputs, []workflowstore.AttemptInput{{Attempt: input}}) {
		t.Fatalf("%s: attempt %s = %+v, want it current with its one launch live on %s", label, attempt, a, input)
	}
}

// latestLaunchOf gives the latest launch of attempt in w.
func latestLaunchOf(t *testing.T, w workflowstore.TaskWorkflow, attempt string) *report.AttemptLaunch {
	t.Helper()
	a := apitest.TaskAttemptIn(t, w, attempt)
	return a.LatestLaunch()
}

// sameInputs reports whether got holds exactly the inputs of want, in any order.
func sameInputs(got, want []workflowstore.AttemptInput) bool {
	return len(got) == len(want) && !slices.ContainsFunc(want, func(in workflowstore.AttemptInput) bool { return !slices.Contains(got, in) })
}

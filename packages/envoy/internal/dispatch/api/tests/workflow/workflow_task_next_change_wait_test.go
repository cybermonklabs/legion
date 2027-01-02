//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestAnAttestersSeparatePullDoesNotHoldDelivery(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	for _, tc := range []struct {
		name          string
		resultPull    int
		waitsForMerge bool
	}{
		{name: "separate pull", resultPull: apitest.SettlementPull + 1},
		{name: "attested pull", resultPull: apitest.SettlementPull, waitsForMerge: true},
		{name: "waiting for the report", waitsForMerge: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := []map[string]any{
				{"id": "work", "role": "implementer", "merges": true},
				{"id": "check", "role": "reviewer", "attests": []string{"work"}, "merges": true},
			}
			f := testserver.NewTaskSettlementFixture(t, current...)
			apitest.ActivateQualifiedNeedFixture(t, f.Database)
			p := nextChangeWork{head: apitest.TaskWorkflowHead, merge: strings.Repeat("a", 40), pull: apitest.SettlementPull}
			openNextChangePulls(t, f, p)
			consumer := testserver.NewDependencyPlanIssue(t, f.RouteTour, "from-check", "from-issue")
			source := "dispatch://" + f.Issue.Key
			apitest.WantStatus(t, "select consumers of the check's result and the issue's delivery",
				f.Serve(consumer.Selection(t, uuid.NewString(), 1,
					apitest.GraphTask("from-check", source+"/tasks/default/check"), apitest.GraphTask("from-issue", source))), http.StatusOK)

			work, binding, writer := p.launch(t, f, "work", "session-merge-duty-writer")
			f.ReportFor(t, work, binding, writer, p.published("Published the work"))
			check, checkBinding, reviewer := p.launch(t, f, "check", "session-merge-duty-reviewer")
			if tc.resultPull != 0 {
				f.ServeTaskPullIdentity(apitest.SettlementRepo, tc.resultPull)
				f.ReportFor(t, check, checkBinding, reviewer, report.Facts{Summary: "The work passes",
					Commit: p.head, Verdict: "pass", Body: "{}",
					PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: tc.resultPull}})
				standing := apitest.TaskAttemptIn(t, f.Workflow(t), check)
				if !standing.PassStands || !slices.Contains(standing.Independent, "default/work") {
					t.Fatalf("the report did not independently pass the published work: %+v", standing)
				}
			}
			p.merged(t, f)
			workflow := f.Workflow(t)
			if !apitest.TaskAttemptIn(t, workflow, work).Delivered {
				t.Fatal("the work did not receive protected delivery")
			}
			delivery := apitest.TaskSlotIn(t, workflow, "check").DeliveryReady
			if (delivery != nil) != tc.waitsForMerge || delivery != nil && *delivery {
				t.Errorf("check delivery readiness = %+v, want an undelivered merge duty %t", delivery, tc.waitsForMerge)
			}
			consumed := *testserver.ReadDependencyWorkflow(t, consumer.TaskWorkflowRig).TaskWorkflow
			for _, name := range []string{"from-check", "from-issue"} {
				if slot := apitest.TaskSlotIn(t, consumed, name); slot.Ready == tc.waitsForMerge {
					t.Errorf("consumer %s ready = %t, want %t", name, slot.Ready, !tc.waitsForMerge)
				}
			}
			if !tc.waitsForMerge {
				listAfterMergeCheck(t, f)
				passAfterMerge(t, f, "d1", p.merge)
			}
			close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
			closed := close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t))
			if tc.waitsForMerge {
				testserver.WantCloseRefused(t, closed, apicode.CloseDeliveryMissing, "check")
				return
			}
			testserver.WantClosed(t, closed, core.CloseOutcomeClosedForTest)

			apitest.SetIssueStatus(t, f.Handler, f.Issue.Key, "todo")
			selectReopenedPlan := func(tasks []map[string]any) {
				t.Helper()
				apitest.WantStatus(t, "select the reopened issue's plan", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon,
					map[string]any{"source": "default", "generation": 2, "tasks": tasks}), http.StatusOK)
			}
			reopened := append(slices.Clone(current), map[string]any{"id": "late", "role": "reviewer", "attests": []string{"work"}})
			selectReopenedPlan(reopened)
			apitest.SetIssueStatus(t, f.Handler, f.Issue.Key, "in_progress")
			late, reviewer := f.Take(t, "late", f.Team), f.Worker(t, "session-merge-duty-late-review")
			defect := f.ReportFor(t, late, f.ConfirmRevision(t, late, reviewer, p.head), reviewer,
				report.Facts{Summary: "Found a defect after delivery", Commit: p.head, Verdict: "fail", Body: "{}"})
			testserver.CloseReportedTask(t, f, "late", late)
			if !slices.Contains(f.Workflow(t).Defects, report.TaskDefect{Attempt: work, Receipt: defect.ID}) {
				t.Fatal("the late review did not record a defect of the delivered work")
			}
			selectReopenedPlan(append(reopened,
				map[string]any{"id": "next", "role": "implementer", "merges": false, "fixes_defect": defect.ID},
				map[string]any{"id": "next-check", "role": "reviewer", "attests": []string{"next"}}))
			workflow = f.Workflow(t)
			if !apitest.TaskAttemptIn(t, workflow, work).Delivered || !apitest.TaskAttemptIn(t, workflow, check).PassStands {
				t.Fatal("reopening lost the work's delivery or the check's passing report")
			}
			if next := apitest.TaskSlotIn(t, workflow, "next"); !next.Ready {
				t.Fatalf("the checker with no merge duty held the next change after reopen: %+v", next)
			}
			f.Take(t, "next", f.Team)
		})
	}
}

func TestAcceptanceUsesTheAttestersResultWithoutWaitingForItsSeparatePull(t *testing.T) {
	t.Parallel()
	p := nextChangeWork{head: apitest.TaskWorkflowHead, merge: strings.Repeat("a", 40), pull: apitest.SettlementPull}
	q := nextChangeWork{head: p.head, pull: p.pull + 1}
	r := nextChangeWork{head: p.head, merge: strings.Repeat("c", 40), pull: p.pull + 2}
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "check", "role": "reviewer", "attests": []string{"work"}, "merges": true},
		map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"check", "after"}},
		map[string]any{"id": "inspect", "role": "reviewer"},
		map[string]any{"id": "follow", "role": "implementer", "merges": true},
		map[string]any{"id": "follow-check", "role": "reviewer", "attests": []string{"follow"}},
		map[string]any{"id": "after", "role": "implementer", "needs": []string{"follow"}, "merges": false},
		map[string]any{"id": "after-check", "role": "reviewer", "attests": []string{"after"}})
	openNextChangePulls(t, f, p, q, r)
	q.launch(t, f, "inspect", "session-inspect-separate-pull")
	work, binding, writer := p.launch(t, f, "work", "session-acceptance-work")
	f.ReportFor(t, work, binding, writer, p.published("Published the work"))
	check, binding, reviewer := p.launch(t, f, "check", "session-acceptance-review")
	f.ReportFor(t, check, binding, reviewer, report.Facts{Summary: "Independent pass", Commit: p.head, Verdict: "pass", Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: q.pull}})
	p.merged(t, f)

	follow, binding, writer := r.launch(t, f, "follow", "session-acceptance-follow")
	f.ReportFor(t, follow, binding, writer, r.published("Published the follow-on work"))
	followCheck, binding, reviewer := r.launch(t, f, "follow-check", "session-acceptance-follow-review")
	f.ReportFor(t, followCheck, binding, reviewer, report.Facts{Summary: "Independent pass on the follow-on work", Commit: r.head, Verdict: "pass", Body: "{}"})
	gate := apidelivery.NewGateReader((*api.ServerDepsForTest(f.Served)), nil)
	state, err := gate.ResultsAt(t.Context(), f.Issue.Key, r.head, apitest.SettlementRepo, "", r.pull)
	if err != nil || !state.Read || !state.AcceptancePassed || len(state.Failing) != 0 {
		t.Errorf("an acceptance that needs the follow-on delivery held its merge: %+v, err=%v", state, err)
	}
	before := f.Workflow(t)
	if apitest.TaskSlotIn(t, before, "after").Ready || apitest.TaskSlotIn(t, before, "accept").Ready {
		t.Fatal("the downstream work or its acceptance became ready before the follow-on delivery")
	}
	r.merged(t, f)
	after, writer := f.Take(t, "after", f.Team), f.Worker(t, "session-acceptance-after")
	f.ReportFor(t, after, f.ConfirmRevision(t, after, writer, r.merge), writer,
		report.Facts{Summary: "Completed the work after delivery", Commit: r.merge, Body: "{}"})

	architect := f.Worker(t, "session-acceptance-architect")
	apitest.WantStatus(t, "assign the architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect.Token}}}), http.StatusOK)
	accept := f.Take(t, "accept", f.Team)
	f.ReportFor(t, accept, f.ConfirmRevision(t, accept, architect, r.merge), architect, report.Facts{Summary: "Accepted the review", Verdict: "pass"})
	if standing := apitest.TaskAttemptIn(t, f.Workflow(t), accept); !standing.PassStands {
		t.Errorf("the open pull named by the review prevented acceptance from standing: %+v", standing)
	}
}

// R22 (spec.md:187): "Dispatch records a failed check after delivery as a defect for a new task. ...
// The next change does not interrupt current tasks. It does not start while any current task is
// unfinished, including a waiting task." The current change's join is delivered (its pull request
// merged), and a review of it then fails, which records a defect. Reviewer c is still unfinished and
// reviewer w waits on c. The architect then records the next change on the same issue: x, which needs
// nothing and fixes the recorded defect. x must be neither ready nor launch-ready, so no daemon takes
// or launches it. The control: with no current task left unfinished, the same next change makes x
// ready at once.
//
// The fault it catches is a ready-slot condition that reads only the slot's own inputs and ignores the
// current change's unfinished and waiting tasks.
func TestTheNextChangeDoesNotStartWhileACurrentTaskIsUnfinished(t *testing.T) {
	t.Parallel()
	for _, waits := range []bool{true, false} {
		name := "a current task is unfinished and another waits"
		if !waits {
			name = "control: every current task finished"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const repo = mergewindowtest.Repo
			current := []map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("review")}
			if waits {
				current = append(current,
					map[string]any{"id": "c", "role": "reviewer"},
					map[string]any{"id": "w", "role": "reviewer", "needs": []string{"c"}})
			}
			f := testserver.NewTaskSettlementFixture(t, current...)
			h := mergewindowtest.NewHarness(t, f.Database)
			f.ServeTaskPullIdentity(repo, apitest.SettlementPull)
			testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
			testserver.WriteTaskCarryHead(t, f, repo, apitest.TaskWorkflowHead, "")
			joined := f.Take(t, "join", f.Team)
			joiner := f.Worker(t, "session-joiner")
			f.ReportFor(t, joined, f.Confirm(t, joined, f.Team, joiner), joiner, report.Facts{
				Summary: "Joined work", Commit: apitest.TaskWorkflowHead, PullRequest: &report.ResultPullRequest{Repository: repo, Number: apitest.SettlementPull},
			})
			review := f.Take(t, "review", f.Team)
			reviewer := f.Worker(t, "session-reviewer")
			binding := f.Confirm(t, review, f.Team, reviewer)
			testserver.WriteTaskCarryHead(t, f, repo, apitest.TaskWorkflowHead, h.Origin.SHA("main"))
			if got := apitest.TaskAttemptIn(t, f.Workflow(t), joined); !got.Delivered {
				t.Fatalf("UNKNOWN: setup did not deliver the join: %+v", got)
			}
			late := f.ReportReview(t, review, binding, reviewer, "fail")
			testserver.CloseReportedTask(t, f, "review", review)
			recorded := f.Workflow(t)
			if !slices.ContainsFunc(recorded.Defects, func(d report.TaskDefect) bool { return d.Attempt == joined && d.Receipt == late.ID }) {
				t.Fatalf("UNKNOWN: the failed review of delivered work recorded no defect: %+v", recorded.Defects)
			}
			if waits {
				if c, w := apitest.TaskSlotIn(t, recorded, "c"), apitest.TaskSlotIn(t, recorded, "w"); c.Attempt != "" || w.Ready || w.Attempt != "" {
					t.Fatalf("UNKNOWN: setup wants c unfinished and w waiting, got c %+v, w %+v", c, w)
				}
			}
			f.SetPlan(t, append(slices.Clone(current), map[string]any{"id": "x", "role": "reviewer", "fixes_defect": late.ID})...)
			x := apitest.TaskSlotIn(t, f.Workflow(t), "x")
			t.Logf("after the next change: x ready %t, launch-ready %t, attempt %q", x.Ready, x.LaunchReady, x.Attempt)
			if waits && (x.Ready || x.LaunchReady || x.Attempt != "") {
				t.Errorf("the next change's x is ready %t, launch-ready %t, attempt %q while c is unfinished and w waits; want it held until the current tasks finish (R22)",
					x.Ready, x.LaunchReady, x.Attempt)
			}
			if !waits && !x.Ready {
				t.Errorf("control: with every current task finished the next change's x is not ready: %+v", x)
			}
		})
	}
}

// R22: the next change after a failed check waits for every current task, and the running one goes
// on to its own merge. p and q are independent and each merges by itself. p merges while q's
// implementer runs, and the check of p's tester then fails at p's head, so Dispatch records a defect
// of delivered p. The owner records the next change, x, which fixes that defect. x is held while q's
// run is the one unfinished task, then, once the owner adds q's review, while that review waits for q,
// and then while q's own merge task, ready once the review passes, delivers q's original attempt.
// Only then is every current task done, and x is ready with the defect standing.
//
// Case 2: the next change is x, a tester and a reviewer that attest x, and a task that needs x by its
// qualified reference; none names a defect. While x is unfinished they belong to the next change, so
// they do not hold x.
// x merges and the check passes at x: Dispatch records no new defect, refuses a next change that
// names the pass, and holds no defect open for close. Then x's reviewer fails x after its merge while
// the task that needs x runs: x is finished, so that task is current again and holds the fix of the
// later defect.
//
// Case 3: the owner withdraws the defect's fix with a reason while q runs: nothing of the next change
// becomes ready, the reason is on the issue, and close holds no defect open.
func TestTheNextChangeAfterAFailedCheckWaitsForTheRunningTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		fix, withdraw bool
	}{
		{name: "the running task merges and then the next change is ready"},
		{name: "case 2: the fix merges and its check passes", fix: true},
		{name: "case 3: the owner withdraws the fix with a reason", withdraw: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := nextChangeWork{head: apitest.TaskWorkflowHead, merge: strings.Repeat("a", 40), pull: apitest.SettlementPull}
			q := nextChangeWork{head: apitest.LifecycleNextHead, merge: strings.Repeat("e", 40), pull: apitest.SettlementPull + 1}
			x := nextChangeWork{head: strings.Repeat("c", 40), merge: strings.Repeat("d", 40), pull: apitest.SettlementPull + 2}
			z := nextChangeWork{head: strings.Repeat("1", 40), merge: strings.Repeat("2", 40), pull: apitest.SettlementPull + 3}
			current := []map[string]any{
				{"id": "p", "role": "implementer", "merges": true},
				{"id": "p-test", "role": "tester", "attests": []string{"p"}},
				{"id": "q", "role": "implementer", "merges": true},
			}
			f := testserver.NewTaskSettlementFixture(t, current...)
			openNextChangePulls(t, f, p, q, x, z)
			pAttempt, pBinding, pWorker := p.launch(t, f, "p", "session-p")
			f.ReportFor(t, pAttempt, pBinding, pWorker, p.published("p is ready"))
			qAttempt, qBinding, qWorker := q.launch(t, f, "q", "session-q")
			tester, testBinding, testWorker := p.launch(t, f, "p-test", "session-p-test")
			proof := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "no_result", Version: 1})
			f.PublishAt(t, p.head, nil, proof)
			failure := f.ReportFor(t, tester, testBinding, testWorker, report.Facts{Summary: "Tested p", Verdict: "pass", Commit: p.head, Body: "{}"})
			f.RequireStoredDecision(t, failure.ID, "waiting")
			p.merged(t, f)
			(*apidelivery.CheckStateAtReasonForTest(&proof)) = "fail"
			f.PublishAt(t, p.head, nil, proof)

			defect := report.TaskDefect{Attempt: pAttempt, Receipt: failure.ID}
			failed := f.Workflow(t)
			if !apitest.TaskAttemptIn(t, failed, pAttempt).Delivered || !slices.Equal(failed.Defects, []report.TaskDefect{defect}) {
				t.Fatalf("UNKNOWN: the failed check of merged p recorded defects %+v, want %+v", failed.Defects, defect)
			}
			requireNextChangeRunKept(t, failed, "q", qAttempt, false)
			plan := append(slices.Clone(current), map[string]any{"id": "x", "role": "implementer", "merges": true, "fixes_defect": defect.Receipt})
			if tc.fix {
				plan = append(plan, map[string]any{"id": "x-test", "role": "tester", "attests": []string{"x"}},
					map[string]any{"id": "x-review", "role": "reviewer", "attests": []string{"x"}},
					map[string]any{"id": "x-after", "role": "implementer", "needs": []string{"dispatch://" + f.Issue.Key + "/tasks/default/x"}})
			}
			f.SetPlan(t, plan...)
			requireNextChangeHeld(t, f.Workflow(t), "while q's run is the one unfinished current task", "x")
			const reason = "The failed check is outside this issue's change."
			if tc.withdraw {
				plan = slices.Clone(current)
				apitest.WantStatus(t, "withdraw the defect's fix with a reason", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
					"source": "default", "generation": 1, "tasks": plan, "cancellations": []any{map[string]any{"task": "x", "reason": reason}},
				}), http.StatusOK)
				requireNextChangeWithdrawn(t, f.Workflow(t), "while q runs", reason)
			}
			plan = append(plan, map[string]any{"id": "q-review", "role": "reviewer", "attests": []string{"q"}})
			f.SetPlan(t, plan...)

			f.ReportFor(t, qAttempt, qBinding, qWorker, q.published("q is ready"))
			reported := f.Workflow(t)
			requireNextChangeRunKept(t, reported, "q", qAttempt, true)
			requireNextChangeHeld(t, reported, "while q's review waits for it", "x")
			review, reviewBinding, reviewer := q.launch(t, f, "q-review", "session-q-review")
			f.ReportFor(t, review, reviewBinding, reviewer, report.Facts{Summary: "Independent review of q", Verdict: "pass", Commit: q.head, Body: "{}"})
			done := f.Workflow(t)
			if !tc.withdraw {
				requireNextChangeHeld(t, done, "while q, which merges on its own, is reviewed but not delivered", "x")
			}
			merger := nextChangeMergerOf(t, done, "q")
			if !merger.Ready {
				t.Fatalf("q's merge task is not ready after its review passed beside the defect of p: %+v", merger)
			}
			mergerAttempt := testserver.TakeGeneratedRolesTask(t, f, merger)
			mergerWorker := f.Worker(t, "session-q-merger")
			mergerBinding := q.confirm(t, f, mergerAttempt, mergerWorker, q.head)
			q.merged(t, f)
			mergeReport := f.ReportFor(t, mergerAttempt, mergerBinding, mergerWorker, report.Facts{Summary: "GitHub merged q.", Commit: q.head,
				PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: q.pull, MergeCommit: q.merge}})
			merged := f.Workflow(t)
			if kept := apitest.TaskAttemptIn(t, merged, mergerAttempt); kept.Report == nil || kept.Report.ID != mergeReport.ID ||
				!apitest.TaskAttemptIn(t, merged, qAttempt).Delivered || apitest.TaskSlotIn(t, merged, "q").Attempt != qAttempt {
				t.Fatalf("q's merge task did not deliver q's original attempt %s: merger %+v", qAttempt, kept)
			}
			if !slices.Equal(merged.Defects, []report.TaskDefect{defect}) {
				t.Fatalf("the defect of p does not stand after q merged: %+v, want %+v", merged.Defects, defect)
			}
			closing := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
			if tc.withdraw {
				requireNextChangeWithdrawn(t, merged, "after every current task is done", reason)
				requireNoOpenDefect(t, closing, "after the reasoned withdrawal")
				return
			}
			if slot := apitest.TaskSlotIn(t, merged, "x"); !slot.Ready || slot.Attempt != "" {
				t.Fatalf("q's merge took the readiness of the next change's x: %+v", slot)
			}
			if !tc.fix {
				return
			}

			fix, fixBinding, fixer := x.launch(t, f, "x", "session-x")
			f.ReportFor(t, fix, fixBinding, fixer, x.published("x fixes the failed check"))
			xReview, xReviewBinding, xReviewer := x.launch(t, f, "x-review", "session-x-review")
			fixTester, fixTestBinding, fixTestWorker := x.launch(t, f, "x-test", "session-x-test")
			pending := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "no_result", Version: 1})
			publishTesterHeads(t, f, taskTesterHead(x.head, x.pull, pending))
			pass := f.ReportFor(t, fixTester, fixTestBinding, fixTestWorker, report.Facts{Summary: "Tested x", Verdict: "pass", Commit: x.head, Body: "{}"})
			f.RequireStoredDecision(t, pass.ID, "waiting")
			x.merged(t, f)
			(*apidelivery.CheckStateAtStateForTest(&pending)), (*apidelivery.CheckStateAtReasonForTest(&pending)) = "yes", ""
			publishTesterHeads(t, f, taskTesterHead(x.head, x.pull, pending))
			f.RequireStoredDecision(t, pass.ID, "pass")
			passed := f.Workflow(t)
			if !apitest.TaskAttemptIn(t, passed, fix).Delivered || !apitest.TaskAttemptIn(t, passed, fixTester).PassStands ||
				!slices.Equal(passed.Defects, []report.TaskDefect{defect}) {
				t.Fatalf("the merged fix and its passing check left defects %+v, want only %+v", passed.Defects, defect)
			}
			for _, id := range []string{"x", "x-test"} {
				if slot := apitest.TaskSlotIn(t, passed, id); slot.Ready {
					t.Errorf("after the fix merged and passed, the next change's %s is ready again: %+v", id, slot)
				}
			}
			again := f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{"source": "default", "generation": 1,
				"tasks": append(slices.Clone(plan), map[string]any{"id": "y", "role": "implementer", "fixes_defect": pass.ID})})
			apitest.RequireRefused(t, again, http.StatusBadRequest, apicode.PlanInput.Name())
			if !strings.Contains(again.Body.String(), "names fixes_defect "+pass.ID+", which is no defect report recorded on") {
				t.Fatalf("the next change naming the pass was refused for another reason: %s", again.Body)
			}
			requireNoOpenDefect(t, closing, "after the fix merged and its check passed")

			lateFailure := f.ReportFor(t, xReview, xReviewBinding, xReviewer, report.Facts{Summary: "x's merged work has a defect", Verdict: "fail",
				Commit: x.head, Body: "{}", FailedTasks: []string{"x"}})
			late := report.TaskDefect{Attempt: fix, Receipt: lateFailure.ID}
			after, _, _ := z.launch(t, f, "x-after", "session-x-after")
			f.SetPlan(t, append(slices.Clone(plan), map[string]any{"id": "x-again", "role": "implementer", "merges": true, "fixes_defect": late.Receipt})...)
			later := f.Workflow(t)
			if !slices.Contains(later.Defects, late) {
				t.Fatalf("UNKNOWN: x's failed review after its merge recorded defects %+v, want %+v among them", later.Defects, late)
			}
			requireNextChangeRunKept(t, later, "x-after", after, false)
			requireNextChangeHeld(t, later, "while x-after, which needs the finished fix x, runs", "x-again")
		})
	}
}

// A waiting attempt holds the next change after the other launches have ended.
func TestDefectsBesideARunHoldTheNextChangeUntilTheWaitingWorkIsDelivered(t *testing.T) {
	t.Parallel()
	a := nextChangeWork{head: apitest.TaskWorkflowHead, merge: strings.Repeat("a", 40), pull: apitest.SettlementPull}
	b := nextChangeWork{head: apitest.LifecycleNextHead, merge: strings.Repeat("e", 40), pull: apitest.SettlementPull + 1}
	y := nextChangeWork{head: strings.Repeat("c", 40), merge: strings.Repeat("d", 40), pull: apitest.SettlementPull + 2}
	w := nextChangeWork{head: strings.Repeat("f", 40), merge: strings.Repeat("9", 40), pull: apitest.SettlementPull + 3}
	current := []map[string]any{
		{"id": "a", "role": "implementer", "merges": true},
		{"id": "a-review", "role": "reviewer", "attests": []string{"a"}},
		{"id": "b", "role": "implementer", "merges": true},
		{"id": "b-review", "role": "reviewer", "attests": []string{"b"}},
		{"id": "y", "role": "implementer", "merges": true},
		{"id": "y-review", "role": "reviewer", "attests": []string{"y"}},
		{"id": "w", "role": "implementer", "merges": true, "needs": []string{"y"}},
		{"id": "w-review", "role": "reviewer", "attests": []string{"w"}},
	}
	f := testserver.NewTaskSettlementFixture(t)
	architect := f.Worker(t, "session-architect")
	apitest.WantStatus(t, "register the issue architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect.Token}}}), http.StatusOK)
	selectPlan := func(tasks []map[string]any) {
		t.Helper()
		apitest.WantStatus(t, "select the plan", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
			"source": "default", "generation": 1, "tasks": tasks,
		}), http.StatusOK)
	}
	selectPlan(current)
	openNextChangePulls(t, f, a, b, y, w)
	endLaunch := func(attempt, binding string) {
		t.Helper()
		apitest.WantStatus(t, "record the end of launch 1 of "+attempt, f.Call(t, http.MethodPut,
			"/runs/"+attempt+"/launches/1/execution", f.Daemon, report.LaunchExecution{
				TeamRun: f.Team, BindingID: binding, EndedAt: new(time.Now().UTC()),
			}), http.StatusOK)
	}
	pass := func(work nextChangeWork, task string) {
		t.Helper()
		attempt, binding, worker := work.launch(t, f, task, "session-"+task)
		f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Independent review", Verdict: "pass", Commit: work.head, Body: "{}"})
		endLaunch(attempt, binding)
	}

	yAttempt, yBinding, yWorker := y.launch(t, f, "y", "session-y")
	waitID := uuid.NewString()
	proof := report.TaskWaitProof{Task: apitest.TaskSlotIn(t, f.Workflow(t), "y").Key, Attempt: yAttempt, Launch: 1,
		Session: yWorker.Token, TeamRun: f.Team, BindingID: yBinding}
	declaration := report.TaskWaitDeclaration{TaskWaitProof: proof, WaitingOn: "the service y needs", WakeAt: time.Now().UTC().Add(24 * time.Hour)}
	declared := apitest.DecodeBody[workflowstore.WorkflowWait](t, apitest.WantStatus(t, "declare Y's wait of 24 hours",
		f.Call(t, http.MethodPut, "/workflow/waits/"+waitID, f.Daemon, map[string]any{"task_wait": declaration}), http.StatusOK))
	if !declared.Current || declared.TaskWait == nil || declared.TaskWait.Attempt != yAttempt ||
		declared.TaskWait.WakeAt.Sub(declared.TaskWait.DeclaredAt) < 23*time.Hour {
		t.Fatalf("UNKNOWN: Y's wait of 24 hours is not current on its attempt %s: %+v", yAttempt, declared)
	}
	if slot := apitest.TaskSlotIn(t, f.Workflow(t), "w"); slot.Ready || slot.LaunchReady || slot.Attempt != "" {
		t.Fatalf("W must wait for Y before A merges: %+v", slot)
	}
	aAttempt, aBinding, aWorker := a.launch(t, f, "a", "session-a")
	f.ReportFor(t, aAttempt, aBinding, aWorker, a.published("a is ready"))
	endLaunch(aAttempt, aBinding)
	pass(a, "a-review")
	bAttempt, bBinding, bWorker := b.launch(t, f, "b", "session-b")
	generated := func(read workflowstore.TaskWorkflow, task, role string) workflowstore.TaskSlot {
		t.Helper()
		key := apitest.TaskSlotIn(t, read, task).Key
		for _, slot := range read.Tasks {
			if slot.Role == role && slot.Serves != nil && *slot.Serves == key && slot.Ready {
				return slot
			}
		}
		t.Fatalf("UNKNOWN: the workflow has no ready %s for %s: %+v", role, task, read.Tasks)
		return workflowstore.TaskSlot{}
	}
	mergerSlot := generated(f.Workflow(t), "a", "merger")
	merger := testserver.TakeGeneratedRolesTask(t, f, mergerSlot)
	mergerWorker := f.Worker(t, "session-a-merger")
	mergerBinding := a.confirm(t, f, merger, mergerWorker, a.head)
	retroSlot := generated(f.Workflow(t), "a", "retro")
	retro := testserver.TakeGeneratedRolesTask(t, f, retroSlot)
	retroWorker := f.Worker(t, "session-a-retro")
	retroBinding := a.confirm(t, f, retro, retroWorker, a.head)
	a.merged(t, f)
	merged := f.Workflow(t)
	requireNextChangeRunKept(t, merged, "b", bAttempt, false)
	requireNextChangeRunKept(t, merged, retroSlot.ID, retro, false)
	if !apitest.TaskAttemptIn(t, merged, aAttempt).Delivered {
		t.Fatal("A did not reach the protected base while B and A's retro ran")
	}
	apitest.RequireRefused(t, f.Submit(t, merger, mergerBinding, mergerWorker, report.Facts{
		Summary: "Return the delivered work", Verdict: "fail", Commit: a.head, FailedTasks: []string{"a"},
	}), http.StatusConflict, apicode.RunReportConflict.Name())
	mergeReport := f.ReportFor(t, merger, mergerBinding, mergerWorker, report.Facts{
		Summary: "GitHub merged A.", Commit: a.head,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: a.pull, MergeCommit: a.merge},
	})
	if saved := apitest.TaskAttemptIn(t, f.Workflow(t), merger).Report; saved == nil || saved.ID != mergeReport.ID ||
		!saved.ForLaunch(f.Issue.Key, merger, 1, mergerWorker.Token) {
		t.Fatalf("A's bound merger report is missing after the merge: %+v", saved)
	}
	endLaunch(merger, mergerBinding)

	current = append(current,
		map[string]any{"id": "a-late-review", "role": "reviewer", "attests": []string{"a"}},
		map[string]any{"id": "a-test", "role": "tester", "attests": []string{"a"}})
	selectPlan(current)
	review, reviewBinding, reviewer := a.launch(t, f, "a-late-review", "session-a-late-review")
	tester, testBinding, testWorker := a.launch(t, f, "a-test", "session-a-test")
	check := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "no_result", Version: 1})
	f.PublishAt(t, a.head, nil, check)
	testReport := f.ReportFor(t, tester, testBinding, testWorker, report.Facts{Summary: "Tested a", Verdict: "pass", Commit: a.head, Body: "{}"})
	f.RequireStoredDecision(t, testReport.ID, "waiting")

	requireDefectNotice := func(receipt string) {
		t.Helper()
		notices := taskNoticeDeliveries(t, f)
		count := 0
		for _, notice := range notices {
			if notice.Target == "session:"+architect.Token && notice.Type == "message.created" && strings.Contains(notice.Body, "`"+receipt+"`") {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("Dispatch recorded %d notices to the architect for defect %s, want one: %+v", count, receipt, notices)
		}
	}
	var recorded []report.TaskDefect
	record := func(what string, receipt string) {
		t.Helper()
		defect := report.TaskDefect{Attempt: aAttempt, Receipt: receipt}
		recorded = append(recorded, defect)
		read := f.Workflow(t)
		if !slices.Contains(read.Defects, defect) {
			t.Fatalf("%s is not on the issue at the first read after it came: defects %+v, want %+v", what, read.Defects, defect)
		}
		requireNextChangeRunKept(t, read, "b", bAttempt, false)
		requireNextChangeRunKept(t, read, retroSlot.ID, retro, false)
		requireDefectNotice(receipt)
	}
	reviewFailure := f.ReportFor(t, review, reviewBinding, reviewer, report.Facts{Summary: "A's merged work has a defect", Verdict: "fail",
		Commit: a.head, Body: "{}", FailedTasks: []string{"a"}})
	record("the failed report after the merge", reviewFailure.ID)
	endLaunch(review, reviewBinding)
	(*apidelivery.CheckStateAtReasonForTest(&check)) = "fail"
	f.PublishAt(t, a.head, nil, check)
	record("the failed check after the merge", testReport.ID)
	endLaunch(tester, testBinding)

	closing := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
	const deployedCheck = "deployed-health"
	closing.ApproveVerification(t, ":::check{#"+deployedCheck+" when=\"after_merge\"}\nGET /healthz on the deployed build returns HTTP 200.\n:::\n")

	deployed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("X-Build-Revision", a.merge)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(deployed.Close)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, deployed.URL+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	health, err := deployed.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := health.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if health.StatusCode == http.StatusOK {
		t.Fatal("the deployed health check fixture returned a pass")
	}
	revision := health.Header.Get("X-Build-Revision")
	serveVerificationCommit(f, revision, func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]any{"status": "behind"})
	})
	result := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "the architect records the deployed health check",
		f.Call(t, http.MethodPost, "/results", architect, apitest.ResultBody(deployedCheck, "fail", revision,
			map[string]any{"run": "GET /healthz", "observed": health.Status, "failed": 1})), http.StatusCreated)).Result
	if result.ID == "" || result.Session != architect.Token || result.Role != "architect" || result.CheckBlockID != deployedCheck ||
		result.CheckVersion != 1 || result.CommitSHA != a.merge || result.Verdict != "fail" {
		t.Fatalf("the architect's failed check did not record the deployed merge of A: %+v", result)
	}
	receipts := []string{reviewFailure.ID, testReport.ID, result.ID}
	wantDefects := slices.Sorted(slices.Values(receipts))
	requireOpenDefects := func() {
		t.Helper()
		state := closing.CloseState(t, f.Daemon)
		for _, blocker := range state.Blockers {
			if blocker.Rule == apicode.CloseDefectOpen.Name() && slices.Equal(slices.Sorted(slices.Values(blocker.Keys)), wantDefects) {
				return
			}
		}
		t.Fatalf("the issue lacks the three open defects %v: %+v", receipts, state.Blockers)
	}
	requireOpenDefects()
	afterCheck := f.Workflow(t)
	requireNextChangeRunKept(t, afterCheck, "b", bAttempt, false)
	requireNextChangeRunKept(t, afterCheck, retroSlot.ID, retro, false)
	requireDefectNotice(result.ID)

	next := slices.Clone(current)
	var fixes []string
	for i, receipt := range receipts {
		id := "fix-" + string(rune('1'+i))
		fixes = append(fixes, id)
		next = append(next, map[string]any{"id": id, "role": "implementer", "merges": true, "fixes_defect": receipt})
	}
	takeFix := func(slot workflowstore.TaskSlot) *httptest.ResponseRecorder {
		t.Helper()
		return f.Call(t, http.MethodPost, "/tasks/"+slot.ID+"/take", f.Daemon,
			apitest.TakeTaskBody(f.Team, uuid.NewString(), slot.ReadinessRevision))
	}
	selectPlan(next)
	bRunning := f.Workflow(t)
	deployedFix := apitest.TaskSlotIn(t, bRunning, fixes[2])
	early := takeFix(deployedFix)
	afterTake := f.Workflow(t)
	retroAfterTake := apitest.TaskAttemptIn(t, afterTake, retro)
	if launch := retroAfterTake.LatestLaunch(); launch == nil || launch.Retired || launch.EndedAt != nil {
		t.Errorf("A's retro ended early when trying to take the next change while B runs: %+v", launch)
	}
	if early.Code == http.StatusOK {
		t.Fatalf("Dispatch granted the next change's %s while B runs: %s", deployedFix.ID, early.Body)
	}
	apitest.RequireRefused(t, early, http.StatusConflict, apicode.RunReportConflict.Name())
	requireNextChangeRunKept(t, afterTake, "b", bAttempt, false)
	requireNextChangeRunKept(t, afterTake, retroSlot.ID, retro, false)
	requireNextChangeHeld(t, afterTake, "while B runs", fixes...)

	bReport := f.ReportFor(t, bAttempt, bBinding, bWorker, b.published("b is ready"))
	pass(b, "b-review")
	b.merged(t, f)
	retroReport := f.ReportFor(t, retro, retroBinding, retroWorker, report.Facts{Summary: "Retro of A"})
	held := f.Workflow(t)
	requireNextChangeRunKept(t, held, "b", bAttempt, true)
	requireNextChangeRunKept(t, held, retroSlot.ID, retro, true)
	deliveredB := apitest.TaskAttemptIn(t, held, bAttempt)
	if !deliveredB.Delivered || deliveredB.Report.ID != bReport.ID || apitest.TaskAttemptIn(t, held, retro).Report.ID != retroReport.ID {
		t.Fatalf("B did not merge or A's retro report was not taken: %+v", held.Attempts)
	}
	endLaunch(bAttempt, bBinding)
	endLaunch(retro, retroBinding)
	bRetro := testserver.TakeGeneratedRolesTask(t, f, generated(held, "b", "retro"))
	bRetroWorker := f.Worker(t, "session-b-retro")
	bRetroBinding := b.confirm(t, f, bRetro, bRetroWorker, b.head)
	f.ReportFor(t, bRetro, bRetroBinding, bRetroWorker, report.Facts{Summary: "Retro of B"})
	endLaunch(bRetro, bRetroBinding)
	held = f.Workflow(t)
	requireNextChangeRunKept(t, held, "y", yAttempt, false)
	requireNextChangeHeld(t, held, "after B merged and A's retro ended, while Y waits and W needs Y", fixes...)
	read := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the workflow while Y waits and W needs Y",
		f.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if read.TaskWorkflow == nil {
		t.Fatal("UNKNOWN: Dispatch returned no task workflow while Y waits and W needs Y")
	}
	if i := slices.IndexFunc(read.People.Waits, func(wait workflowstore.WorkflowWait) bool { return wait.ID == waitID }); i < 0 ||
		!read.People.Waits[i].Current || read.People.Waits[i].TaskWait == nil ||
		read.People.Waits[i].TaskWait.Task != proof.Task || read.People.Waits[i].TaskWait.Attempt != yAttempt ||
		read.People.Waits[i].TaskWait.Launch != proof.Launch || read.People.Waits[i].TaskWait.Session != yWorker.Token ||
		!read.People.Waits[i].TaskWait.DeclaredAt.Equal(declared.TaskWait.DeclaredAt) ||
		!read.People.Waits[i].TaskWait.WakeAt.Equal(declared.TaskWait.WakeAt) {
		t.Fatalf("UNKNOWN: Y's declared wait %s is not current on its attempt %s: %+v", waitID, yAttempt, read.People.Waits)
	}
	needing := *read.TaskWorkflow
	if slot := apitest.TaskSlotIn(t, needing, "w"); slot.Ready || slot.LaunchReady || slot.Attempt != "" {
		t.Fatalf("UNKNOWN: W does not wait for Y: %+v", slot)
	}
	requireNextChangeRunKept(t, needing, "y", yAttempt, false)
	for _, attempt := range needing.Attempts {
		if attempt.ID == yAttempt {
			continue
		}
		for _, launch := range attempt.Launches {
			if launch.EndedAt == nil {
				t.Fatalf("Dispatch still has a launch without an end other than Y's waiting launch: %s/%d", attempt.TaskKey, launch.Number)
			}
		}
	}
	early = takeFix(apitest.TaskSlotIn(t, needing, deployedFix.ID))
	if early.Code == http.StatusOK {
		t.Fatalf("Dispatch granted the next change's %s while Y waits and W needs Y: %s", deployedFix.ID, early.Body)
	}
	apitest.RequireRefused(t, early, http.StatusConflict, apicode.RunReportConflict.Name())
	requireNextChangeHeld(t, needing, "while Y waits and W needs Y", fixes...)
	for _, slot := range needing.Tasks {
		if slot.Ready || slot.LaunchReady && slot.Attempt != yAttempt {
			t.Fatalf("Dispatch offered new work while Y waits and W needs Y: %+v", slot)
		}
	}
	if slot := apitest.TaskSlotIn(t, f.Workflow(t), deployedFix.ID); slot.Attempt != "" {
		t.Fatalf("the rejected take assigned the deployed check's fix while Y waits: %+v", slot)
	}

	apitest.WantStatus(t, "end Y's wait", f.Call(t, http.MethodPut, "/workflow/waits/"+waitID+"/acknowledgement", f.Daemon, map[string]any{"task_wait": proof}), http.StatusOK)
	f.ReportFor(t, yAttempt, yBinding, yWorker, y.published("y is ready"))
	pass(y, "y-review")
	passed := f.Workflow(t)
	if !apitest.TaskAttemptIn(t, passed, yAttempt).PassStands {
		t.Fatalf("UNKNOWN: Y's pass does not stand after its review: %+v", apitest.TaskAttemptIn(t, passed, yAttempt))
	}
	requireNextChangeHeld(t, passed, "after Y's pass stands, while W needs Y and has not run", fixes...)
	y.merged(t, f)
	requireNextChangeHeld(t, f.Workflow(t), "after Y merged, while W has not run", fixes...)
	wAttempt, wBinding, wWorker := w.launch(t, f, "w", "session-w")
	requireNextChangeHeld(t, f.Workflow(t), "while W runs", fixes...)
	f.ReportFor(t, wAttempt, wBinding, wWorker, w.published("w is ready"))
	pass(w, "w-review")
	requireNextChangeHeld(t, f.Workflow(t), "after W's review passes, before W is delivered", fixes...)
	w.merged(t, f)

	finished := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the selected next change after delivery",
		f.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if finished.TaskWorkflow == nil || finished.Plan == nil {
		t.Fatalf("Dispatch did not return the workflow and selected plan after delivery: %+v", finished)
	}
	final := *finished.TaskWorkflow
	requireOpenDefects()
	sorted := slices.SortedFunc(slices.Values(recorded), func(x, y report.TaskDefect) int { return strings.Compare(x.Receipt, y.Receipt) })
	if got := slices.SortedFunc(slices.Values(final.Defects), func(x, y report.TaskDefect) int { return strings.Compare(x.Receipt, y.Receipt) }); !slices.Equal(got, sorted) ||
		!apitest.TaskAttemptIn(t, final, yAttempt).Delivered || !apitest.TaskAttemptIn(t, final, wAttempt).Delivered {
		t.Fatalf("after Y and W were delivered the issue holds defects %+v, want %+v", got, sorted)
	}
	for i, id := range fixes {
		if slot := apitest.TaskSlotIn(t, final, id); !slot.Ready || slot.Attempt != "" {
			t.Errorf("with Y and W delivered, the next change's %s is not ready: %+v", id, slot)
		}
		if !slices.ContainsFunc(finished.Plan.Tasks, func(task report.PlanTask) bool { return task.ID == id && task.FixesDefect == receipts[i] }) {
			t.Errorf("the selected plan lacks task %s for defect %s", id, receipts[i])
		}
		requireDefectNotice(receipts[i])
	}
	grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take the deployed check's fix after Y and W are delivered",
		takeFix(apitest.TaskSlotIn(t, final, deployedFix.ID)), http.StatusOK))
	if grant.Task != deployedFix.Key || grant.Attempt == "" || grant.TeamRun != f.Team {
		t.Fatalf("the take after delivery returned the wrong fix: %+v", grant)
	}
	if slot := apitest.TaskSlotIn(t, f.Workflow(t), deployedFix.ID); slot.Attempt != grant.Attempt || !slot.LaunchReady {
		t.Fatalf("the deployed check's fix is not launch-ready after Y and W delivered: %+v", slot)
	}
}

func TestPlanCannotSilentlyRemoveARunningDefectRepair(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"undisposed removal", "authorized cancellation"} {
		t.Run(name, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t)
			work := nextChangeWork{head: apitest.TaskWorkflowHead, merge: apitest.MergeCommit, pull: apitest.SettlementPull}
			openNextChangePulls(t, f, work)
			const original = ":::plan_task{#join}\nJoin the change.\n:::\n\n:::plan_task{#review}\nReview the change.\n:::\n"
			current := []map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("review")}
			document := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", original)
			plan := uuid.NewString()
			selectPlan := func(version int, tasks []map[string]any, cancellations []report.PlanTaskCancellation, archives []workflowstore.TaskArchive) *httptest.ResponseRecorder {
				t.Helper()
				testserver.AwaitSettled(t, f.Database, document.ID)
				return f.Call(t, http.MethodPut, "/plans/"+plan, f.Daemon, map[string]any{
					"source": "owner", "generation": 1, "artifact_id": document.ID, "version": version,
					"tasks": tasks, "cancellations": cancellations, "archives": archives,
				})
			}
			apitest.WantStatus(t, "select the original work", selectPlan(1, current, nil, nil), http.StatusOK)
			launch := func(task, session string) (string, string, testserver.TourCaller) {
				t.Helper()
				attempt := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), task))
				worker := f.Worker(t, session)
				return attempt, work.confirm(t, f, attempt, worker, work.head), worker
			}
			producer, binding, joiner := launch("join", "session-defect-joiner")
			f.ReportFor(t, producer, binding, joiner, work.published("Published the joined work"))
			review, reviewBinding, reviewer := launch("review", "session-defect-reviewer")
			work.merged(t, f)
			beforeDefect := f.Workflow(t)
			if !apitest.TaskAttemptIn(t, beforeDefect, producer).Delivered || len(beforeDefect.Defects) != 0 {
				t.Fatal("the joined work must be delivered without a defect before the report")
			}
			failed := f.ReportReview(t, review, reviewBinding, reviewer, "fail")
			testserver.CloseReportedTask(t, f, url.PathEscape(apitest.TaskSlotIn(t, beforeDefect, "review").Key), review)
			defect := report.TaskDefect{Attempt: producer, Receipt: failed.ID}
			opened := f.Workflow(t)
			if !slices.Equal(opened.Defects, []report.TaskDefect{defect}) {
				t.Fatalf("want one defect recorded through the report route, got %+v", opened.Defects)
			}
			for _, slot := range opened.Tasks {
				if !slices.ContainsFunc(beforeDefect.Tasks, func(before workflowstore.TaskSlot) bool { return slot.Key == before.Key }) {
					t.Fatalf("recording the defect added task %s without a plan selection", slot.Key)
				}
			}
			t.Logf("defect %s opened on delivered attempt %s; no task was added by the report", failed.ID, producer)

			repairPlan := original + "\n:::plan_task{#repair fixes_defect=\"" + failed.ID + "\"}\nRepair the defect.\n:::\n\n" +
				":::plan_task{#repair-review}\nReview the repair.\n:::\n"
			uploaded := apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "plan.md", repairPlan)
			if uploaded.Artifact.ID != document.ID || uploaded.Version.Number != 2 {
				t.Fatalf("want the same plan at version 2, got %s version %d", uploaded.Artifact.ID, uploaded.Version.Number)
			}
			changed := append(slices.Clone(current),
				map[string]any{"id": "repair", "role": "implementer", "merges": false},
				map[string]any{"id": "repair-review", "role": "reviewer", "attests": []string{"repair"}})
			apitest.WantStatus(t, "select the architect's defect repair", selectPlan(2, changed, nil, nil), http.StatusOK)
			fix := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "repair"))
			fixer := f.Worker(t, "session-running-defect-repair")
			fixBinding := f.ConfirmRevision(t, fix, fixer, work.merge)
			before := f.Workflow(t)
			requireNextChangeRunKept(t, before, "repair", fix, false)
			repairSlot := apitest.TaskSlotIn(t, before, "repair")
			readLaunch := func() *httptest.ResponseRecorder {
				t.Helper()
				request := f.RequestFor(t, http.MethodGet, "/runs/"+fix+"/launches/1?task="+url.QueryEscape(repairSlot.Key), f.Daemon, nil)
				request.Header.Set("X-Dispatch-Task-Team", f.Team)
				request.Header.Set("X-Dispatch-Task-Session", fixer.Token)
				request.Header.Set("X-Dispatch-Task-Binding", fixBinding)
				return f.Serve(request)
			}
			apitest.WantStatus(t, "read the original confirmed repair launch", readLaunch(), http.StatusOK)

			uploaded = apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "plan.md",
				strings.Replace(original, "Review the change.", "Review the delivered change.", 1))
			if uploaded.Artifact.ID != document.ID || uploaded.Version.Number != 3 {
				t.Fatalf("want the edit omitting the repair at version 3, got %s version %d", uploaded.Artifact.ID, uploaded.Version.Number)
			}
			const cancelReason = "Stop the repair and keep its pushed revision."
			if name == "authorized cancellation" {
				tag := "legion-cancelled/repair/" + apitest.LifecycleNextHead
				reads := serveTaskArchiveTag(t, f.TaskWorkflowRig, apitest.SettlementRepo, tag, apitest.LifecycleNextHead)
				archive := workflowstore.TaskArchive{Task: repairSlot.Key, Repository: apitest.SettlementRepo, Tag: tag, Commit: apitest.LifecycleNextHead}
				apitest.WantStatus(t, "cancel the repair with its reason and verified archive", selectPlan(3, current,
					[]report.PlanTaskCancellation{{Task: "repair", Reason: cancelReason}}, []workflowstore.TaskArchive{archive}), http.StatusOK)
				after := f.Workflow(t)
				slot := apitest.TaskSlotIn(t, after, "repair")
				if !slot.Cancelled || slot.CancelReason == nil || *slot.CancelReason != cancelReason || slot.Attempt != fix ||
					slot.Archive == nil || *slot.Archive != archive || reads.Load() == 0 || apitest.TaskAttemptIn(t, after, fix).Current {
					t.Fatalf("the explicit cancellation must retain the exact cancelled writer and archive: %+v", slot)
				}
				t.Logf("authorized cancellation selected version 3, with original attempt %s and verified archive %s", fix, archive.Commit)
				return
			}
			answer := selectPlan(3, current, nil, nil)
			after := f.Workflow(t)
			selected, err := workflowstore.NewestPlan(t.Context(), f.Database.Pool, f.Issue.Key)
			if err != nil || selected == nil || selected.Document == nil {
				t.Fatalf("no selected plan to compare after the edit: %+v, %v", selected, err)
			}
			slot := apitest.TaskSlotIn(t, after, "repair")
			kept := apitest.TaskAttemptIn(t, after, fix)
			afterLaunch := kept.LatestLaunch()
			launchLive := afterLaunch != nil && !afterLaunch.Retired && afterLaunch.EndedAt == nil && afterLaunch.ScopeEndedAt == nil
			launchRead := readLaunch()
			continued := selected.Document.Version == 2 && !slot.Cancelled && kept.Current && launchLive && launchRead.Code == http.StatusOK
			t.Logf("ordinary omission: HTTP %d, selected version %d, repair %s attempt %s cancelled=%t current=%t launch-live=%t launch-read=%d",
				answer.Code, selected.Document.Version, slot.Key, fix, slot.Cancelled, kept.Current, launchLive, launchRead.Code)
			if !continued || answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), "repair") {
				t.Fatalf("an undisposed omission must name the refused repair and keep its writer: HTTP %d %s", answer.Code, answer.Body)
			}
			apitest.RequireRefused(t, answer, http.StatusBadRequest, apicode.PlanInput.Name())
			requireNextChangeRunKept(t, after, "repair", fix, false)
			receipt := f.ReportFor(t, fix, fixBinding, fixer, report.Facts{
				Summary: "The same writer completed the repair", Commit: apitest.LifecycleNextHead, Body: "{}",
			})
			t.Logf("retained writer completed through its original launch with receipt %s", receipt.ID)
		})
	}
}

type nextChangeWork struct {
	head, merge string
	pull        int
}

func openNextChangePulls(t *testing.T, f testserver.TaskSettlementFixture, pulls ...nextChangeWork) {
	t.Helper()
	apitest.SeedExec(t, f.Database, "the protected default branch", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now()) on conflict (repo) do nothing`, apitest.SettlementRepo, strings.Repeat("b", 40))
	for _, pull := range pulls {
		f.ServeTaskPullIdentity(apitest.SettlementRepo, pull.pull)
		apitest.WriteHead(t, f.Database, apitest.SettlementRepo, pull.pull, pull.head, "open", f.Issue.Key)
		apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, pull.pull)
	}
	apitest.SeedExec(t, f.Database, "the pulls' complete issue attribution",
		`update pull_request_heads set attribution_complete = true where repo = $1 and issue_key = $2`, apitest.SettlementRepo, f.Issue.Key)
}

func (w nextChangeWork) launch(t *testing.T, f testserver.TaskSettlementFixture, task, session string) (string, string, testserver.TourCaller) {
	t.Helper()
	attempt := f.Take(t, task, f.Team)
	worker := f.Worker(t, session)
	return attempt, w.confirm(t, f, attempt, worker, w.head), worker
}

func (w nextChangeWork) confirm(t *testing.T, f testserver.TaskSettlementFixture, attempt string, worker testserver.TourCaller, revision string) string {
	t.Helper()
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the attempt at its pull request", f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
		"team_run": f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
		"repository": apitest.SettlementRepo, "pull_request": w.pull, "revision": revision, "readiness_revision": f.LaunchRevision(t, attempt),
	}), http.StatusOK)
	return binding
}

func (w nextChangeWork) published(summary string) report.Facts {
	return report.Facts{Summary: summary, Commit: w.head, Body: "{}", PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: w.pull}}
}

func (w nextChangeWork) merged(t *testing.T, f testserver.TaskSettlementFixture) {
	t.Helper()
	now := time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: apitest.SettlementRepo, Number: w.pull, HeadSHA: w.head, HeadRef: "legion/" + f.Issue.Key, BaseRef: "main", IssueKey: &f.Issue.Key,
		AttributionSource: "branch", AttributionComplete: true, State: "merged", MergeCommitSHA: w.merge, MergedAt: &now, EventAt: &now, CheckedAt: &now,
		VerifiedHeadRepository: apitest.SettlementRepo,
	})); err != nil {
		t.Fatal(err)
	}
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, w.pull)
}

func nextChangeMergerOf(t *testing.T, w workflowstore.TaskWorkflow, task string) workflowstore.TaskSlot {
	t.Helper()
	key := apitest.TaskSlotIn(t, w, task).Key
	for _, slot := range w.Tasks {
		if slot.Role == "merger" && slot.Serves != nil && *slot.Serves == key {
			return slot
		}
	}
	t.Fatalf("the workflow holds no merge task of %s: %+v", task, w.Tasks)
	return workflowstore.TaskSlot{}
}

func requireNextChangeHeld(t *testing.T, w workflowstore.TaskWorkflow, stage string, next ...string) {
	t.Helper()
	for _, id := range next {
		if slot := apitest.TaskSlotIn(t, w, id); slot.Ready || slot.LaunchReady || slot.Attempt != "" {
			t.Fatalf("%s the next change's %s is ready %t, launch-ready %t, attempt %q; want it held until every current task is done (R22)",
				stage, id, slot.Ready, slot.LaunchReady, slot.Attempt)
		}
	}
}

func requireNextChangeRunKept(t *testing.T, w workflowstore.TaskWorkflow, task, attempt string, reported bool) {
	t.Helper()
	slot, kept := apitest.TaskSlotIn(t, w, task), apitest.TaskAttemptIn(t, w, attempt)
	runs := 0
	for _, a := range w.Attempts {
		if a.TaskKey == slot.Key {
			runs++
		}
	}
	if slot.Attempt != attempt || runs != 1 || !kept.Current || kept.Previous != "" || len(kept.Launches) != 1 ||
		kept.Launches[0].Retired || kept.Launches[0].EndedAt != nil || (kept.Report != nil) != reported {
		t.Fatalf("%s's attempt %s did not go on as the one run of its task (report taken %t): slot %+v, attempt %+v, %d attempts",
			task, attempt, reported, slot, kept, runs)
	}
}

func requireNextChangeWithdrawn(t *testing.T, w workflowstore.TaskWorkflow, stage, reason string) {
	t.Helper()
	slot := apitest.TaskSlotIn(t, w, "x")
	if !slot.Cancelled || slot.CancelReason == nil || *slot.CancelReason != reason || slot.Ready || slot.LaunchReady || slot.Attempt != "" {
		t.Fatalf("%s the withdrawn fix x holds cancelled %t, reason %v, ready %t, attempt %q; want it cancelled with the reason %q and not ready",
			stage, slot.Cancelled, slot.CancelReason, slot.Ready, slot.Attempt, reason)
	}
}

func requireNoOpenDefect(t *testing.T, closing testserver.CloseRig, stage string) {
	t.Helper()
	state := closing.CloseState(t, closing.Daemon)
	if slices.ContainsFunc(state.Blockers, func(blocker issuekit.IssueCloseBlockerForTest) bool {
		return blocker.Rule == apicode.CloseDefectOpen.Name()
	}) {
		t.Fatalf("%s close still holds a defect open: %+v", stage, state.Blockers)
	}
}

func TestDefectRemedyCannotBeTakenDuringOutsideTaskRelease(t *testing.T) {
	t.Parallel()
	f, defect := newRemedyCustodyFixture(t)
	plan := selectRemedyCustodyPlan(t, f, defect, 2, map[string]any{"id": "b", "role": "reviewer"})
	outside, team := testserver.ActiveTaskTeam(t, f.RouteTour)
	read := func() workflowstore.TaskWorkflow {
		t.Helper()
		return readRemedyCustodyWorkflow(t, f, outside.Daemon, plan, defect)
	}
	initial := read()
	b := apitest.TaskSlotIn(t, initial, "b")
	if !b.Ready || b.Attempt != "" || b.ReadinessRevision < 1 || team == f.Team || outside.Issue.Key == f.Issue.Key {
		t.Fatalf("fixture needs an untaken current task and a distinct executing team: B=%+v issue=%s team=%s", b, outside.Issue.Key, team)
	}
	grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "the outside team takes B in the source workflow",
		f.Call(t, http.MethodPost, "/tasks/b/take", outside.Daemon,
			apitest.OutsideTaskTakeBody(outside.Issue.Key, team, b.ReadinessRevision, apitest.SettlementRepo, "reviewer")), http.StatusOK))
	if grant.Task != "default/b" || grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("outside take did not commit B's grant: %+v", grant)
	}
	worker := outside.Worker(t, "session-remedy-outside-b")
	binding := report.Binding{TeamRun: team, Session: worker.Token, BindingID: uuid.NewString(),
		Repository: apitest.SettlementRepo, Revision: apitest.TaskWorkflowHead, ReadinessRevision: f.LaunchRevision(t, grant.Attempt)}
	apitest.WantStatus(t, "confirm launch 1 for the outside team's B", f.Call(t, http.MethodPut,
		"/runs/"+grant.Attempt+"/launches/1"+apitest.DurableReportBind, outside.Daemon, binding), http.StatusOK)
	beforeClose := read()
	if held := apitest.TaskSlotIn(t, beforeClose, "b"); held.Attempt != grant.Attempt || !held.LaunchReady || held.ClosedAt != nil {
		t.Fatalf("B must be held and launch-ready before release-close: %+v", held)
	}
	if x := apitest.TaskSlotIn(t, beforeClose, "x"); x.Ready || x.LaunchReady || x.Attempt != "" {
		t.Fatalf("the confirmed unfinished B must hold X before release-close: %+v", x)
	}

	release := report.TaskCloseInput{TeamRun: team, Attempt: grant.Attempt, ReleaseID: uuid.NewString()}
	closed := apitest.DecodeBody[report.TaskRelease](t, apitest.WantStatus(t, "commit B's release-close", f.Call(t, http.MethodPost,
		"/tasks/b/release/close", outside.Daemon, release), http.StatusOK))
	if closed.Task != grant.Task || closed.ReleaseID != release.ReleaseID || closed.ClosedAt == nil ||
		!closed.ScopeEndCensus || len(closed.RetiredWithoutEnd) != 0 ||
		!slices.Equal(closed.Launches, []report.LaunchEnd{{Attempt: grant.Attempt, Number: 1}}) {
		t.Fatalf("release-close did not commit B's exact release and launch census: %+v", closed)
	}
	gap := read()
	b = apitest.TaskSlotIn(t, gap, "b")
	held := apitest.TaskAttemptIn(t, gap, grant.Attempt)
	launch := held.LatestLaunch()
	wantPlacement := report.Placement{Workspace: "issue", PlaceKey: f.Issue.Key, Repository: apitest.SettlementRepo, Revision: apitest.TaskWorkflowHead}
	if gap.Revision <= beforeClose.Revision || b.Key != grant.Task || b.Attempt != grant.Attempt || b.TeamRun != team ||
		b.ReleaseID != release.ReleaseID || b.ClosedAt == nil || !b.ClosedAt.Equal(*closed.ClosedAt) ||
		b.Cancelled || b.LaunchReady || held.Current || held.Report != nil || held.PassStands || held.Delivered ||
		held.PlanID != plan || held.TeamIssue != outside.Issue.Key || held.TeamProject != core.LegionProjectOfForTest(outside.Issue.Key) ||
		held.TeamRun != team || held.TaskKey != grant.Task || len(held.Launches) != 1 || launch == nil ||
		launch.Number != 1 || launch.Session != worker.Token || launch.BindingID != binding.BindingID ||
		launch.ReadinessRevision != binding.ReadinessRevision || launch.Retired || launch.EndedAt != nil || launch.ScopeEndedAt != nil ||
		launch.ReportWriteRoute != report.DurableWriteRoute || launch.Placement == nil || *launch.Placement != wantPlacement {
		t.Fatalf("release-close must leave the original outside custody and launch scope pending: slot=%+v attempt=%+v launch=%+v",
			b, held, launch)
	}
	x := apitest.TaskSlotIn(t, gap, "x")
	if x.Key != "default/x" || x.ReadinessRevision < 1 || x.ClosedAt != nil || x.Cancelled {
		t.Fatalf("X must be an open, selected remedy in the release gap: %+v", x)
	}
	if x.Ready || x.LaunchReady || x.Attempt != "" {
		t.Errorf("X escaped while B's release is closed and its launch has no end proof: %+v", x)
	}
	request := uuid.NewString()
	take := f.Call(t, http.MethodPost, "/tasks/x/take", f.Daemon, apitest.TakeTaskBody(f.Team, request, x.ReadinessRevision))
	apitest.RequireRefused(t, take, http.StatusConflict, "RUN_REPORT_CONFLICT")
	after := read()
	if got := apitest.TaskSlotIn(t, after, "x"); got.Attempt != "" || after.Revision != gap.Revision {
		t.Errorf("the take during B's release committed custody or changed the workflow revision: X=%+v before=%d after=%d",
			got, gap.Revision, after.Revision)
	}
	if rows := apitest.CountRows(t, f.Database, `select count(*) from workflow_task_take_requests where issue_key = $1 and request_id = $2`,
		f.Issue.Key, request); rows != 0 {
		t.Errorf("the refused take committed %d request rows for X", rows)
	}
}

func TestDefectRemedyCannotConfirmAfterAddingUnfinishedTask(t *testing.T) {
	t.Parallel()
	f, defect := newRemedyCustodyFixture(t)
	originalPlan := selectRemedyCustodyPlan(t, f, defect, 2)
	read := func(plan string) workflowstore.TaskWorkflow {
		t.Helper()
		return readRemedyCustodyWorkflow(t, f, f.Daemon, plan, defect)
	}
	before := read(originalPlan)
	x := apitest.TaskSlotIn(t, before, "x")
	if x.Key != "default/x" || !x.Ready || x.Attempt != "" || x.ReadinessRevision < 1 {
		t.Fatalf("X must be ready to take before B is added: %+v", x)
	}
	grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take X before adding B", f.Call(t, http.MethodPost,
		"/tasks/x/take", f.Daemon, apitest.TakeTaskBody(f.Team, uuid.NewString(), x.ReadinessRevision)), http.StatusOK))
	if grant.Task != x.Key || grant.Attempt == "" || grant.TeamRun != f.Team {
		t.Fatalf("take returned the wrong grant for X: %+v", grant)
	}
	taken := read(originalPlan)
	original := apitest.TaskAttemptIn(t, taken, grant.Attempt)
	if !apitest.TaskSlotIn(t, taken, "x").LaunchReady || !original.Current || original.PlanID != originalPlan ||
		original.TaskKey != grant.Task || original.TeamRun != f.Team || original.TeamProject != core.LegionProjectOfForTest(f.Issue.Key) ||
		original.Definition.FixesDefect != defect.Receipt || len(original.Inputs) != 0 || len(original.Launches) != 0 {
		t.Fatalf("X must hold its original launch-ready grant with no launch: %+v", original)
	}

	changedPlan := selectRemedyCustodyPlan(t, f, defect, 3, map[string]any{"id": "b", "role": "reviewer"})
	changed := read(changedPlan)
	b := apitest.TaskSlotIn(t, changed, "b")
	x = apitest.TaskSlotIn(t, changed, "x")
	if b.Key != "default/b" || !b.Ready || b.Attempt != "" || b.ClosedAt != nil || b.Cancelled ||
		x.Key != grant.Task || x.Attempt != grant.Attempt || x.TeamRun != grant.TeamRun || x.ReadinessRevision < 1 ||
		x.ClosedAt != nil || x.Cancelled || x.ReleaseRequired {
		t.Fatalf("the plan must add unfinished B and retain X's original custody: B=%+v X=%+v", b, x)
	}
	if x.LaunchReady {
		t.Errorf("X remained launch-ready after the selected plan added unfinished B: %+v", x)
	}
	worker := f.Worker(t, "session-remedy-x")
	binding := report.Binding{TeamRun: f.Team, Session: worker.Token, BindingID: uuid.NewString(),
		Repository: apitest.SettlementRepo, Revision: apitest.TaskWorkflowHead, ReadinessRevision: x.ReadinessRevision}
	path := "/runs/" + grant.Attempt + "/launches/1" + apitest.DurableReportBind
	confirm := f.Call(t, http.MethodPut, path, f.Daemon, binding)
	apitest.RequireRefused(t, confirm, http.StatusConflict, "RUN_REPORT_CONFLICT")
	after := read(changedPlan)
	kept := apitest.TaskAttemptIn(t, after, grant.Attempt)
	if !kept.Current || kept.PlanID != originalPlan || kept.TaskKey != grant.Task || kept.TeamRun != grant.TeamRun ||
		kept.TeamProject != original.TeamProject || kept.TeamIssue != original.TeamIssue ||
		kept.Definition.FixesDefect != defect.Receipt || len(kept.Inputs) != 0 || kept.Report != nil || len(kept.Launches) != 0 ||
		apitest.TaskSlotIn(t, after, "x").Attempt != grant.Attempt || after.Revision != changed.Revision {
		t.Errorf("the refused launch changed X's saved grant, wrote a launch or advanced the workflow: %+v", kept)
	}
	if t.Failed() {
		return
	}

	controlPlan := selectRemedyCustodyPlan(t, f, defect, 4)
	unblocked := apitest.TaskSlotIn(t, read(controlPlan), "x")
	if unblocked.Attempt != grant.Attempt || !unblocked.LaunchReady {
		t.Fatalf("removing unfinished B must allow the same X to launch: %+v", unblocked)
	}
	binding.ReadinessRevision = unblocked.ReadinessRevision
	accepted := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the same X launch after removing B",
		f.Call(t, http.MethodPut, path, f.Daemon, binding), http.StatusOK))
	wantPlacement := report.Placement{Workspace: "issue", PlaceKey: f.Issue.Key, Repository: apitest.SettlementRepo, Revision: apitest.TaskWorkflowHead}
	if accepted.Placement == nil || *accepted.Placement != wantPlacement || accepted.ReportWriteRoute != report.DurableWriteRoute {
		t.Fatalf("positive control did not confirm X's original scope: %+v", accepted)
	}
	launched := apitest.TaskAttemptIn(t, read(controlPlan), grant.Attempt)
	launch := launched.LatestLaunch()
	if len(launched.Launches) != 1 || launch == nil || launch.Number != 1 || launch.Session != worker.Token ||
		launch.ReadinessRevision != binding.ReadinessRevision || launch.Placement == nil || *launch.Placement != wantPlacement {
		t.Fatalf("positive control did not commit the exact launch for X: %+v", launched)
	}
}

func newRemedyCustodyFixture(t *testing.T) (testserver.TaskSettlementFixture, report.TaskDefect) {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"))
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	join := f.Take(t, "join", f.Team)
	joiner := f.Worker(t, "session-remedy-joiner")
	work := f.ReportFor(t, join, f.ConfirmAt(t, join, joiner, apitest.TaskWorkflowHead), joiner, report.Facts{
		Summary: "Joined the delivered work", Verdict: "pass", Commit: apitest.TaskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})
	review := f.Take(t, "review", f.Team)
	reviewer := f.Worker(t, "session-remedy-reviewer")
	binding := f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead)
	testserver.RecordHistoricalDefectTestDelivery(t, f, apitest.TaskWorkflowHead)
	before := f.Workflow(t)
	apitest.RequireNativeMergeKept(t, "before the review", before, join, work.ID)
	if !work.ForLaunch(f.Issue.Key, join, 1, joiner.Token) || len(before.Defects) != 0 ||
		!slices.Equal(apitest.TaskAttemptIn(t, before, review).Inputs, []report.AttemptInput{{Attempt: join, Attests: true}}) {
		t.Fatalf("fixture needs A's exact delivered report and a reviewer attesting only A: report=%+v workflow=%+v", work, before)
	}
	failure := report.Facts{Summary: "Review found a defect in delivered A", Verdict: "fail", Commit: apitest.TaskWorkflowHead,
		Body: "{}", FailedTasks: []string{"join"}}
	receipt := f.ReportFor(t, review, binding, reviewer, failure)
	defect := report.TaskDefect{Attempt: join, Receipt: receipt.ID}
	after := f.Workflow(t)
	apitest.RequireNativeMergeKept(t, "after the review", after, join, work.ID)
	reviewed := apitest.TaskAttemptIn(t, after, review)
	if !receipt.ForLaunch(f.Issue.Key, review, 1, reviewer.Token) || !receipt.Facts.SameAs(failure) ||
		!slices.Equal(after.Defects, []report.TaskDefect{defect}) || !reviewed.PassStands ||
		reviewed.Report == nil || reviewed.Report.ID != receipt.ID {
		t.Fatalf("fixture needs the exact persisted defect on A and a finished review: receipt=%+v attempt=%+v defects=%+v",
			receipt, reviewed, after.Defects)
	}
	return f, defect
}

func selectRemedyCustodyPlan(t *testing.T, f testserver.TaskSettlementFixture, defect report.TaskDefect, generation int, other ...map[string]any) string {
	t.Helper()
	id := uuid.NewString()
	tasks := []map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("review"), {"id": "x", "role": "reviewer", "fixes_defect": defect.Receipt}}
	apitest.WantStatus(t, "select the remedy plan", f.Call(t, http.MethodPut, "/plans/"+id, f.Daemon, map[string]any{
		"source": "default", "generation": generation, "tasks": append(tasks, other...),
	}), http.StatusOK)
	return id
}

func readRemedyCustodyWorkflow(t *testing.T, f testserver.TaskSettlementFixture, caller testserver.TourCaller, plan string, defect report.TaskDefect) workflowstore.TaskWorkflow {
	t.Helper()
	view := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the original issue's workflow",
		f.Call(t, http.MethodGet, "/workflow", caller, nil), http.StatusOK))
	if view.TaskWorkflow == nil || view.TaskWorkflow.Issue != f.Issue.Key || view.Plan == nil || view.Plan.ID != plan ||
		!slices.ContainsFunc(view.Plan.Tasks, func(task report.PlanTask) bool { return task.ID == "x" && task.FixesDefect == defect.Receipt }) ||
		!slices.Equal(view.Defects, []report.TaskDefect{defect}) || !apitest.TaskAttemptIn(t, *view.TaskWorkflow, defect.Attempt).Delivered {
		t.Fatalf("workflow must select plan %s for the original issue %s with X fixing A's persisted defect %+v: %+v",
			plan, f.Issue.Key, defect, view)
	}
	return *view.TaskWorkflow
}

func TestPlanCannotRemoveARepairBeforeItsClosedReleaseEndsTheLaunch(t *testing.T) {
	t.Parallel()
	f, defect := newRemedyCustodyFixture(t)
	kept := []map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("review")}
	withRepair := append(slices.Clone(kept),
		map[string]any{"id": "repair", "role": "implementer", "merges": false, "fixes_defect": defect.Receipt},
		map[string]any{"id": "repair-check", "role": "reviewer", "attests": []string{"repair"}})
	selectPlan := func(id string, tasks []map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return f.Call(t, http.MethodPut, "/plans/"+id, f.Daemon, map[string]any{
			"source": "default", "generation": 2, "tasks": tasks,
		})
	}
	selected, replacement := uuid.NewString(), uuid.NewString()
	apitest.WantStatus(t, "select the plan with its defect repair", selectPlan(selected, withRepair), http.StatusOK)
	slot := apitest.TaskSlotIn(t, f.Workflow(t), "repair")
	attempt := testserver.TakeGeneratedRolesTask(t, f, slot)
	worker := f.Worker(t, "session-repair-awaiting-release")
	binding := f.ConfirmRevision(t, attempt, worker, apitest.MergeCommit)
	release := report.TaskCloseInput{TeamRun: f.Team, Attempt: attempt, ReleaseID: uuid.NewString()}
	apitest.WantStatus(t, "close custody but do not end the repair launch", f.Call(t, http.MethodPost,
		"/tasks/"+url.PathEscape(slot.Key)+"/release/close", f.Daemon, release), http.StatusOK)
	requireReleaseHeld := func() {
		t.Helper()
		workflow, plan := f.WorkflowWithPlan(t)
		current := apitest.TaskSlotIn(t, workflow, "repair")
		held := apitest.TaskAttemptIn(t, workflow, attempt)
		launch := held.LatestLaunch()
		if plan != selected || current.Attempt != attempt || current.ReleaseID != release.ReleaseID || current.ClosedAt == nil ||
			current.Cancelled || held.Current || held.Report != nil || launch == nil || launch.Number != 1 || launch.Session != worker.Token ||
			launch.Retired || launch.EndedAt != nil || launch.ScopeEndedAt != nil || !slices.Equal(workflow.Defects, []report.TaskDefect{defect}) {
			t.Fatalf("the selected plan must keep the exact release and unended repair: plan %s, slot %+v, attempt %+v", plan, current, held)
		}
	}
	requireReleaseHeld()
	apitest.RequireRefused(t, selectPlan(replacement, kept), http.StatusBadRequest, apicode.PlanInput.Name(), "repair")
	requireReleaseHeld()

	apitest.WantStatus(t, "record the original launch's execution end", f.Call(t, http.MethodPut,
		"/runs/"+attempt+"/launches/1/execution", f.Daemon, report.LaunchExecution{
			TeamRun: f.Team, BindingID: binding, EndedAt: new(time.Now().UTC()),
		}), http.StatusOK)
	apitest.WantStatus(t, "remove the repair after its execution ends without a report", selectPlan(replacement, kept), http.StatusOK)
	workflow, plan := f.WorkflowWithPlan(t)
	if removed := apitest.TaskSlotIn(t, workflow, "repair"); plan != replacement || !removed.Cancelled || removed.CancelReason != nil {
		t.Fatalf("the plan must remove only the ended repair without recording a cancellation reason: plan %s, slot %+v", plan, removed)
	}
}

func TestPlanCannotEditAwayARetriedDefectRepair(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		outside, cancel bool
	}{
		{name: "local execution end"},
		{name: "outside scope end", outside: true},
		{name: "local cancellation and replay", cancel: true},
		{name: "outside cancellation and replay", outside: true, cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireRetriedDefectRepairDisposition(t, tc.outside, tc.cancel)
		})
	}
}

func requireRetriedDefectRepairDisposition(t *testing.T, outside, cancel bool) {
	t.Helper()
	f, defect := newRemedyCustodyFixture(t)
	selectRemedyCustodyPlan(t, f, defect, 2)
	kept := []map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("review")}
	selectPlan := func(id string, tasks []map[string]any, cancellations ...report.PlanTaskCancellation) *httptest.ResponseRecorder {
		t.Helper()
		return f.Call(t, http.MethodPut, "/plans/"+id, f.Daemon, map[string]any{
			"source": "default", "generation": 2, "tasks": tasks, "cancellations": cancellations,
		})
	}
	daemon, team, architect := f.Daemon, f.Team, ""
	const session = "session-retried-remedy"
	var worker testserver.TourCaller
	var take any
	if outside {
		taker, outsideTeam := testserver.ActiveTaskTeam(t, f.RouteTour)
		daemon, team, architect = taker.Daemon, outsideTeam, "session-architect"
		worker = taker.Worker(t, session)
		take = apitest.OutsideTaskTakeBody(taker.Issue.Key, team, f.Revision(t, "x"), apitest.SettlementRepo, "reviewer")
	} else {
		worker = f.Worker(t, session)
		take = apitest.TakeTaskBody(team, uuid.NewString(), f.Revision(t, "x"))
	}
	grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take the standalone reviewer remedy",
		f.Call(t, http.MethodPost, "/tasks/x/take", daemon, take), http.StatusOK))
	binding := uuid.NewString()
	launchPath := "/runs/" + grant.Attempt + "/launches/1"
	apitest.WantStatus(t, "confirm the original remedy", f.Call(t, http.MethodPut, launchPath+apitest.DurableReportBind,
		daemon, report.Binding{TeamRun: team, Session: worker.Token, BindingID: binding, Repository: apitest.SettlementRepo,
			Revision: apitest.TaskWorkflowHead, ReadinessRevision: f.LaunchRevision(t, grant.Attempt)}), http.StatusOK)
	failed := f.ReportFor(t, grant.Attempt, binding, worker,
		report.Facts{Summary: "The remedy needs another review", Body: "{}", Commit: apitest.TaskWorkflowHead, Verdict: "fail"})

	untagged := uuid.NewString()
	apitest.WantStatus(t, "keep the remedy under the same key without its marker", selectPlan(untagged,
		append(slices.Clone(kept), map[string]any{"id": "x", "role": "reviewer"})), http.StatusOK)
	read := func() workflowstore.TaskWorkflow {
		t.Helper()
		view := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the selected untagged plan",
			f.Call(t, http.MethodGet, "/workflow", f.Daemon, nil), http.StatusOK))
		if view.TaskWorkflow == nil || view.Plan == nil || view.Plan.ID != untagged ||
			!slices.ContainsFunc(view.Plan.Tasks, func(task report.PlanTask) bool { return task.ID == "x" && task.FixesDefect == "" }) ||
			!slices.Equal(view.Defects, []report.TaskDefect{defect}) {
			t.Fatalf("want the untagged task and the original persisted defect: plan %+v, defects %+v", view.Plan, view.Defects)
		}
		return *view.TaskWorkflow
	}
	if slot := apitest.TaskSlotIn(t, read(), "x"); slot.Key != grant.Task || slot.Attempt != grant.Attempt {
		t.Fatalf("the marker edit must keep the original task and exact attempt: %+v", slot)
	}
	retry := f.TaskWorkflowRig.TakeReturnedAs(t, daemon, "x", architect, failed, []string{failed.ID})
	if outside {
		requireOutsideCustodyPredecessor(t, f.TaskWorkflowRig, retry, grant.Attempt)
	}
	release := report.TaskCloseInput{TeamRun: team, Attempt: retry, ReleaseID: uuid.NewString()}
	closed := apitest.DecodeBody[report.TaskRelease](t, apitest.WantStatus(t, "close the replacement before the original worker ends", f.Call(t, http.MethodPost,
		"/tasks/"+url.PathEscape(grant.Task)+"/release/close", daemon, release), http.StatusOK))
	if closed.ClosedAt == nil || closed.ReleaseID != release.ReleaseID || len(closed.RetiredWithoutEnd) != 0 ||
		!slices.Equal(closed.Launches, []report.LaunchEnd{{Attempt: grant.Attempt, Number: 1}}) {
		t.Fatalf("Close must keep the original nonretired launch in its census: %+v", closed)
	}
	before := read()
	original := apitest.TaskAttemptIn(t, before, grant.Attempt)
	replacement := apitest.TaskAttemptIn(t, before, retry)
	launch := original.LatestLaunch()
	if original.Definition.FixesDefect != defect.Receipt || replacement.Definition.FixesDefect != "" || replacement.Previous != original.ID ||
		replacement.Current || replacement.Report != nil || len(replacement.Launches) != 0 ||
		launch == nil || launch.Session != worker.Token || launch.Retired || launch.EndedAt != nil || launch.ScopeEndedAt != nil {
		t.Fatalf("want the untagged, closed retry and its still-running predecessor with the frozen marker: retry %+v, original %+v", replacement, original)
	}
	edited := uuid.NewString()
	apitest.RequireRefused(t, selectPlan(edited, kept), http.StatusBadRequest, apicode.PlanInput.Name(), "running defect repair task x")
	after := read()
	held := apitest.TaskSlotIn(t, after, "x")
	if after.Revision != before.Revision || held.Attempt != retry || held.Cancelled || held.CancelReason != nil ||
		held.ClosedAt == nil || !held.ClosedAt.Equal(*closed.ClosedAt) || held.ReleaseID != release.ReleaseID {
		t.Fatalf("the refused edit changed the closed grant: %+v", held)
	}
	t.Log("ordinary omission: HTTP 400 with the untagged plan and closed retry unchanged")
	if cancel {
		const reason = "Stop the original repair because the plan no longer needs it."
		const message = "Task `x` was cancelled. Reason: " + reason
		requireNotice := func(want int) string {
			t.Helper()
			var id string
			var total, exact int
			if err := f.Database.Pool.QueryRow(t.Context(), `
				select coalesce(min(m.id::text), ''), count(*), count(*) filter (
					where m.issue_key is null and m.target = 'session:' || $2 and i.target = m.target
					  and i.addressee = $2 and d.delivery = 'aside' and i.delivery = 'aside' and e.type = 'message.created'
					  and e.payload->>'id' = m.id::text and e.payload->>'target' = m.target)
				from messages m
				left join delivery_intents i on i.post_kind = 'message' and i.post_id = m.id
				left join message_deliveries d on d.message_id = m.id and d.attempt = i.attempt
				left join events e on e.id = i.event_id
				where m.body = $1`, message, worker.Token).Scan(&id, &total, &exact); err != nil {
				t.Fatal(err)
			}
			if total != want || exact != want {
				t.Fatalf("reason notices: %d total, %d for the original worker, want %d", total, exact, want)
			}
			return id
		}
		requireNotice(0)
		cancellation := report.PlanTaskCancellation{Task: "x", Reason: reason}
		first := apitest.WantStatus(t, "explicitly cancel the held repair", selectPlan(edited, kept, cancellation), http.StatusOK)
		messageID := requireNotice(1)
		replay := apitest.WantStatus(t, "replay the exact cancellation", selectPlan(edited, kept, cancellation), http.StatusOK)
		if replayID := requireNotice(1); replayID != messageID {
			t.Fatalf("the exact replay changed the original notice ID from %s to %s", messageID, replayID)
		}
		route := f.RequireMounted(t, http.MethodGet, "/messages/{id}")
		readNotice := func(caller testserver.TourCaller) *httptest.ResponseRecorder {
			t.Helper()
			return f.Serve(f.Request(t, route, testserver.TourRequest{
				Path: map[string]string{"id": messageID}, Query: url.Values{"session": {caller.Token}}, As: caller,
			}, ""))
		}
		notice := apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, "read the exact reason as the original worker", readNotice(worker), http.StatusOK))
		if notice.ID != messageID || notice.Target == nil || *notice.Target != "session:"+worker.Token || notice.Body != message {
			t.Fatalf("the original worker did not read its exact cancellation reason: %+v", notice)
		}
		unrelated := f.Worker(t, "session-unrelated-to-retried-remedy")
		if answer := readNotice(unrelated); answer.Code != http.StatusNotFound && answer.Code != http.StatusForbidden {
			t.Fatalf("the unrelated worker read a notice it did not receive: HTTP %d", answer.Code)
		}
		workflow, selected := f.WorkflowWithPlan(t)
		slot := apitest.TaskSlotIn(t, workflow, "x")
		if replay.Body.String() != first.Body.String() || selected != edited || !slot.Cancelled || slot.Attempt != retry ||
			slot.CancelReason == nil || *slot.CancelReason != reason {
			t.Fatalf("the replay changed the exact cancellation: plan %s, slot %+v, answer %s", selected, slot, replay.Body)
		}
		t.Log("after explicit cancellation and exact replay, only the original worker could read its one reason notice")
		return
	}

	endedAt := closed.ClosedAt.Add(time.Second)
	end := report.LaunchExecution{TeamRun: team, BindingID: binding, EndedAt: &endedAt}
	if outside {
		apitest.WantStatus(t, "record the outside execution timestamp without scope proof",
			f.Call(t, http.MethodPut, launchPath+"/execution", daemon, end), http.StatusOK)
		apitest.RequireRefused(t, selectPlan(edited, kept), http.StatusBadRequest, apicode.PlanInput.Name(), "running defect repair task x")
		end = stoppedOutsideExecution(team, binding, worker.Token, endedAt)
	}
	apitest.WantStatus(t, "end the exact predecessor, not the replacement",
		f.Call(t, http.MethodPut, launchPath+"/execution", daemon, end), http.StatusOK)
	apitest.WantStatus(t, "omit the repair after the original launch ends", selectPlan(edited, kept), http.StatusOK)
	workflow, selected := f.WorkflowWithPlan(t)
	if slot := apitest.TaskSlotIn(t, workflow, "x"); selected != edited || !slot.Cancelled || slot.CancelReason != nil {
		t.Fatalf("want the amended plan after exact launch end: plan %s, slot %+v", selected, slot)
	}
	t.Log("ordinary omission: HTTP 200 after the original launch's required end")
}

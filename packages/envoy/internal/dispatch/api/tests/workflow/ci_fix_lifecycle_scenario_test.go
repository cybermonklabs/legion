//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestCIFixLifecycleAcrossTimingsAndMerges follows one CI fix of implementation work through
// Dispatch in separate copies. The timing copies cross the review's verdict, whether the review
// reports before or after the fix, and whether the fix keeps the failed commit or reports a new
// one, with one checker still running when the fix reports; each reads the open round's members,
// every check's standing, the architect's acceptance and the number of returns from the stored
// workflow. A pending and then failed required job holds the delivery until the job passes. A second
// failed job during a fix joins that fix, a failed fix retries the implementation as an ordinary
// attempt, a plan version that drops the implementation during its fix is refused, and a failure
// reported for a replaced head launches no work. A merge of main is read through the stored
// results and the merge gate with the forward-merge setting on and off, and an ordinary commit
// after it needs a fresh result of every manual check.
func TestCIFixLifecycleAcrossTimingsAndMerges(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name        string
		verdict     string
		reviewFirst bool
		commit      string
	}{
		{"review_passes_before_fix_keeps_commit", "pass", true, apitest.TaskWorkflowHead},
		{"review_passes_before_fix_new_commit", "pass", true, apitest.LifecycleNextHead},
		{"review_passes_after_fix_keeps_commit", "pass", false, apitest.TaskWorkflowHead},
		{"review_passes_after_fix_new_commit", "pass", false, apitest.LifecycleNextHead},
		{"review_asks_changes_before_fix_keeps_commit", "fail", true, apitest.TaskWorkflowHead},
		{"review_asks_changes_before_fix_new_commit", "fail", true, apitest.LifecycleNextHead},
		{"review_asks_changes_after_fix_keeps_commit", "fail", false, apitest.TaskWorkflowHead},
		{"review_asks_changes_after_fix_new_commit", "fail", false, apitest.LifecycleNextHead},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			newHeldFixRound(t).run(t, c.verdict, c.reviewFirst, c.commit)
		})
	}
	t.Run("pending_then_failed_job_holds_the_delivery", func(t *testing.T) {
		t.Parallel()
		pendingThenFailedJob(t)
	})
	t.Run("failed_fix_retries_refused_removal_and_replaced_head", func(t *testing.T) {
		t.Parallel()
		failedFixLifecycle(t)
	})
	t.Run("merge_of_main_then_ordinary_commit", func(t *testing.T) {
		t.Parallel()
		mergeOfMainThenOrdinaryCommit(t)
	})
}

type heldFixRound struct {
	ciFixRound
	owner    testserver.TourCaller
	produced report.Receipt
	accept   string
	accepted report.Receipt
}

func newHeldFixRound(t *testing.T) heldFixRound {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}},
		map[string]any{"id": "accept", "role": "acceptance", "attests": []string{"work"}})
	h := heldFixRound{ciFixRound: ciFixRound{TaskSettlementFixture: f, checks: map[string]string{}, checkBindings: map[string]string{},
		checkers: map[string]testserver.TourCaller{}}}
	h.owner = f.Worker(t, "session-lifecycle-architect")
	apitest.WantStatus(t, "name the issue's architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: h.owner.Token}}}), http.StatusOK)
	h.work = f.Take(t, "work", f.Team)
	h.implementer = f.Worker(t, "session-lifecycle-implementer")
	h.produced = f.ReportFor(t, h.work, f.ConfirmAt(t, h.work, h.implementer, apitest.TaskWorkflowHead), h.implementer,
		report.Facts{Summary: "Implemented the change", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	h.accept = f.Take(t, "accept", f.Team)
	h.accepted = f.ReportFor(t, h.accept, f.ConfirmAt(t, h.accept, h.owner, apitest.TaskWorkflowHead), h.owner,
		report.Facts{Summary: "Accepted the change", Verdict: "pass", Commit: apitest.TaskWorkflowHead})
	for _, check := range []string{"test", "review"} {
		h.checks[check] = f.Take(t, check, f.Team)
		h.checkers[check] = f.Worker(t, "session-lifecycle-"+check)
		h.checkBindings[check] = f.ConfirmAt(t, h.checks[check], h.checkers[check], apitest.TaskWorkflowHead)
	}
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild())
	h.fix = f.TaskWorkflowRig.TakeReturned(t, "work", h.owner.Token, h.produced, nil, "build")
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild())
	h.opened = f.Workflow(t)
	if len(h.opened.CIFailures) != 1 || h.opened.CIFailures[0].Source != h.work || h.opened.CIFailures[0].Fix != h.fix ||
		len(h.opened.FailureRounds) != 1 {
		t.Fatalf("the failed job and its replay did not open one fix %s of %s in one round: failures=%+v rounds=%+v",
			h.fix, h.work, h.opened.CIFailures, h.opened.FailureRounds)
	}
	h.requireMembers(t, "the fix opened", h.opened, []string{h.work})
	if got := apitest.TaskAttemptIn(t, h.opened, h.fix); got.FixCheck != "build" || got.Previous != h.work || !slices.Equal(got.Findings, []string{h.produced.ID}) {
		t.Fatalf("the fix %s does not follow %s on the failed build with its report as the finding: %+v", h.fix, h.work, got)
	}
	for check, checker := range h.checkers {
		bodies := sessionMentions(t, f, checker.Token)
		if len(bodies) != 1 || !strings.Contains(bodies[0], "`"+h.fix+"`") || !strings.Contains(bodies[0], "`build`") {
			t.Fatalf("the running %s did not get one notice naming the fix %s of the failed build: %q", check, h.fix, bodies)
		}
	}
	h.fixBinding = f.ConfirmAt(t, h.fix, h.implementer, apitest.TaskWorkflowHead)
	return h
}

func (h heldFixRound) requireMembers(t *testing.T, stage string, view workflowstore.TaskWorkflow, failed []string) {
	t.Helper()
	if len(view.FailureRounds) != 1 || view.FailureRounds[0].ID != h.opened.FailureRounds[0].ID {
		t.Fatalf("%s: the rounds are %+v; want the fix's round %s alone", stage, view.FailureRounds, h.opened.FailureRounds[0].ID)
	}
	round := view.FailureRounds[0]
	members := []string{h.work, h.fix, h.checks["test"], h.checks["review"]}
	if !slices.Equal(slices.Sorted(slices.Values(round.Members)), slices.Sorted(slices.Values(members))) ||
		!slices.Equal(slices.Sorted(slices.Values(round.Failed)), slices.Sorted(slices.Values(failed))) ||
		!slices.Equal(round.Inputs, []string{h.work}) || slices.Contains(round.Members, h.accept) {
		t.Fatalf("%s: the round is %+v; want members %q, failed %q and the earlier acceptance %s outside it", stage, round, members, failed, h.accept)
	}
}

func (h heldFixRound) requireNoSecondFix(t *testing.T, stage string, view workflowstore.TaskWorkflow) {
	t.Helper()
	fixes := slices.DeleteFunc(slices.Clone(view.Attempts), func(a workflowstore.TaskAttempt) bool { return a.FixCheck == "" })
	if len(view.CIFailures) != 1 || view.CIFailures[0].Fix != h.fix || len(fixes) != 1 || fixes[0].ID != h.fix {
		t.Fatalf("%s: failures=%+v and CI fix attempts %d; want the one fix %s", stage, view.CIFailures, len(fixes), h.fix)
	}
	for _, task := range []string{"test", "review", "accept"} {
		want := h.accept
		if task != "accept" {
			want = h.checks[task]
		}
		if got := approvalAttempts(view, task); !slices.Equal(got, []string{want}) {
			t.Fatalf("%s: %s has attempts %q; want %s alone", stage, task, got, want)
		}
	}
}

func (h heldFixRound) run(t *testing.T, verdict string, reviewFirst bool, commit string) {
	t.Helper()
	var reviewed, fixed report.Receipt
	fixFacts := report.Facts{Summary: "Fixed the build", Verdict: "pass", Commit: commit, Body: "{}"}
	if reviewFirst {
		reviewed = h.reportCheck(t, "review", verdict)
		h.requireMembers(t, "the review reported during the fix", h.requireFixHolds(t, "the review's report"), []string{h.work})
		notes := slices.DeleteFunc(sessionMentions(t, h.TaskSettlementFixture, h.implementer.Token), func(body string) bool {
			return !strings.Contains(body, "`"+reviewed.ID+"`")
		})
		wanted := 0
		if verdict == "fail" {
			wanted = 1
		}
		if len(notes) != wanted || wanted == 1 && !strings.Contains(notes[0], "`"+h.fix+"`") {
			t.Fatalf("the running fix %s got %q about the review %s; want one notice naming the fix only when the review asks for changes",
				h.fix, notes, reviewed.ID)
		}
		fixed = h.ReportFor(t, h.fix, h.fixBinding, h.implementer, fixFacts)
		held := h.Workflow(t)
		h.requireMembers(t, "the fix reported while the test runs", held, []string{h.work})
		if got := apitest.TaskAttemptIn(t, held, h.checks["test"]); got.Report != nil {
			t.Fatalf("UNKNOWN: the test reported before the fix: %+v", got)
		}
		h.reportCheck(t, "test", "pass")
	} else {
		tested := h.reportCheck(t, "test", "pass")
		view := h.requireFixHolds(t, "the tester's pass during the fix")
		h.requireMembers(t, "the tester passed during the fix", view, []string{h.work})
		if got := apitest.TaskAttemptIn(t, view, h.checks["test"]); got.Report == nil || got.Report.ID != tested.ID || got.Decision != report.TaskPass {
			t.Fatalf("UNKNOWN: the tester's report is not a pass: %+v", got)
		}
		fixed = h.ReportFor(t, h.fix, h.fixBinding, h.implementer, fixFacts)
		held := h.Workflow(t)
		h.requireMembers(t, "the fix reported while the review runs", held, []string{h.work})
		if got := apitest.TaskAttemptIn(t, held, h.checks["review"]); got.Report != nil {
			t.Fatalf("UNKNOWN: the review reported before the fix: %+v", got)
		}
		reviewed = h.reportCheck(t, "review", verdict)
	}
	changed := commit != apitest.TaskWorkflowHead
	retried := verdict == "fail" && !reviewFirst
	view := h.Workflow(t)
	h.requireNoSecondFix(t, "after every member reported", view)
	current := h.fix
	if retried {
		h.requireMembers(t, "the review asked for changes after the fix", view, []string{h.work, h.fix})
		current = h.TaskWorkflowRig.TakeReturned(t, "work", h.owner.Token, fixed, []string{reviewed.ID})
		view = h.Workflow(t)
		retry := apitest.TaskAttemptIn(t, view, current)
		if len(view.FailureRounds) != 0 || retry.Previous != h.fix || retry.FixCheck != "" || retry.Report != nil ||
			retry.FailureRound != h.opened.FailureRounds[0].ID || !slices.Contains(retry.Findings, reviewed.ID) || !slices.Contains(retry.Findings, fixed.ID) {
			t.Fatalf("the return after the review did not make one ordinary attempt in the fix's round with both reports: rounds=%+v retry=%+v",
				view.FailureRounds, retry)
		}
		h.requireNoSecondFix(t, "after the return", view)
	} else if len(view.FailureRounds) != 0 {
		t.Fatalf("the round stayed open after the fix and both checks reported: %+v", view.FailureRounds)
	}
	if slot := apitest.TaskSlotIn(t, view, "work"); slot.Attempt != current {
		t.Fatalf("work's current attempt is %s; want %s", slot.Attempt, current)
	}
	stands := !changed && !retried
	for _, task := range []string{"test", "review", "accept"} {
		id, receipt := h.accept, h.accepted.ID
		if task != "accept" {
			id = h.checks[task]
			receipt = ""
		}
		a := apitest.TaskAttemptIn(t, view, id)
		want := stands && (task != "review" || verdict == "pass")
		if a.PassStands != want || a.Report == nil || receipt != "" && a.Report.ID != receipt {
			t.Fatalf("%s's attempt %s stands=%t with report %+v; want stands=%t on its own report", task, id, a.PassStands, a.Report, want)
		}
		if ready := apitest.TaskSlotIn(t, view, task).Ready; ready != (!want && !retried) {
			t.Fatalf("%s is ready=%t; want %t", task, ready, !want && !retried)
		}
	}
	if verdict == "fail" {
		if got := apitest.TaskAttemptIn(t, view, h.checks["review"]); got.Decision != report.TaskFail {
			t.Fatalf("the review's changes are decided %q; want fail", got.Decision)
		}
	}
	wantReturns := 1
	if verdict == "pass" && !changed {
		wantReturns = 0
	}
	if got := h.returns(t, view); got != wantReturns {
		t.Fatalf("the stored workflow records %d returns of work; want %d", got, wantReturns)
	}
	if retried {
		const rework = "cccccccccccccccccccccccccccccccccccccccc"
		h.ReportFor(t, current, h.ConfirmAt(t, current, h.implementer, apitest.TaskWorkflowHead), h.implementer,
			report.Facts{Summary: "Made the requested changes", Verdict: "pass", Commit: rework, Body: "{}"})
		after := h.Workflow(t)
		h.requireNoSecondFix(t, "after the rework reported", after)
		if slot := apitest.TaskSlotIn(t, after, "review"); !slot.Ready || apitest.TaskAttemptIn(t, after, h.checks["review"]).PassStands {
			t.Fatalf("the review that asked for changes is not due again after the rework: %+v", slot)
		}
		if got := h.returns(t, after); got != 1 {
			t.Fatalf("after the rework the stored workflow records %d returns of work; want 1", got)
		}
	}
}

func (h heldFixRound) returns(t *testing.T, view workflowstore.TaskWorkflow) int {
	t.Helper()
	round := h.opened.FailureRounds[0]
	source := apitest.TaskAttemptIn(t, view, h.work)
	if source.Report == nil {
		t.Fatalf("UNKNOWN: the failed attempt %s holds no report", h.work)
	}
	returned := map[string]bool{}
	for _, a := range view.Attempts {
		if a.Task != "work" || a.FailureRound == "" {
			continue
		}
		if a.FixCheck == "" || a.Report != nil && a.Report.Commit != source.Report.Commit {
			returned[a.FailureRound] = true
		}
	}
	for _, id := range round.Members {
		if a := apitest.TaskAttemptIn(t, view, id); a.Task != "work" && a.Decision == report.TaskFail {
			returned[round.ID] = true
		}
	}
	return len(returned)
}

func sessionMentions(t *testing.T, f testserver.TaskSettlementFixture, session string) []string {
	t.Helper()
	rows, err := f.Database.Pool.Query(t.Context(), `select c.body from comments c join comment_mentions m on m.comment_id = c.id
		where c.issue_key = $1 and m.target = $2 order by c.created_at, c.id`, f.Issue.Key, "session:"+session)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var bodies []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, body)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return bodies
}

func pendingThenFailedJob(t *testing.T) {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
	apitest.SeedExec(t, f.Database, "give the pull the checked branch", `update pull_request_heads set attribution_complete = true, head_ref = 'checked'
		where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	document := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
		apitest.CheckStatesBlock("build", apitest.CiCheckOrdinary+` ci_check="build" branches="checked"`, "Build the change.")+"\n"+
			apitest.CheckStatesBlock("proof", apitest.CiCheckOrdinary+` branches="checked"`, "Exercise the change."))
	publish := func(state, reason, ci string) {
		t.Helper()
		build := *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "build", Version: 1, State: state, Reason: reason, CiCase: ci})
		proof := *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "proof", Version: 1, State: "yes"})
		set := *delivery.NewHeadStatesForTest(delivery.HeadStatesFieldsForTest{Repo: apitest.SettlementRepo, Head: apitest.TaskWorkflowHead,
			VerificationVersion: 1, PullRequests: []int{apitest.SettlementPull}, Checks: []string{"build", "proof"},
			States: []delivery.CheckStateAtForTest{build, proof},
			PullChecks: []workflowstore.PullCheckScope{{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, Branch: "checked",
				Checks: []string{"build", "proof"}}}})
		if _, err := delivery.CheckStatesSettlerPublishForTest(f.Settler, t.Context(), f.Issue.Key, nil, 0,
			*delivery.NewCheckStatesComputedForTest(delivery.CheckStatesComputedFieldsForTest{Artifact: &document.ID, PullScopeOwed: f.ScopeMarks(t),
				Heads: []delivery.HeadStatesForTest{set}})); err != nil {
			t.Fatal(err)
		}
	}
	mergerReady := func(stage string, want bool) workflowstore.TaskWorkflow {
		t.Helper()
		view := f.Workflow(t)
		ready := slices.ContainsFunc(view.Tasks, func(slot workflowstore.TaskSlot) bool { return slot.Role == "merger" && slot.Ready })
		if ready != want {
			t.Fatalf("%s: the merger is ready=%t; want %t: %+v", stage, ready, want, view.Tasks)
		}
		return view
	}
	implementer := f.Worker(t, "session-pending-implementer")
	work := f.Take(t, "work", f.Team)
	original := f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, apitest.TaskWorkflowHead), implementer,
		report.Facts{Summary: "Implemented the change", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	tester := f.Worker(t, "session-pending-tester")
	test := f.Take(t, "test", f.Team)
	binding := f.ConfirmAt(t, test, tester, apitest.TaskWorkflowHead)
	publish("no", "no_result", "not_completed")
	pass := f.ReportFor(t, test, binding, tester, report.Facts{Summary: "The change works", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	if view := mergerReady("the required job is still running", false); len(view.CIFailures) != 0 ||
		!apitest.TaskAttemptIn(t, view, test).PassStands {
		t.Fatalf("the running job was taken for a failure or replaced the tester's pass: failures=%+v", view.CIFailures)
	}
	publish("no", "fail", "failure")
	failed := mergerReady("the required job failed after the tester passed", false)
	if len(failed.CIFailures) != 1 || failed.CIFailures[0].Source != work || failed.CIFailures[0].Fix != "" {
		t.Fatalf("the failed job did not leave one repair of %s pending: %+v", work, failed.CIFailures)
	}
	fix := f.TaskWorkflowRig.TakeReturned(t, "work", "", original, nil, "build")
	f.ReportFor(t, fix, f.ConfirmAt(t, fix, implementer, apitest.TaskWorkflowHead), implementer,
		report.Facts{Summary: "Reran the job without changing the commit", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	mergerReady("the fix reported while the job still fails", false)
	publish("no", "no_result", "not_completed")
	mergerReady("the job's rerun is still running", false)
	publish("yes", "", "success")
	done := mergerReady("the job passed", true)
	got := apitest.TaskAttemptIn(t, done, test)
	if len(done.CIFailures) != 1 || done.CIFailures[0].Fix != fix || len(done.FailureRounds) != 0 || len(done.Attempts) != 3 ||
		!got.PassStands || got.Report == nil || got.Report.ID != pass.ID {
		t.Fatalf("the passed job left other work or lost the tester's pass: failures=%+v rounds=%+v attempts=%d test=%+v",
			done.CIFailures, done.FailureRounds, len(done.Attempts), got)
	}
	for _, a := range done.Attempts {
		if a.Task == "work" && a.FixCheck == "" && a.Previous != "" {
			t.Fatalf("the unchanged fix with every check passed returned work: %+v", a)
		}
		if a.ID == fix && (a.Report == nil || a.Report.Commit != original.Commit) {
			t.Fatalf("the fix %s changed the commit: %+v", fix, a.Report)
		}
	}
}

func failedFixLifecycle(t *testing.T) {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t)
	const first = ":::plan_task{#work}\nImplement the change.\n:::\n\n:::plan_task{#test}\nTest the change.\n:::\n\n" +
		":::plan_task{#review}\nReview the change.\n:::\n"
	const second = ":::plan_task{#gate}\nReview the gate.\n:::\n"
	document := apitest.UploadVersionsTo(t, f.Handler, f.Issue.Key, "plan.md", first, second)
	testserver.AwaitSettled(t, f.Database, document)
	plan := uuid.NewString()
	selectPlan := func(version int, tasks ...map[string]any) *httptest.ResponseRecorder {
		return f.Call(t, http.MethodPut, "/plans/"+plan, f.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": document, "version": version, "tasks": tasks,
		})
	}
	apitest.WantStatus(t, "select the plan with work and its checks", selectPlan(1,
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}}), http.StatusOK)
	r := newCIFixRound(t, f, "test", "review")
	lint := testserver.FailedBuild()
	(*delivery.CheckStateAtCheckForTest(&lint)) = "lint"
	r.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild(), lint)
	onOneFix := func(failures []workflowstore.TaskCIFailure) bool {
		return len(failures) == 2 && !slices.ContainsFunc(failures, func(c workflowstore.TaskCIFailure) bool {
			return c.Fix != r.fix || c.Round != failures[0].Round
		})
	}
	if joined := r.Workflow(t); !onOneFix(joined.CIFailures) || len(joined.FailureRounds) != 1 {
		t.Fatalf("a second failed job during the fix %s opened other work instead of joining it: failures=%+v rounds=%+v",
			r.fix, joined.CIFailures, joined.FailureRounds)
	}
	before := r.Workflow(t)
	events := len(apitest.PlanEventsOf(t, f.Database, f.Issue.Key))
	answer := selectPlan(2, map[string]any{"id": "gate", "role": "reviewer"})
	if answer.Code != http.StatusBadRequest || apitest.DecodeBody[apitest.RefusalAnswer](t, answer).Code != apicode.PlanInput.Name() ||
		!strings.Contains(answer.Body.String(), "disposition") {
		t.Fatalf("a plan version without work during its fix, naming no cancellation: HTTP %d %s; want PLAN_INPUT about a disposition", answer.Code, answer.Body)
	}
	selected, err := workflowstore.NewestPlan(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil || selected == nil || selected.ID != plan || selected.Document == nil || selected.Document.Version != 1 || len(selected.Tasks) != 3 ||
		len(apitest.PlanEventsOf(t, f.Database, f.Issue.Key)) != events {
		t.Fatalf("the refused version replaced the selected plan: %+v (%v)", selected, err)
	}
	if after := r.Workflow(t); !reflect.DeepEqual(before, after) {
		t.Fatalf("the refused version changed the fix, its round or the checks:\nbefore %+v\nafter  %+v", before, after)
	}
	failed := r.ReportFor(t, r.fix, r.fixBinding, r.implementer,
		report.Facts{Summary: "The build still fails", Verdict: "fail", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	for _, check := range []string{"test", "review"} {
		if held := r.Workflow(t); len(held.FailureRounds) != 1 || apitest.TaskSlotIn(t, held, "work").Attempt != r.fix {
			t.Fatalf("the failed fix left its round before %s reported: %+v", check, held.FailureRounds)
		}
		r.reportCheck(t, check, "pass")
	}
	checkers := func(view workflowstore.TaskWorkflow) []string {
		var ids []string
		for _, a := range view.Attempts {
			if a.Task != "work" {
				ids = append(ids, a.ID)
			}
		}
		return ids
	}
	startCheckers := checkers(r.Workflow(t))
	requireRetry := func(previous string, preceding report.Receipt, what string) string {
		t.Helper()
		retried := r.TaskWorkflowRig.TakeReturned(t, "work", "", preceding, []string{preceding.ID})
		view := r.Workflow(t)
		slot := apitest.TaskSlotIn(t, view, "work")
		retry := apitest.TaskAttemptIn(t, view, slot.Attempt)
		if slot.Attempt != retried || retry.Previous != previous || retry.FixCheck != "" || retry.Report != nil || !retry.Current ||
			!slot.LaunchReady || !slices.Contains(retry.Findings, preceding.ID) {
			t.Fatalf("%s did not retry work once with the preceding report %s as an ordinary attempt: slot=%+v retry=%+v", what, preceding.ID, slot, retry)
		}
		fixes := slices.DeleteFunc(slices.Clone(view.Attempts), func(a workflowstore.TaskAttempt) bool { return a.FixCheck == "" })
		if len(view.FailureRounds) != 0 || !onOneFix(view.CIFailures) || len(fixes) != 1 ||
			!slices.Equal(checkers(view), startCheckers) || apitest.TaskSlotIn(t, view, "test").Attempt != r.checks["test"] ||
			apitest.TaskSlotIn(t, view, "review").Attempt != r.checks["review"] {
			t.Fatalf("%s started a checker or a second CI fix: rounds=%+v failures=%+v fixes=%d checkers=%q", what, view.FailureRounds, view.CIFailures,
				len(fixes), checkers(view))
		}
		return retried
	}
	retry := requireRetry(r.fix, failed, "the fix's failure at the same commit")
	changed := r.ReportFor(t, retry, r.ConfirmAt(t, retry, r.implementer, apitest.TaskWorkflowHead), r.implementer,
		report.Facts{Summary: "The new commit still fails", Verdict: "fail", Commit: apitest.LifecycleNextHead, Body: "{}"})
	next := requireRetry(retry, changed, "the retry's failure with a new commit")
	vet := testserver.FailedBuild()
	(*delivery.CheckStateAtCheckForTest(&vet)) = "vet"
	replacedHeadFails := func(stage string) {
		t.Helper()
		quiet := r.Workflow(t)
		for range 2 {
			r.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild(), lint, vet)
		}
		after := r.Workflow(t)
		if len(after.FailureRounds) != 0 || len(after.CIFailures) != len(quiet.CIFailures) || len(after.Attempts) != len(quiet.Attempts) ||
			apitest.TaskSlotIn(t, after, "work").Attempt != next ||
			len(apitest.TaskAttemptIn(t, after, next).Launches) != len(apitest.TaskAttemptIn(t, quiet, next).Launches) {
			t.Fatalf("%s: a failure at the replaced head started work: rounds=%+v failures=%+v attempts=%d, want %d",
				stage, after.FailureRounds, after.CIFailures, len(after.Attempts), len(quiet.Attempts))
		}
	}
	replacedHeadFails("while the pull still names the replaced head")
	apitest.WriteHead(t, r.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.LifecycleNextHead, "open", r.Issue.Key)
	replacedHeadFails("after the pull moved to the retry's commit")
}

func mergeOfMainThenOrdinaryCommit(t *testing.T) {
	t.Helper()
	r := newApprovalCommitRigOf(t, true, approvalBranch, "proof", "rerun")
	f := r.f
	_, decider, launchReady := r.mergerLaunchesAtTheReportedHead(t)
	main := r.h.Origin.Commit(t, r.worktree, r.base, "main moves before the merge", map[string]string{"main_moved.txt": "moved\n"})
	r.h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, main, mergewindowtest.Repo)
	r.base = main
	merge := r.git(t, "commit-tree", r.git(t, "merge-tree", "--write-tree", r.base, r.reported), "-p", r.reported, "-p", r.base, "-m", "Merge main")
	r.h.Origin.Push(t, r.worktree, merge)
	r.readHead(t, merge, "main")
	r.Settle(t)
	r.requireStanding(t, merge, false)
	stored := func(head string) int64 {
		t.Helper()
		return apitest.CountRows(t, f.Database, `select count(*) from check_results where commit_sha = $1`, head)
	}
	if got := stored(merge); got != 0 {
		t.Fatalf("Dispatch stored %d results at the merge %s before any decision", got, merge)
	}
	r.requireDecisions(t, "with the setting on and both manual results withheld", merge, "proof", "rerun")
	if !launchReady() {
		t.Fatalf("the merger cannot launch at the merge %s to decide with the setting on", merge)
	}
	r.setManualResults(false)
	if got := stored(merge); got != 0 {
		t.Fatalf("with the setting off Dispatch stored %d results at the merge %s", got, merge)
	}
	r.requireDecisions(t, "with the setting off, the earlier passes reused", merge)
	if launchReady() {
		t.Fatalf("the merger can launch at the merge %s with the setting off", merge)
	}
	r.setManualResults(true)
	r.requireDecisions(t, "with the setting on again", merge, "proof", "rerun")
	carried := apitest.WantStatus(t, "the decider records why proof's earlier pass holds at the merge", f.Call(t, http.MethodPost, "/result-carries", decider,
		map[string]any{"check": "proof", "commit": merge, "carried_from": r.reported, "reason": "The merge brought in main_moved.txt, which proof does not read."}),
		http.StatusCreated)
	if got := apitest.DecodeBody[apitest.RecordedResult](t, carried).Result; got.CommitSHA != merge || got.Verdict != "pass" ||
		got.CarriedFrom == nil || *got.CarriedFrom != r.reported || !strings.Contains(got.Observed, "main_moved.txt") {
		t.Fatalf("proof's carry is %+v; want a pass at %s carried from %s with its reason", got, merge, r.reported)
	}
	r.Settle(t)
	if got := stored(merge); got != 1 {
		t.Fatalf("Dispatch stores %d results at the merge %s after proof's carry; want the carry alone", got, merge)
	}
	r.requireDecisions(t, "with proof carried and rerun withheld", merge, "rerun")
	rerun := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "the decider runs rerun at the merge", f.Call(t, http.MethodPost, "/results", decider,
		apitest.ResultBody("rerun", "pass", merge, map[string]any{"observed": "rerun passed at " + merge + ".",
			"negative_control": "Reverted the merge's main_moved.txt, and rerun failed."})), http.StatusCreated)).Result
	if rerun.CommitSHA != merge || rerun.Verdict != "pass" || rerun.NegativeControl == "" || rerun.CarriedFrom != nil {
		t.Fatalf("rerun's result is %+v; want a fresh pass at %s with its control", rerun, merge)
	}
	r.Settle(t)
	if got := stored(merge); got != 2 {
		t.Fatalf("Dispatch stores %d results at the merge %s after both decisions; want 2", got, merge)
	}
	r.requireDecisions(t, "after both decisions", merge)
	r.requireStanding(t, merge, true)

	ordinary := r.h.Origin.Commit(t, r.worktree, merge, "An ordinary commit after the merge", map[string]string{"own.txt": "own\n"})
	r.readHead(t, ordinary, "main")
	r.Settle(t)
	r.requireReturned(t, ordinary)
	join := r.requireRejoin(t, ordinary)
	if got := stored(ordinary); got != 0 {
		t.Fatalf("Dispatch stores %d results at the ordinary commit %s before any run there", got, ordinary)
	}
	for _, check := range r.checks {
		recorded := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "run "+check+" again at "+ordinary,
			testserver.RecordResultAsRole(t, f.Handler, f.Issue.Key, "", apitest.ResultBody(check, "pass", ordinary, map[string]any{
				"observed": check + " passed at " + ordinary + ".", "negative_control": "Broke what " + check + " reads at " + ordinary + ", and it failed."})),
			http.StatusCreated)).Result
		if recorded.CommitSHA != ordinary || recorded.Verdict != "pass" || !strings.Contains(recorded.NegativeControl, ordinary) || recorded.CarriedFrom != nil {
			t.Fatalf("%s's run at %s is %+v; want a fresh pass there with its control", check, ordinary, recorded)
		}
	}
	r.Settle(t)
	if got := stored(ordinary); got != int64(len(r.checks)) {
		t.Fatalf("Dispatch stores %d results at %s; want one fresh run of each manual check", got, ordinary)
	}
	results, err := r.gate.ResultsAt(t.Context(), f.Issue.Key, ordinary, mergewindowtest.Repo, r.base, apitest.SettlementPull)
	if err != nil || results.AcceptancePassed || slices.ContainsFunc(r.checks, func(check string) bool { return slices.Contains(results.Failing, check) }) ||
		!slices.Contains(results.Failing, "task_check:review") || !slices.Contains(results.Failing, "task_check:test") {
		t.Fatalf("the gate at %s after the fresh runs = %+v, %v; want the manual checks passed and the planned review and test still failing", ordinary, results, err)
	}
	review := f.Take(t, "review", f.Team)
	r.Run(t, review, f.Worker(t, "session-lifecycle-reviewer-2"), ordinary, true, "{}")
	test := f.Take(t, "test", f.Team)
	tested := r.Run(t, test, f.Worker(t, "session-lifecycle-tester-2"), ordinary, true, "{}")
	r.Settle(t)
	if state, decision := r.reportRow(t, tested.ID); state != report.Accepted || decision != "pass" {
		t.Fatalf("the tester's run at %s is %s with decision %q; want accepted and pass on the fresh results", ordinary, state, decision)
	}
	accept := f.Take(t, "accept", f.Team)
	r.Run(t, accept, r.owner, ordinary, false, "")
	view := f.Workflow(t)
	for _, id := range []string{join, review, test, accept} {
		if a := apitest.TaskAttemptIn(t, view, id); !a.PassStands || a.LatestLaunch() == nil || a.LatestLaunch().Placement == nil ||
			a.LatestLaunch().Placement.Revision != ordinary {
			t.Fatalf("the new attempt %s of %s does not stand at %s: %+v", id, a.TaskKey, ordinary, a)
		}
	}
	r.requireDecisions(t, "after the reruns at the ordinary commit", ordinary)
}

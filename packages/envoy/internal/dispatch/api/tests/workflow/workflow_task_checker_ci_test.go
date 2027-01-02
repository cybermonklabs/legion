//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// checkerDelivery is work with no implementer of its own: implementer tasks that do not merge
// report unmerged work at apitest.TaskWorkflowHead on the fixture pull, and a tester task that
// attests them and merges them delivers it. The tester is bound at the inputs' head, the one
// head a checker of work on its own pull can test.
type checkerDelivery struct {
	testserver.TaskSettlementFixture
	inputs  map[string]report.Receipt
	deliver string
	tester  testserver.TourCaller
	binding string
}

func newCheckerDelivery(t *testing.T, inputs ...string) checkerDelivery {
	t.Helper()
	tasks := []map[string]any{}
	for _, input := range inputs {
		tasks = append(tasks, map[string]any{"id": input, "role": "implementer", "merges": false})
	}
	tester := map[string]any{"id": "deliver", "role": "tester", "attests": inputs, "merges": true}
	if len(inputs) > 1 {
		tester["repository"] = apitest.SettlementRepo
		tester["pull_request"] = apitest.SettlementPull
	}
	d := checkerDelivery{TaskSettlementFixture: testserver.NewTaskSettlementFixture(t), inputs: map[string]report.Receipt{}}
	d.SetPlan(t, append(tasks, tester)...)
	implementer := d.Worker(t, "session-unmerged-implementer")
	for _, input := range inputs {
		attempt := d.Take(t, input, d.Team)
		d.inputs[input] = d.ReportFor(t, attempt, d.ConfirmAt(t, attempt, implementer, apitest.TaskWorkflowHead), implementer,
			report.Facts{Summary: "Unmerged work of " + input, Commit: apitest.TaskWorkflowHead, Body: "{}"})
	}
	d.deliver = d.Take(t, "deliver", d.Team)
	d.tester = d.Worker(t, "session-delivering-tester")
	d.binding = d.ConfirmAt(t, d.deliver, d.tester, apitest.TaskWorkflowHead)
	return d
}

// requireHeld fails unless every input still holds its first attempt, the tester still holds
// its task and Dispatch recorded no CI failure, failure round or defect and let no merge go ahead.
func (d checkerDelivery) requireHeld(t *testing.T, label string) {
	t.Helper()
	w := d.Workflow(t)
	if len(w.CIFailures) != 0 || len(w.FailureRounds) != 0 || len(w.Defects) != 0 || len(w.Attempts) != len(d.inputs)+1 {
		t.Fatalf("%s started work: failures=%+v rounds=%+v defects=%+v attempts=%d", label, w.CIFailures, w.FailureRounds, w.Defects, len(w.Attempts))
	}
	for task, original := range d.inputs {
		if slot := apitest.TaskSlotIn(t, w, task); slot.Attempt != original.Run || !apitest.TaskAttemptIn(t, w, original.Run).Current {
			t.Fatalf("%s returned input %s: %+v", label, task, slot)
		}
	}
	if slot := apitest.TaskSlotIn(t, w, "deliver"); slot.Cancelled || slot.Attempt != d.deliver || !apitest.TaskAttemptIn(t, w, d.deliver).Current {
		t.Fatalf("%s cancelled or replaced the delivering tester: %+v", label, slot)
	}
	if merger, ready := readyMerger(w, d.authored()...); ready {
		t.Fatalf("%s let the merge go ahead: %+v", label, merger)
	}
}

func (d checkerDelivery) authored() []string {
	authored := []string{"deliver"}
	for task := range d.inputs {
		authored = append(authored, task)
	}
	return authored
}

// requireNamedReturn fails unless named returned exactly once, as the tester's return and not
// as a CI fix, and every other input still holds its first attempt with no return.
func (d checkerDelivery) requireNamedReturn(t *testing.T, named string, finding report.Receipt) {
	t.Helper()
	original := d.inputs[named]
	replacement := d.TaskWorkflowRig.TakeReturned(t, named, "", original, []string{finding.ID})
	w := d.Workflow(t)
	returned := returnsOf(w, original.Run)
	if len(returned) != 1 || returned[0].ID != replacement || apitest.TaskSlotIn(t, w, named).Attempt != replacement ||
		returned[0].FixCheck != "" || !slices.Equal(returned[0].Findings, []string{finding.ID}) {
		t.Fatalf("the tester's report returned %s %d times, want once as its own return: %+v", named, len(returned), returned)
	}
	for task, other := range d.inputs {
		if task == named {
			continue
		}
		if kept := apitest.TaskAttemptIn(t, w, other.Run); apitest.TaskSlotIn(t, w, task).Attempt != other.Run || !kept.Current || len(returnsOf(w, other.Run)) != 0 {
			t.Fatalf("input %s, which the tester did not name, lost its work: %+v", task, kept)
		}
	}
	if len(w.CIFailures) != 0 || len(w.Defects) != 0 || apitest.TaskSlotIn(t, w, "deliver").Cancelled {
		t.Fatalf("the failing job started a fix, a defect stood in for the return, or the tester's task was cancelled: failures=%+v defects=%+v",
			w.CIFailures, w.Defects)
	}
}

// reportNaming submits the tester's report at its bound head naming one input, settles its
// failing proof check and requires the fail decision and the same receipt on a replay.
func (d checkerDelivery) reportNaming(t *testing.T, named string, failed delivery.CheckStateAtForTest) report.Receipt {
	t.Helper()
	facts := report.Facts{Summary: "The work of " + named + " fails", Commit: apitest.TaskWorkflowHead, Body: "{}", FailedTasks: []string{named}}
	receipt := d.ReportFor(t, d.deliver, d.binding, d.tester, facts)
	d.RequireStoredDecision(t, receipt.ID, "waiting")
	d.requireHeld(t, "a tester report whose checks have not decided")
	d.PublishAt(t, apitest.TaskWorkflowHead, nil, failed,
		*delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "fail", Version: 1}))
	d.RequireStoredDecision(t, receipt.ID, "fail")
	if replay := d.ReportFor(t, d.deliver, d.binding, d.tester, facts); replay.ID != receipt.ID {
		t.Fatalf("the same report replayed with receipt %s, want %s", replay.ID, receipt.ID)
	}
	return receipt
}

func failedBuild() delivery.CheckStateAtForTest {
	return *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "build", State: "no", Reason: "fail", CiCase: "failure", Version: 1})
}

func pendingProof() delivery.CheckStateAtForTest {
	return *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "no_result", Version: 1})
}

func requireFailureRecorded(t *testing.T, w workflowstore.TaskWorkflow, head string) {
	t.Helper()
	if !slices.ContainsFunc(w.Checks, func(set workflowstore.TaskCheckSet) bool {
		return set.Head == head && slices.ContainsFunc(set.Checks, func(check workflowstore.TaskCheck) bool {
			return check.ID == "build" && check.State == "no" && check.Reason == "fail" && check.Cursor > 0
		})
	}) {
		t.Fatalf("UNKNOWN: Dispatch holds no failed build at %s, so the test shows nothing: %+v", head, w.Checks)
	}
}

func readyMerger(w workflowstore.TaskWorkflow, authored ...string) (workflowstore.TaskSlot, bool) {
	ready := generatedRoleSlots(w, authored...)
	at := slices.IndexFunc(ready, func(slot workflowstore.TaskSlot) bool { return slot.Role == "merger" && slot.Ready })
	if at < 0 {
		return workflowstore.TaskSlot{}, false
	}
	return ready[at], true
}

// returnsOf lists the attempts that returned the work of attempt.
func returnsOf(w workflowstore.TaskWorkflow, attempt string) []workflowstore.TaskAttempt {
	var returned []workflowstore.TaskAttempt
	for _, a := range w.Attempts {
		if a.Previous == attempt {
			returned = append(returned, a)
		}
	}
	return returned
}

// P's work reaches main only through the tester of a containing task, which has no implementer
// of its own. The tester's edit moves the pull request to a new head. A required CI job that
// fails at that head, or at P's former head, starts no fix, returns no P and cancels nothing.
// The tester's report naming P then returns P once.
func TestACIFailureAtAContainingTestersHeadStartsNoFixAndItsReportReturnsP(t *testing.T) {
	d := newCheckerDelivery(t, "contained")
	const edited = apitest.LifecycleNextHead
	apitest.SeedExec(t, d.Database, "move the pull to the tester's edit", `
		update pull_request_heads set head_sha = $3 where repo = $1 and number = $2`,
		apitest.SettlementRepo, apitest.SettlementPull, edited)
	apitest.VerifyFixturePullRepository(t, d.Database, apitest.SettlementRepo, apitest.SettlementPull)

	d.PublishAt(t, edited, nil, failedBuild(), pendingProof())
	requireFailureRecorded(t, d.Workflow(t), edited)
	d.requireHeld(t, "the required job failing at the tester's edit")
	d.PublishAt(t, apitest.TaskWorkflowHead, nil, failedBuild(), pendingProof())
	requireFailureRecorded(t, d.Workflow(t), apitest.TaskWorkflowHead)
	d.requireHeld(t, "the required job failing at P's former head")

	finding := d.reportNaming(t, "contained", failedBuild())
	d.requireNamedReturn(t, "contained", finding)
}

// Unmerged work has no implementer of its own only when checking tasks that attest it merge it
// and no producer does. A required job that fails at the head the work reported starts a fix of
// the work unless that holds. The work reaches the merging tester through an unmerged joiner, or
// another producer needs it and merges nowhere. In the controls a joiner merges the work itself,
// through its needs or its attests, or the merging tester needs the work without attesting it, so
// its report could not return the work.
func TestACIFailureStartsNoFixOfUnmergedWorkOnlyItsAttestingCheckersMerge(t *testing.T) {
	t.Parallel()
	work := map[string]any{"id": "work", "role": "implementer", "merges": false}
	for _, row := range []struct {
		name      string
		tasks     []map[string]any
		reporters []string
		fixed     []string
	}{
		{"an unmerged joiner carries it to the merging tester", []map[string]any{work,
			{"id": "join", "role": "joiner", "needs": []string{"work"}, "merges": false},
			{"id": "deliver", "role": "tester", "attests": []string{"join"}, "merges": true}}, []string{"work", "join"}, nil},
		{"the control: the joiner merges", []map[string]any{work,
			{"id": "join", "role": "joiner", "needs": []string{"work"}, "merges": true},
			{"id": "deliver", "role": "tester", "attests": []string{"join"}, "merges": false}}, []string{"work", "join"}, []string{"join"}},
		{"a producer that needs it merges nowhere", []map[string]any{work,
			{"id": "aside", "role": "implementer", "needs": []string{"work"}, "merges": false},
			{"id": "deliver", "role": "tester", "attests": []string{"work"}, "merges": true}}, []string{"work"}, nil},
		{"a merging checker with a joiner role", []map[string]any{work,
			{"id": "join", "role": "joiner", "attests": []string{"work"}, "merges": true},
			{"id": "deliver", "role": "tester", "attests": []string{"work"}, "merges": true}}, []string{"work"}, nil},
		{"the control: the merging tester only needs it", []map[string]any{work,
			{"id": "deliver", "role": "tester", "needs": []string{"work"}, "merges": true}}, []string{"work"}, []string{"work"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, row.tasks...)
			worker := f.Worker(t, "session-carried-work")
			originals := make(map[string]report.Receipt, len(row.reporters))
			for _, task := range row.reporters {
				attempt := f.Take(t, task, f.Team)
				originals[task] = f.ReportFor(t, attempt, f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead), worker,
					report.Facts{Summary: "Unmerged work of " + task, Commit: apitest.TaskWorkflowHead, Body: "{}"})
			}
			f.PublishAt(t, apitest.TaskWorkflowHead, nil, failedBuild(), pendingProof())
			w := f.Workflow(t)
			requireFailureRecorded(t, w, apitest.TaskWorkflowHead)
			var fixed []string
			for _, failure := range w.CIFailures {
				if failure.Fix != "" {
					t.Fatalf("check publication assigned a fix before the daemon requested one: %+v", failure)
				}
				fixed = append(fixed, apitest.TaskAttemptIn(t, w, failure.Source).Task)
			}
			if len(row.fixed) == 0 && len(fixed) != 0 || slices.ContainsFunc(row.fixed, func(task string) bool { return !slices.Contains(fixed, task) }) {
				t.Fatalf("the failure recorded return evidence for %v, want %v: %+v", fixed, row.fixed, w.CIFailures)
			}
			for _, task := range row.fixed {
				original := originals[task]
				fix := f.TaskWorkflowRig.TakeReturned(t, task, "", original, nil, "build")
				after := f.Workflow(t)
				if !slices.ContainsFunc(after.CIFailures, func(failure workflowstore.TaskCIFailure) bool {
					return failure.Source == original.Run && failure.Fix == fix
				}) {
					t.Fatalf("the Return did not record CI fix %s for %s: %+v", fix, task, after.CIFailures)
				}
			}
		})
	}
}

// N and O finish unmerged work that only F delivers. F has a checker and no implementer, and
// the required CI job fails at F's head, which is the head N and O reported. F is neither
// cancelled nor passed while the job fails, and no fix of N or O starts. The checker's report
// naming only N, the second of F's inputs, returns N once, and O keeps its work.
func TestACIFailureAtAnUnmergedDeliveryReturnsOnlyTheInputItsCheckerNames(t *testing.T) {
	t.Parallel()
	d := newCheckerDelivery(t, "unnamed", "named")
	d.PublishAt(t, apitest.TaskWorkflowHead, nil, failedBuild(), pendingProof())
	requireFailureRecorded(t, d.Workflow(t), apitest.TaskWorkflowHead)
	d.requireHeld(t, "the required job failing at F's head")

	finding := d.reportNaming(t, "named", failedBuild())
	d.requireNamedReturn(t, "named", finding)
}

// E has no implementer, and its tester attests Q and merges it. The tester passes at E's
// candidate, and its generated merger takes the merge. The required job then fails at that
// candidate, so the protected merge refuses it. That CI result alone returns neither Q nor the
// tester's work. The merger's own report of the refusal and its cause returns the tester's work
// once, carrying the merger's receipt to the tester and recording no CI fix, since the tester
// changed nothing to fix. Q stays as it was until the tester's next report names it, which
// returns it once.
func TestAMergerRefusalOfAnUnmergedDeliveryReachesTheTesterBeforeQReturns(t *testing.T) {
	t.Parallel()
	d := newCheckerDelivery(t, "q")
	const candidate = apitest.TaskWorkflowHead
	apitest.SeedExec(t, d.Database, "record the fixture pull's applicability and attribution", `
		update pull_request_heads set attribution_complete = true, head_ref = 'checked'
		where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, d.Issue.Key)
	apitest.VerifyFixturePullRepository(t, d.Database, apitest.SettlementRepo, apitest.SettlementPull)
	verification := testserver.CreateIssueDocument(t, d.Handler, d.Issue.Key, "verification.md",
		apitest.CheckStatesBlock("startup", apitest.CiCheckOrdinary+` ci_check="CI / Startup" branches="checked"`, "Check the startup banner.")+"\n"+
			apitest.CheckStatesBlock("proof", apitest.CiCheckOrdinary+` branches="checked"`, "Exercise the delivered change."))
	publish := func(startup [3]string, proof [2]string) {
		t.Helper()
		set := *delivery.NewHeadStatesForTest(delivery.HeadStatesFieldsForTest{Repo: apitest.SettlementRepo, Head: candidate, VerificationVersion: 1,
			PullRequests: []int{apitest.SettlementPull}, Checks: []string{"startup", "proof"},
			States: []delivery.CheckStateAtForTest{
				*delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "startup", Version: 1, State: startup[0], Reason: startup[1], CiCase: startup[2]}),
				*delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "proof", Version: 1, State: proof[0], Reason: proof[1]}),
			},
			PullChecks: []workflowstore.PullCheckScope{{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, Branch: "checked", Checks: []string{"startup", "proof"}}},
		})
		if _, err := delivery.CheckStatesSettlerPublishForTest(d.Settler, t.Context(), d.Issue.Key, nil, 0,
			*delivery.NewCheckStatesComputedForTest(delivery.CheckStatesComputedFieldsForTest{Artifact: &verification.ID, PullScopeOwed: d.ScopeMarks(t), Heads: []delivery.HeadStatesForTest{set}})); err != nil {
			t.Fatal(err)
		}
	}
	pending, passed, failed := [3]string{"no", "no_result", "not_completed"}, [3]string{"yes", "", "success"}, [3]string{"no", "fail", "failure"}
	publish(pending, [2]string{"yes", ""})
	receipt := d.ReportFor(t, d.deliver, d.binding, d.tester,
		report.Facts{Summary: "The delivered change works", Commit: candidate, Body: "{}"})
	if merger, ready := readyMerger(d.Workflow(t), d.authored()...); ready {
		t.Fatalf("the merge went ahead while the required job was pending: %+v", merger)
	}
	publish(passed, [2]string{"yes", ""})
	d.RequireStoredDecision(t, receipt.ID, "pass")
	slot, ready := readyMerger(d.Workflow(t), d.authored()...)
	if !ready {
		t.Fatalf("the passing tester's candidate produced no ready merger: %+v", d.Workflow(t).Tasks)
	}
	merger := testserver.TakeGeneratedRolesTask(t, d.TaskSettlementFixture, slot)
	mergerWorker := d.Worker(t, "session-delivering-merger")
	mergerBinding := d.ConfirmAt(t, merger, mergerWorker, candidate)

	publish(failed, [2]string{"yes", ""})
	held := d.Workflow(t)
	if !slices.ContainsFunc(held.Checks, func(set workflowstore.TaskCheckSet) bool {
		return set.Head == candidate && slices.ContainsFunc(set.Checks, func(check workflowstore.TaskCheck) bool {
			return check.ID == "startup" && check.State == "no" && check.Reason == "fail" && check.Cursor > 0
		})
	}) {
		t.Fatalf("UNKNOWN: Dispatch holds no failed startup at the candidate, so the test shows nothing: %+v", held.Checks)
	}
	if len(held.CIFailures) != 0 || len(held.FailureRounds) != 0 || len(held.Attempts) != 3 ||
		apitest.TaskSlotIn(t, held, "q").Attempt != d.inputs["q"].Run || apitest.TaskSlotIn(t, held, "deliver").Attempt != d.deliver {
		t.Fatalf("the CI result alone returned work: failures=%+v rounds=%+v attempts=%d", held.CIFailures, held.FailureRounds, len(held.Attempts))
	}

	facts := report.Facts{Summary: "The protected merge refused the candidate: required check CI / Startup failed on it.",
		Commit: candidate, Verdict: "fail", FailedTasks: []string{apitest.TaskSlotIn(t, held, "deliver").Key}}
	refusal := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the merger's report of the refused merge",
		d.Submit(t, merger, mergerBinding, mergerWorker, facts), http.StatusOK))
	task, early := d.TaskWorkflowRig.ReadTaskRetry(t, "deliver", "", receipt, []string{refusal.ID})
	rejected := d.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(task)+"/take?return=true", d.Daemon, early)
	apitest.RequireRefused(t, rejected, http.StatusConflict, "RUN_REPORT_CONFLICT")
	if !strings.Contains(rejected.Body.String(), "a merger still holds the failed attempt") {
		t.Fatalf("the early Return was refused for another reason: %s", rejected.Body)
	}
	stillHeld := d.Workflow(t)
	if selected := apitest.TaskSlotIn(t, stillHeld, "deliver").Attempt; selected != d.deliver || len(returnsOf(stillHeld, d.deliver)) != 0 {
		t.Fatalf("the early Return changed the tester's work: current attempt %s", selected)
	}
	endedAt := time.Now().UTC()
	apitest.WantStatus(t, "record the end of the merger's launch 1", d.Call(t, http.MethodPut,
		"/runs/"+merger+"/launches/1/execution", d.Daemon,
		report.LaunchExecution{BindingID: mergerBinding, TeamRun: d.Team, EndedAt: &endedAt}), http.StatusOK)
	replacement := d.TaskWorkflowRig.TakeReturned(t, "deliver", "", receipt, []string{refusal.ID})
	returned := d.Workflow(t)
	again := returnsOf(returned, d.deliver)
	if len(again) != 1 || again[0].ID != replacement || apitest.TaskSlotIn(t, returned, "deliver").Attempt != replacement ||
		!slices.Contains(again[0].Findings, refusal.ID) ||
		again[0].FixCheck != "" || len(returned.CIFailures) != 0 {
		t.Fatalf("the merger's refusal did not return the tester's work once with receipt %s and no CI fix: returns=%+v failures=%+v",
			refusal.ID, again, returned.CIFailures)
	}
	if apitest.TaskSlotIn(t, returned, "q").Attempt != d.inputs["q"].Run || len(returnsOf(returned, d.inputs["q"].Run)) != 0 || len(returned.Defects) != 0 {
		t.Fatalf("the merger's refusal returned Q or recorded a defect: %+v", returned)
	}

	d.deliver, d.binding = again[0].ID, d.ConfirmAt(t, again[0].ID, d.tester, candidate)
	naming := report.Facts{Summary: "Q fails at startup", Commit: candidate, Body: "{}", FailedTasks: []string{"q"}}
	publish(failed, [2]string{"no", "fail"})
	named := d.ReportFor(t, d.deliver, d.binding, d.tester, naming)
	d.RequireStoredDecision(t, named.ID, "fail")
	original := d.inputs["q"]
	replacement = d.TaskWorkflowRig.TakeReturned(t, "q", "", original, []string{named.ID})
	after := d.Workflow(t)
	if back := returnsOf(after, original.Run); len(back) != 1 || back[0].ID != replacement || apitest.TaskSlotIn(t, after, "q").Attempt != replacement {
		t.Fatalf("the tester's report returned Q %d times, want once: returns=%+v rounds=%+v", len(back), back, after.FailureRounds)
	}
}

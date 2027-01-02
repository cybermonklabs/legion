//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestTheNextChangeStartsNeitherWhileBRunsNorWhileYWaits proves that the issue architect's next
// change, a fix of a defect found in merged work, does not start early (R22).
//
// In the first case A merges while the implementer of B runs, the retro of A runs beside the merge,
// and a failed review of merged A records a defect. The architect then records the next change
// while B's run is the one unfinished task of the current change, and a take of the fix is tried.
// The defect is on the issue at the first read after it came, the fix is neither ready nor taken,
// and the retro of A and B's attempt go on, each with its one launch, until the report of each is
// taken. Only after B merges and the retro reports is the fix ready.
//
// In the second case the implementer of Y declares a wait of 24 hours before A merges, and W needs
// Y. After the defect, the retro of A reports and every launch except Y's waiting one has ended,
// so no agent takes a turn. The fix is still neither ready nor taken while Y's original attempt
// waits and W needs Y, and it is ready only after Y and W merge.
func TestTheNextChangeStartsNeitherWhileBRunsNorWhileYWaits(t *testing.T) {
	t.Parallel()
	t.Run("a defect is recorded while B runs beside the retro of A", func(t *testing.T) {
		t.Parallel()
		a := nextChangeWork{head: apitest.TaskWorkflowHead, merge: strings.Repeat("a", 40), pull: apitest.SettlementPull}
		b := nextChangeWork{head: apitest.LifecycleNextHead, merge: strings.Repeat("e", 40), pull: apitest.SettlementPull + 1}
		current := []map[string]any{
			{"id": "a", "role": "implementer", "merges": true},
			{"id": "a-review", "role": "reviewer", "attests": []string{"a"}},
			{"id": "b", "role": "implementer", "merges": true},
		}
		r := newEarlyStartRig(t, current, a, b)
		aAttempt := r.passA(t, a)
		bAttempt, bBinding, bWorker := b.launch(t, r.f, "b", "session-b")
		retro := r.mergeA(t, a)
		merged := r.f.Workflow(t)
		if !apitest.TaskAttemptIn(t, merged, aAttempt).Delivered {
			t.Fatalf("UNKNOWN: A was not delivered while B and the retro of A ran: %+v", apitest.TaskAttemptIn(t, merged, aAttempt))
		}
		requireEarlyStartRunGoesOn(t, merged, "after A merged", "B", "b", bAttempt, false)
		requireEarlyStartRunGoesOn(t, merged, "after A merged", "the retro of A", retro.task, retro.attempt, false)

		current, defect, first := r.failMergedA(t, a, aAttempt, current)
		requireEarlyStartRunGoesOn(t, first, "at the first read after the defect", "B", "b", bAttempt, false)
		requireEarlyStartRunGoesOn(t, first, "at the first read after the defect", "the retro of A", retro.task, retro.attempt, false)

		next := append(slices.Clone(current), map[string]any{"id": "fix", "role": "implementer", "merges": true, "fixes_defect": defect.Receipt})
		r.selectPlan(t, next)
		recorded := r.f.Workflow(t)
		requireEarlyStartHeld(t, recorded, "while B runs", "fix")
		requireEarlyStartRunGoesOn(t, recorded, "after the next change was recorded while B runs", "B", "b", bAttempt, false)
		requireEarlyStartRunGoesOn(t, recorded, "after the next change was recorded while B runs", "the retro of A", retro.task, retro.attempt, false)
		early := r.takeFix(t, apitest.TaskSlotIn(t, recorded, "fix"))
		afterTake := r.f.Workflow(t)
		requireEarlyStartRunGoesOn(t, afterTake, "after a take of the next change while B runs", "the retro of A", retro.task, retro.attempt, false)
		requireEarlyStartRunGoesOn(t, afterTake, "after a take of the next change while B runs", "B", "b", bAttempt, false)
		if early.Code == http.StatusOK {
			t.Fatalf("Dispatch granted the next change's fix while B runs: %s", early.Body)
		}
		apitest.RequireRefused(t, early, http.StatusConflict, apicode.RunReportConflict.Name())
		requireEarlyStartHeld(t, afterTake, "after the refused take while B runs", "fix")
		if !slices.Contains(afterTake.Defects, defect) {
			t.Fatalf("the defect %+v left the issue while B runs: %+v", defect, afterTake.Defects)
		}

		r.selectPlan(t, append(next, map[string]any{"id": "b-review", "role": "reviewer", "attests": []string{"b"}}))
		requireEarlyStartHeld(t, r.f.Workflow(t), "while B's review waits for B", "fix")
		bReport := r.f.ReportFor(t, bAttempt, bBinding, bWorker, b.published("b is ready"))
		r.pass(t, b, "b-review")
		b.merged(t, r.f)
		deliveredB := r.f.Workflow(t)
		requireEarlyStartRunGoesOn(t, deliveredB, "after B merged", "B", "b", bAttempt, true)
		requireEarlyStartRunGoesOn(t, deliveredB, "after B merged", "the retro of A", retro.task, retro.attempt, false)
		if kept := apitest.TaskAttemptIn(t, deliveredB, bAttempt); !kept.Delivered || kept.Report.ID != bReport.ID {
			t.Fatalf("B was not delivered with its report %s: %+v", bReport.ID, kept)
		}
		retroReport := r.f.ReportFor(t, retro.attempt, retro.binding, retro.worker, report.Facts{Summary: "Retro of A"})
		finished := r.f.Workflow(t)
		requireEarlyStartRunGoesOn(t, finished, "after the retro of A reported", "the retro of A", retro.task, retro.attempt, true)
		if kept := apitest.TaskAttemptIn(t, finished, retro.attempt); kept.Report.ID != retroReport.ID {
			t.Fatalf("the report %s of the retro of A was not taken: %+v", retroReport.ID, kept.Report)
		}
		r.requireFixStarts(t, finished, defect, "after B merged and the retro of A reported")
	})

	t.Run("no agent takes a turn while Y waits and W needs Y", func(t *testing.T) {
		t.Parallel()
		a := nextChangeWork{head: apitest.TaskWorkflowHead, merge: strings.Repeat("a", 40), pull: apitest.SettlementPull}
		y := nextChangeWork{head: strings.Repeat("c", 40), merge: strings.Repeat("d", 40), pull: apitest.SettlementPull + 2}
		w := nextChangeWork{head: strings.Repeat("f", 40), merge: strings.Repeat("9", 40), pull: apitest.SettlementPull + 3}
		current := []map[string]any{
			{"id": "a", "role": "implementer", "merges": true},
			{"id": "a-review", "role": "reviewer", "attests": []string{"a"}},
			{"id": "y", "role": "implementer", "merges": true},
			{"id": "y-review", "role": "reviewer", "attests": []string{"y"}},
			{"id": "w", "role": "implementer", "merges": true, "needs": []string{"y"}},
			{"id": "w-review", "role": "reviewer", "attests": []string{"w"}},
		}
		r := newEarlyStartRig(t, current, a, y, w)
		yAttempt, yBinding, yWorker := y.launch(t, r.f, "y", "session-y")
		waitID := uuid.NewString()
		proof := report.TaskWaitProof{Task: apitest.TaskSlotIn(t, r.f.Workflow(t), "y").Key, Attempt: yAttempt, Launch: 1,
			Session: yWorker.Token, TeamRun: r.f.Team, BindingID: yBinding}
		declared := apitest.DecodeBody[workflowstore.WorkflowWait](t, apitest.WantStatus(t, "declare Y's wait of 24 hours",
			r.f.Call(t, http.MethodPut, "/workflow/waits/"+waitID, r.f.Daemon, map[string]any{"task_wait": report.TaskWaitDeclaration{
				TaskWaitProof: proof, WaitingOn: "the service Y needs", WakeAt: time.Now().UTC().Add(24 * time.Hour),
			}}), http.StatusOK))
		if !declared.Current || declared.TaskWait == nil || declared.TaskWait.Attempt != yAttempt {
			t.Fatalf("UNKNOWN: Y's wait of 24 hours is not current on its attempt %s: %+v", yAttempt, declared)
		}
		if slot := apitest.TaskSlotIn(t, r.f.Workflow(t), "w"); slot.Ready || slot.LaunchReady || slot.Attempt != "" {
			t.Fatalf("UNKNOWN: W does not wait for Y before A merges: %+v", slot)
		}

		aAttempt := r.passA(t, a)
		retro := r.mergeA(t, a)
		current, defect, first := r.failMergedA(t, a, aAttempt, current)
		requireEarlyStartRunGoesOn(t, first, "at the first read after the defect", "Y", "y", yAttempt, false)
		requireEarlyStartRunGoesOn(t, first, "at the first read after the defect", "the retro of A", retro.task, retro.attempt, false)
		retroReport := r.f.ReportFor(t, retro.attempt, retro.binding, retro.worker, report.Facts{Summary: "Retro of A"})
		reported := r.f.Workflow(t)
		requireEarlyStartRunGoesOn(t, reported, "after the retro of A reported", "the retro of A", retro.task, retro.attempt, true)
		if kept := apitest.TaskAttemptIn(t, reported, retro.attempt); kept.Report.ID != retroReport.ID {
			t.Fatalf("the report %s of the retro of A was not taken: %+v", retroReport.ID, kept.Report)
		}
		r.endLaunch(t, retro.attempt, retro.binding)

		idle := r.requireYWaitsAndWNeedsY(t, waitID, proof, yAttempt)
		next := append(slices.Clone(current), map[string]any{"id": "fix", "role": "implementer", "merges": true, "fixes_defect": defect.Receipt})
		r.selectPlan(t, next)
		recorded := r.f.Workflow(t)
		requireEarlyStartHeld(t, recorded, "while Y waits and W needs Y, with no agent taking a turn", "fix")
		requireEarlyStartRunGoesOn(t, recorded, "after the next change was recorded while Y waits", "Y", "y", yAttempt, false)
		early := r.takeFix(t, apitest.TaskSlotIn(t, recorded, "fix"))
		if early.Code == http.StatusOK {
			t.Fatalf("Dispatch granted the next change's fix while Y waits and W needs Y: %s", early.Body)
		}
		apitest.RequireRefused(t, early, http.StatusConflict, apicode.RunReportConflict.Name())
		afterTake := r.f.Workflow(t)
		requireEarlyStartHeld(t, afterTake, "after the refused take while Y waits and W needs Y", "fix")
		requireEarlyStartRunGoesOn(t, afterTake, "after a take of the next change while Y waits", "Y", "y", yAttempt, false)
		if slot := apitest.TaskSlotIn(t, afterTake, "w"); slot.Ready || slot.LaunchReady || slot.Attempt != "" {
			t.Fatalf("W no longer waits for Y after the refused take: %+v", slot)
		}
		if !slices.Contains(afterTake.Defects, defect) || !slices.Equal(idle.Defects, afterTake.Defects) {
			t.Fatalf("the defects changed while Y waits: %+v, want %+v with %+v", afterTake.Defects, idle.Defects, defect)
		}

		apitest.WantStatus(t, "end Y's wait", r.f.Call(t, http.MethodPut, "/workflow/waits/"+waitID+"/acknowledgement", r.f.Daemon,
			map[string]any{"task_wait": proof}), http.StatusOK)
		yReport := r.f.ReportFor(t, yAttempt, yBinding, yWorker, y.published("y is ready"))
		r.pass(t, y, "y-review")
		y.merged(t, r.f)
		deliveredY := r.f.Workflow(t)
		if kept := apitest.TaskAttemptIn(t, deliveredY, yAttempt); !kept.Delivered || kept.Report.ID != yReport.ID {
			t.Fatalf("Y's original attempt was not delivered with its report %s: %+v", yReport.ID, kept)
		}
		requireEarlyStartHeld(t, deliveredY, "after Y merged, while W has not run", "fix")
		wAttempt, wBinding, wWorker := w.launch(t, r.f, "w", "session-w")
		r.f.ReportFor(t, wAttempt, wBinding, wWorker, w.published("w is ready"))
		r.pass(t, w, "w-review")
		requireEarlyStartHeld(t, r.f.Workflow(t), "after W's review passed, before W merged", "fix")
		w.merged(t, r.f)
		deliveredW := r.f.Workflow(t)
		if !apitest.TaskAttemptIn(t, deliveredW, wAttempt).Delivered {
			t.Fatalf("W was not delivered: %+v", apitest.TaskAttemptIn(t, deliveredW, wAttempt))
		}
		r.requireFixStarts(t, deliveredW, defect, "after Y and W merged")
	})
}

type earlyStartRig struct {
	f testserver.TaskSettlementFixture
}

type earlyStartRetro struct {
	task, attempt, binding string
	worker                 testserver.TourCaller
}

func newEarlyStartRig(t *testing.T, tasks []map[string]any, pulls ...nextChangeWork) earlyStartRig {
	t.Helper()
	r := earlyStartRig{f: testserver.NewTaskSettlementFixture(t)}
	r.selectPlan(t, tasks)
	openNextChangePulls(t, r.f, pulls...)
	return r
}

func (r earlyStartRig) selectPlan(t *testing.T, tasks []map[string]any) {
	t.Helper()
	apitest.WantStatus(t, "select the plan", r.f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), r.f.Daemon, map[string]any{
		"source": "default", "generation": 1, "tasks": tasks,
	}), http.StatusOK)
}

func (r earlyStartRig) endLaunch(t *testing.T, attempt, binding string) {
	t.Helper()
	apitest.WantStatus(t, "record the end of launch 1 of "+attempt, r.f.Call(t, http.MethodPut,
		"/runs/"+attempt+"/launches/1/execution", r.f.Daemon, report.LaunchExecution{
			TeamRun: r.f.Team, BindingID: binding, EndedAt: new(time.Now().UTC()),
		}), http.StatusOK)
}

func (r earlyStartRig) pass(t *testing.T, work nextChangeWork, task string) {
	t.Helper()
	attempt, binding, worker := work.launch(t, r.f, task, "session-"+task)
	r.f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Independent review", Verdict: "pass", Commit: work.head, Body: "{}"})
	r.endLaunch(t, attempt, binding)
}

func (r earlyStartRig) passA(t *testing.T, a nextChangeWork) string {
	t.Helper()
	attempt, binding, worker := a.launch(t, r.f, "a", "session-a")
	r.f.ReportFor(t, attempt, binding, worker, a.published("a is ready"))
	r.endLaunch(t, attempt, binding)
	r.pass(t, a, "a-review")
	return attempt
}

func earlyStartGenerated(t *testing.T, read workflowstore.TaskWorkflow, task, role string) workflowstore.TaskSlot {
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

func (r earlyStartRig) mergeA(t *testing.T, a nextChangeWork) earlyStartRetro {
	t.Helper()
	merger := testserver.TakeGeneratedRolesTask(t, r.f, earlyStartGenerated(t, r.f.Workflow(t), "a", "merger"))
	mergerWorker := r.f.Worker(t, "session-a-merger")
	mergerBinding := a.confirm(t, r.f, merger, mergerWorker, a.head)
	retroSlot := earlyStartGenerated(t, r.f.Workflow(t), "a", "retro")
	retro := earlyStartRetro{task: retroSlot.ID, attempt: testserver.TakeGeneratedRolesTask(t, r.f, retroSlot), worker: r.f.Worker(t, "session-a-retro")}
	retro.binding = a.confirm(t, r.f, retro.attempt, retro.worker, a.head)
	a.merged(t, r.f)
	r.f.ReportFor(t, merger, mergerBinding, mergerWorker, report.Facts{
		Summary: "GitHub merged A.", Commit: a.head,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: a.pull, MergeCommit: a.merge},
	})
	r.endLaunch(t, merger, mergerBinding)
	return retro
}

func (r earlyStartRig) failMergedA(t *testing.T, a nextChangeWork, aAttempt string, current []map[string]any) ([]map[string]any, report.TaskDefect, workflowstore.TaskWorkflow) {
	t.Helper()
	current = append(slices.Clone(current), map[string]any{"id": "a-late-review", "role": "reviewer", "attests": []string{"a"}})
	r.selectPlan(t, current)
	review, binding, reviewer := a.launch(t, r.f, "a-late-review", "session-a-late-review")
	failure := r.f.ReportFor(t, review, binding, reviewer, report.Facts{Summary: "A's merged work has a defect", Verdict: "fail",
		Commit: a.head, Body: "{}", FailedTasks: []string{"a"}})
	defect := report.TaskDefect{Attempt: aAttempt, Receipt: failure.ID}
	first := r.f.Workflow(t)
	if !slices.Contains(first.Defects, defect) {
		t.Fatalf("the defect of merged A is not on the issue at the first read after it came: defects %+v, want %+v", first.Defects, defect)
	}
	r.endLaunch(t, review, binding)
	return current, defect, first
}

func (r earlyStartRig) takeFix(t *testing.T, slot workflowstore.TaskSlot) *httptest.ResponseRecorder {
	t.Helper()
	return r.f.Call(t, http.MethodPost, "/tasks/"+slot.ID+"/take", r.f.Daemon, apitest.TakeTaskBody(r.f.Team, uuid.NewString(), slot.ReadinessRevision))
}

func (r earlyStartRig) requireYWaitsAndWNeedsY(t *testing.T, waitID string, proof report.TaskWaitProof, yAttempt string) workflowstore.TaskWorkflow {
	t.Helper()
	read := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the workflow while Y waits and W needs Y",
		r.f.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if read.TaskWorkflow == nil {
		t.Fatal("UNKNOWN: Dispatch returned no task workflow while Y waits and W needs Y")
	}
	if i := slices.IndexFunc(read.People.Waits, func(wait workflowstore.WorkflowWait) bool { return wait.ID == waitID }); i < 0 ||
		!read.People.Waits[i].Current || read.People.Waits[i].TaskWait == nil || read.People.Waits[i].TaskWait.Task != proof.Task ||
		read.People.Waits[i].TaskWait.Attempt != yAttempt || read.People.Waits[i].TaskWait.Session != proof.Session {
		t.Fatalf("UNKNOWN: Y's declared wait %s is not current on its attempt %s: %+v", waitID, yAttempt, read.People.Waits)
	}
	idle := *read.TaskWorkflow
	if slot := apitest.TaskSlotIn(t, idle, "w"); slot.Ready || slot.LaunchReady || slot.Attempt != "" {
		t.Fatalf("UNKNOWN: W does not wait for Y: %+v", slot)
	}
	requireEarlyStartRunGoesOn(t, idle, "while no agent takes a turn", "Y", "y", yAttempt, false)
	for _, attempt := range idle.Attempts {
		if attempt.ID == yAttempt {
			continue
		}
		for _, launch := range attempt.Launches {
			if !launch.Retired && launch.EndedAt == nil {
				t.Fatalf("UNKNOWN: an agent still takes a turn beside Y's waiting launch: %s launch %d", attempt.TaskKey, launch.Number)
			}
		}
	}
	return idle
}

func (r earlyStartRig) requireFixStarts(t *testing.T, read workflowstore.TaskWorkflow, defect report.TaskDefect, stage string) {
	t.Helper()
	slot := apitest.TaskSlotIn(t, read, "fix")
	if !slot.Ready || slot.Attempt != "" || !slices.Contains(read.Defects, defect) {
		t.Fatalf("%s the next change's fix is not ready with its defect %+v standing: slot %+v, defects %+v", stage, defect, slot, read.Defects)
	}
	grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take the next change's fix "+stage, r.takeFix(t, slot), http.StatusOK))
	if grant.Task != slot.Key || grant.Attempt == "" {
		t.Fatalf("the take %s granted the wrong task: %+v, want %s", stage, grant, slot.Key)
	}
}

func requireEarlyStartHeld(t *testing.T, read workflowstore.TaskWorkflow, stage string, next ...string) {
	t.Helper()
	for _, id := range next {
		if slot := apitest.TaskSlotIn(t, read, id); slot.Ready || slot.LaunchReady || slot.Attempt != "" {
			t.Fatalf("the next change started early %s: its %s is ready %t, launch-ready %t, attempt %q", stage, id, slot.Ready, slot.LaunchReady, slot.Attempt)
		}
	}
}

func requireEarlyStartRunGoesOn(t *testing.T, read workflowstore.TaskWorkflow, stage, who, task, attempt string, reported bool) {
	t.Helper()
	slot, kept := apitest.TaskSlotIn(t, read, task), apitest.TaskAttemptIn(t, read, attempt)
	runs := 0
	for _, a := range read.Attempts {
		if a.TaskKey == slot.Key {
			runs++
		}
	}
	if slot.Attempt != attempt || runs != 1 || !kept.Current || kept.Previous != "" || len(kept.Launches) != 1 ||
		kept.Launches[0].Retired || kept.Launches[0].EndedAt != nil || (kept.Report != nil) != reported {
		t.Fatalf("%s did not go on %s: it ended, started again or got a new attempt (report taken %t): slot %+v, attempt %+v, %d attempts",
			who, stage, reported, slot, kept, runs)
	}
}

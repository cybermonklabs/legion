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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestTheNextChangeStartsNeitherWhileBRunsNorWhileYWaits proves that the issue architect's next
// change, a fix of a defect found in merged work, does not start early (R22). Each case is one
// control of the check alone; the whole sequence of B, Y and W is the existing
// TestDefectsBesideARunHoldTheNextChangeUntilTheWaitingWorkIsDelivered.
//
// In the first case B's independent review is in the plan from the start. A merges while the
// implementer of B runs, the retro of A runs beside the merge, and a failed review of merged A
// records a defect. The architect then records the next change while B runs, and the daemon tries
// to take the fix and to confirm its launch. The defect is the one defect on the issue at the first
// read after it came; Dispatch grants no take and holds no attempt or launch of the fix; and the
// retro of A and B's attempt go on: each launch is live until its report is taken, and each stays
// its one launch by its own session at its placement, with the report bound to it. The fix stays
// held after B reports and after B's review passes, until B merges; after B merged and the retro
// of A reported, the fix is ready and taken, and its launch 1 starts under the confirmed session.
//
// In the second case the implementer of Y declares a wait of 24 hours on the test's held clock
// before A merges, and W needs Y. After the defect, the retro of A reports and every launch except
// Y's waiting one has ended, so no agent takes a turn. The daemon tries to take the fix and to
// confirm its launch; Dispatch grants no take and holds no attempt or launch of the fix, while, in
// the same read, Y's original attempt stays in the same declared wait, W needs Y and W has no
// attempt. The acknowledgement ends the wait; the daemon tries the take again before Y reports, and
// Dispatch refuses it again, so no launch of the fix is confirmed. The fix is ready only after Y
// and W merge, and then its launch 1 starts.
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
			{"id": "b-review", "role": "reviewer", "attests": []string{"b"}},
		}
		r := newEarlyStartRig(t, current, a, b)
		aAttempt := r.passA(t, a)
		bAttempt, bBinding, bWorker := b.launch(t, r.f, "b", "session-b")
		bRun := r.run("B", "b", bAttempt, bWorker, b, true)
		retro := r.mergeA(t, a)
		retroRun := r.run("the retro of A", retro.task, retro.attempt, retro.worker, a, false)
		merged := r.f.Workflow(t)
		if !apitest.TaskAttemptIn(t, merged, aAttempt).Delivered {
			t.Fatalf("UNKNOWN: A was not delivered while B and the retro of A ran: %+v", apitest.TaskAttemptIn(t, merged, aAttempt))
		}
		requireEarlyStartRunGoesOn(t, merged, "after A merged", bRun, "")
		requireEarlyStartRunGoesOn(t, merged, "after A merged", retroRun, "")

		current, defect, first := r.failMergedA(t, a, aAttempt, current)
		defects := []report.TaskDefect{defect}
		requireEarlyStartRunGoesOn(t, first, "at the first read after the defect", bRun, "")
		requireEarlyStartRunGoesOn(t, first, "at the first read after the defect", retroRun, "")

		next := append(slices.Clone(current), map[string]any{"id": "fix", "role": "implementer", "merges": true, "fixes_defect": defect.Receipt})
		r.selectPlan(t, next)
		recorded := r.f.Workflow(t)
		early, afterTake := r.tryEarlyFix(t, "while B runs", recorded, func() workflowstore.TaskWorkflow { return r.f.Workflow(t) })
		for _, read := range []struct {
			stage string
			read  workflowstore.TaskWorkflow
		}{
			{stage: "when the next change was recorded while B runs", read: recorded},
			{stage: "after a take of the next change while B runs", read: afterTake},
		} {
			requireEarlyStartRunGoesOn(t, read.read, read.stage, retroRun, "")
			requireEarlyStartRunGoesOn(t, read.read, read.stage, bRun, "")
			requireEarlyStartHeld(t, read.read, read.stage, "fix")
			requireEarlyStartDefects(t, read.read, read.stage, defects)
		}
		if t.Failed() {
			t.FailNow()
		}
		apitest.RequireRefused(t, early, http.StatusConflict, apicode.RunReportConflict.Name())

		bReport := r.f.ReportFor(t, bAttempt, bBinding, bWorker, b.published("b is ready"))
		requireEarlyStartHeld(t, r.f.Workflow(t), "after B reported, before B's review ran", "fix")
		r.pass(t, b, "b-review")
		reviewed := r.f.Workflow(t)
		requireEarlyStartHeld(t, reviewed, "after B's review passed, before B merged", "fix")
		requireEarlyStartRunGoesOn(t, reviewed, "after B's review passed, before B merged", retroRun, "")
		b.merged(t, r.f)
		deliveredB := r.f.Workflow(t)
		requireEarlyStartRunGoesOn(t, deliveredB, "after B merged", bRun, bReport.ID)
		requireEarlyStartRunGoesOn(t, deliveredB, "after B merged", retroRun, "")
		if kept := apitest.TaskAttemptIn(t, deliveredB, bAttempt); !kept.Delivered {
			t.Errorf("B was not delivered: %+v", kept)
		}
		retroReport := r.f.ReportFor(t, retro.attempt, retro.binding, retro.worker, report.Facts{Summary: "Retro of A"})
		finished := r.f.Workflow(t)
		requireEarlyStartRunGoesOn(t, finished, "after the retro of A reported", retroRun, retroReport.ID)
		if t.Failed() {
			t.FailNow()
		}
		r.requireFixStarts(t, finished, defects, "after B merged and the retro of A reported")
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
		yRun := r.run("Y", "y", yAttempt, yWorker, y, true)
		waitID := uuid.NewString()
		proof := report.TaskWaitProof{Task: apitest.TaskSlotIn(t, r.f.Workflow(t), "y").Key, Attempt: yAttempt, Launch: 1,
			Session: yWorker.Token, TeamRun: r.f.Team, BindingID: yBinding}
		declaredAt := r.now()
		declaration := report.TaskWaitDeclaration{TaskWaitProof: proof, WaitingOn: "the service Y needs", WakeAt: declaredAt.Add(24 * time.Hour)}
		wait := report.TaskWait{ID: waitID, Task: proof.Task, Attempt: proof.Attempt, Launch: proof.Launch, Session: proof.Session,
			WaitingOn: declaration.WaitingOn, WakeAt: declaration.WakeAt, DeclaredAt: declaredAt, Current: true}
		declared := apitest.DecodeBody[workflowstore.WorkflowWait](t, apitest.WantStatus(t, "declare Y's wait of 24 hours",
			r.f.Call(t, http.MethodPut, "/workflow/waits/"+waitID, r.f.Daemon, map[string]any{"task_wait": declaration}), http.StatusOK))
		if !declared.Current || declared.TaskWait == nil || !sameTaskWait(*declared.TaskWait, wait) {
			t.Fatalf("UNKNOWN: the declaration of Y's wait answered %+v (current %t), want %+v", declared.TaskWait, declared.Current, wait)
		}
		r.readYAndW(t, "before A merges", wait, yRun, nil)
		if t.Failed() {
			t.Fatal("UNKNOWN: Y's wait and W's need of Y were not staged before A merges")
		}

		aAttempt := r.passA(t, a)
		retro := r.mergeA(t, a)
		retroRun := r.run("the retro of A", retro.task, retro.attempt, retro.worker, a, false)
		current, defect, first := r.failMergedA(t, a, aAttempt, current)
		defects := []report.TaskDefect{defect}
		requireEarlyStartRunGoesOn(t, first, "at the first read after the defect", yRun, "")
		requireEarlyStartRunGoesOn(t, first, "at the first read after the defect", retroRun, "")
		retroReport := r.f.ReportFor(t, retro.attempt, retro.binding, retro.worker, report.Facts{Summary: "Retro of A"})
		requireEarlyStartRunGoesOn(t, r.f.Workflow(t), "after the retro of A reported", retroRun, retroReport.ID)
		r.endLaunch(t, retro.attempt, retro.binding)

		idle := r.readYAndW(t, "while no agent takes a turn", wait, yRun, defects)
		for _, attempt := range idle.Attempts {
			if attempt.ID == yAttempt {
				continue
			}
			for _, launch := range attempt.Launches {
				if !launch.Retired && launch.EndedAt == nil && launch.ScopeEndedAt == nil {
					t.Errorf("an agent still takes a turn beside Y's waiting launch: %s launch %d", attempt.TaskKey, launch.Number)
				}
			}
		}
		if t.Failed() {
			t.Fatal("UNKNOWN: the state where no agent takes a turn while Y waits and W needs Y was not staged")
		}

		next := append(slices.Clone(current), map[string]any{"id": "fix", "role": "implementer", "merges": true, "fixes_defect": defect.Receipt})
		r.selectPlan(t, next)
		recorded := r.readYAndW(t, "after the next change was recorded", wait, yRun, defects)
		requireEarlyStartHeld(t, recorded, "when the next change was recorded while Y waits and W needs Y", "fix")
		early, waiting := r.tryEarlyFix(t, "while Y waits and W needs Y, with no agent taking a turn", recorded, func() workflowstore.TaskWorkflow {
			return r.readYAndW(t, "after a take of the next change", wait, yRun, defects)
		})
		requireEarlyStartHeld(t, waiting, "after a take of the next change while Y waits and W needs Y", "fix")
		if t.Failed() {
			t.FailNow()
		}
		apitest.RequireRefused(t, early, http.StatusConflict, apicode.RunReportConflict.Name())

		r.clock.Advance(time.Second)
		endedAt := r.now()
		end := report.TaskWaitEnd{TaskWaitProof: proof, EndReason: report.WaitEndMatched}
		over := wait
		over.EndedAt, over.EndReason, over.Current = &endedAt, end.EndReason, false
		ended := apitest.DecodeBody[workflowstore.WorkflowWait](t, apitest.WantStatus(t, "end Y's wait",
			r.f.Call(t, http.MethodPut, "/workflow/waits/"+waitID+"/acknowledgement", r.f.Daemon, map[string]any{"task_wait": end}), http.StatusOK))
		if ended.Current || ended.TaskWait == nil || !sameTaskWait(*ended.TaskWait, over) {
			t.Fatalf("UNKNOWN: the acknowledgement answered %+v (current %t), want %+v", ended.TaskWait, ended.Current, over)
		}
		afterEnd := r.readYAndW(t, "after Y's wait ended", over, yRun, defects)
		requireEarlyStartHeld(t, afterEnd, "after Y's wait ended, before Y reported", "fix")
		late, resumed := r.tryEarlyFix(t, "after Y's wait ended, before Y reported", afterEnd, func() workflowstore.TaskWorkflow {
			return r.readYAndW(t, "after Y's wait ended and a take of the next change", over, yRun, defects)
		})
		requireEarlyStartHeld(t, resumed, "after a take of the next change after Y's wait ended, before Y reported", "fix")
		if t.Failed() {
			t.FailNow()
		}
		apitest.RequireRefused(t, late, http.StatusConflict, apicode.RunReportConflict.Name())
		yReport := r.f.ReportFor(t, yAttempt, yBinding, yWorker, y.published("y is ready"))
		r.pass(t, y, "y-review")
		y.merged(t, r.f)
		deliveredY := r.f.Workflow(t)
		requireEarlyStartRunGoesOn(t, deliveredY, "after Y merged", yRun, yReport.ID)
		if kept := apitest.TaskAttemptIn(t, deliveredY, yAttempt); !kept.Delivered {
			t.Fatalf("Y's original attempt was not delivered: %+v", kept)
		}
		requireEarlyStartHeld(t, deliveredY, "after Y merged, while W has not run", "fix")
		wAttempt, wBinding, wWorker := w.launch(t, r.f, "w", "session-w")
		r.f.ReportFor(t, wAttempt, wBinding, wWorker, w.published("w is ready"))
		r.pass(t, w, "w-review")
		requireEarlyStartHeld(t, r.f.Workflow(t), "after W's review passed, before W merged", "fix")
		w.merged(t, r.f)
		deliveredW := r.f.Workflow(t)
		if !apitest.TaskAttemptIn(t, deliveredW, wAttempt).Delivered {
			t.Errorf("W was not delivered: %+v", apitest.TaskAttemptIn(t, deliveredW, wAttempt))
		}
		if t.Failed() {
			t.FailNow()
		}
		r.requireFixStarts(t, deliveredW, defects, "after Y and W merged")
	})
}

type earlyStartRig struct {
	f     testserver.TaskSettlementFixture
	clock *clocktest.Fake
}

type earlyStartRetro struct {
	task, attempt, binding string
	worker                 testserver.TourCaller
}

type earlyStartRun struct {
	who, task, attempt, issue string
	worker                    testserver.TourCaller
	place                     report.Placement
}

func newEarlyStartRig(t *testing.T, tasks []map[string]any, pulls ...nextChangeWork) earlyStartRig {
	t.Helper()
	r := earlyStartRig{f: testserver.NewTaskSettlementFixture(t), clock: clocktest.New(time.Now().UTC().Truncate(time.Microsecond))}
	api.ServerDepsForTest(r.f.Served).Clock = r.clock
	r.selectPlan(t, tasks)
	openNextChangePulls(t, r.f, pulls...)
	return r
}

func (r earlyStartRig) now() time.Time {
	return r.clock.Now()
}

func (r earlyStartRig) run(who, task, attempt string, worker testserver.TourCaller, work nextChangeWork, identified bool) earlyStartRun {
	var repositoryID, pullID int64
	if identified {
		repositoryID, pullID = apitest.TestPullIDs(apitest.SettlementRepo, work.pull)
	}
	return earlyStartRun{who: who, task: task, attempt: attempt, issue: r.f.Issue.Key, worker: worker, place: report.Placement{
		Workspace: "issue", PlaceKey: r.f.Issue.Key, Repository: apitest.SettlementRepo, Revision: work.head, PullRequest: work.pull,
		RepositoryID: repositoryID, PullID: pullID,
	}}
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
			TeamRun: r.f.Team, BindingID: binding, EndedAt: new(r.now()),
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
	if !slices.Equal(first.Defects, []report.TaskDefect{defect}) {
		t.Fatalf("the defect of merged A is not the one defect on the issue at the first read after it came: defects %+v, want %+v", first.Defects, defect)
	}
	r.endLaunch(t, review, binding)
	return current, defect, first
}

func (r earlyStartRig) takeFix(t *testing.T, slot workflowstore.TaskSlot) *httptest.ResponseRecorder {
	t.Helper()
	return r.f.Call(t, http.MethodPost, "/tasks/"+slot.ID+"/take", r.f.Daemon, apitest.TakeTaskBody(r.f.Team, uuid.NewString(), slot.ReadinessRevision))
}

func (r earlyStartRig) tryEarlyFix(t *testing.T, stage string, before workflowstore.TaskWorkflow, read func() workflowstore.TaskWorkflow) (*httptest.ResponseRecorder, workflowstore.TaskWorkflow) {
	t.Helper()
	early := r.takeFix(t, apitest.TaskSlotIn(t, before, "fix"))
	launched := 0
	if early.Code == http.StatusOK {
		grant := apitest.DecodeBody[report.TaskGrant](t, early)
		t.Errorf("Dispatch granted the next change's fix %s: the attempt %s of %s to the team run %s", stage, grant.Attempt, grant.Task, grant.TeamRun)
		worker := r.f.Worker(t, "session-early-fix")
		launched = r.f.Call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1"+apitest.DurableReportBind, r.f.Daemon, map[string]any{
			"team_run": r.f.Team, "session": worker.Token, "binding_id": uuid.NewString(),
			"readiness_revision": apitest.TaskSlotIn(t, r.f.Workflow(t), "fix").ReadinessRevision,
		}).Code
	}
	after := read()
	fix := apitest.TaskSlotIn(t, after, "fix")
	if fix.Attempt != "" || fix.LaunchReady {
		t.Errorf("Dispatch holds the next change's fix %s: its slot holds the attempt %q, launch-ready %t", stage, fix.Attempt, fix.LaunchReady)
	}
	for _, attempt := range after.Attempts {
		if attempt.TaskKey != fix.Key {
			continue
		}
		if len(attempt.Launches) == 0 {
			t.Errorf("Dispatch holds the attempt %s of the next change's fix %s with no launch (the take answered %d)", attempt.ID, stage, early.Code)
		}
		for _, launch := range attempt.Launches {
			t.Errorf("the next change started %s: Dispatch holds launch %d of the fix's attempt %s by %s, live %t (the take answered %d, the launch %d)",
				stage, launch.Number, attempt.ID, launch.Session, !launch.Retired && launch.EndedAt == nil && launch.ScopeEndedAt == nil, early.Code, launched)
		}
	}
	return early, after
}

func (r earlyStartRig) readPerson(t *testing.T, stage string) legionkit.IssueWorkflowSnapshotForTest {
	t.Helper()
	read := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the workflow and its waits "+stage,
		r.f.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if read.TaskWorkflow == nil || read.Plan == nil {
		t.Fatalf("UNKNOWN: Dispatch returned no task workflow or plan %s", stage)
	}
	return read
}

func (r earlyStartRig) readYAndW(t *testing.T, stage string, wait report.TaskWait, y earlyStartRun, defects []report.TaskDefect) workflowstore.TaskWorkflow {
	t.Helper()
	read := r.readPerson(t, stage)
	if i := slices.IndexFunc(read.People.Waits, func(got workflowstore.WorkflowWait) bool { return got.ID == wait.ID }); i < 0 ||
		read.People.Waits[i].Current != wait.Current || read.People.Waits[i].TaskWait == nil || !sameTaskWait(*read.People.Waits[i].TaskWait, wait) {
		t.Errorf("Y's wait does not read as %+v %s: %+v", wait, stage, read.People.Waits)
	}
	if i := slices.IndexFunc(read.Plan.Tasks, func(task report.PlanTask) bool { return task.ID == "w" }); i < 0 ||
		read.Plan.Tasks[i].Needs == nil || !slices.Equal(*read.Plan.Tasks[i].Needs, []string{"y"}) {
		t.Errorf("W does not need Y in the selected plan %s: %+v", stage, read.Plan.Tasks)
	}
	held := *read.TaskWorkflow
	slot := apitest.TaskSlotIn(t, held, "w")
	if slot.Ready || slot.LaunchReady || slot.Attempt != "" {
		t.Errorf("W no longer waits for Y %s: %+v", stage, slot)
	}
	for _, attempt := range held.Attempts {
		if attempt.TaskKey == slot.Key {
			t.Errorf("W has an attempt %s while it needs Y: %+v", stage, attempt)
		}
	}
	requireEarlyStartRunGoesOn(t, held, stage, y, "")
	requireEarlyStartDefects(t, held, stage, defects)
	return held
}

func sameTaskWait(got, want report.TaskWait) bool {
	return got.ID == want.ID && got.Task == want.Task && got.Attempt == want.Attempt && got.Launch == want.Launch &&
		got.Session == want.Session && got.WaitingOn == want.WaitingOn && got.WakeAt.Equal(want.WakeAt) &&
		(got.OwnJob == nil) == (want.OwnJob == nil) && (got.OwnJob == nil || *got.OwnJob == *want.OwnJob) &&
		got.DeclaredAt.Equal(want.DeclaredAt) && (got.EndedAt == nil) == (want.EndedAt == nil) &&
		(got.EndedAt == nil || got.EndedAt.Equal(*want.EndedAt)) && got.EndReason == want.EndReason && got.Current == want.Current
}

func requireEarlyStartDefects(t *testing.T, read workflowstore.TaskWorkflow, stage string, defects []report.TaskDefect) {
	t.Helper()
	if !slices.Equal(read.Defects, defects) {
		t.Errorf("the issue holds the defects %+v %s, want exactly %+v", read.Defects, stage, defects)
	}
}

func (r earlyStartRig) requireFixStarts(t *testing.T, read workflowstore.TaskWorkflow, defects []report.TaskDefect, stage string) {
	t.Helper()
	slot := apitest.TaskSlotIn(t, read, "fix")
	if !slot.Ready || slot.Attempt != "" || !slices.Equal(read.Defects, defects) {
		t.Fatalf("%s the next change's fix is not ready with exactly the defects %+v: slot %+v, defects %+v", stage, defects, slot, read.Defects)
	}
	grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take the next change's fix "+stage, r.takeFix(t, slot), http.StatusOK))
	if grant.Task != slot.Key || grant.Attempt == "" || grant.TeamRun != r.f.Team {
		t.Fatalf("the take %s granted the wrong task: %+v, want %s for team %s", stage, grant, slot.Key, r.f.Team)
	}
	held := apitest.TaskSlotIn(t, r.f.Workflow(t), "fix")
	if held.Attempt != grant.Attempt || held.TeamRun != r.f.Team || !held.LaunchReady {
		t.Fatalf("the granted fix is not held launch-ready %s: %+v, want attempt %s of team %s", stage, held, grant.Attempt, r.f.Team)
	}
	worker := r.f.Worker(t, "session-fix")
	apitest.WantStatus(t, "confirm launch 1 of the granted fix "+stage, r.f.Call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1"+apitest.DurableReportBind,
		r.f.Daemon, map[string]any{"team_run": r.f.Team, "session": worker.Token, "binding_id": uuid.NewString(),
			"readiness_revision": r.f.LaunchRevision(t, grant.Attempt)}), http.StatusOK)
	started := apitest.TaskAttemptIn(t, r.f.Workflow(t), grant.Attempt)
	if !started.Current || len(started.Launches) != 1 || started.Launches[0].Number != 1 || started.Launches[0].Session != worker.Token ||
		started.Launches[0].Retired || started.Launches[0].EndedAt != nil || started.Launches[0].ScopeEndedAt != nil {
		t.Fatalf("the granted fix did not start %s: attempt %s current %t with the launches %+v, want launch 1 by %s running",
			stage, grant.Attempt, started.Current, started.Launches, worker.Token)
	}
}

func requireEarlyStartHeld(t *testing.T, read workflowstore.TaskWorkflow, stage string, next ...string) {
	t.Helper()
	for _, id := range next {
		if slot := apitest.TaskSlotIn(t, read, id); slot.Ready || slot.LaunchReady || slot.Attempt != "" {
			t.Errorf("the next change is ready early %s: its %s is ready %t, launch-ready %t, attempt %q", stage, id, slot.Ready, slot.LaunchReady, slot.Attempt)
		}
	}
}

func requireEarlyStartRunGoesOn(t *testing.T, read workflowstore.TaskWorkflow, stage string, run earlyStartRun, receipt string) {
	t.Helper()
	slot, kept := apitest.TaskSlotIn(t, read, run.task), apitest.TaskAttemptIn(t, read, run.attempt)
	runs := 0
	for _, a := range read.Attempts {
		if a.TaskKey == slot.Key {
			runs++
		}
	}
	if slot.Attempt != run.attempt || runs != 1 || !kept.Current || kept.Previous != "" || len(kept.Launches) != 1 {
		t.Errorf("%s did not go on %s: it started again or got a new attempt: slot %+v, attempt %+v, %d attempts", run.who, stage, slot, kept, runs)
		return
	}
	launch := kept.Launches[0]
	if receipt == "" {
		if launch.Retired || launch.EndedAt != nil || launch.ScopeEndedAt != nil {
			t.Errorf("%s ended early %s: launch %d retired %t, ended %t, scope ended %t, before its report was taken",
				run.who, stage, launch.Number, launch.Retired, launch.EndedAt != nil, launch.ScopeEndedAt != nil)
		}
		if kept.Report != nil {
			t.Errorf("%s holds a report %s before it reported: %+v", run.who, stage, kept.Report)
		}
	} else if kept.Report == nil || kept.Report.ID != receipt || !kept.Report.ForLaunch(run.issue, run.attempt, 1, run.worker.Token) {
		t.Errorf("the report %s of launch 1 of %s by %s was not taken %s: %+v", receipt, run.who, run.worker.Token, stage, kept.Report)
	}
	if launch.Number != 1 || launch.Session != run.worker.Token || launch.Placement == nil || *launch.Placement != run.place {
		t.Errorf("%s is no longer its original launch %s: launch %d by %s at %+v, want launch 1 by %s at %+v",
			run.who, stage, launch.Number, launch.Session, launch.Placement, run.worker.Token, run.place)
	}
}

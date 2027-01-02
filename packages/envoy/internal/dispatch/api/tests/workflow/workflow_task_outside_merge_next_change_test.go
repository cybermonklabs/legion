//go:build testhooks

package workflow_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestTheNextChangeWithTheDefectOfAnOutsideMergeStartsOnceTheCurrentPlanIsDone proves that the
// architect starts the next change of the issue with the defect of an outside merge once the
// current plan has no work left (R22).
//
// K has no merge task and merges outside the plan on its protected base. F's tester then fails and
// names only K. Dispatch keeps the failed report and one defect of K, tells the issue architect, and
// K does not return. The architect records the next change, a fix whose fixes_defect is K's defect,
// at once. The fix is neither ready nor taken while F's merge task has not run, nor while it runs,
// and a take of it is refused. F's merge task then completes F's protected merge. Only then is the
// fix ready with K's defect standing; its take and its launch succeed, and both the selected plan
// and the started attempt name K's defect.
func TestTheNextChangeWithTheDefectOfAnOutsideMergeStartsOnceTheCurrentPlanIsDone(t *testing.T) {
	t.Parallel()
	const kPull, kHead, kMerge = apitest.SettlementPull + 1, apitest.LifecycleNextHead, "dddddddddddddddddddddddddddddddddddddddd"
	const fPull, fHead, fMerge = apitest.SettlementPull, apitest.TaskWorkflowHead, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	f := testserver.NewTaskSettlementFixture(t)
	current := []map[string]any{
		{"id": "k", "role": "implementer", "merges": false},
		{"id": "f", "role": "implementer", "merges": true},
		{"id": "f-test", "role": "tester", "attests": []string{"k", "f"}, "pull_request": fPull},
	}
	f.SetPlan(t, current...)
	apitest.SeedExec(t, f.Database, "the protected default branch", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
	architect := registerTaskArchitect(t, f)
	implementer := f.Worker(t, "session-implementer")
	k := publishTaskWork(t, f, implementer, "k", kPull, kHead).Run
	mergeTaskPull(t, f, kPull, kHead, kMerge)
	work := publishTaskWork(t, f, implementer, "f", fPull, fHead).Run
	if before := f.Workflow(t); !apitest.TaskAttemptIn(t, before, k).Delivered || apitest.TaskAttemptIn(t, before, work).Delivered {
		t.Fatalf("UNKNOWN: setup wants K delivered by its outside merge and F open: %+v", before.Attempts)
	}

	test := f.Take(t, "f-test", f.Team)
	tester := f.Worker(t, "session-tester")
	publishTesterHeads(t, f, taskTesterHead(fHead, fPull,
		*apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "fail", Version: 1})))
	failure := f.ReportFor(t, test, confirmTaskAt(t, f, test, tester, fPull, fHead), tester, report.Facts{
		Summary: "K's integrated work fails F's tests", Verdict: "fail", Commit: fHead, FailedTasks: []string{"k"}, Body: "{}"})
	defect := report.TaskDefect{Attempt: k, Receipt: failure.ID}
	failed := f.Workflow(t)
	if !slices.Equal(failed.Defects, []report.TaskDefect{defect}) {
		t.Fatalf("the failure against integrated K recorded defects %+v, want only %+v", failed.Defects, defect)
	}
	requireOutsideMergeKStays(t, failed, k, "after F's tester failed")
	if kept := apitest.TaskAttemptIn(t, failed, test); kept.Report == nil || kept.Report.ID != failure.ID {
		t.Fatalf("Dispatch did not keep F's failed report %s: %+v", failure.ID, kept)
	}
	requireArchitectDefectNotices(t, f, architect, map[report.TaskDefect][]string{defect: {"`k`", kMerge}})

	next := append(slices.Clone(current), map[string]any{"id": "fix", "role": "implementer", "merges": true, "fixes_defect": failure.ID})
	apitest.WantStatus(t, "the architect records the next change", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
		"source": "default", "generation": 1, "tasks": next, "architect_session": architect.Token,
	}), http.StatusOK)
	requireOutsideMergeFixSelected(t, f, failure.ID, "after the architect recorded the next change")
	recorded := f.Workflow(t)
	requireOutsideMergeFixHeld(t, f, recorded, defect, "while F's merge task has not run")

	fKey := apitest.TaskSlotIn(t, recorded, "f").Key
	index := slices.IndexFunc(recorded.Tasks, func(slot workflowstore.TaskSlot) bool {
		return slot.Role == "merger" && slot.Serves != nil && *slot.Serves == fKey
	})
	if index < 0 || !recorded.Tasks[index].Ready {
		t.Fatalf("F's merge task is not ready after the failure against integrated K: %+v", recorded.Tasks)
	}
	merger := testserver.TakeGeneratedRolesTask(t, f, recorded.Tasks[index])
	mergerWorker := f.Worker(t, "session-merger")
	mergerBinding := f.ConfirmAt(t, merger, mergerWorker, fHead)
	requireOutsideMergeFixHeld(t, f, f.Workflow(t), defect, "while F's merge task runs")
	mergeTaskPull(t, f, fPull, fHead, fMerge)
	merged := f.ReportFor(t, merger, mergerBinding, mergerWorker, report.Facts{Summary: "GitHub merged F.", Commit: fHead,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: fPull, MergeCommit: fMerge}})
	done := f.Workflow(t)
	if kept := apitest.TaskAttemptIn(t, done, merger); !apitest.TaskAttemptIn(t, done, work).Delivered || kept.Report == nil || kept.Report.ID != merged.ID {
		t.Fatalf("F's merge task did not complete F's protected merge: merger %+v", kept)
	}
	requireOutsideMergeKStays(t, done, k, "after F merged")

	slot := apitest.TaskSlotIn(t, done, "fix")
	if !slot.Ready || slot.Attempt != "" || !slices.Equal(done.Defects, []report.TaskDefect{defect}) {
		t.Errorf("once F merged and nothing of the current plan remains, the next change's fix is not ready with K's defect %+v standing: slot %+v, defects %+v",
			defect, slot, done.Defects)
	}
	take := f.Call(t, http.MethodPost, "/tasks/fix/take", f.Daemon, apitest.TakeTaskBody(f.Team, uuid.NewString(), slot.ReadinessRevision))
	if take.Code != http.StatusOK {
		t.Fatalf("the take of the next change's fix after F merged answered %d: %s", take.Code, take.Body)
	}
	grant := apitest.DecodeBody[report.TaskGrant](t, take)
	if grant.Task != slot.Key || grant.Attempt == "" || grant.TeamRun != f.Team {
		t.Fatalf("the take of the next change's fix granted %+v, want an attempt of %s for team %s", grant, slot.Key, f.Team)
	}
	fixer := f.Worker(t, "session-fix")
	f.Confirm(t, grant.Attempt, f.Team, fixer)
	started := f.Workflow(t)
	fix := apitest.TaskAttemptIn(t, started, grant.Attempt)
	if apitest.TaskSlotIn(t, started, "fix").Attempt != grant.Attempt || !fix.Current || len(fix.Launches) != 1 ||
		fix.Launches[0].Session != fixer.Token || fix.Launches[0].Retired || fix.Launches[0].EndedAt != nil {
		t.Errorf("the next change's fix did not start with one live launch of session %s: %+v", fixer.Token, fix)
	}
	if fix.Definition.FixesDefect != failure.ID {
		t.Errorf("the started fix %s names fixes_defect %q, want K's defect report %s", grant.Attempt, fix.Definition.FixesDefect, failure.ID)
	}
	if !slices.Equal(started.Defects, []report.TaskDefect{defect}) {
		t.Errorf("the start of the fix changed the defects to %+v, want only %+v", started.Defects, defect)
	}
	requireOutsideMergeFixSelected(t, f, failure.ID, "after the fix started")
	requireOutsideMergeKStays(t, started, k, "after the fix started")
}

func requireOutsideMergeKStays(t *testing.T, read workflowstore.TaskWorkflow, k, stage string) {
	t.Helper()
	slot, kept := apitest.TaskSlotIn(t, read, "k"), apitest.TaskAttemptIn(t, read, k)
	runs := 0
	for _, a := range read.Attempts {
		if a.TaskKey == slot.Key {
			runs++
		}
	}
	if slot.Attempt != k || slot.Ready || runs != 1 || !kept.Delivered || len(read.FailureRounds) != 0 {
		t.Fatalf("K returned or started again %s: slot %+v, %d attempts of K, delivered %t, rounds %+v", stage, slot, runs, kept.Delivered, read.FailureRounds)
	}
}

func requireOutsideMergeFixSelected(t *testing.T, f testserver.TaskSettlementFixture, receipt, stage string) {
	t.Helper()
	wire := apitest.DecodeBody[report.IssueWorkflowSnapshot](t, apitest.WantStatus(t, "read the selected plan "+stage,
		f.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if wire.Plan == nil {
		t.Fatalf("the workflow names no selected plan %s", stage)
	}
	i := slices.IndexFunc(wire.Plan.Tasks, func(task report.PlanTask) bool { return task.ID == "fix" })
	if i < 0 || wire.Plan.Tasks[i].FixesDefect != receipt {
		t.Errorf("the selected plan %s does not fix K's defect report %s: %+v", stage, receipt, wire.Plan.Tasks)
	}
}

func requireOutsideMergeFixHeld(t *testing.T, f testserver.TaskSettlementFixture, read workflowstore.TaskWorkflow, defect report.TaskDefect, stage string) {
	t.Helper()
	slot := apitest.TaskSlotIn(t, read, "fix")
	if slot.Ready || slot.LaunchReady || slot.Attempt != "" {
		t.Errorf("the next change started %s: its fix is ready %t, launch-ready %t, attempt %q", stage, slot.Ready, slot.LaunchReady, slot.Attempt)
	}
	if !slices.Equal(read.Defects, []report.TaskDefect{defect}) {
		t.Errorf("the defects %s are %+v, want only %+v", stage, read.Defects, defect)
	}
	early := f.Call(t, http.MethodPost, "/tasks/fix/take", f.Daemon, apitest.TakeTaskBody(f.Team, uuid.NewString(), slot.ReadinessRevision))
	if early.Code == http.StatusOK {
		t.Fatalf("Dispatch granted the next change's fix %s: %s", stage, early.Body)
	}
	apitest.RequireRefused(t, early, http.StatusConflict, apicode.RunReportConflict.Name())
}

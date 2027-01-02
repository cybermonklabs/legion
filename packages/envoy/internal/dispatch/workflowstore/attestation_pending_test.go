package workflowstore

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

// TestAPassItsAttesterHasNotAttestedIsPassedAndNotDone reads one open issue whose selected plan holds
// an implementer task, work, whose second attempt passes after its first, and in most cases a
// reviewer, check, that needs and attests it. While an attester can still fail work's passing
// attempt, the board reads work passed; once no attester can, the board reads work done. A plan with
// no attester reads done as before. The test sets no attempt's standing or currency by hand: it
// derives them from the slots, reports and inputs (deriveAttempts), as a workflow read does.
func TestAPassItsAttesterHasNotAttestedIsPassedAndNotDone(t *testing.T) {
	work := PlanTask{ID: "work", Role: "implementer"}
	check := PlanTask{ID: "check", Role: "reviewer", Needs: &[]string{"work"}, Attests: []string{"work"}}
	// A plan edit removed check's attests edge and kept its need: its slot and its launch stay.
	unattesting := PlanTask{ID: "check", Role: "reviewer", Needs: &[]string{"work"}}
	delegated := PlanTask{ID: "check", Role: "reviewer", Needs: &[]string{"work"}, Attests: []string{"work"}, ChildIssue: "EXAMPLE-2"}
	closed := time.Date(2026, 12, 30, 6, 0, 0, 0, time.UTC)
	const repository, reviewed, earlier = "example/repo", "4f1c2b3a4f1c2b3a4f1c2b3a4f1c2b3a4f1c2b3a", "0d9e8f7a0d9e8f7a0d9e8f7a0d9e8f7a0d9e8f7a"
	checkSlot := func(slot TaskSlot) *TaskSlot {
		slot.ID, slot.Key = "check", check.TaskKey()
		return &slot
	}
	attests := func(input string) []AttemptInput { return []AttemptInput{{Attempt: input, Attests: true}} }
	// checkRun is check's attempt over inputs. decision is its report's decision, or no report where
	// it is empty.
	checkRun := func(inputs []AttemptInput, decision report.TaskDecision) *TaskAttempt {
		run := &TaskAttempt{ID: "check-run", Task: "check", TaskKey: check.TaskKey(), Definition: report.AttemptPlanTask(check),
			Inputs:   inputs,
			Launches: []AttemptLaunch{{Number: 1, Placement: &report.Placement{Repository: repository, PullRequest: 7, Revision: reviewed}}}}
		if decision != "" {
			run.Decision = decision
			run.Report = &report.Receipt{ID: "check-report", Launch: 1, Facts: report.Facts{Verdict: "pass", Commit: reviewed}}
		}
		return run
	}
	pull := func(head string) []TaskPull {
		return []TaskPull{{Repository: repository, Number: 7, Head: head, State: "open"}}
	}
	for _, tc := range []struct {
		name    string
		tasks   []PlanTask
		check   *TaskSlot
		run     *TaskAttempt
		revoked bool
		pulls   []TaskPull
		pending bool
		state   string
	}{
		{name: "an attester that has not run holds the pass", tasks: []PlanTask{work, check},
			check: checkSlot(TaskSlot{Ready: true, LaunchReady: true}), pending: true, state: "passed"},
		{name: "an attester's pass on the passing attempt ends the task", tasks: []PlanTask{work, check},
			check: checkSlot(TaskSlot{Attempt: "check-run"}), run: checkRun(attests("work-run-2"), report.TaskPass), state: "done"},
		// A pass over work's first attempt does not stand once work's result is its second attempt:
		// inputStillStands (task_standing.go) reads an input that is not its slot's result as standing
		// only for a fix check of it at the same commit, which work-run-2 is not.
		{name: "an attester's pass over an earlier attempt still holds the pass", tasks: []PlanTask{work, check},
			check: checkSlot(TaskSlot{Attempt: "check-run"}), run: checkRun(attests("work-run-1"), report.TaskPass),
			pending: true, state: "passed"},
		// The reviewer passed with work as a plain need, and a plan edit then added the attests edge.
		// Its pass stands, so it is never taken again: nothing is left to attest work.
		{name: "an attests edge added over a standing pass that took the attempt as a need holds nothing", tasks: []PlanTask{work, check},
			check: checkSlot(TaskSlot{Attempt: "check-run"}), run: checkRun([]AttemptInput{{Attempt: "work-run-2"}}, report.TaskPass),
			state: "done"},
		{name: "a removed attests edge whose attester still runs holds the pass", tasks: []PlanTask{work, unattesting},
			check: checkSlot(TaskSlot{Attempt: "check-run"}), run: checkRun(attests("work-run-2"), ""), pending: true, state: "passed"},
		{name: "a delegated attester holds nothing", tasks: []PlanTask{work, delegated},
			check: checkSlot(TaskSlot{}), state: "done"},
		{name: "a review that waits at a head its pull request has left holds nothing", tasks: []PlanTask{work, check},
			check: checkSlot(TaskSlot{Attempt: "check-run"}), run: checkRun(attests("work-run-2"), report.TaskWaiting),
			pulls: pull("9e8d7c6b9e8d7c6b9e8d7c6b9e8d7c6b9e8d7c6b"), state: "done"},
		{name: "a review that waits at its pull request's current head holds the pass", tasks: []PlanTask{work, check},
			check: checkSlot(TaskSlot{Attempt: "check-run"}), run: checkRun(attests("work-run-2"), report.TaskWaiting),
			pulls: pull(reviewed), pending: true, state: "passed"},
		{name: "an attester the fold revoked holds nothing", tasks: []PlanTask{work, check},
			check: checkSlot(TaskSlot{Attempt: "check-run"}), run: checkRun(attests("work-run-2"), ""), revoked: true, state: "done"},
		// A release clears the slot's attempt before it reports (OpenTask), and the task takes
		// another attempt over work's pass.
		{name: "an attester released before it reported holds the pass", tasks: []PlanTask{work, check},
			check: checkSlot(TaskSlot{}), run: checkRun(attests("work-run-2"), ""), pending: true, state: "passed"},
		{name: "an attester whose decision went stale holds the pass", tasks: []PlanTask{work, check},
			check: checkSlot(TaskSlot{Attempt: "check-run"}), run: checkRun(attests("work-run-2"), report.TaskStale),
			pending: true, state: "passed"},
		{name: "a cancelled attester holds nothing", tasks: []PlanTask{work, check},
			check: checkSlot(TaskSlot{Cancelled: true}), state: "done"},
		{name: "a closed attester holds nothing", tasks: []PlanTask{work, check},
			check: checkSlot(TaskSlot{ClosedAt: &closed}), state: "done"},
		{name: "an attester completed without a commit holds nothing", tasks: []PlanTask{work, check},
			check: checkSlot(TaskSlot{CompletedWithoutCommit: true}), state: "done"},
		{name: "a task with no attester is done at its pass", tasks: []PlanTask{work}, state: "done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &TaskWorkflow{
				TaskWorkflow: report.TaskWorkflow{
					Issue: "EXAMPLE-1", Open: true,
					Tasks: []TaskSlot{{ID: "work", Key: work.TaskKey(), Attempt: "work-run-2"}},
					Attempts: []TaskAttempt{
						{ID: "work-run-1", Task: "work", TaskKey: work.TaskKey(), Definition: report.AttemptPlanTask(work), Decision: report.TaskPass,
							Report: &report.Receipt{ID: "work-report-1", Launch: 1, Facts: report.Facts{Verdict: "pass", Commit: earlier}}},
						{ID: "work-run-2", Task: "work", TaskKey: work.TaskKey(), Definition: report.AttemptPlanTask(work), Previous: "work-run-1",
							Decision: report.TaskPass, Report: &report.Receipt{ID: "work-report-2", Launch: 1, Facts: report.Facts{Verdict: "pass", Commit: reviewed}}},
					},
					PullRequests: tc.pulls,
				},
				Plan:      &Plan{ID: "plan-1", Tasks: tc.tasks},
				byTaskKey: map[string]taskSlotState{work.TaskKey(): {index: 0}},
				bySlug:    map[string]int{},
				byAttempt: map[string]taskAttemptState{"work-run-1": {index: 0}, "work-run-2": {index: 1}},
			}
			for i, task := range tc.tasks {
				w.bySlug[task.ID] = i
			}
			if tc.check != nil {
				w.Tasks = append(w.Tasks, *tc.check)
				w.byTaskKey[check.TaskKey()] = taskSlotState{index: len(w.Tasks) - 1}
			}
			if tc.run != nil {
				w.Attempts = append(w.Attempts, *tc.run)
				w.byAttempt[tc.run.ID] = taskAttemptState{index: len(w.Attempts) - 1, revokedByFold: tc.revoked}
			}
			w.deriveAttempts()
			slot := w.Slot(work.TaskKey())
			if pending := w.AttestationPending(slot, w.Attempt("work-run-2")); pending != tc.pending {
				t.Fatalf("AttestationPending = %t, want %t", pending, tc.pending)
			}
			w.ProjectGoalTasks()
			if slot := w.Slot(work.TaskKey()); slot.State != tc.state {
				t.Fatalf("the board reads work %q, want %q", slot.State, tc.state)
			}
		})
	}
}

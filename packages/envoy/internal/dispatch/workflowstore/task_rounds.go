package workflowstore

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

// TaskFailureTargets names the attested input attempts that a failing report
// failed, or the attempt itself when it attests none. It refuses a named task
// that is not an attested input, or one named twice. A generated or converted
// merger fails only the work it merges (MergedWork), named by slug or task key
// or not at all.
func TaskFailureTargets(w *TaskWorkflow, a *TaskAttempt, named []string) ([]string, bool) {
	if source := w.MergedWork(a); source != nil {
		return []string{source.ID}, len(named) == 0 || len(named) == 1 && (named[0] == source.Task || named[0] == source.TaskKey)
	}
	targets := make([]string, 0, len(a.Inputs))
	for _, edge := range a.Inputs {
		if edge.Attests {
			targets = append(targets, edge.Attempt)
		}
	}
	if len(targets) == 0 {
		targets = append(targets, a.ID)
	}
	if len(named) == 0 {
		return targets, len(targets) == 1
	}
	failed := make([]string, 0, len(named))
	for _, slug := range named {
		i := slices.IndexFunc(targets, func(id string) bool { return w.Attempt(id).Task == slug })
		if i < 0 || slices.Contains(failed, targets[i]) {
			return nil, false
		}
		failed = append(failed, targets[i])
	}
	return failed, true
}

func unionTaskIDs(to, from []string) []string {
	for _, id := range from {
		if !slices.Contains(to, id) {
			to = append(to, id)
		}
	}
	return to
}

func taskIDOverlap(a, b []string) bool {
	return slices.ContainsFunc(a, func(id string) bool { return slices.Contains(b, id) })
}

// TestingResult is what a testing task's decision read: the commit whose checks decide it and, at a
// failure, each applicable check, other than CI, that did not pass there. Other tasks give none.
// Failed holds the attested inputs whose own pull requests hold a failed check. Traced is false when
// a pull request that holds a failed check, or one whose checks could still fail, is the own pull
// request of no attested input.
type TestingResult struct {
	Head      string
	NotPassed []string
	Failed    []string
	Traced    bool
}

// TestingFailureTargets names the attested inputs a failed test fails: those its report names, or
// else those whose own pull requests hold the failed checks. A failure the checks cannot trace, in
// a report that names no task, fails the test's one target; with several attested inputs nothing
// shows which of them failed, so it fails none and is not valid.
func TestingFailureTargets(w *TaskWorkflow, a *TaskAttempt, named []string, tested TestingResult) ([]string, bool) {
	if len(named) != 0 {
		return TaskFailureTargets(w, a, named)
	}
	if !tested.Traced {
		targets, single := TaskFailureTargets(w, a, nil)
		if !single {
			return nil, false
		}
		return targets, true
	}
	if len(tested.Failed) != 0 {
		return tested.Failed, true
	}
	targets, _ := TaskFailureTargets(w, a, nil)
	return targets, true
}

// UntracedTestFailure is a current tester report whose failure returns no task: Checks failed at
// Head, no attested input owns the failure, and the report names no failed task.
type UntracedTestFailure struct {
	Attempt *TaskAttempt
	Head    string
	Checks  []string
}

// UntracedTestFailures lists the current reports of tests that attest several tasks whose checks
// failed where no attested input owns the failure, in a report that names no failed task. Such a
// report returns no task: the task stays in testing until its checks change or a later report
// names the tasks it failed.
func (w *TaskWorkflow) UntracedTestFailures() []UntracedTestFailure {
	if !w.Open {
		return nil
	}
	var failures []UntracedTestFailure
	for i := range w.Attempts {
		a := &w.Attempts[i]
		latest := a.LatestLaunch()
		if !a.Current || a.Report == nil || len(a.Report.FailedTasks) != 0 || !w.TaskForAttempt(a).Testing() ||
			latest == nil || latest.Placement == nil || latest.Retired || uint64(latest.Number) != a.Report.Launch ||
			w.HeldRetro(a) || w.testingDecisionFinal(a) || !w.testingInputsMatchPlan(a) {
			continue
		}
		if _, single := TaskFailureTargets(w, a, nil); single {
			continue
		}
		decision, _, tested := w.TestingDecision(a, latest.Placement, testedHead(a, latest.Placement))
		if decision == report.TaskFail && !tested.Traced {
			failures = append(failures, UntracedTestFailure{Attempt: a, Head: tested.Head, Checks: tested.NotPassed})
		}
	}
	return failures
}

// reportFailureTargets names the attested inputs that a's failed report fails, as its decision chose them.
func (w *TaskWorkflow) reportFailureTargets(a *TaskAttempt) ([]string, bool) {
	launch := a.LatestLaunch()
	if !w.TaskForAttempt(a).Testing() || launch == nil || launch.Placement == nil || uint64(launch.Number) != a.Report.Launch {
		return TaskFailureTargets(w, a, a.Report.FailedTasks)
	}
	_, _, tested := w.TestingDecision(a, launch.Placement, testedHead(a, launch.Placement))
	return TestingFailureTargets(w, a, a.Report.FailedTasks, tested)
}

// RecordTaskDecision records a report's decision and the failure round it opens.
// It is the one recorder for a live report, a settled check and an import. A
// failed delivered input records a defect against the receipt; when every failed
// input was delivered, the decision stands as a pass while the attempt and its
// inputs stay current, except for a production check.
func (w *TaskWorkflow) RecordTaskDecision(ctx context.Context, tx pgx.Tx, a *TaskAttempt, r report.Receipt, decision report.TaskDecision, serial int64, failed []string, tested TestingResult) error {
	var unmerged []string
	delivered := false
	_, production := w.ProductionSource(a)
	if decision == report.TaskFail {
		id := a.ID
		if err := w.startMergerReturn(ctx, tx, a, failed); err != nil {
			return err
		}
		// Starting the held fix may grow w.Attempts, so the attempt is read again.
		if fresh := w.Attempt(id); fresh != nil {
			a = fresh
		}
		for _, target := range failed {
			input := w.Attempt(target)
			if input == nil {
				continue
			}
			defect, err := w.recordDeliveredDefect(ctx, tx, input, r.ID)
			if err != nil {
				return err
			}
			if defect {
				delivered = true
			} else if input.Current || input.PassStands ||
				w.byAttempt[input.ID].decision == report.TaskPass && w.TaskResultAttempt(w.Slot(input.TaskKey)) == input {
				unmerged = unionTaskIDs(unmerged, []string{target})
			} else if index := slices.IndexFunc(w.FailureRounds, func(round TaskFailureRound) bool {
				return slices.Contains(round.Failed, target) && slices.Contains(round.Members, a.ID)
			}); index >= 0 {
				round := w.FailureRounds[index]
				unmerged = unionTaskIDs(unmerged, []string{target})
				if slot := w.Slot(input.TaskKey); slot != nil {
					if fix := w.Attempt(slot.Attempt); fix != nil && fix.FixCheck != "" &&
						fix.Report != nil && !fix.Delivered && slices.Contains(round.Members, fix.ID) {
						unmerged = unionTaskIDs(unmerged, []string{fix.ID})
					}
				}
			}
		}
	}
	if !production && delivered && len(unmerged) == 0 && a.Current && w.InputsCurrent(a) {
		decision = report.TaskPass
	}
	var failedAttempts []string
	if decision == report.TaskFail {
		failedAttempts = append([]string{}, failed...)
	}
	if _, err := tx.Exec(ctx, `update workflow_run_reports set task_decision = $2, check_serial = nullif($3, 0),
		tested_commit = coalesce(nullif($4, ''), tested_commit), checks_not_passed = $5,
		failed_attempts = $6::text[]::uuid[] where id = $1`,
		r.ID, decision, serial, tested.Head, tested.NotPassed, failedAttempts); err != nil {
		return err
	}
	a.Report, a.Decision, a.CheckSerial, a.ChecksNotPassed = &r, decision, serial, tested.NotPassed
	state := w.byAttempt[a.ID]
	state.failedAttempts = failedAttempts
	w.byAttempt[a.ID] = state
	if tested.Head != "" {
		a.TestedCommit = tested.Head
	}
	if len(unmerged) > 0 && a.Current {
		if err := w.captureFailureRound(ctx, tx, a, r.ID, unmerged); err != nil {
			return err
		}
	}
	if err := w.FinishFailureRounds(ctx, tx); err != nil {
		return err
	}
	if err := TaskReadinessChanged(ctx, tx, w.Plan, []string{w.Slot(a.TaskKey).ID}); err != nil {
		return err
	}
	if decision == report.TaskPass {
		return w.syncMergeDutySlots(ctx, tx, a)
	}
	return nil
}

func (w *TaskWorkflow) recordDeliveredDefect(ctx context.Context, tx pgx.Tx, attempt *TaskAttempt, receipt string) (bool, error) {
	if attempt == nil || !attempt.Delivered {
		return false, nil
	}
	_, err := tx.Exec(ctx, `insert into workflow_task_defects (issue_key, attempt, receipt) values ($1, $2, $3) on conflict do nothing`,
		w.Issue, attempt.ID, receipt)
	return true, err
}

func (w *TaskWorkflow) captureFailureRound(ctx context.Context, tx pgx.Tx, a *TaskAttempt, receipt string, failed []string) error {
	r := TaskFailureRound{Members: []string{a.ID}, Failed: failed, Reports: []string{receipt}, Inputs: []string{}, Released: []string{}}
	for _, edge := range a.Inputs {
		if edge.Attests {
			r.Inputs = append(r.Inputs, edge.Attempt)
		}
	}
	if len(r.Inputs) == 0 {
		r.Inputs = append(r.Inputs, failed...)
	}
	for i := range w.Attempts {
		other := &w.Attempts[i]
		if other.ID == a.ID || !other.Current || other.Report != nil || !PlanTask(other.Definition).Checking() {
			continue
		}
		if latest := other.LatestLaunch(); latest != nil && !latest.Retired && slices.ContainsFunc(other.Inputs, func(in AttemptInput) bool {
			return in.Attests && slices.Contains(r.Inputs, in.Attempt)
		}) {
			r.Members = append(r.Members, other.ID)
		}
	}
	joined := make(map[string]bool)
	for again := true; again; {
		again = false
		for _, old := range w.FailureRounds {
			if joined[old.ID] || !taskIDOverlap(old.Members, r.Members) && !taskIDOverlap(old.Failed, r.Failed) {
				continue
			}
			if r.ID == "" {
				r.ID = old.ID
			}
			joined[old.ID], again = true, true
			r.Members = unionTaskIDs(r.Members, old.Members)
			r.Inputs = unionTaskIDs(r.Inputs, old.Inputs)
			r.Failed = unionTaskIDs(r.Failed, old.Failed)
			r.Reports = unionTaskIDs(r.Reports, old.Reports)
			r.Released = unionTaskIDs(r.Released, old.Released)
		}
	}
	if err := w.saveFailureRound(ctx, tx, r); err != nil {
		return err
	}
	w.FailureRounds = slices.DeleteFunc(w.FailureRounds, func(old TaskFailureRound) bool { return joined[old.ID] })
	if r.ID == "" {
		if err := tx.QueryRow(ctx, `select id::text from workflow_task_failure_rounds
			where issue_key = $1 and finished_at is null and $2::uuid = any(reports)`, w.Issue, receipt).Scan(&r.ID); err != nil {
			return err
		}
	}
	for id := range joined {
		if id != r.ID {
			if _, err := tx.Exec(ctx, `update workflow_task_failure_rounds set finished_at = clock_timestamp(), merged_into = $3
				where issue_key = $1 and id = $2`, w.Issue, id, r.ID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `update workflow_task_ci_failures set round = $3 where issue_key = $1 and round = $2`,
				w.Issue, id, r.ID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `update workflow_task_attempts set failure_round = $3 where issue_key = $1 and failure_round = $2`,
				w.Issue, id, r.ID); err != nil {
				return err
			}
			for i := range w.CIFailures {
				if w.CIFailures[i].Round == id {
					w.CIFailures[i].Round = r.ID
				}
			}
		}
	}
	w.FailureRounds = append(w.FailureRounds, r)
	var changed []string
	for _, id := range r.Failed {
		input := w.Attempt(id)
		if slot := w.Slot(input.TaskKey); selectedAttempt(slot, input) && slot.ClosedAt != nil {
			changed = append(changed, slot.ID)
		}
	}
	for _, task := range w.Plan.Tasks {
		if slices.ContainsFunc(task.Attests, func(slug string) bool {
			return w.roundAttestsTask(r, slug)
		}) {
			changed = append(changed, task.ID)
		}
	}
	return TaskReadinessChanged(ctx, tx, w.Plan, changed)
}

func (w *TaskWorkflow) saveFailureRound(ctx context.Context, tx pgx.Tx, r TaskFailureRound) error {
	if r.ID == "" {
		_, err := tx.Exec(ctx, `insert into workflow_task_failure_rounds (issue_key, inputs, members, failed, reports, released)
			values ($1, $2::text[]::uuid[], $3::text[]::uuid[], $4::text[]::uuid[], $5::text[]::uuid[], $6::text[]::uuid[])`,
			w.Issue, r.Inputs, r.Members, r.Failed, r.Reports, r.Released)
		return err
	}
	_, err := tx.Exec(ctx, `update workflow_task_failure_rounds set inputs = $3::text[]::uuid[], members = $4::text[]::uuid[],
		failed = $5::text[]::uuid[], reports = $6::text[]::uuid[], released = $7::text[]::uuid[] where issue_key = $1 and id = $2`,
		w.Issue, r.ID, r.Inputs, r.Members, r.Failed, r.Reports, r.Released)
	return err
}

// FinishFailureRounds reopens failed, undelivered work only once all owed checks have settled.
func (w *TaskWorkflow) FinishFailureRounds(ctx context.Context, tx pgx.Tx) error {
	var changed []string
	var finished []string
	for _, r := range w.FailureRounds {
		waiting := false
		for _, id := range r.Members {
			a := w.Attempt(id)
			if a == nil {
				continue
			}
			slot := w.Slot(a.TaskKey)
			if slot == nil || slot.Cancelled {
				continue
			}
			if slices.Contains(r.Released, id) && (a.Report == nil || a.Decision == "waiting") {
				if !slices.Contains(r.Members, slot.Attempt) || slices.Contains(r.Released, slot.Attempt) {
					waiting = true
				}
				continue
			}
			// R25: the round waits only for running checks. A review that reported a pass at a head
			// its pull request has left waits for CI evidence that can never arrive, so it does not
			// hold the round.
			if a.Report == nil || a.Decision == report.TaskWaiting && !w.reviewPassAtALeftHead(a) {
				waiting = true
				continue
			}
			r.Reports = unionTaskIDs(r.Reports, []string{a.Report.ID})
		}
		if err := w.saveFailureRound(ctx, tx, r); err != nil {
			return err
		}
		if waiting {
			continue
		}
		for _, id := range r.Failed {
			a := w.Attempt(id)
			slot := w.Slot(a.TaskKey)
			task := w.PlanTask(slot.ID)
			if w.Open && selectedAttempt(slot, a) && slot.ClosedAt == nil && task != nil && task.TaskKey() == slot.Key && !a.Delivered {
				attempt, err := w.newTaskAttempt(ctx, tx, slot, *task, a.TeamRun, a.TeamProject, a.Inputs, "")
				if err != nil {
					return err
				}
				if err := w.linkRound(ctx, tx, attempt, r.ID); err != nil {
					return err
				}
				slot.Attempt = attempt
				changed = append(changed, slot.ID)
			} else if w.releasedTaskAttempt(slot) == a {
				changed = append(changed, slot.ID)
			}
			if slot.Attempt == id && slot.ClosedAt != nil && !slot.Cancelled && w.byAttempt[a.ID].decision == report.TaskPass && !a.Delivered {
				if _, err := tx.Exec(ctx, `update workflow_run_reports set task_decision = 'stale' where id = $1`, a.Report.ID); err != nil {
					return err
				}
				a.Decision, a.PassStands = report.TaskStale, false
				w.rememberTaskDecision(a.ID, report.TaskStale)
				changed = append(changed, slot.ID)
			}
			if w.byTaskKey[slot.Key].resultAttempt == id && !slot.Cancelled && !a.Delivered {
				if _, err := tx.Exec(ctx, `update workflow_task_slots set result_attempt = null
					where issue_key = $1 and task_key = $2 and result_attempt = $3`, w.Issue, slot.Key, id); err != nil {
					return err
				}
				w.setSlotResultAttempt(slot, "")
				a.PassStands = false
				changed = append(changed, slot.ID)
			}
		}
		if _, err := tx.Exec(ctx, `update workflow_task_failure_rounds set finished_at = clock_timestamp() where issue_key = $1 and id = $2`, w.Issue, r.ID); err != nil {
			return err
		}
		finished = append(finished, r.ID)
		for _, task := range w.Plan.Tasks {
			if slices.ContainsFunc(task.Attests, func(slug string) bool {
				return w.roundAttestsTask(r, slug)
			}) {
				changed = append(changed, task.ID)
			}
		}
	}
	w.FailureRounds = slices.DeleteFunc(w.FailureRounds, func(round TaskFailureRound) bool {
		return slices.Contains(finished, round.ID)
	})
	return TaskReadinessChanged(ctx, tx, w.Plan, changed)
}

func (w *TaskWorkflow) roundAttestsTask(r TaskFailureRound, slug string) bool {
	task := w.PlanTask(slug)
	return task != nil && slices.ContainsFunc(r.Inputs, func(id string) bool {
		return w.Attempt(id).TaskKey == task.TaskKey()
	})
}

func (w *TaskWorkflow) linkRound(ctx context.Context, tx pgx.Tx, attempt, round string) error {
	_, err := tx.Exec(ctx, `update workflow_task_attempts set failure_round = $3 where issue_key = $1 and id = $2`, w.Issue, attempt, round)
	return err
}

func (w *TaskWorkflow) releasedTaskAttempt(slot *TaskSlot) *TaskAttempt {
	if slot.Attempt != "" || slot.ReleaseID == "" || slot.ClosedAt != nil || slot.Cancelled {
		return nil
	}
	return w.ReleaseOwner(slot)
}

package workflowstore

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

// TaskFailureTargets names the attested input attempts that a failing report
// failed, or the attempt itself when it attests none. It refuses a named task
// that is not an attested input, or one named twice. A generated merger fails
// only the work it merges, named by slug or task key or not at all.
func TaskFailureTargets(w *TaskWorkflow, a *TaskAttempt, named []string) ([]string, bool) {
	if source := w.MergerSource(a); source != nil {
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

// RecordTaskDecision records a report's decision and the failure round it opens.
// It is the one recorder for a live report, a settled check and an import. A
// failed delivered input records a defect against the receipt; when every failed
// input was delivered, the decision stands as a pass while the attempt and its
// inputs stay current, except for a production check.
func (w *TaskWorkflow) RecordTaskDecision(ctx context.Context, tx pgx.Tx, a *TaskAttempt, r report.Receipt, decision report.TaskDecision, serial int64, failed []string) error {
	var unmerged []string
	delivered := false
	_, production := w.ProductionSource(a)
	if decision == report.TaskFail {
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
			} else if slices.ContainsFunc(w.FailureRounds, func(round TaskFailureRound) bool {
				return slices.Contains(round.Members, a.ID) && (slices.Contains(round.Failed, target) ||
					slices.ContainsFunc(w.CIFailures, func(failure TaskCIFailure) bool {
						return failure.Round == round.ID && failure.Source == target
					}))
			}) {
				unmerged = unionTaskIDs(unmerged, []string{target})
			}
		}
	}
	if !production && delivered && len(unmerged) == 0 && a.Current && w.InputsCurrent(a) {
		decision = report.TaskPass
	}
	if _, err := tx.Exec(ctx, `update workflow_run_reports set task_decision = $2, check_serial = nullif($3, 0),
		failed_input_attempts = $4::text[]::uuid[] where id = $1`, r.ID, decision, serial, failed); err != nil {
		return err
	}
	a.Report, a.Decision, a.CheckSerial = &r, decision, serial
	a.FailedInputs = failed
	w.rememberTaskDecision(a.ID, decision)
	if len(unmerged) > 0 && a.Current {
		if err := w.captureFailureRound(ctx, tx, a, r.ID, unmerged); err != nil {
			return err
		}
	}
	settle := w
	if a.Current && decision == report.TaskPass && PlanTask(a.Definition).ProducesWork() &&
		slices.ContainsFunc(w.Checks, func(set TaskCheckSet) bool {
			return set.Head == r.Commit && slices.ContainsFunc(set.Checks, failedTaskCI)
		}) {
		// A producer receipt can supply the first immutable pull binding.
		stored, err := ReadTaskWorkflow(ctx, tx, w.Issue)
		if err != nil {
			return err
		}
		if err := stored.capturePublishedTaskCI(ctx, tx, func(_, head string) bool { return head == r.Commit }); err != nil {
			return err
		}
		settle = stored
	}
	if err := settle.FinishFailureRounds(ctx, tx); err != nil {
		return err
	}
	w.FailureRounds = settle.FailureRounds
	return TaskReadinessChanged(ctx, tx, w.Plan, []string{w.Slot(a.TaskKey).ID})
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
	for _, failure := range w.CIFailures {
		if failure.Fix == a.ID && slices.ContainsFunc(w.FailureRounds, func(round TaskFailureRound) bool { return round.ID == failure.Round }) {
			r.ID = failure.Round
			break
		}
	}
	for _, edge := range a.Inputs {
		if edge.Attests {
			r.Inputs = append(r.Inputs, edge.Attempt)
		}
	}
	if len(r.Inputs) == 0 {
		r.Inputs = append(r.Inputs, failed...)
	}
	if !slices.ContainsFunc(w.FailureRounds, func(round TaskFailureRound) bool {
		return round.ID == r.ID || slices.Contains(round.Members, a.ID) || taskIDOverlap(round.Failed, r.Failed)
	}) {
		r.Members = append(r.Members, w.confirmedRoundChecks(a.ID, r.Inputs)...)
	}
	return w.mergeFailureRound(ctx, tx, r)
}

func (w *TaskWorkflow) mergeFailureRound(ctx context.Context, tx pgx.Tx, r TaskFailureRound) error {
	joined := make(map[string]bool)
	for again := true; again; {
		again = false
		for _, old := range w.FailureRounds {
			if joined[old.ID] || old.ID != r.ID && !taskIDOverlap(old.Members, r.Members) && !taskIDOverlap(old.Failed, r.Failed) {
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
			r.ObservedCI = append(r.ObservedCI, old.ObservedCI...)
		}
	}
	if err := w.saveFailureRound(ctx, tx, &r); err != nil {
		return err
	}
	w.FailureRounds = slices.DeleteFunc(w.FailureRounds, func(old TaskFailureRound) bool { return joined[old.ID] })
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

func (w *TaskWorkflow) saveFailureRound(ctx context.Context, tx pgx.Tx, r *TaskFailureRound) error {
	observed := r.ObservedCI
	if observed == nil {
		observed = []report.TaskCIRoundSubject{}
	}
	if r.ID == "" {
		return tx.QueryRow(ctx, `insert into workflow_task_failure_rounds (issue_key, inputs, members, failed, reports, released, observed_ci)
			values ($1, $2::text[]::uuid[], $3::text[]::uuid[], $4::text[]::uuid[], $5::text[]::uuid[], $6::text[]::uuid[], $7::jsonb)
			returning id::text`, w.Issue, r.Inputs, r.Members, r.Failed, r.Reports, r.Released, observed).Scan(&r.ID)
	}
	_, err := tx.Exec(ctx, `update workflow_task_failure_rounds set inputs = $3::text[]::uuid[], members = $4::text[]::uuid[],
		failed = $5::text[]::uuid[], reports = $6::text[]::uuid[], released = $7::text[]::uuid[], observed_ci = $8::jsonb
		where issue_key = $1 and id = $2`, w.Issue, r.ID, r.Inputs, r.Members, r.Failed, r.Reports, r.Released, observed)
	return err
}

// FinishFailureRounds records settled evidence and retires rounds with no remaining failed work.
func (w *TaskWorkflow) FinishFailureRounds(ctx context.Context, tx pgx.Tx) error {
	var changed []string
	var finished []string
	for i := range w.FailureRounds {
		r := &w.FailureRounds[i]
		reports, waiting := w.failureRoundReports(*r)
		failed := r.Failed
		for _, failure := range w.CIFailures {
			if failure.Round == r.ID && slices.Contains(r.Failed, failure.Source) && w.currentRoundFailure(*r, failure.Fix) {
				failed = unionTaskIDs(failed, []string{failure.Fix})
			}
		}
		if !slices.Equal(r.Reports, reports) || !slices.Equal(r.Failed, failed) {
			r.Reports, r.Failed = reports, failed
			if err := w.saveFailureRound(ctx, tx, r); err != nil {
				return err
			}
		}
		pending := w.roundHasCurrentCI(*r)
		supersededCI := !pending && len(r.ObservedCI) != 0 && len(r.Failed) == 0 &&
			!slices.ContainsFunc(w.CIFailures, func(failure TaskCIFailure) bool { return failure.Round == r.ID })
		if waiting && !supersededCI {
			continue
		}
		pending = pending || slices.ContainsFunc(w.CIFailures, func(failure TaskCIFailure) bool {
			fix := w.Attempt(failure.Fix)
			return failure.Round == r.ID && fix != nil && fix.Current && fix.Report == nil
		})
		for _, id := range r.Failed {
			a := w.Attempt(id)
			if a == nil {
				continue
			}
			slot := w.Slot(a.TaskKey)
			if slot == nil {
				continue
			}
			task := w.PlanTask(slot.ID)
			if w.Open && selectedAttempt(slot, a) && slot.ClosedAt == nil &&
				task != nil && task.TaskKey() == slot.Key && !a.Delivered && w.currentRoundFailure(*r, a.ID) {
				pending = true
			} else if w.releasedTaskAttempt(slot) == a {
				changed = append(changed, slot.ID)
			}
			if slot.Attempt == id && slot.ClosedAt != nil && !slot.Cancelled && a.Report != nil &&
				w.byAttempt[a.ID].decision == report.TaskPass && !a.Delivered {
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
		if pending {
			continue
		}
		if _, err := tx.Exec(ctx, `update workflow_task_failure_rounds set finished_at = clock_timestamp() where issue_key = $1 and id = $2`, w.Issue, r.ID); err != nil {
			return err
		}
		finished = append(finished, r.ID)
		for _, task := range w.Plan.Tasks {
			if slices.ContainsFunc(task.Attests, func(slug string) bool {
				return w.roundAttestsTask(*r, slug)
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

func (w *TaskWorkflow) failedInOpenRound(attempt string) bool {
	return slices.ContainsFunc(w.FailureRounds, func(round TaskFailureRound) bool {
		return slices.Contains(round.Failed, attempt)
	})
}

func (w *TaskWorkflow) failureRoundReports(round TaskFailureRound) ([]string, bool) {
	reports := slices.Clone(round.Reports)
	waiting := false
	for _, id := range round.Members {
		a := w.Attempt(id)
		if a == nil {
			waiting = true
			continue
		}
		slot := w.Slot(a.TaskKey)
		if (slot == nil || slot.Cancelled) && (a.Report == nil || a.Decision == report.TaskWaiting) {
			continue
		}
		if slot != nil && slices.Contains(round.Released, id) && (a.Report == nil || a.Decision == report.TaskWaiting) {
			waiting = waiting || !slices.Contains(round.Members, slot.Attempt) || slices.Contains(round.Released, slot.Attempt)
			continue
		}
		if a.Report == nil || a.Decision == report.TaskWaiting && !w.reviewPassAtALeftHead(a) {
			waiting = true
			continue
		}
		reports = unionTaskIDs(reports, []string{a.Report.ID})
	}
	slices.Sort(reports)
	return reports, waiting
}

func (w *TaskWorkflow) retryRound(previous *TaskAttempt, basis *report.TaskRetry) (string, error) {
	for _, round := range w.FailureRounds {
		if round.ID != basis.Round {
			continue
		}
		if basis.CI != nil && !roundObservedCI(round, previous.ID, *basis.CI) ||
			basis.CI == nil && !slices.Contains(round.Failed, previous.ID) {
			continue
		}
		reports, waiting := w.failureRoundReports(round)
		if len(reports) == 0 || !slices.Equal(reports, basis.Reports) ||
			basis.CI == nil && (waiting || !w.currentRoundFailure(round, previous.ID)) {
			return "", ErrTaskStale
		}
		return round.ID, nil
	}
	return "", ErrTaskStale
}

func (w *TaskWorkflow) currentRoundFailure(round TaskFailureRound, target string) bool {
	return slices.ContainsFunc(round.Members, func(id string) bool {
		return w.roundMemberFailure(round, w.Attempt(id), target)
	})
}

func (w *TaskWorkflow) roundMemberFailure(round TaskFailureRound, member *TaskAttempt, target string) bool {
	if member == nil || member.Report == nil || member.Decision != report.TaskFail {
		return false
	}
	inputs := member.FailedInputs
	if inputs == nil {
		var valid bool
		inputs, valid = TaskFailureTargets(w, member, member.Report.FailedTasks)
		if !valid {
			return false
		}
	}
	if w.InputsCurrent(member) {
		return slices.Contains(inputs, target)
	}
	fix := w.Attempt(target)
	return fix != nil && fix.Current && fix.Report != nil && !fix.Delivered &&
		slices.ContainsFunc(w.CIFailures, func(failure TaskCIFailure) bool {
			return failure.Round == round.ID && failure.Fix == target && fix.Previous == failure.Source &&
				slices.Contains(inputs, failure.Source) && w.inputsCurrentWithFix(member, failure.Source, fix)
		})
}

func (w *TaskWorkflow) roundCIFix(round, source, fix string) bool {
	return slices.ContainsFunc(w.CIFailures, func(failure TaskCIFailure) bool {
		return failure.Round == round && failure.Source == source && failure.Fix == fix
	})
}

func (w *TaskWorkflow) confirmedRoundChecks(opener string, inputs []string) []string {
	var members []string
	for i := range w.Attempts {
		other := &w.Attempts[i]
		if other.ID == opener || !other.Current || !PlanTask(other.Definition).Checking() {
			continue
		}
		launch := other.LatestLaunch()
		if launch == nil || launch.Session == "" || launch.Retired ||
			other.Report == nil && (launch.EndedAt != nil || launch.ScopeEndedAt != nil) ||
			other.Report != nil && other.Decision != report.TaskWaiting {
			continue
		}
		if slices.ContainsFunc(other.Inputs, func(in AttemptInput) bool {
			return in.Attests && slices.Contains(inputs, in.Attempt)
		}) {
			members = append(members, other.ID)
		}
	}
	return members
}

func (w *TaskWorkflow) roundAttestsTask(r TaskFailureRound, slug string) bool {
	task := w.PlanTask(slug)
	return task != nil && slices.ContainsFunc(r.Inputs, func(id string) bool {
		a := w.Attempt(id)
		return a != nil && a.TaskKey == task.TaskKey()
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

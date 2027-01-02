package workflowstore

import (
	"context"
	"fmt"
	"iter"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

func (w *TaskWorkflow) taskLaunchEnds(key string) (active, recorded []LaunchEnd) {
	active, recorded = []LaunchEnd{}, []LaunchEnd{}
	for _, attempt := range w.Attempts {
		if attempt.TaskKey != key {
			continue
		}
		for _, launch := range attempt.Launches {
			end := LaunchEnd{Attempt: attempt.ID, Number: launch.Number, Result: launch.EndResult}
			if !launch.Retired {
				active = append(active, end)
			} else if end.Result != "" {
				recorded = append(recorded, end)
			}
		}
	}
	return active, recorded
}

func (w *TaskWorkflow) retiredOutsideLaunchesWithoutEnd(slot *TaskSlot) []LaunchEnd {
	held := w.Attempt(slot.Attempt)
	if held == nil || held.TeamIssue == "" || held.TeamIssue == w.Issue {
		return nil
	}
	var pending []LaunchEnd
	for attempt, launch := range w.custodyLaunches(held) {
		if launch.Retired && launch.ScopeEndedAt == nil {
			pending = append(pending, LaunchEnd{Attempt: attempt.ID, Number: launch.Number})
		}
	}
	return pending
}

func (w *TaskWorkflow) custodyLaunches(held *TaskAttempt) iter.Seq2[*TaskAttempt, *AttemptLaunch] {
	return func(yield func(*TaskAttempt, *AttemptLaunch) bool) {
		for attempt := held; attempt != nil; attempt = w.outsideCustodyPredecessor(attempt) {
			for i := range attempt.Launches {
				if !yield(attempt, &attempt.Launches[i]) {
					return
				}
			}
			if attempt.TeamIssue == "" || attempt.TeamIssue == w.Issue {
				return
			}
		}
	}
}

// HasUnendedLaunch reports whether execution can outlast closure of an attempt's custody.
func (w *TaskWorkflow) HasUnendedLaunch(held *TaskAttempt) bool {
	outside := held.TeamIssue != "" && held.TeamIssue != w.Issue
	for _, launch := range w.custodyLaunches(held) {
		if launch.ScopeEndedAt == nil && (outside || !launch.Retired && launch.EndedAt == nil) {
			return true
		}
	}
	return false
}

func (w *TaskWorkflow) outsideCustodyPredecessor(attempt *TaskAttempt) *TaskAttempt {
	// Older rows used Previous for both replacement and fresh grants.
	previous := attempt.Previous
	if custody := w.byAttempt[attempt.ID].custodyPrevious; custody != nil {
		previous = *custody
	}
	prior := w.Attempt(previous)
	if prior == nil || w.byAttempt[prior.ID].custodyReleased || prior.TaskKey != attempt.TaskKey ||
		!taskTeamMatches(prior.TeamRun, prior.TeamProject, attempt.TeamRun, attempt.TeamProject) ||
		!taskAuthorityMatches(prior.Authority, attempt.Authority) {
		return nil
	}
	return prior
}

// ReleaseOwner is the attempt whose team holds or last held the slot's custody.
func (w *TaskWorkflow) ReleaseOwner(slot *TaskSlot) *TaskAttempt {
	if a := w.Attempt(slot.Attempt); a != nil {
		return a
	}
	for i := len(w.Attempts) - 1; i >= 0; i-- {
		if w.Attempts[i].TaskKey == slot.Key {
			return &w.Attempts[i]
		}
	}
	return nil
}

func (w *TaskWorkflow) SelectedTaskSlot(key string) *TaskSlot {
	if task := w.Plan.TaskByKey(key); task != nil && task.BlockID == key {
		key = task.TaskKey()
	}
	slot := w.Slot(key)
	if slot == nil || w.Plan == nil || key == PlanningTaskKey {
		return nil
	}
	if duty, generated := generatedTaskOf(key); generated {
		if duty.role == generatedProduction {
			if w.ReleaseOwner(slot) != nil {
				return slot
			}
			return nil
		}
		source, _ := w.generatedSource(duty)
		if source == nil {
			return nil
		}
		return slot
	}
	if task := w.PlanTask(slot.ID); task != nil && task.TaskKey() == key {
		return slot
	}
	return nil
}

// CloseTask freezes the exact attempt and tells the caller which launches to end.
// The caller has checked that it may release the slot.
func (w *TaskWorkflow) CloseTask(ctx context.Context, tx pgx.Tx, slot *TaskSlot, releaseID string) (TaskRelease, bool, error) {
	active, _ := w.taskLaunchEnds(slot.Key)
	result := TaskRelease{Task: slot.Key, ReleaseID: slot.ReleaseID, ClosedAt: slot.ClosedAt,
		Launches: active, RetiredWithoutEnd: w.retiredOutsideLaunchesWithoutEnd(slot), ScopeEndCensus: true}
	if slot.Cancelled {
		return result, false, ErrTaskStale
	}
	if slot.ClosedAt != nil || releaseID != "" && slot.ReleaseID == releaseID {
		return result, false, nil
	}
	if err := tx.QueryRow(ctx, `update workflow_task_slots
		set closed_at = clock_timestamp(), release_id = coalesce(nullif($3::text, '')::uuid, gen_random_uuid())
		where issue_key = $1 and task_key = $2 returning closed_at, release_id::text`, w.Issue, slot.Key, releaseID).
		Scan(&result.ClosedAt, &result.ReleaseID); err != nil {
		return result, false, err
	}
	return result, true, w.custodyChanged(ctx, tx, slot)
}

// TaskStopProofLaunches names the launches for which a person must provide an exact binding.
func (w *TaskWorkflow) TaskStopProofLaunches(closed TaskRelease) []LaunchEnd {
	var result []LaunchEnd
	for _, end := range slices.Concat(closed.Launches, closed.RetiredWithoutEnd) {
		if launch := w.outsideLaunchWithoutScopeEnd(end); launch != nil {
			if binding := w.launchBinding(end.Attempt, launch.Number); binding != "" {
				end.BindingID = binding
				result = append(result, end)
			}
		}
	}
	return result
}

func (w *TaskWorkflow) outsideLaunchWithoutScopeEnd(end LaunchEnd) *AttemptLaunch {
	a := w.Attempt(end.Attempt)
	if a == nil || a.TeamIssue == "" || a.TeamIssue == w.Issue {
		return nil
	}
	for i := range a.Launches {
		launch := &a.Launches[i]
		if launch.Number == end.Number && launch.ScopeEndedAt == nil {
			return launch
		}
	}
	return nil
}

// OpenTask clears custody only for the same release and exact launch-end proof.
// The caller has checked that it may release the slot.
func (w *TaskWorkflow) OpenTask(ctx context.Context, tx pgx.Tx, slot *TaskSlot, releaseID string, ended []LaunchEnd, personAttested bool) (TaskRelease, bool, error) {
	result := TaskRelease{Task: slot.Key, ReleaseID: slot.ReleaseID, Launches: []LaunchEnd{}}
	if slot.Cancelled || slot.ReleaseID != releaseID {
		return result, false, ErrTaskStale
	}
	if slot.ClosedAt == nil {
		return result, false, nil
	}
	held := w.Attempt(slot.Attempt)
	outsideOnCancelledIssue := w.cancelledClose && held != nil && held.TeamIssue != "" && held.TeamIssue != w.Issue
	if !w.Open && !outsideOnCancelledIssue {
		return result, false, ErrTaskIssueClosed
	}
	retired := w.retiredOutsideLaunchesWithoutEnd(slot)
	if !personAttested && len(retired) != 0 {
		return result, false, fmt.Errorf("%w: a retired outside launch needs an exact recorded end", ErrTaskStale)
	}
	actual, recorded := w.taskLaunchEnds(slot.Key)
	if ended == nil || len(actual)+len(retired) != len(ended) {
		return result, false, fmt.Errorf("%w: the end proof must name each launch that requires an end", ErrTaskStale)
	}
	for _, end := range actual {
		if personAttested {
			if err := w.acceptPersonTaskStop(ctx, tx, end, ended, false); err != nil {
				return result, false, err
			}
			continue
		}
		attempt := w.Attempt(end.Attempt)
		if attempt == nil {
			return result, false, ErrTaskStale
		}
		launch, err := ReadTaskLaunchExecution(ctx, tx, w.Issue, end.Attempt, end.Number)
		if err != nil {
			return result, false, err
		}
		outside := attempt.TeamIssue != "" && attempt.TeamIssue != w.Issue
		if outside && launch.ScopeEnd == nil {
			return result, false, fmt.Errorf("%w: a confirmed outside launch needs an exact recorded end", ErrTaskStale)
		}
		if launch.BindingID != "" && (outside || launch.EndedAt != nil) && slices.Contains(ended, end) {
			continue
		}
		end.BindingID = launch.BindingID
		if end.BindingID == "" || !slices.Contains(ended, end) {
			return result, false, fmt.Errorf("%w: a confirmed launch is missing from the end proof", ErrTaskStale)
		}
	}
	for _, end := range retired {
		if err := w.acceptPersonTaskStop(ctx, tx, end, ended, true); err != nil {
			return result, false, err
		}
	}
	result.Launches = recorded
	return result, true, w.clearTaskCustody(ctx, tx, slot, "")
}

// HandBackTask ends a team's custody of a task whose launch never started, and leaves the slot
// open for a fresh take in the same write. The slot is never closed, so no reader sees a stop.
// launch names the attempt the team holds, the one launch it reserved and that launch's binding
// ID. Dispatch either holds that launch unregistered, with the same binding and a recorded
// not-started end, or never received it, and then holds no binding to compare. Any other state
// refuses with ErrTaskHandbackMismatch and writes nothing; the team then closes the task. A
// replay after the hand back answers the same release and changes nothing.
func (w *TaskWorkflow) HandBackTask(ctx context.Context, tx pgx.Tx, slot *TaskSlot, releaseID string, launch LaunchEnd) (TaskRelease, bool, error) {
	result := TaskRelease{Task: slot.Key, ReleaseID: releaseID, Launches: []LaunchEnd{}, ScopeEndCensus: true}
	if slot.Cancelled {
		return result, false, ErrTaskStale
	}
	if slot.Attempt == "" && slot.ClosedAt == nil && slot.ReleaseID == releaseID {
		return result, false, nil
	}
	if slot.ClosedAt != nil || slot.Attempt != launch.Attempt {
		return result, false, fmt.Errorf("%w: the task is closed or another attempt holds it", ErrTaskHandbackMismatch)
	}
	if len(w.retiredOutsideLaunchesWithoutEnd(slot)) != 0 {
		return result, false, fmt.Errorf("%w: a retired launch of the team has no recorded end", ErrTaskHandbackMismatch)
	}
	active, _ := w.taskLaunchEnds(slot.Key)
	switch {
	case len(active) == 0:
		held := w.Attempt(launch.Attempt)
		if held == nil || slices.ContainsFunc(held.Launches, func(saved AttemptLaunch) bool { return saved.Number >= launch.Number }) {
			return result, false, fmt.Errorf("%w: Dispatch holds launch %d or a later one of the attempt", ErrTaskHandbackMismatch, launch.Number)
		}
	case len(active) == 1 && active[0].Attempt == launch.Attempt && active[0].Number == launch.Number:
		stored, err := ReadTaskLaunchExecution(ctx, tx, w.Issue, launch.Attempt, launch.Number)
		if err != nil {
			return result, false, err
		}
		if stored.BindingID != launch.BindingID || stored.Session != "" || stored.ScopeEnd == nil || stored.ScopeEnd.Kind != report.TaskScopeNotStarted {
			return result, false, fmt.Errorf("%w: the launch has another binding, has started, or has no recorded not-started end", ErrTaskHandbackMismatch)
		}
		result.Launches = active
	default:
		return result, false, fmt.Errorf("%w: the task's launches are not the one launch named", ErrTaskHandbackMismatch)
	}
	return result, true, w.clearTaskCustody(ctx, tx, slot, releaseID)
}

// clearTaskCustody retires every launch of the task and frees the slot for a fresh take, keeping
// an accepted result. A non-empty releaseID names the release in the same write. It never closes
// the slot.
func (w *TaskWorkflow) clearTaskCustody(ctx context.Context, tx pgx.Tx, slot *TaskSlot, releaseID string) error {
	if _, err := tx.Exec(ctx, retireLaunchesSQL, w.Issue, []string{slot.Key}); err != nil {
		return err
	}
	kept := w.byTaskKey[slot.Key].resultAttempt
	// The releasing team's view of dependencies cannot erase an accepted result, nor a passing review
	// that waits only for its checks: SettleReviewChecks decides that exact receipt.
	if held := w.Attempt(slot.Attempt); slot.Key != PlanningTaskKey && held != nil &&
		(w.byAttempt[held.ID].decision == report.TaskPass || held.Delivered || w.reviewAwaitsChecks(held)) {
		kept = held.ID
	}
	if err := w.releaseSlot(ctx, tx, slot, kept, releaseID); err != nil {
		return err
	}
	if err := w.FinishFailureRounds(ctx, tx); err != nil {
		return err
	}
	return w.custodyChanged(ctx, tx, slot)
}

func (w *TaskWorkflow) releaseSlot(ctx context.Context, tx pgx.Tx, slot *TaskSlot, kept, releaseID string) error {
	if _, err := tx.Exec(ctx, `update workflow_task_slots set closed_at = null, attempt = null, result_attempt = nullif($3::text, '')::uuid,
			release_id = coalesce(nullif($4::text, '')::uuid, release_id)
		where issue_key = $1 and task_key = $2`, w.Issue, slot.Key, kept, releaseID); err != nil {
		return err
	}
	for i := range w.FailureRounds {
		r := &w.FailureRounds[i]
		if slices.Contains(r.Members, slot.Attempt) && !slices.Contains(r.Released, slot.Attempt) {
			r.Released = append(r.Released, slot.Attempt)
			if err := w.saveFailureRound(ctx, tx, *r); err != nil {
				return err
			}
		}
	}
	if held := w.Attempt(slot.Attempt); held != nil {
		held.Current = false
	}
	slot.Attempt, slot.ClosedAt = "", nil
	if releaseID != "" {
		slot.ReleaseID = releaseID
	}
	w.setSlotResultAttempt(slot, kept)
	return nil
}

func (w *TaskWorkflow) acceptPersonTaskStop(ctx context.Context, tx pgx.Tx, end LaunchEnd, ended []LaunchEnd, requireBinding bool) error {
	if w.Attempt(end.Attempt) == nil {
		return ErrTaskStale
	}
	if launch := w.outsideLaunchWithoutScopeEnd(end); launch != nil {
		end.BindingID = w.launchBinding(end.Attempt, launch.Number)
		requireBinding = true
	}
	if !slices.Contains(ended, end) || requireBinding && end.BindingID == "" {
		return fmt.Errorf("%w: verified stop must name the exact outside launch and binding", ErrTaskStale)
	}
	if requireBinding {
		tag, err := tx.Exec(ctx, `update workflow_run_launches
			set scope_end = jsonb_build_object('kind', 'attested', 'at', transaction_timestamp()),
			    ended_at = coalesce(ended_at, transaction_timestamp())
			where issue_key = $1 and run_id = $2 and launch = $3 and binding_id = $4::uuid and scope_end is null`,
			w.Issue, end.Attempt, end.Number, end.BindingID)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrTaskStale
		}
		return err
	}
	return nil
}

func (w *TaskWorkflow) custodyChanged(ctx context.Context, tx pgx.Tx, slot *TaskSlot) error {
	if slot.Key == PlanningTaskKey {
		_, err := tx.Exec(ctx, `update workflow_task_slots set readiness_revision = readiness_revision + 1
			where issue_key = $1 and task_key = $2`, w.Issue, slot.Key)
		return err
	}
	return TaskReadinessChanged(ctx, tx, w.Plan, []string{slot.ID})
}

package workflowstore

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

// CloseProjectTaskExact checks the original census before closing a held slot.
// The caller holds the issue lock for the check, Close, and receipt write.
func (w *TaskWorkflow) CloseProjectTaskExact(ctx context.Context, tx pgx.Tx, slot *TaskSlot, releaseID string,
	expected []report.TaskExactReleaseLaunch, close func() (TaskRelease, bool, error),
) (TaskRelease, bool, error) {
	if slot.Cancelled || slot.Attempt == "" || releaseID == "" || expected == nil {
		return TaskRelease{}, false, ErrTaskStale
	}
	stored, aborted, err := w.projectTaskReleaseReceipts(ctx, tx, slot, releaseID)
	if err != nil {
		return TaskRelease{}, false, err
	}
	if len(aborted) != 0 {
		return TaskRelease{}, false, ErrTaskStale
	}
	if slot.ClosedAt != nil {
		if slot.ReleaseID != releaseID {
			return TaskRelease{}, false, ErrTaskStale
		}
		var receipt TaskRelease
		if len(stored) == 0 || json.Unmarshal(stored, &receipt) != nil || receipt.Task != slot.Key ||
			receipt.ReleaseID != releaseID || receipt.ClosedAt == nil || !receipt.ClosedAt.Equal(*slot.ClosedAt) ||
			!projectCloseCensusMatches(expected, receipt.Launches, receipt.RetiredWithoutEnd) {
			return TaskRelease{}, false, ErrTaskStale
		}
		return receipt, false, nil
	}
	active, _ := w.taskLaunchEnds(slot.Key)
	retired := w.retiredOutsideLaunchesWithoutEnd(slot)
	owner := w.Attempt(slot.Attempt)
	if owner == nil {
		return TaskRelease{}, false, ErrTaskStale
	}
	for _, census := range [][]LaunchEnd{active, retired} {
		for i := range census {
			end := &census[i]
			attempt := w.Attempt(end.Attempt)
			if attempt == nil || attempt.TeamRun != owner.TeamRun || attempt.TeamProject != owner.TeamProject {
				return TaskRelease{}, false, ErrTaskStale
			}
			end.BindingID = w.launchBinding(end.Attempt, end.Number)
		}
	}
	if !projectCloseCensusMatches(expected, active, retired) {
		return TaskRelease{}, false, ErrTaskStale
	}
	receipt, changed, err := close()
	if err != nil {
		return TaskRelease{}, false, err
	}
	if !changed || receipt.ReleaseID != releaseID || receipt.ClosedAt == nil {
		return TaskRelease{}, false, ErrTaskStale
	}
	receipt.Launches, receipt.RetiredWithoutEnd = active, retired
	encoded, err := json.Marshal(receipt)
	if err != nil {
		return TaskRelease{}, false, err
	}
	written, err := tx.Exec(ctx, `update workflow_task_attempts set task = jsonb_set(task, '{project_release_close}', $4::jsonb)
		where issue_key = $1 and task_key = $2 and id = $3 and (task->'project_release_close' is null
			or task->'project_release_aborts' ? (task->'project_release_close'->>'release_id'))`,
		w.Issue, slot.Key, slot.Attempt, encoded)
	if err != nil {
		return TaskRelease{}, false, err
	}
	if written.RowsAffected() != 1 {
		return TaskRelease{}, false, ErrTaskStale
	}
	return receipt, true, nil
}

func (w *TaskWorkflow) projectTaskReleaseReceipts(ctx context.Context, tx pgx.Tx, slot *TaskSlot, release string) ([]byte, []byte, error) {
	var closed, aborted []byte
	err := tx.QueryRow(ctx, `select task->'project_release_close', task->'project_release_aborts'->($4::text)
		from workflow_task_attempts where issue_key = $1 and task_key = $2 and id = $3`,
		w.Issue, slot.Key, slot.Attempt, release).Scan(&closed, &aborted)
	return closed, aborted, err
}

// AbortProjectTaskRelease restores only the still-live launches in the original exact Close.
func (w *TaskWorkflow) AbortProjectTaskRelease(ctx context.Context, tx pgx.Tx, slot *TaskSlot, input report.ProjectTaskAbortInput) (report.ProjectTaskAbortReceipt, bool, error) {
	var none report.ProjectTaskAbortReceipt
	if slot.Cancelled || slot.ReleaseRequired || slot.Attempt != input.Attempt || slot.ReleaseID != input.ReleaseID || len(input.Launches) == 0 {
		return none, false, ErrTaskStale
	}
	closed, aborted, err := w.projectTaskReleaseReceipts(ctx, tx, slot, input.ReleaseID)
	if err != nil {
		return none, false, err
	}
	receipt := report.ProjectTaskAbortReceipt{Task: slot.Key, ReleaseID: input.ReleaseID, RestoredAttempt: input.Attempt}
	if slot.ClosedAt == nil {
		var original report.ProjectTaskAbortInput
		if len(aborted) == 0 || json.Unmarshal(aborted, &original) != nil ||
			original.ProjectTaskReleaseIdentity != input.ProjectTaskReleaseIdentity ||
			original.ReleaseID != input.ReleaseID || len(original.Launches) != len(input.Launches) {
			return none, false, ErrTaskStale
		}
		for _, launch := range original.Launches {
			if !slices.Contains(input.Launches, launch) {
				return none, false, ErrTaskStale
			}
		}
		return receipt, false, nil
	}
	var original TaskRelease
	if len(aborted) != 0 || len(closed) == 0 || json.Unmarshal(closed, &original) != nil ||
		original.Task != slot.Key || original.ReleaseID != input.ReleaseID || original.ClosedAt == nil ||
		!original.ClosedAt.Equal(*slot.ClosedAt) || !original.ScopeEndCensus || len(original.RetiredWithoutEnd) != 0 ||
		len(original.Launches) != len(input.Launches) {
		return none, false, ErrTaskStale
	}
	active, _ := w.taskLaunchEnds(slot.Key)
	if len(active) != len(original.Launches) {
		return none, false, ErrTaskStale
	}
	for _, end := range active {
		binding := w.launchBinding(end.Attempt, end.Number)
		if end.Attempt != input.Attempt || end.Result != "" || binding == "" ||
			!slices.ContainsFunc(original.Launches, func(launch LaunchEnd) bool {
				return launch.Attempt == end.Attempt && launch.Number == end.Number && launch.BindingID == binding
			}) {
			return none, false, ErrTaskStale
		}
		launch, err := ReadTaskLaunchExecution(ctx, tx, w.Issue, end.Attempt, end.Number)
		if err != nil {
			return none, false, err
		}
		if launch.EndedAt != nil || launch.ScopeEnd != nil || launch.BindingID != binding || launch.Session == "" ||
			!slices.Contains(input.Launches, report.ProjectTaskReleaseLaunch{
				Attempt: end.Attempt, Number: end.Number, BindingID: binding, Session: launch.Session,
			}) {
			return none, false, ErrTaskStale
		}
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return none, false, err
	}
	written, err := tx.Exec(ctx, `update workflow_task_attempts set task = jsonb_set(task, '{project_release_aborts}',
		coalesce(task->'project_release_aborts', '{}'::jsonb) || jsonb_build_object($4::text, $5::jsonb))
		where issue_key = $1 and task_key = $2 and id = $3`, w.Issue, slot.Key, slot.Attempt, input.ReleaseID, encoded)
	if err != nil {
		return none, false, err
	}
	if written.RowsAffected() != 1 {
		return none, false, ErrTaskStale
	}
	written, err = tx.Exec(ctx, `update workflow_task_slots set closed_at = null
		where issue_key = $1 and task_key = $2 and attempt = $3 and release_id = $4 and closed_at is not null`,
		w.Issue, slot.Key, input.Attempt, input.ReleaseID)
	if err != nil {
		return none, false, err
	}
	if written.RowsAffected() != 1 {
		return none, false, ErrTaskStale
	}
	slot.ClosedAt = nil
	return receipt, true, w.custodyChanged(ctx, tx, slot)
}

func projectCloseCensusMatches(expected []report.TaskExactReleaseLaunch, active, retired []LaunchEnd) bool {
	if active == nil || len(expected) != len(active)+len(retired) {
		return false
	}
	remaining := make(map[report.TaskExactReleaseLaunch]bool, len(expected))
	for _, launch := range expected {
		if launch.Attempt == "" || launch.Number <= 0 || launch.BindingID == "" || remaining[launch] {
			return false
		}
		remaining[launch] = true
	}
	for _, census := range []struct {
		launches []LaunchEnd
		retired  bool
	}{{active, false}, {retired, true}} {
		for _, launch := range census.launches {
			key := report.TaskExactReleaseLaunch{Attempt: launch.Attempt, Number: launch.Number,
				BindingID: launch.BindingID, RetiredWithoutEnd: census.retired}
			if !remaining[key] {
				return false
			}
			delete(remaining, key)
		}
	}
	return len(remaining) == 0
}

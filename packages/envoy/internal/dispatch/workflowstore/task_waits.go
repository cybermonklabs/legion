package workflowstore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const taskWaitRows = `select w.id::text, a.task_key, w.attempt::text, w.launch, w.session, w.waiting_on,
	w.wake_at, w.declared_at, w.ended_at, w.wake_on
	from workflow_task_waits w
	join workflow_task_attempts a on a.issue_key = w.issue_key and a.id = w.attempt
	where w.issue_key = $1`

func scanTaskWait(row pgx.Row) (report.TaskWait, error) {
	var wait report.TaskWait
	err := row.Scan(&wait.ID, &wait.Task, &wait.Attempt, &wait.Launch, &wait.Session, &wait.WaitingOn,
		&wait.WakeAt, &wait.DeclaredAt, &wait.EndedAt, &wait.WakeOn)
	return wait, err
}

func (w *TaskWorkflow) taskWaitCurrent(wait report.TaskWait) bool {
	attempt := w.Attempt(wait.Attempt)
	if wait.EndedAt != nil || attempt == nil || attempt.TaskKey != wait.Task || !w.LaunchAllowed(attempt) {
		return false
	}
	launch := attempt.LatestLaunch()
	return launch != nil && !launch.Retired && uint64(launch.Number) == wait.Launch && launch.Session == wait.Session
}

func (w *TaskWorkflow) TaskWaits(ctx context.Context, q store.Queryer) ([]report.TaskWait, error) {
	rows, err := q.Query(ctx, taskWaitRows+` order by w.declared_at, w.id`, w.Issue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (report.TaskWait, error) {
		wait, err := scanTaskWait(row)
		wait.Current = err == nil && w.taskWaitCurrent(wait)
		return wait, err
	})
}

func (w *TaskWorkflow) DeclareTaskWait(ctx context.Context, tx pgx.Tx, id string, in report.TaskWaitDeclaration, now time.Time) (report.TaskWait, bool, error) {
	wait, err := scanTaskWait(tx.QueryRow(ctx, taskWaitRows+` and w.id = $2::uuid`, w.Issue, id))
	if err == nil {
		if wait.Attempt != in.Attempt || wait.Launch != in.Launch || wait.Session != in.Session ||
			wait.WaitingOn != in.WaitingOn || !wait.WakeAt.Equal(in.WakeAt) || !sameTaskWaitSignal(wait.WakeOn, in.WakeOn) {
			return report.TaskWait{}, false, ErrTaskStale
		}
		wait.Current = w.taskWaitCurrent(wait)
		return wait, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return report.TaskWait{}, false, err
	}
	if _, err := tx.Exec(ctx, `update workflow_task_waits set ended_at = $4
		where issue_key = $1 and attempt = $2::uuid and launch = $3 and ended_at is null`,
		w.Issue, in.Attempt, in.Launch, now); err != nil {
		return report.TaskWait{}, false, err
	}
	if _, err := tx.Exec(ctx, `insert into workflow_task_waits
		(issue_key, id, attempt, launch, session, waiting_on, wake_at, declared_at, wake_on)
		values ($1, $2::uuid, $3::uuid, $4, $5, $6, $7, $8, $9)`,
		w.Issue, id, in.Attempt, in.Launch, in.Session, in.WaitingOn, in.WakeAt, now, in.WakeOn); err != nil {
		return report.TaskWait{}, false, err
	}
	wait, err = scanTaskWait(tx.QueryRow(ctx, taskWaitRows+` and w.id = $2::uuid`, w.Issue, id))
	wait.Current = err == nil && w.taskWaitCurrent(wait)
	return wait, err == nil, err
}

func sameTaskWaitSignal(left, right *report.TaskWaitSignal) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}

func (w *TaskWorkflow) EndTaskWait(ctx context.Context, tx pgx.Tx, id string, proof report.TaskWaitProof, now time.Time) (report.TaskWait, bool, error) {
	wait, err := scanTaskWait(tx.QueryRow(ctx, taskWaitRows+` and w.id = $2::uuid`, w.Issue, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return wait, false, ErrTaskMissing
	}
	if err != nil {
		return wait, false, err
	}
	if wait.Task != proof.Task || wait.Attempt != proof.Attempt || wait.Launch != proof.Launch || wait.Session != proof.Session {
		return report.TaskWait{}, false, ErrTaskStale
	}
	if wait.EndedAt != nil {
		return wait, false, nil
	}
	if _, err := tx.Exec(ctx, `update workflow_task_waits set ended_at = $3 where issue_key = $1 and id = $2::uuid`,
		w.Issue, id, now); err != nil {
		return report.TaskWait{}, false, err
	}
	wait.EndedAt = &now
	return wait, true, nil
}

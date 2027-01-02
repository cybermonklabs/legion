package workflowstore

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const taskWaitRows = `select w.id::text, a.task_key, w.attempt::text, w.launch, w.session, w.waiting_on,
	w.wake_at, w.own_job, w.declared_at, w.ended_at, coalesce(w.end_reason, '')
	from workflow_task_waits w
	join workflow_task_attempts a on a.issue_key = w.issue_key and a.id = w.attempt
	where w.issue_key = $1`

func scanTaskWait(row pgx.Row) (report.TaskWait, error) {
	var wait report.TaskWait
	err := row.Scan(&wait.ID, &wait.Task, &wait.Attempt, &wait.Launch, &wait.Session, &wait.WaitingOn,
		&wait.WakeAt, &wait.OwnJob, &wait.DeclaredAt, &wait.EndedAt, &wait.EndReason)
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

const laterTaskWait = `select exists (select from workflow_task_waits
	where issue_key = $1 and attempt = $2::uuid and launch = $3 and id > $4::uuid
	and substr(id::text, 15, 1) = '7' and substr($4::uuid::text, 15, 1) = '7')`

// DeclaredTaskWait is what DeclareTaskWait committed: the wait, whether its row changed, whether that change first
// declared it, and each earlier wait of the same launch that the first declaration ended, as stored.
type DeclaredTaskWait struct {
	Wait     report.TaskWait
	Changed  bool
	Created  bool
	Replaced []report.TaskWait
}

// DeclareTaskWait declares the wait id or repeats its declaration. A first declaration ends every standing wait of
// the same launch. An ID of version 7 names the time at which the agent made the wait, so a wait that comes after a
// later one of its launch is stored as ended and leaves the later one alone. Waits with other IDs stand in the order
// in which they come.
func (w *TaskWorkflow) DeclareTaskWait(ctx context.Context, tx pgx.Tx, id string, in report.TaskWaitDeclaration, now time.Time) (DeclaredTaskWait, error) {
	wait, err := scanTaskWait(tx.QueryRow(ctx, taskWaitRows+` and w.id = $2::uuid`, w.Issue, id))
	if err == nil {
		if wait.Attempt != in.Attempt || wait.Launch != in.Launch || wait.Session != in.Session ||
			wait.WaitingOn != in.WaitingOn || !wait.WakeAt.Equal(in.WakeAt) ||
			wait.OwnJob != nil && in.OwnJob != nil && *wait.OwnJob != *in.OwnJob {
			return DeclaredTaskWait{}, ErrTaskStale
		}
		learned := wait.OwnJob == nil && in.OwnJob != nil
		if learned {
			if _, err := tx.Exec(ctx, `update workflow_task_waits set own_job = $3 where issue_key = $1 and id = $2::uuid`,
				w.Issue, id, in.OwnJob); err != nil {
				return DeclaredTaskWait{}, err
			}
			wait.OwnJob = in.OwnJob
		}
		wait.Current = w.taskWaitCurrent(wait)
		return DeclaredTaskWait{Wait: wait, Changed: learned}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return DeclaredTaskWait{}, err
	}
	var late bool
	if err := tx.QueryRow(ctx, laterTaskWait, w.Issue, in.Attempt, in.Launch, id).Scan(&late); err != nil {
		return DeclaredTaskWait{}, err
	}
	var endedAt *time.Time
	var endReason *string
	var ended []string
	if late {
		endedAt, endReason = &now, new(string(report.WaitEndInterrupted))
	} else {
		rows, err := tx.Query(ctx, `update workflow_task_waits set ended_at = $4
			where issue_key = $1 and attempt = $2::uuid and launch = $3 and ended_at is null
			returning id::text`,
			w.Issue, in.Attempt, in.Launch, now)
		if err != nil {
			return DeclaredTaskWait{}, err
		}
		if ended, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return DeclaredTaskWait{}, err
		}
	}
	if _, err := tx.Exec(ctx, `insert into workflow_task_waits
		(issue_key, id, attempt, launch, session, waiting_on, wake_at, own_job, declared_at, ended_at, end_reason)
		values ($1, $2::uuid, $3::uuid, $4, $5, $6, $7, $8, $9, $10, $11)`,
		w.Issue, id, in.Attempt, in.Launch, in.Session, in.WaitingOn, in.WakeAt, in.OwnJob, now, endedAt, endReason); err != nil {
		return DeclaredTaskWait{}, err
	}
	declared := DeclaredTaskWait{Changed: true, Created: true}
	if declared.Wait, err = scanTaskWait(tx.QueryRow(ctx, taskWaitRows+` and w.id = $2::uuid`, w.Issue, id)); err != nil {
		return DeclaredTaskWait{}, err
	}
	declared.Wait.Current = w.taskWaitCurrent(declared.Wait)
	if len(ended) == 0 {
		return declared, nil
	}
	rows, err := tx.Query(ctx, taskWaitRows+` and w.id = any($2::text[]::uuid[]) order by w.declared_at, w.id`, w.Issue, ended)
	if err != nil {
		return DeclaredTaskWait{}, err
	}
	if declared.Replaced, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (report.TaskWait, error) {
		return scanTaskWait(row)
	}); err != nil {
		return DeclaredTaskWait{}, err
	}
	return declared, nil
}

func ReadTaskWaitAttemptIdentity(ctx context.Context, q store.Queryer, issue, attempt string) (task, project, teamRun string, err error) {
	err = q.QueryRow(ctx, `select task_key, team_project, team_run::text
		from workflow_task_attempts where issue_key = $1 and id = $2`, issue, attempt).
		Scan(&task, &project, &teamRun)
	return
}

// WorkerTaskWaitReply reads the accepted reply for this exact worker declaration.
func WorkerTaskWaitReply(ctx context.Context, tx pgx.Tx, issue, id string, proof report.TaskWaitProof, digest []byte) ([]byte, error) {
	var attempt, session string
	var launch uint64
	var keptDigest, reply []byte
	err := tx.QueryRow(ctx, `select attempt::text, launch, session, worker_request_digest, worker_reply
		from workflow_task_waits where issue_key = $1 and id = $2::uuid`, issue, id).
		Scan(&attempt, &launch, &session, &keptDigest, &reply)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if attempt != proof.Attempt || launch != proof.Launch || session != proof.Session || !bytes.Equal(keptDigest, digest) {
		return nil, ErrTaskStale
	}
	return reply, nil
}

// KeepWorkerTaskWaitReply saves the first response in the transaction that declares the wait.
func KeepWorkerTaskWaitReply(ctx context.Context, tx pgx.Tx, issue, id string, digest, reply []byte) error {
	kept, err := tx.Exec(ctx, `update workflow_task_waits set worker_request_digest = $3, worker_reply = $4
		where issue_key = $1 and id = $2::uuid and worker_reply is null`, issue, id, digest, reply)
	if err == nil && kept.RowsAffected() != 1 {
		return ErrTaskStale
	}
	return err
}

func (w *TaskWorkflow) EndTaskWait(ctx context.Context, tx pgx.Tx, id string, end report.TaskWaitEnd, now time.Time) (report.TaskWait, bool, error) {
	wait, err := scanTaskWait(tx.QueryRow(ctx, taskWaitRows+` and w.id = $2::uuid`, w.Issue, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return wait, false, ErrTaskMissing
	}
	if err != nil {
		return wait, false, err
	}
	if wait.Task != end.Task || wait.Attempt != end.Attempt || wait.Launch != end.Launch || wait.Session != end.Session {
		return report.TaskWait{}, false, ErrTaskStale
	}
	if wait.EndedAt != nil {
		return wait, false, nil
	}
	if _, err := tx.Exec(ctx, `update workflow_task_waits set ended_at = $3, end_reason = nullif($4, '')
		where issue_key = $1 and id = $2::uuid`, w.Issue, id, now, string(end.EndReason)); err != nil {
		return report.TaskWait{}, false, err
	}
	wait.EndedAt, wait.EndReason = &now, end.EndReason
	return wait, true, nil
}

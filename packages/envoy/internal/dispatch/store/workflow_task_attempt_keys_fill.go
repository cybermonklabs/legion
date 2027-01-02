package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

const attemptKeyTriggersAlways = `(select count(*) = 3 from pg_catalog.pg_trigger
	where tgrelid = to_regclass('public.workflow_task_attempts') and tgenabled = 'A'
	  and tgfoid = to_regprocedure('public.workflow_task_attempt_keys_write()')
	  and tgname in ('workflow_task_attempt_keys_insert', 'workflow_task_attempt_keys_update', 'workflow_task_attempt_keys_delete'))`

// WorkflowTaskAttemptKeysReadySQL checks the durable fill and the triggers maintaining it. The
// caller must first check that the progress table exists.
const WorkflowTaskAttemptKeysReadySQL = `select exists (select 1 from public.workflow_task_attempt_keys_fill where singleton and done)
	and ` + attemptKeyTriggersAlways

const attemptKeysBatchSize = 256
const attemptKeysLockTimeout = 500 * time.Millisecond
const attemptKeysFillLockName = "the workflow task attempt keys fill advisory lock"

type attemptKeyPosition struct {
	Issue pgtype.Text
	ID    pgtype.UUID
}

// FillWorkflowTaskAttemptKeys indexes attempts stored before the projection triggers were installed.
// The triggers cover later writes at every key. A finite ceiling and a cursor committed with each
// batch let a later runner resume. Drain the source locks before writing any projection rows. A
// busy source row refuses the batch immediately so the fill cannot wait behind a writer holding
// one row of the batch while that writer waits for another.
// Keep the scan in primary-key order so the limit stops the source scan before it reads the rest
// of the window. The planner can otherwise choose a bitmap scan and sort near the ceiling.
func (s *Store) FillWorkflowTaskAttemptKeys(ctx context.Context) error {
	err := s.withSessionKey(ctx, advisorystore.LockWorkflowTaskAttemptKeysFill(), advisorystore.WorkflowTaskAttemptKeysFillKey, attemptKeysFillLockName,
		func(ctx context.Context, conn *pgxpool.Conn) error {
			var maintained bool
			if err := conn.QueryRow(ctx, `select `+attemptKeyTriggersAlways).Scan(&maintained); err != nil {
				return err
			}
			if !maintained {
				return fmt.Errorf("the projection's source triggers must all be ENABLE ALWAYS")
			}
			return s.fillWorkflowTaskAttemptKeys(ctx, conn)
		})
	if err != nil {
		return fmt.Errorf("fill workflow task attempt keys: %w", err)
	}
	return nil
}

func (s *Store) fillWorkflowTaskAttemptKeys(ctx context.Context, conn *pgxpool.Conn) error {
	locking := s.locking.ForRun()
	locking.Timeout = attemptKeysLockTimeout
	for {
		var done bool
		err := locking.RetryTableConflicts(ctx, "a workflow task attempt keys fill batch", "workflow_task_attempts", func(ctx context.Context) error {
			return pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
				var err error
				done, err = fillAttemptKeyBatch(ctx, tx)
				return err
			})
		})
		if err != nil || done {
			return err
		}
	}
}

func fillAttemptKeyBatch(ctx context.Context, tx pgx.Tx) (bool, error) {
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true),
		set_config('enable_bitmapscan', 'off', true), set_config('enable_seqscan', 'off', true)`,
		attemptKeysLockTimeout.String()); err != nil {
		return false, err
	}
	var after, ceiling attemptKeyPosition
	var done bool
	if err := tx.QueryRow(ctx, `select after_issue_key, after_id, ceiling_issue_key, ceiling_id, done
		from public.workflow_task_attempt_keys_fill where singleton for update`,
	).Scan(&after.Issue, &after.ID, &ceiling.Issue, &ceiling.ID, &done); err != nil || done {
		return done, err
	}
	if !ceiling.Issue.Valid {
		return initializeAttemptKeyFill(ctx, tx)
	}

	seek := `select issue_key, id from public.workflow_task_attempts where (issue_key, id) <= ($1, $2)`
	args := []any{ceiling.Issue, ceiling.ID, attemptKeysBatchSize}
	if after.Issue.Valid {
		seek += ` and (issue_key, id) > ($4, $5)`
		args = append(args, after.Issue, after.ID)
	}
	rows, err := tx.Query(ctx, seek+` order by issue_key, id limit $3 for share nowait`, args...)
	if err != nil {
		return false, err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowToStructByPos[attemptKeyPosition])
	if err != nil {
		return false, err
	}
	if len(keys) == 0 {
		_, err := tx.Exec(ctx, `update public.workflow_task_attempt_keys_fill set done = true where singleton`)
		return true, err
	}

	first, last := keys[0], keys[len(keys)-1]
	if _, err := tx.Exec(ctx, `insert into public.workflow_task_attempt_keys
			(issue_key, id, task_id, task_key, started_at, plan_id, team_project)
		select issue_key, id, task_id, task_key, started_at, plan_id, team_project
		from public.workflow_task_attempts
		where (issue_key, id) >= ($1, $2) and (issue_key, id) <= ($3, $4)
		order by issue_key, id limit $5
		on conflict (issue_key, id) do nothing`, first.Issue, first.ID, last.Issue, last.ID, attemptKeysBatchSize); err != nil {
		return false, err
	}
	_, err = tx.Exec(ctx, `update public.workflow_task_attempt_keys_fill
		set after_issue_key = $1, after_id = $2 where singleton`, last.Issue, last.ID)
	return false, err
}

func initializeAttemptKeyFill(ctx context.Context, tx pgx.Tx) (bool, error) {
	var done bool
	err := tx.QueryRow(ctx, `with ceiling as (
		select issue_key, id from public.workflow_task_attempts order by issue_key desc, id desc limit 1
	)
	update public.workflow_task_attempt_keys_fill set
		(ceiling_issue_key, ceiling_id, done) =
		(select (select issue_key from ceiling), (select id from ceiling), not exists (select 1 from ceiling))
	where singleton returning done`).Scan(&done)
	return done, err
}

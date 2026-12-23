package delivery

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (in *Intake) recordUnreadFinalization(ctx context.Context, repo string, number int, base string, attribution *string) error {
	if base == "" {
		return nil
	}
	repo = strings.ToLower(repo)
	tx, err := in.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, refs.PullRequestHeadLock, repo, number); err != nil {
		return err
	}
	var issue string
	var task *string
	err = tx.QueryRow(ctx, `select coalesce(b.issue_key, nullif($3,'')), b.task_id
		from (values ($1::text, $2::bigint)) p(repo,number)
		left join work_pr_bindings b using (repo,number)
		where b.issue_key is not null or nullif($3,'') is not null`, repo, number, attribution).Scan(&issue, &task)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
		return err
	}
	var mode string
	var runEpoch, modeEpoch int64
	err = tx.QueryRow(ctx, `select mode,run_epoch,mode_epoch from issues i where i.key=$1
		and not exists (select 1 from work_pr_finalized where repo=$2 and number=$3)`,
		issue, repo, number).Scan(&mode, &runEpoch, &modeEpoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var fact engineevent.PullRequestFinalizedArchitect
	fact.Payload.Repo, fact.Payload.Number, fact.Payload.TaskID = repo, int64(number), task
	fact.Payload.Outcome, fact.Payload.BaseRef = "unread", base
	fact.Payload.UnreadReason = new("GitHub did not confirm the protected base")
	if _, err := tx.Exec(ctx, `insert into work_pr_finalized
		(issue_key,repo,number,task_id,outcome,base_ref,protected_base,unread_reason)
		values ($1,$2,$3,$4,'unread',$5,false,$6)`,
		issue, repo, number, task, base, fact.Payload.UnreadReason); err != nil {
		return err
	}
	row, err := events.EngineWorkEvent(model.Event{IssueKey: &issue, Type: engineevent.EngineEventPullRequestFinalized,
		Actor: finalizedActor, Payload: fact.Payload}, runEpoch, mode, modeEpoch)
	if err != nil {
		return err
	}
	event, err := in.events.Append(ctx, tx, row)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	in.events.Publish(event)
	return nil
}

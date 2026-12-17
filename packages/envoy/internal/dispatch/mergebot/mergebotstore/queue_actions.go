package mergebotstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func (s *Store) IntendQueueAction(ctx context.Context, repo string, staging uuid.UUID, number int, head, action string) (int64, error) {
	if repo == "" || staging == uuid.Nil || number <= 0 || head == "" || (action != "enqueue" && action != "dequeue") {
		return 0, errors.New("invalid queue action")
	}
	var id int64
	err := s.pool.QueryRow(ctx, `with authority as (
		select s.repo,s.id from merge_bot_stagings s
		where s.repo=$1 and s.id=$2 and s.ended_at is null and s.verdict in ('passed','lands')
		and (($5='enqueue' and s.discarded_at is null and s.landing_failure='') or
		  ($5='dequeue' and s.landing_failure<>'' and exists(select 1 from merge_bot_queue_actions e where e.repo=s.repo and e.staging=s.id and e.number=$3 and e.head=$4 and e.action='enqueue' and e.confirmed_at is not null)))
		and exists (select 1 from jsonb_array_elements(s.members) m where (m->>'number')::int=$3 and m->>'head'=$4)
		for update)
		insert into merge_bot_queue_actions(repo,staging,number,head,action)
		select $1,$2,$3,$4,$5 from authority
		on conflict(repo,staging,number,head,action) do update set head=excluded.head returning id`,
		repo, staging, number, head, action).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errors.New("queue action does not name a member of a passing in-flight staging")
	}
	return id, err
}

// IntendDrainDequeue records drain's removal of an entry a landing in flight entered: the staging
// passed and is in flight, and holds a confirmed enqueue of number at head. Drain removes the
// landing's entries without failing it, so its checks stay posted and GitHub may still merge them.
func (s *Store) IntendDrainDequeue(ctx context.Context, repo string, staging uuid.UUID, number int, head string) (int64, error) {
	if repo == "" || staging == uuid.Nil || number <= 0 || head == "" {
		return 0, errors.New("invalid drain dequeue")
	}
	var id int64
	err := s.pool.QueryRow(ctx, `with authority as (
		select s.repo,s.id from merge_bot_stagings s
		where s.repo=$1 and s.id=$2 and s.ended_at is null and s.verdict in ('passed','lands')
		and exists(select 1 from merge_bot_queue_actions e where e.repo=s.repo and e.staging=s.id and e.number=$3 and e.head=$4 and e.action='enqueue' and e.confirmed_at is not null)
		for update)
		insert into merge_bot_queue_actions(repo,staging,number,head,action)
		select $1,$2,$3,$4,'dequeue' from authority
		on conflict(repo,staging,number,head,action) do update set head=excluded.head returning id`,
		repo, staging, number, head).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errors.New("drain dequeue does not name an entry of a landing in flight")
	}
	return id, err
}

func (s *Store) ConfirmQueueAction(ctx context.Context, id int64, response string) error {
	return s.ConfirmQueueActionAt(ctx, id, response, time.Time{})
}

func (s *Store) ConfirmQueueActionAt(ctx context.Context, id int64, response string, at time.Time) error {
	var observed any
	if !at.IsZero() {
		observed = at
	}
	tag, err := s.pool.Exec(ctx, `update merge_bot_queue_actions set confirmed_at=coalesce(confirmed_at,$3::timestamptz,clock_timestamp()),response=coalesce(response,$2::jsonb)
		where id=$1 and (response is null or response=$2::jsonb)`, id, response, observed)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("queue action %d is absent or has a different receipt", id)
	}
	return nil
}

// AdoptQueueEntry records, for an enqueue whose answer was lost or holds no entry, the identity of
// the entry a queue read adopted for it (receipt names it), and confirms the enqueue at enqueuedAt
// where it is unconfirmed. An enqueue whose receipt already names another entry is refused.
func (s *Store) AdoptQueueEntry(ctx context.Context, id int64, receipt string, enqueuedAt time.Time) error {
	tag, err := s.pool.Exec(ctx, `update merge_bot_queue_actions set confirmed_at=coalesce(confirmed_at,$3::timestamptz),
		response=coalesce(response,'{}'::jsonb) || $2::jsonb
		where id=$1 and action='enqueue' and failure='' and (response is null or response->>'entry' is null or response->>'entry'=$2::jsonb->>'entry')`,
		id, receipt, enqueuedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("queue action %d is absent or names another entry", id)
	}
	return nil
}

func (s *Store) RefuseQueueAction(ctx context.Context, id int64, reason string) error {
	if reason == "" {
		return errors.New("queue refusal needs a reason")
	}
	tag, err := s.pool.Exec(ctx, `update merge_bot_queue_actions set failure=$2 where id=$1 and confirmed_at is null and (failure='' or failure=$2)`, id, reason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("queue intent cannot record this refusal")
	}
	return nil
}

func (s *Store) HeadChecksState(ctx context.Context, repo string, staging uuid.UUID) (ready, retired bool, err error) {
	err = s.pool.QueryRow(ctx, `select coalesce(bool_and(exists(
		select 1 from merge_bot_tree_checks c where c.repo=s.repo and c.staging=s.id
		and c.kind='head' and c.number=(member->>'number')::int and c.head_sha=member->>'head'
		and c.verdict='head_tested' and c.state='done' and c.conclusion='success'
		and c.check_run is not null and c.revoked_at is null)), false),
		coalesce(bool_or(exists(
		select 1 from merge_bot_tree_checks c where c.repo=s.repo and c.staging=s.id
		and c.kind='head' and c.number=(member->>'number')::int and c.head_sha=member->>'head'
		and not c.reconcile_active and c.state<>'done')), false)
		from merge_bot_stagings s cross join lateral jsonb_array_elements(s.members) member
		where s.repo=$1 and s.id=$2 and s.discarded_at is null`, repo, staging).Scan(&ready, &retired)
	return ready, retired, err
}

func (s *Store) QueueActions(ctx context.Context, repo string, staging uuid.UUID) ([]mergebot.QueueAction, error) {
	rows, err := s.pool.Query(ctx, `select id,number,head,action,intended_at,confirmed_at,failure,coalesce(response->>'entry',''),(response->>'enqueued_at')::timestamptz
		from merge_bot_queue_actions where repo=$1 and staging=$2 order by id`, repo, staging)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.QueueAction, error) {
		var action mergebot.QueueAction
		var confirmed, enqueued *time.Time
		err := row.Scan(&action.ID, &action.Number, &action.Head, &action.Action, &action.IntendedAt, &confirmed, &action.Failure, &action.Entry, &enqueued)
		if confirmed != nil {
			action.ConfirmedAt = *confirmed
		}
		if enqueued != nil {
			action.EnqueuedAt = enqueued.UTC()
		}
		return action, err
	})
}

func (s *Store) LandingFailure(ctx context.Context, repo string, staging uuid.UUID) (string, error) {
	var failure string
	err := s.pool.QueryRow(ctx, `select landing_failure from merge_bot_stagings where repo=$1 and id=$2`, repo, staging).Scan(&failure)
	return failure, err
}

func (s *Store) FailLanding(ctx context.Context, repo string, staging uuid.UUID, reason string) error {
	if reason == "" {
		return errors.New("landing failure needs a reason")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var previous string
	err = tx.QueryRow(ctx, `select landing_failure from merge_bot_stagings where repo=$1 and id=$2 and ended_at is null for update`, repo, staging).Scan(&previous)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("landing is no longer in flight")
	}
	if err != nil {
		return err
	}
	if previous != "" {
		reason = previous
	}
	if _, err := tx.Exec(ctx, `update merge_bot_stagings set landing_failure=$3 where repo=$1 and id=$2`, repo, staging, reason); err != nil {
		return err
	}
	if err := revokeStagingTx(ctx, tx, repo, staging, reason); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RecordLandingDeparture records the departure of the member whose own change ends a landing still
// in flight, once: the staging passed, so it holds no departure of that member already.
func (s *Store) RecordLandingDeparture(ctx context.Context, left mergebot.StagingLeft) error {
	_, err := s.pool.Exec(ctx, `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test)
		select $1,$2,$3,$4,$5,$6,$7,$8 where exists (select 1 from merge_bot_stagings where repo=$1 and id=$2 and ended_at is null)
		on conflict do nothing`, left.Repo, left.Staging, left.Number, left.Head, left.IssueKey, left.Reason, left.Run, left.Test)
	return err
}

func (s *Store) FinishLanding(ctx context.Context, repo string, staging uuid.UUID) (bool, error) {
	tag, err := s.pool.Exec(ctx, `update merge_bot_stagings s set ended_at=clock_timestamp()
		where s.repo=$1 and s.id=$2 and s.ended_at is null and s.discarded_at is null and s.landing_failure=''
		and s.verdict in ('passed','lands') and jsonb_array_length(s.members) =
		(select count(*) from merge_bot_queue_actions a where a.repo=s.repo and a.staging=s.id and a.action='enqueue' and a.confirmed_at is not null)`, repo, staging)
	return tag.RowsAffected() == 1, err
}

func (s *Store) RecordQueueRemoval(ctx context.Context, repo string, number int, head, reason string, at time.Time) (bool, error) {
	if repo == "" || number <= 0 || head == "" || reason == "" || strings.EqualFold(reason, "manual") || at.IsZero() {
		return false, errors.New("automatic removal needs a repository, head, non-manual reason and event time")
	}
	var id int64
	err := s.pool.QueryRow(ctx, `insert into merge_bot_queue_actions(repo,staging,number,head,action,reason,intended_at,confirmed_at)
		select e.repo,e.staging,e.number,e.head,'removed',$4,$5,$5
		from merge_bot_queue_actions e
		where e.repo=$1 and e.number=$2 and e.head=$3 and e.action='enqueue' and e.confirmed_at is not null and e.intended_at - interval '1 minute' <= $5
		order by e.intended_at desc,e.id desc limit 1
		on conflict(repo,staging,number,head,action) do update set reason=excluded.reason
		where merge_bot_queue_actions.reason=excluded.reason and merge_bot_queue_actions.confirmed_at=excluded.confirmed_at
		returning id`, repo, number, head, reason, at).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *Store) RecordObservedRemoval(ctx context.Context, repo string, staging uuid.UUID, number int, head, reason, actor string, at time.Time) (bool, error) {
	if repo == "" || number <= 0 || head == "" || reason == "" || actor == "" || at.IsZero() {
		return false, errors.New("an observed removal needs a repository, head, reason, actor and event time")
	}
	response, err := json.Marshal(map[string]string{"actor": actor})
	if err != nil {
		return false, err
	}
	var id int64
	err = s.pool.QueryRow(ctx, `insert into merge_bot_queue_actions(repo,staging,number,head,action,reason,intended_at,confirmed_at,response)
		select e.repo,e.staging,e.number,e.head,'removed',$5,$6,$6,$7::jsonb
		from merge_bot_queue_actions e
		where e.repo=$1 and e.staging=$2 and e.number=$3 and e.head=$4 and e.action='enqueue' and e.confirmed_at is not null
		on conflict(repo,staging,number,head,action) do update set reason=excluded.reason
		where merge_bot_queue_actions.reason=excluded.reason and merge_bot_queue_actions.confirmed_at=excluded.confirmed_at
		returning id`, repo, staging, number, head, reason, at, string(response)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *Store) DayQueueJournal(ctx context.Context, repo string, day time.Time) ([]mergebot.QueueJournalEntry, error) {
	end := day.AddDate(0, 0, 1)
	rows, err := s.pool.Query(ctx, `select number,head,action,reason,intended_at,confirmed_at from (
		select number,head,action,reason,intended_at,confirmed_at,id,0 as kind from merge_bot_queue_actions
		where repo=$1 and ((intended_at >= $2 and intended_at < $3) or (confirmed_at >= $2 and confirmed_at < $3))
		union all
		select number,head,'dequeue','not_journalled',intended_at,confirmed_at,id,1 from merge_bot_foreign_dequeues
		where repo=$1 and ((intended_at >= $2 and intended_at < $3) or (confirmed_at >= $2 and confirmed_at < $3))
	) j order by intended_at,kind,id`, repo, day, end)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.QueueJournalEntry, error) {
		var entry mergebot.QueueJournalEntry
		err := row.Scan(&entry.Number, &entry.Head, &entry.Action, &entry.Reason, &entry.At, &entry.ConfirmedAt)
		return entry, err
	})
}

package mergebotstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

var _ mergebot.LandStore = (*Store)(nil)

// IntendMerge journals the merge of number at head, a member of a staging that passed, is in
// flight and whose landing has not failed, with main, the commit main stood at when the bot read
// it, and answers its row: the open row of that merge where one is open.
func (s *Store) IntendMerge(ctx context.Context, repo string, staging uuid.UUID, number int, head, main string) (int64, error) {
	if repo == "" || staging == uuid.Nil || number <= 0 || head == "" || main == "" {
		return 0, errors.New("invalid merge intent")
	}
	var id int64
	err := s.pool.QueryRow(ctx, `with authority as (
		select s.repo,s.id from merge_bot_stagings s
		where s.repo=$1 and s.id=$2 and s.ended_at is null and s.verdict in ('passed','lands')
		and s.discarded_at is null and s.landing_failure=''
		and exists (select 1 from jsonb_array_elements(s.members) m where (m->>'number')::int=$3 and m->>'head'=$4)
		for update)
		insert into merge_bot_merges(repo,staging,number,head,main_sha)
		select $1,$2,$3,$4,$5 from authority
		on conflict (repo,staging,number,head) where confirmed_at is null and revoked_at is null do update set main_sha=excluded.main_sha
		returning id`, repo, staging, number, head, main).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errors.New("merge does not name a member of a passed staging whose landing is in flight")
	}
	return id, err
}

// RecordStackMerge records the asynchronous merge request of the stack whose top layer is top on
// row id.
func (s *Store) RecordStackMerge(ctx context.Context, id int64, top int, request string) error {
	if top <= 0 || request == "" {
		return errors.New("a stack merge needs its top layer and request")
	}
	tag, err := s.pool.Exec(ctx, `update merge_bot_merges set stack_top=$2,stack_request=$3 where id=$1 and confirmed_at is null and (stack_request='' or stack_request=$3)`, id, top, request)
	return oneRow(tag, err, fmt.Sprintf("merge %d is absent, confirmed, or in another stack merge", id))
}

// ConfirmMerge confirms row id's merge with the commit it made, once: a row already confirmed
// keeps its commit.
func (s *Store) ConfirmMerge(ctx context.Context, id int64, commit string) error {
	if commit == "" {
		return errors.New("a confirmed merge needs its commit")
	}
	tag, err := s.pool.Exec(ctx, `update merge_bot_merges set confirmed_at=coalesce(confirmed_at,clock_timestamp()),commit_sha=$2 where id=$1 and (commit_sha='' or commit_sha=$2)`, id, commit)
	return oneRow(tag, err, fmt.Sprintf("merge %d is absent or confirmed with another commit", id))
}

// RefuseMerge records GitHub's refusal of row id's merge.
func (s *Store) RefuseMerge(ctx context.Context, id int64, reason string) error {
	if reason == "" {
		return errors.New("a merge refusal needs a reason")
	}
	tag, err := s.pool.Exec(ctx, `update merge_bot_merges set failure=$2 where id=$1 and confirmed_at is null and (failure='' or failure=$2)`, id, reason)
	return oneRow(tag, err, fmt.Sprintf("merge %d cannot record this refusal", id))
}

// RevokeMerge records that merge-bot is failure on row id's head again.
func (s *Store) RevokeMerge(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `update merge_bot_merges set revoked_at=coalesce(revoked_at,clock_timestamp()) where id=$1`, id)
	return err
}

// oneRow is err, or absent where the update changed no row.
func oneRow(tag pgconn.CommandTag, err error, absent string) error {
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New(absent)
	}
	return nil
}

const mergeColumns = `id,staging,number,head,intended_at,confirmed_at,revoked_at,commit_sha,main_sha,stack_request,stack_top,failure`

func scanMerges(rows pgx.Rows, err error) ([]mergebot.MergeAction, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.MergeAction, error) {
		var a mergebot.MergeAction
		var confirmed, revoked *time.Time
		err := row.Scan(&a.ID, &a.Staging, &a.Number, &a.Head, &a.IntendedAt, &confirmed, &revoked, &a.Commit, &a.Main, &a.Request, &a.Top, &a.Failure)
		if confirmed != nil {
			a.ConfirmedAt = *confirmed
		}
		if revoked != nil {
			a.RevokedAt = *revoked
		}
		return a, err
	})
}

func (s *Store) Merges(ctx context.Context, repo string, staging uuid.UUID) ([]mergebot.MergeAction, error) {
	return scanMerges(s.pool.Query(ctx, `select `+mergeColumns+` from merge_bot_merges where repo=$1 and staging=$2 order by id`, repo, staging))
}

func (s *Store) UnsettledMerges(ctx context.Context, repo string) ([]mergebot.MergeAction, error) {
	return scanMerges(s.pool.Query(ctx, `select `+mergeColumns+` from merge_bot_merges where repo=$1 and confirmed_at is null and revoked_at is null order by id`, repo))
}

func (s *Store) MergesOf(ctx context.Context, repo string, numbers []int) ([]mergebot.MergeAction, error) {
	return scanMerges(s.pool.Query(ctx, `select `+mergeColumns+` from merge_bot_merges where repo=$1 and number = any($2) order by id`, repo, numbers))
}

// DayMergeJournal is every merge of repo's journal intended, confirmed or revoked on the UTC day
// of day, oldest intent first.
func (s *Store) DayMergeJournal(ctx context.Context, repo string, day time.Time) ([]mergebot.MergeAction, error) {
	start, end := dayBounds(day)
	return scanMerges(s.pool.Query(ctx, `select `+mergeColumns+` from merge_bot_merges where repo=$1 and (
		(intended_at >= $2 and intended_at < $3) or (confirmed_at >= $2 and confirmed_at < $3) or (revoked_at >= $2 and revoked_at < $3))
		order by intended_at,id`, repo, start, end))
}

func (s *Store) LandingFailure(ctx context.Context, repo string, staging uuid.UUID) (string, error) {
	var failure string
	err := s.pool.QueryRow(ctx, `select landing_failure from merge_bot_stagings where repo=$1 and id=$2`, repo, staging).Scan(&failure)
	return failure, err
}

// FailLanding records why a landing in flight stops, once, and revokes its staging, so its
// journal takes no new merge.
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

// FinishLanding ends a landing in flight as landed once its journal confirms a merge of every
// member at its tested head.
func (s *Store) FinishLanding(ctx context.Context, repo string, staging uuid.UUID) (bool, error) {
	tag, err := s.pool.Exec(ctx, `update merge_bot_stagings s set ended_at=clock_timestamp()
		where s.repo=$1 and s.id=$2 and s.ended_at is null and s.discarded_at is null and s.landing_failure=''
		and s.verdict in ('passed','lands') and not exists (select 1 from jsonb_array_elements(s.members) m
			where not exists (select 1 from merge_bot_merges a where a.repo=s.repo and a.staging=s.id
				and a.number=(m->>'number')::int and a.head=m->>'head' and a.confirmed_at is not null))`, repo, staging)
	return tag.RowsAffected() == 1, err
}

package mergebotstore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LockDepartureTx locks the row of the departure left in tx until tx ends, so that one tell of it
// at a time reads whether it is told, posts and records it.
func LockDepartureTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft) error {
	return store.ExecLockWait(ctx, tx, `select from merge_bot_staging_left where repo=$1 and staging=$2 and number=$3 and head=$4 for update`,
		left.Repo, left.Staging, left.Number, left.Head)
}

// StagedRankTx answers the rank that the staging of left recorded for its pull request at its
// head, from the members the staging started with, and false where the staging holds no such
// member.
func StagedRankTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft) (mergewindow.DeliveryRank, bool, error) {
	var staged *rankRow
	err := tx.QueryRow(ctx, `select (select m->'rank' from jsonb_array_elements(coalesce(s.started_members,s.members)) m
		where (m->>'number')::int=$3 and m->>'head'=$4 limit 1)
		from merge_bot_stagings s where s.repo=$1 and s.id=$2`, left.Repo, left.Staging, left.Number, left.Head).Scan(&staged)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && staged == nil {
		return mergewindow.DeliveryRank{}, false, nil
	}
	if err != nil {
		return mergewindow.DeliveryRank{}, false, err
	}
	return staged.rank(), true, nil
}

func InsertTellTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft, commentID string) (bool, error) {
	tag, err := tx.Exec(ctx, `
		insert into merge_bot_tells (repo, number, head, staging, comment_id)
		values ($1, $2, $3, $4, nullif($5, ''))
		on conflict (repo, number, head, staging) do nothing`,
		left.Repo, left.Number, left.Head, left.Staging, commentID)
	return tag.RowsAffected() == 1, err
}

func StagingModeTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft) (string, error) {
	var mode string
	err := tx.QueryRow(ctx, `
		select g.mode from merge_bot_stagings s
		join merge_bot_groups g on g.repo=s.repo and g.id=s.group_id
		where s.repo=$1 and s.id=$2`, left.Repo, left.Staging).Scan(&mode)
	return mode, err
}

// ForkToldTx reports whether the issue of left's pull request already holds a comment on a fork
// decision at left's head: the from_fork departure of a group, or the not_ready departure of a
// staging that names from_fork. Each such head gets one comment.
func ForkToldTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft) (bool, error) {
	var told bool
	err := tx.QueryRow(ctx, `
		select exists (select from merge_bot_tells t
			join merge_bot_staging_left l on l.repo=t.repo and l.staging=t.staging and l.number=t.number and l.head=t.head
			where t.repo=$1 and t.number=$2 and t.head=$3 and t.comment_id is not null
				and (l.reason=$4 or l.reason=$5 and l.test=$4))`,
		left.Repo, left.Number, left.Head, mergebot.LeftFromFork, mergebot.LeftNotReady).Scan(&told)
	return told, err
}

var untoldLeftQuery = `with departures as materialized(
 select * from merge_bot_staging_left where repo=$1 and told_at is null order by staging,number limit $2
), units as materialized(
 select * from merge_bot_stagings where repo=$1 and verdict in ('unknown','stalled')
 and cardinality(told_members)<case when jsonb_typeof(members)='array' then jsonb_array_length(members) else 0 end
 order by id limit $2
)
select l.repo,l.staging,l.number,l.head,l.issue_key,l.reason,l.run,l.test,l.log,l.detail,l.unknown_count,l.retry_after,l.named_pull_requests,
 case when l.tester='build' and l.in_commit then coalesce((select case when p.sent_at is not null and exists (
   select 1 from merge_bot_build_journal j where (j.repo,j.staging,j.push)=(p.repo,p.staging,p.n)
   and j.kind='job_created' and j.job<>'' and j.payload->>'Name'<>'' and j.payload->>'UID'<>''
 ) then p.n end
 from merge_bot_staging_pushes p where p.repo=l.repo and p.staging=l.staging order by p.n desc limit 1),0) else 0 end,
 l.files,coalesce(l.file_count,0)
from(
 select l.repo,l.staging,l.number,l.head,l.issue_key,l.reason,l.run,l.test,l.log,''::text as detail,0 as unknown_count,
 case when l.reason='cancelled_three_times' then ` + stagingCooldownUntil("s.ended_at", memberCooldownLevel("s.repo", "l.number", "l.head", "s.ended_at", "s.id")) + ` else null end as retry_after,l.named_pull_requests,s.tester,
 coalesce(s.members @> jsonb_build_array(jsonb_build_object('number',l.number)),false) as in_commit,l.files,l.file_count
 from departures l left join merge_bot_stagings s on s.repo=l.repo and s.id=l.staging
 union all
 select s.repo,s.id,(m->>'number')::int,m->>'head',coalesce(s.departure_issues->>(m->>'number'),m->'rank'->>'issue_key',''),s.verdict,
 coalesce((select p.run from merge_bot_staging_pushes p where p.repo=s.repo and p.staging=s.id order by p.n desc limit 1),0),
 '','',s.unknown_reason,s.hold_count,case when s.verdict='stalled' then ` + stagingCooldownUntil("s.ended_at", memberCooldownLevel("s.repo", "(m->>'number')::int", "m->>'head'", "s.ended_at", "s.id")) + ` else null end,
 case when s.verdict='stalled' or s.unknown_names_only_members then
 array(select (other->>'number')::int from jsonb_array_elements(s.members) other where other->>'number'<>m->>'number') end,s.tester,true,null::text[],null::int
 from units s cross join lateral jsonb_array_elements(s.members) m where not (m->>'number')::int=any(s.told_members)
) l order by l.staging,l.number limit $2`

func (s *Store) UntoldLeft(ctx context.Context, repo string, limit int) ([]mergebot.StagingLeft, error) {
	rows, err := s.pool.Query(ctx, untoldLeftQuery, repo, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.StagingLeft, error) {
		var l mergebot.StagingLeft
		var retryAfter *time.Time
		err := row.Scan(&l.Repo, &l.Staging, &l.Number, &l.Head, &l.IssueKey, &l.Reason, &l.Run, &l.Test, &l.Log, &l.Detail, &l.UnknownCount, &retryAfter, &l.Named, &l.BuildPush, &l.Files, &l.FileCount)
		if retryAfter != nil {
			l.RetryAfter = *retryAfter
		}
		return l, err
	})
}

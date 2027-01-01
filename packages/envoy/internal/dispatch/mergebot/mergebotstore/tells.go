package mergebotstore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// InsertTellTx records left as told, with commentID where a comment tells it. A row of
// merge_bot_tells whose told_at is null records the merge bot's tries at telling left; this sets
// its told_at, and the trigger on merge_bot_tells marks left told. It answers false where
// merge_bot_tells records left as told already.
func InsertTellTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft, commentID string) (bool, error) {
	tag, err := tx.Exec(ctx, `
		insert into merge_bot_tells (repo, number, head, staging, comment_id, told_at)
		values ($1, $2, $3, $4, nullif($5, ''), now())
		on conflict (repo, number, head, staging) do update set comment_id=excluded.comment_id, told_at=excluded.told_at
		where merge_bot_tells.told_at is null`,
		left.Repo, left.Number, left.Head, left.Staging, commentID)
	return tag.RowsAffected() == 1, err
}

// RecordTellFailureTx records failure, the error of the merge bot's try at telling left at at, on
// left's row of merge_bot_tells with told_at null, unless that row records left as told already.
// UntoldLeft reads the departures that no try failed first, then the others by their last failure,
// the oldest first, so departures that fail again and again cannot keep a new one out of its limit.
func RecordTellFailureTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft, at time.Time, failure string) error {
	_, err := tx.Exec(ctx, `
		insert into merge_bot_tells (repo, number, head, staging, told_at, failed_at, failure)
		values ($1, $2, $3, $4, null, $5, $6)
		on conflict (repo, number, head, staging) do update set failed_at=excluded.failed_at, failure=excluded.failure
		where merge_bot_tells.told_at is null`,
		left.Repo, left.Number, left.Head, left.Staging, at, failure)
	return err
}

// ClaimTellPostTx records at as the time of the merge bot's write of left's comment on its pull
// request, before the bot sends that write, on left's row of merge_bot_tells with told_at null. It
// refuses, and records nothing, where that row records left as told already, or where an earlier
// write was sent less than settle before at, since GitHub's list of comments may not show the
// comment of that write yet: retryAt is then when that write is settled. It locks left's row of
// merge_bot_tells for the rest of tx.
func ClaimTellPostTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft, at time.Time, settle time.Duration) (claimed bool, retryAt time.Time, err error) {
	if _, err := tx.Exec(ctx, `insert into merge_bot_tells (repo, number, head, staging, told_at) values ($1, $2, $3, $4, null)
		on conflict (repo, number, head, staging) do nothing`, left.Repo, left.Number, left.Head, left.Staging); err != nil {
		return false, time.Time{}, err
	}
	var attempted *time.Time
	var told bool
	if err := tx.QueryRow(ctx, `select attempted_at, told_at is not null from merge_bot_tells
		where repo=$1 and number=$2 and head=$3 and staging=$4 for update`, left.Repo, left.Number, left.Head, left.Staging).Scan(&attempted, &told); err != nil || told {
		return false, time.Time{}, err
	}
	if attempted != nil && at.Before(attempted.Add(settle)) {
		return false, attempted.Add(settle), nil
	}
	_, err = tx.Exec(ctx, `update merge_bot_tells set attempted_at=$5 where repo=$1 and number=$2 and head=$3 and staging=$4`,
		left.Repo, left.Number, left.Head, left.Staging, at)
	return err == nil, time.Time{}, err
}

// RecordTellPostTx records commentID, a comment on left's pull request, as the comment that tells
// left (InsertTellTx). It answers false where merge_bot_tells records left as told already.
func RecordTellPostTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft, commentID string) (bool, error) {
	return InsertTellTx(ctx, tx, left, commentID)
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
			where t.repo=$1 and t.number=$2 and t.head=$3 and t.told_at is not null and t.comment_id is not null
				and (l.reason=$4 or l.reason=$5 and l.test=$4))`,
		left.Repo, left.Number, left.Head, mergebot.LeftFromFork, mergebot.LeftNotReady).Scan(&told)
	return told, err
}

var untoldLeftQuery = `with fresh_departures as materialized(
 select l.*,null::timestamptz as failed_at from merge_bot_staging_left l
 where l.repo=$1 and l.told_at is null and not exists(select from merge_bot_tells t
  where t.repo=l.repo and t.staging=l.staging and t.number=l.number and t.head=l.head and t.told_at is null and t.failed_at is not null)
 order by l.staging,l.number limit $2
), failed_departures as materialized(
 select l.*,t.failed_at from merge_bot_staging_left l
 join merge_bot_tells t on t.repo=l.repo and t.staging=l.staging and t.number=l.number and t.head=l.head
 where l.repo=$1 and l.told_at is null and t.told_at is null and t.failed_at is not null
 order by t.failed_at,l.staging,l.number limit $2
), departures as (
 select * from fresh_departures union all select * from failed_departures
), fresh_units as materialized(
 select s.id from merge_bot_stagings s where s.repo=$1 and s.verdict in ('unknown','stalled')
 and cardinality(s.told_members)<case when jsonb_typeof(s.members)='array' then jsonb_array_length(s.members) else 0 end
 and exists(select from jsonb_array_elements(s.members) m
  left join merge_bot_tells t on t.repo=s.repo and t.staging=s.id and t.number=(m->>'number')::int and t.head=m->>'head' and t.told_at is null
  where not (m->>'number')::int=any(s.told_members) and t.failed_at is null)
 order by s.id limit $2
), failed_units as materialized(
 select s.id from merge_bot_stagings s cross join lateral jsonb_array_elements(s.members) m
 join merge_bot_tells t on t.repo=s.repo and t.staging=s.id and t.number=(m->>'number')::int and t.head=m->>'head'
 where s.repo=$1 and s.verdict in ('unknown','stalled')
 and cardinality(s.told_members)<case when jsonb_typeof(s.members)='array' then jsonb_array_length(s.members) else 0 end
 and not (m->>'number')::int=any(s.told_members) and t.told_at is null and t.failed_at is not null
 order by t.failed_at,s.id,(m->>'number')::int limit $2
), units as materialized(
 select * from merge_bot_stagings where repo=$1 and id in (select id from fresh_units union select id from failed_units)
), unit_members as materialized(
 select s.id as unit,m,t.failed_at from units s cross join lateral jsonb_array_elements(s.members) m
 left join merge_bot_tells t on t.repo=s.repo and t.staging=s.id and t.number=(m->>'number')::int and t.head=m->>'head' and t.told_at is null
 where not (m->>'number')::int=any(s.told_members)
 order by t.failed_at nulls first,s.id,(m->>'number')::int limit $2
)
select l.repo,l.staging,l.number,l.head,l.issue_key,l.reason,l.run,l.test,l.log,l.detail,l.retry_after,l.named_pull_requests,
 case when l.tester='build' then coalesce((select case when p.sent_at is not null and exists (
   select 1 from merge_bot_build_journal j where (j.repo,j.staging,j.push)=(p.repo,p.staging,p.n)
   and j.kind='job_created' and j.job<>'' and j.payload->>'Name'<>'' and j.payload->>'UID'<>''
 ) then p.n end
 from merge_bot_staging_pushes p where p.repo=l.repo and p.staging=l.staging order by p.n desc limit 1),0) else 0 end
from(
 select l.repo,l.staging,l.number,l.head,l.issue_key,l.reason,l.run,l.test,l.log,''::text as detail,
 case when l.reason='cancelled_three_times' then ` + stagingCooldownUntil("s.ended_at", memberCooldownLevel("s.repo", "l.number", "l.head", "s.ended_at", "s.id")) + ` else null end as retry_after,l.named_pull_requests,s.tester,l.failed_at
 from departures l left join merge_bot_stagings s on s.repo=l.repo and s.id=l.staging
 union all
 select s.repo,s.id,(m->>'number')::int,m->>'head',coalesce(s.departure_issues->>(m->>'number'),m->'rank'->>'issue_key',''),s.verdict,
 coalesce((select p.run from merge_bot_staging_pushes p where p.repo=s.repo and p.staging=s.id order by p.n desc limit 1),0),
 '','',s.unknown_reason,case when s.verdict='stalled' then ` + stagingCooldownUntil("s.ended_at", memberCooldownLevel("s.repo", "(m->>'number')::int", "m->>'head'", "s.ended_at", "s.id")) + ` else null end,
 case when s.verdict='stalled' or s.unknown_names_only_members then
 array(select (other->>'number')::int from jsonb_array_elements(s.members) other where other->>'number'<>m->>'number') end,s.tester,u.failed_at
 from unit_members u join units s on s.id=u.unit
) l order by l.failed_at nulls first,l.staging,l.number limit $2`

func (s *Store) UntoldLeft(ctx context.Context, repo string, limit int) ([]mergebot.StagingLeft, error) {
	rows, err := s.pool.Query(ctx, untoldLeftQuery, repo, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.StagingLeft, error) {
		var l mergebot.StagingLeft
		var retryAfter *time.Time
		err := row.Scan(&l.Repo, &l.Staging, &l.Number, &l.Head, &l.IssueKey, &l.Reason, &l.Run, &l.Test, &l.Log, &l.Detail, &retryAfter, &l.Named, &l.BuildPush)
		if retryAfter != nil {
			l.RetryAfter = *retryAfter
		}
		return l, err
	})
}

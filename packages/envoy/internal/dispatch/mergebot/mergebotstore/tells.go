package mergebotstore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func InsertTellTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft, commentID string) (bool, error) {
	tag, err := tx.Exec(ctx, `
		insert into merge_bot_tells (repo, number, head, staging, comment_id)
		values ($1, $2, $3, $4, nullif($5, ''))
		on conflict (repo, number, head, staging) do nothing`,
		left.Repo, left.Number, left.Head, left.Staging, commentID)
	return tag.RowsAffected() == 1, err
}

// ClaimTellPostTx records at as the time of the merge bot's write of left's comment on its pull
// request, before the bot sends that write. It refuses, and records nothing, where merge_bot_tells
// holds left already, or where an earlier write was sent less than settle before at, since GitHub's
// list of comments may not show the comment of that write yet: retryAt is then when that write is
// settled. It locks the row of left's writes for the rest of tx.
func ClaimTellPostTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft, at time.Time, settle time.Duration) (claimed bool, retryAt time.Time, err error) {
	if _, err := tx.Exec(ctx, `insert into merge_bot_tell_attempts (repo, number, head, staging) values ($1, $2, $3, $4)
		on conflict (repo, number, head, staging) do nothing`, left.Repo, left.Number, left.Head, left.Staging); err != nil {
		return false, time.Time{}, err
	}
	var attempted *time.Time
	if err := tx.QueryRow(ctx, `select attempted_at from merge_bot_tell_attempts
		where repo=$1 and number=$2 and head=$3 and staging=$4 for update`, left.Repo, left.Number, left.Head, left.Staging).Scan(&attempted); err != nil {
		return false, time.Time{}, err
	}
	var told bool
	if err := tx.QueryRow(ctx, `select exists (select from merge_bot_tells where repo=$1 and number=$2 and head=$3 and staging=$4)`,
		left.Repo, left.Number, left.Head, left.Staging).Scan(&told); err != nil || told {
		return false, time.Time{}, err
	}
	if attempted != nil && at.Before(attempted.Add(settle)) {
		return false, attempted.Add(settle), nil
	}
	_, err = tx.Exec(ctx, `update merge_bot_tell_attempts set attempted_at=$5 where repo=$1 and number=$2 and head=$3 and staging=$4`,
		left.Repo, left.Number, left.Head, left.Staging, at)
	return err == nil, time.Time{}, err
}

// RecordTellPostTx records commentID, a comment on left's pull request, as the comment that tells
// left, and deletes the record of its writes. It answers false where merge_bot_tells holds left
// already.
func RecordTellPostTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft, commentID string) (bool, error) {
	if _, err := tx.Exec(ctx, `delete from merge_bot_tell_attempts where repo=$1 and number=$2 and head=$3 and staging=$4`,
		left.Repo, left.Number, left.Head, left.Staging); err != nil {
		return false, err
	}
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
select l.repo,l.staging,l.number,l.head,l.issue_key,l.reason,l.run,l.test,l.log,l.detail,l.retry_after,l.named_pull_requests,
 case when l.tester='build' then coalesce((select case when p.sent_at is not null and exists (
   select 1 from merge_bot_build_journal j where (j.repo,j.staging,j.push)=(p.repo,p.staging,p.n)
   and j.kind='job_created' and j.job<>'' and j.payload->>'Name'<>'' and j.payload->>'UID'<>''
 ) then p.n end
 from merge_bot_staging_pushes p where p.repo=l.repo and p.staging=l.staging order by p.n desc limit 1),0) else 0 end
from(
 select l.repo,l.staging,l.number,l.head,l.issue_key,l.reason,l.run,l.test,l.log,''::text as detail,
 case when l.reason='cancelled_three_times' then ` + stagingCooldownUntil("s.ended_at", memberCooldownLevel("s.repo", "l.number", "l.head", "s.ended_at", "s.id")) + ` else null end as retry_after,l.named_pull_requests,s.tester
 from departures l left join merge_bot_stagings s on s.repo=l.repo and s.id=l.staging
 union all
 select s.repo,s.id,(m->>'number')::int,m->>'head',coalesce(s.departure_issues->>(m->>'number'),m->'rank'->>'issue_key',''),s.verdict,
 coalesce((select p.run from merge_bot_staging_pushes p where p.repo=s.repo and p.staging=s.id order by p.n desc limit 1),0),
 '','',s.unknown_reason,case when s.verdict='stalled' then ` + stagingCooldownUntil("s.ended_at", memberCooldownLevel("s.repo", "(m->>'number')::int", "m->>'head'", "s.ended_at", "s.id")) + ` else null end,
 case when s.verdict='stalled' or s.unknown_names_only_members then
 array(select (other->>'number')::int from jsonb_array_elements(s.members) other where other->>'number'<>m->>'number') end,s.tester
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
		err := row.Scan(&l.Repo, &l.Staging, &l.Number, &l.Head, &l.IssueKey, &l.Reason, &l.Run, &l.Test, &l.Log, &l.Detail, &retryAfter, &l.Named, &l.BuildPush)
		if retryAfter != nil {
			l.RetryAfter = *retryAfter
		}
		return l, err
	})
}

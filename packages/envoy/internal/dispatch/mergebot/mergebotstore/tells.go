package mergebotstore

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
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

// RefuseTellTx ends left's notice, which could not be sent for good: words say why. The notice is owed
// no more, as a told one, but the staging's page shows it as not told.
func RefuseTellTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft, words string) (bool, error) {
	tag, err := tx.Exec(ctx, `
		insert into merge_bot_tells (repo, number, head, staging, refused)
		values ($1, $2, $3, $4, $5)
		on conflict (repo, number, head, staging) do nothing`,
		left.Repo, left.Number, left.Head, left.Staging, words)
	return tag.RowsAffected() == 1, err
}

// StagingStartedTx is when staging started, or the Unix epoch where no staging of repo has that id: the
// earliest time of a comment that a notice of it can have written.
func StagingStartedTx(ctx context.Context, tx pgx.Tx, repo string, staging uuid.UUID) (time.Time, error) {
	var started time.Time
	err := tx.QueryRow(ctx, `select coalesce((select started_at from merge_bot_stagings where repo=$1 and id=$2),'epoch'::timestamptz)`, repo, staging).Scan(&started)
	return started, err
}

// LayerCauseTx reads, for left, a stack layer that left because the layer below it left, the
// departure of the lowest layer below it that left for a cause of its own. It reports false where the
// staging holds no such departure.
func LayerCauseTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft) (mergebot.StagingLeft, bool, error) {
	cause := mergebot.StagingLeft{Repo: left.Repo, Staging: left.Staging}
	err := tx.QueryRow(ctx, `with recursive below(number,reason,test,unproven_check,named,depth) as (
		select l.number,l.reason,l.test,l.unproven_check,l.named_pull_requests,0 from merge_bot_staging_left l
		where l.repo=$1 and l.staging=$2 and l.number=$3 and l.head=$4
		union all
		select l.number,l.reason,l.test,l.unproven_check,l.named_pull_requests,b.depth+1 from below b
		join merge_bot_staging_left l on l.repo=$1 and l.staging=$2 and l.number=b.named[1]
		where b.reason=$5 and b.depth<64)
		select number,reason,test,unproven_check from below where depth>0 and reason<>$5 order by depth limit 1`,
		left.Repo, left.Staging, left.Number, left.Head, mergebot.LeftLayerBelow).Scan(&cause.Number, &cause.Reason, &cause.Test, &cause.UnprovenCheck)
	if errors.Is(err, pgx.ErrNoRows) {
		return mergebot.StagingLeft{}, false, nil
	}
	return cause, err == nil, err
}

// TellMergeTx takes the notice that merge n.Merge owes #n.Number, and reports false where another
// transaction took it.
func TellMergeTx(ctx context.Context, tx pgx.Tx, n mergebot.MergeNotice) (bool, error) {
	tag, err := tx.Exec(ctx, `update merge_bot_merges set untold_layers=array_remove(untold_layers,$2::bigint)
		where id=$1 and $2::bigint=any(untold_layers)`, n.Merge, n.Number)
	return tag.RowsAffected() == 1, err
}

// RefuseMergeNoticeTx ends the notice that merge n.Merge owes #n.Number, which could not be sent for
// good: words say why. It reports false where another transaction took the notice.
func RefuseMergeNoticeTx(ctx context.Context, tx pgx.Tx, n mergebot.MergeNotice, words string) (bool, error) {
	tag, err := tx.Exec(ctx, `update merge_bot_merges set untold_layers=array_remove(untold_layers,$2::bigint),
		refused_notices=refused_notices||jsonb_build_object($2::bigint::text,$3::text)
		where id=$1 and $2::bigint=any(untold_layers)`, n.Merge, n.Number, words)
	return tag.RowsAffected() == 1, err
}

// untoldMergesQuery tells each notice to the issue that the layer's pull request claimed at the merge's
// intent, else to its staged claim.
const untoldMergesQuery = `select a.id,a.repo,a.staging,(l->>'number')::integer,l->>'head',coalesce(a.notice_issues->>(l->>'number'),m->'rank'->>'issue_key',''),
	l->>'commit',coalesce(l->>'tree',''),coalesce(l->>'tested_tree','')
	from merge_bot_merges a
	join merge_bot_stagings s on (s.repo,s.id)=(a.repo,a.staging)
	cross join lateral jsonb_array_elements(a.layers) l
	cross join lateral jsonb_array_elements(s.members) m
	where a.repo=$1 and a.untold_layers<>'{}' and (l->>'number')::bigint=any(a.untold_layers) and m->>'number'=l->>'number' and m->>'head'=l->>'head'
	order by a.id,4 limit $2`

func (s *Store) UntoldMerges(ctx context.Context, repo string, limit int) ([]mergebot.MergeNotice, error) {
	rows, err := s.pool.Query(ctx, untoldMergesQuery, repo, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.MergeNotice, error) {
		var n mergebot.MergeNotice
		err := row.Scan(&n.Merge, &n.Repo, &n.Staging, &n.Number, &n.Head, &n.IssueKey, &n.Commit, &n.Tree, &n.TestedTree)
		return n, err
	})
}

// DepartureModeTx reads the mode of the group that left's staging tested, or of the group that
// left.Staging names where no staging has that ID: a group that leaves out a pull request from a fork
// records the departure under its own ID. It reads "" where neither is recorded.
func DepartureModeTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft) (string, error) {
	var mode string
	err := tx.QueryRow(ctx, `
		select coalesce((select g.mode from merge_bot_groups g where g.repo=$1 and g.id=coalesce(
			(select s.group_id from merge_bot_stagings s where s.repo=$1 and s.id=$2), $2)), '')`, left.Repo, left.Staging).Scan(&mode)
	return mode, err
}

// ForkToldTx reports whether the issue of left's pull request, or the pull request where it has no
// issue, was already told of a fork decision at left's head: the from_fork departure of a group, or
// the not_ready departure of a staging that names from_fork. Each such head gets one comment; a
// refused comment told nothing.
func ForkToldTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft) (bool, error) {
	var told bool
	err := tx.QueryRow(ctx, `
		select exists (select from merge_bot_tells t
			join merge_bot_staging_left l on l.repo=t.repo and l.staging=t.staging and l.number=t.number and l.head=t.head
			where t.repo=$1 and t.number=$2 and t.head=$3 and t.refused is null and (t.comment_id is not null or l.issue_key='' and $6='')
				and (l.reason=$4 or l.reason=$5 and l.test=$4))`,
		left.Repo, left.Number, left.Head, mergebot.LeftFromFork, mergebot.LeftNotReady, left.IssueKey).Scan(&told)
	return told, err
}

var untoldLeftQuery = `with departures as materialized(
 select * from merge_bot_staging_left where repo=$1 and told_at is null order by staging,number limit $2
), units as materialized(
 select * from merge_bot_stagings where repo=$1 and verdict in ('unknown','stalled')
 and cardinality(told_members)<case when jsonb_typeof(members)='array' then jsonb_array_length(members) else 0 end
 order by id limit $2
)
select l.repo,l.staging,l.number,l.head,l.issue_key,l.reason,l.run,l.test,l.log,l.detail,l.unknown_count,l.retry_after,l.named_pull_requests,l.unproven_check,
 case when l.tester='build' then coalesce((select case when p.sent_at is not null and exists (
   select 1 from merge_bot_build_journal j where (j.repo,j.staging,j.push)=(p.repo,p.staging,p.n)
   and j.kind='job_created' and j.job<>'' and j.payload->>'Name'<>'' and j.payload->>'UID'<>''
 ) then p.n end
 from merge_bot_staging_pushes p where p.repo=l.repo and p.staging=l.staging order by p.n desc limit 1),0) else 0 end
from(
 select l.repo,l.staging,l.number,l.head,l.issue_key,l.reason,l.run,l.test,l.log,''::text as detail,0 as unknown_count,
 case when l.reason='cancelled_three_times' then ` + stagingCooldownUntil("s.ended_at", memberCooldownLevel("s.repo", "l.number", "l.head", "s.ended_at", "s.id")) + ` else null end as retry_after,l.named_pull_requests,l.unproven_check,s.tester
 from departures l left join merge_bot_stagings s on s.repo=l.repo and s.id=l.staging
 union all
 select s.repo,s.id,(m->>'number')::int,m->>'head',coalesce(s.departure_issues->>(m->>'number'),m->'rank'->>'issue_key',''),s.verdict,
 coalesce((select p.run from merge_bot_staging_pushes p where p.repo=s.repo and p.staging=s.id order by p.n desc limit 1),0),
 '','',s.unknown_reason,s.hold_count,case when s.verdict='stalled' then ` + stagingCooldownUntil("s.ended_at", memberCooldownLevel("s.repo", "(m->>'number')::int", "m->>'head'", "s.ended_at", "s.id")) + ` else null end,
 case when s.verdict='stalled' or s.unknown_names_only_members then
 array(select (other->>'number')::int from jsonb_array_elements(s.members) other where other->>'number'<>m->>'number') end,false,s.tester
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
		err := row.Scan(&l.Repo, &l.Staging, &l.Number, &l.Head, &l.IssueKey, &l.Reason, &l.Run, &l.Test, &l.Log, &l.Detail, &l.UnknownCount, &retryAfter, &l.Named, &l.UnprovenCheck, &l.BuildPush)
		if retryAfter != nil {
			l.RetryAfter = *retryAfter
		}
		return l, err
	})
}

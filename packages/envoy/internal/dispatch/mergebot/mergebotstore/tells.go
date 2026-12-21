package mergebotstore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// InsertTellTx claims one departure's comment in its caller's transaction. An
// empty commentID records a departure without an issue, or awaits the comment
// queued in that same transaction. A rolled-back comment releases the claim.
func InsertTellTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft, commentID string) (bool, error) {
	tag, err := tx.Exec(ctx, `
		insert into merge_bot_tells (repo, number, head, staging, comment_id)
		values ($1, $2, $3, $4, nullif($5, ''))
		on conflict (repo, number, head, staging) do nothing`,
		left.Repo, left.Number, left.Head, left.Staging, commentID)
	return tag.RowsAffected() == 1, err
}

// StagingModeTx reads the mode of the group this staging tested, not a newer
// group that may already have been recorded while its departures await comment.
func StagingModeTx(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft) (string, error) {
	var mode string
	err := tx.QueryRow(ctx, `
		select g.mode from merge_bot_stagings s
		join merge_bot_groups g on g.repo=s.repo and g.id=s.group_id
		where s.repo=$1 and s.id=$2`, left.Repo, left.Staging).Scan(&mode)
	return mode, err
}

// Both arms start at partial indexes of unacknowledged work, not tell history.
const untoldLeftQuery = `with departures as materialized(
 select l.* from merge_bot_staging_left l where l.repo=$1 and l.told_at is null
 and (l.reason<>'selection_missing' or exists (
 select 1 from merge_bot_stagings s where s.repo=l.repo and s.id=l.staging and s.ended_at is not null))
 order by l.staging,l.number limit $2
), units as materialized(
 select * from merge_bot_stagings where repo=$1 and verdict in ('unknown','stalled')
 and cardinality(told_members)<case when jsonb_typeof(members)='array' then jsonb_array_length(members) else 0 end
 order by id limit $2
)
select l.repo,l.staging,l.number,l.head,l.issue_key,l.reason,l.run,l.test,l.log,l.detail,l.unknown_count,l.retry_after
from(
 select l.repo,l.staging,l.number,l.head,l.issue_key,l.reason,l.run,l.test,l.log,
 case when l.reason='conflict' then coalesce((select '#' || (m->>'number') || ' (' || (m->>'order_link') || ')'
 from jsonb_array_elements(s.members) with ordinality as ordered(m,position)
 where coalesce(m->'order_holders','[]'::jsonb) @> jsonb_build_array(l.number)
 and coalesce(m->>'order_link','') <> '' order by position limit 1),'') else '' end as detail,0 as unknown_count,
 case when l.reason in ('cancelled_three_times','selection_missing') then ` + stagingCooldownUntil + ` else null end as retry_after
 from departures l left join merge_bot_stagings s on s.repo=l.repo and s.id=l.staging
 union all
 select s.repo,s.id,(m->>'number')::int,m->>'head',coalesce(m->'rank'->>'issue_key',''),s.verdict,
 coalesce((select p.run from merge_bot_staging_pushes p where p.repo=s.repo and p.staging=s.id order by p.n desc limit 1),0),
 '','',s.unknown_reason,s.hold_count,case when s.verdict='stalled' then ` + stagingCooldownUntil + ` else null end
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
		err := row.Scan(&l.Repo, &l.Staging, &l.Number, &l.Head, &l.IssueKey, &l.Reason, &l.Run, &l.Test, &l.Log, &l.Detail, &l.UnknownCount, &retryAfter)
		if retryAfter != nil {
			l.RetryAfter = *retryAfter
		}
		return l, err
	})
}

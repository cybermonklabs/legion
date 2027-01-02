package mergebotstore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// DayEndedStagings answers the stagings that ended on the day, oldest ending first, whatever day
// they started.
func (s *Store) DayEndedStagings(ctx context.Context, repo string, day time.Time) ([]mergebot.Staging, error) {
	from, to := dayBounds(day)
	return s.stagingList(ctx, stagingHistorySelect+`where s.repo=$1 and s.ended_at >= $2 and s.ended_at < $3 order by s.ended_at,s.id`, repo, from, to)
}

// DayStagingLeft answers departures of stagings started on the day. The tell joins
// on the full identity: another head, repository or staging is not this departure.
func (s *Store) DayStagingLeft(ctx context.Context, repo string, day time.Time) ([]mergebot.StagingLeftTold, error) {
	return s.stagingLeft(ctx, "s.started_at", repo, day)
}

// DayEndedStagingLeft answers departures of stagings that ended on the day, as DayStagingLeft.
func (s *Store) DayEndedStagingLeft(ctx context.Context, repo string, day time.Time) ([]mergebot.StagingLeftTold, error) {
	return s.stagingLeft(ctx, "s.ended_at", repo, day)
}

// stagingLeft answers departures of the stagings whose time at, a column of merge_bot_stagings s,
// falls on the day.
func (s *Store) stagingLeft(ctx context.Context, at, repo string, day time.Time) ([]mergebot.StagingLeftTold, error) {
	start, end := dayBounds(day)
	rows, err := s.pool.Query(ctx, `select l.repo,l.staging,l.number,l.head,l.issue_key,l.reason,l.run,l.test,l.named_pull_requests,
  t.told_at is not null,coalesce(t.comment_id,''),coalesce(i.project_key,''),
  (select m->'rank' from merge_bot_groups g cross join lateral jsonb_array_elements(case when jsonb_typeof(g.members)='array' then g.members else '[]'::jsonb end) m
   where g.repo=s.repo and g.id=s.group_id and (m->>'number')::int=l.number and m->>'head'=l.head limit 1)
  from merge_bot_stagings s join merge_bot_staging_left l on l.repo=s.repo and l.staging=s.id
  left join merge_bot_tells t on t.repo=l.repo and t.staging=l.staging and t.number=l.number and t.head=l.head
  left join issues i on i.key=l.issue_key
  where s.repo=$1 and `+at+` >= $2 and `+at+` < $3
  order by `+at+`,s.id,l.number`, repo, start, end)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.StagingLeftTold, error) {
		var l mergebot.StagingLeftTold
		var staged *rankRow
		err := row.Scan(&l.Repo, &l.Staging, &l.Number, &l.Head, &l.IssueKey, &l.Reason, &l.Run, &l.Test, &l.Named, &l.Told, &l.CommentID, &l.IssueProject, &staged)
		if staged != nil {
			rank := staged.rank()
			l.StagedRank = &rank
		}
		return l, err
	})
}

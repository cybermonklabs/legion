package mergebotstore

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// DayEndedStagings answers the stagings that ended on the day, oldest ending first, whatever day
// they started.
func (s Reader) DayEndedStagings(ctx context.Context, repo string, day time.Time) ([]mergebot.Staging, error) {
	from, to := dayBounds(day)
	return s.stagingList(ctx, stagingHistorySelect+`where s.repo=$1 and s.ended_at >= $2 and s.ended_at < $3 order by s.ended_at,s.id`, repo, from, to)
}

// DayStagingLeft answers departures of stagings started on the day. The tell joins
// on the full identity: another head, repository or staging is not this departure.
func (s Reader) DayStagingLeft(ctx context.Context, repo string, day time.Time) ([]mergebot.StagingLeftTold, error) {
	return s.dayStagingLeft(ctx, "s.started_at", repo, day)
}

// DayEndedStagingLeft answers departures of stagings that ended on the day, as DayStagingLeft.
func (s Reader) DayEndedStagingLeft(ctx context.Context, repo string, day time.Time) ([]mergebot.StagingLeftTold, error) {
	return s.dayStagingLeft(ctx, "s.ended_at", repo, day)
}

// LeftOfStagings answers departures of the stagings ids, as DayStagingLeft.
func (s Reader) LeftOfStagings(ctx context.Context, repo string, ids []uuid.UUID) ([]mergebot.StagingLeftTold, error) {
	return s.stagingLeft(ctx, `s.id=any($2) order by s.id,l.number`, repo, ids)
}

// dayStagingLeft answers departures of the stagings whose time at, a column of merge_bot_stagings s,
// falls on the day.
func (s Reader) dayStagingLeft(ctx context.Context, at, repo string, day time.Time) ([]mergebot.StagingLeftTold, error) {
	start, end := dayBounds(day)
	return s.stagingLeft(ctx, at+` >= $2 and `+at+` < $3 order by `+at+`,s.id,l.number`, repo, start, end)
}

func (s Reader) stagingLeft(ctx context.Context, which, repo string, args ...any) ([]mergebot.StagingLeftTold, error) {
	rows, err := s.q.Query(ctx, `select l.repo,l.staging,l.number,l.head,l.issue_key,l.reason,l.run,l.test,l.named_pull_requests,
  t.told_at is not null,coalesce(t.comment_id,''),coalesce(i.project_key,'')
  from merge_bot_stagings s join merge_bot_staging_left l on l.repo=s.repo and l.staging=s.id
  left join merge_bot_tells t on t.repo=l.repo and t.staging=l.staging and t.number=l.number and t.head=l.head
  left join issues i on i.key=l.issue_key
  where s.repo=$1 and `+which, slices.Concat([]any{repo}, args)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.StagingLeftTold, error) {
		var l mergebot.StagingLeftTold
		err := row.Scan(&l.Repo, &l.Staging, &l.Number, &l.Head, &l.IssueKey, &l.Reason, &l.Run, &l.Test, &l.Named, &l.Told, &l.CommentID, &l.IssueProject)
		return l, err
	})
}

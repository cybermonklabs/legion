package mergebotstore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// DayTreeChecks answers checks intended on the UTC day, including unfinished rows.
func (s *Store) DayTreeChecks(ctx context.Context, repo string, day time.Time) ([]mergebot.TreeCheck, error) {
	start, end := dayBounds(day)
	rows, err := s.pool.Query(ctx, `select repo,id,kind,head_sha,head_ref,base_sha,members,
  coalesce(verdict,''),coalesce(staging,'00000000-0000-0000-0000-000000000000'::uuid),state,
  coalesce(check_run,0),coalesce(ci_run,0),ci_sends,coalesce(conclusion,''),intended_at,sending_at
  from merge_bot_tree_checks where repo=$1 and intended_at >= $2 and intended_at < $3
  order by intended_at,id`, repo, start, end)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.TreeCheck, error) {
		var c mergebot.TreeCheck
		var members []queueEntryRow
		var sent pgtype.Timestamptz
		err := row.Scan(&c.Repo, &c.ID, &c.Kind, &c.HeadSHA, &c.HeadRef, &c.BaseSHA, &members,
			&c.Verdict, &c.Staging, &c.State, &c.CheckRun, &c.CIRun, &c.CISends, &c.Conclusion, &c.IntendedAt, &sent)
		c.Members = queueEntriesOf(members)
		c.SendingAt = sent.Time
		return c, err
	})
}

func queueEntriesOf(rows []queueEntryRow) []mergebot.QueueEntry {
	if rows == nil {
		return nil
	}
	entries := make([]mergebot.QueueEntry, len(rows))
	for i, r := range rows {
		entries[i] = mergebot.QueueEntry{Number: r.Number, Head: r.Head, Position: r.Position}
	}
	return entries
}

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
  t.told_at is not null and t.refused is null,coalesce(t.comment_id,''),coalesce(i.project_key,'')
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
		err := row.Scan(&l.Repo, &l.Staging, &l.Number, &l.Head, &l.IssueKey, &l.Reason, &l.Run, &l.Test, &l.Named, &l.Told, &l.CommentID, &l.IssueProject)
		return l, err
	})
}

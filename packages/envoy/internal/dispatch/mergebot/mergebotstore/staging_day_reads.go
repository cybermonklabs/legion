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

// DayStagingLeft answers departures of stagings started on the day. The tell joins
// on the full identity: another head, repository or staging is not this departure.
func (s *Store) DayStagingLeft(ctx context.Context, repo string, day time.Time) ([]mergebot.StagingLeftTold, error) {
	start, end := dayBounds(day)
	rows, err := s.pool.Query(ctx, `select l.repo,l.staging,l.number,l.head,l.issue_key,l.reason,l.run,l.test,
  t.told_at is not null,coalesce(t.comment_id,'')
  from merge_bot_stagings s join merge_bot_staging_left l on l.repo=s.repo and l.staging=s.id
  left join merge_bot_tells t on t.repo=l.repo and t.staging=l.staging and t.number=l.number and t.head=l.head
  where s.repo=$1 and s.started_at >= $2 and s.started_at < $3
  order by s.started_at,s.id,l.number`, repo, start, end)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.StagingLeftTold, error) {
		var l mergebot.StagingLeftTold
		err := row.Scan(&l.Repo, &l.Staging, &l.Number, &l.Head, &l.IssueKey, &l.Reason, &l.Run, &l.Test, &l.Told, &l.CommentID)
		return l, err
	})
}

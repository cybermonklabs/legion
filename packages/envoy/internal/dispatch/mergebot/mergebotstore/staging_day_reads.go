package mergebotstore

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var stagingDayColumns = map[string]string{"started": "s.started_at", "ended": "s.ended_at", "built": "s.built_at"}

// DayEndedStagings answers the stagings that ended on the day, oldest ending first, whatever day
// they started.
func (s *Store) DayEndedStagings(ctx context.Context, repo string, day time.Time) ([]mergebot.Staging, error) {
	from, to := dayBounds(day)
	return s.stagingList(ctx, stagingHistorySelect+`where s.repo=$1 and s.ended_at >= $2 and s.ended_at < $3 order by s.ended_at,s.id`, repo, from, to)
}

// DayStagingLeft answers departures of stagings started on the day. The tell joins
// on the full identity: another head, repository or staging is not this departure.
func (s *Store) DayStagingLeft(ctx context.Context, repo string, day time.Time) ([]mergebot.StagingLeftTold, error) {
	return stagingLeft(ctx, s.pool, "s.started_at", repo, day)
}

// DayEndedStagingLeft answers departures of stagings that ended on the day, as DayStagingLeft.
func (s *Store) DayEndedStagingLeft(ctx context.Context, repo string, day time.Time) ([]mergebot.StagingLeftTold, error) {
	return stagingLeft(ctx, s.pool, "s.ended_at", repo, day)
}

// DayStagingView answers repo's stagings whose time that by names, started, ended or built, falls on
// the day, in that order, with their departures as DayStagingLeft gives them. It reads both in one
// snapshot, so a build or an end that commits meanwhile is in both or in neither.
func (s *Store) DayStagingView(ctx context.Context, repo string, day time.Time, by string) ([]mergebot.Staging, []mergebot.StagingLeftTold, error) {
	at, ok := stagingDayColumns[by]
	if !ok {
		return nil, nil, fmt.Errorf("no staging time %q", by)
	}
	from, to := dayBounds(day)
	var stagings []mergebot.Staging
	var left []mergebot.StagingLeftTold
	err := s.pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		rows, err := readStagings(ctx, tx, stagingHistorySelect+`where s.repo=$1 and `+at+` >= $2 and `+at+` < $3 order by `+at+`,s.id`, repo, from, to)
		if err != nil {
			return err
		}
		stagings = make([]mergebot.Staging, len(rows))
		for i, r := range rows {
			stagings[i] = r.staging
		}
		left, err = stagingLeft(ctx, tx, at, repo, day)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return stagings, left, nil
}

// stagingLeft answers departures of the stagings whose time at, a column of merge_bot_stagings s,
// falls on the day.
func stagingLeft(ctx context.Context, q store.Queryer, at, repo string, day time.Time) ([]mergebot.StagingLeftTold, error) {
	start, end := dayBounds(day)
	rows, err := q.Query(ctx, `select l.repo,l.staging,l.number,l.head,l.issue_key,l.reason,l.run,l.test,l.named_pull_requests,l.files,
  t.told_at is not null,coalesce(t.comment_id,''),coalesce(i.project_key,''),
  (select m->'rank' from jsonb_array_elements(coalesce(s.started_members,'[]'::jsonb)) m
   where (m->>'number')::int=l.number and m->>'head'=l.head and not s.members @> jsonb_build_array(jsonb_build_object('number',l.number)) limit 1)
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
		err := row.Scan(&l.Repo, &l.Staging, &l.Number, &l.Head, &l.IssueKey, &l.Reason, &l.Run, &l.Test, &l.Named, &l.Files, &l.Told, &l.CommentID, &l.IssueProject, &staged)
		if staged != nil {
			rank := staged.rank()
			l.StagedRank = &rank
		}
		return l, err
	})
}

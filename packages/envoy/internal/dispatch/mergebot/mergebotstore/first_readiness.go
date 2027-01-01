package mergebotstore

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type FirstReadiness struct {
	Number            int
	ReadyAt           *time.Time
	ReadyGroup        *uuid.UUID
	Rank              *mergewindow.DeliveryRank
	UnknownAt         *time.Time
	UnknownGroup      *uuid.UUID
	UnknownReason     string
	FirstRankAt       *time.Time
	FirstRank         *mergewindow.DeliveryRank
	HistoryIncomplete bool
}

func (s *Store) FirstReadiness(ctx context.Context, repo string, numbers []int) (*time.Time, []FirstReadiness, error) {
	var firstGroupAt *time.Time
	if err := s.pool.QueryRow(ctx, `select first_group_at from merge_bot_marks where repo=$1 and kind='judgement'`, repo).Scan(&firstGroupAt); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, err
	}
	if len(numbers) == 0 {
		return firstGroupAt, []FirstReadiness{}, nil
	}
	rows, err := s.pool.Query(ctx, `select q.number,r.first_ready_at,r.first_ready_group,r.rank,r.first_unknown_at,r.first_unknown_group,
		coalesce(r.first_unknown_reason,''),r.first_rank_at,r.first_rank,coalesce(p.incomplete,false)
		from (select distinct number from unnest($2::int[]) as requested(number)) q
		left join merge_bot_first_readiness r on r.repo=$1 and r.number=q.number
		left join lateral (
			select true as incomplete from pull_request_heads p
			where lower(p.repo)=lower($1) and p.number=q.number and p.merge_bot_readiness_history_incomplete
			limit 1
		) p on true
		where r.number is not null or p.incomplete order by q.number`, repo, numbers)
	if err != nil {
		return nil, nil, err
	}
	answer, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (FirstReadiness, error) {
		var entry FirstReadiness
		var rank, firstRank *rankRow
		err := row.Scan(&entry.Number, &entry.ReadyAt, &entry.ReadyGroup, &rank, &entry.UnknownAt, &entry.UnknownGroup,
			&entry.UnknownReason, &entry.FirstRankAt, &firstRank, &entry.HistoryIncomplete)
		if rank != nil {
			entry.Rank = new(rank.rank())
		}
		if firstRank != nil {
			entry.FirstRank = new(firstRank.rank())
		}
		return entry, err
	})
	if answer == nil {
		answer = []FirstReadiness{}
	}
	return firstGroupAt, answer, err
}

func (s *Store) ActiveStagingsAt(ctx context.Context, repo string, at time.Time) ([]mergebot.Staging, error) {
	return s.stagingList(ctx, stagingHistorySelect+`where s.repo=$1 and s.started_at <= $2
		and (s.ended_at is null or s.ended_at > $2) order by s.started_at,s.id`, repo, at)
}

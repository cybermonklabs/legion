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

// FirstGroupAt is the pass time of repo's first group, which the judgement mark keeps after the
// retention prunes that group; nil when repo has no group.
func (s *Store) FirstGroupAt(ctx context.Context, repo string) (*time.Time, error) {
	var firstGroupAt *time.Time
	if err := s.pool.QueryRow(ctx, `select first_group_at from merge_bot_marks where repo=$1 and kind='judgement'`, repo).Scan(&firstGroupAt); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	return firstGroupAt, nil
}

// FirstReadiness is the retained first readiness of each of numbers in repo that has a record, or
// whose readiness history expired, in number order.
func (s *Store) FirstReadiness(ctx context.Context, repo string, numbers []int) ([]FirstReadiness, error) {
	if len(numbers) == 0 {
		return []FirstReadiness{}, nil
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
		return nil, err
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
	return answer, err
}

// ActiveStagingsAt answers repo's stagings in flight at at, each with the members it held then: a
// staging whose build, recorded after at, left members out holds the members it started with.
func (s *Store) ActiveStagingsAt(ctx context.Context, repo string, at time.Time) ([]mergebot.Staging, error) {
	return s.stagingList(ctx, activeStagingSelect+`where s.repo=$1 and s.started_at <= $2
		and (s.ended_at is null or s.ended_at > $2) order by s.started_at,s.id`, repo, at)
}

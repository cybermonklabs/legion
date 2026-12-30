package mergebotstore

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/weeklyred"
)

var _ mergebot.WeeklyRedStore = (*Store)(nil)

func (s *Store) WeeklyState(ctx context.Context, repo string) (weeklyred.State, error) {
	var state weeklyred.State
	var version int64
	err := s.pool.QueryRow(ctx, `select version,state from merge_bot_weekly_reds where repo=$1`, repo).Scan(&version, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return weeklyred.State{}, nil
	}
	if err == nil && version != state.Version {
		return weeklyred.State{}, errors.New("weekly red state has inconsistent versions")
	}
	return state, err
}

func (s *Store) SaveWeeklyState(ctx context.Context, repo string, expected int64, next weeklyred.State) (bool, error) {
	if next.Version < expected {
		return false, errors.New("weekly red state version went backwards")
	}
	data, err := json.Marshal(next)
	if err != nil {
		return false, err
	}
	result, err := duty.ExecFenced(ctx, s.pool, `insert into merge_bot_weekly_reds(repo,version,state)
		select $1,$3,$4::jsonb where $2::bigint=0 or exists(select 1 from merge_bot_weekly_reds where repo=$1)
		on conflict(repo) do update set version=excluded.version,state=excluded.state
		where merge_bot_weekly_reds.version=$2`, repo, expected, next.Version, data)
	return result.RowsAffected() == 1, err
}

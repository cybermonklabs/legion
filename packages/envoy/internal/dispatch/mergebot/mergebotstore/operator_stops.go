package mergebotstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const operatorStopState = `select s.cleared_at is null, case when s.cleared_at is null then s.reason else s.cleared_reason end,
	case when s.cleared_at is null then s.stopped_by else s.cleared_by end, coalesce(s.cleared_at, s.stopped_at)
	from merge_bot_operator_stops s where s.repo = $1 order by s.stopped_at desc, s.id limit 1`

// OperatorStop answers repo's stop as it stands: stopped or not, and the reason, the operator and
// the time of the change that made it so; By and At are zero where nobody ever stopped repo
// (mergebot.LandStore).
func (s *Store) OperatorStop(ctx context.Context, repo string) (mergebot.OperatorStop, error) {
	return readOperatorStop(ctx, s.pool.QueryRow, repo)
}

// SetOperatorStop stops repo's landings, or resumes them where stopped is false, as the operator by
// and for reason. It answers the stop as it stands after the call, and whether the call changed it:
// a call that asks for the state that stands changes nothing and records nothing.
func (s *Store) SetOperatorStop(ctx context.Context, repo string, by model.Actor, reason string, stopped bool) (mergebot.OperatorStop, bool, error) {
	actor, err := json.Marshal(by.Recorded())
	if err != nil {
		return mergebot.OperatorStop{}, false, fmt.Errorf("encode the operator of the stop: %w", err)
	}
	var stop mergebot.OperatorStop
	var changed bool
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		write := `update merge_bot_operator_stops set cleared_by = $2, cleared_at = clock_timestamp(), cleared_reason = $3
			where repo = $1 and cleared_at is null`
		if stopped {
			write = `insert into merge_bot_operator_stops (repo, stopped_by, reason, stopped_at)
				values ($1, $2, $3, clock_timestamp()) on conflict (repo) where cleared_at is null do nothing`
		}
		tag, err := tx.Exec(ctx, write, repo, actor, reason)
		if err != nil {
			return err
		}
		changed = tag.RowsAffected() == 1
		stop, err = readOperatorStop(ctx, tx.QueryRow, repo)
		if err == nil && stop.Stopped != stopped {
			err = fmt.Errorf("the stop of %s reads stopped=%t after a write of stopped=%t", repo, stop.Stopped, stopped)
		}
		return err
	})
	if err != nil {
		return mergebot.OperatorStop{}, false, err
	}
	return stop, changed, nil
}

// OperatorStops answers the stop of each of repos as it stands, in the order of repos.
func (s *Store) OperatorStops(ctx context.Context, repos []string) ([]mergebot.OperatorStop, error) {
	stops := make([]mergebot.OperatorStop, 0, len(repos))
	for _, repo := range repos {
		stop, err := s.OperatorStop(ctx, repo)
		if err != nil {
			return nil, err
		}
		stops = append(stops, stop)
	}
	return stops, nil
}

func readOperatorStop(ctx context.Context, queryRow func(context.Context, string, ...any) pgx.Row, repo string) (mergebot.OperatorStop, error) {
	stop := mergebot.OperatorStop{Repo: repo}
	var by []byte
	err := queryRow(ctx, operatorStopState, repo).Scan(&stop.Stopped, &stop.Reason, &by, &stop.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return stop, nil
	}
	if err != nil {
		return mergebot.OperatorStop{}, err
	}
	if err := json.Unmarshal(by, &stop.By); err != nil {
		return mergebot.OperatorStop{}, fmt.Errorf("decode the operator of the stop of %s: %w", repo, err)
	}
	return stop, nil
}

package mergebotstore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// StopLandings sets a stop on repo's landings, by the operator by and for reason, where none stands.
// It answers the stop that stands after the call, and whether this call set it: a repeat, or a stop
// that another operator set first, leaves the standing stop as it is.
func (s *Store) StopLandings(ctx context.Context, repo, by, reason string) (mergebot.OperatorStop, bool, error) {
	stop, err := scanOperatorStop(s.pool.QueryRow(ctx, `insert into merge_bot_operator_stops (repo, stopped_by, reason, stopped_at)
		values ($1, $2, $3, clock_timestamp())
		on conflict (repo) where cleared_at is null do nothing
		returning repo, stopped_by, reason, stopped_at`, repo, by, reason))
	if err == nil {
		return stop, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return mergebot.OperatorStop{}, false, err
	}
	stop, stands, err := s.OperatorStop(ctx, repo)
	if err == nil && !stands {
		err = errors.New("the stop that stood was cleared while this one was set, so none stands now: send the stop again")
	}
	return stop, false, err
}

// ResumeLandings clears the stop that stands on repo's landings, as the operator by, and answers the
// stop that it cleared, or false where none stood.
func (s *Store) ResumeLandings(ctx context.Context, repo, by string) (mergebot.OperatorStop, bool, error) {
	stop, err := scanOperatorStop(s.pool.QueryRow(ctx, `update merge_bot_operator_stops set cleared_by = $2, cleared_at = clock_timestamp()
		where repo = $1 and cleared_at is null
		returning repo, stopped_by, reason, stopped_at`, repo, by))
	if errors.Is(err, pgx.ErrNoRows) {
		return mergebot.OperatorStop{}, false, nil
	}
	return stop, err == nil, err
}

// OperatorStop answers the stop that stands on repo's landings, or false where none does
// (mergebot.LandStore).
func (s *Store) OperatorStop(ctx context.Context, repo string) (mergebot.OperatorStop, bool, error) {
	stop, err := scanOperatorStop(s.pool.QueryRow(ctx, `select repo, stopped_by, reason, stopped_at
		from merge_bot_operator_stops where repo = $1 and cleared_at is null`, repo))
	if errors.Is(err, pgx.ErrNoRows) {
		return mergebot.OperatorStop{}, false, nil
	}
	return stop, err == nil, err
}

// OperatorStops answers each stop that stands on a repository's landings, by repository.
func (s *Store) OperatorStops(ctx context.Context) ([]mergebot.OperatorStop, error) {
	rows, err := s.pool.Query(ctx, `select repo, stopped_by, reason, stopped_at
		from merge_bot_operator_stops where cleared_at is null order by repo`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.OperatorStop, error) { return scanOperatorStop(row) })
}

func scanOperatorStop(row pgx.Row) (mergebot.OperatorStop, error) {
	var stop mergebot.OperatorStop
	err := row.Scan(&stop.Repo, &stop.By, &stop.Reason, &stop.StoppedAt)
	return stop, err
}

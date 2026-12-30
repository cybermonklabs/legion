package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// SeedDeliveryState copies one bounded page through a horizon proved before this transaction.
// Event locks precede state locks, as they do for the legacy writer's transactional bridge.
func (s *Store) SeedDeliveryState(ctx context.Context, safe int64, size int) (bool, error) {
	if safe < 0 || size <= 0 || size > 1000 {
		return false, fmt.Errorf("seed event delivery state: invalid horizon or batch size")
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("seed event delivery state: begin: %w", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	var cursor, through int64
	var done bool
	err = tx.QueryRow(ctx, `select cursor_id, through_id, seeded from event_delivery_rollout where one for update skip locked`).Scan(&cursor, &through, &done)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("seed event delivery state: read progress: %w", err)
	}
	if done {
		return true, nil
	}
	bound := min(safe, through)
	var last int64
	if err := tx.QueryRow(ctx, `
		with page as materialized (
			select e.* from events e where e.id > $1 and e.id <= $2 order by e.id limit $3 for no key update
		), seeded as (
			insert into event_delivery_state (id, published_at, attempt_count, next_attempt_at,
				published_destinations, publish_error, refused_destinations, owed_keys, owed_seq)
			select id, published_at, attempt_count, next_attempt_at, published_destinations,
				publish_error, refused_destinations, owed_keys, owed_seq from page order by id
			on conflict (id) do nothing
		)
		select coalesce(max(id), $2) from page
	`, cursor, bound, size).Scan(&last); err != nil {
		return false, fmt.Errorf("seed event delivery state: copy page: %w", err)
	}
	if err := tx.QueryRow(ctx, `
		select $2::bigint >= $3::bigint and not exists (select from events where id > $1 and id <= $3::bigint)
	`, last, safe, through).Scan(&done); err != nil {
		return false, fmt.Errorf("seed event delivery state: read remaining page: %w", err)
	}
	if _, err := tx.Exec(ctx, `update event_delivery_rollout set cursor_id = greatest(cursor_id, $1), seeded = $2
		where one and (cursor_id < $1 or seeded is distinct from $2)`, last, done); err != nil {
		return false, fmt.Errorf("seed event delivery state: save progress: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("seed event delivery state: commit: %w", err)
	}
	return done, nil
}

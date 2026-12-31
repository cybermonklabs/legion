package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// DeliverySeedBusyError is SeedDeliveryState's answer when another transaction holds an event of its page. EventID is
// the first such event. The rest of the page is copied, and the cursor stays in front of that event.
type DeliverySeedBusyError struct{ EventID int64 }

func (e *DeliverySeedBusyError) Error() string {
	return fmt.Sprintf("seed event delivery state: another transaction holds event %d", e.EventID)
}

// SeedDeliveryState copies one bounded page through a horizon proved before this transaction.
// It locks the table events before the rollout row, since a truncate of events holds the table when it resets that
// row. Event locks precede state locks, as they do for the legacy writer's transactional bridge. An older publisher
// locks the events of one batch in an order of its own, so the page waits for no event lock while it holds others
// (DeliverySeedBusyError).
func (s *Store) SeedDeliveryState(ctx context.Context, safe int64, size int) (bool, error) {
	if safe < 0 || size <= 0 || size > 1000 {
		return false, fmt.Errorf("seed event delivery state: invalid horizon or batch size")
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("seed event delivery state: begin: %w", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, `lock table events in row share mode`); err != nil {
		return false, fmt.Errorf("seed event delivery state: lock events: %w", err)
	}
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
	var last, busy int64
	var more bool
	if err := tx.QueryRow(ctx, `
		with ahead as materialized (
			select id from events where id > $1 and id <= $2 order by created_at, id limit $3::bigint + 1
		), wanted as materialized (
			select id from ahead order by id limit $3
		), missing as materialized (
			select id from wanted w where (select s.id from event_delivery_state s where s.id = w.id) is null
		), page as materialized (
			select e.* from events e where e.id in (select id from missing) order by e.id for no key update of e skip locked
		), seeded as (
			insert into event_delivery_state (id, published_at, attempt_count, next_attempt_at,
				published_destinations, publish_error, refused_destinations, owed_keys, owed_seq)
			select id, published_at, attempt_count, next_attempt_at, published_destinations,
				publish_error, refused_destinations, owed_keys, owed_seq from page order by id
			on conflict (id) do nothing
		)
		select coalesce(min(m.id) - 1, (select max(id) from wanted), $2), coalesce(min(m.id), 0),
			(select count(*) from ahead) > $3
		from missing m where not exists (select from page p where p.id = m.id)
	`, cursor, min(safe, through), size).Scan(&last, &busy, &more); err != nil {
		return false, fmt.Errorf("seed event delivery state: copy page: %w", err)
	}
	done = safe >= through && busy == 0 && !more
	if _, err := tx.Exec(ctx, `update event_delivery_rollout set cursor_id = greatest(cursor_id, $1), seeded = $2
		where one and (cursor_id < $1 or seeded is distinct from $2)`, last, done); err != nil {
		return false, fmt.Errorf("seed event delivery state: save progress: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("seed event delivery state: commit: %w", err)
	}
	if busy != 0 {
		return false, &DeliverySeedBusyError{EventID: busy}
	}
	return done, nil
}

// EventDeliveryRelation names the relation of q's database that holds each event's delivery values under the names of
// the event's own columns: the view event_delivery, or events itself in the schema of a release from before that view.
func EventDeliveryRelation(ctx context.Context, q Queryer) (string, error) {
	var view bool
	if err := q.QueryRow(ctx, `select to_regclass('public.event_delivery') is not null`).Scan(&view); err != nil {
		return "", fmt.Errorf("look for the view event_delivery: %w", err)
	}
	if view {
		return "event_delivery", nil
	}
	return "events", nil
}

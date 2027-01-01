package outbox

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func deliveryWriteModes() []string {
	return []string{"compatibility", "state-only"}
}

func deliveryWriteHistory(t *testing.T, database *store.Store, count int) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `alter table events disable trigger event_delivery_insert`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), deliveryWriteHistorySQL(), count, fixtureTime.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `alter table events enable trigger event_delivery_insert`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update issues set last_seq = $1 where project_key = 'TT'`, count/20); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update event_delivery_rollout
		set cursor_id = 0, through_id = (select max(id) from events), seeded = false`); err != nil {
		t.Fatal(err)
	}
}

func deliveryWriteActivate(t *testing.T, database *store.Store, mode string) {
	t.Helper()
	horizon := events.NewHorizon(database.Pool)
	for {
		done, err := events.SeedDeliveryState(t.Context(), database, horizon, 500)
		if err != nil {
			t.Fatal(err)
		}
		if done {
			break
		}
	}
	if mode == "state-only" {
		tag, err := database.Pool.Exec(t.Context(), `update event_delivery_rollout set legacy_writes = false where seeded`)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("activate state-only fixture: changed=%d %v", tag.RowsAffected(), err)
		}
	}
}

func deliveryWriteRetry(t *testing.T, box *Outbox) {
	t.Helper()
	if delay, waiting := box.nextRetry(t.Context(), false); !waiting || delay < 50*time.Minute || delay > time.Hour {
		t.Fatalf("the retry measurement lost its fixed future schedule: delay=%s waiting=%t", delay, waiting)
	}
}

func deliveryWriteRelation(mode string) string {
	if mode == "state-only" {
		return "event_delivery_state"
	}
	return "events"
}

// readDelivery reads what event_delivery holds of an event, and fails where the event's own columns say
// something else while legacy writes are on.
func readDelivery(t *testing.T, database *store.Store, id int64) refusedRow {
	t.Helper()
	var row refusedRow
	var mirrored bool
	if err := database.Pool.QueryRow(t.Context(), `
		select d.published_destinations, d.refused_destinations, d.attempt_count, d.next_attempt_at, d.published_at, d.publish_error,
		       not r.legacy_writes or
		       (d.published_at, d.attempt_count, d.next_attempt_at, d.published_destinations,
		        d.publish_error, d.refused_destinations, d.owed_keys, d.owed_seq) is not distinct from
		       (e.published_at, e.attempt_count, e.next_attempt_at, e.published_destinations,
		        e.publish_error, e.refused_destinations, e.owed_keys, e.owed_seq)
		from event_delivery d
		join events e on e.id = d.id
		cross join event_delivery_rollout r
		where d.id = $1
	`, id).Scan(&row.destinations, &row.refused, &row.attempts, &row.nextAttempt, &row.publishedAt, &row.failure, &mirrored); err != nil {
		t.Fatalf("read the delivery of event %d: %v", id, err)
	}
	if !mirrored {
		t.Fatalf("event %d does not mirror its delivery, which names %v, while legacy writes are on", id, row.destinations)
	}
	return row
}

func deliveryWriteMakeDue(t *testing.T, database *store.Store, mode string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `update `+deliveryWriteRelation(mode)+`
		set next_attempt_at = now() - interval '1 second' where published_at is null`); err != nil {
		t.Fatal(err)
	}
}

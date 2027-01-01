package outbox

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func deliveryWriteModes() []string {
	return []string{"compatibility", "state-only"}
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

func deliveryWriteEvents(t *testing.T, database *store.Store, written []model.Event) map[int64][3]string {
	t.Helper()
	found := map[int64][3]string{}
	for _, event := range written {
		var value [3]string
		if err := database.Pool.QueryRow(t.Context(), `select xmin::text, ctid::text, to_jsonb(e)::text from events e where id = $1`, event.ID).Scan(&value[0], &value[1], &value[2]); err != nil {
			t.Fatal(err)
		}
		found[event.ID] = value
	}
	return found
}

func deliveryWriteAssertEvents(t *testing.T, database *store.Store, mode string, before map[int64][3]string, written []model.Event) {
	t.Helper()
	if mode == "state-only" {
		if after := deliveryWriteEvents(t, database, written); !reflect.DeepEqual(after, before) {
			t.Fatalf("state-only settlement changed a committed event's xmin, ctid or value: before=%v after=%v", before, after)
		}
	}
	if mode == "compatibility" {
		for _, event := range written {
			var equal bool
			if err := database.Pool.QueryRow(t.Context(), `select
				(e.published_at, e.attempt_count, e.next_attempt_at, e.published_destinations,
				 e.publish_error, e.refused_destinations, e.owed_keys, e.owed_seq) is not distinct from
				(s.published_at, s.attempt_count, s.next_attempt_at, s.published_destinations,
				 s.publish_error, s.refused_destinations, s.owed_keys, s.owed_seq)
				from events e join event_delivery_state s using (id) where e.id = $1`, event.ID).Scan(&equal); err != nil {
				t.Fatal(err)
			}
			if !equal {
				t.Fatalf("compatibility settlement did not mirror all eight delivery fields for event %d", event.ID)
			}
		}
	}
}

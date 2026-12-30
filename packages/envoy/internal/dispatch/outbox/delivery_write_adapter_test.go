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
	if delay, waiting := box.nextRetry(t.Context(), false, false); !waiting || delay < 50*time.Minute || delay > time.Hour {
		t.Fatalf("the retry measurement lost its fixed future schedule: delay=%s waiting=%t", delay, waiting)
	}
}

func deliveryWriteRelation(mode string) string {
	if mode == "state-only" {
		return "event_delivery_state"
	}
	return "events"
}

func deliveryWriteMakeDue(t *testing.T, database *store.Store, mode string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `update `+deliveryWriteRelation(mode)+`
		set next_attempt_at = now() - interval '1 second' where published_at is null`); err != nil {
		t.Fatal(err)
	}
}

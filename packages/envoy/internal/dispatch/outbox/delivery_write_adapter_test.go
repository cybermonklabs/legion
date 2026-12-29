package outbox

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func deliveryWriteModes() []string {
	return []string{"baseline"}
}

func deliveryWriteHistory(t *testing.T, database *store.Store, count int) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), deliveryWriteHistorySQL(), count, fixtureTime.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update issues set last_seq = $1 where project_key = 'TT'`, count/20); err != nil {
		t.Fatal(err)
	}
}

func deliveryWriteActivate(*testing.T, *store.Store, string) {}

func deliveryWriteRetry(t *testing.T, box *Outbox) {
	t.Helper()
	if delay, waiting := box.nextRetry(t.Context(), false); !waiting || delay < 50*time.Minute || delay > time.Hour {
		t.Fatalf("the retry measurement lost its fixed future schedule: delay=%s waiting=%t", delay, waiting)
	}
}

func deliveryWriteMakeDue(t *testing.T, database *store.Store, _ string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `update events
		set next_attempt_at = now() - interval '1 second' where published_at is null`); err != nil {
		t.Fatal(err)
	}
}

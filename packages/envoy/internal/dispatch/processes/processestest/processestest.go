package processestest

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AgeHeartbeat sets the heartbeat of process instance to age before the database's now(), the clock
// the registry measures by.
func AgeHeartbeat(t testing.TB, database *store.Store, instance string, age time.Duration) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(),
		`update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1`, instance, age.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age process %s's heartbeat by %v: %v (%d rows)", instance, age, err, tag.RowsAffected())
	}
}

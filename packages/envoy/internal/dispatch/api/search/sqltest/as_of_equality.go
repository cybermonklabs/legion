package sqltest

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func AwaitDatabasePast(t *testing.T, database *store.Store, at time.Time) {
	t.Helper()
	testwait.Until(t, "the database's clock to pass "+at.Format(time.RFC3339Nano)+" (the clock it read)", func() (time.Time, bool) {
		var clock time.Time
		var past bool
		if err := database.Pool.QueryRow(t.Context(), `select clock, clock > $1 from clock_timestamp() as database_clock(clock)`, at).Scan(&clock, &past); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		return clock, past
	})
}

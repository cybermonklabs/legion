//go:build testhooks

package search_test

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// The maintenance pass sweeps the write counts of embeddings beside the keys and the search
// records, so the counts fold into hours and leave after 35 days with no loop of their own: two
// rows of one hour five hours ago become one row at the hour's start with their total, and a row
// of 36 days ago is deleted, by one pass (maintenancePass, the work RunMaintenanceSweep runs at
// each tick), read once it has returned.
func TestTheMaintenancePassSweepsTheEmbeddingsWriteCounts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	hour := now.UTC().Add(-5 * time.Hour).Truncate(time.Hour)
	for _, row := range []struct {
		n  int64
		at time.Time
	}{{2, hour.Add(time.Minute)}, {3, hour.Add(2 * time.Minute)}, {7, now.Add(-36 * 24 * time.Hour)}} {
		if _, err := database.Pool.Exec(ctx, `insert into embeddings_write_counts (class, n, at) values ('insert', $1, $2)`, row.n, row.at); err != nil {
			t.Fatalf("stage a write count: %v", err)
		}
	}

	usecases.MaintenancePassForTest(ctx, database.Pool)

	var at time.Time
	var n, rows int64
	if err := database.Pool.QueryRow(ctx, `select min(at), sum(n)::bigint, count(*) from embeddings_write_counts`).Scan(&at, &n, &rows); err != nil {
		t.Fatalf("read the write counts: %v", err)
	}
	if rows != 1 || !at.Equal(hour) || n != 5 {
		t.Fatalf("after a maintenance pass the write counts hold %d rows, the first at %s, summing %d, want one row at %s holding 5",
			rows, at.UTC().Format(time.RFC3339), n, hour.Format(time.RFC3339))
	}
}

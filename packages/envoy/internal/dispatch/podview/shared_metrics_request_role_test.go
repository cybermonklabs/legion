package podview

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestARequestReadsAndRefreshesTheSavedMetricsAsTheOwner(t *testing.T) {
	t.Parallel()
	requests := storetest.Request(t, storetest.Open(t)).Pool
	var seriesCalls, queries atomic.Int32
	monitoring := fakePrometheus(t, nil, &seriesCalls)
	t.Cleanup(monitoring.Close)
	bigQuery := fakeBigQuery(t, &queries, true)
	t.Cleanup(bigQuery.Close)
	reader := New(t.Context(), Config{
		Project: "example-project", Locations: exampleLocations, SpendTable: "example-project.spend.why",
		MonitoringAPI: monitoring.URL, BigQueryAPI: bigQuery.URL,
	}, monitoring.Client(), time.Now, requests)
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "carol", Open: true})
	if _, err := requests.Exec(ctx, `select from podview_metric_cache`); err == nil {
		t.Fatal("the request reads the saved metrics with its own rights, so this test cannot tell whose rights the reader has")
	}
	read := func() Reading {
		t.Helper()
		rows, err := reader.Read(ctx, []Session{boundSession("session-a", podA)})
		if err != nil || len(rows) != 1 {
			t.Fatalf("pod read = %v, %v, want one row", rows, err)
		}
		return rows[0]
	}
	if row := read(); row.SpendUSD != nil {
		t.Fatalf("the first read answers the spend %v, want none before the scan", *row.SpendUSD)
	}
	reader.Wait()
	if row := read(); row.SpendUSD == nil || *row.SpendUSD != 804.28 {
		t.Errorf("the read after the scan = %+v, want the spend 804.28", row)
	}
}

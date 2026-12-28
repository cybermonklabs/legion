package podview

import (
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func (r *Reader) Wait() {
	for _, refresh := range []*metricRefresh{&r.metrics.spend, &r.metrics.turns} {
		refresh.mu.Lock()
		done := refresh.done
		refresh.mu.Unlock()
		if done != nil {
			<-done
		}
	}
}

func TestReplicasSharePodMetricsWithoutRescanning(t *testing.T) {
	database := storetest.Open(t)
	peer := storetest.SecondProcess(t, database)
	var seriesCalls, queries atomic.Int32
	monitoring := fakePrometheus(t, nil, &seriesCalls)
	t.Cleanup(monitoring.Close)
	bigQuery := fakeBigQuery(t, &queries, true)
	t.Cleanup(bigQuery.Close)
	cfg := Config{
		Project: "example-project", Locations: exampleLocations,
		SpendTable: "example-project.spend.why", CallsTable: "example-project.calls.gateway",
		MonitoringAPI: monitoring.URL, BigQueryAPI: bigQuery.URL,
	}
	first := New(t.Context(), cfg, monitoring.Client(), time.Now, database.Pool)
	second := New(t.Context(), cfg, monitoring.Client(), time.Now, peer.Pool)
	sessions := []Session{boundSession("session-a", podA), boundSession("session-b", podB)}
	read := func(reader *Reader) []Reading {
		t.Helper()
		got, err := reader.Read(t.Context(), sessions)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	read(first)
	first.Wait()
	fromFirst := read(first)
	fromSecond := read(second)
	second.Wait()
	for name, rows := range map[string][]Reading{"first": fromFirst, "second": fromSecond} {
		a, b := rows[0], rows[1]
		if a.SpendUSD == nil || *a.SpendUSD != 804.28 || a.SpendReadAt.IsZero() ||
			a.LastTurnAt == nil || !a.LastTurnAt.Equal(time.UnixMicro(1797959700000000)) || a.TurnsReadAt.IsZero() ||
			b.SpendUSD == nil || *b.SpendUSD != 0 || !b.SpendReadAt.Equal(a.SpendReadAt) ||
			b.LastTurnAt != nil || !b.TurnsReadAt.Equal(a.TurnsReadAt) {
			t.Errorf("%s replica: readings = %+v, want the saved spend and last turn for a and a known zero spend and no call for b", name, rows)
		}
	}
	if !fromSecond[0].SpendReadAt.Equal(fromFirst[0].SpendReadAt) || !fromSecond[0].TurnsReadAt.Equal(fromFirst[0].TurnsReadAt) {
		t.Error("replicas returned different snapshot times")
	}
	if got := queries.Load(); got != 2 {
		t.Errorf("BigQuery scans = %d, want one spend and one turn scan across both replicas", got)
	}
}

func TestReplicasDoNotRepeatAFailedPodSpendScan(t *testing.T) {
	database := storetest.Open(t)
	peer := storetest.SecondProcess(t, database)
	var seriesCalls, queries atomic.Int32
	monitoring := fakePrometheus(t, nil, &seriesCalls)
	t.Cleanup(monitoring.Close)
	bigQuery := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/bigquery/v2/projects/example-project/queries" {
			http.NotFound(w, req)
			return
		}
		queries.Add(1)
		http.Error(w, "source unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(bigQuery.Close)
	cfg := Config{
		Project: "example-project", Locations: exampleLocations, SpendTable: "example-project.spend.why",
		MonitoringAPI: monitoring.URL, BigQueryAPI: bigQuery.URL,
	}
	for _, db := range []*store.Pool{database.Pool, peer.Pool} {
		reader := New(t.Context(), cfg, monitoring.Client(), time.Now, db)
		rows, err := reader.Read(t.Context(), []Session{boundSession("session-a", podA)})
		if err != nil {
			t.Fatal(err)
		}
		reader.Wait()
		if rows[0].SpendUSD != nil || !rows[0].SpendReadAt.IsZero() {
			t.Errorf("spend after a failed scan = %+v, want unread", rows[0])
		}
	}
	if got := queries.Load(); got != 1 {
		t.Errorf("BigQuery scans = %d, want one failed scan across both replicas", got)
	}
}

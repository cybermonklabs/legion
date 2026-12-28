package podview

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

func TestRequestPodMetricsRequireDeclaredOwnerOperation(t *testing.T) {
	database := storetest.Open(t)
	requests := storetest.Request(t, database)
	const source = "example-project.spend.why"
	at := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	for _, statement := range []string{
		`insert into podview_metric_cache (metric, session_id, asked_at, source, read_at, spend_usd)
			values ('spend', 'session-a', now() - interval '1 day', '` + source + `', '2026-12-26 12:00Z', 804.28)`,
		`insert into podview_metric_cache (metric, session_id, asked_at, source, read_at, last_turn_at)
			values ('turns', 'session-a', now() - interval '1 day', 'example-project.calls.gateway', '2026-12-26 12:00Z', '2026-12-26 11:00Z')`,
		`update podview_metric_refreshes set attempted_at = now(), held_until = now() + interval '1 hour'`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	var seriesCalls atomic.Int32
	monitoring := fakePrometheus(t, nil, &seriesCalls)
	t.Cleanup(monitoring.Close)
	reader := New(t.Context(), Config{
		Project: "example-project", Locations: exampleLocations,
		SpendTable: source, CallsTable: "example-project.calls.gateway", MonitoringAPI: monitoring.URL,
	}, monitoring.Client(), time.Now, requests.Pool)
	viewer := store.WithViewer(t.Context(), store.Viewer{Open: true, Person: "carol"})
	sessions := []Session{boundSession("session-a", podA)}
	denied := store.WithOwnerRules(viewer, "GET /undeclared-pods", nil)
	rows, err := reader.Read(denied, sessions)
	if err != nil || len(rows) != 1 {
		t.Fatalf("undeclared pod read = %+v, %v, want one pod", rows, err)
	}
	if rows[0].SpendUSD != nil || rows[0].LastTurnAt != nil || !rows[0].SpendReadAt.IsZero() || !rows[0].TurnsReadAt.IsZero() {
		t.Fatalf("undeclared owner operation returned metric figures: %+v", rows[0])
	}
	var fresh bool
	if err := database.Pool.QueryRow(t.Context(), `select bool_or(asked_at > now() - interval '1 minute') from podview_metric_cache`).Scan(&fresh); err != nil || fresh {
		t.Fatalf("undeclared operation recorded demand = %t (%v), want false", fresh, err)
	}
	allowed := store.WithOwnerRules(viewer, "GET /agents/pods", []store.OwnerRule{store.OwnerReadsPodMetrics})
	rows, err = reader.Read(allowed, sessions)
	if err != nil || len(rows) != 1 {
		t.Fatalf("declared pod read = %+v, %v, want one pod", rows, err)
	}
	row := rows[0]
	if row.SpendUSD == nil || *row.SpendUSD != 804.28 || !row.SpendReadAt.Equal(at) ||
		row.LastTurnAt == nil || !row.LastTurnAt.Equal(at.Add(-time.Hour)) || !row.TurnsReadAt.Equal(at) {
		t.Fatalf("declared owner operation returned %+v, want saved spend and turn figures", row)
	}
	if err := database.Pool.QueryRow(t.Context(), `select bool_and(asked_at > now() - interval '1 minute') from podview_metric_cache`).Scan(&fresh); err != nil || !fresh {
		t.Fatalf("declared operation recorded demand = %t (%v), want true", fresh, err)
	}
	probe, _ := storetest.WithOwnRequestStatements(viewer)
	if _, err := requests.Pool.Exec(probe, `select from podview_metric_cache`); !store.ReadSQLState(err).Is("42501") {
		t.Fatalf("a request's read of the raw cache returned %v, want it refused with SQLSTATE 42501", err)
	}
}

func TestRequestPoolRefreshesPodMetricsAsSystemWork(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprintf("source-failed-%t", failed), func(t *testing.T) {
			database := storetest.Open(t)
			requests := storetest.Request(t, database)
			if _, err := database.Pool.Exec(t.Context(), `insert into podview_metric_cache (metric, session_id, asked_at) values ('spend', 'session-a', now())`); err != nil {
				t.Fatal(err)
			}
			bigQuery := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if failed {
					http.Error(w, "source unavailable", http.StatusServiceUnavailable)
					return
				}
				_, _ = w.Write([]byte(`{"jobComplete":true,"jobReference":{"jobId":"spend"},"schema":{"fields":[{"name":"id"},{"name":"value"}]},"rows":[{"f":[{"v":"session-a"},{"v":"804.28"}]}]}`))
			}))
			t.Cleanup(bigQuery.Close)
			reader := New(t.Context(), Config{
				Project: "example-project", SpendTable: "example-project.spend.why", BigQueryAPI: bigQuery.URL,
			}, bigQuery.Client(), time.Now, requests.Pool)
			reader.refreshMetric(spendMetric, "example-project.spend.why", SpendTTL)
			var claimed, released bool
			if err := database.Pool.QueryRow(t.Context(), `select attempted_at > '-infinity'::timestamptz, held_until = '-infinity'::timestamptz from podview_metric_refreshes where metric = 'spend'`).Scan(&claimed, &released); err != nil || !claimed || !released {
				t.Fatalf("refresh claimed=%t released=%t (%v), want both true", claimed, released, err)
			}
			var spend *float64
			if err := database.Pool.QueryRow(t.Context(), `select spend_usd from podview_metric_cache where session_id = 'session-a'`).Scan(&spend); err != nil {
				t.Fatal(err)
			}
			if failed && spend != nil || !failed && (spend == nil || *spend != 804.28) {
				t.Fatalf("refresh spend = %v, source failed=%t", spend, failed)
			}
		})
	}
}

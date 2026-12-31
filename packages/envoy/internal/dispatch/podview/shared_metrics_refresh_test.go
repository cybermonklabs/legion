package podview

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestPodSpendRefreshKeepsPriorValuesAndUsesDemandFromBothReplicas(t *testing.T) {
	database := storetest.Open(t)
	peer := storetest.SecondProcess(t, database)
	var seriesCalls, queries atomic.Int32
	monitoring := fakePrometheus(t, nil, &seriesCalls)
	t.Cleanup(monitoring.Close)
	incoming := make(chan []string, 3)
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	bigQuery := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/bigquery/v2/projects/example-project/queries" {
			http.NotFound(w, req)
			return
		}
		var input struct {
			QueryParameters []struct {
				ParameterValue struct {
					ArrayValues []struct{ Value string } `json:"arrayValues"`
				} `json:"parameterValue"`
			} `json:"queryParameters"`
		}
		if err := json.NewDecoder(req.Body).Decode(&input); err != nil || len(input.QueryParameters) != 1 {
			http.Error(w, "expected session IDs", http.StatusBadRequest)
			return
		}
		attempt := queries.Add(1)
		var ids []string
		for _, item := range input.QueryParameters[0].ParameterValue.ArrayValues {
			ids = append(ids, item.Value)
		}
		if attempt <= 3 {
			incoming <- ids
		}
		switch attempt {
		case 1:
			select {
			case <-released:
			case <-req.Context().Done():
				return
			}
		case 2:
			http.Error(w, "source unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprint(w, `{"jobComplete":true,"jobReference":{"jobId":"spend"},"schema":{"fields":[{"name":"root_session_id"},{"name":"f0_"}]},"rows":[{"f":[{"v":"session-a"},{"v":"804.28"}]}]}`)
	}))
	t.Cleanup(bigQuery.Close)
	defer release()
	cfg := Config{
		Project: "example-project", Locations: exampleLocations, SpendTable: "example-project.spend.why",
		MonitoringAPI: monitoring.URL, BigQueryAPI: bigQuery.URL,
	}
	first := New(t.Context(), cfg, monitoring.Client(), time.Now, database.Pool)
	second := New(t.Context(), cfg, monitoring.Client(), time.Now, peer.Pool)
	read := func(reader *Reader, session Session) Reading {
		t.Helper()
		type result struct {
			rows []Reading
			err  error
		}
		answered := make(chan result, 1)
		go func() {
			rows, err := reader.Read(t.Context(), []Session{session})
			answered <- result{rows, err}
		}()
		res := testwait.Receive(t, "the pod read without waiting for BigQuery", answered)
		if res.err != nil || len(res.rows) != 1 {
			t.Fatalf("pod read = %v, %v, want one row", res.rows, res.err)
		}
		return res.rows[0]
	}
	wantBatch := func(want ...string) {
		t.Helper()
		ids := testwait.Receive(t, "the BigQuery session IDs", incoming)
		slices.Sort(ids)
		if !slices.Equal(ids, want) {
			t.Fatalf("BigQuery scanned %v, want %v", ids, want)
		}
	}
	makeDue := func() {
		t.Helper()
		tag, err := peer.Pool.Exec(t.Context(), `update podview_metric_refreshes
			set attempted_at = attempted_at - interval '1 day' where metric = 'spend'`)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("age the spend attempt: %s, %v", tag, err)
		}
	}
	a, b, c := boundSession("session-a", podA), boundSession("session-b", podB), boundSession("session-c", podA)
	if row := read(first, a); row.SpendUSD != nil || !row.SpendReadAt.IsZero() {
		t.Fatalf("first pod spend before the scan finished = %+v, want unread", row)
	}
	wantBatch("session-a")
	if row := read(second, b); row.SpendUSD != nil || !row.SpendReadAt.IsZero() {
		t.Fatalf("second pod spend before it was scanned = %+v, want unread", row)
	}
	second.Wait()
	if got := queries.Load(); got != 1 {
		t.Fatalf("scans while the first replica's scan is blocked = %d, want 1", got)
	}
	release()
	first.Wait()
	prior := read(second, a)
	if prior.SpendUSD == nil || *prior.SpendUSD != 804.28 || prior.SpendReadAt.IsZero() {
		t.Fatalf("spend after the first successful scan = %+v, want 804.28", prior)
	}

	makeDue()
	read(first, c)
	first.Wait()
	wantBatch("session-a", "session-b", "session-c")
	afterFailure := read(second, a)
	if afterFailure.SpendUSD == nil || *afterFailure.SpendUSD != 804.28 || !afterFailure.SpendReadAt.Equal(prior.SpendReadAt) {
		t.Fatalf("spend after a failed refresh = %+v, want the previous 804.28 and read time", afterFailure)
	}
	if row := read(second, b); row.SpendUSD != nil || !row.SpendReadAt.IsZero() {
		t.Fatalf("new pod's spend after a failed refresh = %+v, want unread", row)
	}
	second.Wait()
	if got := queries.Load(); got != 2 {
		t.Fatalf("scans after the second (failed) attempt = %d, want 2", got)
	}

	makeDue()
	read(first, c)
	first.Wait()
	wantBatch("session-a", "session-b", "session-c")
	if row := read(second, b); row.SpendUSD == nil || *row.SpendUSD != 0 || row.SpendReadAt.IsZero() {
		t.Fatalf("new pod's spend after a successful scan returned no row = %+v, want a known zero", row)
	}
}

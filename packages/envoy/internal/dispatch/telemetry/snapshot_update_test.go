package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
)

func TestASnapshotStoresEachProjectWhoseVisibilityOrRepositoriesChanged(t *testing.T) {
	t.Parallel()
	fake := &fakeClickHouse{}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	boot := []Visibility{
		{Project: "PB", Visibility: "public", EventID: 7, Repositories: []string{"acme/pub"}},
		{Project: "PV", Visibility: "private", EventID: 9, Repositories: []string{}},
	}
	stored := Run(t.Context(), Config{URL: server.URL, Schema: Login{User: "legion_schema"}}, fake.lock,
		func(context.Context) ([]Visibility, error) { return boot, nil }, clock.Real(), time.Millisecond)
	if stored == nil {
		t.Fatal("Run returned no snapshot, though its first run stored one")
	}
	inserts := func() []string {
		t.Helper()
		fake.mu.Lock()
		defer fake.mu.Unlock()
		var rows []string
		for _, statement := range fake.statements {
			if body, ok := strings.CutPrefix(statement, "INSERT INTO events.project_visibility (project_key, visibility, event_id, is_snapshot, repositories) FORMAT JSONEachRow\n"); ok {
				rows = append(rows, body)
			}
		}
		fake.statements = nil
		return rows
	}
	if got := inserts(); len(got) != 1 {
		t.Fatalf("Run inserted the boot snapshot %d times, want once: %q", len(got), got)
	}
	update := func(step string, current []Visibility, want ...string) {
		t.Helper()
		n, err := stored.Refresh(t.Context(), func(context.Context) ([]Visibility, error) { return current, nil })
		if err != nil {
			t.Fatalf("%s: Refresh: %v", step, err)
		}
		var rows []string
		for _, insert := range inserts() {
			rows = append(rows, strings.Split(strings.TrimSuffix(insert, "\n"), "\n")...)
		}
		if n != len(want) || strings.Join(rows, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: Refresh stored %d rows %q, want %q", step, n, rows, want)
		}
	}
	update("a read of what the boot stored, with lower event ids", []Visibility{
		{Project: "PB", Visibility: "public", EventID: 3, Repositories: []string{"acme/pub"}},
		{Project: "PV", Visibility: "private", EventID: 0},
	})
	update("a private project that names a repository after boot", []Visibility{
		{Project: "PB", Visibility: "public", EventID: 3, Repositories: []string{"acme/pub"}},
		{Project: "PV", Visibility: "private", EventID: 0, Repositories: []string{"acme/pub"}},
	}, `{"project_key":"PV","visibility":"private","event_id":9,"is_snapshot":1,"repositories":["acme/pub"]}`)
	update("a project made private with no event, and a project created after boot", []Visibility{
		{Project: "PB", Visibility: "private", EventID: 3, Repositories: []string{"acme/pub"}},
		{Project: "PN", Visibility: "private", EventID: 15, Repositories: []string{"acme/new"}},
		{Project: "PV", Visibility: "private", EventID: 0, Repositories: []string{"acme/pub"}},
	}, `{"project_key":"PB","visibility":"private","event_id":7,"is_snapshot":1,"repositories":["acme/pub"]}`,
		`{"project_key":"PN","visibility":"private","event_id":15,"is_snapshot":1,"repositories":["acme/new"]}`)
	update("a newer visibility event that leaves the visibility as stored", []Visibility{
		{Project: "PB", Visibility: "private", EventID: 3, Repositories: []string{"acme/pub"}},
		{Project: "PN", Visibility: "private", EventID: 15, Repositories: []string{"acme/new"}},
		{Project: "PV", Visibility: "private", EventID: 21, Repositories: []string{"acme/pub"}},
	}, `{"project_key":"PV","visibility":"private","event_id":21,"is_snapshot":1,"repositories":["acme/pub"]}`)

	fake.mu.Lock()
	fake.failAt, fake.failures = "INSERT INTO events.project_visibility (", 1
	fake.mu.Unlock()
	refused := []Visibility{{Project: "PB", Visibility: "public", EventID: 3, Repositories: []string{"acme/pub"}}}
	if _, err := stored.Refresh(t.Context(), func(context.Context) ([]Visibility, error) { return refused, nil }); err == nil {
		t.Fatal("Refresh of a change ClickHouse refuses answered no error")
	}
	inserts()
	update("the change ClickHouse refused, read again", refused,
		`{"project_key":"PB","visibility":"public","event_id":7,"is_snapshot":1,"repositories":["acme/pub"]}`)
	t.Run("capture timeout preserves visibility closure", func(t *testing.T) {
		t.Parallel()
		captureEnded := make(chan struct{})
		releaseCapture := make(chan struct{})
		calls := make(chan string, 4)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if strings.HasPrefix(string(body), "SELECT DISTINCT") {
				calls <- "capture"
				select {
				case <-r.Context().Done():
				case <-releaseCapture:
				}
				close(captureEnded)
				return
			}
			calls <- "visibility"
		}))
		t.Cleanup(server.Close)
		t.Cleanup(func() { close(releaseCapture) })
		snapshot := NewSnapshotForTest(NewClient(server.URL, Login{}), []Visibility{{Project: "AA", Visibility: "public", EventID: 2}})
		snapshot.proofBudget = recordProofBudget
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		changed, err := snapshot.Refresh(ctx, func(ctx context.Context) ([]Visibility, error) {
			select {
			case <-captureEnded:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			calls <- "source"
			if ctx.Err() != nil {
				t.Errorf("capture consumed the source read's deadline: %v", ctx.Err())
			}
			return []Visibility{{Project: "AA", Visibility: "private", EventID: 2}}, nil
		})
		if !errors.Is(err, context.DeadlineExceeded) || changed != 1 {
			t.Fatalf("capture timeout: changed=%d error=%v", changed, err)
		}
		close(calls)
		var got []string
		for call := range calls {
			got = append(got, call)
		}
		if strings.Join(got, ",") != "capture,source,visibility" {
			t.Fatalf("capture timeout ordering: %v", got)
		}
	})
	t.Run("proof failure follows visibility closure", func(t *testing.T) {
		t.Parallel()
		calls := make(chan string, 5)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			switch {
			case strings.HasPrefix(string(body), "SELECT DISTINCT"):
				calls <- "capture"
				_ = json.NewEncoder(w).Encode(recordPublication{Project: "AA", ProjectKey: "AA", Issue: "AA-1", EventID: 3, Type: "plan.recorded", Subject: "private.AA.notifications.dispatch.record.AA.AA-1.plan.recorded"})
				_ = json.NewEncoder(w).Encode(recordPublication{Project: "BB", ProjectKey: "BB", Issue: "BB-1", EventID: 4, Type: "step.recorded", Subject: "private.BB.notifications.dispatch.record.BB.BB-1.step.recorded"})
			case strings.HasPrefix(string(body), "INSERT INTO events.project_visibility"):
				calls <- "visibility"
			case strings.HasPrefix(string(body), "INSERT INTO events.timeline_changes"):
				calls <- "mark"
				if strings.Contains(string(body), `"project":"BB"`) {
					t.Error("the source-private captured row marked its timeline")
				}
			default:
				calls <- "proof"
				if strings.Contains(string(body), `"project":"BB"`) {
					t.Error("proof insert authorized the source-private captured row")
				}
				http.Error(w, "proof refused", http.StatusForbidden)
			}
		}))
		t.Cleanup(server.Close)
		snapshot := NewSnapshotForTest(NewClient(server.URL, Login{}), []Visibility{
			{Project: "AA", Visibility: "public", EventID: 2}, {Project: "BB", Visibility: "public", EventID: 2},
		})
		changed, err := snapshot.Refresh(t.Context(), func(context.Context) ([]Visibility, error) {
			calls <- "source"
			return []Visibility{{Project: "AA", Visibility: "public", EventID: 2}, {Project: "BB", Visibility: "private", EventID: 2}}, nil
		})
		close(calls)
		var gotCalls []string
		for call := range calls {
			gotCalls = append(gotCalls, call)
		}
		if err == nil || changed != 1 || strings.Join(gotCalls, ",") != "capture,source,visibility,mark,proof" {
			t.Fatalf("failed proof closure ordering: changed=%d error=%v calls=%v", changed, err, gotCalls)
		}
		if snapshot.rows["BB"].Visibility != "private" {
			t.Error("failed proof insert discarded the completed private visibility observation")
		}
	})
	t.Run("failed source evidence certifies nothing", func(t *testing.T) {
		t.Parallel()
		calls := make(chan string, 4)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if strings.HasPrefix(string(body), "SELECT DISTINCT") {
				calls <- "capture"
				_ = json.NewEncoder(w).Encode(recordPublication{Project: "AA", ProjectKey: "AA", Issue: "AA-1", EventID: 3, Type: "plan.recorded", Subject: "private.AA.notifications.dispatch.record.AA.AA-1.plan.recorded"})
				return
			}
			calls <- "write"
		}))
		t.Cleanup(server.Close)
		snapshot := NewSnapshotForTest(NewClient(server.URL, Login{}), []Visibility{{Project: "AA", Visibility: "public", EventID: 2}})
		sourceErr := errors.New("source read refused")
		if _, err := snapshot.Refresh(t.Context(), func(context.Context) ([]Visibility, error) { return nil, sourceErr }); !errors.Is(err, sourceErr) {
			t.Fatalf("failed source read: %v", err)
		}
		close(calls)
		var got []string
		for call := range calls {
			got = append(got, call)
		}
		if strings.Join(got, ",") != "capture" {
			t.Fatalf("failed source observation wrote visibility or proof: %v", got)
		}
	})
	t.Run("visibility failure certifies nothing", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var writes []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if strings.HasPrefix(string(body), "SELECT DISTINCT") {
				_ = json.NewEncoder(w).Encode(recordPublication{Project: "AA", ProjectKey: "AA", Issue: "AA-1", EventID: 3, Type: "plan.recorded", Subject: "private.AA.notifications.dispatch.record.AA.AA-1.plan.recorded"})
				return
			}
			mu.Lock()
			writes = append(writes, string(body))
			mu.Unlock()
			http.Error(w, "visibility refused", http.StatusForbidden)
		}))
		t.Cleanup(server.Close)
		snapshot := NewSnapshotForTest(NewClient(server.URL, Login{}), []Visibility{{Project: "AA", Visibility: "public", EventID: 2}})
		if _, err := snapshot.Refresh(t.Context(), func(context.Context) ([]Visibility, error) {
			return []Visibility{{Project: "AA", Visibility: "public", EventID: 2, Repositories: []string{"example/new"}}}, nil
		}); err == nil {
			t.Fatal("refused visibility insert returned no error")
		}
		mu.Lock()
		defer mu.Unlock()
		if len(writes) != 1 || !strings.HasPrefix(writes[0], "INSERT INTO events.project_visibility") {
			t.Fatalf("refused visibility write was followed by a proof: %q", writes)
		}
	})
	t.Run("unchanged passes capture and failed capture is not reused", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		captures, marks, proofs := 0, 0, 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			defer mu.Unlock()
			if strings.HasPrefix(string(body), "SELECT DISTINCT") {
				captures++
				if captures == 1 {
					_ = json.NewEncoder(w).Encode(recordPublication{Project: "AA", ProjectKey: "AA", Issue: "AA-1", EventID: 3, Type: "plan.recorded", Subject: "private.AA.notifications.dispatch.record.AA.AA-1.plan.recorded"})
				} else {
					http.Error(w, "capture refused", http.StatusForbidden)
				}
				return
			}
			if strings.HasPrefix(string(body), "INSERT INTO events.timeline_changes") {
				marks++
				return
			}
			if strings.HasPrefix(string(body), "INSERT INTO events.dispatch_record_publications") {
				proofs++
				return
			}
			t.Errorf("unchanged visibility issued an unexpected write: %s", body)
		}))
		t.Cleanup(server.Close)
		current := []Visibility{{Project: "AA", Visibility: "public", EventID: 2}}
		snapshot := NewSnapshotForTest(NewClient(server.URL, Login{}), current)
		read := func(context.Context) ([]Visibility, error) { return current, nil }
		if changed, err := snapshot.Refresh(t.Context(), read); err != nil || changed != 0 {
			t.Fatalf("unchanged proof refresh: changed=%d error=%v", changed, err)
		}
		if changed, err := snapshot.Refresh(t.Context(), read); err == nil || changed != 0 {
			t.Fatalf("failed unchanged capture: changed=%d error=%v", changed, err)
		}
		mu.Lock()
		defer mu.Unlock()
		if captures != 2 || marks != 1 || proofs != 1 {
			t.Fatalf("capture retry reused a prior list: captures=%d marks=%d proofs=%d", captures, marks, proofs)
		}
	})
}

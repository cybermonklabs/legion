package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func seedBurstIssues(t *testing.T, conn *pgx.Conn, n int) []windowEndBurstIssue {
	t.Helper()
	if _, err := conn.Exec(t.Context(), `create table public.issues (key text primary key, title text not null, closed_at timestamptz)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), `insert into public.issues (key, title)
		select 'TEST-' || lpad(n::text, 3, '0'), 'Seed title ' || n from generate_series($1::int, 1, -1) n`, n+1); err != nil {
		t.Fatal(err)
	}
	issues, err := readWindowEndBurstIssues(t.Context(), conn, n, nil)
	if err != nil {
		t.Fatal(err)
	}
	return issues
}

//nolint:paralleltest // the burst must finish inside a one-second wall-clock window.
func TestTheWindowEndBurstEditsTheSameIssuesWithTheSameTexts(t *testing.T) {
	const n = 10
	const token = "local-test-bearer"
	for _, short := range []bool{false, true} {
		name := "30 seconds before the end of a long window"
		if short {
			name = "the start of a short window"
		}
		t.Run(name, func(t *testing.T) {
			conn, _ := openSamplerTestDB(t)
			seedBurstIssues(t, conn, n+2)
			if _, err := conn.Exec(t.Context(), `update public.issues set closed_at = now() where key = 'TEST-001'`); err != nil {
				t.Fatal(err)
			}
			plan := replayPlan{IssueKeys: []string{"TEST-002"}}
			issues, err := readWindowEndBurstIssues(t.Context(), conn, n, plan.IssueKeys)
			if err != nil {
				t.Fatal(err)
			}
			titles := make(map[string]string, n)
			for i, issue := range issues {
				key, title := fmt.Sprintf("TEST-%03d", i+3), fmt.Sprintf("Seed title %d", i+3)
				if issue.key != key || issue.title != title {
					t.Fatalf("seed issue %d = %+v, want %s with title %q", i, issue, key, title)
				}
				titles["/api/v1/issues/"+key] = title + " (window-end burst)"
			}
			wantRefusal := fmt.Sprintf("holds only %d open issues the replay does not write", n+1)
			if _, err := readWindowEndBurstIssues(t.Context(), conn, n+2, plan.IssueKeys); err == nil || !strings.Contains(err.Error(), wantRefusal) {
				t.Fatalf("read %d seed issues: got %v, want refusal containing %q", n+2, err, wantRefusal)
			}

			start := time.Now().Add(50 * time.Millisecond)
			winStart, winEnd := start.Add(-time.Second), start.Add(30*time.Second)
			if short {
				winStart, winEnd = start, start.Add(time.Second)
			}
			var mu sync.Mutex
			var active, peak int
			counts := map[string]int{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				active++
				peak = max(peak, active)
				counts[r.URL.Path]++
				mu.Unlock()
				var body struct {
					Title string            `json:"title"`
					Actor map[string]string `json:"actor"`
				}
				want, known := titles[r.URL.Path]
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !known || body.Title != want || r.Method != http.MethodPatch || r.Header.Get("Authorization") != "Bearer "+token || body.Actor["kind"] != "session" || body.Actor["id"] == "" {
					t.Errorf("want authenticated issue PATCH with title %q and a session actor, got %s %s %+v (%v)", want, r.Method, r.URL, body, err)
				}
				if time.Now().Before(start) {
					t.Errorf("burst reached %s before %s", r.URL.Path, start)
				}
				sleepUntil(r.Context(), start.Add(100*time.Millisecond))
				mu.Lock()
				active--
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(srv.Close)
			a := newAPI(srv.URL, token, 8)
			t.Cleanup(a.client.CloseIdleConnections)
			if zero := runWindowEndBurst(t.Context(), a, nil, winStart, winEnd); zero.Issues != 0 || zero.OK != 0 || !zero.StartedAt.IsZero() {
				t.Fatalf("zero-issue burst = %+v", zero)
			}
			record := runWindowEndBurst(t.Context(), a, issues, winStart, winEnd)
			if err := record.failure(); err != nil || record.Issues != n || record.OK != n || record.StartedAt.Before(start) || record.LastAnswerAt.Before(record.StartedAt) || record.LastAnswerAt.After(winEnd) {
				t.Errorf("burst = %+v (%v), want %d 2xx answers within the window", record, err, n)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(counts) != n || peak > 8 {
				t.Errorf("burst reached %d distinct issues with %d at once, want %d issues at most 8 at once", len(counts), peak, n)
			}
			for path := range titles {
				if count := counts[path]; count != 1 {
					t.Errorf("%s reached %d times, want once", path, count)
				}
			}
		})
	}
}

//nolint:paralleltest // each answer is judged against a 500 ms wall-clock window.
func TestALateWindowEndBurstFailsTheStep(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		late   bool
	}{
		{"all answers before the window ends", http.StatusOK, false},
		{"a failed answer", http.StatusInternalServerError, false},
		{"a late 2xx answer", http.StatusOK, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			end := start.Add(500 * time.Millisecond)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.late {
					sleepUntil(r.Context(), end.Add(time.Millisecond))
				}
				if tc.status == http.StatusInternalServerError {
					http.Error(w, "refused title", tc.status)
					return
				}
				w.WriteHeader(tc.status)
			}))
			t.Cleanup(srv.Close)
			a := newAPI(srv.URL, "local-test-bearer", 1)
			t.Cleanup(a.client.CloseIdleConnections)
			record := runWindowEndBurst(t.Context(), a, []windowEndBurstIssue{{"TEST-001", "Seed title 1"}}, start, end)
			path := filepath.Join(t.TempDir(), "meta.json")
			if err := writePGJSON(path, metaFile{WindowEndBurst: &record}); err != nil {
				t.Fatal(err)
			}
			var meta struct {
				Burst *windowEndBurstRecord `json:"window_end_burst"`
			}
			if err := readJSONFile(path, &meta); err != nil {
				t.Fatal(err)
			}
			wantOK, wantFailed, wantLate := 1, 0, 0
			if tc.late {
				wantLate = 1
			}
			if tc.status == http.StatusInternalServerError {
				wantOK, wantFailed = 0, 1
			}
			got := meta.Burst
			if got == nil || got.Issues != 1 || got.OK != wantOK || got.Failed != wantFailed || got.Late != wantLate || got.LastAnswerAt.After(end) != tc.late {
				t.Fatalf("window_end_burst = %+v, want 1 issue, %d ok, %d failed, %d late", got, wantOK, wantFailed, wantLate)
			}
			if wantFailed == 1 && !strings.Contains(got.FirstError, "TEST-001: HTTP 500 refused title") {
				t.Errorf("first_error = %q, want the PATCH failure text", got.FirstError)
			}
			if err := got.failure(); (err != nil) != (wantFailed+wantLate > 0) {
				t.Errorf("step failure = %v for burst %+v", err, got)
			}
		})
	}
}

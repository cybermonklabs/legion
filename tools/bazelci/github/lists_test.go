package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestWorkflowRunsReadsAnIntervalOfMoreThanOneQueryListsInParts lists 2,500 runs, one every 36
// seconds over 25 hours, from a server that, as GitHub does, lists at most 1,000 runs of a query
// whatever its total_count.
func TestWorkflowRunsReadsAnIntervalOfMoreThanOneQueryListsInParts(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	const runs = 2500
	created := func(id int) time.Time { return start.Add(time.Duration(id) * 36 * time.Second) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lo, hi, ok := strings.Cut(r.URL.Query().Get("created"), "..")
		from, errFrom := time.Parse(time.RFC3339, lo)
		last, errLast := time.Parse(time.RFC3339, hi)
		if !ok || errFrom != nil || errLast != nil || r.URL.Path != "/repos/o/r/actions/workflows/ci.yaml/runs" {
			t.Errorf("%s created %q", r.URL.Path, r.URL.Query().Get("created"))
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		var matched []map[string]any
		for id := range runs {
			if at := created(id); !at.Before(from) && !at.After(last) {
				matched = append(matched, map[string]any{"id": id + 1, "created_at": at.Format(time.RFC3339)})
			}
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		listed := matched[:min(len(matched), 1000)]
		lo2, hi2 := min((page-1)*100, len(listed)), min(page*100, len(listed))
		json.NewEncoder(w).Encode(map[string]any{"total_count": len(matched), "workflow_runs": listed[lo2:hi2]})
	}))
	t.Cleanup(server.Close)
	c := NewClient(server.URL, "o/r", "")
	got, err := c.WorkflowRuns(context.Background(), "ci.yaml", start, start.Add(25*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int64]bool{}
	for _, r := range got {
		seen[r.ID] = true
	}
	if len(got) != runs || len(seen) != runs {
		t.Errorf("%d runs listed, %d of them distinct; want each of %d once", len(got), len(seen), runs)
	}
	// The control: an interval that holds the first 1,000 runs alone needs one query's pages.
	if few, err := c.WorkflowRuns(context.Background(), "ci.yaml", start, created(1000)); err != nil || len(few) != 1000 {
		t.Errorf("the first 1,000: %d runs, %v", len(few), err)
	}
}

// artifactServer lists n artifacts named name, newest first, one an hour back from newest.
func artifactServer(t *testing.T, name string, n int, newest time.Time) (*Client, *int) {
	t.Helper()
	var mu sync.Mutex
	pages := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		size, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		if r.URL.Path != "/repos/o/r/actions/artifacts" || r.URL.Query().Get("name") != name || size < 1 || size > 100 {
			t.Errorf("%s?%s", r.URL.Path, r.URL.RawQuery)
		}
		mu.Lock()
		pages++
		mu.Unlock()
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		var list []map[string]any
		for i := (page - 1) * size; i < min(page*size, n); i++ {
			list = append(list, map[string]any{"id": n - i, "name": name, "created_at": newest.Add(-time.Duration(i) * time.Hour).Format(time.RFC3339),
				"digest": fmt.Sprintf("sha256:%064d", n-i), "workflow_run": map[string]any{"id": 1000 + n - i, "head_branch": "main", "repository_id": 7, "head_repository_id": 7}})
		}
		json.NewEncoder(w).Encode(map[string]any{"total_count": n, "artifacts": list})
	}))
	t.Cleanup(server.Close)
	return NewClient(server.URL, "o/r", ""), &pages
}

func TestNamedArtifactsReadsNoPageOlderThanItsStart(t *testing.T) {
	t.Parallel()
	newest := time.Date(2026, 12, 18, 23, 0, 0, 0, time.UTC)
	c, pages := artifactServer(t, "ci-results-1", 500, newest)
	got, err := c.NamedArtifacts(context.Background(), "ci-results-1", newest.Add(-150*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 151 || *pages != 2 {
		t.Errorf("%d artifacts in %d pages, want the 151 created since the start, from 2 pages", len(got), *pages)
	}
	a := got[0]
	if a.Digest != fmt.Sprintf("sha256:%064d", 500) || a.WorkflowRun.ID != 1500 || a.WorkflowRun.HeadBranch != "main" || a.WorkflowRun.HeadRepositoryID != 7 || a.WorkflowRun.RepositoryID != 7 {
		t.Errorf("the newest artifact: %+v, want its digest and its run's identity", a)
	}
}

func TestANamedListThatEndsShortOfItsStartIsAnError(t *testing.T) {
	t.Parallel()
	newest := time.Date(2026, 12, 18, 23, 0, 0, 0, time.UTC)
	// GitHub counts 500 and answers 200: every later page is empty, as a capped list is.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		var list []map[string]any
		for i := (page - 1) * 100; i < min(page*100, 200); i++ {
			list = append(list, map[string]any{"id": 500 - i, "name": "ci-results-1", "created_at": newest.Add(-time.Duration(i) * time.Hour).Format(time.RFC3339)})
		}
		json.NewEncoder(w).Encode(map[string]any{"total_count": 500, "artifacts": list})
	}))
	t.Cleanup(server.Close)
	_, err := NewClient(server.URL, "o/r", "").NamedArtifacts(context.Background(), "ci-results-1", newest.Add(-300*time.Hour))
	if err == nil || !strings.Contains(err.Error(), "ended at 200 of the 500 artifacts") {
		t.Errorf("a capped list: %v, want an error naming where it ended", err)
	}
	whole, _ := artifactServer(t, "ci-results-1", 50, newest)
	if got, err := whole.NamedArtifacts(context.Background(), "ci-results-1", newest.Add(-300*time.Hour)); err != nil || len(got) != 50 {
		t.Errorf("a whole list newer than its start: %d artifacts, %v; want all 50", len(got), err)
	}
}

func TestADownloadIsHeldToItsListedDigest(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("abc")) }))
	t.Cleanup(server.Close)
	c := NewClient(server.URL, "o/r", "")
	abc := "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	for name, d := range map[string]struct {
		digest, want string
	}{
		"its digest":       {abc, ""},
		"another digest":   {"sha256:" + strings.Repeat("0", 64), "its archive's SHA-256 is ba7816bf"},
		"no listed digest": {"", "its listing gives no sha256 digest"},
	} {
		err := c.Download(context.Background(), Artifact{ID: 1, Name: "a", SizeInBytes: 3, Digest: d.digest}, filepath.Join(t.TempDir(), "a.zip"))
		if (d.want == "" && err != nil) || (d.want != "" && (err == nil || !strings.Contains(err.Error(), d.want))) {
			t.Errorf("%s: %v, want %q", name, err, d.want)
		}
	}
}

func TestBranchCommitsListsEveryPage(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	until := since.Add(7 * 24 * time.Hour)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/repos/o/r/commits" || q.Get("sha") != "main" || q.Get("since") != since.Format(time.RFC3339) || q.Get("until") != until.Format(time.RFC3339) {
			t.Errorf("%s?%s", r.URL.Path, r.URL.RawQuery)
		}
		page, _ := strconv.Atoi(q.Get("page"))
		var list []map[string]any
		for i := (page - 1) * 100; i < min(page*100, 230); i++ {
			list = append(list, map[string]any{"sha": fmt.Sprintf("%040d", i), "commit": map[string]any{"committer": map[string]any{"date": since.Format(time.RFC3339)}}})
		}
		json.NewEncoder(w).Encode(list)
	}))
	t.Cleanup(server.Close)
	got, err := NewClient(server.URL, "o/r", "").BranchCommits(context.Background(), "main", since, until)
	if err != nil || len(got) != 230 || got[229] != fmt.Sprintf("%040d", 229) {
		t.Errorf("%d commits, %v; want all 230", len(got), err)
	}
}

// TestARateLimitedReadWaitsAsGitHubSaysAndTriesAgain answers a read with GitHub's two forms of a
// spent budget, then with the answer.
func TestARateLimitedReadWaitsAsGitHubSaysAndTriesAgain(t *testing.T) {
	t.Parallel()
	reset := time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)
	now := reset.Add(-90 * time.Second)
	for _, c := range []struct {
		name   string
		header map[string]string
		status int
		want   time.Duration
	}{
		{"retry-after", map[string]string{"Retry-After": "7"}, http.StatusTooManyRequests, 7 * time.Second},
		{"spent primary budget", map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": strconv.FormatInt(reset.Unix(), 10)}, http.StatusForbidden, 90 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if calls == 1 {
					for k, v := range c.header {
						w.Header().Set(k, v)
					}
					http.Error(w, `{"message": "API rate limit exceeded"}`, c.status)
					return
				}
				w.Header().Set("X-RateLimit-Limit", "15000")
				w.Header().Set("X-RateLimit-Remaining", "14000")
				json.NewEncoder(w).Encode(map[string]any{"id": 5})
			}))
			t.Cleanup(server.Close)
			client := NewClient(server.URL, "o/r", "")
			var waited []time.Duration
			client.now = func() time.Time { return now }
			client.sleep = func(_ context.Context, d time.Duration) error { waited = append(waited, d); return nil }
			run, err := client.Run(context.Background(), 5)
			if err != nil || run.ID != 5 || calls != 2 || len(waited) != 1 || waited[0] != c.want {
				t.Errorf("run %+v, %v after %d calls and waits %v; want run 5 after one wait of %v", run, err, calls, waited, c.want)
			}
		})
	}
}

func TestAServerFaultIsTriedThreeTimes(t *testing.T) {
	t.Parallel()
	for _, faults := range []int{2, 3} {
		calls := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if calls <= faults {
				http.Error(w, "bad gateway", http.StatusBadGateway)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"id": 5})
		}))
		client := NewClient(server.URL, "o/r", "")
		client.sleep = func(context.Context, time.Duration) error { return nil }
		_, err := client.Run(context.Background(), 5)
		server.Close()
		if faults == 2 && (err != nil || calls != 3) || faults == 3 && (err == nil || calls != 3) {
			t.Errorf("%d faults: %v after %d calls; want the third try to decide", faults, err, calls)
		}
	}
}

func TestEachHoursLowestRemainingIsKeptAndABudgetUnderAFifthIsWarned(t *testing.T) {
	t.Parallel()
	remaining := []string{"9000", "2500", "4000"}
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "15000")
		w.Header().Set("X-RateLimit-Remaining", remaining[calls])
		w.Header().Set("X-RateLimit-Resource", "core")
		calls++
		json.NewEncoder(w).Encode(map[string]any{"id": 5})
	}))
	t.Cleanup(server.Close)
	client := NewClient(server.URL, "o/r", "")
	hour := time.Date(2026, 12, 18, 20, 10, 0, 0, time.UTC)
	client.now = func() time.Time { return hour }
	for range remaining {
		if _, err := client.Run(context.Background(), 5); err != nil {
			t.Fatal(err)
		}
	}
	readings := client.Readings()
	if len(readings) != 1 || readings[0].Hour != hour.Truncate(time.Hour) || readings[0].Limit != 15000 || readings[0].Lowest != 2500 || readings[0].Calls != 3 || !readings[0].Low() {
		t.Errorf("readings %+v, want one hour whose lowest remaining is 2,500 of 15,000, under a fifth", readings)
	}
}

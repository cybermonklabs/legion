package github

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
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
		if !ok || errFrom != nil || errLast != nil {
			t.Errorf("created %q", r.URL.Query().Get("created"))
			http.Error(w, "bad created", http.StatusBadRequest)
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

// TestAJobListIsReadInPagesOf100OrElse30 lists a run of 130 jobs from a server that answers pages
// of 100, and from one that, as GitHub does for such a run, answers 502 to a page of 100.
func TestAJobListIsReadInPagesOf100OrElse30(t *testing.T) {
	t.Parallel()
	const jobs = 130
	serve := func(refuse100 bool) (*Client, map[int]int) {
		var mu sync.Mutex
		sizes := map[int]int{}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			size, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			mu.Lock()
			sizes[size]++
			mu.Unlock()
			if refuse100 && size > 30 {
				http.Error(w, `{"message": "Server Error"}`, http.StatusBadGateway)
				return
			}
			var list []map[string]any
			for id := (page-1)*size + 1; id <= min(page*size, jobs); id++ {
				list = append(list, map[string]any{"id": id, "name": "j"})
			}
			json.NewEncoder(w).Encode(map[string]any{"total_count": jobs, "jobs": list})
		}))
		t.Cleanup(server.Close)
		c := NewClient(server.URL, "o/r", "")
		c.backoff = time.Millisecond
		return c, sizes
	}
	answers, sizes := serve(false)
	if got, err := answers.Jobs(context.Background(), 1, 2); err != nil || len(got) != jobs || !maps.Equal(sizes, map[int]int{100: 2}) {
		t.Errorf("a server that answers pages of 100: %d jobs, %v, requests by page size %v; want all %d in two pages of 100", len(got), err, sizes, jobs)
	}
	refuses, sizes := serve(true)
	got, err := refuses.Jobs(context.Background(), 1, 2)
	if err != nil || len(got) != jobs || got[jobs-1].ID != jobs || !maps.Equal(sizes, map[int]int{100: 3, 30: 5}) {
		t.Errorf("a server that refuses pages of 100: %d jobs, %v, requests by page size %v; want all %d after three tries at 100 and five pages of 30", len(got), err, sizes, jobs)
	}
}

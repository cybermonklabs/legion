package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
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

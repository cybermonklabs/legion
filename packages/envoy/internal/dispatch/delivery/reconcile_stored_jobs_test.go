package delivery

import (
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// storedJobsGitHub answers a deploy workflow whose run listing holds runs, each completed, and the
// jobs listing of each run with one finished job, counting the jobs requests each run is read
// with.
type storedJobsGitHub struct {
	fake *fakeGitHub

	mu    sync.Mutex
	asked map[string]int
}

func newStoredJobsGitHub(t *testing.T, runs ...int) *storedJobsGitHub {
	t.Helper()
	g := &storedJobsGitHub{fake: newFakeGitHub(t), asked: map[string]int{}}
	g.fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	listed := make([]map[string]any, len(runs))
	for i, id := range runs {
		listed[i] = map[string]any{
			"id": id, "head_sha": fmt.Sprintf("%040x", id), "html_url": fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id),
			"status": "completed", "conclusion": "success",
			"run_started_at": "2024-01-01T02:00:00Z", "created_at": "2024-01-01T02:00:00Z", "updated_at": "2024-01-01T02:10:00Z",
			"head_commit": map[string]any{"timestamp": "2024-01-01T01:55:00Z"}, "pull_requests": []any{},
		}
	}
	g.fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fdeploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": len(listed), "workflow_runs": listed})
	})
	g.fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fpr-checks.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	})
	g.fake.handle("GET /repos/acme/widgets/actions/runs/{id}/jobs", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.asked[r.PathValue("id")]++
		g.mu.Unlock()
		mustEncode(t, w, map[string]any{"total_count": 1, "jobs": []any{map[string]any{
			"name": "build", "started_at": "2024-01-01T02:00:00Z", "completed_at": "2024-01-01T02:05:00Z", "conclusion": "success",
		}}})
	})
	return g
}

// requests is how many jobs requests every run was read with so far.
func (g *storedJobsGitHub) requests() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, asked := range g.asked {
		n += asked
	}
	return n
}

// requestsOf is how many jobs requests run was read with so far.
func (g *storedJobsGitHub) requestsOf(run int) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asked[strconv.Itoa(run)]
}

// A pass reads no jobs of a completed run whose jobs it stored after the run ended: the first pass
// reads the jobs of each of three completed runs, finished every one, and the next pass, whose
// listing holds the same three runs, reads none of them again.
func TestAPassReadsNoJobsOfACompletedRunWhoseJobsAreStored(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	github := newStoredJobsGitHub(t, 940, 941, 942)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), unrenamed())

	reconcile.runOnce(ctx)
	if got := github.requests(); got != 3 {
		t.Fatalf("the first pass read jobs %d times, want once for each of the 3 completed runs", got)
	}
	before := github.requests()
	reconcile.runOnce(ctx)
	read := github.requests() - before
	t.Logf("jobs requests of one pass over 3 completed runs whose jobs are stored: %d", read)
	if read != 0 {
		t.Fatalf("the pass after the jobs were stored read jobs %d times, want none", read)
	}
}

// A run whose stored jobs were read while it ran is read again once it has completed: the stored
// listing holds an unfinished job, so it may be missing some, and the pass reads the run's jobs and
// stores them finished.
func TestARunWhoseStoredJobsWereReadWhileItRanIsReadAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	github := newStoredJobsGitHub(t, 950)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), unrenamed())
	// The jobs read while the run ran: one job, not yet finished.
	if err := UpsertRun(ctx, pool, DeliveryRun{
		Repo: "acme/widgets", RunID: 950, Kind: DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("%040x", 950),
		HeadCommitAt: *ptrTime("2024-01-01T01:55:00Z"), StartedAt: *ptrTime("2024-01-01T02:00:00Z"),
		URL: "https://github.com/acme/widgets/actions/runs/950",
	}); err != nil {
		t.Fatalf("store the running run: %v", err)
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 950, []DeliveryRunJob{
		{Repo: "acme/widgets", RunID: 950, Name: "build", StartedAt: ptrTime("2024-01-01T02:00:00Z")},
	}, false); err != nil {
		t.Fatalf("store the jobs read while the run ran: %v", err)
	}

	reconcile.runOnce(ctx)
	if got := github.requestsOf(950); got != 1 {
		t.Fatalf("the pass read the jobs of the completed run %d times, want once: its stored jobs were read while it ran", got)
	}
	jobs, err := ListRunJobs(ctx, pool, "acme/widgets", 950)
	if err != nil {
		t.Fatalf("list the stored jobs: %v", err)
	}
	if len(jobs) != 1 || jobs[0].CompletedAt == nil {
		t.Fatalf("stored jobs %+v, want the one job finished", jobs)
	}
}

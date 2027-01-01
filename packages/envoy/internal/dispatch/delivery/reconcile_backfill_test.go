package delivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func backfillRun(id int64, created time.Time) map[string]any {
	stamp := created.UTC().Format(time.RFC3339)
	return map[string]any{
		"id": id, "head_sha": fmt.Sprintf("sha%d", id), "status": "completed", "conclusion": "success",
		"html_url":   fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id),
		"created_at": stamp, "run_started_at": stamp, "updated_at": created.Add(5 * time.Minute).UTC().Format(time.RFC3339),
		"head_branch": "topic", "event": "pull_request",
		"head_commit":   map[string]any{"timestamp": stamp},
		"pull_requests": []any{},
	}
}

type backfillFake struct {
	t       *testing.T
	runs    []map[string]any
	perPage int

	mu       sync.Mutex
	listings []string
	jobs     []int64
	limit    func(created string, page int) bool
}

func newBackfillFake(t *testing.T, runs []map[string]any, perPage int) (*backfillFake, *fakeGitHub) {
	t.Helper()
	fake := &backfillFake{t: t, runs: runs, perPage: perPage}
	github := newFakeGitHub(t)
	github.handle(prChecksRunsRoute, fake.list)
	github.handle("GET /repos/acme/widgets/actions/runs/{id}/jobs", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			t.Errorf("jobs request for run %q: %v", r.PathValue("id"), err)
		}
		fake.mu.Lock()
		fake.jobs = append(fake.jobs, id)
		fake.mu.Unlock()
		mustEncode(t, w, map[string]any{"total_count": 1, "jobs": []map[string]any{{
			"name": "widgets-release / widgets-release", "conclusion": "success",
			"started_at": "2026-09-01T00:00:00Z", "completed_at": "2026-09-01T00:05:00Z",
		}}})
	})
	return fake, github
}

func (f *backfillFake) list(w http.ResponseWriter, r *http.Request) {
	created := r.URL.Query().Get("created")
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	f.mu.Lock()
	f.listings = append(f.listings, fmt.Sprintf("%s page %d", created, page))
	limited := f.limit != nil && f.limit(created, page)
	f.mu.Unlock()
	if limited {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
		return
	}
	since, until, err := parseCreatedWindow(created)
	if err != nil {
		refuseRequest(f.t, w, "%v", err)
		return
	}
	var inWindow []map[string]any
	for _, run := range f.runs {
		at, _ := time.Parse(time.RFC3339, run["created_at"].(string))
		if !at.Before(since) && !at.After(until) {
			inWindow = append(inWindow, run)
		}
	}
	slices.SortFunc(inWindow, func(a, b map[string]any) int {
		return -compareStrings(a["created_at"].(string), b["created_at"].(string))
	})
	start := min((page-1)*f.perPage, len(inWindow))
	end := min(start+f.perPage, len(inWindow))
	if end < len(inWindow) {
		githubtest.LinkNextPage(w, r, page+1)
	}
	mustEncode(f.t, w, map[string]any{"total_count": len(inWindow), "workflow_runs": inWindow[start:end]})
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func (f *backfillFake) listingCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.listings)
}

func (f *backfillFake) jobCalls() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.jobs)
}

func hourWindow(start time.Time) string {
	return start.UTC().Format(time.RFC3339) + ".." + start.Add(time.Hour-time.Second).UTC().Format(time.RFC3339)
}

const backfillWorkflow = ".github/workflows/pr-checks.yml"

func checksBackfill(t *testing.T, reconcile *Reconcile) (through, beganAt time.Time, found bool) {
	t.Helper()
	row, err := readBackfillProgress(t.Context(), reconcile.pool, checksBackfillStep, runsProgressScope("acme/widgets", backfillWorkflow))
	if err != nil {
		t.Fatalf("read backfill progress: %v", err)
	}
	return row.through, row.beganAt, row.found
}

func storedRunIDs(t *testing.T, reconcile *Reconcile) []int64 {
	t.Helper()
	rows, err := reconcile.pool.Query(t.Context(), `select run_id from delivery_runs where repo = 'acme/widgets' order by run_id`)
	if err != nil {
		t.Fatalf("list stored runs: %v", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan run id: %v", err)
		}
		ids = append(ids, id)
	}
	return ids
}

func startBackfill(t *testing.T, reconcile *Reconcile, through, beganAt time.Time) {
	t.Helper()
	if err := StartBackfillProgress(t.Context(), reconcile.pool, checksBackfillStep, runsProgressScope("acme/widgets", backfillWorkflow), through, beganAt); err != nil {
		t.Fatalf("start backfill: %v", err)
	}
}

func (r *Reconcile) backfillChecks(t *testing.T, now time.Time) {
	t.Helper()
	r.backfillChecksRuns(t.Context(), "acme", "widgets", DeliverySettings{
		DeployRepo: "acme/widgets", PRChecksWorkflowPath: backfillWorkflow, DeployWorkflowPath: ".github/workflows/deploy.yml",
	}, now)
}

func TestBackfillRunsAdvancesOneFinishedHourAtATime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	hourA := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	hourB, hourC := hourA.Add(time.Hour), hourA.Add(2*time.Hour)
	var runs []map[string]any
	for i, at := range []time.Time{hourA.Add(5 * time.Minute), hourA.Add(20 * time.Minute), hourA.Add(40 * time.Minute)} {
		runs = append(runs, backfillRun(int64(100+i), at))
	}
	for i, at := range []time.Time{hourB.Add(5 * time.Minute), hourB.Add(15 * time.Minute), hourB.Add(30 * time.Minute), hourB.Add(50 * time.Minute)} {
		runs = append(runs, backfillRun(int64(200+i), at))
	}
	for i, at := range []time.Time{hourC.Add(10 * time.Minute), hourC.Add(45 * time.Minute)} {
		runs = append(runs, backfillRun(int64(300+i), at))
	}
	fake, github := newBackfillFake(t, runs, 2)
	fake.limit = func(created string, page int) bool { return created == hourWindow(hourB) && page == 2 }
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	now := hourA.Add(3 * time.Hour)
	startBackfill(t, reconcile, hourA, now)

	reconcile.backfillChecks(t, now)
	through, beganAt, _ := checksBackfill(t, reconcile)
	if !through.Equal(hourB) || !beganAt.Equal(now) {
		t.Fatalf("after the rate-limited pass: through, began_at = %v, %v, want %v (the end of hour A), %v", through, beganAt, hourB, now)
	}
	if got, want := storedRunIDs(t, reconcile), []int64{100, 101, 102}; !slices.Equal(got, want) {
		t.Fatalf("stored runs after the rate-limited pass = %v, want hour A's %v and none of hour B's", got, want)
	}
	for _, id := range []int64{100, 101, 102} {
		run, err := ScanRun(pool.QueryRow(ctx, `select `+RunColumns+` from delivery_runs where repo = 'acme/widgets' and run_id = $1`, id))
		if err != nil || run.Kind != DeliveryRunKindPRChecks || run.HeadBranch == nil || *run.HeadBranch != "topic" || run.Event == nil || *run.Event != "pull_request" {
			t.Fatalf("run %d = %+v, %v, want a pull-request check stored with head_branch topic and event pull_request", id, run, err)
		}
	}

	fake.limit = nil
	before := len(fake.listingCalls())
	reconcile.backfillChecks(t, now)
	second := fake.listingCalls()[before:]
	wantSecond := []string{
		hourWindow(hourB) + " page 1", hourWindow(hourB) + " page 2",
		hourWindow(hourC) + " page 1",
	}
	if !slices.Equal(second, wantSecond) {
		t.Fatalf("second pass listings = %v, want hour B in full then hour C: %v", second, wantSecond)
	}
	if got, want := storedRunIDs(t, reconcile), []int64{100, 101, 102, 200, 201, 202, 203, 300, 301}; !slices.Equal(got, want) {
		t.Fatalf("stored runs after the second pass = %v, want every run %v", got, want)
	}
	through, beganAt, _ = checksBackfill(t, reconcile)
	if through.Before(beganAt) {
		t.Fatalf("after the second pass: through %v is before began_at %v, want the step finished", through, beganAt)
	}

	before = len(fake.listingCalls())
	reconcile.backfillChecks(t, now)
	if third := fake.listingCalls()[before:]; len(third) != 0 {
		t.Fatalf("a third pass listed %v, want nothing once the step is finished", third)
	}
}

// TestBackfillRunsResumesWhereTheOtherReleaseLeftIt: a backfill's progress is measured against
// the workflow alone, as the previous release records it, so at a deploy of this release, and at
// each turn the two releases take during the roll, the walk resumes where the other release left
// it rather than starting again over the backfill window. The previous release names the scope by
// the repository and the workflow path, space-separated. It recorded hour A walked; this release
// lists from hour B, and a rate limit stops it in hour C. The previous release then finishes the
// walk, and this release's next pass lists nothing.
func TestBackfillRunsResumesWhereTheOtherReleaseLeftIt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	hourA := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	hourB, hourC := hourA.Add(time.Hour), hourA.Add(2*time.Hour)
	runs := []map[string]any{backfillRun(100, hourA.Add(5*time.Minute)), backfillRun(200, hourB.Add(5*time.Minute)), backfillRun(300, hourC.Add(5*time.Minute))}
	fake, github := newBackfillFake(t, runs, 10)
	fake.limit = func(created string, page int) bool { return created == hourWindow(hourC) }
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	now := hourA.Add(3 * time.Hour)
	step, previousScope := checksBackfillStep, "acme/widgets "+backfillWorkflow
	if err := StartBackfillProgress(ctx, pool, step, previousScope, hourB, now); err != nil {
		t.Fatalf("record the previous release's progress through hour A: %v", err)
	}

	reconcile.backfillChecks(t, now)
	want := []string{hourWindow(hourB) + " page 1", hourWindow(hourC) + " page 1"}
	if got := fake.listingCalls(); !slices.Equal(got, want) {
		t.Fatalf("after the previous release walked hour A this release listed %v, want hour B then the rate-limited hour C: %v", got, want)
	}
	if through, _, found := checksBackfill(t, reconcile); !found || !through.Equal(hourC) {
		t.Fatalf("this release's pass left the walk through %v (found %t), want hour C's start %v", through, found, hourC)
	}

	if err := AdvanceBackfillProgress(ctx, pool, step, previousScope, now); err != nil {
		t.Fatalf("record the previous release finishing the walk: %v", err)
	}
	fake.limit = nil
	before := len(fake.listingCalls())
	reconcile.backfillChecks(t, now)
	if got := fake.listingCalls()[before:]; len(got) != 0 {
		t.Fatalf("after the previous release finished the walk this release listed %v, want nothing", got)
	}
}

func TestBackfillRunsKeepsItsFailuresOutOfTheHealthState(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	github := newFakeGitHub(t)
	github.handle(prChecksRunsRoute, func(w http.ResponseWriter, r *http.Request) {
		since, until, err := parseCreatedWindow(r.URL.Query().Get("created"))
		if err != nil {
			refuseRequest(t, w, "%v", err)
			return
		}
		if until.Sub(since) < 2*time.Hour {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
			return
		}
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	})
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	pass := time.Now().UTC().Truncate(time.Second)
	reconcile.clock = clocktest.New(pass)

	reconcile.runOnce(ctx)

	settings, err := GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if settings.LastError != nil {
		t.Fatalf("last_error = %q, want nil: a backfill failure stays out of the health state", *settings.LastError)
	}
	if settings.LastReconcileAt == nil || !settings.LastReconcileAt.Equal(pass) {
		t.Fatalf("last_reconcile_at = %v, want this pass's moment %v", settings.LastReconcileAt, pass)
	}
	row, err := readBackfillProgress(ctx, pool, checksBackfillStep, runsProgressScope("acme/widgets", backfillWorkflow))
	if err != nil || !row.found || !row.through.Equal(pass.Add(-BackfillWindow)) || !row.beganAt.Equal(pass) {
		t.Fatalf("failed backfill row = %+v, %v, want begun at %v without progress", row, err, pass)
	}
}

// If this test fails because it is brittle, delete it.
func TestBackfillRunsStartsFromTheBackfillWindow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake, github := newBackfillFake(t, nil, 10)
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)

	reconcile.backfillChecks(t, now)
	through, beganAt, found := checksBackfill(t, reconcile)
	start := now.Add(-BackfillWindow)
	if !found || !beganAt.Equal(now) || !through.Equal(start.Add(backfillWindowsPerPass*time.Hour)) {
		t.Fatalf("backfill row = {through %v, began_at %v, found %t}, want {%v, %v, true}", through, beganAt, found, start.Add(backfillWindowsPerPass*time.Hour), now)
	}
	if calls := fake.listingCalls(); len(calls) != backfillWindowsPerPass || calls[0] != hourWindow(start)+" page 1" {
		t.Fatalf("listings = %d, first %q, want %d starting at %q", len(calls), calls[0], backfillWindowsPerPass, hourWindow(start)+" page 1")
	}
}

func TestBackfillRunsWalksAtMostTwentyFourWindowsAPass(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	var runs []map[string]any
	for hour := range 30 {
		runs = append(runs, backfillRun(int64(1000+hour), start.Add(time.Duration(hour)*time.Hour+10*time.Minute)))
	}
	fake, github := newBackfillFake(t, runs, 10)
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	now := start.Add(30 * time.Hour)
	startBackfill(t, reconcile, start, now)

	reconcile.backfillChecks(t, now)
	through, _, _ := checksBackfill(t, reconcile)
	if !through.Equal(start.Add(24*time.Hour)) || len(fake.listingCalls()) != 24 {
		t.Fatalf("after one pass: through %v, %d listings, want %v and 24", through, len(fake.listingCalls()), start.Add(24*time.Hour))
	}
	reconcile.backfillChecks(t, now)
	through, beganAt, _ := checksBackfill(t, reconcile)
	if through.Before(beganAt) || len(storedRunIDs(t, reconcile)) != 30 {
		t.Fatalf("after two passes: through %v, began_at %v, %d runs stored, want finished with 30", through, beganAt, len(storedRunIDs(t, reconcile)))
	}
}

func TestBackfillProgressNeverMovesBackwards(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	step, scope := checksBackfillStep, runsProgressScope("acme/widgets", backfillWorkflow)
	at := time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC)
	if err := StartBackfillProgress(ctx, pool, step, scope, at.Add(-time.Hour), at.Add(time.Hour)); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := AdvanceBackfillProgress(ctx, pool, step, scope, at); err != nil {
		t.Fatalf("advance to T: %v", err)
	}
	if err := AdvanceBackfillProgress(ctx, pool, step, scope, at.Add(-time.Hour)); err != nil {
		t.Fatalf("advance to T-1h: %v", err)
	}
	row, err := readBackfillProgress(ctx, pool, step, scope)
	if err != nil || !row.through.Equal(at) {
		t.Fatalf("through = %v, %v, want %v", row.through, err, at)
	}
}

// If this test fails because it is brittle, delete it.
func TestStartBackfillProgressRacesToOneRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	step, scope := checksBackfillStep, runsProgressScope("acme/widgets", backfillWorkflow)
	base := time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC)
	starts := [2]struct{ through, beganAt time.Time }{
		{base.Add(-28 * 24 * time.Hour), base},
		{base.Add(-28*24*time.Hour + time.Minute), base.Add(time.Minute)},
	}
	for round := range 20 {
		if _, err := pool.Exec(ctx, `delete from delivery_reconcile_progress where step = $1`, step); err != nil {
			t.Fatalf("round %d: clear progress: %v", round, err)
		}
		release := make(chan struct{})
		var started, wrote sync.WaitGroup
		var errs [2]error
		var reads [2]backfillProgress
		started.Add(2)
		wrote.Add(2)
		var done sync.WaitGroup
		done.Add(2)
		for i := range 2 {
			go func() {
				defer done.Done()
				started.Done()
				<-release
				errs[i] = StartBackfillProgress(ctx, pool, step, scope, starts[i].through, starts[i].beganAt)
				wrote.Done()
				wrote.Wait()
				reads[i], _ = readBackfillProgress(ctx, pool, step, scope)
			}()
		}
		started.Wait()
		close(release)
		testwait.Returns(t, fmt.Sprintf("round %d: both reconciles' starts of the backfill and their reads of it to return", round), done.Wait)
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d: start %d: %v", round, i, err)
			}
		}
		var rows int
		if err := pool.QueryRow(ctx, `select count(*) from delivery_reconcile_progress where step = $1`, step).Scan(&rows); err != nil {
			t.Fatalf("round %d: count rows: %v", round, err)
		}
		if rows != 1 {
			t.Fatalf("round %d: %d progress rows, want 1", round, rows)
		}
		final, err := readBackfillProgress(ctx, pool, step, scope)
		if err != nil || !final.found {
			t.Fatalf("round %d: read the row: %+v, %v", round, final, err)
		}
		whole := false
		for _, start := range starts {
			if final.through.Equal(start.through) && final.beganAt.Equal(start.beganAt) {
				whole = true
			}
		}
		if !whole {
			t.Fatalf("round %d: row {through %v, began_at %v} is neither start whole", round, final.through, final.beganAt)
		}
		for i, read := range reads {
			if !read.found || !read.through.Equal(final.through) || !read.beganAt.Equal(final.beganAt) {
				t.Fatalf("round %d: reconcile %d read back %+v, want the one row %+v", round, i, read, final)
			}
		}
		later := base.Add(time.Hour)
		if err := StartBackfillProgress(ctx, pool, step, scope, later.Add(-28*24*time.Hour), later); err != nil {
			t.Fatalf("round %d: later start: %v", round, err)
		}
		after, err := readBackfillProgress(ctx, pool, step, scope)
		if err != nil || !after.beganAt.Equal(final.beganAt) || !after.through.Equal(final.through) {
			t.Fatalf("round %d: a later start on the same scope replaced the row: %+v, %v, want %+v", round, after, err, final)
		}
	}
}

func TestBackfillProgressIsNotRecreatedAfterASettingsChange(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	step, scope := checksBackfillStep, runsProgressScope("acme/widgets", backfillWorkflow)
	first := time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC)
	if err := StartBackfillProgress(ctx, pool, step, scope, first.Add(-BackfillWindow), first); err != nil {
		t.Fatalf("start: %v", err)
	}
	seedDeliverySettings(t, ctx, pool)
	if err := AdvanceBackfillProgress(ctx, pool, step, scope, first.Add(-BackfillWindow+time.Hour)); err != nil {
		t.Fatalf("advance after the settings change: %v", err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from delivery_reconcile_progress where step = $1`, step).Scan(&rows); err != nil {
		t.Fatalf("count progress rows: %v", err)
	}
	if rows != 0 {
		t.Fatalf("progress rows after an advance over a deleted row = %d, want 0 (an advance never inserts)", rows)
	}

	_, github := newBackfillFake(t, nil, 10)
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	later := first.Add(2 * time.Hour)
	reconcile.backfillChecks(t, later)
	_, beganAt, found := checksBackfill(t, reconcile)
	if !found || !beganAt.Equal(later) {
		t.Fatalf("began_at after the next pass = %v (found %t), want %v: a fresh backfill", beganAt, found, later)
	}
}

func TestBackfillRunsListsJobsOnlyForRunsWithoutStoredJobs(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	hourA := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	runs := []map[string]any{
		backfillRun(100, hourA.Add(5*time.Minute)), backfillRun(101, hourA.Add(20*time.Minute)), backfillRun(102, hourA.Add(40*time.Minute)),
	}
	completed := hourA.Add(10 * time.Minute)
	for _, id := range []int64{100, 101} {
		if err := UpsertRun(ctx, pool, DeliveryRun{
			Repo: "acme/widgets", RunID: id, Kind: DeliveryRunKindPRChecks, HeadSHA: "old",
			HeadCommitAt: hourA, StartedAt: hourA, CompletedAt: &completed,
			Conclusion: new(DeliveryRunConclusionSuccess), URL: "https://github.com/acme/widgets/actions/runs/100",
		}); err != nil {
			t.Fatalf("seed run %d: %v", id, err)
		}
		if err := UpsertRunJobs(ctx, pool, "acme/widgets", id, nil, []DeliveryRunJob{{
			Repo: "acme/widgets", RunID: id, Name: "build", CompletedAt: &completed, Conclusion: new(DeliveryJobConclusionSuccess),
		}}, ListedAfterEnd(nil)); err != nil {
			t.Fatalf("seed run %d's jobs: %v", id, err)
		}
	}
	fake, github := newBackfillFake(t, runs, 10)
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	startBackfill(t, reconcile, hourA, hourA.Add(time.Hour))

	reconcile.backfillChecks(t, hourA.Add(time.Hour))
	if got := fake.jobCalls(); !slices.Equal(got, []int64{102}) {
		t.Fatalf("jobs listed for runs %v, want only 102", got)
	}
	for _, id := range []int64{100, 101} {
		jobs, err := ListRunJobs(ctx, pool, "acme/widgets", id)
		if err != nil || len(jobs) != 1 || jobs[0].Name != "build" {
			t.Fatalf("run %d jobs = %+v, %v, want its stored build job kept", id, jobs, err)
		}
	}
}

func TestBackfillRunsLeavesTheRegularStepAlone(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	scope := runsProgressScope("acme/widgets", backfillWorkflow)
	if err := StartBackfillProgress(ctx, pool, checksBackfillStep, scope, now, now); err != nil {
		t.Fatalf("finish the backfill: %v", err)
	}
	regularThrough := now.Add(-2 * time.Hour)
	scope = runsStepScope("acme/widgets", backfillWorkflow, settings.Production())
	if err := RecordReconcileProgress(ctx, pool, checksRunsStep, scope, regularThrough); err != nil {
		t.Fatalf("record the regular step's progress: %v", err)
	}
	runs := []map[string]any{backfillRun(400, now.Add(-90*time.Minute)), backfillRun(401, now.Add(-30*time.Minute))}
	for _, id := range []int64{400, 401} {
		completed := now.Add(-time.Hour)
		if err := UpsertRun(ctx, pool, DeliveryRun{
			Repo: "acme/widgets", RunID: id, Kind: DeliveryRunKindPRChecks, HeadSHA: "old",
			HeadCommitAt: now, StartedAt: now, CompletedAt: &completed, URL: "https://github.com/acme/widgets/actions/runs/400",
		}); err != nil {
			t.Fatalf("seed run %d: %v", id, err)
		}
		if err := UpsertRunJobs(ctx, pool, "acme/widgets", id, nil, []DeliveryRunJob{{Repo: "acme/widgets", RunID: id, Name: "build", StartedAt: &now}}, ListedWhileRunning()); err != nil {
			t.Fatalf("seed run %d's jobs: %v", id, err)
		}
	}
	fake, github := newBackfillFake(t, runs, 10)
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())

	reconcile.backfillChecks(t, now)
	if calls := fake.listingCalls(); len(calls) != 0 {
		t.Fatalf("the finished backfill listed %v, want nothing", calls)
	}
	if err := reconcile.reconcileChecksWorkflow(ctx, "acme", "widgets", settings, now); err != nil {
		t.Fatalf("reconcileChecksWorkflow: %v", err)
	}
	calls := fake.listingCalls()
	if len(calls) == 0 {
		t.Fatal("the regular step listed nothing")
	}
	since, _, err := parseCreatedWindow(calls[0][:len(calls[0])-len(" page 1")])
	if err != nil {
		t.Fatal(err)
	}
	if !since.Equal(regularThrough.Add(-reconcileOverlap)) {
		t.Fatalf("the regular step listed from %v, want its own progress minus the overlap, %v", since, regularThrough.Add(-reconcileOverlap))
	}
	if got := fake.jobCalls(); !slices.Equal(slices.Sorted(slices.Values(got)), []int64{400, 401}) {
		t.Fatalf("the regular step listed jobs for %v, want both concluded runs whose jobs were read while they ran, 400 and 401", got)
	}
}

// TestTheRegularStepAndThePreviousReleaseKeepEachOthersProgress: during a roll the previous
// release records the regular deploy runs step's progress as "runs/deploy", under the workflow
// alone, and this release records its own under the production rule. A turn of the previous
// release leaves this release's progress where it was, so its next pass lists from that progress
// minus the overlap rather than from the backfill window, and that pass leaves the previous
// release's progress where it was.
func TestTheRegularStepAndThePreviousReleaseKeepEachOthersProgress(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	regularThrough := now.Add(-2 * time.Hour)
	if err := RecordReconcileProgress(ctx, pool, checksRunsStep, runsStepScope("acme/widgets", backfillWorkflow, settings.Production()), regularThrough); err != nil {
		t.Fatalf("record this release's progress: %v", err)
	}
	previousStep, previousScope := "runs/pr_checks", runsProgressScope("acme/widgets", backfillWorkflow)
	previousThrough := now.Add(-time.Hour)
	if err := RecordReconcileProgress(ctx, pool, previousStep, previousScope, previousThrough); err != nil {
		t.Fatalf("record the previous release's progress: %v", err)
	}
	fake, github := newBackfillFake(t, nil, 10)
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())

	if err := reconcile.reconcileChecksWorkflow(ctx, "acme", "widgets", settings, now); err != nil {
		t.Fatalf("reconcileChecksWorkflow: %v", err)
	}
	calls := fake.listingCalls()
	if len(calls) == 0 {
		t.Fatal("this release's pass listed nothing")
	}
	since, _, err := parseCreatedWindow(calls[0][:len(calls[0])-len(" page 1")])
	if err != nil {
		t.Fatal(err)
	}
	if !since.Equal(regularThrough.Add(-reconcileOverlap)) {
		t.Fatalf("after a turn of the previous release this release listed from %v, want its own progress minus the overlap, %v", since, regularThrough.Add(-reconcileOverlap))
	}
	through, err := ReconcileProgressThrough(ctx, pool, previousStep, previousScope)
	if err != nil {
		t.Fatal(err)
	}
	if !through.Equal(previousThrough) {
		t.Fatalf("after this release's pass the previous release's progress is %v, want %v as it recorded it", through, previousThrough)
	}
}

// TestTheRegularStepStartsFromThePreviousReleasesProgressWhereItStandsForTheRule: at its first
// pass, with no progress of its own, the pull request checks listing starts from the progress the
// previous release keeps as "runs/pr_checks" minus the overlap where that progress is later than the
// settings' last save by more than previousRunsProgressMargin and no run it would skip holds job
// rows another rule derived, and from the backfill window otherwise: where the save came after
// that progress, where it came less than the margin before it, where a pass of the previous
// release that read the settings before a save records its progress after the save deleted every
// progress row, and where such a racing pass's row is carried past the margin by the passes after
// it while a run the racing pass stored holds an apply step the rule in force does not give.
func TestTheRegularStepStartsFromThePreviousReleasesProgressWhereItStandsForTheRule(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		saved       time.Duration
		racing      bool
		chain       bool
		storedApply string
		resumes     bool
	}{
		{name: "the previous release's progress is later than the last save by more than the margin", saved: -2 * time.Hour, resumes: true},
		{name: "the settings were saved after the previous release's progress", saved: time.Hour},
		{name: "the settings were saved less than the margin before the previous release's progress", saved: -30 * time.Minute},
		{name: "a pass that read the settings before a save records its progress after the save", racing: true},
		{name: "passes carry a racing pass's row past the margin while a run it stored holds the replaced rule's rows", saved: -2 * time.Hour, chain: true, storedApply: "apply"},
		{name: "passes carry a racing pass's row past the margin while the runs it skips hold the rule's rows", saved: -2 * time.Hour, chain: true, resumes: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			previousStep, previousScope := "runs/pr_checks", runsProgressScope("acme/widgets", backfillWorkflow)
			through := time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC)
			if row.racing {
				through = time.Now().UTC().Truncate(time.Second)
				if _, err := PutSettings(ctx, pool, settings, model.Actor{Kind: "system", ID: "delivery-test"}); err != nil {
					t.Fatalf("save the settings: %v", err)
				}
			} else if _, err := pool.Exec(ctx, `update delivery_settings set updated_at = $1 where singleton`, through.Add(row.saved)); err != nil {
				t.Fatalf("date the settings' last save: %v", err)
			}
			if row.chain {
				saved := through.Add(row.saved)
				if err := RecordReconcileProgress(ctx, pool, previousStep, previousScope, saved.Add(-time.Minute)); err != nil {
					t.Fatalf("record the racing pass's progress: %v", err)
				}
				created, completed := saved.Add(-3*time.Hour), saved.Add(-2*time.Hour)
				if err := UpsertRun(ctx, pool, DeliveryRun{
					Repo: "acme/widgets", RunID: 990, Kind: DeliveryRunKindPRChecks, HeadSHA: "sha990", HeadCommitAt: created,
					StartedAt: created, CreatedAt: &created, CompletedAt: &completed, URL: "https://github.com/acme/widgets/actions/runs/990",
				}); err != nil {
					t.Fatalf("store run 990: %v", err)
				}
				var apply *string
				if row.storedApply != "" {
					apply = &row.storedApply
				}
				job := DeliveryRunJob{Repo: "acme/widgets", RunID: 990, Name: seededProduction.JobNames[0], StartedAt: &created, CompletedAt: &completed, ApplyStep: apply}
				if err := UpsertRunJobs(ctx, pool, "acme/widgets", 990, nil, []DeliveryRunJob{job}, ListedAfterEnd(nil)); err != nil {
					t.Fatalf("store run 990's jobs: %v", err)
				}
			}
			if err := RecordReconcileProgress(ctx, pool, previousStep, previousScope, through); err != nil {
				t.Fatalf("record the previous release's progress: %v", err)
			}
			now := through.Add(2 * time.Hour)
			fake, github := newBackfillFake(t, nil, 10)
			reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())

			if err := reconcile.reconcileChecksWorkflow(ctx, "acme", "widgets", settings, now); err != nil {
				t.Fatalf("reconcileChecksWorkflow: %v", err)
			}
			calls := fake.listingCalls()
			if len(calls) == 0 {
				t.Fatal("the first pass listed nothing")
			}
			since, _, err := parseCreatedWindow(calls[0][:len(calls[0])-len(" page 1")])
			if err != nil {
				t.Fatal(err)
			}
			want := now.Add(-BackfillWindow)
			if row.resumes {
				want = through.Add(-reconcileOverlap)
			}
			if !since.Equal(want) {
				t.Fatalf("the first pass listed from %v, want %v (resuming the previous release's progress: %t)", since, want, row.resumes)
			}
		})
	}
}

// checksPass runs the PR-checks part of one reconcile pass at the moment of reconcile's clock, as
// runOnce does: the workflow-run listing (reconcileChecksWorkflow), then the backfill
// (backfillChecksRuns), both under the pass's one record of the jobs listings it sent
// (withPassJobsListings). It answers the listing's error.
func (r *Reconcile) checksPass(t *testing.T, settings DeliverySettings) error {
	t.Helper()
	ctx := withPassJobsListings(t.Context())
	now := r.clock.Now()
	err := r.reconcileChecksWorkflow(ctx, "acme", "widgets", settings, now)
	r.backfillChecksRuns(ctx, "acme", "widgets", settings, now)
	return err
}

// backfillJobs answers the jobs listings of runs: 500 to the first fails[run] listings of a run,
// and then 200 with one job, build, finished with success at 2026-09-01T00:05:00Z. It records the
// run of each listing it answers.
type backfillJobs struct {
	t     *testing.T
	mu    sync.Mutex
	fails map[int64]int
	runs  []int64
}

func (j *backfillJobs) list(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		j.t.Errorf("jobs request for run %q: %v", r.PathValue("id"), err)
	}
	j.mu.Lock()
	j.runs = append(j.runs, id)
	fail := j.fails[id] > 0
	if fail {
		j.fails[id]--
	}
	j.mu.Unlock()
	if fail {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message":"Server Error"}`))
		return
	}
	mustEncode(j.t, w, map[string]any{"total_count": 1, "jobs": []map[string]any{{
		"name": "build", "conclusion": "success",
		"started_at": "2026-09-01T00:00:00Z", "completed_at": "2026-09-01T00:05:00Z",
	}}})
}

// sent answers the runs of the jobs listings answered since the first before of them.
func (j *backfillJobs) sent(before int) []int64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.runs[before:])
}

// backfillListings answers the listings of calls (backfillFake.listingCalls) that are the
// backfill's: those of a window shorter than backfillWindow. The pass's workflow-run listing asks
// for the whole of its range, nearly BackfillWindow long here.
func backfillListings(t *testing.T, calls []string) []string {
	t.Helper()
	var backfill []string
	for _, call := range calls {
		created, _, _ := strings.Cut(call, " page ")
		since, until, err := parseCreatedWindow(created)
		if err != nil {
			t.Fatalf("listing %q: %v", call, err)
		}
		if until.Sub(since) < backfillWindow {
			backfill = append(backfill, call)
		}
	}
	return backfill
}

// A run whose jobs a pass's workflow-run listing asked GitHub for is one whose jobs the same pass's
// backfill does not ask for again, and the backfill does not pass over it either: it holds its
// progress at the run and lists the run's jobs in a later pass. Run 700 was created two minutes
// after the floor of the first pass's listing (BackfillWindow before the pass), inside the
// backfill's first window. In the first pass the listing asks for its jobs and GitHub answers 500,
// which the client does not ask again; the backfill stores nothing from the run on, records its
// progress through the run's creation, and ends. Five minutes later the floor of the second pass's
// listing is past the run, so only the backfill can list its jobs. It starts at the run, stores the
// rest of the first window from the copy it held (backfillCarry) without listing the window again,
// lists the run's jobs, which GitHub answers, and walks 23 more windows: 24 in all, as each pass of
// main's backfill does.
//
// Exact counts: one jobs listing in each pass; the backfill's listings are the first window in the
// first pass and the 23 windows after it in the second. Main lists the run's jobs twice in the
// first pass (the listing's 500, then the backfill) and none in the second. Fails on a backfill
// that lists the jobs of a run its pass listed (two in the first pass), on one that skips them and
// records its progress past the run (none in the second pass, and the run's jobs are lost once the
// listing's floor is past it), and on one that lists the held window again (its second pass lists
// the window that starts at the run).
func TestABackfillHoldsAtARunItsPassListedAndListsItsJobsInALaterPass(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	floor := now.Add(-BackfillWindow)
	created := floor.Add(2 * time.Minute)
	fake := &backfillFake{t: t, runs: []map[string]any{backfillRun(700, created)}, perPage: 10}
	jobs := &backfillJobs{t: t, fails: map[int64]int{700: 1}}
	github := newFakeGitHub(t)
	github.handle(prChecksRunsRoute, fake.list)
	github.handle("GET /repos/acme/widgets/actions/runs/{id}/jobs", jobs.list)
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	clk := clocktest.New(now)
	reconcile.clock = clk

	if err := reconcile.checksPass(t, settings); err == nil {
		t.Errorf("the first pass's listing answered no error, want the 500 GitHub answered to the jobs listing of run 700")
	}
	if got := jobs.sent(0); !slices.Equal(got, []int64{700}) {
		t.Fatalf("the first pass listed the jobs of runs %v, want run 700's once", got)
	}
	if got, want := backfillListings(t, fake.listingCalls()), []string{hourWindow(floor) + " page 1"}; !slices.Equal(got, want) {
		t.Fatalf("the first pass's backfill listed %v, want only its first window %v, where it holds at run 700", got, want)
	}
	if through, _, _ := checksBackfill(t, reconcile); !through.Equal(created) {
		t.Fatalf("after the first pass the backfill is through %v, want %v, the creation of run 700, whose jobs it did not list", through, created)
	}
	if stored, err := ListRunJobs(ctx, pool, "acme/widgets", 700); err != nil || len(stored) != 0 {
		t.Fatalf("after the first pass run 700 has stored jobs %+v (%v), want none", stored, err)
	}

	clk.Advance(ReconcileInterval)
	listingsBefore := len(fake.listingCalls())
	if err := reconcile.checksPass(t, settings); err != nil {
		t.Errorf("the second pass's listing: %v", err)
	}
	if got := jobs.sent(1); !slices.Equal(got, []int64{700}) {
		t.Fatalf("the second pass listed the jobs of runs %v, want run 700's once", got)
	}
	requireStoredJob(t, ctx, pool, 700, "build", DeliveryJobConclusionSuccess, "2026-09-01T00:05:00Z")
	var want []string
	for hour := 1; hour < backfillWindowsPerPass; hour++ {
		want = append(want, hourWindow(floor.Add(time.Duration(hour)*time.Hour))+" page 1")
	}
	if got := backfillListings(t, fake.listingCalls()[listingsBefore:]); !slices.Equal(got, want) {
		t.Fatalf("the second pass's backfill listed %v, want the %d windows after the first, %v: the rest of the first window from the runs it held",
			got, len(want), want)
	}
	if through, _, _ := checksBackfill(t, reconcile); !through.Equal(floor.Add(backfillWindowsPerPass * time.Hour)) {
		t.Fatalf("after the second pass the backfill is through %v, want %v", through, floor.Add(backfillWindowsPerPass*time.Hour))
	}
}

// A held backfill's carry lives in its process's memory alone, so a pass that finds no carry lists
// the rest of the held window again: the named limit at backfillCarry, at most 1 extra runs
// listing of that one-hour window (its pages) per held run per lost carry, and no more. Run 700 was
// created 30 minutes into the backfill's first window, with runs 701 and 702 after it, and the
// listing pages two runs at a time, so the window and its rest are two pages each. GitHub answers
// the first three listings of run 700's jobs 500; the pass's workflow-run listing, which never
// records its progress while one of its runs fails, asks for them in each of the first three passes.
// Two processes take the reconcile in turn on one clock:
//
//   - the first process's pass lists the first window (2 requests), as main does, and holds at run
//     700;
//   - 5 minutes later the second process, which has no carry, lists the rest of the window again
//     (2 requests, the first lost carry) and holds at run 700 again;
//   - 5 minutes later the second process holds at run 700 from its carry and lists nothing;
//   - 25 minutes later the first process, whose carry is over 10 minutes old, lists the rest of the
//     window again (2 requests, the second lost carry); its workflow-run listing's floor is past run
//     700, so the backfill lists the run's jobs, GitHub answers, and the backfill walks the 23
//     windows after the first (1 request each);
//   - 5 minutes later the first process walks the next 24 windows (1 request each).
//
// Exact counts: the backfill's runs listings are 2, 2, 0, 25 and 24 requests, 53 in all, where
// main's windows over the same 48 hours are 49 requests: 4 more, one listing of the window's rest
// (2 pages) for each of the two lost carries. Each is signed with the installation's token. The
// jobs listings are 702, 701 and 700, then 700 in each of the next three passes, and none in the
// last. Fails on a backfill that lists the held window again in a pass that holds its carry (the
// third pass lists it), and on one whose window after a hold is an hour from the held run rather
// than the rest of main's window (the second pass lists past the window's end, and the windows
// after it are not main's).
func TestATakeoverOfAHeldBackfillListsTheRestOfItsWindowOncePerLostCarry(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	start := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	floor := start.Add(-BackfillWindow)
	held := floor.Add(30 * time.Minute)
	fake := &backfillFake{t: t, perPage: 2, runs: []map[string]any{
		backfillRun(700, held), backfillRun(701, floor.Add(40*time.Minute)), backfillRun(702, floor.Add(50*time.Minute)),
	}}
	jobs := &backfillJobs{t: t, fails: map[int64]int{700: 3}}
	github := newFakeGitHub(t)
	var unsigned atomic.Int32
	github.handle(prChecksRunsRoute, func(w http.ResponseWriter, r *http.Request) {
		if installationIDFromToken(r) != github.installID {
			unsigned.Add(1)
		}
		fake.list(w, r)
	})
	github.handle("GET /repos/acme/widgets/actions/runs/{id}/jobs", jobs.list)
	clk := clocktest.New(start)
	process := func() *Reconcile {
		reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
		reconcile.clock = clk
		return reconcile
	}
	first, second := process(), process()
	rest := func(page int) string {
		return fmt.Sprintf("%s..%s page %d", held.UTC().Format(time.RFC3339), floor.Add(time.Hour-time.Second).UTC().Format(time.RFC3339), page)
	}
	windows := func(from, to int) []string {
		var listed []string
		for hour := from; hour < to; hour++ {
			listed = append(listed, hourWindow(floor.Add(time.Duration(hour)*time.Hour))+" page 1")
		}
		return listed
	}

	total := 0
	for _, pass := range []struct {
		name     string
		at       time.Duration
		process  *Reconcile
		failed   bool
		listings []string
		jobs     []int64
		through  time.Time
	}{
		{"the first process's pass", 0, first, true,
			[]string{hourWindow(floor) + " page 1", hourWindow(floor) + " page 2"}, []int64{702, 701, 700}, held},
		{"the second process's pass, without a carry", 5 * time.Minute, second, true,
			[]string{rest(1), rest(2)}, []int64{700}, held},
		{"the second process's next pass, from its carry", 10 * time.Minute, second, true,
			nil, []int64{700}, held},
		{"the first process's pass, whose carry is over 10 minutes old", 35 * time.Minute, first, false,
			append([]string{rest(1), rest(2)}, windows(1, backfillWindowsPerPass)...), []int64{700}, floor.Add(backfillWindowsPerPass * time.Hour)},
		{"the first process's next pass", 40 * time.Minute, first, false,
			windows(backfillWindowsPerPass, 2*backfillWindowsPerPass), nil, floor.Add(2 * backfillWindowsPerPass * time.Hour)},
	} {
		clk.Set(start.Add(pass.at))
		listingsBefore, jobsBefore := len(fake.listingCalls()), len(jobs.sent(0))
		if err := pass.process.checksPass(t, settings); (err != nil) != pass.failed {
			t.Errorf("%s: its workflow-run listing answered %v, want a failure %t", pass.name, err, pass.failed)
		}
		listings := backfillListings(t, fake.listingCalls()[listingsBefore:])
		if !slices.Equal(listings, pass.listings) {
			t.Fatalf("%s: the backfill listed %v (%d requests), want exactly %v (%d)", pass.name, listings, len(listings), pass.listings, len(pass.listings))
		}
		total += len(listings)
		if got := jobs.sent(jobsBefore); !slices.Equal(got, pass.jobs) {
			t.Fatalf("%s: the pass listed the jobs of runs %v, want %v", pass.name, got, pass.jobs)
		}
		if through, _, _ := checksBackfill(t, pass.process); !through.Equal(pass.through) {
			t.Fatalf("%s: the backfill is through %v, want %v", pass.name, through, pass.through)
		}
	}
	requireStoredJob(t, ctx, pool, 700, "build", DeliveryJobConclusionSuccess, "2026-09-01T00:05:00Z")
	mainRequests := 2 + (2*backfillWindowsPerPass - 1)
	t.Logf("HELD-BACKFILL-TAKEOVER runs listings of the backfill: %d requests over 48 hours of windows, main's windows %d, 2 lost carries", total, mainRequests)
	if total != mainRequests+2*2 {
		t.Errorf("the backfill sent %d runs listings, want main's %d and 2 more for each of the 2 lost carries", total, mainRequests)
	}
	if n := unsigned.Load(); n != 0 {
		t.Errorf("%d runs listings were not signed with installation %d's token, want none", n, github.installID)
	}
}

// A pass that fails in a held window after it took the window's carry puts the carry back, so the
// next pass reads the same runs from it and does not list the window again: a carry is lost only by
// a takeover, a restart, or a gap over 10 minutes (backfillCarry). Runs 700 and 701 were created 2
// and 3 minutes into the backfill's first window. GitHub answers the first listing of run 700's
// jobs 500 and the first two of run 701's. The first pass's workflow-run listing asks for both, so
// the backfill holds at run 700 with both runs in its carry. The second pass's listing floor is past
// both runs; its backfill reads them from the carry and fails at run 701's jobs. The third pass
// reads them from the carry again, lists both runs' jobs, and walks the 23 windows after the first.
//
// Exact counts: the backfill's runs listings are 1 (the first window), 0 and 23 requests; the jobs
// listings are 701 and 700, then 701, then 701 and 700. Main's backfill, whose first pass fails at
// run 701's jobs, lists the first window in its first two passes. Fails on a pass that drops the
// carry it took when the window fails (the third pass lists the rest of the window again).
func TestABackfillWindowThatFailsFromItsCarryKeepsTheCarry(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	start := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	floor := start.Add(-BackfillWindow)
	held := floor.Add(2 * time.Minute)
	fake := &backfillFake{t: t, perPage: 10, runs: []map[string]any{backfillRun(700, held), backfillRun(701, floor.Add(3*time.Minute))}}
	jobs := &backfillJobs{t: t, fails: map[int64]int{700: 1, 701: 2}}
	github := newFakeGitHub(t)
	github.handle(prChecksRunsRoute, fake.list)
	github.handle("GET /repos/acme/widgets/actions/runs/{id}/jobs", jobs.list)
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	clk := clocktest.New(start)
	reconcile.clock = clk
	var later []string
	for hour := 1; hour < backfillWindowsPerPass; hour++ {
		later = append(later, hourWindow(floor.Add(time.Duration(hour)*time.Hour))+" page 1")
	}

	for _, pass := range []struct {
		name     string
		at       time.Duration
		failed   bool
		listings []string
		jobs     []int64
		through  time.Time
	}{
		{"the first pass, which holds at run 700", 0, true, []string{hourWindow(floor) + " page 1"}, []int64{701, 700}, held},
		{"the second pass, which fails at run 701 from the carry", 5 * time.Minute, false, nil, []int64{701}, held},
		{"the third pass, from the carry put back", 10 * time.Minute, false, later, []int64{701, 700}, floor.Add(backfillWindowsPerPass * time.Hour)},
	} {
		clk.Set(start.Add(pass.at))
		listingsBefore, jobsBefore := len(fake.listingCalls()), len(jobs.sent(0))
		if err := reconcile.checksPass(t, settings); (err != nil) != pass.failed {
			t.Errorf("%s: its workflow-run listing answered %v, want a failure %t", pass.name, err, pass.failed)
		}
		if listings := backfillListings(t, fake.listingCalls()[listingsBefore:]); !slices.Equal(listings, pass.listings) {
			t.Fatalf("%s: the backfill listed %v (%d requests), want exactly %v (%d)", pass.name, listings, len(listings), pass.listings, len(pass.listings))
		}
		if got := jobs.sent(jobsBefore); !slices.Equal(got, pass.jobs) {
			t.Fatalf("%s: the pass listed the jobs of runs %v, want %v", pass.name, got, pass.jobs)
		}
		if through, _, _ := checksBackfill(t, reconcile); !through.Equal(pass.through) {
			t.Fatalf("%s: the backfill is through %v, want %v", pass.name, through, pass.through)
		}
	}
	requireStoredJob(t, ctx, pool, 700, "build", DeliveryJobConclusionSuccess, "2026-09-01T00:05:00Z")
	requireStoredJob(t, ctx, pool, 701, "build", DeliveryJobConclusionSuccess, "2026-09-01T00:05:00Z")
}

// A run that a pass's workflow-run listing stored unfinished, so without asking GitHub for its
// jobs, is not a run whose jobs the pass listed: the pass's backfill, whose listing holds the run
// finished, lists its jobs in the same pass and records its progress past it, as main's does. Run
// 710 was created two minutes after the floor of the pass's listing; the listing holds it in
// progress and the backfill's listing holds it completed. Exact counts: one jobs listing in the
// pass, and the backfill walks all 24 of its windows. Fails on a pass that records a run as listed
// before it sends the listing (at the run's upsert, say), where the backfill holds at run 710 and
// lists no jobs in the pass.
func TestABackfillListsTheJobsOfARunItsPassListedUnfinished(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	floor := now.Add(-BackfillWindow)
	finished := backfillRun(710, floor.Add(2*time.Minute))
	unfinished := maps.Clone(finished)
	unfinished["status"], unfinished["conclusion"] = "in_progress", nil
	listed := &backfillFake{t: t, runs: []map[string]any{unfinished}, perPage: 10}
	backfilled := &backfillFake{t: t, runs: []map[string]any{finished}, perPage: 10}
	var listings atomic.Int32
	jobs := &backfillJobs{t: t}
	github := newFakeGitHub(t)
	github.handle(prChecksRunsRoute, func(w http.ResponseWriter, r *http.Request) {
		if listings.Add(1) == 1 {
			listed.list(w, r)
			return
		}
		backfilled.list(w, r)
	})
	github.handle("GET /repos/acme/widgets/actions/runs/{id}/jobs", jobs.list)
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	reconcile.clock = clocktest.New(now)

	if err := reconcile.checksPass(t, settings); err != nil {
		t.Errorf("the pass's listing: %v", err)
	}
	if calls := listed.listingCalls(); len(calls) != 1 || len(backfillListings(t, calls)) != 0 {
		t.Fatalf("the listing that holds run 710 unfinished answered %v, want the pass's workflow-run listing alone", calls)
	}
	if got := jobs.sent(0); !slices.Equal(got, []int64{710}) {
		t.Fatalf("the pass listed the jobs of runs %v, want run 710's once, by its backfill", got)
	}
	requireStoredJob(t, ctx, pool, 710, "build", DeliveryJobConclusionSuccess, "2026-09-01T00:05:00Z")
	if got := len(backfillListings(t, backfilled.listingCalls())); got != backfillWindowsPerPass {
		t.Fatalf("the pass's backfill listed %d windows, want %d", got, backfillWindowsPerPass)
	}
	if through, _, _ := checksBackfill(t, reconcile); !through.Equal(floor.Add(backfillWindowsPerPass * time.Hour)) {
		t.Fatalf("after the pass the backfill is through %v, want %v", through, floor.Add(backfillWindowsPerPass*time.Hour))
	}
}

// A backfill window whose listing carries one run twice, as a page shift does, lists that run's jobs
// once: the backfill stores one copy of each run (oneCopyPerRun), after it reads the skip list
// from every copy. Outside a reconcile pass, so no listing of the pass holds the backfill. Exact
// count: one jobs listing, of run 800. Fails on a backfill that visits each copy (two listings,
// since the skip list read before the copies does not see the first copy's jobs).
func TestABackfillListsTheJobsOfARunItsListingCarriesTwiceOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	hour := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	run := backfillRun(800, hour.Add(10*time.Minute))
	fake, github := newBackfillFake(t, []map[string]any{run, run}, 10)
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	startBackfill(t, reconcile, hour, hour.Add(time.Hour))

	reconcile.backfillChecks(t, hour.Add(time.Hour))
	if got, want := fake.listingCalls(), []string{hourWindow(hour) + " page 1"}; !slices.Equal(got, want) {
		t.Fatalf("the backfill listed %v, want %v", got, want)
	}
	if got := fake.jobCalls(); !slices.Equal(got, []int64{800}) {
		t.Fatalf("the backfill listed the jobs of runs %v, want run 800's once", got)
	}
	if through, _, _ := checksBackfill(t, reconcile); !through.Equal(hour.Add(time.Hour)) {
		t.Fatalf("the backfill is through %v, want %v", through, hour.Add(time.Hour))
	}
}

// refuseBackfillProgressWrites makes each update of the PR-checks backfill's progress row fail, as
// a write refused by the database or lost with its connection does, until the func it answers lets
// them through again.
func refuseBackfillProgressWrites(t *testing.T, reconcile *Reconcile) (end func()) {
	t.Helper()
	for _, statement := range []string{
		`create function delivery_test_refuse_backfill_progress() returns trigger language plpgsql as $$
		begin
			raise exception 'delivery test: the backfill progress write fails';
		end $$`,
		`create trigger delivery_test_refuse_backfill_progress before update on delivery_reconcile_progress
			for each row when (old.step = '` + checksBackfillStep + `') execute function delivery_test_refuse_backfill_progress()`,
	} {
		if _, err := reconcile.pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("make the backfill's progress writes fail: %v", err)
		}
	}
	return func() {
		t.Helper()
		if _, err := reconcile.pool.Exec(t.Context(), `drop trigger delivery_test_refuse_backfill_progress on delivery_reconcile_progress`); err != nil {
			t.Fatalf("let the backfill's progress writes through again: %v", err)
		}
	}
}

// A pass whose backfill stores a held window from its carry and then fails to record its progress
// puts the carry back, as a pass that fails in the window does: its progress stays at the held run,
// and the next pass reads the window's runs from the carry again rather than listing the rest of
// the window. Run 700 was created two minutes into the backfill's first window, and GitHub answers
// the first listing of its jobs 500. The first pass's workflow-run listing asks for them, so the
// backfill holds at run 700 with the run in its carry. During the second pass the database refuses
// each write of the backfill's progress: the backfill reads run 700 from the carry, lists its jobs,
// which GitHub answers, and cannot record the window's end. The third pass, with the writes working
// again, reads the run from the carry put back, skips the jobs the second pass proved, records the
// window's end, and walks the 23 windows after the first.
//
// Exact counts: the backfill's runs listings are 1 (the first window), 0 and 23 requests, so the
// first window costs one listing, as main's does; the jobs listings are 700, then 700, then none.
// Fails on a pass that drops the carry it took when its progress write fails: the third pass lists
// the rest of the first window again (1 more request, 2 for the window where main lists it once).
func TestABackfillWhoseProgressWriteFailsAfterItsCarryKeepsTheCarry(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	start := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	floor := start.Add(-BackfillWindow)
	held := floor.Add(2 * time.Minute)
	fake := &backfillFake{t: t, perPage: 10, runs: []map[string]any{backfillRun(700, held)}}
	jobs := &backfillJobs{t: t, fails: map[int64]int{700: 1}}
	github := newFakeGitHub(t)
	github.handle(prChecksRunsRoute, fake.list)
	github.handle("GET /repos/acme/widgets/actions/runs/{id}/jobs", jobs.list)
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	clk := clocktest.New(start)
	reconcile.clock = clk
	var later []string
	for hour := 1; hour < backfillWindowsPerPass; hour++ {
		later = append(later, hourWindow(floor.Add(time.Duration(hour)*time.Hour))+" page 1")
	}

	for _, pass := range []struct {
		name       string
		at         time.Duration
		writesFail bool
		failed     bool
		listings   []string
		jobs       []int64
		through    time.Time
	}{
		{"the first pass, which holds at run 700", 0, false, true, []string{hourWindow(floor) + " page 1"}, []int64{700}, held},
		{"the second pass, whose progress write fails after it stored the carry", 5 * time.Minute, true, false, nil, []int64{700}, held},
		{"the third pass, from the carry put back", 10 * time.Minute, false, false, later, nil, floor.Add(backfillWindowsPerPass * time.Hour)},
	} {
		clk.Set(start.Add(pass.at))
		listingsBefore, jobsBefore := len(fake.listingCalls()), len(jobs.sent(0))
		end := func() {}
		if pass.writesFail {
			end = refuseBackfillProgressWrites(t, reconcile)
		}
		err := reconcile.checksPass(t, settings)
		end()
		if (err != nil) != pass.failed {
			t.Errorf("%s: its workflow-run listing answered %v, want a failure %t", pass.name, err, pass.failed)
		}
		if listings := backfillListings(t, fake.listingCalls()[listingsBefore:]); !slices.Equal(listings, pass.listings) {
			t.Fatalf("%s: the backfill listed %v (%d requests), want exactly %v (%d)", pass.name, listings, len(listings), pass.listings, len(pass.listings))
		}
		if got := jobs.sent(jobsBefore); !slices.Equal(got, pass.jobs) {
			t.Fatalf("%s: the pass listed the jobs of runs %v, want %v", pass.name, got, pass.jobs)
		}
		if through, _, _ := checksBackfill(t, reconcile); !through.Equal(pass.through) {
			t.Fatalf("%s: the backfill is through %v, want %v", pass.name, through, pass.through)
		}
	}
	requireStoredJob(t, ctx, pool, 700, "build", DeliveryJobConclusionSuccess, "2026-09-01T00:05:00Z")
}

// A run whose jobs listing sent GitHub no GET is not a run whose jobs the pass listed
// (passJobsListings): the pass's backfill lists its jobs in the same pass and records its progress
// past it, as main's backfill does, where a run whose listing GitHub answered holds the backfill.
// Run 700 was created two minutes after the floor of the pass's listing. The repository's token
// source fails once, for the token of the pass's jobs listing of run 700, which comes right after
// the pass's workflow-run listing, so that listing ends before its GET. Exact counts: the token
// source fails once; GitHub gets one jobs request in the pass, the backfill's, of run 700; and the
// backfill lists all 24 of its windows, one request each. Fails on a pass that notes a run as
// listed before its listing's GET is sent (at the listing's start, as before), where the backfill
// holds at run 700: it lists only its first window and no jobs in the pass.
func TestAJobsListingThatSentNoGETLeavesTheRunToTheBackfillOfItsPass(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	floor := now.Add(-BackfillWindow)
	fake := &backfillFake{t: t, perPage: 10, runs: []map[string]any{backfillRun(700, floor.Add(2*time.Minute))}}
	jobs := &backfillJobs{t: t}
	github := newFakeGitHub(t)
	var failNextToken atomic.Bool
	github.handle(prChecksRunsRoute, func(w http.ResponseWriter, r *http.Request) {
		if since, until, err := parseCreatedWindow(r.URL.Query().Get("created")); err == nil && until.Sub(since) >= backfillWindow {
			failNextToken.Store(true)
		}
		fake.list(w, r)
	})
	github.handle("GET /repos/acme/widgets/actions/runs/{id}/jobs", jobs.list)
	var refused atomic.Int32
	client, err := githubapp.NewRepositoryReader(githubtest.Server(t, githubtest.Spec{Handle: github.mux.ServeHTTP}),
		func(context.Context, string, string) (string, int64, time.Time, error) {
			if failNextToken.CompareAndSwap(true, false) {
				refused.Add(1)
				return "", 0, time.Time{}, errors.New("the repository's token source could not give a token")
			}
			return "ghs_fake_1_1", github.installID, time.Now().Add(time.Hour), nil
		})
	if err != nil {
		t.Fatalf("new repository reader: %v", err)
	}
	reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
	reconcile.clock = clocktest.New(now)

	if err := reconcile.checksPass(t, settings); err == nil {
		t.Errorf("the pass's listing answered no error, want the failed token of run 700's jobs listing")
	}
	if n := refused.Load(); n != 1 {
		t.Fatalf("the token source refused %d tokens, want 1, the token of the pass's jobs listing of run 700", n)
	}
	if got := jobs.sent(0); !slices.Equal(got, []int64{700}) {
		t.Fatalf("GitHub got jobs requests for runs %v, want run 700's once, from the backfill", got)
	}
	requireStoredJob(t, ctx, pool, 700, "build", DeliveryJobConclusionSuccess, "2026-09-01T00:05:00Z")
	var want []string
	for hour := range backfillWindowsPerPass {
		want = append(want, hourWindow(floor.Add(time.Duration(hour)*time.Hour))+" page 1")
	}
	if got := backfillListings(t, fake.listingCalls()); !slices.Equal(got, want) {
		t.Fatalf("the pass's backfill listed %v (%d requests), want its %d windows %v", got, len(got), len(want), want)
	}
	if through, _, _ := checksBackfill(t, reconcile); !through.Equal(floor.Add(backfillWindowsPerPass * time.Hour)) {
		t.Fatalf("after the pass the backfill is through %v, want %v", through, floor.Add(backfillWindowsPerPass*time.Hour))
	}
}

// A pass whose jobs listing of a run created within reconcileOverlap of the pass's end fails records
// its progress, where main's holds it: the next pass's listing, from that progress less
// reconcileOverlap, lists the run again, as main's does, over a range no wider than main's, and no
// wider than main's successor's where a former holder's mark of the run stands on main (main's
// successor skips that run and records its progress). A run created before that holds the
// progress, as on main, so the next pass lists it again. Ten runs, 800 to 809, were created two
// hours or more before the first pass, and their jobs listings answer with finished jobs; run 700
// was created 30 minutes (recent) or 90 minutes (old) before it, and GitHub answers the first
// listing of its jobs 500. The listing pages ten runs at a time, and the passes are 5 minutes
// apart. Each row counts the passes' workflow-run listing requests exactly:
//
//   - run 700 recent: 2, 1 and 1. Main's, whose failed jobs listing holds its progress, are 2, 2
//     and 1; main's successor's, where the former holder's mark of run 700 stands, are 2, 1 and 1;
//   - run 700 old: 2, 2 and 1, as main's are. Main's successor's are 2, 1 and 1: the old run's
//     failed jobs listing holds this branch's progress, so its second pass lists the ten runs
//     again, 1 request more than main's successor sends, whose mark skips the run. That request is
//     the bound this branch leaves for a run whose mark a former holder lost, whose jobs listing
//     fails, and which was created before the pass's end less reconcileOverlap.
//
// In both rows the second pass lists run 700's jobs again and stores them, and the third lists
// none. Fails on a pass that holds its progress at every failed run (the recent row's second pass
// lists the ten runs again, 2 requests), and on one that holds it at none (the old row's second
// pass, 1 request, lists no run 700 and no jobs).
func TestAFailedJobsListingOfARecentRunLeavesTheNextRunsListingMains(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		age   time.Duration
		pages [3]int
	}{
		{"run 700 created 30 minutes before the first pass", 30 * time.Minute, [3]int{2, 1, 1}},
		{"run 700 created 90 minutes before the first pass", 90 * time.Minute, [3]int{2, 2, 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			start := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
			runs := []map[string]any{backfillRun(700, start.Add(-row.age))}
			others := make([]int64, 0, 10)
			for i := range 10 {
				id := int64(800 + i)
				others = append(others, id)
				runs = append(runs, backfillRun(id, start.Add(-2*time.Hour-time.Duration(i)*time.Minute)))
			}
			fake := &backfillFake{t: t, perPage: 10, runs: runs}
			jobs := &backfillJobs{t: t, fails: map[int64]int{700: 1}}
			github := newFakeGitHub(t)
			github.handle(prChecksRunsRoute, fake.list)
			github.handle("GET /repos/acme/widgets/actions/runs/{id}/jobs", jobs.list)
			reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
			clk := clocktest.New(start)
			reconcile.clock = clk
			wantJobs := [3][]int64{append([]int64{700}, others...), {700}, nil}
			for n := range 3 {
				clk.Set(start.Add(time.Duration(n) * ReconcileInterval))
				listingsBefore, jobsBefore := len(fake.listingCalls()), len(jobs.sent(0))
				err := reconcile.reconcileChecksWorkflow(withPassJobsListings(t.Context()), "acme", "widgets", settings, clk.Now())
				if (err != nil) != (n == 0) {
					t.Errorf("pass %d: the listing answered %v, want a failure %t", n+1, err, n == 0)
				}
				if got := len(fake.listingCalls()) - listingsBefore; got != row.pages[n] {
					t.Errorf("pass %d: the workflow-run listing sent %d requests, want exactly %d", n+1, got, row.pages[n])
				}
				if got := jobs.sent(jobsBefore); !slices.Equal(got, wantJobs[n]) {
					t.Errorf("pass %d: the pass listed the jobs of runs %v, want %v", n+1, got, wantJobs[n])
				}
			}
			requireStoredJob(t, ctx, pool, 700, "build", DeliveryJobConclusionSuccess, "2026-09-01T00:05:00Z")
		})
	}
}

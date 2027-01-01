package delivery

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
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
// main's runOnce does: the workflow-run listing (reconcileChecksWorkflow), then the backfill
// (backfillChecksRuns). It answers the listing's error.
func (r *Reconcile) checksPass(t *testing.T, settings DeliverySettings) error {
	t.Helper()
	now := r.clock.Now()
	err := r.reconcileChecksWorkflow(t.Context(), "acme", "widgets", settings, now)
	r.backfillChecksRuns(t.Context(), "acme", "widgets", settings, now)
	return err
}

// backfillJobs answers the jobs listings of runs: 500 to the first fails[run] listings of a run,
// then 200 with one job, build, not yet finished, to the next unfinished[run] listings, and then
// 200 with that job finished with success at 2026-09-01T00:05:00Z. It records the run of each
// listing it answers.
type backfillJobs struct {
	t          *testing.T
	mu         sync.Mutex
	fails      map[int64]int
	unfinished map[int64]int
	runs       []int64
}

func (j *backfillJobs) list(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		j.t.Errorf("jobs request for run %q: %v", r.PathValue("id"), err)
	}
	j.mu.Lock()
	j.runs = append(j.runs, id)
	fail := j.fails[id] > 0
	unfinished := !fail && j.unfinished[id] > 0
	if fail {
		j.fails[id]--
	}
	if unfinished {
		j.unfinished[id]--
	}
	j.mu.Unlock()
	if fail {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message":"Server Error"}`))
		return
	}
	if unfinished {
		mustEncode(j.t, w, map[string]any{"total_count": 1, "jobs": []map[string]any{{
			"name": "build", "status": "in_progress", "started_at": "2026-09-01T00:00:00Z",
		}}})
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

// A run whose jobs a pass's workflow-run listing asked GitHub for, with no final answer, has its
// jobs listed again by the same pass's backfill, as main's pass does: the backfill reads its skip
// list from the stored proof alone (ListRunIDsSkippingJobs), and a listing that GitHub answered 500,
// or answered with a job unfinished, proves nothing. Run 700 was created two minutes after the floor
// of the first pass's listing (BackfillWindow before the pass), inside the backfill's first window.
// The rows are GitHub's first answer to the run's jobs listing: 500, which the client does not ask
// again, and 200 with the run's job unfinished, which is not final. GitHub answers the next listing
// with the job finished.
//
// Exact counts in each row, main's: the jobs of run 700 twice in the first pass (the listing's,
// then the backfill's) and none in the second, whose listing's floor is past the run; the
// backfill's runs listings are its first 24 windows in the first pass and the next 24 in the
// second. Fails on a backfill that skips the jobs of a run its pass listed, as the held backfill of
// an earlier revision of this change did: one jobs listing in the first pass.
func TestAPassWhoseListingLeftARunUnprovedListsItsJobsAgainInItsBackfillAsMainDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		unfinished bool
	}{
		{name: "answered 500"},
		{name: "answered 200 with its job unfinished", unfinished: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
			floor := now.Add(-BackfillWindow)
			fake := &backfillFake{t: t, runs: []map[string]any{backfillRun(700, floor.Add(2*time.Minute))}, perPage: 10}
			jobs := &backfillJobs{t: t, fails: map[int64]int{700: 1}}
			if row.unfinished {
				jobs = &backfillJobs{t: t, unfinished: map[int64]int{700: 1}}
			}
			github := newFakeGitHub(t)
			github.handle(prChecksRunsRoute, fake.list)
			github.handle("GET /repos/acme/widgets/actions/runs/{id}/jobs", jobs.list)
			reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
			clk := clocktest.New(now)
			reconcile.clock = clk

			for n, want := range [2][]int64{{700, 700}, nil} {
				listingsBefore, jobsBefore := len(fake.listingCalls()), len(jobs.sent(0))
				err := reconcile.checksPass(t, settings)
				if wantErr := n == 0 && !row.unfinished; (err != nil) != wantErr {
					t.Errorf("pass %d: the listing answered %v, want a failure %t", n+1, err, wantErr)
				}
				if got := jobs.sent(jobsBefore); !slices.Equal(got, want) {
					t.Errorf("pass %d listed the jobs of runs %v, want exactly %v, as main's", n+1, got, want)
				}
				var wantWindows []string
				for hour := n * backfillWindowsPerPass; hour < (n+1)*backfillWindowsPerPass; hour++ {
					wantWindows = append(wantWindows, hourWindow(floor.Add(time.Duration(hour)*time.Hour))+" page 1")
				}
				if got := backfillListings(t, fake.listingCalls()[listingsBefore:]); !slices.Equal(got, wantWindows) {
					t.Errorf("pass %d's backfill listed %v, want its %d windows %v, as main's", n+1, got, len(wantWindows), wantWindows)
				}
				if n == 0 {
					requireStoredJob(t, ctx, pool, 700, "build", DeliveryJobConclusionSuccess, "2026-09-01T00:05:00Z")
				}
				clk.Advance(ReconcileInterval)
			}
		})
	}
}

// A pass whose jobs listing of a run fails holds its progress, as main's does, whatever the run's
// age, so the next pass's listing, over the same range, lists the run again. A run whose
// jobs-unfetchable mark a former holder of the lease wrote after its lease ended is skipped, as main
// skips it: the mark is main's write, outside the reconcile lease's fence (MarkRunJobsUnfetchable).
// Ten runs, 800 to 809, were created two hours or more before the first pass, and their jobs
// listings answer with finished jobs; run 700 was created 30 minutes (recent) or 90 minutes (old)
// before it, and GitHub answers the first listing of its jobs 500. The listing pages ten runs at a
// time, and the passes are 5 minutes apart. Each row counts the passes' workflow-run listing
// requests and their jobs listings exactly, and each count is main's:
//
//   - run 700 recent or old: 2, 2 and 1 requests; the jobs of 700 and of 800 to 809, then of 700,
//     then none;
//   - run 700 old, marked before the first pass by a former holder of the lease: 2, 1 and 1, as
//     main's successor's are; the jobs of 800 to 809, then none, then none, and run 700 stays
//     marked.
//
// Fails on a pass that records its progress past a failed run created within reconcileOverlap of
// the pass's end, as an earlier revision of this change did: the recent row's second pass sends 1
// request where main's sends 2.
func TestAFailedJobsListingOfARecentRunLeavesTheNextRunsListingMains(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		age    time.Duration
		marked bool
		pages  [3]int
	}{
		{"run 700 created 30 minutes before the first pass", 30 * time.Minute, false, [3]int{2, 2, 1}},
		{"run 700 created 90 minutes before the first pass", 90 * time.Minute, false, [3]int{2, 2, 1}},
		{"run 700 created 90 minutes before the first pass and marked by a former holder", 90 * time.Minute, true, [3]int{2, 1, 1}},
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
			if row.marked {
				created := start.Add(-row.age)
				seeded := changeTestRun(700, DeliveryRunKindPRChecks, created, created)
				seeded.CreatedAt = &created
				if err := UpsertRun(ctx, pool, seeded); err != nil {
					t.Fatalf("store run 700: %v", err)
				}
				if err := MarkRunJobsUnfetchable(ctx, pool, "acme/widgets", 700, "Not Found"); err != nil {
					t.Fatalf("mark run 700 as a former holder does: %v", err)
				}
				wantJobs = [3][]int64{others, nil, nil}
			}
			for n := range 3 {
				clk.Set(start.Add(time.Duration(n) * ReconcileInterval))
				listingsBefore, jobsBefore := len(fake.listingCalls()), len(jobs.sent(0))
				err := reconcile.reconcileChecksWorkflow(t.Context(), "acme", "widgets", settings, clk.Now())
				if wantErr := n == 0 && !row.marked; (err != nil) != wantErr {
					t.Errorf("pass %d: the listing answered %v, want a failure %t", n+1, err, wantErr)
				}
				if got := len(fake.listingCalls()) - listingsBefore; got != row.pages[n] {
					t.Errorf("pass %d: the workflow-run listing sent %d requests, want exactly %d", n+1, got, row.pages[n])
				}
				if got := jobs.sent(jobsBefore); !slices.Equal(got, wantJobs[n]) {
					t.Errorf("pass %d: the pass listed the jobs of runs %v, want %v", n+1, got, wantJobs[n])
				}
			}
			if row.marked {
				if !runJobsUnfetchable(t, ctx, pool, "acme/widgets", 700) {
					t.Errorf("after the passes run 700 is not marked jobs-unfetchable, want the former holder's mark")
				}
				return
			}
			requireStoredJob(t, ctx, pool, 700, "build", DeliveryJobConclusionSuccess, "2026-09-01T00:05:00Z")
		})
	}
}

// A whole listing of no jobs, made after the run ended, is not final, as on main: the digest of no
// stored jobs is null (runJobsDigest), so the listing proves nothing, and the next pass that lists
// the run lists its jobs again (ListRunIDsSkippingJobs). GitHub can list a job of the attempt after
// it answered none, and main's next pass stores it. Run 700 was created 30 minutes before the first
// pass and ended 5 minutes later, so each pass, 5 minutes apart, lists it. GitHub answers the first
// listing of its jobs 200 with a total of no jobs, and the next with the job build finished. Exact
// counts, main's: 1 jobs listing in the first pass and 1 in the second, which stores the job and
// proves it, and none in the third. Fails on a listing of no jobs that is final: the second pass
// lists none, and run 700's job is never stored.
func TestAWholeListingOfNoJobsMadeAfterARunEndedIsReadAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	start := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	fake := &backfillFake{t: t, perPage: 10, runs: []map[string]any{backfillRun(700, start.Add(-30*time.Minute))}}
	var mu sync.Mutex
	var listed []int64
	github := newFakeGitHub(t)
	github.handle(prChecksRunsRoute, fake.list)
	github.handle("GET /repos/acme/widgets/actions/runs/{id}/jobs", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			t.Errorf("jobs request for run %q: %v", r.PathValue("id"), err)
		}
		mu.Lock()
		listed = append(listed, id)
		first := len(listed) == 1
		mu.Unlock()
		if first {
			mustEncode(t, w, map[string]any{"total_count": 0, "jobs": []any{}})
			return
		}
		mustEncode(t, w, map[string]any{"total_count": 1, "jobs": []map[string]any{{
			"name": "build", "conclusion": "success",
			"started_at": "2026-09-01T00:00:00Z", "completed_at": "2026-09-01T00:05:00Z",
		}}})
	})
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	clk := clocktest.New(start)
	reconcile.clock = clk
	for n, want := range [][]int64{{700}, {700}, nil} {
		clk.Set(start.Add(time.Duration(n) * ReconcileInterval))
		mu.Lock()
		before := len(listed)
		mu.Unlock()
		if err := reconcile.reconcileChecksWorkflow(t.Context(), "acme", "widgets", settings, clk.Now()); err != nil {
			t.Fatalf("pass %d: %v", n+1, err)
		}
		mu.Lock()
		got := slices.Clone(listed[before:])
		mu.Unlock()
		if !slices.Equal(got, want) {
			t.Errorf("pass %d listed the jobs of runs %v, want exactly %v, as main's", n+1, got, want)
		}
	}
	requireStoredJob(t, ctx, pool, 700, "build", DeliveryJobConclusionSuccess, "2026-09-01T00:05:00Z")
}

// A listing that carries one run twice, as a page shift does, is visited copy by copy, as main's
// is, so a failure that stops the visit stops it where main's stops. Page 1 ends with run 920 still
// running and run 921 completed; two runs GitHub added meanwhile move both to page 2, where 920 has
// now completed. The listing's copies are 920 running, 921, 920 completed and 921, and none of
// their jobs is proved. The jobs listing of run 921 fails: a rate limit, which stops the
// reconcile's listing, or a 500, which stops the backfill's window. Exact count in each row, main's:
// one jobs request, of run 921, since the first copy of 920 is unfinished. Fails on a visit that
// keeps one copy of each run at the place of its first copy, the completed copy of 920: two
// requests, 920's and then 921's.
func TestAListingThatCarriesARunTwiceIsVisitedCopyByCopyAsMainDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		fail  func(w http.ResponseWriter)
		visit func(ctx context.Context, reconcile *Reconcile, settings DeliverySettings) error
	}{
		{"the reconcile's listing, stopped by a rate limit", func(w http.ResponseWriter) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
		}, func(ctx context.Context, reconcile *Reconcile, settings DeliverySettings) error {
			return reconcile.reconcileChecksWorkflow(ctx, "acme", "widgets", settings, time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC))
		}},
		{"the backfill's window, stopped by a 500", func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"Server Error"}`))
		}, func(ctx context.Context, reconcile *Reconcile, settings DeliverySettings) error {
			since := time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC)
			return reconcile.backfillCheckWindow(ctx, "acme", "widgets", settings.DeployRepo, settings.PRChecksWorkflowPath, settings.Production(), since, since.Add(time.Hour))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			running := listedRun(920, 0, "2024-01-01T02:00:00Z", "")
			completed := listedRun(920, 0, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z")
			other := listedRun(921, 0, "2024-01-01T02:05:00Z", "2024-01-01T02:15:00Z")
			github := newFakeGitHub(t)
			github.handle(prChecksRunsRoute, func(w http.ResponseWriter, r *http.Request) {
				page, _ := strconv.Atoi(r.URL.Query().Get("page"))
				runs := []map[string]any{running, other}
				if page > 1 {
					runs = []map[string]any{completed, other}
				} else {
					githubtest.LinkNextPage(w, r, 2)
				}
				mustEncode(t, w, map[string]any{"total_count": 4, "workflow_runs": runs})
			})
			var mu sync.Mutex
			var listed []int64
			github.handle("GET /repos/acme/widgets/actions/runs/{id}/jobs", func(w http.ResponseWriter, r *http.Request) {
				id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
				if err != nil {
					t.Errorf("jobs request for run %q: %v", r.PathValue("id"), err)
				}
				mu.Lock()
				listed = append(listed, id)
				mu.Unlock()
				if id == 921 {
					row.fail(w)
					return
				}
				mustEncode(t, w, map[string]any{"total_count": 1, "jobs": []map[string]any{{
					"name": "build", "conclusion": "success",
					"started_at": "2024-01-01T02:01:00Z", "completed_at": "2024-01-01T02:09:00Z",
				}}})
			})
			reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
			if err := row.visit(ctx, reconcile, settings); err == nil {
				t.Errorf("the listing answered no error, want the failure of run 921's jobs listing")
			}
			mu.Lock()
			got := slices.Clone(listed)
			mu.Unlock()
			if !slices.Equal(got, []int64{921}) {
				t.Errorf("the listing asked GitHub for the jobs of runs %v, want exactly [921], as main's", got)
			}
		})
	}
}

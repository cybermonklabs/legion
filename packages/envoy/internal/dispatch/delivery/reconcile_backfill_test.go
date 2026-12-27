package delivery

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func backfillRun(id int64, created time.Time) map[string]any {
	stamp := created.UTC().Format(time.RFC3339)
	return map[string]any{
		"id": id, "run_attempt": 1, "head_sha": fmt.Sprintf("sha%d", id), "status": "completed", "conclusion": "success",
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
	jobs := func(w http.ResponseWriter, r *http.Request) {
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
	}
	github.handle("GET /repos/acme/widgets/actions/runs/{id}/jobs", jobs)
	github.handle("GET /repos/acme/widgets/actions/runs/{id}/attempts/{attempt}/jobs", jobs)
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
	inWindow := []map[string]any{}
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

func checkHistoryBounds(t *testing.T, pool *store.Pool) (start, end, through time.Time, automatic bool) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `
		select starts_at, ends_at, through, automatic from delivery_check_history
		where repo = $1 and workflow_path = $2 and starts_at < ends_at
	`, deliveryRepo, backfillWorkflow).Scan(&start, &end, &through, &automatic); err != nil {
		t.Fatalf("read queued checks history: %v", err)
	}
	return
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
	if err := rows.Err(); err != nil {
		t.Fatalf("read stored runs: %v", err)
	}
	return ids
}

func queueCheckHistory(t *testing.T, pool *store.Pool, start, end, through time.Time) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `
		insert into delivery_check_history (repo, workflow_path, starts_at, ends_at, through, automatic)
		values ($1, $2, $3, $4, $5, false)
	`, deliveryRepo, backfillWorkflow, start, end, through); err != nil {
		t.Fatalf("queue checks history: %v", err)
	}
}

func clearQueuedCheckHistory(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `delete from delivery_check_history where repo = $1 and not automatic`, deliveryRepo); err != nil {
		t.Fatalf("clear the queued checks history: %v", err)
	}
	if _, err := pool.Exec(t.Context(), `update delivery_check_history set starts_at = ends_at, through = ends_at where repo = $1 and automatic`, deliveryRepo); err != nil {
		t.Fatalf("keep the first save recorded with nothing left to import: %v", err)
	}
}

func (r *Reconcile) backfillChecks(t *testing.T, now time.Time) {
	t.Helper()
	if err := r.backfillChecksRuns(t.Context(), "acme", "widgets", DeliverySettings{
		DeployRepo: deliveryRepo, PRChecksWorkflowPath: backfillWorkflow, DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: seededProduction.JobNames,
	}, now); err != nil {
		t.Fatalf("backfillChecksRuns: %v", err)
	}
}

// The history import walks a queued range one finished hour at a time from its progress, and
// records an hour only once each of its runs is stored: a rate limit on hour B's second page stores
// none of hour B's runs and leaves the range through the end of hour A. The next pass lists hour B
// whole, a run created at its first second among them, then the rest of the range up to its fixed
// end, which leaves out a run created at that end. A pass after the range is imported lists
// nothing.
func TestBackfillRunsAdvancesOneFinishedHourAtATime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	hourA := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	hourB, hourC := hourA.Add(time.Hour), hourA.Add(2*time.Hour)
	end := hourC.Add(30 * time.Minute)
	var runs []map[string]any
	for i, at := range []time.Time{hourA.Add(5 * time.Minute), hourA.Add(20 * time.Minute), hourA.Add(40 * time.Minute)} {
		runs = append(runs, backfillRun(int64(100+i), at))
	}
	for i, at := range []time.Time{hourB, hourB.Add(15 * time.Minute), hourB.Add(30 * time.Minute), hourB.Add(50 * time.Minute)} {
		runs = append(runs, backfillRun(int64(200+i), at))
	}
	for i, at := range []time.Time{hourC.Add(10 * time.Minute), hourC.Add(25 * time.Minute)} {
		runs = append(runs, backfillRun(int64(300+i), at))
	}
	runs = append(runs, backfillRun(400, end))
	fake, github := newBackfillFake(t, runs, 2)
	fake.limit = func(created string, page int) bool { return created == hourWindow(hourB) && page == 2 }
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	now := end.Add(4 * time.Hour)
	queueCheckHistory(t, pool, hourA, end, hourA)

	reconcile.backfillChecks(t, now)
	_, _, through, _ := checkHistoryBounds(t, pool)
	if !through.Equal(hourB) {
		t.Fatalf("through after the rate-limited pass = %v, want the end of hour A, %v", through, hourB)
	}
	wantFirst := []string{
		hourWindow(hourA) + " page 1", hourWindow(hourA) + " page 2",
		hourWindow(hourB) + " page 1", hourWindow(hourB) + " page 2",
	}
	if got := fake.listingCalls(); !slices.Equal(got, wantFirst) {
		t.Fatalf("first pass listings = %v, want hour A then the rate-limited hour B: %v", got, wantFirst)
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
		"2026-09-01T12:00:00Z..2026-09-01T12:29:59Z page 1",
	}
	if !slices.Equal(second, wantSecond) {
		t.Fatalf("second pass listings = %v, want hour B in full then hour C: %v", second, wantSecond)
	}
	if got, want := storedRunIDs(t, reconcile), []int64{100, 101, 102, 200, 201, 202, 203, 300, 301}; !slices.Equal(got, want) {
		t.Fatalf("stored runs after the second pass = %v, want only the runs inside the fixed range: %v", got, want)
	}
	_, _, through, _ = checkHistoryBounds(t, pool)
	if !through.Equal(end) {
		t.Fatalf("through after the second pass = %v, want the fixed end %v", through, end)
	}

	before = len(fake.listingCalls())
	reconcile.backfillChecks(t, now)
	if third := fake.listingCalls()[before:]; len(third) != 0 {
		t.Fatalf("a third pass listed %v, want nothing once the step is finished", third)
	}
}

// The history import starts a pass at the queued range's progress, not at its start: with the range
// through the end of hour A, the pass lists hour B, stores its run and moves the progress to hour
// C, where a rate limit stops it. Hour A's run is never listed.
func TestBackfillRunsResumesAtQueuedProgress(t *testing.T) {
	t.Parallel()
	pool, _ := deliveryTestPool(t)
	hourA := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	hourB, hourC := hourA.Add(time.Hour), hourA.Add(2*time.Hour)
	runs := []map[string]any{backfillRun(100, hourA.Add(5*time.Minute)), backfillRun(200, hourB.Add(5*time.Minute)), backfillRun(300, hourC.Add(5*time.Minute))}
	fake, github := newBackfillFake(t, runs, 10)
	fake.limit = func(created string, page int) bool { return created == hourWindow(hourC) }
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	end := hourC.Add(time.Hour)
	queueCheckHistory(t, pool, hourA, end, hourB)

	reconcile.backfillChecks(t, end)
	want := []string{hourWindow(hourB) + " page 1", hourWindow(hourC) + " page 1"}
	if got := fake.listingCalls(); !slices.Equal(got, want) {
		t.Fatalf("listings with progress through hour A = %v, want hour B then the rate-limited hour C: %v", got, want)
	}
	if _, _, through, _ := checkHistoryBounds(t, pool); !through.Equal(hourC) {
		t.Fatalf("through after the pass = %v, want hour C's start %v", through, hourC)
	}
	if got := storedRunIDs(t, reconcile); !slices.Equal(got, []int64{200}) {
		t.Fatalf("stored runs = %v, want only hour B's run 200", got)
	}
}

// A failed history window stays out of the delivery health: a pass whose one due import window
// GitHub rate-limits records last_reconcile_at at the pass and no last_error, lists the window once
// and leaves the range due from the window's start.
func TestBackfillRunsKeepsItsFailuresOutOfTheHealthState(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	clearQueuedCheckHistory(t, pool)
	start := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	queueCheckHistory(t, pool, start, end, start)
	fake, github := newBackfillFake(t, nil, 10)
	fake.limit = func(_ string, _ int) bool { return true }
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	pass := end.Add(5 * time.Minute)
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
	if got := fake.listingCalls(); !slices.Equal(got, []string{hourWindow(start) + " page 1"}) {
		t.Fatalf("listings = %v, want one attempt at the rate-limited hour starting %v", got, start)
	}
	if _, _, through, _ := checkHistoryBounds(t, pool); !through.Equal(start) {
		t.Fatalf("through after the failed window = %v, want no progress past %v", through, start)
	}
}

// A pass imports at most backfillWindowsPerPass (24) hours of a queued range: a 30-hour range takes
// two passes, the second listing only the six hours left, and the two store the range's 30 runs.
func TestBackfillRunsWalksAtMostTwentyFourWindowsAPass(t *testing.T) {
	t.Parallel()
	pool, _ := deliveryTestPool(t)
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	var runs []map[string]any
	for hour := range 30 {
		runs = append(runs, backfillRun(int64(1000+hour), start.Add(time.Duration(hour)*time.Hour+10*time.Minute)))
	}
	fake, github := newBackfillFake(t, runs, 10)
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	now := start.Add(30 * time.Hour)
	queueCheckHistory(t, pool, start, now, start)

	reconcile.backfillChecks(t, now)
	_, _, through, _ := checkHistoryBounds(t, pool)
	if !through.Equal(start.Add(24*time.Hour)) || len(fake.listingCalls()) != 24 {
		t.Fatalf("after one pass: through %v, %d listings, want %v and 24", through, len(fake.listingCalls()), start.Add(24*time.Hour))
	}
	reconcile.backfillChecks(t, now)
	_, _, through, _ = checkHistoryBounds(t, pool)
	if got := len(storedRunIDs(t, reconcile)); !through.Equal(now) || got != 30 {
		t.Fatalf("after two passes: through %v, %d runs stored, want through %v with 30 runs", through, got, now)
	}
	if calls := fake.listingCalls(); len(calls) != 30 || calls[24] != hourWindow(start.Add(24*time.Hour))+" page 1" {
		t.Fatalf("listings = %v, want the second pass to list only the six remaining hours", calls)
	}
}

// The import's progress never moves back: when another writer finishes the range while a pass lists
// its first hour, the pass's record of that hour leaves the range finished. GitHub fails every later
// hour, so no later record of the pass could restore the progress.
func TestBackfillProgressNeverMovesBackwards(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	start := time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC)
	end := start.Add(2 * time.Hour)
	queueCheckHistory(t, pool, start, end, start)
	github := newFakeGitHub(t)
	github.handle(prChecksRunsRoute, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("created") != hourWindow(start) {
			http.Error(w, "later window unavailable", http.StatusInternalServerError)
			return
		}
		if _, err := pool.Exec(ctx, `
			update delivery_check_history set through = $3 where repo = $1 and workflow_path = $2
		`, deliveryRepo, backfillWorkflow, end); err != nil {
			refuseRequest(t, w, "advance queued checks history concurrently: %v", err)
			return
		}
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	})
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())

	reconcile.backfillChecks(t, end)

	if _, _, through, _ := checkHistoryBounds(t, pool); !through.Equal(end) {
		t.Fatalf("through after a stale pass records its first hour = %v, want the newer progress %v", through, end)
	}
}

// The import reads the jobs of a listed completed run only where the stored jobs do not prove the
// listed attempt: of three completed runs of one hour, two hold their attempt's final-listing proof
// and keep their stored jobs unread, and the third has its attempt's jobs read and stored.
func TestBackfillRunsListsJobsOnlyForRunsWithoutStoredJobs(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	hourA := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	runs := []map[string]any{
		backfillRun(100, hourA.Add(5*time.Minute)), backfillRun(101, hourA.Add(20*time.Minute)), backfillRun(102, hourA.Add(40*time.Minute)),
	}
	completed := hourA.Add(10 * time.Minute)
	for _, id := range []int64{100, 101} {
		if err := UpsertRun(ctx, pool, DeliveryRun{
			Repo: "acme/widgets", RunID: id, Kind: DeliveryRunKindPRChecks, HeadSHA: "old",
			HeadCommitAt: hourA, StartedAt: hourA, CompletedAt: &completed,
			Conclusion: new(DeliveryRunConclusionSuccess), URL: "https://github.com/acme/widgets/actions/runs/100", RunAttempt: new(1),
		}); err != nil {
			t.Fatalf("seed run %d: %v", id, err)
		}
		if err := UpsertRunJobs(ctx, pool, "acme/widgets", id, new(1), []DeliveryRunJob{{
			Repo: "acme/widgets", RunID: id, Name: "build", CompletedAt: &completed, Conclusion: new(DeliveryJobConclusionSuccess),
		}}, ListedAfterEnd(new(1))); err != nil {
			t.Fatalf("seed run %d's jobs: %v", id, err)
		}
	}
	fake, github := newBackfillFake(t, runs, 10)
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	queueCheckHistory(t, pool, hourA, hourA.Add(time.Hour), hourA)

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
	jobs, err := ListRunJobs(ctx, pool, "acme/widgets", 102)
	if err != nil || len(jobs) != 1 || jobs[0].Name != "widgets-release / widgets-release" {
		t.Fatalf("run 102 jobs = %+v, %v, want the newly fetched job", jobs, err)
	}
}

func recordPreviousRunsProgress(t *testing.T, ctx context.Context, pool *store.Pool, through time.Time) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into delivery_reconcile_progress (step, scope, through) values ($1, $2, $3)
		on conflict (step) do update set scope = excluded.scope, through = excluded.through, updated_at = now()`,
		previousRunsStep(DeliveryRunKindPRChecks), runsProgressScope(deliveryRepo, backfillWorkflow), through); err != nil {
		t.Fatalf("record the progress an earlier release keeps as %s through %v: %v", previousRunsStep(DeliveryRunKindPRChecks), through, err)
	}
}

// TestTheCatchUpBoundKeepsEachReleasesProgress: during a roll the release before records its
// five-minute listing's progress as "runs/pr_checks/production", under the production rule, and an
// earlier release records its own as "runs/pr_checks", under the workflow alone. The bound of the
// PR-checks catch-up's listing (runsStepSince) starts from the first less the overlap, though the
// second is later. A pass of this release, which has no five-minute listing, lists nothing and moves
// neither row.
func TestTheCatchUpBoundKeepsEachReleasesProgress(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	scope := runsStepScope(deliveryRepo, backfillWorkflow, settings.Production())
	listingThrough, previousThrough := now.Add(-2*time.Hour), now.Add(-time.Hour)
	recordChecksProgress(t, ctx, pool, scope, listingThrough)
	recordPreviousRunsProgress(t, ctx, pool, previousThrough)
	fake, github := newBackfillFake(t, nil, 10)
	reconcile := NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor())

	since, err := reconcile.runsStepSince(ctx, DeliveryRunKindPRChecks, deliveryRepo, backfillWorkflow, scope, now)
	if err != nil {
		t.Fatalf("runsStepSince: %v", err)
	}
	if want := listingThrough.Add(-reconcileOverlap); !since.Equal(want) {
		t.Fatalf("the catch-up bound starts at %v, want the five-minute listing's progress less the overlap, %v", since, want)
	}

	reconcile.clock = clocktest.New(now)
	reconcile.runOnce(ctx)
	if calls := fake.listingCalls(); len(calls) != 0 {
		t.Fatalf("a pass with no history range due and no catch-up requested listed %v, want nothing", calls)
	}
	for _, progress := range []struct {
		step, scope string
		through     time.Time
	}{
		{checksRunsStep, scope, listingThrough},
		{previousRunsStep(DeliveryRunKindPRChecks), runsProgressScope(deliveryRepo, backfillWorkflow), previousThrough},
	} {
		through, err := ReconcileProgressThrough(ctx, pool, progress.step, progress.scope)
		if err != nil || !through.Equal(progress.through) {
			t.Fatalf("after the pass the progress %s is through %v (%v), want %v as it was recorded", progress.step, through, err, progress.through)
		}
	}
}

// TestTheCatchUpBoundStartsFromThePreviousReleasesProgressWhereItStandsForTheRule: with no progress
// of the five-minute listing under the production rule, the bound of the PR-checks catch-up's
// listing (runsStepSince) starts from the progress an earlier release keeps as "runs/pr_checks" less
// the overlap, where that progress is later than the settings' last save by more than
// previousRunsProgressMargin and no run it would skip holds job rows another rule derived, and from
// the backfill window otherwise: where the save came after that progress, where it came less than
// the margin before it, where a pass of that release that read the settings before a save records
// its progress after the save deleted every progress row, and where such a racing pass's row is
// carried past the margin by the passes after it while a run the racing pass stored holds an apply
// step the rule in force does not give.
func TestTheCatchUpBoundStartsFromThePreviousReleasesProgressWhereItStandsForTheRule(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		saved       time.Duration
		racing      bool
		chain       bool
		storedApply string
		resumes     bool
	}{
		{name: "the earlier release's progress is later than the last save by more than the margin", saved: -2 * time.Hour, resumes: true},
		{name: "the settings were saved after the earlier release's progress", saved: time.Hour},
		{name: "the settings were saved less than the margin before the earlier release's progress", saved: -30 * time.Minute},
		{name: "a pass that read the settings before a save records its progress after the save", racing: true},
		{name: "passes carry a racing pass's row past the margin while a run it stored holds the replaced rule's rows", saved: -2 * time.Hour, chain: true, storedApply: "apply"},
		{name: "passes carry a racing pass's row past the margin while the runs it skips hold the rule's rows", saved: -2 * time.Hour, chain: true, resumes: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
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
				recordPreviousRunsProgress(t, ctx, pool, saved.Add(-time.Minute))
				created, completed := saved.Add(-3*time.Hour), saved.Add(-2*time.Hour)
				if err := UpsertRun(ctx, pool, DeliveryRun{
					Repo: deliveryRepo, RunID: 990, Kind: DeliveryRunKindPRChecks, HeadSHA: "sha990", HeadCommitAt: created,
					StartedAt: created, CreatedAt: &created, CompletedAt: &completed, URL: "https://github.com/acme/widgets/actions/runs/990",
				}); err != nil {
					t.Fatalf("store run 990: %v", err)
				}
				var apply *string
				if row.storedApply != "" {
					apply = &row.storedApply
				}
				job := DeliveryRunJob{Repo: deliveryRepo, RunID: 990, Name: seededProduction.JobNames[0], StartedAt: &created, CompletedAt: &completed, ApplyStep: apply}
				if err := UpsertRunJobs(ctx, pool, deliveryRepo, 990, nil, []DeliveryRunJob{job}, ListedAfterEnd(nil)); err != nil {
					t.Fatalf("store run 990's jobs: %v", err)
				}
			}
			recordPreviousRunsProgress(t, ctx, pool, through)
			now := through.Add(2 * time.Hour)
			reconcile := NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor())

			since, err := reconcile.runsStepSince(ctx, DeliveryRunKindPRChecks, deliveryRepo, backfillWorkflow,
				runsStepScope(deliveryRepo, backfillWorkflow, settings.Production()), now)
			if err != nil {
				t.Fatalf("runsStepSince: %v", err)
			}
			want := now.Add(-BackfillWindow)
			if row.resumes {
				want = through.Add(-reconcileOverlap)
			}
			if !since.Equal(want) {
				t.Fatalf("the catch-up bound starts at %v, want %v (resuming the earlier release's progress: %t)", since, want, row.resumes)
			}
		})
	}
}

// Two first saves of a repository's delivery settings that race queue one range of its PR-checks
// history between them, whole: the BackfillWindow before one of the two saves, unstarted, marked
// automatic. A later save leaves that range as it is.
//
// If this test fails because it is brittle, delete it.
func TestFirstSettingsSavesRaceToOneHistoryRange(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	for round := range 20 {
		if _, err := pool.Exec(ctx, `delete from delivery_check_history where repo = $1`, deliveryRepo); err != nil {
			t.Fatalf("round %d: forget the repository's first save: %v", round, err)
		}
		release := make(chan struct{})
		var started, done sync.WaitGroup
		var saved [2]DeliverySettings
		var errs [2]error
		started.Add(2)
		done.Add(2)
		for i := range 2 {
			go func() {
				defer done.Done()
				started.Done()
				<-release
				saved[i], errs[i] = PutSettings(ctx, pool, settings, model.Actor{Kind: "system", ID: fmt.Sprintf("delivery-test-%d", i)})
			}()
		}
		started.Wait()
		close(release)
		testwait.Returns(t, fmt.Sprintf("round %d: both first saves of the settings to return", round), done.Wait)
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d: save %d: %v", round, i, err)
			}
		}
		var rows int
		if err := pool.QueryRow(ctx, `select count(*) from delivery_check_history where lower(repo) = lower($1)`, deliveryRepo).Scan(&rows); err != nil {
			t.Fatalf("round %d: count the queued ranges: %v", round, err)
		}
		if rows != 1 {
			t.Fatalf("round %d: the two first saves queued %d ranges, want 1", round, rows)
		}
		start, end, through, automatic := checkHistoryBounds(t, pool)
		ofASave := false
		for _, save := range saved {
			if end.Equal(save.UpdatedAt.Truncate(time.Second)) {
				ofASave = true
			}
		}
		if !automatic || !through.Equal(start) || end.Sub(start) != BackfillWindow || !ofASave {
			t.Fatalf("round %d: the queued range is %v to %v, through %v, automatic %t; want an unstarted automatic range of %v ending at the second of a save, %v or %v",
				round, start, end, through, automatic, BackfillWindow, saved[0].UpdatedAt, saved[1].UpdatedAt)
		}
		putDeliverySettings(t, ctx, pool, settings)
		if laterStart, laterEnd, laterThrough, laterAutomatic := checkHistoryBounds(t, pool); !laterStart.Equal(start) ||
			!laterEnd.Equal(end) || !laterThrough.Equal(through) || !laterAutomatic {
			t.Fatalf("round %d: after a later save the range is %v to %v, through %v, automatic %t; want it as the first saves left it",
				round, laterStart, laterEnd, laterThrough, laterAutomatic)
		}
	}
}

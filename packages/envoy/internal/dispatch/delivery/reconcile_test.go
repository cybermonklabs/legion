package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestDeliveryReconcileReportsProjectRepositoriesWithoutTheApp(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedProjectRepository(t, ctx, pool, "PRESENT", "Present", "acme/widgets")
	seedProjectRepository(t, ctx, pool, "MISSING", "Missing", "acme/gone")
	fake := newFakeGitHub(t)
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	records := &logtest.Recorder{}
	reconcile.log = slog.New(records)
	now := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	reconcile.clock = now

	warnings := func() []string {
		var missing []string
		for _, record := range records.Records() {
			if record.Level != slog.LevelWarn {
				continue
			}
			record.Attrs(func(attr slog.Attr) bool {
				if attr.Key == "repositories_without_app" {
					missing = append(missing, attr.Value.String())
				}
				return true
			})
		}
		return missing
	}

	reconcile.runOnce(ctx)
	if got := warnings(); !reflect.DeepEqual(got, []string{"acme/gone"}) {
		t.Fatalf("first pass reported %v, want acme/gone alone", got)
	}
	now.Advance(time.Hour - time.Second)
	reconcile.runOnce(ctx)
	if got := warnings(); !reflect.DeepEqual(got, []string{"acme/gone"}) {
		t.Fatalf("pass within the hour reported again: %v", got)
	}
	now.Advance(time.Second)
	reconcile.runOnce(ctx)
	if got := warnings(); !reflect.DeepEqual(got, []string{"acme/gone", "acme/gone"}) {
		t.Fatalf("pass after an hour reported %v, want both hourly reports", got)
	}
}

// TestReconcileRecordsAMissingPermissionByNameAndDoesNotAdvanceLastReconcileAt proves LEGION-567's
// acceptance bar: a missing GitHub App permission (Actions here) is reported by name in
// delivery_settings.last_error, and last_reconcile_at is left exactly as it was -- never advanced
// as if the pass had actually done something. Blocking per the acceptance gate.
func TestReconcileRecordsAMissingPermissionByNameAndDoesNotAdvanceLastReconcileAt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	before, err := GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("GetSettings before reconcile: %v", err)
	}

	fake := newFakeGitHub(t)
	fake.permissions = map[string]string{"contents": "read", "pull_requests": "read"}
	client := fake.newTestClient()

	reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
	reconcile.runOnce(ctx)

	after, err := GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("GetSettings after reconcile: %v", err)
	}
	if after.LastError == nil || !strings.Contains(*after.LastError, "Actions") {
		t.Fatalf("settings.LastError = %v, want an error naming the missing Actions permission", after.LastError)
	}
	if !reflect.DeepEqual(after.LastReconcileAt, before.LastReconcileAt) {
		t.Fatalf("settings.LastReconcileAt changed from %v to %v on a pass that never ran a single GitHub call successfully", before.LastReconcileAt, after.LastReconcileAt)
	}
}

// TestReconcileClearsLastErrorOnceItSucceedsAgain proves the freshness row recovers: a prior
// failing pass's named error must not linger once a later pass actually succeeds --
// RecordReconcileSuccess's own "last_error = null" is exercised here through the real reconcile
// path, not just the bare SQL statement.
func TestReconcileClearsLastErrorOnceItSucceedsAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	if err := RecordReconcileError(ctx, pool, "the installation lacks Actions: read on acme/widgets"); err != nil {
		t.Fatalf("seed a prior failure: %v", err)
	}

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fpr-checks.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	})
	client := fake.newTestClient()

	reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
	reconcile.runOnce(ctx)

	after, err := GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("GetSettings after reconcile: %v", err)
	}
	if after.LastError != nil {
		t.Fatalf("settings.LastError = %v, want nil once a pass has actually succeeded", *after.LastError)
	}
	if after.LastReconcileAt == nil {
		t.Fatal("settings.LastReconcileAt is nil, want it set by the successful pass")
	}
}

func TestReconcileKeepsDeliveryFreshWhenPullSizeHistoryIsUnavailable(t *testing.T) {
	t.Parallel()
	for _, configured := range []bool{true, false} {
		t.Run(fmt.Sprintf("delivery configured=%t", configured), func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			if configured {
				seedDeliverySettings(t, ctx, pool)
			}
			if _, err := pool.Exec(ctx, `insert into pull_request_heads
				(repo, number, head_sha, base_ref, state, pull_repository_id, pull_request_id, merged_at)
				values ('acme/widgets', 42, repeat('a', 40), 'main', 'merged', 11, 42, now() - interval '90 days')`); err != nil {
				t.Fatalf("store the merged head: %v", err)
			}
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fpr-checks.yml/runs", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
			})
			var requested atomic.Bool
			fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
				var request struct{ Query string }
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
					return
				}
				if strings.Contains(request.Query, "p42:pullRequest(number:42)") && strings.Contains(request.Query, "changedFiles") {
					requested.Store(true)
				}
				mustEncode(t, w, map[string]any{"data": map[string]any{"repository": map[string]any{"p42": nil}}})
			})
			NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
			if !requested.Load() {
				t.Fatal("reconcile made no request for the merged head's size")
			}
			var deferred bool
			if err := pool.QueryRow(ctx, `select size_read_tried_at is not null from pull_request_heads
				where repo = 'acme/widgets' and number = 42`).Scan(&deferred); err != nil || !deferred {
				t.Fatalf("reconcile did not defer the unavailable size: %t, %v", deferred, err)
			}
			settings, err := GetSettings(ctx, pool)
			if !configured && errors.Is(err, ErrNoSettings) {
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !configured || settings.LastError != nil || settings.LastReconcileAt == nil {
				t.Fatalf("unexpected delivery settings after the unavailable size: %+v", settings)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestReconcileMarksA404PullRequestUnfetchableAndSkipsItUntilItRecovers(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)

	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/widgets", Number: 70, Title: "feat: gone", URL: "https://github.com/acme/widgets/pull/70",
		Author: "octocat", CreatedAt: &merged, Partial: true,
	}); err != nil {
		t.Fatalf("seed partial pull request: %v", err)
	}

	requests := 0
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/70", func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
	})
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fpr-checks.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	})
	client := fake.newTestClient()
	reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())

	reconcile.runOnce(ctx)
	pr, err := ScanPullRequest(pool.QueryRow(ctx, `select `+PullRequestColumns+` from delivery_pull_requests where repo = $1 and number = $2`, "acme/widgets", 70))
	if err != nil {
		t.Fatalf("scan after first pass: %v", err)
	}
	if pr.UnfetchableAt == nil {
		t.Fatal("pr.UnfetchableAt is nil after a 404, want it set")
	}
	if pr.UnfetchableReason == nil || !strings.Contains(*pr.UnfetchableReason, "not found or gone") {
		t.Errorf("pr.UnfetchableReason = %v, want it to name the 404", pr.UnfetchableReason)
	}
	if requests != 1 {
		t.Fatalf("requests to GET the pull request = %d, want 1", requests)
	}

	reconcile.runOnce(ctx)
	if requests != 1 {
		t.Fatalf("requests after a second pass = %d, want still 1 (an unfetchable row is never retried)", requests)
	}

	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/widgets", Number: 70, Title: "feat: gone", URL: "https://github.com/acme/widgets/pull/70",
		Author: "octocat", CreatedAt: &merged, MergedAt: &merged, Partial: false,
	}); err != nil {
		t.Fatalf("simulate a later successful fetch: %v", err)
	}
	recovered, err := ScanPullRequest(pool.QueryRow(ctx, `select `+PullRequestColumns+` from delivery_pull_requests where repo = $1 and number = $2`, "acme/widgets", 70))
	if err != nil {
		t.Fatalf("scan after recovery: %v", err)
	}
	if recovered.UnfetchableAt != nil || recovered.UnfetchableReason != nil {
		t.Errorf("recovered.UnfetchableAt = %v, UnfetchableReason = %v, want both nil after a later successful write", recovered.UnfetchableAt, recovered.UnfetchableReason)
	}
}

// If this test fails because it is brittle, delete it.
func TestReconcileWorkflowFailureStopsThePassFromReportingSuccess(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	before, err := GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("GetSettings before reconcile: %v", err)
	}

	fake := newFakeGitHub(t)
	fake.handle(prChecksRunsRoute, func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{
			"total_count": 1,
			"workflow_runs": []map[string]any{
				{
					"id": 900, "head_sha": "cafef00d", "html_url": "https://github.com/acme/widgets/actions/runs/900",
					"status": "completed", "conclusion": "success",
					"run_started_at": "2024-01-01T02:00:00Z", "created_at": "2024-01-01T02:00:00Z",
					"updated_at":    "2024-01-01T02:10:00Z",
					"head_commit":   map[string]any{"timestamp": "2024-01-01T01:55:00Z"},
					"pull_requests": []any{},
				},
			},
		})
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/900/jobs", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message":"Internal Server Error"}`))
	})
	client := fake.newTestClient()

	reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
	reconcile.runOnce(ctx)

	run, err := ScanRun(pool.QueryRow(ctx, `select `+RunColumns+` from delivery_runs where repo = $1 and run_id = $2`, "acme/widgets", int64(900)))
	if err != nil {
		t.Fatalf("the run itself must still be upserted even though its jobs failed: %v", err)
	}
	if run.RunID != 900 {
		t.Fatalf("run = %+v", run)
	}

	after, err := GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("GetSettings after reconcile: %v", err)
	}
	if after.LastError == nil {
		t.Fatal("settings.LastError is nil, want the jobs-listing failure recorded by name")
	}
	if !strings.Contains(*after.LastError, "900") {
		t.Errorf("settings.LastError = %q, want it to name run 900", *after.LastError)
	}
	if !reflect.DeepEqual(after.LastReconcileAt, before.LastReconcileAt) {
		t.Fatalf("settings.LastReconcileAt changed from %v to %v on a pass with a real per-run failure", before.LastReconcileAt, after.LastReconcileAt)
	}
}

func TestReconcileMarksA404RunJobsUnfetchableAndSkipsItUntilItRecovers(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)

	fake := newFakeGitHub(t)
	fake.handle(prChecksRunsRoute, func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{
			"total_count": 1,
			"workflow_runs": []map[string]any{
				{
					"id": 901, "head_sha": "deadbeef", "html_url": "https://github.com/acme/widgets/actions/runs/901",
					"status": "completed", "conclusion": "success",
					"run_started_at": "2024-01-01T02:00:00Z", "created_at": "2024-01-01T02:00:00Z",
					"updated_at":    "2024-01-01T02:10:00Z",
					"head_commit":   map[string]any{"timestamp": "2024-01-01T01:55:00Z"},
					"pull_requests": []any{},
				},
			},
		})
	})
	var jobsCalls atomic.Int32
	fake.handle("GET /repos/acme/widgets/actions/runs/901/jobs", func(w http.ResponseWriter, r *http.Request) {
		jobsCalls.Add(1)
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
	})
	client := fake.newTestClient()
	reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())

	reconcile.runOnce(ctx)
	after, err := GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("GetSettings after first pass: %v", err)
	}
	if after.LastError != nil {
		t.Fatalf("settings.LastError = %q, want nil: a permanently 404ing run's jobs must not fail the whole pass", *after.LastError)
	}
	if after.LastReconcileAt == nil {
		t.Fatal("settings.LastReconcileAt is nil, want it advanced: the pass must be reported healthy")
	}
	if jobsCalls.Load() != 1 {
		t.Fatalf("jobs endpoint called %d times, want 1", jobsCalls.Load())
	}
	if !runJobsUnfetchable(t, ctx, pool, "acme/widgets", 901) {
		t.Fatal("the run carries no jobs-unfetchable mark after a permanent 404, want one")
	}

	reconcile.runOnce(ctx)
	if jobsCalls.Load() != 1 {
		t.Fatalf("jobs endpoint called %d times after a second pass, want still 1 (skipped once marked unfetchable)", jobsCalls.Load())
	}

	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 901, nil, []DeliveryRunJob{
		{Repo: "acme/widgets", RunID: 901, Name: "build", StartedAt: ptrTime("2024-01-01T02:00:00Z"), CompletedAt: ptrTime("2024-01-01T02:05:00Z")},
	}, ListedAfterEnd(nil)); err != nil {
		t.Fatalf("UpsertRunJobs (simulating a live webhook retry): %v", err)
	}
	if runJobsUnfetchable(t, ctx, pool, "acme/widgets", 901) {
		t.Fatal("the run still carries its jobs-unfetchable mark after a successful UpsertRunJobs, want none")
	}
	jobs, err := ListRunJobs(ctx, pool, "acme/widgets", 901)
	if err != nil {
		t.Fatalf("ListRunJobs after recovery: %v", err)
	}
	if len(jobs) != 1 || jobs[0].Name != "build" {
		t.Fatalf("jobs = %+v, want one job named build once the listing recovers", jobs)
	}
}

func runJobsUnfetchable(t *testing.T, ctx context.Context, pool *store.Pool, repo string, runID int64) bool {
	t.Helper()
	var unfetchable bool
	if err := pool.QueryRow(ctx, `select jobs_unfetchable_at is not null from delivery_runs where repo = $1 and run_id = $2`, repo, runID).Scan(&unfetchable); err != nil {
		t.Fatalf("read the jobs-unfetchable mark of run %d of %s: %v", runID, repo, err)
	}
	return unfetchable
}

// If this test fails because it is brittle, delete it.
func TestReconcilePartialPullRequestsStopsOnRateLimitInsteadOfRetryingAtFullConcurrency(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)

	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	const total = 20
	for i := 1; i <= total; i++ {
		if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
			Repo: "acme/widgets", Number: i, Title: "feat: x", URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", i),
			Author: "octocat", CreatedAt: &merged, Partial: true,
		}); err != nil {
			t.Fatalf("seed partial pull request #%d: %v", i, err)
		}
	}

	var attempts atomic.Int64
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	})
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fpr-checks.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	})
	client := fake.newTestClient()

	reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
	reconcile.runOnce(ctx)

	got := attempts.Load()
	if got < 1 {
		t.Fatal("expected at least the first batch of completions to have been attempted")
	}
	if got > reconcilePartialConcurrency {
		t.Errorf("GET pulls attempts = %d, want at most reconcilePartialConcurrency (%d): the rate-limit stop must not let more than one wave start after the first limit response", got, reconcilePartialConcurrency)
	}
	if got >= total {
		t.Errorf("GET pulls attempts = %d out of %d partial rows, want it to stop well short of retrying every row at full concurrency", got, total)
	}

	after, err := GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("GetSettings after reconcile: %v", err)
	}
	if after.LastError == nil {
		t.Fatal("settings.LastError is nil, want the rate limit recorded and the pass reported failed")
	}
}

// If this test fails because it is brittle, delete it.
func TestReconcileWorkflowStopsAtTheFirstRateLimitAndCapsLastError(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	configured := seedDeliverySettings(t, ctx, pool)

	fake := newFakeGitHub(t)
	fake.handle(prChecksRunsRoute, func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{
			"total_count": 3,
			"workflow_runs": []map[string]any{
				{
					"id": 910, "head_sha": "cafef00d", "html_url": "https://github.com/acme/widgets/actions/runs/910",
					"status": "completed", "conclusion": "success",
					"run_started_at": "2024-01-01T02:00:00Z", "created_at": "2024-01-01T02:00:00Z",
					"updated_at":    "2024-01-01T02:10:00Z",
					"head_commit":   map[string]any{"timestamp": "2024-01-01T01:55:00Z"},
					"pull_requests": []any{},
				},
				{
					"id": 911, "head_sha": "deadbeef", "html_url": "https://github.com/acme/widgets/actions/runs/911",
					"status": "completed", "conclusion": "success",
					"run_started_at": "2024-01-01T03:00:00Z", "created_at": "2024-01-01T03:00:00Z",
					"updated_at":    "2024-01-01T03:10:00Z",
					"head_commit":   map[string]any{"timestamp": "2024-01-01T02:55:00Z"},
					"pull_requests": []any{},
				},
				{
					"id": 912, "head_sha": "f00dcafe", "html_url": "https://github.com/acme/widgets/actions/runs/912",
					"status": "completed", "conclusion": "success",
					"run_started_at": "2024-01-01T04:00:00Z", "created_at": "2024-01-01T04:00:00Z",
					"updated_at":    "2024-01-01T04:10:00Z",
					"head_commit":   map[string]any{"timestamp": "2024-01-01T03:55:00Z"},
					"pull_requests": []any{},
				},
			},
		})
	})
	var firstJobsCalls, secondJobsCalls, thirdJobsCalls atomic.Int32
	fake.handle("GET /repos/acme/widgets/actions/runs/910/jobs", func(w http.ResponseWriter, r *http.Request) {
		firstJobsCalls.Add(1)
		mustEncode(t, w, map[string]any{"jobs": []any{}})
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/911/jobs", func(w http.ResponseWriter, r *http.Request) {
		secondJobsCalls.Add(1)
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/912/jobs", func(w http.ResponseWriter, r *http.Request) {
		thirdJobsCalls.Add(1)
		mustEncode(t, w, map[string]any{"jobs": []any{}})
	})
	client := fake.newTestClient()
	reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())

	until := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	err := reconcile.reconcileChecksWorkflow(ctx, "acme", "widgets", configured, until)
	if err == nil {
		t.Fatal("reconcileChecksWorkflow: err = nil, want the second run's rate limit to fail the pass")
	}
	var limited *githubapp.RateLimitError
	if !errors.As(err, &limited) {
		t.Fatalf("errors.As(err, &limited) = false, want true (the typed rate limit must survive the per-run aggregation); err = %v", err)
	}

	if firstJobsCalls.Load() != 1 {
		t.Fatalf("first run's jobs endpoint called %d times, want 1", firstJobsCalls.Load())
	}
	if secondJobsCalls.Load() != 1 {
		t.Fatalf("second (rate-limited) run's jobs endpoint called %d times, want 1", secondJobsCalls.Load())
	}
	if thirdJobsCalls.Load() != 0 {
		t.Fatalf("third run's jobs endpoint called %d times, want 0: the rate limit must stop every further request", thirdJobsCalls.Load())
	}

	reconcile.fail(ctx, err)
	settings, getErr := GetSettings(ctx, pool)
	if getErr != nil {
		t.Fatalf("GetSettings after fail: %v", getErr)
	}
	if settings.LastError == nil {
		t.Fatal("settings.LastError is nil, want the rate limit recorded")
	}
	if len(*settings.LastError) > maxLastErrorLength {
		t.Fatalf("len(settings.LastError) = %d, want capped at maxLastErrorLength (%d)", len(*settings.LastError), maxLastErrorLength)
	}
}

func TestReconcileRefreshesAPullRequestHeadWithNoDeliverySettings(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 5)

	const (
		headWas = "1515151515151515151515151515151515151515"
		headNow = "2525252525252525252525252525252525252525"
	)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/55", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": 55, "title": key + " the work", "body": "", "html_url": "https://github.com/acme/widgets/pull/55",
			"state": "open", "merged": false, "updated_at": "2026-02-06T00:00:00Z",
			"head": map[string]any{
				"ref": "legion/" + key, "sha": headNow,
				"repo": map[string]any{"full_name": "acme/widgets"},
			},
			"base": map[string]any{"ref": "main"},
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/55/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})

	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 55, HeadSHA: headWas, HeadRef: "legion/" + key, BaseRef: "main",
		State: "open", IssueKey: &key, AttributionSource: "title_body", AttributionComplete: true,
		Title: key + " the work", URL: "https://github.com/acme/widgets/pull/55",
	}); err != nil {
		t.Fatalf("store the unread head: %v", err)
	}

	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)

	head := readHead(t, ctx, pool, "acme/widgets", 55)
	if head.HeadSHA != headNow {
		t.Fatalf("the head after a pass with no delivery settings = %q, want %q: the head pass reads no setting",
			head.HeadSHA, headNow)
	}
	atOld, err := NewAttributor().HeadAttributedTo(ctx, pool, key, headWas)
	if err != nil || atOld {
		t.Fatalf("HeadAttributedTo(%s, the head it left) = %v, %v; want false: that commit is no basis",
			key, atOld, err)
	}
	atNew, err := NewAttributor().HeadAttributedTo(ctx, pool, key, headNow)
	if err != nil || !atNew {
		t.Fatalf("HeadAttributedTo(%s, the head it moved to) = %v, %v; want true", key, atNew, err)
	}

	var stored int
	if err := pool.QueryRow(ctx, `select count(*) from delivery_pull_requests`).Scan(&stored); err != nil {
		t.Fatalf("count the stored pull requests: %v", err)
	}
	if stored != 0 {
		t.Fatalf("the pass stored %d delivery pull requests, want none: it has no population to search", stored)
	}
	if deployed := deployedEvents(t, ctx, pool, key); len(deployed) != 0 {
		t.Fatalf("the pass wrote %d issue.deployed events for %s, want none", len(deployed), key)
	}
}

// The receipts grow with no delivery settings saved too, so a pass that finds none still deletes them.
func TestAPassWithNoDeliverySettingsDeletesTheReceiptOfAnAppliedMessage(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	if _, err := pool.Exec(ctx, `
		insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, received_at)
			values ('acme/widgets', 1, repeat('a', 40), 'check_run', 91, '', 0, 'applied', 1, 1, now()),
				('acme/widgets', 1, repeat('a', 40), 'check_run', 92, '', 0, 'awaited', 1, 2, now());
		insert into applied_deliveries (delivery_id, effect) values ('applied', 'ci_check_run')`); err != nil {
		t.Fatalf("store the receipts of an applied and an awaited message: %v", err)
	}

	NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)

	if applied := count(t, ctx, pool, `select count(*) from ci_receipt_debts where delivery_guid = 'applied'`); applied != 0 {
		t.Errorf("the pass left %d receipts of the applied message, want none", applied)
	}
	if awaited := count(t, ctx, pool, `select count(*) from ci_receipt_debts where delivery_guid = 'awaited'`); awaited != 1 {
		t.Errorf("the pass left %d receipts of the awaited message, want 1", awaited)
	}
}

func TestReconcileAttributesAMergedHeadAnEarlierPassLeftCreditedToNobody(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	foreign := seedHeadIssue(t, ctx, pool, 60)
	own := seedGadgetsIssue(t, ctx, pool, 60)
	const sha = "6060606060606060606060606060606060606060"
	title := foreign + ": the other repository's issue, and " + own + " (this one)"

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/gadgets/pulls/60", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": 60, "title": title, "body": "", "html_url": "https://github.com/acme/gadgets/pull/60",
			"state": "closed", "merged": true, "updated_at": "2026-02-07T00:00:00Z",
			"head": map[string]any{
				"ref": "legion/" + own, "sha": sha,
				"repo": map[string]any{"full_name": "acme/gadgets"},
			},
			"base": map[string]any{"ref": "main"},
		})
	})
	fake.handle("GET /repos/acme/gadgets/pulls/60/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})

	stamped := time.Now().Add(-24 * time.Hour)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/gadgets", Number: 60, HeadSHA: sha, HeadRef: "legion/" + own, BaseRef: "main",
		State: "merged", IssueKey: nil, AttributionSource: "none", AttributionComplete: true,
		Title: title, URL: "https://github.com/acme/gadgets/pull/60", CheckedAt: &stamped,
	}); err != nil {
		t.Fatalf("store the merged head the old rule left: %v", err)
	}
	stampLegacyAttributionRule(t, ctx, pool, "acme/gadgets", 60)

	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)

	head := readHead(t, ctx, pool, "acme/gadgets", 60)
	if head.IssueKey == nil || *head.IssueKey != own {
		t.Fatalf("the merged head after a pass = %v, want %s: %s resolves to acme/widgets, %s to this repository",
			head.IssueKey, own, foreign, own)
	}
	attributed, err := NewAttributor().HeadAttributedTo(ctx, pool, own, sha)
	if err != nil || !attributed {
		t.Fatalf("HeadAttributedTo(%s, its merged head) = %v, %v; want true: a result stands at it",
			own, attributed, err)
	}
}

func TestReconcileReadsAMergedHeadItReJudgedOnlyOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	foreign := seedHeadIssue(t, ctx, pool, 61)
	seedProjectRepository(t, ctx, pool, "GDGT", "Gadgets", gadgetsRepo)
	if _, err := pool.Exec(ctx, `update project_repository_ids set recorded_at = now() - interval '1 day'`); err != nil {
		t.Fatalf("date the repositories' ids before the read: %v", err)
	}
	const sha = "6161616161616161616161616161616161616161"
	title := foreign + ": the other repository's issue, and no issue of this one"

	var pullReads atomic.Int32
	repository := map[string]any{"id": testRepositoryID(gadgetsRepo), "full_name": gadgetsRepo}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/gadgets/pulls/61", func(w http.ResponseWriter, _ *http.Request) {
		pullReads.Add(1)
		mustEncode(t, w, map[string]any{
			"id": testPullRequestID(gadgetsRepo, 61), "number": 61, "title": title, "body": "", "html_url": "https://github.com/acme/gadgets/pull/61",
			"state": "closed", "merged": true, "merge_commit_sha": "6262626262626262626262626262626262626262", "updated_at": "2026-02-07T00:00:00Z",
			"head": map[string]any{
				"ref": "topic", "sha": sha,
				"repo": repository,
			},
			"base": map[string]any{"ref": "main", "repo": repository},
		})
	})
	fake.handle("GET /repos/acme/gadgets/pulls/61/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})

	stamped := time.Now().Add(-24 * time.Hour)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/gadgets", Number: 61, HeadSHA: sha, HeadRef: "topic", BaseRef: "main",
		State: "merged", IssueKey: nil, AttributionSource: "none", AttributionComplete: true,
		Title: title, URL: "https://github.com/acme/gadgets/pull/61", CheckedAt: &stamped,
	}); err != nil {
		t.Fatalf("store the merged head the old rule left: %v", err)
	}
	stampLegacyAttributionRule(t, ctx, pool, "acme/gadgets", 61)

	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	reconcile.runOnce(ctx)
	head := readHead(t, ctx, pool, "acme/gadgets", 61)
	if head.IssueKey != nil {
		t.Fatalf("the merged head after the first pass = %v, want nobody: %s resolves to acme/widgets, and the title names no issue of acme/gadgets",
			head.IssueKey, foreign)
	}
	if head.attributionRule != attributionRuleUncredited {
		t.Fatalf("the merged head's attribution_rule after the first pass = %d, want %d: it names an issue that an id recorded later could credit",
			head.attributionRule, attributionRuleUncredited)
	}

	reconcile.runOnce(ctx)
	if reads := pullReads.Load(); reads != 1 {
		t.Fatalf("the two passes read the merged pull request from GitHub %d times, want once: no id was recorded after the first read",
			reads)
	}
	stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	if len(stale) != 0 {
		t.Fatalf("a third pass would read %+v, want nothing: no id was recorded after the first read", stale)
	}
	if again := readHead(t, ctx, pool, "acme/gadgets", 61); again.IssueKey != nil {
		t.Fatalf("the merged head after the second pass = %v, want nobody still", again.IssueKey)
	}
}

type readRecorder struct {
	mu       sync.Mutex
	recorded []recordedRead
}

type recordedRead struct {
	read      githubreads.Read
	succeeded bool
	failure   githubreads.Failure
}

func (r *readRecorder) record(_ context.Context, read githubreads.Read, succeeded bool, failure githubreads.Failure) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recorded = append(r.recorded, recordedRead{read: read, succeeded: succeeded, failure: failure})
	return nil
}

func (r *readRecorder) take() []recordedRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := r.recorded
	r.recorded = nil
	return taken
}

const prChecksRunsRoute = "GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fpr-checks.yml/runs"

func answerGitHub(t *testing.T, fake *fakeGitHub, handlers map[string]http.HandlerFunc) {
	t.Helper()
	noRuns := func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	}
	answers := map[string]http.HandlerFunc{
		prChecksRunsRoute: noRuns,
	}
	maps.Copy(answers, handlers)
	for pattern, handler := range answers {
		fake.handle(pattern, handler)
	}
}

func leasedReconciles(t *testing.T, ctx context.Context, pool *store.Pool, reconcile *Reconcile) (pass func(), reads *readRecorder) {
	t.Helper()
	leases := deliveryTestLeases(t, pool)
	reads = &readRecorder{}
	reconcile.RecordGitHubReads(reads.record)
	due := time.Now()
	return func() {
		reconcile.leasedPass(ctx, leases, due)
		due = due.Add(ReconcileInterval)
	}, reads
}

type testPullRequestCloser func(context.Context, time.Time) error

func (close testPullRequestCloser) ClosePass(ctx context.Context, now time.Time) error {
	return close(ctx, now)
}

// If this test fails because it is brittle, delete it.
func TestAReconcilePassRunsTheCloseAfterTheHeadRefresh(t *testing.T) {
	t.Parallel()
	closeErr := errors.New("GitHub would not answer the close step")
	for _, tt := range []struct {
		name       string
		configured bool
		closeErr   error
	}{
		{"no delivery settings", false, closeErr},
		{"close fails with delivery settings", true, closeErr},
		{"close succeeds with delivery settings", true, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			previous := time.Now().Add(-time.Minute).Truncate(time.Microsecond)
			if tt.configured {
				seedDeliverySettings(t, ctx, pool)
				if err := RecordReconcileSuccess(ctx, pool, previous); err != nil {
					t.Fatalf("record the previous pass: %v", err)
				}
			}
			const number = 56
			const freshSHA = "5656565656565656565656565656565656565656"
			issue := seedHeadIssue(t, ctx, pool, number)
			seedUnreadHead(t, ctx, pool, number)
			fake := newFakeGitHub(t)
			answerGitHub(t, fake, map[string]http.HandlerFunc{
				"GET /repos/acme/widgets/pulls/56": func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, map[string]any{
						"number": number, "title": issue + ": the work", "state": "open",
						"head": map[string]any{
							"ref": "topic", "sha": freshSHA, "repo": map[string]any{"full_name": deliveryRepo},
						},
						"base": map[string]any{"ref": "main"},
					})
				},
				"GET /repos/acme/widgets/pulls/56/commits": func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, []any{})
				},
			})
			var calls []time.Time
			closer := testPullRequestCloser(func(ctx context.Context, now time.Time) error {
				calls = append(calls, now)
				head := readHead(t, ctx, pool, deliveryRepo, number)
				if head.HeadSHA != freshSHA || head.CheckedAt == nil || !head.CheckedAt.Equal(now.Truncate(time.Microsecond)) {
					t.Errorf("at ClosePass, head = %q, checked_at = %v; want %q and the pass time %v",
						head.HeadSHA, head.CheckedAt, freshSHA, now)
				}
				return tt.closeErr
			})
			reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).ClosePullRequests(closer)
			pass, reads := leasedReconciles(t, ctx, pool, reconcile)

			pass()

			if len(calls) != 1 {
				t.Fatalf("ClosePass called %d times, want once", len(calls))
			}
			wantSucceeded, wantCause := tt.closeErr == nil, ""
			if tt.closeErr != nil {
				wantCause = "close pull requests: " + tt.closeErr.Error()
			}
			got := reads.take()
			if len(got) != 1 || got[0].read != githubreads.DeliveryReconcile ||
				got[0].succeeded != wantSucceeded || got[0].failure.Cause != wantCause {
				t.Fatalf("the pass recorded %+v, want one %s attempt with succeeded = %v, cause = %q",
					got, githubreads.DeliveryReconcile, wantSucceeded, wantCause)
			}
			if !tt.configured {
				return
			}
			settings, err := GetSettings(ctx, pool)
			if err != nil {
				t.Fatalf("GetSettings after the pass: %v", err)
			}
			wantAt := previous
			if wantSucceeded {
				wantAt = calls[0].Truncate(time.Microsecond)
				if settings.LastError != nil {
					t.Errorf("last_error = %q, want none", *settings.LastError)
				}
			} else if settings.LastError == nil {
				t.Errorf("last_error is nil, want %q", wantCause)
			} else if *settings.LastError != wantCause {
				t.Errorf("last_error = %q, want %q", *settings.LastError, wantCause)
			}
			if settings.LastReconcileAt == nil || !settings.LastReconcileAt.Equal(wantAt) {
				t.Errorf("last_reconcile_at = %v, want %v", settings.LastReconcileAt, wantAt)
			}
		})
	}
}

func TestEachLeasedReconcilePassRecordsItsAttemptAtReadingGitHub(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	pass, reads := leasedReconciles(t, ctx, pool, NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()))

	pass()
	if got := reads.take(); len(got) != 0 {
		t.Fatalf("a pass with no delivery settings and no head to read recorded %+v, want nothing", got)
	}
	if mints := fake.tokenMints.Load(); mints != 0 {
		t.Fatalf("the pass with nothing to read minted %d installation tokens, want none", mints)
	}

	seedDeliverySettings(t, ctx, pool)
	fake.answerInstallation("acme/widgets", http.StatusServiceUnavailable)
	pass()
	installation := "/repos/acme/widgets/installation"
	got := reads.take()
	if len(got) != 1 || got[0].read != githubreads.DeliveryReconcile || got[0].succeeded ||
		!strings.Contains(got[0].failure.Cause, installation) || !strings.Contains(got[0].failure.Cause, "status 503") {
		t.Fatalf("the pass GitHub answered 503 recorded %+v, want one failed %s attempt whose cause is that 503", got, githubreads.DeliveryReconcile)
	}

	fake.answerInstallation("acme/widgets", 0)
	pass()
	if got := reads.take(); len(got) != 1 || got[0].read != githubreads.DeliveryReconcile || !got[0].succeeded || got[0].failure != (githubreads.Failure{}) {
		t.Fatalf("the pass GitHub answered recorded %+v, want one succeeded %s attempt with no cause", got, githubreads.DeliveryReconcile)
	}
	settings, err := GetSettings(ctx, pool)
	if err != nil || settings.LastError != nil || settings.LastReconcileAt == nil {
		t.Fatalf("the settings after the pass GitHub answered = %+v, %v; want a successful pass", settings, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestALeasedReconcilePassRecordsAReadOfGitHubItGaveUpAsFailed(t *testing.T) {
	t.Parallel()
	answer := func(status int, message string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"message":%q}`, message)
		}
	}
	for _, row := range []struct {
		name        string
		arrange     func(t *testing.T, ctx context.Context, pool *store.Pool, fake *fakeGitHub) map[string]http.HandlerFunc
		succeeded   bool
		causeHas    []string
		causeStarts string
		kind        githubreads.Kind
		after       func(t *testing.T, ctx context.Context, pool *store.Pool)
	}{{
		name: "a deploy repository the App is not installed on",
		arrange: func(_ *testing.T, _ context.Context, _ *store.Pool, fake *fakeGitHub) map[string]http.HandlerFunc {
			fake.answerInstallation("acme/widgets", http.StatusNotFound)
			return nil
		},
		causeHas: []string{"not installed", "acme/widgets"},
		kind:     githubreads.Refused,
	}, {
		name: "an installation lacking Actions read",
		arrange: func(_ *testing.T, _ context.Context, _ *store.Pool, fake *fakeGitHub) map[string]http.HandlerFunc {
			fake.permissions = map[string]string{"contents": "read", "pull_requests": "read"}
			return nil
		},
		causeHas: []string{"lacks Actions: read", "acme/widgets"},
		kind:     githubreads.Refused,
	}, {
		name: "an installation lacking Pull requests read",
		arrange: func(_ *testing.T, _ context.Context, _ *store.Pool, fake *fakeGitHub) map[string]http.HandlerFunc {
			fake.permissions = map[string]string{"contents": "read", "actions": "read"}
			return nil
		},
		causeHas: []string{"lacks Pull requests: read", "acme/widgets"},
		kind:     githubreads.Refused,
	}, {
		name: "a PR-checks workflow path GitHub answers 404 for",
		arrange: func(*testing.T, context.Context, *store.Pool, *fakeGitHub) map[string]http.HandlerFunc {
			return map[string]http.HandlerFunc{prChecksRunsRoute: answer(http.StatusNotFound, "Not Found")}
		},
		causeHas: []string{"reconcile PR-checks workflow runs", "status 404"},
		kind:     githubreads.NotFound,
	}, {
		name: "a partial pull request GitHub answers 403 with no limit",
		arrange: func(t *testing.T, ctx context.Context, pool *store.Pool, _ *fakeGitHub) map[string]http.HandlerFunc {
			merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
			if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
				Repo: "acme/widgets", Number: 7, Title: "feat: refused", URL: "https://github.com/acme/widgets/pull/7",
				Author: "octocat", CreatedAt: &merged, Partial: true,
			}); err != nil {
				t.Fatalf("seed the partial pull request: %v", err)
			}
			return map[string]http.HandlerFunc{
				"GET /repos/acme/widgets/pulls/7": answer(http.StatusForbidden, "Resource not accessible by integration"),
			}
		},
		causeHas: []string{"complete partial pull request acme/widgets #7"},
		kind:     githubreads.Refused,
	}, {
		name: "a merged partial pull request whose commit messages GitHub answers 422",
		arrange: func(t *testing.T, ctx context.Context, pool *store.Pool, _ *fakeGitHub) map[string]http.HandlerFunc {
			merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
			if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
				Repo: "acme/widgets", Number: 11, Title: "feat: commits refused", URL: "https://github.com/acme/widgets/pull/11",
				Author: "octocat", CreatedAt: &merged, Partial: true,
			}); err != nil {
				t.Fatalf("seed the partial pull request: %v", err)
			}
			return map[string]http.HandlerFunc{
				"GET /repos/acme/widgets/pulls/11": func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, map[string]any{
						"number": 11, "title": "feat: commits refused", "html_url": "https://github.com/acme/widgets/pull/11",
						"user": map[string]any{"login": "octocat"}, "labels": []any{},
						"created_at": "2024-01-01T00:00:00Z", "merged_at": "2024-01-01T01:00:00Z",
						"merge_commit_sha": "abc", "additions": 1, "deletions": 1, "body": "",
						"head": map[string]any{"ref": "feature"},
					})
				},
				"GET /repos/acme/widgets/pulls/11/commits": func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Query().Get("per_page") == "1" {
						mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "x", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}}})
						return
					}
					answer(http.StatusUnprocessableEntity, "Validation Failed")(w, r)
				},
			}
		},
		causeHas: []string{"complete partial pull request acme/widgets #11", "422"},
		kind:     githubreads.Refused,
	}, {
		name: "a pull request head whose re-read GitHub answers 422",
		arrange: func(t *testing.T, ctx context.Context, pool *store.Pool, _ *fakeGitHub) map[string]http.HandlerFunc {
			seedUnreadHead(t, ctx, pool, 8)
			return map[string]http.HandlerFunc{
				"GET /repos/acme/widgets/pulls/8": answer(http.StatusUnprocessableEntity, "Validation Failed"),
			}
		},
		causeHas: []string{"re-read the head of acme/widgets PR #8", "422"},
		kind:     githubreads.Refused,
	}, {
		name: "a pull request head whose commit messages GitHub answers 422",
		arrange: func(t *testing.T, ctx context.Context, pool *store.Pool, _ *fakeGitHub) map[string]http.HandlerFunc {
			seedProjectRepository(t, ctx, pool, deliveryProject, "Delivery", deliveryRepo)
			seedUnreadHead(t, ctx, pool, 9)
			return map[string]http.HandlerFunc{
				"GET /repos/acme/widgets/pulls/9": func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, map[string]any{
						"number": 9, "title": "Tidy the walk", "body": "", "html_url": "https://github.com/acme/widgets/pull/9",
						"state": "open", "merged": false, "updated_at": "2026-02-06T00:00:00Z",
						"head": map[string]any{
							"ref": "topic", "sha": "9999999999999999999999999999999999999999",
							"repo": map[string]any{"full_name": "acme/widgets"},
						},
						"base": map[string]any{"ref": "main"},
					})
				},
				"GET /repos/acme/widgets/pulls/9/commits": answer(http.StatusUnprocessableEntity, "Validation Failed"),
			}
		},
		causeHas: []string{"attribute the head of acme/widgets PR #9 without its commit messages", "422"},
		kind:     githubreads.Refused,
	}, {
		name: "a stored pull request whose attribution read GitHub answers 422",
		arrange: func(t *testing.T, ctx context.Context, pool *store.Pool, _ *fakeGitHub) map[string]http.HandlerFunc {
			merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
			if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
				Repo: "acme/widgets", Number: 10, Title: "feat: unread", URL: "https://github.com/acme/widgets/pull/10",
				Author: "octocat", CreatedAt: &merged, MergedAt: &merged,
			}); err != nil {
				t.Fatalf("seed the stored pull request: %v", err)
			}
			return map[string]http.HandlerFunc{
				"GET /repos/acme/widgets/pulls/10": answer(http.StatusUnprocessableEntity, "Validation Failed"),
			}
		},
		causeHas: []string{"read attribution inputs of acme/widgets PR #10", "422"},
		kind:     githubreads.Refused,
	}, {
		name: "a page GitHub answers 502 on every try",
		arrange: func(*testing.T, context.Context, *store.Pool, *fakeGitHub) map[string]http.HandlerFunc {
			return map[string]http.HandlerFunc{prChecksRunsRoute: answer(http.StatusBadGateway, "Server Error")}
		},
		causeStarts: "GET ",
		causeHas:    []string{"pr-checks.yml", "status 502"},
		kind:        githubreads.NoAnswer,
	}, {
		name: "a page GitHub answers 502 once and then reads",
		arrange: func(t *testing.T, _ context.Context, _ *store.Pool, _ *fakeGitHub) map[string]http.HandlerFunc {
			var listings atomic.Int32
			return map[string]http.HandlerFunc{
				prChecksRunsRoute: func(w http.ResponseWriter, _ *http.Request) {
					if listings.Add(1) == 1 {
						answer(http.StatusBadGateway, "Server Error")(w, nil)
						return
					}
					mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
				},
			}
		},
		succeeded: true,
		after: func(t *testing.T, ctx context.Context, pool *store.Pool) {
			if settings, err := GetSettings(ctx, pool); err != nil || settings.LastError != nil || settings.LastReconcileAt == nil {
				t.Fatalf("the settings after the pass = %+v, %v; want a successful pass: each page was read on its second try", settings, err)
			}
		},
	}, {
		name: "a pass whose only 404 is on a pull request of a deleted repository",
		arrange: func(t *testing.T, ctx context.Context, pool *store.Pool, fake *fakeGitHub) map[string]http.HandlerFunc {
			merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
			if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
				Repo: "acme/gone", Number: 13, Title: "feat: of a deleted repository", URL: "https://github.com/acme/gone/pull/13",
				Author: "octocat", CreatedAt: &merged, Partial: true,
			}); err != nil {
				t.Fatalf("seed the partial pull request: %v", err)
			}
			fake.answerInstallation("acme/gone", http.StatusNotFound)
			return nil
		},
		succeeded: true,
		after: func(t *testing.T, ctx context.Context, pool *store.Pool) {
			pr, err := ScanPullRequest(pool.QueryRow(ctx, `select `+PullRequestColumns+` from delivery_pull_requests where repo = $1 and number = $2`, "acme/gone", 13))
			if err != nil {
				t.Fatalf("read the deleted repository's pull request: %v", err)
			}
			if pr.UnfetchableAt == nil {
				t.Fatal("the deleted repository's pull request is not marked unfetchable, want it marked")
			}
		},
	}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			fake := newFakeGitHub(t)
			var handlers map[string]http.HandlerFunc
			if row.arrange != nil {
				handlers = row.arrange(t, ctx, pool, fake)
			}
			answerGitHub(t, fake, handlers)
			reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
			waits := clocktest.New(time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC))
			reconcile.clock = waits
			pass, reads := leasedReconciles(t, ctx, pool, reconcile)

			movePastPageRetries(t, waits, pass)

			got := reads.take()
			if len(got) != 1 || got[0].read != githubreads.DeliveryReconcile {
				t.Fatalf("the pass recorded %+v, want one %s attempt", got, githubreads.DeliveryReconcile)
			}
			if row.after != nil {
				row.after(t, ctx, pool)
			}
			if row.succeeded {
				if !got[0].succeeded || got[0].failure != (githubreads.Failure{}) {
					t.Fatalf("the pass recorded %+v, want succeeded with no cause", got[0])
				}
				return
			}
			if got[0].succeeded {
				t.Fatal("the pass recorded succeeded, want failed")
			}
			if !strings.HasPrefix(got[0].failure.Cause, row.causeStarts) {
				t.Fatalf("the recorded cause %q does not begin with %q", got[0].failure.Cause, row.causeStarts)
			}
			if got[0].failure.Kind != row.kind {
				t.Errorf("the failure %q is recorded as %q, want %q", got[0].failure.Cause, got[0].failure.Kind, row.kind)
			}
			for _, text := range row.causeHas {
				if !strings.Contains(got[0].failure.Cause, text) {
					t.Fatalf("the recorded cause %q does not name %q", got[0].failure.Cause, text)
				}
			}
		})
	}
}

func TestALeasedReconcilePassReadsACommitsPagePastOneMiB(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedUnreadAttribution(t, ctx, pool, 20)
	fake := newFakeGitHub(t)
	firstPage := make([]string, 100)
	for i := range firstPage {
		firstPage[i] = "feat: a long step\n\n" + strings.Repeat("x", 20_000)
	}
	firstPage[0] += "\n\nOmp-Session: ses-first"
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		"GET /repos/acme/widgets/pulls/20": storedPullRequestAnswer(t, 20),
		"GET /repos/acme/widgets/pulls/20/commits": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "1" {
				githubtest.LinkNextPage(w, r, 2)
				encodeCommitPage(t, w, firstPage)
				return
			}
			encodeCommitPage(t, w, []string{"fix: the last step\n\nOmp-Session: ses-last"})
		},
	})
	pass, reads := leasedReconciles(t, ctx, pool, NewReconcile(pool, fake.newHoldingClient(), events.NewBroker(), NewAttributor()))

	pass()

	if got := reads.take(); len(got) != 1 || got[0].read != githubreads.DeliveryReconcile || !got[0].succeeded || got[0].failure != (githubreads.Failure{}) {
		t.Fatalf("the pass recorded %+v, want one succeeded %s attempt with no cause", got, githubreads.DeliveryReconcile)
	}
	pr := readStoredPullRequest(t, ctx, pool, 20)
	if pr.Attribution == nil || !reflect.DeepEqual(pr.Sessions, []string{"ses-first", "ses-last"}) {
		t.Fatalf("#20 after the pass: inputs = %+v, sessions = %v; want its inputs stored with the trailers of both pages", pr.Attribution, pr.Sessions)
	}
}

// If this test fails because it is brittle, delete it.
func TestALeasedReconcilePassSkipsAPullRequestWhoseCommitsPageIsPastItsLimit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedUnreadAttribution(t, ctx, pool, 22)
	seedUnreadAttribution(t, ctx, pool, 23)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		"GET /repos/acme/widgets/pulls/22": storedPullRequestAnswer(t, 22),
		"GET /repos/acme/widgets/pulls/22/commits": func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, strings.Repeat("x", commitPageLimit+1))
		},
		"GET /repos/acme/widgets/pulls/23": storedPullRequestAnswer(t, 23),
		"GET /repos/acme/widgets/pulls/23/commits": func(w http.ResponseWriter, _ *http.Request) {
			encodeCommitPage(t, w, []string{"fix: a step\n\nOmp-Session: ses-23"})
		},
	})
	pass, reads := leasedReconciles(t, ctx, pool, NewReconcile(pool, fake.newHoldingClient(), events.NewBroker(), NewAttributor()))

	pass()

	got := reads.take()
	if len(got) != 1 || got[0].read != githubreads.DeliveryReconcile || got[0].succeeded {
		t.Fatalf("the pass recorded %+v, want one failed %s attempt", got, githubreads.DeliveryReconcile)
	}
	for _, text := range []string{"/repos/acme/widgets/pulls/22/commits", fmt.Sprintf("exceeds the %d-byte limit", commitPageLimit)} {
		if !strings.Contains(got[0].failure.Cause, text) {
			t.Fatalf("the recorded cause %q does not name %q", got[0].failure.Cause, text)
		}
	}
	if large := readStoredPullRequest(t, ctx, pool, 22); large.Attribution != nil {
		t.Fatalf("#22, whose page is past the limit, has inputs %+v; want them unread", large.Attribution)
	}
	if read := readStoredPullRequest(t, ctx, pool, 23); read.Attribution == nil || !reflect.DeepEqual(read.Sessions, []string{"ses-23"}) {
		t.Fatalf("#23 after the pass: inputs = %+v, sessions = %v; want its inputs stored with its trailer", read.Attribution, read.Sessions)
	}
	if settings, err := GetSettings(ctx, pool); err != nil || settings.LastError != nil || settings.LastReconcileAt == nil {
		t.Fatalf("the settings after the pass = %+v, %v; want a successful pass with no last_error: the pass skips #22, it does not stop on it", settings, err)
	}
}

func seedUnreadAttribution(t *testing.T, ctx context.Context, pool *store.Pool, number int) {
	t.Helper()
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/widgets", Number: number, Title: "feat: unread", URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
		Author: "octocat", CreatedAt: &merged, MergedAt: &merged,
	}); err != nil {
		t.Fatalf("store #%d: %v", number, err)
	}
}

func storedPullRequestAnswer(t *testing.T, number int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": number, "title": "feat: unread", "html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
			"user": map[string]any{"login": "octocat"}, "labels": []any{},
			"created_at": "2024-01-01T00:00:00Z", "merged_at": "2024-01-01T01:00:00Z",
			"merge_commit_sha": "abc", "additions": 1, "deletions": 1, "body": "",
			"head": map[string]any{"ref": "feature"},
		})
	}
}

func encodeCommitPage(t *testing.T, w http.ResponseWriter, messages []string) {
	t.Helper()
	commits := make([]map[string]any, len(messages))
	for i, message := range messages {
		commits[i] = map[string]any{"commit": map[string]any{"message": message}}
	}
	mustEncode(t, w, commits)
}

func readStoredPullRequest(t *testing.T, ctx context.Context, pool *store.Pool, number int) DeliveryPullRequest {
	t.Helper()
	pr, err := ScanPullRequest(pool.QueryRow(ctx, `select `+PullRequestColumns+` from delivery_pull_requests where repo = $1 and number = $2`, "acme/widgets", number))
	if err != nil {
		t.Fatalf("read #%d: %v", number, err)
	}
	return pr
}

func seedUnreadHead(t *testing.T, ctx context.Context, pool *store.Pool, number int) {
	t.Helper()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: "cccccccccccccccccccccccccccccccccccccccc",
		HeadRef: "topic", BaseRef: "main", State: "open",
	}); err != nil {
		t.Fatalf("store the head of #%d: %v", number, err)
	}
}

// TestThePartialRepairsRequestsOverADayOfPasses counts the requests that the repair of partial pull
// requests sends over a day of passes, one each ReconcileInterval, on each path: no partial row, a
// row GitHub answers, a row GitHub answers 404, and rows GitHub refuses all day. A refused row is
// still completed once GitHub answers it.
func TestThePartialRepairsRequestsOverADayOfPasses(t *testing.T) {
	t.Parallel()
	const number = 701
	pullRoute := fmt.Sprintf("GET /repos/acme/widgets/pulls/%d", number)
	commitsRoute := pullRoute + "/commits"
	refuse := func(status int, message string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"message":%q}`, message)
		}
	}
	commits := func(t *testing.T, refused http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Query().Get("per_page") == "1":
				mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "x", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}}})
			case refused != nil:
				refused(w, r)
			default:
				encodeCommitPage(t, w, []string{"fix ATTR-701: the work"})
			}
		}
	}
	pull := func(t *testing.T, mergedAt any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, map[string]any{
				"number": number, "title": "feat: unread", "html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
				"user": map[string]any{"login": "octocat"}, "labels": []any{},
				"created_at": "2024-01-01T00:00:00Z", "merged_at": mergedAt,
				"merge_commit_sha": "abc", "additions": 1, "deletions": 1, "body": "",
				"head": map[string]any{"ref": "feature", "repo": map[string]any{"full_name": "acme/widgets"}},
			})
		}
	}
	for _, path := range []struct {
		name              string
		partial           bool
		refusals          func(t *testing.T) map[string]http.HandlerFunc
		installation, app int
		unfetchable       bool
	}{
		{name: "no partial row"},
		{name: "a partial row GitHub answers", partial: true, installation: 3, app: 2},
		{
			name: "a partial row GitHub answers 404", partial: true, installation: 1, app: 2, unfetchable: true,
			refusals: func(*testing.T) map[string]http.HandlerFunc {
				return map[string]http.HandlerFunc{pullRoute: refuse(http.StatusNotFound, "Not Found")}
			},
		},
		{
			name: "a partial row GitHub answers 403 all day", partial: true, installation: 8, app: 2,
			refusals: func(*testing.T) map[string]http.HandlerFunc {
				return map[string]http.HandlerFunc{pullRoute: refuse(http.StatusForbidden, "Resource not accessible by integration")}
			},
		},
		{
			name: "a partial row whose commits GitHub answers 422 all day", partial: true, installation: 24, app: 2,
			refusals: func(t *testing.T) map[string]http.HandlerFunc {
				return map[string]http.HandlerFunc{commitsRoute: commits(t, refuse(http.StatusUnprocessableEntity, "Validation Failed"))}
			},
		},
		{
			name: "a partial row GitHub reports unmerged all day", partial: true, installation: 16, app: 2,
			refusals: func(t *testing.T) map[string]http.HandlerFunc {
				return map[string]http.HandlerFunc{pullRoute: pull(t, nil)}
			},
		},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedAttributionIssues(t, ctx, pool, []string{"ATTR-701"}, nil)
			if path.partial {
				merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
				if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
					Repo: "acme/widgets", Number: number, Title: "feat: unread", URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
					Author: "octocat", CreatedAt: &merged, Partial: true,
				}); err != nil {
					t.Fatalf("seed partial #%d: %v", number, err)
				}
				seedHeadRowIDs(t, ctx, pool, "acme/widgets", number, "")
			}
			var refusals map[string]http.HandlerFunc
			if path.refusals != nil {
				refusals = path.refusals(t)
			}
			var refusing atomic.Bool
			refusing.Store(refusals != nil)
			fake := newFakeGitHub(t)
			for route, answer := range map[string]http.HandlerFunc{pullRoute: pull(t, "2024-01-01T01:00:00Z"), commitsRoute: commits(t, nil)} {
				fake.handle(route, func(w http.ResponseWriter, r *http.Request) {
					if refused, ok := refusals[route]; ok && refusing.Load() {
						refused(w, r)
						return
					}
					answer(w, r)
				})
			}
			var tally partialRepairTally
			reconcile := NewReconcile(pool, newAppClient(t, githubtest.Spec{Handle: tally.count(fake.mux.ServeHTTP)}), events.NewBroker(), NewAttributor())
			start := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
			passes := clocktest.New(start)
			reconcile.clock = passes
			for range int(24 * time.Hour / ReconcileInterval) {
				if err := reconcile.reconcilePartialPullRequests(ctx); err != nil {
					t.Fatalf("a pass of the partial repair at %s: %v", passes.Now().Format(time.RFC3339), err)
				}
				passes.Advance(ReconcileInterval)
			}
			day := tally.snapshot()
			t.Logf("PARTIAL-REPAIR-REQUESTS %q over %d passes: installation %d (charged %d), App %d (charged %d)",
				path.name, int(24*time.Hour/ReconcileInterval), day.installation, day.installationCharged, day.app, day.appCharged)
			if day.installation > path.installation || day.installationCharged > path.installation || day.app > path.app || day.appCharged > path.app {
				t.Errorf("%s: a day of passes sent %d installation requests (%d charged) and %d App requests (%d charged), want at most %d and %d",
					path.name, day.installation, day.installationCharged, day.app, day.appCharged, path.installation, path.app)
			}
			if !path.partial {
				return
			}
			if row := readStoredPullRequest(t, ctx, pool, number); (row.UnfetchableAt != nil) != path.unfetchable {
				t.Fatalf("%s: after the day the row is unfetchable at %v, want unfetchable %v", path.name, row.UnfetchableAt, path.unfetchable)
			}
			if path.unfetchable {
				return
			}
			refusing.Store(false)
			passes.Set(start.Add(48 * time.Hour))
			if err := reconcile.reconcilePartialPullRequests(ctx); err != nil {
				t.Fatalf("the pass after GitHub answers: %v", err)
			}
			if row := readStoredPullRequest(t, ctx, pool, number); row.Partial || row.Attribution == nil || !reflect.DeepEqual(row.Attribution.CommitKeys, []string{"ATTR-701"}) {
				t.Fatalf("%s: once GitHub answers, the row is partial %v with inputs %+v, unfetchable at %v; want it complete with commit keys [ATTR-701]",
					path.name, row.Partial, row.Attribution, row.UnfetchableAt)
			}
		})
	}
}

type partialRepairTally struct {
	mu     sync.Mutex
	counts partialRepairCounts
}

type partialRepairCounts struct {
	installation, installationCharged, app, appCharged int
}

func (c *partialRepairTally) count(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		answered := &tallyWriter{ResponseWriter: w, status: http.StatusOK}
		next(answered, r)
		charged := 0
		if answered.status != http.StatusNotModified {
			charged = 1
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/app/") || strings.HasSuffix(r.URL.Path, "/installation") {
			c.counts.app, c.counts.appCharged = c.counts.app+1, c.counts.appCharged+charged
			return
		}
		c.counts.installation, c.counts.installationCharged = c.counts.installation+1, c.counts.installationCharged+charged
	}
}

func (c *partialRepairTally) snapshot() partialRepairCounts {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.counts
}

type tallyWriter struct {
	http.ResponseWriter
	status int
}

func (w *tallyWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

package delivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// TestReconcileCatchesAMissedPullRequest proves the plan's "a missed event appears by the next
// five-minute reconcile": a merged PR intake's NATS consumer never saw (simulating a dropped
// delivery -- no envelope is published anywhere in this test) is found and stored by reconcile's
// own merged-PR search, complete, through the same upsert intake uses.
func TestReconcileCatchesAMissedPullRequest(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)

	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		node := searchNodeJSON(50, "feat: a missed merge", "octocat", "2024-01-01T00:00:00Z", "2024-01-01T01:00:00Z")
		node["labels"] = map[string]any{"nodes": []any{map[string]any{"name": "non-task"}}}
		mustEncode(t, w, searchResponseJSON(1, []map[string]any{node}, false, ""))
	})
	fake.handle("GET /repos/acme/widgets/pulls/50", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": 50, "title": "feat: a missed merge", "html_url": "https://github.com/acme/widgets/pull/50",
			"user": map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": "non-task"}},
			"created_at": "2024-01-01T00:00:00Z", "merged_at": "2024-01-01T01:00:00Z",
			"merge_commit_sha": "deadbeef", "additions": 5, "deletions": 1, "body": "",
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/50/commits", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, []any{
			map[string]any{"commit": map[string]any{"message": "feat: a missed merge", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}},
		})
	})
	// No workflow runs in this window: the test isolates the merged-PR path.
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fdeploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	})
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fpr-checks.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	})
	client := fake.newTestClient()

	reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
	reconcile.runOnce(ctx)

	pr, err := ScanPullRequest(pool.QueryRow(ctx, `select `+PullRequestColumns+` from delivery_pull_requests where repo = $1 and number = $2`, "acme/widgets", 50))
	if err != nil {
		t.Fatalf("scan reconciled pull request: %v", err)
	}
	if pr.Title != "feat: a missed merge" || pr.Author != "octocat" {
		t.Fatalf("reconciled pull request = %+v", pr)
	}
	if pr.Partial {
		t.Error("pr.Partial = true after reconcile's own partial-completion pass, want false")
	}
	if pr.Additions == nil || *pr.Additions != 5 {
		t.Errorf("pr.Additions = %v, want 5", pr.Additions)
	}
	if pr.FirstCommitAt == nil {
		t.Error("pr.FirstCommitAt is nil, want the completing fetch to have filled it in")
	}

	got, err := GetSettings(ctx, pool)
	if err != nil || got.LastReconcileAt == nil || got.LastError != nil {
		t.Errorf("settings freshness after a healthy reconcile pass: %+v, %v", got, err)
	}
	_ = settings
}

// TestReconcileCatchesAMissedDeployRun proves the same for a deploy run intake never saw: it is
// found by the deploy workflow's run listing and upserted with its jobs, and with GitHub's
// created_at beside run_started_at, which a re-run moves past it.
func TestReconcileCatchesAMissedDeployRun(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	settings.ProductionApplyStepName = new("Run ./.github/actions/apply")
	if _, err := PutSettings(ctx, pool, settings, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("set apply step: %v", err)
	}
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fdeploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{
			"total_count": 1,
			"workflow_runs": []map[string]any{
				{
					"id": 900, "head_sha": "cafef00d", "html_url": "https://github.com/acme/widgets/actions/runs/900",
					"status": "completed", "conclusion": "success",
					"run_started_at": "2024-01-01T02:30:00Z", "created_at": "2024-01-01T02:00:00Z",
					"updated_at":    "2024-01-01T02:10:00Z",
					"head_commit":   map[string]any{"timestamp": "2024-01-01T01:55:00Z"},
					"pull_requests": []any{},
				},
			},
		})
	})
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fpr-checks.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/900/jobs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{
			"jobs": []map[string]any{
				{"name": "widgets-release / widgets-release", "started_at": "2024-01-01T02:00:00Z", "completed_at": "2024-01-01T02:10:00Z", "conclusion": "success", "steps": []map[string]any{{"name": "Run ./.github/actions/apply", "conclusion": "skipped"}}},
			},
		})
	})
	client := fake.newTestClient()

	reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
	reconcile.runOnce(ctx)

	run, err := ScanRun(pool.QueryRow(ctx, `select `+RunColumns+` from delivery_runs where repo = $1 and run_id = $2`, "acme/widgets", int64(900)))
	if err != nil {
		t.Fatalf("scan reconciled run: %v", err)
	}
	if run.Kind != DeliveryRunKindDeploy || run.Conclusion == nil || *run.Conclusion != DeliveryRunConclusionSuccess {
		t.Fatalf("reconciled run = %+v", run)
	}
	if run.CreatedAt == nil || !run.CreatedAt.Equal(time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC)) || !run.StartedAt.Equal(time.Date(2024, 1, 1, 2, 30, 0, 0, time.UTC)) {
		t.Fatalf("reconciled run created_at %v, started_at %v, want GitHub's created_at 02:00 and run_started_at 02:30", run.CreatedAt, run.StartedAt)
	}
	jobs, err := ListRunJobs(ctx, pool, "acme/widgets", 900)
	if err != nil || len(jobs) != 1 || jobs[0].Name != "widgets-release / widgets-release" {
		t.Fatalf("reconciled run jobs = %+v, %v", jobs, err)
	}
	if jobs[0].ApplyStep == nil || *jobs[0].ApplyStep != "Run ./.github/actions/apply" ||
		jobs[0].ApplyStepConclusion == nil || *jobs[0].ApplyStepConclusion != DeliveryJobConclusionSkipped {
		t.Fatalf("reconciled apply step = %+v, want the skipped configured step", jobs[0])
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
	// Contents is still granted, but Actions is missing -- a real misconfiguration shape, not a
	// transient failure.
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

// TestReconcileNeverWipesACompletePullRequestsAttribution proves blocking #2 end-to-end through
// the real reconcile path (not just store.go's upsert in isolation): a PR intake already
// completed with real session/issue attribution survives a reconcile pass that re-finds the same
// PR via its merged-PR search, which carries no session data at all.
func TestReconcileNeverWipesACompletePullRequestsAttribution(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)

	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/widgets", Number: 60, Title: "feat: already complete", URL: "https://github.com/acme/widgets/pull/60",
		Author: "octocat", CreatedAt: &merged, MergedAt: &merged, Sessions: []string{"01a1-real-session"}, Partial: false,
	}); err != nil {
		t.Fatalf("seed complete pull request: %v", err)
	}

	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		// The search re-finds the same PR, exactly as a real reconcile pass's overlap window
		// would, carrying no session data (search results never do) but a real label so
		// classification succeeds and the upsert actually runs (not short-circuited by an
		// unclassified-PR error, which would prove nothing about the upsert guard).
		node := searchNodeJSON(60, "feat: already complete", "octocat", "2024-01-01T00:00:00Z", "2024-01-01T01:00:00Z")
		node["labels"] = map[string]any{"nodes": []any{map[string]any{"name": "non-task"}}}
		mustEncode(t, w, searchResponseJSON(1, []map[string]any{node}, false, ""))
	})
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fdeploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	})
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fpr-checks.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	})
	client := fake.newTestClient()

	reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
	reconcile.runOnce(ctx)

	pr, err := ScanPullRequest(pool.QueryRow(ctx, `select `+PullRequestColumns+` from delivery_pull_requests where repo = $1 and number = $2`, "acme/widgets", 60))
	if err != nil {
		t.Fatalf("scan pull request: %v", err)
	}
	if pr.Partial {
		t.Error("pr.Partial = true after a reconcile pass that re-found an already-complete PR, want false (never regressed)")
	}
	if len(pr.Sessions) != 1 || pr.Sessions[0] != "01a1-real-session" {
		t.Fatalf("pr.Sessions = %v, want [01a1-real-session] (attribution wiped by reconcile's re-discovery)", pr.Sessions)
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
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fdeploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	})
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

// TestReconcileMarksA404PullRequestUnfetchableAndSkipsItUntilItRecovers proves S3: a partial row
// whose completing fetch answers a permanent 404 is marked unfetchable (not retried every pass
// forever), and a later successful fetch of the same pull request clears it again.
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
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fdeploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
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

	// A second pass must not retry it: ListPartialPullRequests excludes a marked row.
	reconcile.runOnce(ctx)
	if requests != 1 {
		t.Fatalf("requests after a second pass = %d, want still 1 (an unfetchable row is never retried)", requests)
	}

	// A later successful fetch of the same pull request (a live webhook retry, here simulated
	// directly through the shared upsert) clears it.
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

// TestReconcileWorkflowFailureStopsThePassFromReportingSuccess proves S1: a per-run failure (here,
// the jobs listing for a run the runs listing itself found successfully) must not be swallowed as
// a healthy pass -- last_reconcile_at must not advance past a window this pass left incompletely
// fetched.
func TestReconcileWorkflowFailureStopsThePassFromReportingSuccess(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	before, err := GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("GetSettings before reconcile: %v", err)
	}

	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fdeploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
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
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fpr-checks.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	})
	// The run listing succeeds, but its jobs listing fails: a run reconcile already knows about,
	// upserted, yet never finished.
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

// TestReconcileMarksA404RunJobsUnfetchableAndSkipsItUntilItRecovers proves Deep's finding: unlike
// TestReconcileWorkflowFailureStopsThePassFromReportingSuccess's transient 500 (which must keep
// failing the pass), a run whose jobs listing answers a permanent 404 must not fail the pass at
// all -- it is marked unfetchable instead, the same treatment S3 gives a permanently 404ing pull
// request -- and a later pass must not even re-call the jobs endpoint for it. reconcileRun itself
// never retries a run it has marked unfetchable (there is no "the window reopened" signal to
// retry on, unlike a partial pull request's own completing fetch); what clears the mark is an
// independent successful write of its jobs -- here, standing in for intake.go's own live-webhook
// UpsertRunJobs call, which already runs through the same shared upsert.
func TestReconcileMarksA404RunJobsUnfetchableAndSkipsItUntilItRecovers(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)

	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fdeploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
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
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fpr-checks.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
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
	unfetchable, err := RunJobsUnfetchable(ctx, pool, "acme/widgets", 901)
	if err != nil {
		t.Fatalf("RunJobsUnfetchable after first pass: %v", err)
	}
	if !unfetchable {
		t.Fatal("RunJobsUnfetchable = false after a permanent 404, want true")
	}

	// A second pass must skip the jobs listing entirely: the run is already marked unfetchable.
	reconcile.runOnce(ctx)
	if jobsCalls.Load() != 1 {
		t.Fatalf("jobs endpoint called %d times after a second pass, want still 1 (skipped once marked unfetchable)", jobsCalls.Load())
	}

	// An independent successful write of this run's jobs (a live webhook retry's own
	// UpsertRunJobs call, intake.go's own write path) clears the mark.
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 901, nil, []DeliveryRunJob{
		{Repo: "acme/widgets", RunID: 901, Name: "build", StartedAt: ptrTime("2024-01-01T02:00:00Z"), CompletedAt: ptrTime("2024-01-01T02:05:00Z")},
	}, true); err != nil {
		t.Fatalf("UpsertRunJobs (simulating a live webhook retry): %v", err)
	}
	unfetchable, err = RunJobsUnfetchable(ctx, pool, "acme/widgets", 901)
	if err != nil {
		t.Fatalf("RunJobsUnfetchable after recovery: %v", err)
	}
	if unfetchable {
		t.Fatal("RunJobsUnfetchable = true after a successful UpsertRunJobs, want false")
	}
	jobs, err := ListRunJobs(ctx, pool, "acme/widgets", 901)
	if err != nil {
		t.Fatalf("ListRunJobs after recovery: %v", err)
	}
	if len(jobs) != 1 || jobs[0].Name != "build" {
		t.Fatalf("jobs = %+v, want one job named build once the listing recovers", jobs)
	}
}

// TestReconcilePartialPullRequestsStopsOnRateLimitInsteadOfRetryingAtFullConcurrency proves the
// errgroup.WithContext + SetLimit(8) rate-limit stop end to end: among several partial rows, the
// one answering a 403 secondary-rate-limit response must stop every further completion from
// starting (never more than the ones already in flight when it happened), and the pass must be
// reported failed, not successful.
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
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fdeploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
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

// TestReconcileWorkflowStopsAtTheFirstRateLimitAndCapsLastError proves the per-run rate-limit
// stop end to end: among three completed runs in one window, the second's jobs listing
// answering a rate limit must stop the third's jobs listing from ever being requested (the
// un-fixed loop would send every remaining run's request after the first limit), the returned
// error must still satisfy errors.As for a *githubapp.RateLimitError (not stringified away into
// the per-run aggregate), and fail()'s own maxLastErrorLength bound still caps what reaches
// delivery_settings.last_error. Removing reconcileWorkflow's unconditional per-run stop on a
// rate limit (reverting to "log and keep going") makes this red: the third run's jobs endpoint
// would be called, defeating the "no further GitHub request" assertion below.
func TestReconcileWorkflowStopsAtTheFirstRateLimitAndCapsLastError(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fdeploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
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
	err := reconcile.reconcileWorkflow(ctx, "acme", "widgets", "acme/widgets", ".github/workflows/deploy.yml", DeliveryRunKindDeploy, Production{}, until)
	if err == nil {
		t.Fatal("reconcileWorkflow: err = nil, want the second run's rate limit to fail the pass")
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

// The head pass keeps a `before_merge` result's answer honest, and it reads no delivery
// setting: the stored heads, the issues and the App are all it needs. A Dispatch whose
// delivery is not configured still has pull requests, checks and results, so a pass there
// must still read a row an event left unread and move the head a push moved — otherwise every
// result recorded at the head before it stands at no basis for good. Driven through runOnce,
// the entry point that reads the settings. reconcilePullRequestHeads never sees them, so
// calling it would prove nothing. The population steps, which are the settings' own, must stay
// idle in the same pass.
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

	// The row as a write that carried no read of GitHub leaves it: at the head it held, and unread.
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

	// The population is the settings' own: with none, the pass moved none of it.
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

// A merged pull request whose stored row credits nobody is attributed by the next pass, whatever
// the row's own history: the issue's requirement is that a wrongly attributed row is corrected by
// the next pass (dispatch://INFRA-1240/spec#b-r3), and the rule that credits it has just changed,
// so what an earlier pass concluded about a row is no answer for this one. The population is
// every pull request merged before this change whose title or body named another repository's
// issue first: the merge envelope read GitHub in full, which stamps the row read
// (recordPullRequestHead), and the old rule credited nobody, so the row is merged, unattributed
// and stamped. ListStalePullRequestHeads takes a merged row credited to nobody only until the
// rule this build judges by has judged it (AttributionRuleVersion), so a row an older rule
// judged is offered once more; nothing else ever revisits a merged row, and a recorded result
// reads through only for a commit no head Dispatch knows — so without this the row keeps no
// issue for good and every `before_merge` result at that head stands at no basis for ever,
// which is the defect this issue exists to fix (its own witness, example-org/deployment#2131
// for INFRA-1219, merged at 2026-11-05T01:09:12Z with head 0018f0a1af2f, is such a row).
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
	// The rule that judged it: no writer stamps a rule that is not this build's, so the row an
	// older rule left is written and then stamped with that rule's number.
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

// The other half of that repair: the re-judging is bounded, so the pass that corrects a merged
// row does not go on reading it for ever. attribution_rule records the rule that judged a row
// (AttributionRuleVersion), the merged arm offers a row to each rule once, and the refresh
// stamps the rule as it writes the attribution — so the pass above reads the pull request from
// GitHub exactly once, and the pass after it has no business with the row. Without that bound
// every merged pull request credited to nobody would cost three GitHub calls every five
// minutes, for ever, which is the shape the architect refused.
//
// The pull request here is titled after the other repository's issue alone, so this rule credits
// it to nobody as the rule before it did. That is what makes the read count pin the rule bound
// and not the arm's `issue_key is null`: a row this pass credited would leave the arm on its
// issue alone, while this row stays in every way the arm reads but the rule it is stamped with.
func TestReconcileReadsAMergedHeadItReJudgedOnlyOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	foreign := seedHeadIssue(t, ctx, pool, 61)
	// acme/gadgets is the default of a project of its own, as in the test above: what makes the
	// title's issue foreign is that it resolves to acme/widgets, not that no project has the pull
	// request's own repository as its default.
	seedProjectRepository(t, ctx, pool, "GDGT", "Gadgets", gadgetsRepo)
	const sha = "6161616161616161616161616161616161616161"
	title := foreign + ": the other repository's issue, and no issue of this one"

	var pullReads atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/gadgets/pulls/61", func(w http.ResponseWriter, _ *http.Request) {
		pullReads.Add(1)
		mustEncode(t, w, map[string]any{
			"number": 61, "title": title, "body": "", "html_url": "https://github.com/acme/gadgets/pull/61",
			"state": "closed", "merged": true, "updated_at": "2026-02-07T00:00:00Z",
			"head": map[string]any{
				"ref": "topic", "sha": sha,
				"repo": map[string]any{"full_name": "acme/gadgets"},
			},
			"base": map[string]any{"ref": "main"},
		})
	})
	fake.handle("GET /repos/acme/gadgets/pulls/61/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, headCommitJSON(sha))
	})

	// A row stored before this build: merged, credited to nobody, stamped read, and judged by
	// the rule that took the first candidate outright, which attribution_rule numbers 0. No
	// writer stamps that rule, so the row is written and then stamped with it.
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
	if head.attributionRule != AttributionRuleVersion {
		t.Fatalf("the merged head's attribution_rule after the first pass = %d, want %d: the read stamps the rule that judged it",
			head.attributionRule, AttributionRuleVersion)
	}

	reconcile.runOnce(ctx)
	if reads := pullReads.Load(); reads != 1 {
		t.Fatalf("the two passes read the merged pull request from GitHub %d times, want once: the rule that judged the row is the current one now",
			reads)
	}
	stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	if len(stale) != 0 {
		t.Fatalf("a third pass would read %+v, want nothing: this rule has judged every merged row", stale)
	}
	if again := readHead(t, ctx, pool, "acme/gadgets", 61); again.IssueKey != nil {
		t.Fatalf("the merged head after the second pass = %v, want nobody still", again.IssueKey)
	}
}

// readRecorder is a githubreads.Recorder that keeps each attempt it is handed, in the order the
// passes recorded them, so a test reads what a pass gave GET /healthz to answer.
type readRecorder struct {
	mu       sync.Mutex
	recorded []recordedRead
}

// recordedRead is one attempt a readRecorder was handed.
type recordedRead struct {
	read      githubreads.Read
	succeeded bool
	cause     string
}

func (r *readRecorder) record(_ context.Context, read githubreads.Read, succeeded bool, cause string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recorded = append(r.recorded, recordedRead{read: read, succeeded: succeeded, cause: cause})
	return nil
}

// take answers the attempts recorded since the last take, and forgets them.
func (r *readRecorder) take() []recordedRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := r.recorded
	r.recorded = nil
	return taken
}

// The routes of the run listings of seedDeliverySettings' two workflows.
const (
	deployRunsRoute   = "GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fdeploy.yml/runs"
	prChecksRunsRoute = "GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fpr-checks.yml/runs"
)

// answerGitHub installs handlers on fake, and on every route handlers does not name GitHub having
// nothing new for a reconcile pass: an empty merged-PR search, and no run of either workflow.
func answerGitHub(t *testing.T, fake *fakeGitHub, handlers map[string]http.HandlerFunc) {
	t.Helper()
	noRuns := func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	}
	answers := map[string]http.HandlerFunc{
		"POST /graphql": func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
		},
		deployRunsRoute:   noRuns,
		prChecksRunsRoute: noRuns,
	}
	maps.Copy(answers, handlers)
	for pattern, handler := range answers {
		fake.handle(pattern, handler)
	}
}

// leasedReconciles answers the pass the reconcile's loop runs under its lease (leasedPass), each
// call due one ReconcileInterval after the one before so the lease's record of the last period
// served never skips it, and the recorder reconcile records each pass's attempt at reading GitHub
// into.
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
				// The title names the issue, but a commit trailer would outrank it, so the refresh
				// reads the commit messages first. Its one commit names no issue, which leaves the
				// title to decide.
				"GET /repos/acme/widgets/pulls/56/commits": func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, headCommitJSON(freshSHA))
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
				got[0].succeeded != wantSucceeded || got[0].cause != wantCause {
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

// Each leased reconcile pass records its attempt at reading GitHub, which GET /healthz answers: a
// pass with no delivery settings and no pull request head to read asks GitHub nothing and records
// nothing; a pass whose first request GitHub answered 503 -- the permission check's installation
// lookup -- records failed, with that answer as its cause; and the next pass, which GitHub
// answered, records succeeded.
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
		!strings.Contains(got[0].cause, installation) || !strings.Contains(got[0].cause, "status 503") {
		t.Fatalf("the pass GitHub answered 503 recorded %+v, want one failed %s attempt whose cause is that 503", got, githubreads.DeliveryReconcile)
	}

	fake.answerInstallation("acme/widgets", 0)
	pass()
	if got := reads.take(); len(got) != 1 || got[0].read != githubreads.DeliveryReconcile || !got[0].succeeded || got[0].cause != "" {
		t.Fatalf("the pass GitHub answered recorded %+v, want one succeeded %s attempt with no cause", got, githubreads.DeliveryReconcile)
	}
	settings, err := GetSettings(ctx, pool)
	if err != nil || settings.LastError != nil || settings.LastReconcileAt == nil {
		t.Fatalf("the settings after the pass GitHub answered = %+v, %v; want a successful pass", settings, err)
	}
}

// A leased reconcile pass records failed when it gives up part of its read of GitHub on an answer
// the client leaves to it and notes nothing of -- a 404, a 422, a 403 that carries no limit, a
// permission the installation lacks, a GraphQL answer that carries errors -- so in those rows
// only the pass's own note can make the record say so, and its cause names what the pass gave
// up. Two rows are failures the client notes in a held scope (githubreads.Hold) that the page
// read keeps: a search a recorded GraphQL limit holds, and a page GitHub answers 502 on every
// try; in each the cause is the client's, which reaches the attempt before the pass's own note.
// A page GitHub answers 502 once and then reads is a page read, whose dropped note is no failure,
// and a pull request of a deleted repository is an answer the pass takes as data, marking it
// unfetchable: each records succeeded. Each row's pass reads its moment from a fake clock of its
// own (Reconcile.clock) and waits on it between a page's tries; the row moves the fake past each
// wait once the pass has armed it (movePastPageRetries), so the rows run beside each other and
// beside the package's other tests.
func TestALeasedReconcilePassRecordsAReadOfGitHubItGaveUpAsFailed(t *testing.T) {
	t.Parallel()
	answer := func(status int, message string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"message":%q}`, message)
		}
	}
	for _, row := range []struct {
		name string
		// arrange seeds the database and sets the stand-in's answers before the pass, and answers
		// the routes it answers in place of GitHub having nothing new (answerGitHub).
		arrange func(t *testing.T, ctx context.Context, pool *store.Pool, fake *fakeGitHub) map[string]http.HandlerFunc
		// graphQLLimited records a limit on GitHub's GraphQL budget in the limits the client obeys.
		graphQLLimited bool
		succeeded      bool
		// causeHas is what the cause of a failed attempt must name, and causeStarts what it must
		// begin with, for a row whose first failure is the client's own note.
		causeHas    []string
		causeStarts string
		// after checks what the pass left behind.
		after func(t *testing.T, ctx context.Context, pool *store.Pool)
	}{{
		name: "a deploy repository the App is not installed on",
		arrange: func(_ *testing.T, _ context.Context, _ *store.Pool, fake *fakeGitHub) map[string]http.HandlerFunc {
			fake.answerInstallation("acme/widgets", http.StatusNotFound)
			return nil
		},
		causeHas: []string{"not installed", "acme/widgets"},
	}, {
		name: "an installation lacking Actions read",
		arrange: func(_ *testing.T, _ context.Context, _ *store.Pool, fake *fakeGitHub) map[string]http.HandlerFunc {
			fake.permissions = map[string]string{"contents": "read", "pull_requests": "read"}
			return nil
		},
		causeHas: []string{"lacks Actions: read", "acme/widgets"},
	}, {
		name: "an installation lacking Pull requests read",
		arrange: func(_ *testing.T, _ context.Context, _ *store.Pool, fake *fakeGitHub) map[string]http.HandlerFunc {
			fake.permissions = map[string]string{"contents": "read", "actions": "read"}
			return nil
		},
		causeHas: []string{"lacks Pull requests: read", "acme/widgets"},
	}, {
		name: "a deploy workflow path GitHub answers 404 for",
		arrange: func(*testing.T, context.Context, *store.Pool, *fakeGitHub) map[string]http.HandlerFunc {
			return map[string]http.HandlerFunc{deployRunsRoute: answer(http.StatusNotFound, "Not Found")}
		},
		causeHas: []string{"reconcile deploy workflow runs", "status 404"},
	}, {
		name: "a merged pull request search whose GraphQL answer carries errors",
		arrange: func(t *testing.T, _ context.Context, _ *store.Pool, _ *fakeGitHub) map[string]http.HandlerFunc {
			return map[string]http.HandlerFunc{"POST /graphql": func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, map[string]any{"data": nil, "errors": []any{
					map[string]any{"message": "Something went wrong while executing your query."},
				}})
			}}
		},
		causeHas: []string{"reconcile merged pull requests", "Something went wrong"},
	}, {
		name:           "a merged pull request search a recorded GraphQL limit holds",
		graphQLLimited: true,
		causeStarts:    "GitHub rate limit on " + githubapp.GraphQLScope,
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
				// The completing fetch reads the first commit; the completion's read of the
				// commit messages is refused.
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
	}, {
		name: "a pull request head whose re-read GitHub answers 422",
		arrange: func(t *testing.T, ctx context.Context, pool *store.Pool, _ *fakeGitHub) map[string]http.HandlerFunc {
			seedUnreadHead(t, ctx, pool, 8)
			return map[string]http.HandlerFunc{
				"GET /repos/acme/widgets/pulls/8": answer(http.StatusUnprocessableEntity, "Validation Failed"),
			}
		},
		causeHas: []string{"re-read the head of acme/widgets PR #8", "422"},
	}, {
		name: "a pull request head whose commit messages GitHub answers 422",
		arrange: func(t *testing.T, ctx context.Context, pool *store.Pool, _ *fakeGitHub) map[string]http.HandlerFunc {
			seedUnreadHead(t, ctx, pool, 9)
			return map[string]http.HandlerFunc{
				// Neither the title nor the branch names an issue, and the head is this
				// repository's own, so the attribution reads the commit messages.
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
	}, {
		name: "a stored pull request whose attribution read GitHub answers 422",
		arrange: func(t *testing.T, ctx context.Context, pool *store.Pool, _ *fakeGitHub) map[string]http.HandlerFunc {
			merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
			// Complete, and stored before its attribution inputs were read.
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
	}, {
		name: "a page GitHub answers 502 on every try",
		arrange: func(*testing.T, context.Context, *store.Pool, *fakeGitHub) map[string]http.HandlerFunc {
			return map[string]http.HandlerFunc{deployRunsRoute: answer(http.StatusBadGateway, "Server Error")}
		},
		causeStarts: "GET ",
		causeHas:    []string{"deploy.yml", "status 502"},
	}, {
		name: "a page GitHub answers 502 once and then reads",
		arrange: func(t *testing.T, _ context.Context, _ *store.Pool, _ *fakeGitHub) map[string]http.HandlerFunc {
			// The merged-PR search's first query and the deploy runs listing's first page, one
			// page of each reader (queryGitHubPage and readGitHubPage).
			var queries, listings atomic.Int32
			return map[string]http.HandlerFunc{
				"POST /graphql": func(w http.ResponseWriter, _ *http.Request) {
					if queries.Add(1) == 1 {
						answer(http.StatusBadGateway, "Server Error")(w, nil)
						return
					}
					mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
				},
				deployRunsRoute: func(w http.ResponseWriter, _ *http.Request) {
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
			// GitHub answers the installation lookup of a deleted repository 404.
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
			var options []githubapp.Option
			if row.graphQLLimited {
				limits := ratelimit.New(pool)
				if _, err := limits.Record(ctx, githubapp.GraphQLScope, time.Hour, githubrate.CausePrimaryLimit); err != nil {
					t.Fatalf("record a limit on GitHub's GraphQL budget: %v", err)
				}
				options = append(options, githubapp.WithLimits(limits))
			}
			reconcile := NewReconcile(pool, fake.newTestClient(options...), events.NewBroker(), NewAttributor())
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
				if !got[0].succeeded || got[0].cause != "" {
					t.Fatalf("the pass recorded %+v, want succeeded with no cause", got[0])
				}
				return
			}
			if got[0].succeeded {
				t.Fatal("the pass recorded succeeded, want failed")
			}
			if !strings.HasPrefix(got[0].cause, row.causeStarts) {
				t.Fatalf("the recorded cause %q does not begin with %q", got[0].cause, row.causeStarts)
			}
			for _, text := range row.causeHas {
				if !strings.Contains(got[0].cause, text) {
					t.Fatalf("the recorded cause %q does not name %q", got[0].cause, text)
				}
			}
		})
	}
}

// A leased reconcile pass reads a stored pull request whose first page of commits is past
// githubapp's generic 1 MiB response limit -- 100 commits of 20,000-character messages, about
// 2 MB -- and records succeeded: the pull request's attribution inputs are stored with the
// session trailers of both pages. Its client ends each call at the test's give-up
// (newHoldingClient): under -race the page takes seconds to read, and on a loaded machine its read
// can pass the client's own 20 s.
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

	if got := reads.take(); len(got) != 1 || got[0].read != githubreads.DeliveryReconcile || !got[0].succeeded || got[0].cause != "" {
		t.Fatalf("the pass recorded %+v, want one succeeded %s attempt with no cause", got, githubreads.DeliveryReconcile)
	}
	pr := readStoredPullRequest(t, ctx, pool, 20)
	if pr.Attribution == nil || !reflect.DeepEqual(pr.Sessions, []string{"ses-first", "ses-last"}) {
		t.Fatalf("#20 after the pass: inputs = %+v, sessions = %v; want its inputs stored with the trailers of both pages", pr.Attribution, pr.Sessions)
	}
}

// A leased reconcile pass gives up a stored pull request whose page of commits is past
// commitPageLimit and reads the next one: its attempt records failed, with the client's
// *ResponseTooLargeError for that page as its cause, it stores the inputs of the other pull
// request, and it leaves the large one's unread for a later pass. The pass itself succeeds, with
// no last_error: a pass that stopped on the large pull request, in place of skipping it, would
// record that failure there (recordRead). Its client ends each call at the test's give-up
// (newHoldingClient): at the client's own 20 s, a read of the 16 MiB page that a loaded machine
// slows past that bound records context.DeadlineExceeded as the cause, not the limit.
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
		if !strings.Contains(got[0].cause, text) {
			t.Fatalf("the recorded cause %q does not name %q", got[0].cause, text)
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

// seedUnreadAttribution stores acme/widgets' merged pull request number complete, before its
// attribution inputs were read, so the next pass's backfill reads them
// (ListUnreadAttributionPullRequests).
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

// storedPullRequestAnswer is GitHub's answer for seedUnreadAttribution's pull request number:
// neither its title, its body nor its branch names an issue.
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

// encodeCommitPage answers one page of a pull request's commits, one commit for each message.
func encodeCommitPage(t *testing.T, w http.ResponseWriter, messages []string) {
	t.Helper()
	commits := make([]map[string]any, len(messages))
	for i, message := range messages {
		commits[i] = map[string]any{"commit": map[string]any{"message": message}}
	}
	mustEncode(t, w, commits)
}

// readStoredPullRequest reads acme/widgets' stored pull request number.
func readStoredPullRequest(t *testing.T, ctx context.Context, pool *store.Pool, number int) DeliveryPullRequest {
	t.Helper()
	pr, err := ScanPullRequest(pool.QueryRow(ctx, `select `+PullRequestColumns+` from delivery_pull_requests where repo = $1 and number = $2`, "acme/widgets", number))
	if err != nil {
		t.Fatalf("read #%d: %v", number, err)
	}
	return pr
}

// seedUnreadHead stores the head of acme/widgets' open pull request number, which no read of
// GitHub has reached, so the next pass re-reads it first (ListStalePullRequestHeads).
func seedUnreadHead(t *testing.T, ctx context.Context, pool *store.Pool, number int) {
	t.Helper()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: "cccccccccccccccccccccccccccccccccccccccc",
		HeadRef: "topic", BaseRef: "main", State: "open",
	}); err != nil {
		t.Fatalf("store the head of #%d: %v", number, err)
	}
}

// sizedPageBytes is the bytes of each of the 28 pages of GitHub's comparison of
// cybermonklabs/legion#10241's history at per_page=250 (6,829 commits, compare/059bc752...9a92c717).
// Page 1 is GitHub's, 1,347,317 bytes. The pages after it are not measured: they repeat the bytes of
// the 17 pages GitHub answered for the same pull request's comparison c2d56297...e96f11bd of 4,205
// commits, its pages 2 to 16 and then 2 to 12, and end with its last page.
var sizedPageBytes = []int{1_347_317,
	1_074_200, 1_016_186, 1_014_315, 988_774, 1_134_695, 1_285_277, 1_236_990, 1_202_839, 1_267_823, 1_234_857, 1_195_343, 1_218_847, 1_271_283, 965_022, 732_960,
	1_074_200, 1_016_186, 1_014_315, 988_774, 1_134_695, 1_285_277, 1_236_990, 1_202_839, 1_267_823, 1_234_857, 1_195_343,
	359_029}

// sizedHistory is the sized case served as pull request number of acme/widgets, merged: 6,829
// commits, whose links, cited issue, branch, body and commits name no issue, the first of them
// naming a session, with the comparison's pages each as long as GitHub's measured
// (sizedPageBytes) and 250 to a page, unless pageSize says fewer.
func sizedHistory(number, pageSize int) *servedHistory {
	return &servedHistory{repo: "acme/widgets", number: number, merged: true, base: strings.Repeat("0", 40),
		title: "feat: a long history", branch: "topic", pageSize: pageSize, pageBytes: sizedPageBytes,
		history: historyOfLength(number, 6829, func(i int) string {
			if i == 0 {
				return "the first step\n\nOmp-Session: ses-oldest"
			}
			return fmt.Sprintf("step %d", i)
		})}
}

// TestOneReconcilePassCompletesASizedHistory: one reconcile pass over the sized case
// (sizedHistory), whose head row no read has reached and whose delivery row's attribution inputs
// no read has reached, refreshes the head row complete in the head pass (reconcilePullRequestHeads)
// and completes the delivery row's inputs in the backfill within attributionBackfillCalls. Both
// read the whole history, so the delivery row stores the session only the oldest commit names,
// which GitHub's cut list leaves out. Cold, with no memo of whole histories, the backfill's read
// costs 32 calls: the pull request, the commit list's 3 pages and the comparison's 28. Warm, the
// head pass's read fills the process's memo (CommitHistories), and the backfill's read costs the
// one call of its read of the pull request, whose base and head the memo answers the history at.
func TestOneReconcilePassCompletesASizedHistory(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		attributor func() *Attributor
		backfill   map[string]int
	}{
		{"cold", NewAttributor, map[string]int{"pull": 1, "list": 3, "compare": 28}},
		{"warm", func() *Attributor { return NewAttributor().WithCommitHistories(NewCommitHistories()) }, map[string]int{"pull": 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			const number = 10241
			fake := newFakeGitHub(t)
			fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
				mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
			})
			noRuns(t, fake)
			var mu sync.Mutex
			var served []string
			h := sizedHistory(number, 0)
			h.fail = func(_ http.ResponseWriter, _ *http.Request, what string, _ int) bool {
				mu.Lock()
				defer mu.Unlock()
				served = append(served, what)
				return false
			}
			serveHistory(t, fake, h)
			if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
				Repo: "acme/widgets", Number: number, HeadSHA: h.headSHA(), HeadRef: "topic", BaseRef: "main", State: "open",
			}); err != nil {
				t.Fatalf("store the head of #%d: %v", number, err)
			}
			seedUnreadAttribution(t, ctx, pool, number)

			NewReconcile(pool, fake.newTestClient(), events.NewBroker(), row.attributor()).runOnce(ctx)

			var complete bool
			var checked *time.Time
			if err := pool.QueryRow(ctx, `select attribution_complete, checked_at from pull_request_heads where repo = 'acme/widgets' and number = $1`,
				number).Scan(&complete, &checked); err != nil {
				t.Fatalf("read the head of #%d: %v", number, err)
			}
			if !complete || checked == nil {
				t.Errorf("the head of #%d after the pass is complete = %t and read at %v; want complete and read", number, complete, checked)
			}
			if read := readStoredPullRequest(t, ctx, pool, number); read.Attribution == nil || read.Attribution.HeadRepo == nil || !reflect.DeepEqual(read.Sessions, []string{"ses-oldest"}) {
				t.Errorf("#%d after the pass holds inputs %+v and sessions %v; want its inputs read and the session of its oldest commit", number, read.Attribution, read.Sessions)
			}
			mu.Lock()
			defer mu.Unlock()
			// The backfill's read begins at the second read of the pull request: the head pass's refresh
			// reads it first, and its history read takes that read's count, base and head.
			backfill := -1
			for i, what := range served {
				if what == "pull" && i > 0 {
					backfill = i
					break
				}
			}
			if backfill < 0 {
				t.Fatalf("the pass served %v; want a read of the pull request by the head pass and one by the backfill", served)
			}
			count := func(calls []string) map[string]int {
				counted := map[string]int{}
				for _, what := range calls {
					counted[what]++
				}
				return counted
			}
			if got, want := count(served[:backfill]), (map[string]int{"pull": 1, "list": 3, "compare": 28}); !maps.Equal(got, want) {
				t.Errorf("the head pass made %v calls of the history, want %v", got, want)
			}
			if got := count(served[backfill:]); !maps.Equal(got, row.backfill) || len(served[backfill:]) > attributionBackfillCalls {
				t.Errorf("the backfill made %v calls of the history, want %v, within its %d", got, row.backfill, attributionBackfillCalls)
			}
		})
	}
}

// TestABackfillRowTheBudgetCannotCoverStopsUnread: a delivery row whose history's comparison
// GitHub serves 30 commits a page, 228 pages for 6,829 commits, needs more pages after page 1 than
// the pass's budget has left past the first step of its reservation. The second step is refused at
// once, so the read stops after page 1, the pull request and the list's 3 pages, and the row stays
// unread and is not backed off: the next pass lists it again.
func TestABackfillRowTheBudgetCannotCoverStopsUnread(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const number = 4206
	fake := newFakeGitHub(t)
	calls := serveHistory(t, fake, sizedHistory(number, 30))
	seedUnreadAttribution(t, ctx, pool, number)
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	if err := reconcile.reconcileAttributionInputs(ctx); err != nil {
		t.Fatalf("read the unread attribution inputs: %v", err)
	}
	if got := [3]int32{calls.pull.Load(), calls.list.Load(), calls.compare.Load()}; got != [3]int32{1, 3, 1} {
		t.Fatalf("the backfill read the pull request %d times, %d list pages and %d comparison pages; want 1, 3 and 1", got[0], got[1], got[2])
	}
	if read := readStoredPullRequest(t, ctx, pool, number); read.Attribution != nil {
		t.Fatalf("#%d holds inputs %+v after a read its budget stopped; want none", number, read.Attribution)
	}
	unread, err := ListUnreadAttributionPullRequests(ctx, pool, attributionBackfillRows)
	if err != nil {
		t.Fatalf("list the unread rows: %v", err)
	}
	if !slices.ContainsFunc(unread, func(pr DeliveryPullRequest) bool { return pr.Number == number }) {
		t.Fatalf("the next pass lists %v; want #%d, which its budget stopped and no answer of GitHub backs off", unread, number)
	}
}

// TestABackfillRowWhoseWholeHistoryIsRefusedForGoodBacksOff: a delivery row whose whole history
// read GitHub refuses for good, a merged pull request whose comparison counts other than the pull
// request or one past maxHistoryCommits, stores nothing, backs off as a gone row does
// (attributionGoneBackOff), and is not listed at the next pass, which reads nothing of it.
func TestABackfillRowWhoseWholeHistoryIsRefusedForGoodBacksOff(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		number int
		total  int
	}{
		{name: "a comparison that counts otherwise", number: 4207, total: 6828},
		{name: "a comparison past maxHistoryCommits", number: 4208, total: maxHistoryCommits + 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			fake := newFakeGitHub(t)
			h := sizedHistory(row.number, 0)
			h.total = &row.total
			calls := serveHistory(t, fake, h)
			seedUnreadAttribution(t, ctx, pool, row.number)
			reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
			if err := reconcile.reconcileAttributionInputs(ctx); err != nil {
				t.Fatalf("read the unread attribution inputs: %v", err)
			}
			if got := calls.compare.Load(); got != 1 {
				t.Fatalf("the backfill read %d pages of the comparison, want 1: the read stops after page 1", got)
			}
			read := readStoredPullRequest(t, ctx, pool, row.number)
			var retryAfter *time.Time
			if err := pool.QueryRow(ctx, `select attribution_retry_after from delivery_pull_requests where repo = 'acme/widgets' and number = $1`,
				row.number).Scan(&retryAfter); err != nil {
				t.Fatalf("read #%d's back-off: %v", row.number, err)
			}
			if read.Attribution != nil || retryAfter == nil || !retryAfter.After(time.Now()) {
				t.Fatalf("#%d after a read GitHub refuses for good holds inputs %+v and retries at %v; want none stored and a retry to come", row.number, read.Attribution, retryAfter)
			}
			before := calls.total()
			if err := reconcile.reconcileAttributionInputs(ctx); err != nil {
				t.Fatalf("read the unread attribution inputs again: %v", err)
			}
			if got := calls.total(); got != before {
				t.Fatalf("the next pass made %d calls for #%d, want none while it backs off", got-before, row.number)
			}
		})
	}
}

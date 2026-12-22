package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const deployListing = "GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fdeploy.yml/runs"

func refuseDeliveryRead(t *testing.T, name string) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("reconcile made a %s request: %s %s", name, r.Method, r.URL)
		http.Error(w, "unexpected read", http.StatusBadRequest)
	}
}

func TestAPassMakesNoMergedPullRequestSearch(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		"POST /graphql":      refuseDeliveryRead(t, "merged pull request search"),
		"GET /search/issues": refuseDeliveryRead(t, "merged pull request REST search"),
	})
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
	settings, err := GetSettings(ctx, pool)
	if err != nil || settings.LastReconcileAt == nil || settings.LastError != nil {
		t.Fatalf("pass did not complete successfully: %+v, %v", settings, err)
	}
}

func TestAPassListsNoDeployRuns(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		deployListing: refuseDeliveryRead(t, "deploy run listing"),
	})
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
	settings, err := GetSettings(ctx, pool)
	if err != nil || settings.LastReconcileAt == nil || settings.LastError != nil {
		t.Fatalf("pass did not complete successfully: %+v, %v", settings, err)
	}
}

func answerCutMergedPull(t *testing.T, fake *fakeGitHub, number int, merged string) {
	t.Helper()
	fake.handle(fmt.Sprintf("GET /repos/acme/widgets/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": number, "title": "feat: a widget", "html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
			"user": map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": "non-task"}},
			"state": "closed", "merged": true, "created_at": "2024-01-01T00:00:00Z", "updated_at": merged, "merged_at": merged,
		})
	})
	fake.handle(fmt.Sprintf("GET /repos/acme/widgets/pulls/%d/commits", number), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{"commit": map[string]any{
			"message": "feat: a widget", "author": map[string]any{"date": "2024-01-01T00:00:00Z"},
		}}})
	})
}

func TestAnAcceptedMergeSurvivesTheIntakeRetryCap(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		heldLimit bool
	}{
		{name: "service unavailable"},
		{name: "rate limited", heldLimit: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var reads atomic.Int32
			var recovered atomic.Bool
			publish, present, reconcile := mergeRetryFixture(t, func(w http.ResponseWriter) bool {
				reads.Add(1)
				if recovered.Load() {
					return false
				}
				if row.heldLimit {
					w.Header().Set("Retry-After", "60")
					http.Error(w, "rate limited", http.StatusTooManyRequests)
				} else {
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
				}
				return true
			})
			publish()
			want := int32(3)
			if row.heldLimit {
				want = 1
			}
			if got := reads.Load(); got != want || present() {
				t.Errorf("before recovery: GitHub reads %d, want %d; merge must not yet be stored", got, want)
			}
			recovered.Store(true)
			reconcile()
			if !present() || reads.Load() != want+1 {
				t.Errorf("the first pass after GitHub recovered did not store the merge with one read; %d total reads", reads.Load())
			}
			reconcile()
			if got := reads.Load(); got != want+1 {
				t.Errorf("the next pass still read the already-stored merge: %d total reads", got)
			}
		})
	}
}

func TestAnAcceptedMergeWaitsForGitHubsMergedAnswer(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	publish, present, _ := mergeRetryFixture(t, func(w http.ResponseWriter) bool {
		if reads.Add(1) != 1 {
			return false
		}
		mustEncode(t, w, map[string]any{"number": 42, "state": "open", "merged": false})
		return true
	})
	publish()
	if !present() || reads.Load() != 2 {
		t.Errorf("the merge must be stored after one stale read and one retry; %d reads", reads.Load())
	}
}

func mergeRetryFixture(t *testing.T, answer func(http.ResponseWriter) bool) (publish func(), present func() bool, reconcile func()) {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	const merged = "2024-01-01T02:00:00Z"
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		"POST /graphql":      refuseDeliveryRead(t, "merged pull request search"),
		"GET /search/issues": refuseDeliveryRead(t, "merged pull request REST search"),
		deployListing:        refuseDeliveryRead(t, "deploy run listing"),
	})
	fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, _ *http.Request) {
		if !answer(w) {
			mustEncode(t, w, map[string]any{
				"number": 42, "title": "feat: a widget", "html_url": "https://github.com/acme/widgets/pull/42",
				"user": map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": "non-task"}},
				"state": "closed", "merged": true, "created_at": "2024-01-01T00:00:00Z", "updated_at": merged, "merged_at": merged,
			})
		}
	})
	fake.handle("GET /repos/acme/widgets/pulls/42/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{"commit": map[string]any{
			"message": "feat: a widget", "author": map[string]any{"date": "2024-01-01T00:00:00Z"},
		}}})
	})
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteRedeliverAfter = 20 * time.Millisecond
	tuning.headWriteMaxDeliveries = 3
	client := fake.newTestClient()
	startIntake(t, newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	r := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).ReadMergedHeadCI(newMergedHeadRecords(natsClient))
	return func() {
			publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, map[string]string{
				"kind": "pr", "action": "closed", "repo": "acme/widgets", "number": "42", "author": "octocat",
				"state": "closed", "merged": "true", "merged_at": merged, "updated_at": merged,
				"head_repo": "acme/fork", "head_sha": "cafef00d", "base_ref": "main",
			})
			awaitAcknowledged(t, natsClient)
		}, func() bool {
			var stored bool
			if err := pool.QueryRow(ctx, `select exists (select from delivery_pull_requests where repo='acme/widgets' and number=42 and not partial)`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			return stored
		}, func() { r.runOnce(ctx) }
}

func TestARefusedDeployRunDoesNotHoldTheIntakeSlot(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	var grantRestored atomic.Bool
	var reads atomic.Int32
	fake.handle("GET /repos/acme/widgets/actions/runs/900", func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		if grantRestored.Load() {
			mustEncode(t, w, shippedRun(900))
			return
		}
		http.Error(w, "Resource not accessible by integration", http.StatusForbidden)
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/900/jobs", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, shippedRunJobs())
	})
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 3
	tuning.headWriteRedeliverAfter = 20 * time.Millisecond
	startIntake(t, newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	publishWorkflowEnvelope(t, natsClient, "acme", "widgets", ".github/workflows/deploy.yml", 900)
	awaitAcknowledged(t, natsClient)
	if got := reads.Load(); got != 1 {
		t.Errorf("GitHub refused the run read, so intake must acknowledge the first delivery; %d reads", got)
	}
	grantRestored.Store(true)
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
	var stored bool
	if err := pool.QueryRow(ctx, `select exists (select from delivery_runs where repo='acme/widgets' and run_id=900 and conclusion='success')`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if got := reads.Load(); !stored || got != 2 {
		t.Errorf("after the grant returned: run stored = %t and %d reads, want true and 2", stored, got)
	}
}

func TestAnAcceptedDeployReplaysItsMissingJobs(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		"POST /graphql": refuseDeliveryRead(t, "merged pull request search"),
		deployListing:   refuseDeliveryRead(t, "deploy run listing"),
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/900", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"id": 900, "head_sha": "cafef00d", "status": "completed", "conclusion": "success", "run_attempt": 1,
			"path": ".github/workflows/deploy.yml", "created_at": "2024-01-01T02:00:00Z",
			"run_started_at": "2024-01-01T02:01:00Z", "updated_at": "2024-01-01T02:10:00Z",
		})
	})
	var reads atomic.Int32
	var recovered atomic.Bool
	fake.handle("GET /repos/acme/widgets/actions/runs/900/jobs", func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		if !recovered.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		mustEncode(t, w, map[string]any{"jobs": []map[string]any{{
			"name": "widgets-release / widgets-release", "started_at": "2024-01-01T02:01:00Z",
			"completed_at": "2024-01-01T02:10:00Z", "conclusion": "success",
		}}})
	})
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 3
	tuning.headWriteRedeliverAfter = 20 * time.Millisecond
	client := fake.newTestClient()
	startIntake(t, newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	publishGitHubEnvelope(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", "deploy.yml", "completed"),
		`{"kind":"workflow","action":"completed","repo":"acme/widgets","path":".github/workflows/deploy.yml","run_id":"900","run_attempt":"1"}`)
	awaitAcknowledged(t, natsClient)
	if got := reads.Load(); got != 3 {
		t.Fatalf("intake read the jobs %d times, want exactly the three failed attempts", got)
	}
	recovered.Store(true)
	r := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
	r.runOnce(ctx)
	jobs, err := ListRunJobs(ctx, pool, "acme/widgets", 900)
	if err != nil || len(jobs) != 1 || jobs[0].Name != "widgets-release / widgets-release" {
		t.Fatalf("jobs after replay = %+v, %v; want the stored production job", jobs, err)
	}
	r.runOnce(ctx)
	if got := reads.Load(); got != 4 {
		t.Errorf("jobs reads = %d after two passes, want one additional read", got)
	}
}

func TestAMissedDeliveryIsStoredByTheRedeliverySweep(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		"POST /graphql": refuseDeliveryRead(t, "merged pull request search"),
		deployListing:   refuseDeliveryRead(t, "deploy run listing"),
	})
	answerCutMergedPull(t, fake, 42, "2024-01-01T02:00:00Z")
	var runReads atomic.Int32
	fake.handle("GET /repos/acme/widgets/actions/runs/900", func(w http.ResponseWriter, _ *http.Request) {
		if runReads.Add(1) == 1 {
			mustEncode(t, w, map[string]any{
				"id": 900, "head_sha": "cafef00d", "status": "in_progress", "run_attempt": 1,
				"path": ".github/workflows/deploy.yml", "created_at": "2024-01-01T02:00:00Z",
				"run_started_at": "2024-01-01T02:01:00Z",
			})
			return
		}
		mustEncode(t, w, map[string]any{
			"id": 900, "head_sha": "cafef00d", "status": "completed", "conclusion": "success", "run_attempt": 1,
			"path": ".github/workflows/deploy.yml", "created_at": "2024-01-01T02:00:00Z",
			"run_started_at": "2024-01-01T02:01:00Z", "updated_at": "2024-01-01T02:10:00Z",
		})
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/900/jobs", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"jobs": []map[string]any{{
			"name": "widgets-release / widgets-release", "started_at": "2024-01-01T02:01:00Z",
			"completed_at": "2024-01-01T02:10:00Z", "conclusion": "success",
		}}})
	})
	client := fake.newTestClient()
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteRedeliverAfter = 20 * time.Millisecond
	startIntake(t, newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)

	const appID = "Iv1.cut-delivery"
	key, pemText := githubtest.Key(t)
	c := clocktest.New(time.Now().UTC().Truncate(time.Second))
	webhook := githubtest.NewWebhook(t, &key.PublicKey, appID, func(attempt githubtest.Attempt) int {
		var body map[string]any
		if err := json.Unmarshal(attempt.Payload, &body); err != nil {
			t.Errorf("decode redelivered %s: %v", attempt.GUID, err)
			return http.StatusBadRequest
		}
		for _, envelope := range contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
			Event: attempt.Event, Body: body, Delivery: attempt.GUID, EventID: attempt.GUID,
		}, "@envoy") {
			if _, err := natsClient.PublishAckWithin(ctx, envelope); err != nil {
				t.Errorf("publish redelivered %s: %v", attempt.GUID, err)
				return http.StatusServiceUnavailable
			}
		}
		return http.StatusOK
	})
	webhook.SetClock(c.Now)
	hookClient, err := githubapp.New(&auth.AppConfig{ClientID: appID, PEM: pemText}, webhook.URL())
	if err != nil {
		t.Fatal(err)
	}
	sweep := redeliver.Sweeper{GitHub: hookClient, Clock: c, Logger: slog.Default(),
		Open: func(ctx context.Context) (bus.KeyValue, error) {
			return redeliver.OpenState(ctx, natsClient.Conn, natsClient.JS(), 1)
		},
	}
	if _, err := sweep.Sweep(ctx, redeliver.Options{}); err != nil {
		t.Fatalf("establish the sweep cursor: %v", err)
	}
	c.Advance(time.Minute)
	webhook.Record(githubtest.Attempt{GUID: "missed-pr", Event: "pull_request", Payload: []byte(`{
		"action":"closed","number":42,"repository":{"full_name":"acme/widgets"},"pull_request":{
		"number":42,"state":"closed","merged":true,"merged_at":"2024-01-01T02:00:00Z","updated_at":"2024-01-01T02:00:00Z",
		"user":{"login":"octocat"},"head":{"sha":"cafef00d","repo":{"full_name":"acme/fork"}},"base":{"ref":"main"}}}`)},
		"closed", 7, http.StatusServiceUnavailable, c.Now())
	webhook.Record(githubtest.Attempt{GUID: "missed-run", Event: "workflow_run", Payload: []byte(`{
		"action":"completed","repository":{"full_name":"acme/widgets","default_branch":"main"},
		"workflow_run":{"id":900,"run_attempt":1,"path":".github/workflows/deploy.yml","head_branch":"main",
		"head_repository":{"full_name":"acme/widgets"},"event":"push","pull_requests":[{"number":88}]}}`)},
		"completed", 7, http.StatusServiceUnavailable, c.Now())
	c.Advance(time.Minute)

	NewReconcile(pool, client, events.NewBroker(), NewAttributor()).runOnce(ctx)
	assertStored := func(want bool) {
		t.Helper()
		var pr, run, job bool
		if err := pool.QueryRow(ctx, `select
			exists (select from delivery_pull_requests where repo='acme/widgets' and number=42 and not partial),
			exists (select from delivery_runs where repo='acme/widgets' and run_id=900 and conclusion='success'
				and created_at='2024-01-01 02:00:00Z' and started_at='2024-01-01 02:01:00Z'),
			exists (select from delivery_run_jobs where repo='acme/widgets' and run_id=900
				and name='widgets-release / widgets-release' and conclusion='success')`).Scan(&pr, &run, &job); err != nil {
			t.Fatal(err)
		}
		if pr != want || run != want || job != want {
			t.Errorf("stored merge = %t, stored deploy run = %t, stored deploy job = %t, want all %t", pr, run, job, want)
		}
	}
	assertStored(false)
	if _, err := sweep.Sweep(ctx, redeliver.Options{}); err != nil {
		t.Fatalf("redeliver the missed deliveries: %v", err)
	}
	awaitAcknowledged(t, natsClient)
	assertStored(true)
	if got := runReads.Load(); got != 2 {
		t.Errorf("read the run %d times, want one stale read and one successful retry", got)
	}
}

func TestAClosedEventThatALaterEventReopenedDoesNotCount(t *testing.T) {
	t.Parallel()
	for _, reopenFirst := range []bool{true, false} {
		name := "close arrives first"
		if reopenFirst {
			name = "reopen arrives first"
		}
		t.Run(name, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			fake := newFakeGitHub(t)
			const closeAt = "2024-01-01T02:00:00Z"
			answerCutMergedPull(t, fake, 42, closeAt)
			natsClient := intakeTestClient(t)
			startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
			awaitBoundDurable(t, natsClient)
			closePR := func(updatedAt string) {
				publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, map[string]string{
					"kind": "pr", "action": "closed", "repo": "acme/widgets", "number": "42", "author": "octocat",
					"state": "closed", "merged": "true", "merged_at": closeAt, "updated_at": updatedAt,
					"head_repo": "acme/fork", "head_sha": "cafef00d", "base_ref": "main",
				})
				awaitAcknowledged(t, natsClient)
			}
			reopenPR := func() {
				publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, map[string]string{
					"kind": "pr", "action": "reopened", "repo": "acme/widgets", "number": "42", "author": "octocat",
					"state": "open", "merged": "false", "updated_at": "2024-01-01T03:00:00Z",
					"head_repo": "acme/fork", "head_sha": "cafef00d", "base_ref": "main",
				})
				awaitAcknowledged(t, natsClient)
			}
			assertStored := func(want bool) {
				t.Helper()
				var got bool
				if err := pool.QueryRow(ctx, `select exists (select from delivery_pull_requests where repo='acme/widgets' and number=42)`).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != want {
					t.Errorf("stored merge = %t, want %t", got, want)
				}
			}
			if reopenFirst {
				reopenPR()
				closePR(closeAt)
			} else {
				closePR(closeAt)
				assertStored(true)
				reopenPR()
			}
			assertStored(false)
			// A close updated after the reopen counts, even while the read returns the same
			// merged_at. The order comes from the envelope's updated_at, not merged_at.
			closePR("2024-01-01T04:00:00Z")
			assertStored(true)
		})
	}
}

func TestAReopenSurvivesARefusedTimelineRetraction(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	const closedAt = "2024-01-01T02:00:00Z"
	answerCutMergedPull(t, fake, 42, closedAt)
	client := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 1
	github := fake.newTestClient()
	startIntake(t, newIntake(tuning, client, pool, deliveryTestLeases(t, pool), github,
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, client)
	head := sha("a")
	payload := map[string]string{
		"kind": "pr", "action": "closed", "repo": "acme/widgets", "number": "42", "author": "octocat",
		"state": "closed", "merged": "true", "merged_at": closedAt, "updated_at": closedAt,
		"head_repo": "acme/fork", "head_sha": head, "base_ref": "main",
	}
	publishPullRequestEnvelope(t, client, "acme", "widgets", 42, payload)
	awaitAcknowledged(t, client)
	assertStored := func(want bool) {
		t.Helper()
		var got bool
		if err := pool.QueryRow(ctx, `select exists (select from delivery_pull_requests where repo = 'acme/widgets' and number = 42)`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("stored merge = %t, want %t", got, want)
		}
	}
	assertStored(true)
	if _, err := pool.Exec(ctx, `
		create function reject_timeline_delete() returns trigger language plpgsql as $$
			begin raise exception 'the timeline retraction is unavailable'; end;
		$$;
		create trigger block_retraction before delete on delivery_pull_requests
			for each row execute function reject_timeline_delete()
	`); err != nil {
		t.Fatal(err)
	}
	payload["action"], payload["state"], payload["merged"] = "reopened", "open", "false"
	payload["updated_at"] = "2024-01-01T03:00:00Z"
	delete(payload, "merged_at")
	publishPullRequestEnvelope(t, client, "acme", "widgets", 42, payload)
	awaitAcknowledged(t, client)
	assertStored(true)
	if _, err := pool.Exec(ctx, `drop trigger block_retraction on delivery_pull_requests`); err != nil {
		t.Fatal(err)
	}
	NewReconcile(pool, github, events.NewBroker(), NewAttributor()).runOnce(ctx)
	assertStored(false)
}

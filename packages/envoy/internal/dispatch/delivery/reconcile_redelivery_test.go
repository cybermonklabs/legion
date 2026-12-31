package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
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

func answerMergedPullForReplay(t *testing.T, fake *fakeGitHub, number int, merged string) {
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
	// A merged envelope and GitHub's merged answer each name the merge commit, as GitHub's do;
	// without it a merged head row keeps no GitHub ids and stays due for a refresh that reads the
	// pull request again (upsertHeadNewIdentity).
	const merged, mergeCommit = "2024-01-01T02:00:00Z", "4242424242424242424242424242424242424242"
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
				"merge_commit_sha": mergeCommit,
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
	r := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).ReadMergedHeadCI(newMergedHeadRecords(natsClient, tuningFor(t).mergedHeadClock))
	return func() {
			publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, map[string]string{
				"kind": "pr", "action": "closed", "repo": "acme/widgets", "number": "42", "author": "octocat",
				"state": "closed", "merged": "true", "merged_at": merged, "updated_at": merged,
				"head_repo": "acme/fork", "head_sha": "cafef00d", "base_ref": "main", "merge_commit_sha": mergeCommit,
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
	answerMergedPullForReplay(t, fake, 42, "2024-01-01T02:00:00Z")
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
		Open: func(ctx context.Context) (envoybustest.KeyValue, error) {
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
			answerMergedPullForReplay(t, fake, 42, closeAt)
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
			closePR("2024-01-01T04:00:00Z")
			assertStored(true)
			reopenPR()
			if !mergeOf42Stored(t, ctx, pool) {
				t.Error("the late copy of the reopen retracted the later merge")
			}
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
	answerMergedPullForReplay(t, fake, 42, closedAt)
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

func TestAnExpiredOwedDeliveryLogsItsLastError(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const lastError = "GET /repos/acme/widgets/pulls/42: 503 Service Unavailable"
	guid := testID(t)
	oweEnvelope(t, ctx, pool, guid, "notifications.github.acme.widgets.pr.42", `{"kind":"pr"}`, lastError)
	if _, err := pool.Exec(ctx, `update delivery_owed_envelopes set owed_since = now() - interval '29 days' where delivery_guid = $1`, guid); err != nil {
		t.Fatal(err)
	}
	var logs logtest.Buffer
	reconcile := NewReconcile(pool, nil, events.NewBroker(), NewAttributor())
	reconcile.log = slog.New(slog.NewTextHandler(&logs, nil))
	if err := reconcile.expireOwedDeliveries(ctx, time.Now().Add(-owedEnvelopeLifetime)); err != nil {
		t.Fatal(err)
	}
	line := logs.Lines("owed envelope expired")
	if saved := owedCount(t, ctx, pool); saved != 0 || !strings.Contains(line, fmt.Sprintf("last_error=%q", lastError)) {
		t.Errorf("%d saved envelopes and the expiry line %q; want none and the line to hold %q", saved, line, lastError)
	}
}

func TestADeployRunOfTheDeployRepositorySpelledInCapitalsIsStoredUnderTheSetting(t *testing.T) {
	t.Parallel()
	const payload = `{"kind":"workflow","action":"completed","repo":"Acme/Widgets","path":".github/workflows/deploy.yml","run_id":"900","run_attempt":"1"}`
	subject := contracts.GithubWorkflowSubject("Acme", "Widgets", "deploy.yml", "completed")
	for _, replay := range []bool{false, true} {
		t.Run(fmt.Sprintf("replay=%t", replay), func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			fake := newFakeGitHub(t)
			answerGitHub(t, fake, nil)
			answerDeployRun900(t, fake)
			if replay {
				oweEnvelope(t, ctx, pool, testID(t), subject, payload, "")
				NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
			} else {
				natsClient := intakeTestClient(t)
				startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
					events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
				awaitBoundDurable(t, natsClient)
				publishGitHubEnvelope(t, natsClient, subject, payload)
				awaitAcknowledged(t, natsClient)
			}
			if runs, jobs, elsewhere := deployRun900(t, ctx, pool); runs != 1 || jobs != 1 || elsewhere != 0 {
				t.Errorf("run 900 under acme/widgets: %d runs and %d jobs, and %d runs under another spelling; want 1, 1 and 0", runs, jobs, elsewhere)
			}
		})
	}
}

func TestADeployRunOfARepositoryTheAppIsNotInstalledOnIsSavedAtOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	answerDeployRun900(t, fake)
	fake.answerInstallation("acme/widgets", http.StatusNotFound)
	var lookups atomic.Int32
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 3
	tuning.headWriteRedeliverAfter = 20 * time.Millisecond
	startIntake(t, newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), countInstallationLookups(t, fake, &lookups),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	publishWorkflowEnvelope(t, natsClient, "acme", "widgets", ".github/workflows/deploy.yml", 900)
	awaitAcknowledged(t, natsClient)
	if got, saved := lookups.Load(), owedCount(t, ctx, pool); got != 1 || saved != 1 {
		t.Fatalf("with the App not installed: %d installation lookups and %d saved envelopes, want 1 and 1", got, saved)
	}
	fake.answerInstallation("acme/widgets", 0)
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
	if runs, jobs, _ := deployRun900(t, ctx, pool); runs != 1 || jobs != 1 || owedCount(t, ctx, pool) != 0 {
		t.Errorf("after the App was installed again: %d runs and %d jobs stored, %d saved envelopes; want 1, 1 and 0", runs, jobs, owedCount(t, ctx, pool))
	}
}

func TestASavedDeployRunIsKeptWhileTheAppIsNotInstalled(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	answerDeployRun900(t, fake)
	guid := testID(t)
	oweEnvelope(t, ctx, pool, guid, deployRun900Subject, deployRun900Payload, "")
	fake.answerInstallation("acme/widgets", http.StatusNotFound)
	r := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	r.runOnce(ctx)
	if saved := owedCount(t, ctx, pool); saved != 1 {
		t.Fatalf("the replay cleared a deploy run it could not read while the App was not installed: %d saved envelopes, want 1", saved)
	}
	fake.answerInstallation("acme/widgets", 0)
	if _, err := pool.Exec(ctx, `update delivery_owed_envelopes set next_attempt_at = now() where delivery_guid = $1`, guid); err != nil {
		t.Fatal(err)
	}
	r.runOnce(ctx)
	if runs, jobs, _ := deployRun900(t, ctx, pool); runs != 1 || jobs != 1 || owedCount(t, ctx, pool) != 0 {
		t.Errorf("after the App was installed again: %d runs and %d jobs stored, %d saved envelopes; want 1, 1 and 0", runs, jobs, owedCount(t, ctx, pool))
	}
}

// A population author can merge in a repository no installation covers, so a merge there keeps
// the missing installation as a final answer, at intake and on replay.
func TestAMergeOfARepositoryTheAppIsNotInstalledOnIsNotSaved(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	fake.answerInstallation("other/repo", http.StatusNotFound)
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 3
	tuning.headWriteRedeliverAfter = 20 * time.Millisecond
	startIntake(t, newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	merge := map[string]string{
		"kind": "pr", "action": "closed", "repo": "other/repo", "number": "7", "author": "octocat",
		"state": "closed", "merged": "true", "merged_at": "2024-01-01T02:00:00Z", "updated_at": "2024-01-01T02:00:00Z",
		"head_repo": "other/repo", "head_sha": sha("b"), "base_ref": "main",
	}
	publishPullRequestEnvelope(t, natsClient, "other", "repo", 7, merge)
	awaitAcknowledged(t, natsClient)
	if saved := owedCount(t, ctx, pool); saved != 0 {
		t.Errorf("intake saved %d merges of a repository the App is not installed on, want none", saved)
	}
	raw, err := json.Marshal(merge)
	if err != nil {
		t.Fatal(err)
	}
	oweEnvelope(t, ctx, pool, testID(t), "notifications.github.other.repo.pr.7", string(raw), "")
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).ReadMergedHeadCI(newMergedHeadRecords(natsClient, tuningFor(t).mergedHeadClock)).runOnce(ctx)
	if saved := owedCount(t, ctx, pool); saved != 0 {
		t.Errorf("replay kept %d merges of a repository the App is not installed on, want none", saved)
	}
	if settings, err := GetSettings(ctx, pool); err != nil || settings.LastError != nil {
		t.Errorf("the pass that replayed the merge did not pass the deploy repository's check: %+v, %v", settings, err)
	}
}

// A merge into the deploy repository has no other source once its delivery is acknowledged, so
// while the App is not installed there it is saved at once and replayed once the App is back.
func TestAMergeOfTheDeployRepositoryIsSavedWhileTheAppIsNotInstalled(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	answerMergedPullForReplay(t, fake, 42, "2024-01-01T02:00:00Z")
	fake.answerInstallation("acme/widgets", http.StatusNotFound)
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 3
	tuning.headWriteRedeliverAfter = 20 * time.Millisecond
	startIntake(t, newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, map[string]string{
		"kind": "pr", "action": "closed", "repo": "acme/widgets", "number": "42", "author": "octocat",
		"state": "closed", "merged": "true", "merged_at": "2024-01-01T02:00:00Z", "updated_at": "2024-01-01T02:00:00Z",
		"head_repo": "acme/fork", "head_sha": sha("b"), "base_ref": "main",
	})
	awaitAcknowledged(t, natsClient)
	if saved := owedCount(t, ctx, pool); saved != 1 {
		t.Fatalf("intake saved %d merges of the deploy repository while the App was not installed, want 1", saved)
	}
	fake.answerInstallation("acme/widgets", 0)
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).ReadMergedHeadCI(newMergedHeadRecords(natsClient, tuningFor(t).mergedHeadClock)).runOnce(ctx)
	if !mergeOf42Stored(t, ctx, pool) || owedCount(t, ctx, pool) != 0 {
		t.Errorf("after the App was installed again: merge stored %t, %d saved envelopes; want true and 0", mergeOf42Stored(t, ctx, pool), owedCount(t, ctx, pool))
	}
}

const deployMergedAt = "2024-01-01T02:00:00Z"

func deployMergePayload(number int) map[string]string {
	return map[string]string{
		"kind": "pr", "action": "closed", "repo": "acme/widgets", "number": fmt.Sprint(number), "author": "octocat",
		"state": "closed", "merged": "true", "merged_at": deployMergedAt, "updated_at": deployMergedAt,
		"head_repo": "acme/fork", "head_sha": fmt.Sprintf("%040d", number), "base_ref": "main",
	}
}

func answerUnlabeledMergedPull(t *testing.T, fake *fakeGitHub, number int, labeled *atomic.Bool, reads *atomic.Int32) {
	t.Helper()
	fake.handle(fmt.Sprintf("GET /repos/acme/widgets/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		labels := []any{}
		if labeled != nil && labeled.Load() {
			labels = append(labels, map[string]any{"name": "non-task"})
		}
		mustEncode(t, w, map[string]any{
			"number": number, "title": "feat: a widget", "html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
			"user": map[string]any{"login": "octocat"}, "labels": labels,
			"state": "closed", "merged": true, "created_at": "2024-01-01T00:00:00Z", "updated_at": deployMergedAt, "merged_at": deployMergedAt,
		})
	})
	fake.handle(fmt.Sprintf("GET /repos/acme/widgets/pulls/%d/commits", number), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{"commit": map[string]any{
			"message": "feat: a widget", "author": map[string]any{"date": "2024-01-01T00:00:00Z"},
		}}})
	})
}

// An unlabeled merge of the deploy repository by a population author waits for a label added at
// GitHub, so the intake saves it for the reconcile and keeps none of its in-flight slots for it. As
// many unlabeled merges as the intake has slots, such as old merges the redelivery sweep sends
// again together, leave the next delivery to be handled at once. The intake runs with its
// production tuning here: four slots, a 10-second redelivery delay and 30 deliveries.
func TestUnlabeledMergesLeaveTheIntakeFreeForTheNextDelivery(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	answerMergedPullForReplay(t, fake, 42, deployMergedAt)
	tuning := tuningFor(t)
	const firstUnlabeled = 101
	reads := make([]atomic.Int32, tuning.maxAckPending)
	for i := range reads {
		answerUnlabeledMergedPull(t, fake, firstUnlabeled+i, nil, &reads[i])
	}
	readCounts := func() []int32 {
		counts := make([]int32, len(reads))
		for i := range reads {
			counts[i] = reads[i].Load()
		}
		return counts
	}
	readAgain := func() bool {
		return slices.ContainsFunc(readCounts(), func(count int32) bool { return count > 1 })
	}
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	for i := range reads {
		publishPullRequestEnvelope(t, natsClient, "acme", "widgets", firstUnlabeled+i, deployMergePayload(firstUnlabeled+i))
	}
	published := time.Now()
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, deployMergePayload(42))
	waitFor(t, func() bool { return mergeOf42Stored(t, ctx, pool) || readAgain() }, func() string {
		return fmt.Sprintf("the merge of #42 is not stored and no unlabeled merge was delivered again; GitHub reads of the unlabeled merges %v\n%s",
			readCounts(), intakeStateReport(t, natsClient))
	})
	if readAgain() || !mergeOf42Stored(t, ctx, pool) {
		t.Fatalf("the merge of #42, published behind %d unlabeled merges, was not stored before an unlabeled merge was delivered again (%s after its publish): merge stored %t, GitHub reads of the unlabeled merges %v; each hand-back keeps an in-flight slot for %s, for up to %d deliveries\n%s",
			len(reads), time.Since(published).Round(time.Millisecond), mergeOf42Stored(t, ctx, pool), readCounts(),
			tuning.headWriteRedeliverAfter, tuning.headWriteMaxDeliveries, intakeStateReport(t, natsClient))
	}
	t.Logf("the merge of #42 was stored %s after its publish, behind %d unlabeled merges", time.Since(published).Round(time.Millisecond), len(reads))
	awaitAcknowledged(t, natsClient)
	if saved := owedCount(t, ctx, pool); saved != len(reads) {
		t.Errorf("intake saved %d unlabeled merges for the reconcile, want %d", saved, len(reads))
	}
}

// A saved unlabeled merge is read again by the reconcile's replay, so a non-task label added after
// the merge still stores it.
func TestASavedUnlabeledMergeIsStoredOnceItIsLabeled(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	var labeled atomic.Bool
	var reads atomic.Int32
	answerUnlabeledMergedPull(t, fake, 42, &labeled, &reads)
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 3
	tuning.headWriteRedeliverAfter = 20 * time.Millisecond
	startIntake(t, newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, deployMergePayload(42))
	awaitAcknowledged(t, natsClient)
	if saved := owedCount(t, ctx, pool); saved != 1 || mergeOf42Stored(t, ctx, pool) {
		t.Fatalf("after the intake: %d saved envelopes and merge stored %t, want 1 and false", saved, mergeOf42Stored(t, ctx, pool))
	}
	r := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).ReadMergedHeadCI(newMergedHeadRecords(natsClient, tuningFor(t).mergedHeadClock))
	before := reads.Load()
	r.runOnce(ctx)
	var attempts int64
	if err := pool.QueryRow(ctx, `select coalesce(max(attempts), 0) from delivery_owed_envelopes`).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if saved, read := owedCount(t, ctx, pool), reads.Load()-before; saved != 1 || attempts != 1 || read == 0 || mergeOf42Stored(t, ctx, pool) {
		t.Fatalf("a pass while the merge carries no label: %d saved envelopes, %d failed replays, %d reads of the pull request, merge stored %t; want 1, 1, at least 1 and false",
			saved, attempts, read, mergeOf42Stored(t, ctx, pool))
	}
	if settings, err := GetSettings(ctx, pool); err != nil || settings.LastError != nil {
		t.Errorf("the pass that replayed the unlabeled merge failed: %+v, %v", settings, err)
	}
	labeled.Store(true)
	if _, err := pool.Exec(ctx, `update delivery_owed_envelopes set next_attempt_at = now()`); err != nil {
		t.Fatal(err)
	}
	r.runOnce(ctx)
	if !mergeOf42Stored(t, ctx, pool) || owedCount(t, ctx, pool) != 0 {
		t.Errorf("after the merge was labeled non-task: merge stored %t, %d saved envelopes; want true and 0", mergeOf42Stored(t, ctx, pool), owedCount(t, ctx, pool))
	}
}

func TestAnUnlabeledMergeWhoseCIReadFailedIsHandedBackFirst(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	logs := captureIntakeLogs(t)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	var pulls atomic.Int32
	answerUnlabeledMergedPull(t, fake, 42, nil, &pulls)
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 3
	tuning.headWriteRedeliverAfter = 20 * time.Millisecond
	intake := newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	var reads atomic.Int64
	intake.mergedHeadRecords = windowLegacyRead(func() (cirecord.State, bool, error) {
		if reads.Add(1) == 1 {
			return cirecord.State{}, false, errors.New("the CI record read failed")
		}
		return cirecord.State{}, false, nil
	})
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)
	observedHandBacks := countHandBacks(t, ctx, pool, intake, nil)
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, deployMergePayload(42))
	awaitAcknowledged(t, natsClient)
	handBacks := len(messagesOf(logs(), eventHandedBackLine))
	if reads, saved := reads.Load(), owedCount(t, ctx, pool); handBacks != 1 || observedHandBacks.Load() != 1 || reads != 2 || saved != 1 {
		t.Errorf("an unlabeled merge whose first CI read failed: handed back %d times (%d observed) over %d CI reads, %d saved envelopes; want handed back once over two reads, then saved", handBacks, observedHandBacks.Load(), reads, saved)
	}
}

func TestAnUnlabeledMergeWhoseHeadRowWriteFailedIsHandedBackFirst(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	refuseFirstInsert(t, ctx, pool, "pull_request_heads")
	logs := captureIntakeLogs(t)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	var pulls atomic.Int32
	answerUnlabeledMergedPull(t, fake, 42, nil, &pulls)
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 3
	tuning.headWriteRedeliverAfter = 20 * time.Millisecond
	intake := newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)
	observedHandBacks := countHandBacks(t, ctx, pool, intake, nil)
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, deployMergePayload(42))
	awaitAcknowledged(t, natsClient)
	var heads int
	if err := pool.QueryRow(ctx, `select count(*) from pull_request_heads where repo = 'acme/widgets' and number = 42`).Scan(&heads); err != nil {
		t.Fatal(err)
	}
	handBacks := len(messagesOf(logs(), eventHandedBackLine))
	if saved := owedCount(t, ctx, pool); handBacks != 1 || observedHandBacks.Load() != 1 || heads != 1 || saved != 1 {
		t.Errorf("an unlabeled merge whose first head-row write failed: handed back %d times (%d observed), %d head rows, %d saved envelopes; want handed back once, its head row stored, then saved", handBacks, observedHandBacks.Load(), heads, saved)
	}
}

func TestAMergeWhoseLastCIWriteTimesOutSurvivesTheWindowRetryCap(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		labeled bool
	}{
		{name: "its timeline row not stored"},
		{name: "its timeline row stored", labeled: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m := newWindowCapMerge(t)
			m.labeled.Store(row.labeled)
			handBacks := m.deliverPastTheLastDeadline(t, nil)
			if saved := owedCount(t, m.ctx, m.pool); saved != 1 {
				t.Fatalf("after the last delivery's deadline: %d saved envelopes, want one", saved)
			}
			if stored := mergeOf42Stored(t, m.ctx, m.pool); stored != row.labeled {
				t.Errorf("after the last delivery's deadline: the merge's timeline row stored %t, want %t", stored, row.labeled)
			}
			var lastError string
			if err := m.pool.QueryRow(m.ctx, `select last_error from delivery_owed_envelopes where delivery_guid = $1`, m.guid).Scan(&lastError); err != nil ||
				!strings.Contains(lastError, "lock the kept CI runs") {
				t.Errorf("the retained envelope's error = %q, %v; want the merged-head CI write's failure", lastError, err)
			}
			if kept := keptRuns(t, m.ctx, m.pool, m.head); len(kept) != 0 {
				t.Errorf("before replay: kept CI runs %v, want none while the write is held", kept)
			}
			if err := m.held.Rollback(m.ctx); err != nil {
				t.Fatalf("release the merged head's CI write: %v", err)
			}
			if reads := m.reads.Load(); handBacks != 1 || reads != 2 {
				t.Errorf("before replay: %d hand-backs and %d CI reads, want 1 and 2", handBacks, reads)
			}
			m.replay(t)
		})
	}
}

func TestAMergeWhoseOwedWriteFailsAtTheWindowRetryCapIsHandedBack(t *testing.T) {
	t.Parallel()
	m := newWindowCapMerge(t)
	owedInserts := refuseFirstInsert(t, m.ctx, m.pool, "delivery_owed_envelopes")
	retentionHandedBack := make(chan struct{})
	handBacks := m.deliverPastTheLastDeadline(t, func(handBack int32) {
		if handBack != 2 {
			return
		}
		wantNoneSaved(t, m.ctx, m.pool, "before the retention-failure hand-back")
		if inserts, err := owedInserts(); err != nil || inserts != 1 {
			t.Errorf("before the retention-failure hand-back: %d owed writes, %v; want one refused write", inserts, err)
		}
		if err := m.held.Rollback(m.ctx); err != nil {
			t.Errorf("release the merged head's CI write for redelivery: %v", err)
		}
		close(retentionHandedBack)
	})
	select {
	case <-retentionHandedBack:
	default:
		t.Fatal("the refused owed write was acknowledged without a hand-back")
	}
	if saved := owedCount(t, m.ctx, m.pool); saved != 1 {
		t.Fatalf("after the last delivery's deadline: %d saved envelopes, want one", saved)
	}
	if inserts, err := owedInserts(); err != nil || inserts != 2 {
		t.Errorf("after retrying retention: %d owed writes, %v; want one refused and one saved", inserts, err)
	}
	if reads := m.reads.Load(); handBacks != 2 || reads != 3 {
		t.Errorf("before replay: %d hand-backs and %d CI reads, want 2 and 3", handBacks, reads)
	}
	m.replay(t)
}

func TestAMergeWhoseWindowWriteAloneFailsAtTheCapLogsNothingAfterThePark(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedWindowRepository(t, ctx, pool)
	refuseFirstInsert(t, ctx, pool, "pull_request_window_facts")
	logs := captureIntakeLogs(t)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	answerMergedPullForReplay(t, fake, 42, deployMergedAt)
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 1
	intake := newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.windowRepos, intake.mergedHeadRecords = []string{"acme/widgets"}, recordsOfOneSuccess()
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, deployMergePayload(42))
	awaitAcknowledged(t, natsClient)
	parks := messagesOf(logs(), windowParkedLine)
	if len(parks) != 1 || !strings.Contains(fmt.Sprint(parks[0]["error"]), "first pull_request_window_facts insert refused") {
		t.Fatalf("the window write refused at the cap was parked %d times: %v; want once, for the refused write", len(parks), parks)
	}
	if saved := owedCount(t, ctx, pool); !mergeOf42Stored(t, ctx, pool) || saved != 0 {
		t.Errorf("after the park: the merge's timeline row stored %t, %d saved envelopes; want stored and none saved", mergeOf42Stored(t, ctx, pool), saved)
	}
	if more := append(messagesOf(logs(), eventHandedBackLine), messagesOf(logs(), eventGivenUpLine)...); len(more) != 0 {
		t.Errorf("beside the park of a window write that alone failed, the intake logged %v; want nothing more", more)
	}
}

type windowCapMerge struct {
	ctx     context.Context
	pool    *store.Pool
	fake    *fakeGitHub
	nats    *envoybustest.Client
	tuning  *intakeTuning
	clock   *clocktest.Fake
	intake  *Intake
	held    pgx.Tx
	records windowLegacyRead
	record  cirecord.State
	payload map[string]string
	head    string
	guid    string
	labeled atomic.Bool
	reads   atomic.Int32
}

func newWindowCapMerge(t *testing.T) *windowCapMerge {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedWindowRepository(t, ctx, pool)
	m := &windowCapMerge{ctx: ctx, pool: pool, fake: newFakeGitHub(t), payload: withTestIDs(deployMergePayload(42), deliveryRepo, 42), guid: testID(t)}
	m.payload["merge_commit_sha"] = sha("e")
	m.head = m.payload["head_sha"]
	answerGitHub(t, m.fake, nil)
	var pulls atomic.Int32
	answerUnlabeledMergedPull(t, m.fake, 42, &m.labeled, &pulls)
	m.record = cirecord.State{Checks: map[string]cirecord.Check{
		"unit": {Name: "unit", CheckRunID: 9001, Status: "completed", Conclusion: "success",
			URL: "https://github.com/acme/widgets/runs/9001", AppID: keptAppID, ObservedAt: deployMergedAt},
	}}
	m.records = windowLegacyRead(func() (cirecord.State, bool, error) {
		if m.reads.Add(1) == 1 {
			return cirecord.State{}, false, errors.New("the first CI record read failed")
		}
		return m.record, true, nil
	})
	held, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Rollback(context.Background()) })
	if err := lockMergedHeadCI(ctx, held, "acme/widgets", m.head); err != nil {
		t.Fatalf("hold the merged head's CI write: %v", err)
	}
	m.held = held
	m.nats = intakeTestClient(t)
	m.tuning = tuningFor(t)
	m.tuning.headWriteMaxDeliveries = 2
	m.tuning.headWriteRedeliverAfter = 20 * time.Millisecond
	m.clock = clocktest.New(time.Now())
	m.intake = newIntake(m.tuning, m.nats, pool, deliveryTestLeases(t, pool), m.fake.newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	m.intake.clock = m.clock
	m.intake.windowRepos = []string{"acme/widgets"}
	m.intake.mergedHeadRecords = m.records
	startIntake(t, m.intake)
	awaitBoundDurable(t, m.nats)
	return m
}

func (m *windowCapMerge) deliverPastTheLastDeadline(t *testing.T, later func(handBack int32)) (handBacks int32) {
	t.Helper()
	observed := countHandBacks(t, m.ctx, m.pool, m.intake, func(handBack int32) {
		if handBack != 1 {
			if later != nil {
				later(handBack)
			}
			return
		}
		if claimed, err := effectClaimed(withDeliveryID(m.ctx, m.guid), m.pool, effectMergeWindow); err != nil || !claimed {
			t.Errorf("before the first hand-back: merge-window effect claimed %t, %v; want committed", claimed, err)
		}
	})
	publishDelivery(t, m.nats, contracts.GithubResourceSubject("acme", "widgets", "pr", "42"), m.guid, m.payload)
	waitFor(t, func() bool {
		return m.reads.Load() == 2 && advisoryWaiter(t, m.ctx, m.pool)
	}, func() string {
		return fmt.Sprintf("the last delivery did not wait on the merged head's CI write: %d CI reads; %s", m.reads.Load(), consumerState(m.nats))
	})
	m.clock.AwaitArmedAt(t, "the last delivery's message deadline", m.clock.Now().Add(m.tuning.messageTimeout))
	m.clock.Advance(m.tuning.messageTimeout)
	awaitAcknowledged(t, m.nats)
	return observed.Load()
}

func (m *windowCapMerge) replay(t *testing.T) {
	t.Helper()
	m.labeled.Store(true)
	NewReconcile(m.pool, m.fake.newTestClient(), events.NewBroker(), NewAttributor()).ReadMergedHeadCI(m.records).runOnce(m.ctx)
	if saved := owedCount(t, m.ctx, m.pool); saved != 0 || !mergeOf42Stored(t, m.ctx, m.pool) {
		t.Errorf("after replay: %d saved envelopes; want none and the merge's timeline row stored", saved)
	}
	wantKept(t, "after replay", keptRuns(t, m.ctx, m.pool, m.head), m.record, 42, mergedHeadSourceMerge)
}

// The intake and the replay of an owed delivery can handle one merge at the same time, and a
// delivery stores its row once. A handler that finds the row stored during its read, or settings
// saved since its own, cannot tell whose facts are newer. It leaves the row and fails, so that the
// delivery is judged again: otherwise a merge would be missing for good, or one that does not count
// would stay.
func TestAMergeJudgedOutsideThePopulationDeletesNoNewerRow(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		storedDuringRead bool
		savedDeployRepo  string
		labelAgain       string
		left, want       bool
	}{
		{name: "a row stored during the read", storedDuringRead: true, labelAgain: "non-task", left: true, want: true},
		{name: "a row stored during the read from older facts", storedDuringRead: true, labelAgain: "task", left: true},
		{name: "a row stored under settings saved since", savedDeployRepo: "acme/gadgets", labelAgain: "task", left: true, want: true},
		{name: "settings saved since under which the merge does not count", savedDeployRepo: "acme/widgets", labelAgain: "task", left: true},
		{name: "a row stored before the read"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			ctx = withDeliveryID(ctx, "delivery-42")
			handle := func(ctx context.Context, settings DeliverySettings, label string, duringRead func()) (bool, error) {
				writer := pullRequestWriter{pool: pool, github: populationMergeClient(t, duringRead, nil, label), attributor: NewAttributor(), clock: clock.Real()}
				return writer.storeMergedDelivery(ctx, settings, deployMergePayload(42), 42, nil)
			}
			saved := settings
			if row.savedDeployRepo != "" {
				saved.DeployRepo = row.savedDeployRepo
				var err error
				if saved, err = PutSettings(ctx, pool, saved, model.Actor{Kind: "system", ID: "delivery-test"}); err != nil {
					t.Fatal(err)
				}
			}
			nothing := func() {}
			storeRow := sync.OnceFunc(func() {
				if stored, err := handle(withDeliveryID(ctx, "independent-42"), saved, "non-task", nothing); err != nil || !stored {
					t.Errorf("control: the other handler stored the row = %t, %v", stored, err)
				}
			})
			if !row.storedDuringRead {
				storeRow()
			}
			_, err := handle(ctx, settings, "task", storeRow)
			if stored := mergeOf42Stored(t, ctx, pool); stored != row.left || (err != nil) != row.left {
				t.Errorf("a handler that read #42 as a task answered %v with the row stored = %t, want the row left and an error = %t", err, stored, row.left)
			}
			if err != nil {
				if _, err := handle(ctx, saved, row.labelAgain, nothing); err != nil {
					t.Errorf("handle the delivery again: %v", err)
				}
			}
			if got := mergeOf42Stored(t, ctx, pool); got != row.want {
				t.Errorf("once the delivery is settled, the row of #42 is stored = %t, want %t", got, row.want)
			}
		})
	}
}

func TestAnInFlightMergeWhoseReceiptWouldHideNewerFactsIsJudgedAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	ctx = withDeliveryID(ctx, "delivery-42")
	handle := func(client *githubapp.Client) (bool, error) {
		return pullRequestWriter{pool: pool, github: client, attributor: NewAttributor(), clock: clock.Real()}.storeMergedDelivery(ctx, settings, deployMergePayload(42), 42, nil)
	}

	other := populationMergeClient(t, func() {}, nil, "non-task")
	finishOther := sync.OnceFunc(func() {
		if stored, err := handle(other); err != nil || !stored {
			t.Errorf("the other handler stored the merge = %t, %v", stored, err)
		}
	})
	var requests replayRequests
	client := populationMergeClient(t, finishOther, requests.record, "task")
	if stored, err := handle(client); stored || err == nil || !mergeOf42Stored(t, ctx, pool) {
		t.Fatalf("the in-flight handler answered %t, %v, want the newer row left in place and a retry", stored, err)
	}

	readBeforeRetry := requests.mark()
	if stored, err := handle(client); stored || err != nil || mergeOf42Stored(t, ctx, pool) {
		t.Fatalf("the retry answered %t, %v, want the excluded row deleted and the delivery settled", stored, err)
	}
	retryRequests := requests.between(readBeforeRetry, requests.mark())
	if !replayAsked(retryRequests, "GET", "/repos/acme/widgets/pulls/42") {
		t.Fatalf("the retry made requests %v, want it to read the pull request again", retryRequests)
	}

	readBeforeDuplicate := requests.mark()
	if stored, err := handle(client); stored || err != nil {
		t.Fatalf("the handled duplicate answered %t, %v", stored, err)
	}
	got := requests.between(readBeforeDuplicate, requests.mark())
	if len(got) != 2 || !replayAsked(got, "GET", "/repos/acme/widgets/pulls/42") || !replayAsked(got, "GET", "/repos/acme/widgets/pulls/42/commits") {
		t.Errorf("the next delivery made GitHub requests %v, want only the current pull request and first commit reads", got)
	}
}

func TestAnInFlightMergeDeletesAnOlderRowAndKeepsTheWinningReceipt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	ctx = withDeliveryID(ctx, "delivery-42")
	handle := func(client *githubapp.Client) (bool, error) {
		return pullRequestWriter{pool: pool, github: client, attributor: NewAttributor(), clock: clock.Real()}.storeMergedDelivery(ctx, settings, deployMergePayload(42), 42, nil)
	}

	held, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, held)
	if err := lockHeadLinkReadOf(ctx, held, deliveryRepo, 42); err != nil {
		t.Fatalf("hold the pull request head lock: %v", err)
	}

	older := populationMergeClient(t, func() {}, nil, "non-task")
	olderDone := make(chan struct{})
	t.Cleanup(func() { <-olderDone })
	go func() {
		defer close(olderDone)
		if stored, err := handle(older); err != nil || !stored {
			t.Errorf("the older handler stored the merge = %t, %v, want true, nil", stored, err)
		}
	}()
	// The older write's transaction starts before the other handler reads.
	// Release it during that read so its row and receipt commit first.
	waitFor(t, func() bool { return advisoryWaiter(t, ctx, pool) }, func() string {
		return "the older handler did not reach the head lock before the other handler read"
	})
	finishOlder := sync.OnceFunc(func() {
		if err := held.Commit(ctx); err != nil {
			t.Errorf("release the pull request head lock: %v", err)
			return
		}
		testwait.Receive(t, "the older handler to finish its write", olderDone)
	})
	newer := populationMergeClient(t, finishOlder, nil, "task")
	stored, err := handle(newer)
	if left := mergeOf42Stored(t, ctx, pool); stored || err != nil || left {
		t.Fatalf("the in-flight handler answered %t, %v with row left = %t, want the older row deleted without a retry", stored, err, left)
	}
	if claimed, err := effectClaimed(ctx, pool, effectPullRequest); err != nil || !claimed {
		t.Errorf("the receipt after the guarded delete is present = %t, %v, want true, nil", claimed, err)
	}
	if stored, err := handle(older); !stored || err != nil || !mergeOf42Stored(t, ctx, pool) {
		t.Errorf("after the labels return to the measured population, the replay answered %t, %v, want the row restored", stored, err)
	}
}

func TestReviewInFlightInclusionAfterExclusion(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	ctx = withDeliveryID(ctx, "delivery-42")
	handle := func(client *githubapp.Client) (bool, error) {
		return pullRequestWriter{pool: pool, github: client, attributor: NewAttributor(), clock: clock.Real()}.storeMergedDelivery(ctx, settings, deployMergePayload(42), 42, nil)
	}
	excluding := populationMergeClient(t, func() {}, nil, "task")
	var exclusionFinished atomic.Bool
	finishExclusion := sync.OnceFunc(func() {
		if stored, err := handle(excluding); stored || err != nil {
			t.Errorf("the excluding handler answered %t, %v, want false, nil", stored, err)
			return
		}
		exclusionFinished.Store(true)
	})
	including := populationMergeClient(t, finishExclusion, nil, "non-task")
	stored, err := handle(including)
	if !exclusionFinished.Load() {
		t.Fatal("the exclusion did not finish during the including handler's read")
	}
	if present := mergeOf42Stored(t, ctx, pool); !stored || err != nil || !present {
		t.Fatalf("the including handler answered %t, %v with row present = %t, want the measured row stored", stored, err, present)
	}
}

func TestAReplayedMergeUsesCurrentPopulationLabels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, action  string
		before, after []string
		initiallyIn   bool
	}{
		{"remove task", "unlabeled", []string{"task", "non-task"}, []string{"non-task"}, false},
		{"add task", "labeled", []string{"non-task"}, []string{"non-task", "task"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			writer := pullRequestWriter{
				pool: pool, github: populationMergeClient(t, func() {}, nil, tc.before...),
				events: events.NewBroker(), attributor: NewAttributor(), clock: clock.Real(), deadlines: clock.Real(), log: slog.Default(),
			}
			merge := deployMergePayload(42)
			mergeCtx := withDeliveryID(ctx, "delivery-42")
			if _, err := applyPullRequest(mergeCtx, writer, &settings, merge); err != nil {
				t.Fatalf("handle the original merge: %v", err)
			}
			if got := mergeOf42Stored(t, ctx, pool); got != tc.initiallyIn {
				t.Fatalf("after the original merge, measured row present = %t, want %t", got, tc.initiallyIn)
			}

			var requests replayRequests
			writer.github = populationMergeClient(t, func() {}, requests.record, tc.after...)
			label := deployMergePayload(42)
			label["action"], label["updated_at"] = tc.action, "2024-01-01T03:00:00Z"
			if _, err := applyPullRequest(withDeliveryID(ctx, "label-42"), writer, &settings, label); err != nil {
				t.Fatalf("handle the %s delivery: %v", tc.action, err)
			}
			if got := mergeOf42Stored(t, ctx, pool); got != tc.initiallyIn {
				t.Fatalf("after the %s delivery, measured row present = %t, want %t until the close replays", tc.action, got, tc.initiallyIn)
			}

			before := requests.mark()
			wrote, err := applyPullRequest(mergeCtx, writer, &settings, merge)
			if got := mergeOf42Stored(t, ctx, pool); got == tc.initiallyIn || wrote == tc.initiallyIn || err != nil {
				t.Fatalf("the replay answered %t, %v with measured row present = %t, want the replay to classify with labels %v", wrote, err, got, tc.after)
			}
			if got := requests.between(before, requests.mark()); !replayAsked(got, "GET", "/repos/acme/widgets/pulls/42") {
				t.Errorf("the replay made GitHub requests %v, want it to read the current labels", got)
			}
		})
	}
}

// applyPullRequest applies a pull request delivery as the intake and the reconcile do
// (eventApply.pullRequest), with the failures joined.
func applyPullRequest(ctx context.Context, w pullRequestWriter, settings *DeliverySettings, payload map[string]string) (bool, error) {
	wrote, failures := eventApply{pullRequestWriter: w}.pullRequest(ctx, settings, payload)
	return wrote, errors.Join(failures...)
}

func TestAMergeSupersededByReopenRecordsNoTimelineReceipt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	writer := pullRequestWriter{
		pool: pool, github: populationMergeClient(t, func() {}, nil, "non-task"),
		events: events.NewBroker(), attributor: NewAttributor(), clock: clock.Real(), deadlines: clock.Real(), log: slog.Default(),
	}
	reopen := deployMergePayload(42)
	reopen["action"], reopen["state"], reopen["merged"] = "reopened", "open", "false"
	reopen["updated_at"] = "2024-01-01T03:00:00Z"
	delete(reopen, "merged_at")
	if _, err := applyPullRequest(withDeliveryID(ctx, "reopen-42"), writer, &settings, reopen); err != nil {
		t.Fatalf("handle the later reopen: %v", err)
	}
	mergeCtx := withDeliveryID(ctx, "delivery-42")
	if stored, err := applyPullRequest(mergeCtx, writer, &settings, deployMergePayload(42)); stored || err != nil || mergeOf42Stored(t, ctx, pool) {
		t.Fatalf("the earlier close answered %t, %v, want the reopen to prevent a measured row", stored, err)
	}
	if claimed, err := effectClaimed(mergeCtx, pool, effectPullRequest); claimed || err != nil {
		t.Errorf("the earlier close has a measured-row receipt = %t, %v, want false, nil", claimed, err)
	}
}

func populationMergeClient(t *testing.T, duringRead func(), record func(*http.Request), labels ...string) *githubapp.Client {
	t.Helper()
	fake := newFakeGitHub(t)
	liveLabels := make([]map[string]string, 0, len(labels))
	for _, label := range labels {
		liveLabels = append(liveLabels, map[string]string{"name": label})
	}
	fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, _ *http.Request) {
		duringRead()
		mustEncode(t, w, map[string]any{
			"number": 42, "title": "feat: a widget", "html_url": "https://github.com/acme/widgets/pull/42",
			"user": map[string]any{"login": "octocat"}, "labels": liveLabels,
			"created_at": "2024-01-01T00:00:00Z", "merged_at": deployMergedAt,
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/42/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{"commit": map[string]any{
			"message": "feat: a widget", "author": map[string]any{"date": "2024-01-01T00:00:00Z"},
		}}})
	})
	return newAppClient(t, githubtest.Spec{Handle: fake.mux.ServeHTTP, Record: record})
}

func TestANewerSavedDeliveryIsReplayedAheadOfABatchThatKeepsFailing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	answerDeployRun900(t, fake)
	fake.handle("GET /repos/acme/widgets/actions/runs/901", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "Resource not accessible by integration", http.StatusForbidden)
	})
	refused := strings.Replace(deployRun900Payload, `"900"`, `"901"`, 1)
	for i := range owedDeliveryBatch {
		oweEnvelope(t, ctx, pool, fmt.Sprintf("%s-refused-%d", testID(t), i), deployRun900Subject, refused, "a refused read")
	}
	if _, err := pool.Exec(ctx, `update delivery_owed_envelopes set owed_since = now() - interval '1 day', next_attempt_at = now() - interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	newer := testID(t)
	oweEnvelope(t, ctx, pool, newer, deployRun900Subject, deployRun900Payload, "")
	if _, err := pool.Exec(ctx, `update delivery_owed_envelopes set owed_since = now() - interval '2 minutes', next_attempt_at = now() - interval '2 minutes' where delivery_guid = $1`, newer); err != nil {
		t.Fatal(err)
	}
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
	if runs, jobs, _ := deployRun900(t, ctx, pool); runs != 1 || jobs != 1 {
		t.Errorf("the pass stored %d runs and %d jobs of the newer saved deploy run, want 1 and 1", runs, jobs)
	}
}

func TestADeployRunWhosePayloadHoldsANulEscapeIsSavedAndReplayed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	var recovered atomic.Bool
	run := shippedRun(900)
	run["run_attempt"] = 1
	fake.handle("GET /repos/acme/widgets/actions/runs/900", func(w http.ResponseWriter, _ *http.Request) {
		if !recovered.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		mustEncode(t, w, run)
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/900/jobs", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, shippedRunJobs())
	})
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 1
	startIntake(t, newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	publishGitHubEnvelope(t, natsClient, deployRun900Subject, strings.Replace(deployRun900Payload, `}`, `,"display_title":"a\u0000b"}`, 1))
	waitFor(t, func() bool { return owedCount(t, ctx, pool) == 1 }, func() string {
		return "the envelope whose payload holds a \\u0000 escape was not saved"
	})
	awaitAcknowledged(t, natsClient)
	recovered.Store(true)
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
	if runs, jobs, _ := deployRun900(t, ctx, pool); runs != 1 || jobs != 1 || owedCount(t, ctx, pool) != 0 {
		t.Errorf("after GitHub recovered: %d runs and %d jobs stored, %d saved envelopes; want 1, 1 and 0", runs, jobs, owedCount(t, ctx, pool))
	}
}

func TestAnEnvelopeTheOwedTableRefusesIsAcknowledged(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	fake.handle("GET /repos/acme/widgets/actions/runs/900", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	})
	logs := captureIntakeLogs(t)
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 1
	tuning.headWriteRedeliverAfter = 20 * time.Millisecond
	startIntake(t, newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	if err := natsClient.Publish(contracts.Envelope{
		EventID: testID(t), Source: "github", Topic: deployRun900Subject, Payload: deployRun900Payload,
		TraceID: "test-trace", IssuedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	awaitAcknowledged(t, natsClient)
	if lost := messagesOf(logs(), eventGivenUpLine); len(lost) != 1 || lost[0]["level"] != "ERROR" || lost[0]["part"] != string(partDeployRun) {
		t.Errorf("the lines of what was given up are %v, want one ERROR of the deploy run", lost)
	}
}

// A server without the listener's CI reader still writes a saved merge's head and timeline rows,
// and keeps the saved envelope for a server that can keep the final head's CI runs, without
// failing its pass.
func TestAPassWithNoCIReaderStoresTheMergeAndKeepsItsSavedRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	answerMergedPullForReplay(t, fake, 42, "2024-01-01T02:00:00Z")
	guid := testID(t)
	oweEnvelope(t, ctx, pool, guid, "notifications.github.acme.widgets.pr.42", mergeOf42Payload, "a refused read")
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
	settings, err := GetSettings(ctx, pool)
	if err != nil || settings.LastReconcileAt == nil || settings.LastError != nil {
		t.Errorf("a pass with no CI reader did not complete: %+v, %v", settings, err)
	}
	if !mergeOf42Stored(t, ctx, pool) {
		t.Error("a pass with no CI reader did not store the saved merge's timeline row")
	}
	var attempts int
	var lastError string
	if err := pool.QueryRow(ctx, `select attempts, last_error from delivery_owed_envelopes where delivery_guid = $1`, guid).Scan(&attempts, &lastError); err != nil {
		t.Fatalf("read the saved merge still owed after replay: %v", err)
	}
	if attempts != 1 || !strings.Contains(lastError, "no reader") {
		t.Errorf("the saved merge has %d failed attempts and error %q; want one failed attempt that names the missing reader", attempts, lastError)
	}
}

// A saved merge's head row is written before the deploy repository's permission check, as the
// intake writes it; its timeline row waits for the check to pass.
func TestASavedMergeWaitsForThePermissionCheckForItsTimelineRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	answerMergedPullForReplay(t, fake, 42, "2024-01-01T02:00:00Z")
	fake.permissions["actions"] = "none"
	oweEnvelope(t, ctx, pool, testID(t), "notifications.github.acme.widgets.pr.42", mergeOf42Payload, "")
	records := newMergedHeadRecords(intakeTestClient(t), tuningFor(t).mergedHeadClock)
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).ReadMergedHeadCI(records).runOnce(ctx)
	var state string
	if err := pool.QueryRow(ctx, `select state from pull_request_heads where repo = 'acme/widgets' and number = 42`).Scan(&state); err != nil {
		t.Fatalf("read the head row of acme/widgets#42: %v", err)
	}
	if state != "merged" || mergeOf42Stored(t, ctx, pool) || owedCount(t, ctx, pool) != 1 {
		t.Fatalf("while the permission check fails: head %q, merge stored %t, %d saved envelopes; want merged, false and 1", state, mergeOf42Stored(t, ctx, pool), owedCount(t, ctx, pool))
	}
	fake.permissions["actions"] = "read"
	replayAtOnce(t, pool)
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).ReadMergedHeadCI(records).runOnce(ctx)
	if !mergeOf42Stored(t, ctx, pool) || owedCount(t, ctx, pool) != 0 {
		t.Errorf("once the check passes: merge stored %t, %d saved envelopes; want true and 0", mergeOf42Stored(t, ctx, pool), owedCount(t, ctx, pool))
	}
}

// A deploy workflow setting stored as its file name alone still names the run GitHub sends with
// the workflow's full path.
func TestADeployRunOfAWorkflowSettingStoredAsItsFileNameIsStored(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	settings.DeployWorkflowPath = "deploy.yml"
	if _, err := PutSettings(ctx, pool, settings, model.Actor{Kind: "system", ID: "delivery-test"}); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	answerDeployRun900(t, fake)
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	publishGitHubEnvelope(t, natsClient, deployRun900Subject, deployRun900Payload)
	awaitAcknowledged(t, natsClient)
	if runs, jobs, _ := deployRun900(t, ctx, pool); runs != 1 || jobs != 1 {
		t.Errorf("a run of .github/workflows/deploy.yml with the setting deploy.yml: %d runs and %d jobs stored, want 1 and 1", runs, jobs)
	}
}

func TestAMergeGitHubKeepsRefusingInAnotherRepositoryFailsNoPass(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	fake.handle("GET /repos/other/repo/pulls/7", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "Resource not accessible by integration", http.StatusForbidden)
	})
	guid := testID(t)
	oweEnvelope(t, ctx, pool, guid, "notifications.github.other.repo.pr.7", `{"kind":"pr","action":"closed","repo":"other/repo",`+
		`"number":"7","author":"octocat","state":"closed","merged":"true","merged_at":"2024-01-01T02:00:00Z",`+
		`"updated_at":"2024-01-01T02:00:00Z","head_repo":"other/repo","head_sha":"`+sha("d")+`","base_ref":"main"}`, "")
	r := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).ReadMergedHeadCI(newMergedHeadRecords(intakeTestClient(t), tuningFor(t).mergedHeadClock))
	r.runOnce(ctx)
	settings, err := GetSettings(ctx, pool)
	if err != nil || settings.LastReconcileAt == nil || settings.LastError != nil {
		t.Errorf("a merge GitHub refuses outside the deploy repository failed the pass: %+v, %v", settings, err)
	}
	r.runOnce(ctx)
	var attempts int64
	if err := pool.QueryRow(ctx, `select attempts from delivery_owed_envelopes where delivery_guid = $1`, guid).Scan(&attempts); err != nil || attempts != 1 {
		t.Errorf("after two passes the refused merge was replayed %d times, %v; want 1, the second pass waiting out its backoff", attempts, err)
	}
}

func mergeOf42Stored(t *testing.T, ctx context.Context, pool *store.Pool) bool {
	t.Helper()
	var stored bool
	if err := pool.QueryRow(ctx, `select exists (select from delivery_pull_requests where repo = 'acme/widgets' and number = 42)`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestAMisdatedReopenHoldsOffNoLaterMerge(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	answerMergedPullForReplay(t, fake, 42, "2024-01-01T02:00:00Z")
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, map[string]string{
		"kind": "pr", "action": "reopened", "repo": "acme/widgets", "number": "42", "author": "octocat",
		"state": "open", "merged": "false", "updated_at": "2999-01-01T00:00:00Z",
		"head_repo": "acme/fork", "head_sha": "cafef00d", "base_ref": "main",
	})
	awaitAcknowledged(t, natsClient)
	mergedAt := time.Now().Add(time.Minute).UTC().Format(time.RFC3339)
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, map[string]string{
		"kind": "pr", "action": "closed", "repo": "acme/widgets", "number": "42", "author": "octocat",
		"state": "closed", "merged": "true", "merged_at": mergedAt, "updated_at": mergedAt,
		"head_repo": "acme/fork", "head_sha": "cafef00d", "base_ref": "main",
	})
	awaitAcknowledged(t, natsClient)
	var stored bool
	if err := pool.QueryRow(ctx, `select exists (select from delivery_pull_requests where repo = 'acme/widgets' and number = 42)`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !stored {
		t.Error("a merge after a reopen dated in the year 2999 was not stored")
	}
}

// The listener received a misdated reopen before the merge, so the reopen retracts nothing,
// however late Dispatch handles it.
func TestAMisdatedReopenReceivedBeforeAMergeDoesNotRetractIt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	answerMergedPullForReplay(t, fake, 42, "2024-01-01T02:00:00Z")
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	mergedAt := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, map[string]string{
		"kind": "pr", "action": "closed", "repo": "acme/widgets", "number": "42", "author": "octocat",
		"state": "closed", "merged": "true", "merged_at": mergedAt, "updated_at": mergedAt,
		"head_repo": "acme/fork", "head_sha": "cafef00d", "base_ref": "main",
	})
	awaitAcknowledged(t, natsClient)
	reopen, err := json.Marshal(map[string]string{
		"kind": "pr", "action": "reopened", "repo": "acme/widgets", "number": "42", "author": "octocat",
		"state": "open", "merged": "false", "updated_at": "2999-01-01T00:00:00Z",
		"head_repo": "acme/fork", "head_sha": "cafef00d", "base_ref": "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	id := testID(t)
	if _, err := natsClient.PublishAckWithin(ctx, contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: id, Payload: string(reopen), TraceID: "test-trace",
		Topic: contracts.GithubResourceSubject("acme", "widgets", "pr", "42"), IssuedAt: time.Now().Add(-2 * time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	awaitAcknowledged(t, natsClient)
	var stored bool
	if err := pool.QueryRow(ctx, `select exists (select from delivery_pull_requests where repo = 'acme/widgets' and number = 42)`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !stored {
		t.Error("a reopen dated in the year 2999, received before the merge, retracted the merge")
	}
}

const (
	deployRun900Payload = `{"kind":"workflow","action":"completed","repo":"acme/widgets","path":".github/workflows/deploy.yml","run_id":"900","run_attempt":"1"}`
	mergeOf42Payload    = `{"kind":"pr","action":"closed","repo":"acme/widgets","number":"42","author":"octocat","state":"closed",` +
		`"merged":"true","merged_at":"2024-01-01T02:00:00Z","updated_at":"2024-01-01T02:00:00Z","head_repo":"acme/fork","head_sha":"cafef00d","base_ref":"main"}`
)

var deployRun900Subject = contracts.GithubWorkflowSubject("acme", "widgets", "deploy.yml", "completed")

func oweEnvelope(t *testing.T, ctx context.Context, pool *store.Pool, guid, subject, payload, lastError string) {
	t.Helper()
	if _, err := saveOwedEnvelope(ctx, pool, guid, subject, payload, lastError, time.Time{}); err != nil {
		t.Fatal(err)
	}
}

func answerDeployRun900(t *testing.T, fake *fakeGitHub) {
	t.Helper()
	run := shippedRun(900)
	run["run_attempt"] = 1
	fake.handle("GET /repos/acme/widgets/actions/runs/900", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, run)
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/900/jobs", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, shippedRunJobs())
	})
}

func deployRun900(t *testing.T, ctx context.Context, pool *store.Pool) (runs, jobs, elsewhere int) {
	t.Helper()
	if err := pool.QueryRow(ctx, `select
		(select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 900),
		(select count(*) from delivery_run_jobs where repo = 'acme/widgets' and run_id = 900),
		(select count(*) from delivery_runs where repo <> 'acme/widgets' and run_id = 900)`).Scan(&runs, &jobs, &elsewhere); err != nil {
		t.Fatal(err)
	}
	return runs, jobs, elsewhere
}

func owedCount(t *testing.T, ctx context.Context, pool *store.Pool) int {
	t.Helper()
	var saved int
	if err := pool.QueryRow(ctx, `select count(*) from delivery_owed_envelopes`).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	return saved
}

func wantNoneSaved(t *testing.T, ctx context.Context, pool *store.Pool, when string) {
	t.Helper()
	var saved int
	if err := pool.QueryRow(ctx, `select count(*) from delivery_owed_envelopes`).Scan(&saved); err != nil || saved != 0 {
		t.Errorf("%s: %d saved envelopes, %v; want none", when, saved, err)
	}
}

func countHandBacks(t *testing.T, ctx context.Context, pool *store.Pool, intake *Intake, observe func(handBack int32)) *atomic.Int32 {
	t.Helper()
	var handBacks atomic.Int32
	hook := func() {
		handBack := handBacks.Add(1)
		if handBack == 1 {
			wantNoneSaved(t, ctx, pool, "before the first hand-back")
		}
		if observe != nil {
			observe(handBack)
		}
	}
	waitFor(t, func() bool { return subscribedDelivery(intake) != nil },
		func() string { return "the intake did not attach its delivery handler" })
	setBeforeHandBackPublish(t, subscribedDelivery(intake), &hook)
	return &handBacks
}

func refuseFirstInsert(t *testing.T, ctx context.Context, pool *store.Pool, table string) (inserts func() (int, error)) {
	t.Helper()
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		create sequence %[1]s_test_inserts;
		create function refuse_first_%[1]s_insert() returns trigger language plpgsql as $$
		begin
			if nextval('%[1]s_test_inserts') = 1 then
				raise exception 'first %[1]s insert refused';
			end if;
			return new;
		end;
		$$;
		create trigger refuse_first_%[1]s_insert before insert on %[1]s
			for each row execute function refuse_first_%[1]s_insert()`, table)); err != nil {
		t.Fatalf("refuse the first insert into %s: %v", table, err)
	}
	return func() (int, error) {
		var count int
		err := pool.QueryRow(ctx, fmt.Sprintf(`select case when is_called then last_value else 0 end from %s_test_inserts`, table)).Scan(&count)
		return count, err
	}
}

// A PR-checks workflow setting stored as the file name of the deploy workflow names the deploy
// workflow, whose runs come from webhooks: neither the checks reconcile nor its backfill lists them.
func TestAPRChecksSettingThatNamesTheDeployWorkflowListsNoRuns(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	settings.PRChecksWorkflowPath = "deploy.yml"
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	var listings atomic.Int32
	client := newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/actions/workflows/") {
			listings.Add(1)
		}
		fake.mux.ServeHTTP(w, r)
	}})
	r := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
	if err := r.reconcileChecksWorkflow(ctx, "acme", "widgets", settings, time.Now()); err != nil {
		t.Fatal(err)
	}
	r.backfillChecksRuns(ctx, "acme", "widgets", settings, time.Now())
	if got := listings.Load(); got != 0 {
		t.Errorf("the checks reconcile and backfill sent %d workflow listings for %q, the deploy workflow %q by its file name; want none", got, settings.PRChecksWorkflowPath, settings.DeployWorkflowPath)
	}
}

func countInstallationLookups(t *testing.T, fake *fakeGitHub, lookups *atomic.Int32) *githubapp.Client {
	t.Helper()
	return newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/widgets/installation" {
			lookups.Add(1)
		}
		fake.mux.ServeHTTP(w, r)
	}})
}

package delivery

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAnIntakeBindsOnlyOnceTheSettingsCachesFirstReadHasAnswered(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": 42, "title": "feat: a widget", "html_url": "https://github.com/acme/widgets/pull/42",
			"id": testPullRequestID("acme/widgets", 42), "state": "closed", "merged": true, "updated_at": "2024-01-01T02:00:00Z",
			"user": map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": "non-task"}},
			"created_at": "2024-01-01T00:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
			"merge_commit_sha": "abc123", "additions": 10, "deletions": 2, "body": "",
			"head": map[string]any{"ref": "topic", "sha": fmt.Sprintf("%040x", 4241), "repo": headRepositoryJSON("acme/widgets")},
			"base": map[string]any{"ref": "main", "repo": map[string]any{"id": testRepositoryID("acme/widgets"), "full_name": "acme/widgets"}},
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/42/commits", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			mustEncode(t, w, []any{})
			return
		}
		mustEncode(t, w, []any{
			map[string]any{"sha": fmt.Sprintf("%040x", 4241), "commit": map[string]any{"message": "feat: a widget", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}},
		})
	})
	natsClient := intakeTestClient(t)

	stopFirst := runIntake(t, newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	stopFirst()
	first := deliveryConsumerInfo(t, natsClient)

	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds delivery_settings: %v", err)
	}
	release := sync.OnceFunc(func() { _ = holder.Rollback(context.Background()) })
	t.Cleanup(release)
	if _, err := holder.Exec(ctx, `lock table delivery_settings in access exclusive mode`); err != nil {
		t.Fatalf("lock delivery_settings: %v", err)
	}

	cache := newSettingsCache(pool, nil, tuningFor(t))
	runSettingsCache(t, cache)
	tuning := tuningFor(t)
	awaiting := make(chan uint64, 1)
	awaited := func() {
		select {
		case awaiting <- goroutinetest.ID():
		default:
		}
	}
	tuning.awaitingSettings.Store(&awaited)
	var firstTry sync.Once
	tried := make(chan bool, 1)
	attempted := func(*heldDurable) {
		firstTry.Do(func() {
			select {
			case <-cache.Read():
				tried <- true
			default:
				tried <- false
			}
		})
	}
	tuning.attempted.Store(&attempted)
	startIntake(t, newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), cache, NewAttributor()))
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, map[string]string{
		"kind": "pr", "action": "closed", "repo": "acme/widgets", "number": "42",
		"title": "feat: a widget", "author": "octocat", "url": "https://github.com/acme/widgets/pull/42",
		"merged": "true", "merge_commit_sha": "abc123", "updated_at": "2024-01-01T02:00:00Z",
		"head_sha": fmt.Sprintf("%040x", 4241), "head_ref": "topic", "head_repo": "acme/widgets", "base_ref": "main",
		"state": "closed", "merged_at": "2024-01-01T02:00:00Z",
	})
	storetest.WaitForLockWaiters(t, holder, 1)
	running := testwait.Receive(t, "the intake's Run to begin its wait for the settings cache's first read", awaiting)
	testwait.Until(t, "the intake's Run to be parked in its select on the settings cache's first read, which waits on the lock (Intake.Run)", func() (string, bool) {
		trace := goroutineTrace(running)
		switch {
		case trace == "":
			t.Fatalf("the intake's Run returned while the settings cache's first read waited on the lock (Intake.Run); its goroutine's trace is empty")
		case strings.Contains(trace, "delivery.(*heldDurable).run("):
			t.Fatalf("the intake's Run went on to its run loop (heldDurable.run) while the settings cache's first read waited on the lock (Intake.Run):\n%s", trace)
		}
		header, frames, _ := strings.Cut(trace, "\n")
		frame, _, _ := strings.Cut(frames, "\n")
		return trace, strings.Contains(header, "[select") && strings.Contains(frame, "/internal/dispatch/delivery.(*Intake).Run(")
	})
	if cache.Load() != nil {
		t.Fatalf("control: the settings cache holds %+v while its first read waits on the lock", cache.Load())
	}
	count := func() int {
		var rows int
		if err := pool.QueryRow(ctx, `select count(*) from delivery_pull_requests where repo = 'acme/widgets' and number = 42`).Scan(&rows); err != nil {
			t.Fatalf("count the delivery rows of acme/widgets#42: %v", err)
		}
		return rows
	}
	if info := deliveryConsumerInfo(t, natsClient); !info.Created.Equal(first.Created) || info.Config.DeliverSubject != first.Config.DeliverSubject ||
		info.Delivered.Consumer != first.Delivered.Consumer || count() != 0 {
		t.Fatalf("the intake took the durable over (created %s deliver subject %s, was %s %s), had %d message(s) delivered or wrote %d delivery rows while the settings cache's first read waited on the lock",
			info.Created, info.Config.DeliverSubject, first.Created, first.Config.DeliverSubject, info.Delivered.Consumer-first.Delivered.Consumer, count())
	}

	release()
	waitFor(t, func() bool { return count() == 1 }, func() string {
		return fmt.Sprintf("acme/widgets#42, merged while the settings cache's first read waited, has %d delivery rows after the read could answer, want 1: the intake handled it by no settings\n%s",
			count(), intakeStateReport(t, natsClient))
	})
	if !testwait.Receive(t, "the intake's first try for the durable", tried) {
		t.Fatal("the intake tried for the durable before the settings cache's first read had answered")
	}
}

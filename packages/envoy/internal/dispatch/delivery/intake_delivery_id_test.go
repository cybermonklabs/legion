package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func publishDelivery(t *testing.T, natsClient *envoybustest.Client, topic, delivery string, fields map[string]string) {
	t.Helper()
	payload, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("%s-%d", t.Name(), time.Now().UnixNano())
	if err := natsClient.Publish(contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: delivery, Topic: topic, Payload: string(payload),
		TraceID: id, IssuedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatalf("publish %s: %v", topic, err)
	}
}

func appliedEffects(t *testing.T, ctx context.Context, pool *store.Pool, delivery string) map[string]int {
	t.Helper()
	rows, err := pool.Query(ctx, `select effect, count(*) from applied_deliveries where delivery_id = $1 group by effect`, delivery)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	effects := map[string]int{}
	for rows.Next() {
		var effect string
		var n int
		if err := rows.Scan(&effect, &n); err != nil {
			t.Fatal(err)
		}
		effects[effect] = n
	}
	return effects
}

func count(t *testing.T, ctx context.Context, pool *store.Pool, statement string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, statement, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return n
}

func deliveryGitHub(t *testing.T, issue string, run time.Time) *fakeGitHub {
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": 42, "title": issue + ": a widget", "html_url": "https://github.com/acme/widgets/pull/42",
			"id": testPullRequestID("acme/widgets", 42), "state": "closed", "merged": true, "updated_at": "2024-01-01T02:00:00Z",
			"user": map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": "non-task"}},
			"created_at": "2024-01-01T00:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
			"merge_commit_sha": fmt.Sprintf("%040x", 4242), "additions": 10, "deletions": 2, "body": "",
			"head": map[string]any{"ref": "topic/widget", "sha": fmt.Sprintf("%040x", 4241), "repo": headRepositoryJSON("acme/widgets")},
			"base": map[string]any{"ref": "main", "repo": map[string]any{"id": testRepositoryID("acme/widgets"), "full_name": "acme/widgets"}},
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/42/commits", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			mustEncode(t, w, []any{})
			return
		}
		mustEncode(t, w, []any{map[string]any{"sha": fmt.Sprintf("%040x", 4241), "commit": map[string]any{"message": "feat: a widget", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}}})
	})
	stamp := run.UTC().Format(time.RFC3339)
	fake.handle("GET /repos/acme/widgets/actions/runs/{run_id}", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("run_id"), 10, 64)
		mustEncode(t, w, map[string]any{
			"id": id, "head_sha": fmt.Sprintf("%040x", id), "status": "completed", "conclusion": "success",
			"html_url": fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id), "head_branch": "main", "event": "push",
			"created_at": stamp, "run_started_at": stamp, "updated_at": stamp,
			"head_commit": map[string]any{"id": fmt.Sprintf("%040x", id), "message": "chore: a commit", "timestamp": stamp},
		})
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/{run_id}/jobs", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 1, "jobs": []any{map[string]any{
			"name": "widgets-release / widgets-release", "status": "completed", "conclusion": "success",
			"started_at": stamp, "completed_at": run.Add(time.Hour).UTC().Format(time.RFC3339),
		}}})
	})
	return fake
}

func TestADeliverySeenAgainWritesNoSecondEffect(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	issue := seedHeadIssue(t, ctx, pool, 950)
	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	seedDeployRun(t, ctx, pool, 76, base.Add(3*time.Hour), base.Add(4*time.Hour), DeliveryJobConclusionSuccess)
	if _, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_deploys (repo, number, merge_sha, deploy_id)
		select 'acme/widgets', 42, $1, id from deploys where run_id = 76`, fmt.Sprintf("%040x", 4242)); err != nil {
		t.Fatal(err)
	}
	seedDeployRun(t, ctx, pool, 77, base.Add(5*time.Hour), base.Add(6*time.Hour), DeliveryJobConclusionSuccess)

	fake := deliveryGitHub(t, issue, base.Add(7*time.Hour))
	var pullReads, historyPages atomic.Int32
	client := newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/acme/widgets/pulls/42":
			pullReads.Add(1)
		case r.URL.Path == "/repos/acme/widgets/pulls/42/commits" && r.URL.Query().Get("per_page") != "1",
			strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/compare/"):
			historyPages.Add(1)
		}
		fake.mux.ServeHTTP(w, r)
	}})
	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)

	merge := withTestIDs(map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets", "number": "42",
		"title": issue + ": a widget", "author": "octocat", "url": "https://github.com/acme/widgets/pull/42",
		"head_repo": "acme/widgets", "head_ref": "topic/widget", "base_ref": "main",
		"head_sha": fmt.Sprintf("%040x", 4241), "merge_commit_sha": fmt.Sprintf("%040x", 4242),
		"updated_at": "2024-01-01T02:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
	}, "acme/widgets", 42)
	run := map[string]string{
		"kind": "workflow", "action": "completed", "repo": "acme/widgets", "path": settings.DeployWorkflowPath, "run_id": "78",
	}
	prTopic := contracts.GithubResourceSubject("acme", "widgets", "pr", "42")
	runTopic := contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed")

	publishDelivery(t, natsClient, prTopic, "delivery-pr", merge)
	awaitAcknowledged(t, natsClient)
	publishDelivery(t, natsClient, runTopic, "delivery-run", run)
	awaitAcknowledged(t, natsClient)
	var written time.Time
	if err := pool.QueryRow(ctx, `select updated_at from delivery_pull_requests where repo = 'acme/widgets' and number = 42`).Scan(&written); err != nil {
		t.Fatalf("the merged pull request's row was not written: %v", err)
	}
	firstPR, firstRun := appliedEffects(t, ctx, pool, "delivery-pr"), appliedEffects(t, ctx, pool, "delivery-run")
	readsBefore, pagesBefore := pullReads.Load(), historyPages.Load()

	publishDelivery(t, natsClient, prTopic, "delivery-pr", merge)
	awaitAcknowledged(t, natsClient)
	if again := pullReads.Load() - readsBefore; again != 1 {
		t.Errorf("the merge handed over again read the pull request %d times, want once: a redelivered merge classifies the pull request again", again)
	}
	if pages := historyPages.Load() - pagesBefore; pages != 0 {
		t.Errorf("the merge handed over again read %d pages of its history, want none: the delivery stored its row the first time", pages)
	}
	publishDelivery(t, natsClient, runTopic, "delivery-run", run)
	awaitAcknowledged(t, natsClient)

	wantPR := map[string]int{
		effectPullRequestHead: 1, effectAttribution: 1, effectPullRequest: 1,
		effectDeployedEvent + " acme/widgets#42": 1, effectDeployRecorded: 1,
	}
	wantRun := map[string]int{effectRun: 1, effectRunJobs: 1, effectDeployRecorded: 1}
	for _, check := range []struct {
		delivery    string
		first, want map[string]int
	}{{"delivery-pr", firstPR, wantPR}, {"delivery-run", firstRun, wantRun}} {
		got := appliedEffects(t, ctx, pool, check.delivery)
		if fmt.Sprint(got) != fmt.Sprint(check.want) || fmt.Sprint(check.first) != fmt.Sprint(check.want) {
			t.Errorf("%s applied %v the first time and holds %v after the second, want %v once", check.delivery, check.first, got, check.want)
		}
	}
	var again time.Time
	if err := pool.QueryRow(ctx, `select updated_at from delivery_pull_requests where repo = 'acme/widgets' and number = 42`).Scan(&again); err != nil || !again.Equal(written) {
		t.Errorf("the pull request's row was written at %s and again at %s, %v: want the second hand-over to write nothing", written, again, err)
	}
	for _, effect := range []struct {
		what      string
		statement string
		args      []any
	}{
		{"pull request rows", `select count(*) from delivery_pull_requests where repo = 'acme/widgets' and number = 42`, nil},
		{"head rows", `select count(*) from pull_request_heads where repo = 'acme/widgets' and number = 42`, nil},
		{"run rows", `select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 78`, nil},
		{"attribution events", `select count(*) from events where issue_key = $1 and type = $2`, []any{issue, AttributionEventType}},
		{"issue.deployed events", `select count(*) from events where issue_key = $1 and type = $2`, []any{issue, DeployedEventType}},
		{"deploys of run 77", `select count(*) from deploys where run_id = 77`, nil},
		{"deploys of run 78", `select count(*) from deploys where run_id = 78`, nil},
	} {
		if got := count(t, ctx, pool, effect.statement, effect.args...); got != 1 {
			t.Errorf("%d %s, want 1", got, effect.what)
		}
	}
}

// TestAMergeDeliveredAgainAfterATaskLabelDeletesItsRow: the merge of #42 in the deploy repository,
// labelled non-task, stores its delivery row and claims the delivery's pull_request effect. #42 is
// then labelled task, a deploy ships it, and the same delivery comes again: it reads the pull
// request once and none of its history and deletes the row, so the deploy writes no issue.deployed.
func TestAMergeDeliveredAgainAfterATaskLabelDeletesItsRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	issue := seedHeadIssue(t, ctx, pool, 952)
	var label atomic.Value
	label.Store("non-task")
	var pullReads, historyPages atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, _ *http.Request) {
		pullReads.Add(1)
		mustEncode(t, w, map[string]any{
			"number": 42, "title": issue + ": a widget", "html_url": "https://github.com/acme/widgets/pull/42",
			"id": testPullRequestID("acme/widgets", 42), "state": "closed", "merged": true, "updated_at": "2024-01-01T02:00:00Z",
			"user": map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": label.Load()}},
			"created_at": "2024-01-01T00:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
			"merge_commit_sha": fmt.Sprintf("%040x", 4242), "additions": 10, "deletions": 2, "body": "",
			"head": map[string]any{"ref": "topic/widget", "sha": fmt.Sprintf("%040x", 4241), "repo": headRepositoryJSON("acme/widgets")},
			"base": map[string]any{"ref": "main", "repo": map[string]any{"id": testRepositoryID("acme/widgets"), "full_name": "acme/widgets"}},
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/42/commits", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("per_page") != "1" {
			historyPages.Add(1)
		}
		mustEncode(t, w, []any{map[string]any{"sha": fmt.Sprintf("%040x", 4241), "commit": map[string]any{"message": "feat: a widget", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}}})
	})
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		historyPages.Add(1)
		http.NotFound(w, r)
	})
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	payload, err := json.Marshal(withTestIDs(map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets", "number": "42",
		"title": issue + ": a widget", "author": "octocat", "url": "https://github.com/acme/widgets/pull/42",
		"head_repo": "acme/widgets", "head_ref": "topic/widget", "base_ref": "main",
		"head_sha": fmt.Sprintf("%040x", 4241), "merge_commit_sha": fmt.Sprintf("%040x", 4242),
		"updated_at": "2024-01-01T02:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
	}, "acme/widgets", 42))
	if err != nil {
		t.Fatal(err)
	}
	merge := &contracts.Envelope{SourceEventID: "merge", Payload: string(payload)}
	if _, err := intake.route(ctx, &settings, merge); err != nil {
		t.Fatalf("the merge of #42: %v", err)
	}
	if n := count(t, ctx, pool, `select count(*) from delivery_pull_requests where repo = 'acme/widgets' and number = 42 and issue_key = $1`, issue); n != 1 {
		t.Fatalf("the merge of #42 stored %d delivery rows credited to %s, want 1", n, issue)
	}
	if claims := appliedEffects(t, ctx, pool, "merge")[effectPullRequest]; claims != 1 {
		t.Fatalf("the merge of #42 claimed its pull_request effect %d times, want once", claims)
	}

	label.Store("task")
	merged := time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC)
	seedDeployRun(t, ctx, pool, 79, merged.Add(time.Hour), merged.Add(70*time.Minute), DeliveryJobConclusionSuccess)
	if _, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_deploys (repo, number, merge_sha, deploy_id)
		select 'acme/widgets', 42, $1, id from deploys where run_id = 79`, fmt.Sprintf("%040x", 4242)); err != nil {
		t.Fatal(err)
	}
	readsBefore, pagesBefore := pullReads.Load(), historyPages.Load()
	if _, err := intake.route(ctx, &settings, merge); err != nil {
		t.Fatalf("the merge of #42 delivered again: %v", err)
	}
	if again := pullReads.Load() - readsBefore; again != 1 {
		t.Errorf("the merge delivered again read the pull request %d times, want once: that read finds the task label", again)
	}
	if pages := historyPages.Load() - pagesBefore; pages != 0 {
		t.Errorf("the merge delivered again read %d pages of its history, want none", pages)
	}
	if n := count(t, ctx, pool, `select count(*) from delivery_pull_requests where repo = 'acme/widgets' and number = 42`); n != 0 {
		t.Errorf("#42, labelled task since its merge, keeps %d delivery rows after the merge is delivered again, want none: a task pull request is outside the population", n)
	}
	if written, err := RecordDeployedEvents(ctx, pool, settings, events.NewBroker()); err != nil || written != 0 {
		t.Errorf("the issue.deployed pass after the deploy that ships #42 wrote %d events, %v; want none", written, err)
	}
	if n := count(t, ctx, pool, `select count(*) from events where issue_key = $1 and type = $2`, issue, DeployedEventType); n != 0 {
		t.Errorf("%s carries %d issue.deployed events, want none", issue, n)
	}
}

func TestAFailedApplyLeavesNoMarkerAndIsAppliedAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	issue := seedHeadIssue(t, ctx, pool, 951)
	fake := deliveryGitHub(t, issue, time.Date(2024, 1, 1, 7, 0, 0, 0, time.UTC))
	intake := newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	payload, err := json.Marshal(withTestIDs(map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets", "number": "42",
		"title": issue + ": a widget", "author": "octocat", "url": "https://github.com/acme/widgets/pull/42",
		"head_repo": "acme/widgets", "head_ref": "topic/widget", "base_ref": "main",
		"head_sha": fmt.Sprintf("%040x", 4241), "merge_commit_sha": fmt.Sprintf("%040x", 4242),
		"updated_at": "2024-01-01T02:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
	}, "acme/widgets", 42))
	if err != nil {
		t.Fatal(err)
	}

	restore := withoutBranchCommits(t, ctx, pool)
	if _, err := intake.route(ctx, nil, &contracts.Envelope{SourceEventID: "delivery-failed", Payload: string(payload)}); err == nil {
		t.Fatal("the head write succeeded with no branch_commits table to seed")
	}
	if effects := appliedEffects(t, ctx, pool, "delivery-failed"); len(effects) != 0 {
		t.Fatalf("a failed apply recorded the effects %v", effects)
	}
	if heads := count(t, ctx, pool, `select count(*) from pull_request_heads where number = 42`); heads != 0 {
		t.Fatalf("a failed apply stored %d head rows", heads)
	}
	restore()

	if _, err := intake.route(ctx, nil, &contracts.Envelope{SourceEventID: "delivery-failed", Payload: string(payload)}); err != nil {
		t.Fatalf("the delivery handed back: %v", err)
	}
	if effects := appliedEffects(t, ctx, pool, "delivery-failed"); effects[effectPullRequestHead] != 1 {
		t.Fatalf("the delivery handed back recorded %v, want its head written once", effects)
	}
	if heads := count(t, ctx, pool, `select count(*) from pull_request_heads where number = 42`); heads != 1 {
		t.Fatalf("the delivery handed back stored %d head rows, want 1", heads)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheAppliedDeliveriesOlderThanSevenDaysArePruned(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Now()
	for _, applied := range []struct {
		delivery string
		at       time.Time
	}{{"old", now.Add(-AppliedDeliveriesKept - time.Hour)}, {"recent", now.Add(-AppliedDeliveriesKept + time.Hour)}} {
		if _, err := pool.Exec(ctx, `insert into applied_deliveries (delivery_id, effect, applied_at) values ($1, $2, $3)`,
			applied.delivery, effectRun, applied.at); err != nil {
			t.Fatal(err)
		}
	}
	pruned, err := PruneAppliedDeliveries(ctx, pool, now.Add(-AppliedDeliveriesKept))
	if err != nil || pruned != 1 {
		t.Fatalf("the prune deleted %d records, %v: want the one older than %s", pruned, err, AppliedDeliveriesKept)
	}
	if left := appliedEffects(t, ctx, pool, "recent"); left[effectRun] != 1 {
		t.Fatalf("the recent record is gone: %v", left)
	}
}

func TestCIReceiptPruneKeepsOnlyReplayableOrUnresolvedDebt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Now()
	sha := repairSHA(98)
	for _, row := range []struct {
		id      string
		age     time.Duration
		covered bool
	}{
		{"old-matched-raw", 8 * 24 * time.Hour, false},
		{"old-unresolved", 8 * 24 * time.Hour, false},
		{"old-applied-answer", 8 * 24 * time.Hour, true},
		{"past-receipt-window-applied-answer", contracts.GitHubCIReceiptTTL + time.Hour, true},
		{"live-applied-answer", 2 * time.Hour, true},
		{"live-matched-raw", 2 * time.Hour, false},
	} {
		var answered int64
		if row.covered {
			answered = 1
		}
		if _, err := pool.Exec(ctx, `insert into ci_receipt_debts
			(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, received_at, answered_through)
			values ($1, 1, $2, 'check_run', 91, '', 0, $3, 1, 1, $4, $5)`,
			repairRepo, sha, row.id, now.Add(-row.age), answered); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `insert into applied_deliveries (delivery_id, effect, applied_at)
		values ('old-matched-raw', 'ci_check_run', $1), ('live-matched-raw', 'ci_check_run', $1)`, now.Add(-8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, err := PruneAppliedDeliveries(ctx, pool, now.Add(-AppliedDeliveriesKept)); err != nil || got != 2 {
		t.Fatalf("pruned %d old claims, %v; want 2", got, err)
	}
	rows, err := pool.Query(ctx, `select delivery_guid from ci_receipt_debts order by delivery_guid`)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(left, []string{"live-applied-answer", "live-matched-raw", "old-unresolved"}) {
		t.Fatalf("retained debts = %v, %v; want only receipts still replayable or unresolved", left, err)
	}
	if gaps := count(t, ctx, pool, `select count(*) from ci_receipt_uncovered`); gaps != 1 {
		t.Fatalf("uncovered debts = %d; want only the originally unresolved receipt", gaps)
	}
}

func TestAReconcilePassDiscardsTheReceiptsOfAppliedMessages(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for i, row := range []struct {
		id      string
		applied string
	}{{"applied", "1 minute"}, {"waits", ""}, {"applied-too-long-ago-to-outlive-its-receipt", "97 hours"}} {
		if _, err := pool.Exec(ctx, `insert into ci_receipt_debts
			(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, received_at)
			values ($1, 1, $2, 'check_run', $3, '', 0, $4, 1, 1, now())`, repairRepo, repairSHA(98), 91+i, row.id); err != nil {
			t.Fatal(err)
		}
		if row.applied == "" {
			continue
		}
		if _, err := pool.Exec(ctx, `insert into applied_deliveries (delivery_id, effect, applied_at)
			values ($1, 'ci_check_run', now() - $2::text::interval)`, row.id, row.applied); err != nil {
			t.Fatal(err)
		}
	}
	NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
	rows, err := pool.Query(ctx, `select delivery_guid from ci_receipt_debts order by object_id`)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if want := []string{"waits", "applied-too-long-ago-to-outlive-its-receipt"}; err != nil || !slices.Equal(left, want) {
		t.Fatalf("the pass kept %v, %v; want %v", left, err, want)
	}
}

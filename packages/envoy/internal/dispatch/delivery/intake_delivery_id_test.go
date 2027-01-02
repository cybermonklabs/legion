package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func deliveryGitHub(t *testing.T) *fakeGitHub {
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/42/commits", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			mustEncode(t, w, []any{})
			return
		}
		mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "feat: a widget", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}}})
	})
	return fake
}

func TestADeliverySeenAgainWritesNoSecondEffect(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 950)
	fake := deliveryGitHub(t)
	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), NewAttributor())
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)

	merge := withTestIDs(map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets", "number": "42",
		"title": issue + ": a widget", "author": "octocat", "url": "https://github.com/acme/widgets/pull/42",
		"head_repo": "acme/widgets", "head_ref": "topic/widget", "base_ref": "main",
		"head_sha": fmt.Sprintf("%040x", 4241), "merge_commit_sha": fmt.Sprintf("%040x", 4242),
		"updated_at": "2024-01-01T02:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
	}, "acme/widgets", 42)
	prTopic := contracts.GithubResourceSubject("acme", "widgets", "pr", "42")
	headVersion := func() string {
		t.Helper()
		var version string
		if err := pool.QueryRow(ctx, `select xmin::text from pull_request_heads where repo = 'acme/widgets' and number = 42`).Scan(&version); err != nil {
			t.Fatalf("read the version of the merged pull request's head row: %v", err)
		}
		return version
	}

	publishDelivery(t, natsClient, prTopic, "delivery-pr", merge)
	awaitAcknowledged(t, natsClient)
	written, first := headVersion(), appliedEffects(t, ctx, pool, "delivery-pr")

	publishDelivery(t, natsClient, prTopic, "delivery-pr", merge)
	awaitAcknowledged(t, natsClient)

	want := map[string]int{effectPullRequestHead: 1, effectAttribution: 1}
	if got := appliedEffects(t, ctx, pool, "delivery-pr"); !maps.Equal(got, want) || !maps.Equal(first, want) {
		t.Errorf("the delivery applied %v the first time and holds %v after the second, want %v once", first, got, want)
	}
	if again := headVersion(); again != written {
		t.Errorf("the pull request's head row was written by transaction %s and again by %s: want the second hand-over to write nothing", written, again)
	}
	for _, effect := range []struct {
		what      string
		statement string
		args      []any
	}{
		{"head rows", `select count(*) from pull_request_heads where repo = 'acme/widgets' and number = 42`, nil},
		{"attribution events", `select count(*) from events where issue_key = $1 and type = $2`, []any{issue, model.IssuePullRequestAttributionChanged.Type()}},
	} {
		if got := count(t, ctx, pool, effect.statement, effect.args...); got != 1 {
			t.Errorf("%d %s, want 1", got, effect.what)
		}
	}
}

func TestAFailedApplyLeavesNoMarkerAndIsAppliedAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 951)
	fake := deliveryGitHub(t)
	intake := newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), NewAttributor())
	payload, err := json.Marshal(map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets", "number": "42",
		"title": issue + ": a widget", "author": "octocat", "url": "https://github.com/acme/widgets/pull/42",
		"head_repo": "acme/widgets", "head_ref": "topic/widget", "base_ref": "main",
		"head_sha": fmt.Sprintf("%040x", 4241), "merge_commit_sha": fmt.Sprintf("%040x", 4242),
		"updated_at": "2024-01-01T02:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}

	allow := refuseBranchCommits(t, ctx, pool)
	failures := intake.route(ctx, &contracts.Envelope{SourceEventID: "delivery-failed", Payload: string(payload)})
	if err := joined(failures); err == nil || !strings.Contains(err.Error(), branchCommitsRefusal) {
		t.Fatalf("the head write whose branch seed was refused answered %v, want that refusal", err)
	}
	if effects := appliedEffects(t, ctx, pool, "delivery-failed"); len(effects) != 0 {
		t.Fatalf("a failed apply recorded the effects %v", effects)
	}
	if heads := count(t, ctx, pool, `select count(*) from pull_request_heads where number = 42`); heads != 0 {
		t.Fatalf("a failed apply stored %d head rows", heads)
	}
	allow()

	if err := intake.route(ctx, &contracts.Envelope{SourceEventID: "delivery-failed", Payload: string(payload)}); err != nil {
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
			applied.delivery, effectPullRequestHead, applied.at); err != nil {
			t.Fatal(err)
		}
	}
	pruned, err := PruneAppliedDeliveries(ctx, pool, now.Add(-AppliedDeliveriesKept))
	if err != nil || pruned != 1 {
		t.Fatalf("the prune deleted %d records, %v: want the one older than %s", pruned, err, AppliedDeliveriesKept)
	}
	if left := appliedEffects(t, ctx, pool, "recent"); left[effectPullRequestHead] != 1 {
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

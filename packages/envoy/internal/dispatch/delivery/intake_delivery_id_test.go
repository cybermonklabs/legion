package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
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

func deliveryGitHub(t *testing.T, issue string, run time.Time) *fakeGitHub {
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": 42, "title": issue + ": a widget", "html_url": "https://github.com/acme/widgets/pull/42",
			"user": map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": "non-task"}},
			"created_at": "2024-01-01T00:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
			"merge_commit_sha": fmt.Sprintf("%040x", 4242), "additions": 10, "deletions": 2, "body": "",
			"head": map[string]any{"ref": "topic/widget"},
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/42/commits", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			mustEncode(t, w, []any{})
			return
		}
		mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "feat: a widget", "author": map[string]any{"date": "2024-01-01T00:00:00Z"}}}})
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
	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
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

	publishDelivery(t, natsClient, prTopic, "delivery-pr", merge)
	awaitAcknowledged(t, natsClient)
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
	if err := pool.QueryRow(ctx, `select updated_at from delivery_pull_requests where repo = 'acme/widgets' and number = 42`).Scan(&again); err != nil || !again.After(written) {
		t.Errorf("replay left the measured row at %s, %v, want it refreshed after %s by the live classification", again, err, written)
	}
	for _, effect := range []struct {
		what      string
		statement string
		args      []any
	}{
		{"pull request rows", `select count(*) from delivery_pull_requests where repo = 'acme/widgets' and number = 42`, nil},
		{"head rows", `select count(*) from pull_request_heads where repo = 'acme/widgets' and number = 42`, nil},
		{"run rows", `select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 78`, nil},
		{"attribution events", `select count(*) from events where issue_key = $1 and type = $2`, []any{issue, model.IssuePullRequestAttributionChanged.Type()}},
		{"issue.deployed events", `select count(*) from events where issue_key = $1 and type = $2`, []any{issue, model.IssueDeployed.Type()}},
		{"deploys of run 77", `select count(*) from deploys where run_id = 77`, nil},
		{"deploys of run 78", `select count(*) from deploys where run_id = 78`, nil},
	} {
		if got := count(t, ctx, pool, effect.statement, effect.args...); got != 1 {
			t.Errorf("%d %s, want 1", got, effect.what)
		}
	}
}

func TestAFailedApplyLeavesNoMarkerAndIsAppliedAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	issue := seedHeadIssue(t, ctx, pool, 951)
	fake := deliveryGitHub(t, issue, time.Date(2024, 1, 1, 7, 0, 0, 0, time.UTC))
	intake := newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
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

// An answered receipt row in one copy stream epoch settles the same delivery's receipt of the same status
// context in another epoch where its answer proves that receipt's status version, as finishReceipt's
// version rule reads an answer (ci_receipt_uncovered, 20270102010810). At 72 hours the prune takes the
// answers and the receipts they settle, and keeps each receipt no answer settles: an older answer, a lower
// id in the same second, another context.
// Mutants: the view's other-epoch clause dropped (all six receipts of epoch 1 owed; fails); an answer of
// another context settling (other-context settled; fails); a same-second answer with a lower id settling
// (lower-ID settled; fails); the prune keeping a proof whose receipt the view settles (fails).
func TestCIReceiptPruneKeepsEveryReceiptNoAnswerOfAnotherEpochSettles(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Now().UTC()
	received := now.Add(-contracts.GitHubCIReceiptTTL - time.Hour)
	created := received.Truncate(time.Second)
	for _, tc := range []struct {
		delivery, proofContext string
		proofAt                time.Time
		proofID                *int64
	}{
		{"newer-second", "ci/rollover", created.Add(time.Second), nil},
		{"sufficient-ID", "ci/rollover", created, new(int64(34))},
		{"lower-ID", "ci/rollover", created, new(int64(32))},
		{"absent-ID", "ci/rollover", created, nil},
		{"older-second", "ci/rollover", created.Add(-time.Second), new(int64(100))},
		{"other-context", "ci/other", created.Add(time.Second), nil},
	} {
		if _, err := pool.Exec(ctx, `insert into ci_receipt_debts
			(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch,
				raw_seq, received_at, answered_through, status_created_at, status_id,
				answered_status_created_at, answered_status_id, raw_stream)
			values ($1,1,$2,'status',0,'ci/rollover',0,$3,1,1,$4,0,$5,33,null,null,'ENVOY_CI_COPIES'),
			       ($1,1,$2,'status',0,$6,0,$3,2,1,$4,1,null,null,$7,$8,'ENVOY_CI_COPIES')`,
			repairRepo, repairSHA(98), tc.delivery, received, created, tc.proofContext, tc.proofAt, tc.proofID); err != nil {
			t.Fatal(err)
		}
	}
	rowsOf := func(from string, epoch int) []string {
		t.Helper()
		rows, err := pool.Query(ctx, `select delivery_guid from `+from+` where stream_epoch = $1 order by delivery_guid`, epoch)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	owed := []string{"lower-ID", "older-second", "other-context"}
	if got := rowsOf("ci_receipt_uncovered", 1); !slices.Equal(got, owed) {
		t.Fatalf("before the prune the owed receipts of epoch 1 are %v; want %v, whose version no answer of epoch 2 proves", got, owed)
	}
	if _, err := PruneAppliedDeliveries(ctx, pool, now.Add(-AppliedDeliveriesKept)); err != nil {
		t.Fatal(err)
	}
	if got := rowsOf("ci_receipt_debts", 2); len(got) != 0 {
		t.Errorf("the prune kept the answers %v of epoch 2; want none, since each receipt an answer proves is settled", got)
	}
	if got := rowsOf("ci_receipt_debts", 1); !slices.Equal(got, owed) {
		t.Errorf("after the prune the receipts of epoch 1 are %v; want the owed ones %v, and none that an answer settled", got, owed)
	}
	if got := rowsOf("ci_receipt_uncovered", 1); !slices.Equal(got, owed) {
		t.Errorf("after the prune the owed receipts of epoch 1 are %v; want %v", got, owed)
	}
}

// A receipt stored before its copy, with no copy accepted (copy_seq 0), holds its context in
// ci_receipt_uncovered at any age until its row goes; the view reads no clock. Prune removes it 72 hours
// (contracts.GitHubCIReceiptTTL) after it was stored, also while it holds, where main's release stores no
// receipt for a copy that the broker never accepted, and keeps a younger one. A receipt that names its
// accepted copy holds its context at any age until the copy is applied, as main's does, so prune keeps it.
// TestThePruneEndsAFirstReceiptsHoldAt72HoursAndMarksItsHead checks the marks of that commit.
// Mutants: prune keeps a receipt with no accepted copy while it holds ("old" is kept; fails); prune
// also removes a receipt that names its copy ("old-exact" is pruned; fails).
func TestCIReceiptPruneRemovesAReceiptWithNoAcceptedCopyAt72Hours(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	now := time.Now().UTC()
	for _, row := range []struct {
		delivery string
		received time.Time
		copySeq  int64
	}{
		{"young", now.Add(-contracts.GitHubCIReceiptTTL + time.Hour), 0},
		{"old", now.Add(-contracts.GitHubCIReceiptTTL - time.Hour), 0},
		{"old-exact", now.Add(-contracts.GitHubCIReceiptTTL - time.Hour), 7},
	} {
		exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch,
				raw_seq, received_at, raw_stream, copy_seq)
			values ($1, 1, $2, 'status', 0, 'ci/held', 0, $3, 2, 5, $4, 'ENVOY_CI_COPIES', $5)`,
			repairRepo, repairSHA(97), row.delivery, row.received, row.copySeq)
	}
	if got := count(t, ctx, pool, `select count(*) from ci_receipt_uncovered where delivery_guid in ('young', 'old-exact')`); got != 2 {
		t.Fatalf("control: ci_receipt_uncovered holds %d of the young receipt and the one that names its copy; want 2", got)
	}
	if _, err := PruneAppliedDeliveries(ctx, pool, now.Add(-AppliedDeliveriesKept)); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(ctx, `select delivery_guid from ci_receipt_debts order by delivery_guid`)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(left, []string{"old-exact", "young"}) {
		t.Fatalf("retained receipts = %v, %v; want the ones that still hold their context", left, err)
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

// An answer a build before this one applies during the roll marks no row: the view reads the
// delivery's answered row as settling its sibling in the replaced copy stream incarnation. The
// prune removes that answered row once it is past the receipt window, and the delete marks the
// delivery's rows in the other incarnations (ci_receipt_debts_settle), so the sibling stays covered
// without it.
// Mutants: no delete trigger (the sibling reads uncovered; fails); a trigger that marks the rows of
// the object whatever their delivery (other@6 reads marked and covered; fails); a trigger that marks
// for an unanswered row it deletes (applied@6 reads marked; fails).
func TestThePruneSettlesADeliveryWhoseAnsweredRowItRemoves(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Now()
	sha := repairSHA(97)
	for _, row := range []struct {
		id       string
		epoch    int64
		rawSeq   int64
		answered int64
		age      time.Duration
	}{
		{"rolled", 5, 1, 1, contracts.GitHubCIReceiptTTL + time.Hour},
		{"rolled", 6, 2, 0, 2 * time.Hour},
		{"other", 5, 3, 0, contracts.GitHubCIReceiptTTL + time.Hour},
		{"other", 6, 4, 0, 2 * time.Hour},
		{"applied", 5, 5, 0, contracts.GitHubCIReceiptTTL + time.Hour},
		{"applied", 6, 6, 0, 2 * time.Hour},
	} {
		if _, err := pool.Exec(ctx, `insert into ci_receipt_debts
			(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, received_at, answered_through)
			values ($1, 1, $2, 'status', 0, 'ci/x', 0, $3, $4, $5, $6, $7)`,
			repairRepo, sha, row.id, row.epoch, row.rawSeq, now.Add(-row.age), row.answered); err != nil {
			t.Fatal(err)
		}
	}
	// The applied delivery's rows are covered by its application, not by an answer, so the prune
	// deletes its expired row, which is unanswered, and that delete marks nothing.
	if _, err := pool.Exec(ctx, `insert into applied_deliveries (delivery_id, effect, applied_at) values ('applied', 'ci_status', $1)`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := PruneAppliedDeliveries(ctx, pool, now.Add(-AppliedDeliveriesKept)); err != nil {
		t.Fatal(err)
	}
	var settled string
	if err := pool.QueryRow(ctx, `select coalesce(string_agg(delivery_guid || '@' || stream_epoch, ' ' order by delivery_guid, stream_epoch), '')
		from ci_receipt_debts where head_sha = $1 and delivery_settled_at is not null`, sha).Scan(&settled); err != nil {
		t.Fatal(err)
	}
	var applied int
	if err := pool.QueryRow(ctx, `select count(*) from ci_receipt_debts where head_sha = $1 and delivery_guid = 'applied'`, sha).Scan(&applied); err != nil || applied != 1 {
		t.Fatalf("control: the prune left %d rows of the applied delivery (%v), want its unexpired row alone", applied, err)
	}
	if settled != "rolled@6" {
		t.Errorf("the prune marked %q settled, want the row of the delivery whose answered row it removed", settled)
	}
	var uncovered string
	if err := pool.QueryRow(ctx, `select coalesce(string_agg(delivery_guid || '@' || stream_epoch, ' ' order by delivery_guid, stream_epoch), '')
		from ci_receipt_uncovered where head_sha = $1`, sha).Scan(&uncovered); err != nil {
		t.Fatal(err)
	}
	if uncovered != "other@5 other@6" {
		t.Errorf("after the prune the uncovered receipts are %q, want the unanswered delivery's rows alone", uncovered)
	}
}

// A build before this one learns a status version from a second receipt without taking back the mark
// of a row that named none (cievents.learnReceipt). The trigger ci_receipt_debts_unsettle takes it back
// for such a writer too: the learned version is owed where no row of the delivery in another
// incarnation settles it, and stays settled where an answered row proves it or a marked row names it.
// Mutants: no trigger (newer@2 stays marked; fails); a trigger that takes back every mark (proved@2 or
// named@2 reads unmarked; fails).
func TestAVersionAnOldBuildLearnsTakesBackTheMarkItDoesNotProve(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	sha := repairSHA(96)
	created := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	for _, row := range []struct {
		delivery         string
		answered, marked bool
		at               *time.Time
		id               *int64
		answeredID       *int64
	}{
		{delivery: "newer", answered: true, at: &created, id: new(int64(5)), answeredID: new(int64(5))},
		{delivery: "proved", answered: true, at: &created, id: new(int64(5)), answeredID: new(int64(9))},
		{delivery: "named", marked: true, at: &created, id: new(int64(7))},
	} {
		var answeredAt *time.Time
		through := 0
		if row.answered {
			answeredAt, through = &created, 1
		}
		if _, err := pool.Exec(ctx, `insert into ci_receipt_debts
			(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, received_at,
				answered_through, status_created_at, status_id, answered_status_created_at, answered_status_id, delivery_settled_at)
			values ($1, 1, $2, 'status', 0, 'ci/x', 0, $3, 1, 1, now(), $4, $5, $6, $7, $8, case when $9 then now() end),
			       ($1, 1, $2, 'status', 0, 'ci/x', 0, $3, 2, 1, now(), 0, null, null, null, null, now())`,
			repairRepo, sha, row.delivery, through, row.at, row.id, answeredAt, row.answeredID, row.marked); err != nil {
			t.Fatal(err)
		}
	}
	learn := func(delivery string, id int64, at time.Time) {
		t.Helper()
		if _, err := pool.Exec(ctx, `update ci_receipt_debts set status_created_at = coalesce(status_created_at, $3),
				status_id = coalesce(status_id, $4)
			where head_sha = $1 and delivery_guid = $2 and stream_epoch = 2`, sha, delivery, at, id); err != nil {
			t.Fatal(err)
		}
	}
	learn("newer", 6, created)
	learn("proved", 8, created)
	learn("named", 7, created)
	var marked string
	if err := pool.QueryRow(ctx, `select coalesce(string_agg(delivery_guid || '@' || stream_epoch, ' ' order by delivery_guid, stream_epoch), '')
		from ci_receipt_debts where head_sha = $1 and delivery_settled_at is not null`, sha).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if marked != "named@1 named@2 proved@2" {
		t.Errorf("after an old build learned the versions, the marked rows are %q; want newer@2 owed (status 6 above the proved 5), "+
			"proved@2 kept by the answer that proved 9 and named@2 kept by its marked sibling of the same version", marked)
	}
}

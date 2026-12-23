package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// publishDelivery publishes one envelope of GitHub's delivery on topic, a new message each time:
// the same delivery seen again, as NATS's redelivery or Dispatch's redelivery sweep hands it back.
func publishDelivery(t *testing.T, natsClient *bus.Client, topic, delivery string, fields map[string]string) string {
	t.Helper()
	payload, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("%s-%d", t.Name(), time.Now().UnixNano())
	if err := natsClient.Publish(contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: delivery, Topic: topic, Payload: string(payload),
		TraceID: id, IssuedAt: time.Now().Unix(),
	}); err != nil {
		t.Fatalf("publish %s: %v", topic, err)
	}
	return id
}

// appliedEffects is each effect stored for delivery, with its count.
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

// count answers the one count statement reads.
func count(t *testing.T, ctx context.Context, pool *store.Pool, statement string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, statement, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return n
}

// deliveryGitHub is the GitHub of a merged pull request acme/widgets#42 whose title names issue,
// and of a deploy run 78 on main whose production job succeeded.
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

// TestADeliverySeenAgainWritesNoSecondEffect: a merged pull request's delivery and a deploy run's
// delivery, each handed to the intake twice, write each effect once: the pull request's head row
// and its attribution event, its delivery row, its issue.deployed, the deploys recorded after it,
// the run and its jobs. The second hand-over of a delivery writes nothing: the pull request's row
// keeps the time of its first write.
func TestADeliverySeenAgainWritesNoSecondEffect(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	issue := seedHeadIssue(t, ctx, pool, 950)
	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	// A deploy the delivery timeline recorded before, which a stored attribution names as the one
	// that shipped #42, and a production run it has not recorded yet.
	seedDeployRun(t, ctx, pool, 76, base.Add(3*time.Hour), base.Add(4*time.Hour), DeliveryJobConclusionSuccess)
	if _, err := RecordProductionDeploys(ctx, pool, settings); err != nil {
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

	merge := map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets", "number": "42",
		"title": issue + ": a widget", "author": "octocat", "url": "https://github.com/acme/widgets/pull/42",
		"head_repo": "acme/widgets", "head_ref": "topic/widget", "base_ref": "main",
		"head_sha": fmt.Sprintf("%040x", 4241), "merge_commit_sha": fmt.Sprintf("%040x", 4242),
		"updated_at": "2024-01-01T02:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
	}
	run := map[string]string{
		"kind": "workflow", "action": "completed", "repo": "acme/widgets", "path": settings.DeployWorkflowPath, "run_id": "78",
	}
	prTopic := contracts.GithubResourceSubject("acme", "widgets", "pr", "42")
	runTopic := contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed")

	// The run's delivery follows the pull request's, so each records a deploy of its own: the
	// pull request's records run 77, and the run's records run 78. A record that finds no deploy
	// to write writes nothing and leaves no marker.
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

func TestGitHubIntakeKeepsTheAttributionOfTheExactDelivery(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	first := seedHeadIssue(t, ctx, pool, 953)
	later := seedHeadIssue(t, ctx, pool, 954)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	broker := events.NewBroker()
	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
		broker, loadedSettingsCache(t, ctx, pool), NewAttributor())
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)

	const sha = "3333333333333333333333333333333333333333"
	at := time.Now().UTC().Truncate(time.Second)
	sequences := make(map[string]uint64)
	publish := func(id, action string, number int, branch string, cut bool, at time.Time) string {
		t.Helper()
		topic := contracts.GithubResourceSubject("acme", "widgets", "pr", strconv.Itoa(number))
		eventID := publishDelivery(t, natsClient, topic, id, map[string]string{
			"kind": "pr", "action": action, "merged": "false", "repo": "acme/widgets", "number": strconv.Itoa(number),
			"head_repo": "acme/widgets", "head_ref": branch, "base_ref": "main", "head_sha": sha,
			"title": "Implement a widget", "url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
			"updated_at": at.Format(time.RFC3339), "body_truncated": strconv.FormatBool(cut),
		})
		awaitAcknowledged(t, natsClient)
		stored, err := natsClient.LastStoredMessage(ctx, topic)
		if err != nil {
			t.Fatalf("read the stored notification: %v", err)
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(stored.Data, &envelope); err != nil || envelope.EventID != eventID {
			t.Fatalf("stored event ID = %q, error %v; want %q", envelope.EventID, err, eventID)
		}
		sequences[eventID] = stored.Sequence
		return eventID
	}
	// Neither the unchanged owner nor an explicitly unowned PR creates an attribution
	// move. The applied receipt, not the existence of a move, must carry these answers.
	opened := publish("owner-opened", "opened", 42, "legion/"+first, false, at)
	unchanged := publish("owner-unchanged", "edited", 42, "legion/"+first, false, at.Add(time.Second))
	unowned := publish("owner-unowned", "opened", 43, "legion/HEAD-99999", false, at)
	unread := publish("owner-unread", "opened", 44, "legion/"+first, true, at)
	for _, tc := range []struct {
		number   int
		complete bool
	}{{43, true}, {44, false}} {
		var complete bool
		var issue *string
		if err := pool.QueryRow(ctx, `select attribution_complete, issue_key
			from pull_request_heads where repo = 'acme/widgets' and number = $1`, tc.number).Scan(&complete, &issue); err != nil {
			t.Fatalf("read attribution of #%d: %v", tc.number, err)
		}
		if complete != tc.complete || issue != nil {
			t.Fatalf("attribution of #%d = complete:%t issue:%v; want complete:%t and no issue",
				tc.number, complete, issue, tc.complete)
		}
	}
	if got := attributionEvents(t, ctx, pool, first); len(got) != 1 {
		t.Errorf("first issue has %d attribution moves before the reassignment; want just the opening", len(got))
	}
	head := attributedHeadRow(42, &later, sourceBranch)
	head.HeadSHA = sha
	movedAt := at.Add(2 * time.Second)
	head.EventAt = &movedAt
	if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatalf("reassign the same pull request and head: %v", err)
	}
	if got := readHead(t, ctx, pool, "acme/widgets", 42); got.HeadSHA != sha || got.IssueKey == nil || *got.IssueKey != later {
		t.Fatalf("current pull request head = %+v; want %s attributed to %s", got, sha, later)
	}
	type owner struct{ event, kind, project, issue string }
	duplicate := publish("owner-opened", "opened", 42, "legion/"+later, false, at.Add(3*time.Second))
	if sequences[duplicate] <= sequences[opened] {
		t.Fatal("the duplicate must have its own later stream position")
	}
	for _, tc := range []struct {
		delivery string
		want     owner
	}{
		{"owner-opened", owner{opened, "issue", "DLVY", first}},
		{"owner-unchanged", owner{unchanged, "issue", "DLVY", first}},
		{"owner-unowned", owner{unowned, "unowned", "", ""}},
		{"owner-unread", owner{unread, "unread", "", ""}},
	} {
		var got owner
		// A build before these fields exist answers empty values rather than a SQL parse
		// error: the red control detects missing provenance on a receipt that really committed.
		if err := pool.QueryRow(ctx, `select coalesce(to_jsonb(d)->>'intake_owner_event', ''),
			coalesce(to_jsonb(d)->>'intake_owner_kind', ''), coalesce(to_jsonb(d)->>'intake_owner_project', ''),
			coalesce(to_jsonb(d)->>'intake_owner_issue', '')
			from applied_deliveries d where delivery_id = $1 and effect = $2`,
			tc.delivery, effectPullRequestHead).Scan(&got.event, &got.kind, &got.project, &got.issue); err != nil {
			t.Errorf("read committed receipt %s: %v", tc.delivery, err)
		} else if got != tc.want {
			t.Errorf("receipt %s has %+v after reassignment at the same head; want %+v", tc.delivery, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name, project, event string
		sequence             uint64
		want                 dispatchwire.IntakeOwner
	}{
		{"opening stays owned", "DLVY", opened, sequences[opened], dispatchwire.IntakeOwner{Kind: dispatchwire.IntakeOwnerIssue, Issue: first}},
		{"same owner", "DLVY", unchanged, sequences[unchanged], dispatchwire.IntakeOwner{Kind: dispatchwire.IntakeOwnerIssue, Issue: first}},
		{"complete no-owner", "DLVY", unowned, sequences[unowned], dispatchwire.IntakeOwner{Kind: dispatchwire.IntakeOwnerUnowned}},
		{"incomplete", "DLVY", unread, sequences[unread], dispatchwire.IntakeOwner{Kind: dispatchwire.IntakeOwnerUnread}},
		{"foreign owner", "OTHER", opened, sequences[opened], dispatchwire.IntakeOwner{Kind: dispatchwire.IntakeOwnerUnread}},
		{"wrong sequence", "DLVY", opened, sequences[unowned], dispatchwire.IntakeOwner{Kind: dispatchwire.IntakeOwnerUnread}},
		{"same GUID, other envelope", "DLVY", duplicate, sequences[duplicate], dispatchwire.IntakeOwner{Kind: dispatchwire.IntakeOwnerUnread}},
		{"absent envelope", "DLVY", opened, sequences[duplicate] + 1, dispatchwire.IntakeOwner{Kind: dispatchwire.IntakeOwnerUnread}},
	} {
		got, err := ReadIntakeOwner(ctx, pool, natsClient.NextStoredMessage, tc.project, tc.sequence, tc.event)
		if err != nil || got != tc.want {
			t.Errorf("%s: owner = %+v, error %v; want %+v", tc.name, got, err, tc.want)
		}
	}
}

// TestAFailedApplyLeavesNoMarkerAndIsAppliedAgain: a delivery whose head write fails, its merge's
// branch seed among it, records no effect, and the same delivery handed back once the store can
// take the write writes the head row and records the effect.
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

	envelope := &contracts.Envelope{Source: "github", EventID: "envelope-failed", SourceEventID: "delivery-failed", Payload: string(payload)}
	restore := withoutBranchCommits(t, ctx, pool)
	if _, err := intake.route(ctx, nil, envelope); err == nil {
		t.Fatal("the head write succeeded with no branch_commits table to seed")
	}
	if effects := appliedEffects(t, ctx, pool, "delivery-failed"); len(effects) != 0 {
		t.Fatalf("a failed apply recorded the effects %v", effects)
	}
	if heads := count(t, ctx, pool, `select count(*) from pull_request_heads where number = 42`); heads != 0 {
		t.Fatalf("a failed apply stored %d head rows", heads)
	}
	restore()

	// The trigger sees the receipt inside the transaction, then fails a later write. A missing
	// receipt raises a different error, which cannot pass for a rollback of a written receipt.
	if _, err := pool.Exec(ctx, `create function test_trip_after_intake_owner() returns trigger
		language plpgsql as $$
		begin
			if not exists (select 1 from applied_deliveries where delivery_id = 'delivery-failed'
				and effect = 'pull_request_head' and intake_owner_event = 'envelope-failed'
				and intake_owner_kind = 'issue' and intake_owner_project = 'DLVY' and intake_owner_issue = 'HEAD-951') then
				raise exception 'rollback control reached branch seed without its ownership receipt';
			end if;
			raise exception 'rollback control saw the written ownership receipt';
		end;
		$$`); err != nil {
		t.Fatalf("install the transaction failure function: %v", err)
	}
	if _, err := pool.Exec(ctx, `create trigger test_trip_after_intake_owner before insert on branch_commits
		for each row execute function test_trip_after_intake_owner()`); err != nil {
		t.Fatalf("install the transaction failure trigger: %v", err)
	}
	if _, err := intake.route(ctx, nil, envelope); err == nil || !strings.Contains(err.Error(), "rollback control saw the written ownership receipt") {
		t.Fatalf("branch seed returned %v; want a failure after the trigger saw the exact receipt", err)
	}
	if effects := appliedEffects(t, ctx, pool, envelope.SourceEventID); len(effects) != 0 {
		t.Fatalf("the transaction rolled back after the receipt write but left effects %v", effects)
	}
	if heads := count(t, ctx, pool, `select count(*) from pull_request_heads where number = 42`); heads != 0 {
		t.Fatalf("the transaction rolled back after the receipt write but left %d head rows", heads)
	}
	if _, err := pool.Exec(ctx, `drop trigger test_trip_after_intake_owner on branch_commits`); err != nil {
		t.Fatalf("remove the transaction failure trigger from this test database: %v", err)
	}

	if _, err := intake.route(ctx, nil, envelope); err != nil {
		t.Fatalf("the delivery handed back: %v", err)
	}
	if effects := appliedEffects(t, ctx, pool, "delivery-failed"); effects[effectPullRequestHead] != 1 {
		t.Fatalf("the delivery handed back recorded %v, want its head written once", effects)
	}
	if got := count(t, ctx, pool, `select count(*) from applied_deliveries
		where delivery_id = $1 and effect = $2 and intake_owner_event = $3 and intake_owner_kind = 'issue'
		and intake_owner_project = 'DLVY' and intake_owner_issue = $4`, envelope.SourceEventID,
		effectPullRequestHead, envelope.EventID, issue); got != 1 {
		t.Fatalf("receipt count after the transaction that finally committed = %d, want 1", got)
	}
	if heads := count(t, ctx, pool, `select count(*) from pull_request_heads where number = 42`); heads != 1 {
		t.Fatalf("the delivery handed back stored %d head rows, want 1", heads)
	}
}

// TestTheAppliedDeliveriesOlderThanSevenDaysArePruned: the reconcile's prune deletes the records of
// effects applied more than AppliedDeliveriesKept ago and keeps the rest.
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

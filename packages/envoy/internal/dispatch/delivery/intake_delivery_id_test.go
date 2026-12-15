package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// publishDelivery publishes one envelope of GitHub's delivery on topic, a new message each time:
// the same delivery seen again, as NATS's redelivery or Dispatch's redelivery sweep hands it back.
func publishDelivery(t *testing.T, natsClient *bus.Client, topic, delivery string, fields map[string]string) {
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
	return deliveryGitHubWith(t, issue, run, &deliveryAnswers{})
}

// deliveryAnswers is what deliveryGitHubWith's GitHub answers for pull request #42 and run 78 at
// the moment it is asked: a 500 for either while failing, #42 with no label while unlabeled, as
// before the classifier labels it, and the reads of each so far.
type deliveryAnswers struct {
	failing, unlabeled  atomic.Bool
	pullReads, runReads atomic.Int64
}

// deliveryGitHubWith is deliveryGitHub answering as answers says when each request arrives.
func deliveryGitHubWith(t *testing.T, issue string, run time.Time, answers *deliveryAnswers) *fakeGitHub {
	fake := newFakeGitHub(t)
	fail := func(w http.ResponseWriter) bool {
		if !answers.failing.Load() {
			return false
		}
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"message":"Server Error"}`)
		return true
	}
	fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, _ *http.Request) {
		answers.pullReads.Add(1)
		if fail(w) {
			return
		}
		labels := []any{map[string]any{"name": "non-task"}}
		if answers.unlabeled.Load() {
			labels = []any{}
		}
		mustEncode(t, w, map[string]any{
			"number": 42, "title": issue + ": a widget", "html_url": "https://github.com/acme/widgets/pull/42",
			"user": map[string]any{"login": "octocat"}, "labels": labels,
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
		answers.runReads.Add(1)
		if fail(w) {
			return
		}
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

// TestAFailedReadOfAMergeOrADeployRunIsRepairedOnceWithoutTheScans: the listener has answered
// GitHub for a merged pull request's delivery and a deploy run's delivery, so GitHub sends neither
// again, and the intake's read of each fails with a 500, the merge's twice, as a hand-back brings
// it again. Neither scan finds them: the merged-PR search answers nothing, as for a merge its
// index has not caught up on, and neither run listing names the run, as none does for a run
// created before the listing's window. The first pass once GitHub answers stores the run and its
// production job, and reads the pull request again. It stores nothing of the pull request, whose
// classifier label has not arrived: the label decides whether it belongs. The label's own delivery
// and the pass after it leave the pull request's row complete, with its issue. Every delivery seen
// again then writes no second effect, and the pass after them reads neither the pull request nor
// the run.
// Negative control: the intake before the owed reads acknowledges both failed reads with nothing
// owed, so the first pass reads neither again, and the run's and the pull request's rows stay
// absent.
func TestAFailedReadOfAMergeOrADeployRunIsRepairedOnceWithoutTheScans(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	issue := seedHeadIssue(t, ctx, pool, 952)
	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	// The deploy that shipped #42, as TestADeliverySeenAgainWritesNoSecondEffect seeds it, so the
	// completed row's issue.deployed is one of the effects counted.
	seedDeployRun(t, ctx, pool, 76, base.Add(3*time.Hour), base.Add(4*time.Hour), DeliveryJobConclusionSuccess)
	if _, err := RecordProductionDeploys(ctx, pool, settings); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_deploys (repo, number, merge_sha, deploy_id)
		select 'acme/widgets', 42, $1, id from deploys where run_id = 76`, fmt.Sprintf("%040x", 4242)); err != nil {
		t.Fatal(err)
	}

	answers := &deliveryAnswers{}
	answers.failing.Store(true)
	fake := deliveryGitHubWith(t, issue, base.Add(7*time.Hour), answers)
	answerGitHub(t, fake, nil)
	client, broker, attributor := fake.newTestClient(), events.NewBroker(), NewAttributor()
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), client, broker, loadedSettingsCache(t, ctx, pool), attributor))
	awaitBoundDurable(t, natsClient)
	pass, _ := leasedReconciles(t, ctx, pool, NewReconcile(pool, client, broker, attributor))

	merge := map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "state": "closed", "repo": "acme/widgets", "number": "42",
		"title": issue + ": a widget", "author": "octocat", "url": "https://github.com/acme/widgets/pull/42",
		"head_repo": "acme/widgets", "head_ref": "topic/widget", "base_ref": "main",
		"head_sha": fmt.Sprintf("%040x", 4241), "merge_commit_sha": fmt.Sprintf("%040x", 4242),
		"updated_at": "2024-01-01T02:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
	}
	labeled := maps.Clone(merge)
	labeled["action"], labeled["updated_at"] = "labeled", "2024-01-01T02:05:00Z"
	run := map[string]string{
		"kind": "workflow", "action": "completed", "repo": "acme/widgets", "path": settings.DeployWorkflowPath, "run_id": "78",
	}
	prTopic := contracts.GithubResourceSubject("acme", "widgets", "pr", "42")
	runTopic := contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed")
	const (
		pullRows    = `select count(*) from delivery_pull_requests where repo = 'acme/widgets' and number = 42`
		runRows     = `select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 78 and completed_at is not null`
		releaseJobs = `select count(*) from delivery_run_jobs where repo = 'acme/widgets' and run_id = 78 and conclusion = 'success'`
	)

	publishDelivery(t, natsClient, prTopic, "delivery-pr", merge)
	publishDelivery(t, natsClient, prTopic, "delivery-pr", merge)
	publishDelivery(t, natsClient, runTopic, "delivery-run", run)
	awaitAcknowledged(t, natsClient)
	if answers.pullReads.Load() == 0 || answers.runReads.Load() == 0 {
		t.Fatalf("control: the intake read pull request 42 %d times and run 78 %d times, want each read and failed", answers.pullReads.Load(), answers.runReads.Load())
	}
	if pulls, runs := count(t, ctx, pool, pullRows), count(t, ctx, pool, runRows); pulls != 0 || runs != 0 {
		t.Fatalf("control: the failed reads stored %d pull request rows and %d run rows, want none", pulls, runs)
	}

	answers.failing.Store(false)
	answers.unlabeled.Store(true)
	// The head row the merge wrote is read and stamped, so no other step of the pass reads #42.
	pullReads := answers.pullReads.Load()
	pass()
	if runs, jobs := count(t, ctx, pool, runRows), count(t, ctx, pool, releaseJobs); runs != 1 || jobs != 1 {
		t.Errorf("after the first pass GitHub answered, run 78 has %d completed rows and %d successful jobs, want 1 and 1: an acknowledged failed read of a deploy run was owed to no repair", runs, jobs)
	}
	if answers.pullReads.Load() == pullReads {
		t.Errorf("the first pass GitHub answered did not read pull request 42 again: an acknowledged failed read of a merge was owed to no repair")
	}
	if pulls := count(t, ctx, pool, pullRows); pulls != 0 {
		t.Errorf("a read of pull request 42 with no classifier label stored %d rows, want none until its label decides it", pulls)
	}

	answers.unlabeled.Store(false)
	publishDelivery(t, natsClient, prTopic, "delivery-label", labeled)
	awaitAcknowledged(t, natsClient)
	pass()
	stored, err := ScanPullRequest(pool.QueryRow(ctx, `select `+PullRequestColumns+` from delivery_pull_requests where repo = 'acme/widgets' and number = 42`))
	switch {
	case err != nil:
		t.Errorf("after its label's delivery and a pass, pull request 42 has no row (%v): an acknowledged failed read of a merge was owed to no repair", err)
	case stored.Partial || stored.IssueKey == nil || *stored.IssueKey != issue || stored.Additions == nil || *stored.Additions != 10:
		t.Errorf("after its label's delivery and a pass, pull request 42 is %+v, want complete, credited to %s, with GitHub's 10 additions", stored, issue)
	}

	publishDelivery(t, natsClient, prTopic, "delivery-pr", merge)
	publishDelivery(t, natsClient, runTopic, "delivery-run", run)
	publishDelivery(t, natsClient, prTopic, "delivery-label", labeled)
	awaitAcknowledged(t, natsClient)
	// The pass is this test's own call, made once every delivery is acknowledged, so no redelivery
	// moves these counts: each read it counts is the reconcile's.
	pullReads, runReads := answers.pullReads.Load(), answers.runReads.Load()
	pass()
	if pulls, runs := answers.pullReads.Load()-pullReads, answers.runReads.Load()-runReads; pulls != 0 || runs != 0 {
		t.Errorf("the pass after the repair read pull request 42 %d times and run 78 %d times, want neither: a read stays owed after it succeeded", pulls, runs)
	}
	for _, effect := range []struct {
		what      string
		statement string
		args      []any
	}{
		{"pull request rows", pullRows, nil},
		{"completed run rows", runRows, nil},
		{"successful jobs of run 78", releaseJobs, nil},
		{"attribution events", `select count(*) from events where issue_key = $1 and type = $2`, []any{issue, AttributionEventType}},
		{"issue.deployed events", `select count(*) from events where issue_key = $1 and type = $2`, []any{issue, DeployedEventType}},
		{"deploys of run 78", `select count(*) from deploys where run_id = 78`, nil},
	} {
		if got := count(t, ctx, pool, effect.statement, effect.args...); got != 1 {
			t.Errorf("%d %s once every delivery came again, want 1", got, effect.what)
		}
	}
}

// TestAnOweMadeDuringAReadOutlivesThatRead: a read takes its row's revision before it reads GitHub,
// and an owe made meanwhile gives the row a new one, so neither that read's failure nor its success
// moves the row: it stays due at the later owe's moment, naming the later owe's delivery, the
// highest attempt any owe named and the completion an earlier owe reported, with its first owe's
// time and no read counted. The read that takes the newest revision ends it.
// Negative control: a settle keyed by the row and not its revision deletes the later owe, and the
// row read after the stale success is gone.
func TestAnOweMadeDuringAReadOutlivesThatRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	key := owedReadKey{repo: "acme/widgets", subject: OwedReadRun, number: 78}
	first := time.Date(2026, 12, 15, 5, 0, 0, 0, time.UTC)
	attempt := func(n int64) *int64 { return &n }
	owe := func(delivery string, attempt *int64, completed bool, at time.Time) {
		t.Helper()
		if err := writeOwedRead(ctx, pool, owedRead{
			owedReadKey: key,
			runKind:     DeliveryRunKindDeploy,
			runAttempt:  attempt,
			completed:   completed,
			reason:      OwedReadFailure,
			deliveryID:  delivery,
		}, at); err != nil {
			t.Fatalf("owe the read for %s: %v", delivery, err)
		}
	}
	revision := func() int64 {
		t.Helper()
		taken, owed, err := owedRevision(ctx, pool, key)
		if err != nil || !owed {
			t.Fatalf("the revision of run 78's owed read = %d, owed %t, %v; want one owed", taken, owed, err)
		}
		return taken
	}

	owe("delivery-1", attempt(1), true, first)
	stale := revision()
	owe("delivery-2", attempt(2), false, first.Add(time.Minute))
	if held, err := settleOwedRead(ctx, pool, key, stale, OwedReadRefusal, 0, first.Add(2*time.Minute)); err != nil || held {
		t.Fatalf("a failed read that began before the second owe settled the row: held %t, %v; want the row left as the owe wrote it", held, err)
	}
	if held, err := settleOwedRead(ctx, pool, key, stale, "", 0, time.Time{}); err != nil || held {
		t.Fatalf("a finished read that began before the second owe settled the row: held %t, %v; want the row left as the owe wrote it", held, err)
	}
	latestAt := first.Add(3 * time.Minute)
	owe("delivery-3", nil, false, latestAt)
	rows, err := dueOwedReads(ctx, pool, latestAt, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("the owed reads due at the last owe = %+v, %v; want run 78's", rows, err)
	}
	row := rows[0]
	if row.owedReadKey != key || row.deliveryID != "delivery-3" || row.runAttempt == nil || *row.runAttempt != 2 || !row.completed ||
		row.reason != OwedReadFailure || row.reads != 0 || !row.owedAt.Equal(first) || !row.lastOwedAt.Equal(latestAt) {
		t.Fatalf("run 78's owed read = %+v (attempt %v), want delivery-3's, attempt 2, completed, failure, no read, first owed at %s and last at %s",
			row, row.runAttempt, first, latestAt)
	}
	if held, err := settleOwedRead(ctx, pool, key, revision(), "", 0, time.Time{}); err != nil || !held {
		t.Fatalf("a finished read that took the newest revision: held %t, %v; want the row ended", held, err)
	}
	if _, owed, err := owedRevision(ctx, pool, key); err != nil || owed {
		t.Fatalf("run 78's read is owed %t (%v) after the read that took its newest revision finished, want not", owed, err)
	}
}

// TestAFailedReadWhoseOweCannotBeWrittenIsHandedBack: a merged pull request's read fails while the
// owed reads' table is away, so its owe cannot be written either. The envelope is handed back
// rather than acknowledged, logged at WARN with its delivery GUID; once the table is back, its
// redelivery owes the read under that delivery before it is acknowledged.
// Negative control: a deliver that acknowledges an errDeliveryReadNotOwed answer is delivered once
// and the row never written.
func TestAFailedReadWhoseOweCannotBeWrittenIsHandedBack(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	issue := seedHeadIssue(t, ctx, pool, 953)
	logs := captureIntakeLogs(t)
	answers := &deliveryAnswers{}
	answers.failing.Store(true)
	fake := deliveryGitHubWith(t, issue, time.Date(2024, 1, 1, 7, 0, 0, 0, time.UTC), answers)
	if _, err := pool.Exec(ctx, `alter table delivery_reads_owed rename to delivery_reads_owed_away`); err != nil {
		t.Fatalf("take the owed reads' table away: %v", err)
	}
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	before := deliveryConsumerInfo(t, natsClient).Delivered.Consumer

	const guid = "delivery-unowed"
	publishDelivery(t, natsClient, contracts.GithubResourceSubject("acme", "widgets", "pr", "42"), guid, map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "state": "closed", "repo": "acme/widgets", "number": "42",
		"title": issue + ": a widget", "author": "octocat", "url": "https://github.com/acme/widgets/pull/42",
		"head_repo": "acme/widgets", "head_ref": "topic/widget", "base_ref": "main",
		"head_sha": fmt.Sprintf("%040x", 4241), "merge_commit_sha": fmt.Sprintf("%040x", 4242),
		"updated_at": "2024-01-01T02:00:00Z", "merged_at": "2024-01-01T02:00:00Z",
	})
	var delivered uint64
	waitFor(t, func() bool {
		delivered = deliveryConsumerInfo(t, natsClient).Delivered.Consumer - before
		return delivered >= 2
	}, func() string {
		return fmt.Sprintf("the envelope was delivered %d time(s) and never handed back, though its read was neither finished nor owed", delivered)
	})
	handedBack := false
	for _, record := range logs() {
		if record["msg"] == "dispatch delivery: a read of the delivery timeline was neither finished nor owed; handing the envelope back" &&
			record["level"] == "WARN" && record["delivery_guid"] == guid {
			handedBack = true
		}
	}
	if !handedBack {
		t.Fatalf("the intake logged no hand-back naming delivery %s: %v", guid, logs())
	}

	if _, err := pool.Exec(ctx, `alter table delivery_reads_owed_away rename to delivery_reads_owed`); err != nil {
		t.Fatalf("put the owed reads' table back: %v", err)
	}
	awaitAcknowledged(t, natsClient)
	var deliveryID, reason string
	if err := pool.QueryRow(ctx, `select delivery_id, reason from delivery_reads_owed where repo = 'acme/widgets' and subject = 'merge' and number = 42`).
		Scan(&deliveryID, &reason); err != nil || deliveryID != guid || reason != string(OwedReadFailure) {
		t.Fatalf("the read owed once the table was back = delivery %q, reason %q, %v; want %s's, failure", deliveryID, reason, err, guid)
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

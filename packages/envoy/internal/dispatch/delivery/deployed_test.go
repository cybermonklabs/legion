package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	deployedIssue      = "DEPL-1"
	deployedOtherIssue = "DEPL-2"
)

func seedDeployedIssues(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	seedDeliveryProject(t, ctx, pool)
	for _, key := range []string{deployedIssue, deployedOtherIssue} {
		number, err := strconv.Atoi(strings.TrimPrefix(key, "DEPL-"))
		if err != nil {
			t.Fatalf("issue key %q is not DEPL-<n>", key)
		}
		if _, err := pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, $2, $3, $1, 'done', '{"kind":"system","id":"delivery-test"}', $1)
			on conflict do nothing`, key, deliveryProject, deployedIssueBand+number); err != nil {
			t.Fatalf("seed issue %s: %v", key, err)
		}
	}
}

func seedMergedPullRequest(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, merged time.Time, issue string) {
	t.Helper()
	created := merged.Add(-time.Hour)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: repo, Number: number, Title: fmt.Sprintf("%s: a widget", issue), URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
		Author: "octocat", CreatedAt: &created, MergedAt: &merged, IssueKey: &issue, MergeCommitSHA: new(fmt.Sprintf("%040x", number)),
		Attribution: &AttributionInputs{TitleKeys: []string{issue}, CitedIssues: []string{}, BranchKeys: []string{}, CommitKeys: []string{}},
	}); err != nil {
		t.Fatalf("seed %s#%d: %v", repo, number, err)
	}
}

func seedDeployRun(t *testing.T, ctx context.Context, pool *store.Pool, runID int64, created, done time.Time, conclusion DeliveryJobConclusion) {
	t.Helper()
	seedDeployRunAttempt(t, ctx, pool, runID, nil, created, done, conclusion)
}

func seedDeployRunAttempt(t *testing.T, ctx context.Context, pool *store.Pool, runID int64, attempt *int, created, done time.Time, conclusion DeliveryJobConclusion) {
	t.Helper()
	const repo = "acme/widgets"
	if err := UpsertRun(ctx, pool, DeliveryRun{
		Repo: repo, RunID: runID, Kind: DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("%040d", runID),
		HeadCommitAt: created, StartedAt: created, CreatedAt: &created, CompletedAt: &done,
		URL: fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", runID), HeadBranch: new("main"), Event: new("push"), RunAttempt: attempt,
	}); err != nil {
		t.Fatalf("seed run %d: %v", runID, err)
	}
	if err := UpsertRunJobs(ctx, pool, repo, runID, attempt, []DeliveryRunJob{{
		Repo: repo, RunID: runID, Name: "widgets-release / widgets-release", StartedAt: &created, CompletedAt: &done, Conclusion: &conclusion,
	}}, ListedAfterEnd(attempt)); err != nil {
		t.Fatalf("seed run %d's jobs: %v", runID, err)
	}
}

type deployedEvent struct {
	Seq     int
	Actor   model.Actor
	Notify  bool
	Payload map[string]json.RawMessage
}

func deployedEvents(t *testing.T, ctx context.Context, pool *store.Pool, issue string) []deployedEvent {
	t.Helper()
	rows, err := pool.Query(ctx, `select seq, actor, notify, payload from events where issue_key = $1 and type = $2 order by id`, issue, model.IssueDeployed.Type())
	if err != nil {
		t.Fatalf("read the events of %s: %v", issue, err)
	}
	defer rows.Close()
	var found []deployedEvent
	for rows.Next() {
		var e deployedEvent
		var actor, payload []byte
		if err := rows.Scan(&e.Seq, &actor, &e.Notify, &payload); err != nil {
			t.Fatalf("scan an event of %s: %v", issue, err)
		}
		if err := json.Unmarshal(actor, &e.Actor); err != nil {
			t.Fatalf("decode an event actor: %v", err)
		}
		if err := json.Unmarshal(payload, &e.Payload); err != nil {
			t.Fatalf("decode an event payload: %v", err)
		}
		found = append(found, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the events of %s: %v", issue, err)
	}
	return found
}

func deployedEventAt(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) *time.Time {
	t.Helper()
	var at *time.Time
	if err := pool.QueryRow(ctx, `select deployed_event_at from delivery_pull_requests where repo = $1 and number = $2`, repo, number).Scan(&at); err != nil {
		t.Fatalf("read the marker of %s#%d: %v", repo, number, err)
	}
	return at
}

func requireDeployedEvent(t *testing.T, ctx context.Context, pool *store.Pool, issue, repo string, number int, runID int64, completedAt string) {
	t.Helper()
	found := deployedEvents(t, ctx, pool, issue)
	if len(found) != 1 {
		t.Fatalf("%s carries %d issue.deployed events, want 1", issue, len(found))
	}
	event := found[0]
	if event.Actor != DeployedEventActor || event.Notify || event.Seq <= 0 {
		t.Fatalf("issue.deployed actor %+v, notify %v, seq %d; want the delivery-timeline system actor, quiet, a positive sequence", event.Actor, event.Notify, event.Seq)
	}
	want := map[string]string{
		"repo": strconv.Quote(repo), "number": strconv.Itoa(number), "run_id": strconv.FormatInt(runID, 10), "completed_at": strconv.Quote(completedAt),
	}
	if len(event.Payload) != len(want) {
		t.Fatalf("issue.deployed payload has keys %v, want exactly %v", slices.Sorted(maps.Keys(event.Payload)), want)
	}
	for key, value := range want {
		if got := string(event.Payload[key]); got != value {
			t.Errorf("issue.deployed payload %s = %s, want %s", key, got, value)
		}
	}
}

func TestDeployedEventWaitsForAShippingRun(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	seedDeployedIssues(t, ctx, pool)
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 501, merged, deployedIssue)
	broker := events.NewBroker()

	pass := func(what string) {
		t.Helper()
		written, err := RecordDeployedEvents(ctx, pool, settings, broker)
		if err != nil {
			t.Fatalf("%s: RecordDeployedEvents: %v", what, err)
		}
		if written != 0 {
			t.Fatalf("%s: wrote %d issue.deployed events, want none", what, written)
		}
		if found := deployedEvents(t, ctx, pool, deployedIssue); len(found) != 0 {
			t.Fatalf("%s: %s carries %d issue.deployed events, want none", what, deployedIssue, len(found))
		}
		if at := deployedEventAt(t, ctx, pool, "acme/widgets", 501); at != nil {
			t.Fatalf("%s: the marker is set at %v, want unset", what, at)
		}
	}
	pass("no deploy run")
	seedDeployRun(t, ctx, pool, 899, merged.Add(-time.Hour), merged.Add(-30*time.Minute), DeliveryJobConclusionSuccess)
	attributeLinearHistory(t, ctx, pool, "acme/widgets", settings.Production())
	pass("a deploy created before the merge")
	seedDeployRun(t, ctx, pool, 900, merged.Add(time.Hour), merged.Add(70*time.Minute), DeliveryJobConclusionFailure)
	attributeLinearHistory(t, ctx, pool, "acme/widgets", settings.Production())
	pass("a failed deploy created after the merge")
}

// TestAPullRequestSpelledInCapitalsIsReadAsTheDeployRepository: a pull request row keeps GitHub's
// spelling of its repository, Acme/Widgets, and the settings hold acme/widgets: the waiting line,
// a deploy's earlier pull requests and the issue.deployed pass all read it.
func TestAPullRequestSpelledInCapitalsIsReadAsTheDeployRepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	seedDeployedIssues(t, ctx, pool)
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	seedMergedPullRequest(t, ctx, pool, "Acme/Widgets", 501, merged, deployedIssue)
	waiting, err := ListPullRequestsWaitingAt(ctx, pool, settings.DeployRepo, merged.Add(30*time.Minute))
	if err != nil || len(waiting) != 1 {
		t.Errorf("the waiting line = %+v, %v; want Acme/Widgets#501", waiting, err)
	}
	seedDeployRun(t, ctx, pool, 900, merged.Add(time.Hour), merged.Add(70*time.Minute), DeliveryJobConclusionSuccess)
	attributeLinearHistory(t, ctx, pool, settings.DeployRepo, settings.Production())
	deploys, err := ReadDeploys(ctx, pool, settings, merged.Add(30*time.Minute), merged.Add(3*time.Hour))
	if err != nil || len(deploys.Earlier) != 1 {
		t.Errorf("the deploy's earlier pull requests = %+v, %v; want Acme/Widgets#501", deploys.Earlier, err)
	}
	if written, err := RecordDeployedEvents(ctx, pool, settings, events.NewBroker()); err != nil || written != 1 {
		t.Errorf("RecordDeployedEvents wrote %d events, %v; want 1", written, err)
	}
}

// TestDeployedEventIsWrittenOncePerPullRequest: a pull request attributed to the deploy of a run
// created after the merge whose production job succeeded writes one issue.deployed on its issue,
// with the payload the daemon decodes, and sets the marker to the database's now(), not the
// calling process's clock (here two hours ahead of the database's); a second pass writes none and
// leaves the marker; a pull request outside the deploy repository, merged before that run, writes
// none.
func TestDeployedEventIsWrittenOncePerPullRequest(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	pool = laggingDatabaseClock(t, ctx, pool, 2*time.Hour)
	settings := seedDeliverySettings(t, ctx, pool)
	seedDeployedIssues(t, ctx, pool)
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 501, merged, deployedIssue)
	seedMergedPullRequest(t, ctx, pool, "acme/other", 77, merged, deployedOtherIssue)
	seedDeployRun(t, ctx, pool, 900, merged.Add(time.Hour), merged.Add(70*time.Minute), DeliveryJobConclusionSuccess)
	attributeLinearHistory(t, ctx, pool, "acme/widgets", settings.Production())
	broker := events.NewBroker()

	written, err := RecordDeployedEvents(ctx, pool, settings, broker)
	if err != nil {
		t.Fatalf("RecordDeployedEvents: %v", err)
	}
	if written != 1 {
		t.Fatalf("wrote %d issue.deployed events, want 1", written)
	}
	requireDeployedEvent(t, ctx, pool, deployedIssue, "acme/widgets", 501, 900, "2024-01-01T02:10:00Z")
	const marker = `select deployed_event_at from delivery_pull_requests where repo = 'acme/widgets' and number = 501`
	if age := databaseAge(t, ctx, pool, marker); !justNow(age) {
		t.Fatalf("the marker is %v before the database's now(), want a moment within its last minute", age)
	}
	marked := deployedEventAt(t, ctx, pool, "acme/widgets", 501)
	if found := deployedEvents(t, ctx, pool, deployedOtherIssue); len(found) != 0 {
		t.Fatalf("%s, whose pull request is outside the deploy repository, carries %d issue.deployed events, want none", deployedOtherIssue, len(found))
	}
	if at := deployedEventAt(t, ctx, pool, "acme/other", 77); at != nil {
		t.Fatalf("the marker of acme/other#77 is set at %v, want unset", at)
	}

	written, err = RecordDeployedEvents(ctx, pool, settings, broker)
	if err != nil {
		t.Fatalf("second RecordDeployedEvents: %v", err)
	}
	if written != 0 {
		t.Fatalf("the second pass wrote %d issue.deployed events, want none", written)
	}
	requireDeployedEvent(t, ctx, pool, deployedIssue, "acme/widgets", 501, 900, "2024-01-01T02:10:00Z")
	if at := deployedEventAt(t, ctx, pool, "acme/widgets", 501); at == nil || !at.Equal(*marked) {
		t.Fatalf("the second pass moved the marker to %v, want the first pass's %v", at, marked)
	}
}

// A pass whose lease another process took over writes no issue.deployed and leaves the pull request
// unmarked, and its successor's pass writes the event.
func TestAFormerHolderWritesNoDeployedEvent(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	seedDeployedIssues(t, ctx, pool)
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 501, merged, deployedIssue)
	seedDeployRun(t, ctx, pool, 900, merged.Add(time.Hour), merged.Add(70*time.Minute), DeliveryJobConclusionSuccess)
	attributeLinearHistory(t, ctx, pool, "acme/widgets", settings.Production())
	pass := func() func() (int, error) {
		t.Helper()
		fence, err := duty.AdvanceGeneration(ctx, pool, "deployed-event-test")
		if err != nil {
			t.Fatalf("take the lease: %v", err)
		}
		return func() (int, error) {
			held, end := duty.WithFence(ctx, fence)
			defer end()
			return RecordDeployedEvents(held, pool, settings, events.NewBroker())
		}
	}
	former := pass()
	successor := pass()

	if written, err := former(); !errors.Is(err, duty.ErrFenced) || written != 0 {
		t.Errorf("the former holder's pass wrote %d events, %v; want none, %v", written, err, duty.ErrFenced)
	}
	if found := deployedEvents(t, ctx, pool, deployedIssue); len(found) != 0 {
		t.Fatalf("the former holder left %d issue.deployed events, want none", len(found))
	}
	if at := deployedEventAt(t, ctx, pool, "acme/widgets", 501); at != nil {
		t.Fatalf("the former holder set the marker to %v, want it unset", at)
	}
	if written, err := successor(); err != nil || written != 1 {
		t.Fatalf("the successor's pass wrote %d events, %v; want 1", written, err)
	}
	requireDeployedEvent(t, ctx, pool, deployedIssue, "acme/widgets", 501, 900, "2024-01-01T02:10:00Z")
}

func TestReconcileWritesTheDeployedEvent(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedDeployedIssues(t, ctx, pool)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 501, time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC), deployedIssue)
	seedHeadRowIDs(t, ctx, pool, "acme/widgets", 501, deployedIssue)

	seedDeployRun(t, ctx, pool, 900, time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC),
		time.Date(2024, 1, 1, 2, 10, 0, 0, time.UTC), DeliveryJobConclusionSuccess)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	fake.handle("GET /repos/acme/widgets/compare/{spec}", func(w http.ResponseWriter, r *http.Request) {
		if want := fmt.Sprintf("%040d...%040x", 900, 501); r.PathValue("spec") != want {
			t.Errorf("the attribution compared %s, want %s", r.PathValue("spec"), want)
		}
		mustEncode(t, w, map[string]any{"status": "behind"})
	})

	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)

	requireDeployedEvent(t, ctx, pool, deployedIssue, "acme/widgets", 501, 900, "2024-01-01T02:10:00Z")
	if at := deployedEventAt(t, ctx, pool, "acme/widgets", 501); at == nil {
		t.Fatal("the reconcile left the marker unset")
	}
	settings, err := GetSettings(ctx, pool)
	if err != nil || settings.LastError != nil || settings.LastReconcileAt == nil {
		t.Fatalf("settings after the pass: %+v, %v; want a healthy pass", settings, err)
	}
}

func TestAPassWithoutAnAppRecordsTheDeployAndItsEvent(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedDeployedIssues(t, ctx, pool)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 501, time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC), deployedIssue)
	seedDeployRun(t, ctx, pool, 900, time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC),
		time.Date(2024, 1, 1, 2, 10, 0, 0, time.UTC), DeliveryJobConclusionSuccess)
	reconcile := NewReconcile(pool, nil, events.NewBroker(), NewAttributor()).ReadWithoutApp(newFakeGitHub(t).newTestClient())

	reconcile.runOnce(ctx)
	attributed, err := pool.Exec(ctx, `insert into pull_request_deploys (repo, number, merge_sha, deploy_id)
		select 'acme/widgets', 501, $1, id from deploys where source = 'delivery_run' and run_id = 900`, fmt.Sprintf("%040x", 501))
	if err != nil || attributed.RowsAffected() != 1 {
		t.Fatalf("the first pass recorded %d deploys of run 900, %v; want one", attributed.RowsAffected(), err)
	}
	reconcile.runOnce(ctx)

	requireDeployedEvent(t, ctx, pool, deployedIssue, "acme/widgets", 501, 900, "2024-01-01T02:10:00Z")
}

func TestIntakeWritesTheDeployedEvent(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	seedDeployedIssues(t, ctx, pool)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 501, time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC), deployedIssue)

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/runs/900", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, shippedRun(900))
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/900/jobs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, shippedRunJobs())
	})
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())

	envelope, err := json.Marshal(map[string]string{
		"kind": "workflow", "action": "completed", "repo": "acme/widgets",
		"path": settings.DeployWorkflowPath, "run_id": "900",
	})
	if err != nil {
		t.Fatalf("encode the envelope: %v", err)
	}
	handled, failures := intake.route(ctx, &settings, &contracts.Envelope{Payload: string(envelope)})
	if failures != nil || !handled {
		t.Fatalf("route the deploy run's envelope = (%v, %v), want handled without a failure", handled, failures)
	}
	var deploys int
	if err := pool.QueryRow(ctx, `select count(*) from deploys where source = 'delivery_run' and run_id = 900`).Scan(&deploys); err != nil || deploys != 1 {
		t.Fatalf("the envelope recorded %d deploys of run 900, %v: want 1", deploys, err)
	}
	if found := deployedEvents(t, ctx, pool, deployedIssue); len(found) != 0 {
		t.Fatalf("%s carries %d issue.deployed events before its pull request is attributed, want none", deployedIssue, len(found))
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_deploys (repo, number, merge_sha, deploy_id)
		select 'acme/widgets', 501, $1, id from deploys where run_id = 900`, fmt.Sprintf("%040x", 501)); err != nil {
		t.Fatalf("attribute acme/widgets#501: %v", err)
	}
	if handled, err := intake.route(ctx, &settings, &contracts.Envelope{Payload: string(envelope)}); err != nil || !handled {
		t.Fatalf("route the envelope again = (%v, %v), want handled without error", handled, err)
	}

	requireDeployedEvent(t, ctx, pool, deployedIssue, "acme/widgets", 501, 900, "2024-01-01T02:10:00Z")
	if at := deployedEventAt(t, ctx, pool, "acme/widgets", 501); at == nil {
		t.Fatal("the intake left the marker unset")
	}
}

func shippedRun(id int64) map[string]any {
	return map[string]any{
		"id": id, "head_sha": fmt.Sprintf("%040d", id), "html_url": fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id),
		"status": "completed", "conclusion": "success",
		"created_at": "2024-01-01T02:00:00Z", "run_started_at": "2024-01-01T02:00:00Z", "updated_at": "2024-01-01T02:10:00Z",
		"head_branch": "main", "event": "push",
		"head_commit":   map[string]any{"timestamp": "2024-01-01T01:55:00Z"},
		"pull_requests": []any{},
	}
}

func shippedRunJobs() map[string]any {
	return map[string]any{
		"jobs": []map[string]any{
			{"name": "widgets-release / widgets-release", "started_at": "2024-01-01T02:00:00Z", "completed_at": "2024-01-01T02:10:00Z", "conclusion": "success", "steps": []any{}},
		},
	}
}

func TestADeployedEventThatWaitedSaysWhatIsStoredAfterItsWait(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, meanwhile string
		completedAt     string
	}{
		{"the deploy's time was corrected", `update deploys set deployed_at = '2024-01-01T02:25:00Z' where run_id = 900`, "2024-01-01T02:25:00Z"},
		{"the pull request was taken off its deploy", `delete from pull_request_deploys where number = 501`, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			seedDeployedIssues(t, ctx, pool)
			merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
			seedMergedPullRequest(t, ctx, pool, "acme/widgets", 501, merged, deployedIssue)
			seedDeployRun(t, ctx, pool, 900, merged.Add(time.Hour), merged.Add(70*time.Minute), DeliveryJobConclusionSuccess)
			attributeLinearHistory(t, ctx, pool, "acme/widgets", settings.Production())
			holder := holdIssueOwnerLock(t, ctx, pool, deployedIssue)
			type passed struct {
				written int
				err     error
			}
			done := make(chan passed, 1)
			go func() {
				written, err := RecordDeployedEvents(ctx, pool, settings, events.NewBroker())
				done <- passed{int(written), err}
			}()
			testwait.Eventually(t, "the pass to wait for the issue that the test holds", func() bool { return advisoryWaiter(t, ctx, pool) })
			if tag, err := pool.Exec(ctx, row.meanwhile); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("change what is stored during the wait: %d rows, %v", tag.RowsAffected(), err)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			got := testwait.Receive(t, "the pass", done)
			if got.err != nil {
				t.Fatal(got.err)
			}
			if row.completedAt != "" {
				requireDeployedEvent(t, ctx, pool, deployedIssue, "acme/widgets", 501, 900, row.completedAt)
				return
			}
			if found := deployedEvents(t, ctx, pool, deployedIssue); got.written != 0 || len(found) != 0 || deployedEventAt(t, ctx, pool, "acme/widgets", 501) != nil {
				t.Errorf("the pass wrote %d events and left %d on the issue, want none and no mark: no deploy carries the pull request now", got.written, len(found))
			}
		})
	}
}

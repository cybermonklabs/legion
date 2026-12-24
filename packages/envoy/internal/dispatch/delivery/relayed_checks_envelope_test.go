package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const relayedChecksFixture = "../../../scripts/fixtures/github/workflow-run-same-repo-pull-request.json"

const (
	relayedChecksRepo = "cybermonklabs/legion"
	relayedChecksPath = ".github/workflows/ci.yaml"
	relayedChecksRun  = int64(51599066804)
)

func relayedChecksDelivery(t *testing.T, over map[string]any) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(relayedChecksFixture)
	if err != nil {
		t.Fatalf("read the same-repository pull_request run's delivery: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	run, _ := body["workflow_run"].(map[string]any)
	maps.Copy(run, over)
	return body
}

func relayedChecksPayload(t *testing.T, body map[string]any) map[string]string {
	t.Helper()
	envelopes := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: "workflow_run", Delivery: "d-relayed-checks", EventID: "e-relayed-checks", TraceID: "t-relayed-checks", Body: body,
	}, "@legion")
	if len(envelopes) != 1 {
		t.Fatalf("the listener relayed %d envelopes for a same-repository pull_request run, want its one workflow envelope", len(envelopes))
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(envelopes[0].Payload), &fields); err != nil {
		t.Fatal(err)
	}
	return flatPayload(fields)
}

func relayedChecksAnswer(body map[string]any) (map[string]any, []map[string]any) {
	run := maps.Clone(body["workflow_run"].(map[string]any))
	run["repository"] = body["repository"]
	jobs := []map[string]any{{
		"id": 1, "name": "checks", "run_attempt": run["run_attempt"], "head_sha": run["head_sha"], "status": "completed",
		"conclusion": run["conclusion"], "started_at": run["run_started_at"], "completed_at": run["updated_at"], "steps": []any{},
	}}
	return run, jobs
}

func relayedChecksSettings(t *testing.T, ctx context.Context, pool *store.Pool, checksPath string) DeliverySettings {
	t.Helper()
	settings, err := PutSettings(ctx, pool, DeliverySettings{
		DeployRepo: relayedChecksRepo, DeployWorkflowPath: ".github/workflows/deploy.yml", PRChecksWorkflowPath: checksPath,
		ProductionJobNames: []string{"release"}, PopulationAuthors: []string{"octocat"}, ExcludedRepos: []string{},
	}, model.Actor{Kind: "system", ID: "delivery-test"})
	if err != nil {
		t.Fatalf("save the delivery settings: %v", err)
	}
	return settings
}

func listenerPayloads(t *testing.T, body map[string]any) []map[string]string {
	t.Helper()
	envelopes := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: "workflow_run", Delivery: "d-listener", EventID: "e-listener", TraceID: "t-listener", Body: body,
	}, "@legion")
	var payloads []map[string]string
	published := map[string]bool{}
	for _, envelope := range envelopes {
		if published[envelope.Payload] {
			continue
		}
		published[envelope.Payload] = true
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(envelope.Payload), &fields); err != nil {
			t.Fatal(err)
		}
		payloads = append(payloads, flatPayload(fields))
	}
	if len(payloads) == 0 {
		t.Fatalf("the listener published no envelope of the delivery of run %v, want it relayed", body["workflow_run"])
	}
	return payloads
}

func routeRelayedChecks(t *testing.T, ctx context.Context, pool *store.Pool, github *runsGitHub, settings DeliverySettings, body map[string]any) {
	t.Helper()
	answer, jobs := relayedChecksAnswer(body)
	github.put(relayedChecksRun, answer, jobs)
	routeListenerEnvelopes(t, ctx, pool, github, settings, body, fmt.Sprint(body["action"]))
}

func routeListenerEnvelopes(t *testing.T, ctx context.Context, pool *store.Pool, github *runsGitHub, settings DeliverySettings, body map[string]any, delivery string) {
	t.Helper()
	in := &Intake{pool: pool, github: github.client, heldDurable: heldDurable{tuning: tuningFor(t), clock: clock.Real()}}
	for i, payload := range listenerPayloads(t, body) {
		if _, err := in.routeWorkflowEnvelope(withDeliveryID(ctx, fmt.Sprintf("relayed-%s-%d", delivery, i)), &settings, payload); err != nil {
			t.Fatalf("route the listener's %s envelope %d of run %d: %v", body["action"], i+1, relayedChecksRun, err)
		}
	}
}

func requireRelayedChecksRun(t *testing.T, ctx context.Context, pool *store.Pool, body map[string]any) {
	t.Helper()
	run := body["workflow_run"].(map[string]any)
	at := func(text any) time.Time {
		t.Helper()
		parsed, err := time.Parse(time.RFC3339, fmt.Sprint(text))
		if err != nil {
			t.Fatalf("the delivery's time %v: %v", text, err)
		}
		return parsed
	}
	attempt := 0
	switch value := run["run_attempt"].(type) {
	case int:
		attempt = value
	case float64:
		attempt = int(value)
	}
	created, started, done := at(run["created_at"]), at(run["run_started_at"]), at(run["updated_at"])
	headCommit := at(run["head_commit"].(map[string]any)["timestamp"])
	stored, found := readStoredRun(t, ctx, pool, relayedChecksRepo, relayedChecksRun)
	if !found {
		t.Fatalf("run %d of %s is not stored, want PR-checks attempt %d", relayedChecksRun, relayedChecksRepo, attempt)
	}
	got := stored.run
	if got.Kind != DeliveryRunKindPRChecks || got.RunAttempt == nil || *got.RunAttempt != attempt ||
		got.HeadSHA != run["head_sha"] || got.PRNumber == nil || *got.PRNumber != 12047 ||
		got.Event == nil || *got.Event != "pull_request" || got.HeadBranch == nil || *got.HeadBranch != run["head_branch"] ||
		got.CreatedAt == nil || !got.CreatedAt.Equal(created) || !got.StartedAt.Equal(started) || !got.HeadCommitAt.Equal(headCommit) ||
		got.CompletedAt == nil || !got.CompletedAt.Equal(done) || got.Conclusion == nil || string(*got.Conclusion) != run["conclusion"] ||
		got.URL != run["html_url"] {
		t.Fatalf("the stored run = %+v, want PR-checks attempt %d of the delivery's run as GitHub answers it: %v", got, attempt, run)
	}
	if stored.proof == nil || *stored.proof != attempt {
		t.Fatalf("the stored run carries the final jobs proof of attempt %s, want attempt %d", describeCount(stored.proof), attempt)
	}
	if len(stored.jobs) != 1 || stored.jobs[0].Name != "checks" || stored.jobs[0].CompletedAt == nil || !stored.jobs[0].CompletedAt.Equal(done) {
		t.Fatalf("the stored jobs = %+v, want attempt %d's one job completed at %s", stored.jobs, attempt, describeMoment(&done))
	}
}

// TestDeliveryRelayedChecksTheIntakeStoresASameRepositoryRunAndItsJobs: the payload the listener
// relays for a real same-repository pull_request run of the PR-checks workflow (the fixture, built
// through contracts.GithubEnvelopes) goes through routeWorkflowEnvelope. Each delivery costs one run
// read and one read of the jobs of the attempt that read names (/attempts/{n}/jobs), and stores the
// run with every fact GitHub answers, its jobs and that attempt's final proof: for a first attempt,
// and for a rerun, whose attempt 2 replaces the stored attempt 1.
func TestDeliveryRelayedChecksTheIntakeStoresASameRepositoryRunAndItsJobs(t *testing.T) {
	t.Parallel()
	first := map[string]any{"run_attempt": float64(1), "run_started_at": "2026-12-24T13:54:40Z", "updated_at": "2026-12-24T13:59:58Z", "conclusion": "failure"}
	for _, row := range []struct {
		name       string
		deliveries []map[string]any
	}{
		{name: "a first attempt", deliveries: []map[string]any{first}},
		{name: "a rerun", deliveries: []map[string]any{first, nil}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := relayedChecksSettings(t, ctx, pool, relayedChecksPath)
			github := newRunsGitHub(t, relayedChecksRepo)
			in := &Intake{pool: pool, github: github.client, heldDurable: heldDurable{tuning: tuningFor(t), clock: clock.Real()}}
			for i, over := range row.deliveries {
				body := relayedChecksDelivery(t, over)
				answer, jobs := relayedChecksAnswer(body)
				github.put(relayedChecksRun, answer, jobs)
				github.take()
				if _, err := in.routeWorkflowEnvelope(withDeliveryID(ctx, fmt.Sprintf("relayed-checks-%d", i)), &settings, relayedChecksPayload(t, body)); err != nil {
					t.Fatalf("route delivery %d: %v", i+1, err)
				}
				requireAsked(t, fmt.Sprintf("the intake's store of delivery %d", i+1), github.take(),
					fmt.Sprintf("GET /repos/%s/actions/runs/%d", relayedChecksRepo, relayedChecksRun),
					fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/%v/jobs", relayedChecksRepo, relayedChecksRun, answer["run_attempt"]))
				requireRelayedChecksRun(t, ctx, pool, body)
			}
		})
	}
}

// TestDeliveryRelayedChecksOnlyACompletedEnvelopeReadsGitHub: the listener relays each envelope of
// the fixture's same-repository PR-checks run in turn, requested, in_progress and completed, for a
// first attempt and then for a rerun, and the intake routes each one (routeWorkflowEnvelope). A
// requested or in_progress envelope costs no GitHub read, both where Dispatch holds no row of the
// run and where it holds the attempt before, completed. A completed envelope costs one read of the
// run and one read of the jobs of the attempt that read names (/attempts/{n}/jobs); after it the
// run is stored as GitHub answers it, with that attempt's jobs and proof.
func TestDeliveryRelayedChecksOnlyACompletedEnvelopeReadsGitHub(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := relayedChecksSettings(t, ctx, pool, relayedChecksPath)
	github := newRunsGitHub(t, relayedChecksRepo)
	runRead := fmt.Sprintf("GET /repos/%s/actions/runs/%d", relayedChecksRepo, relayedChecksRun)
	for _, attempt := range []struct {
		number                         int
		started, running, done, result string
	}{
		{number: 1, started: "2026-12-24T13:54:40Z", running: "2026-12-24T13:54:45Z", done: "2026-12-24T13:59:58Z", result: "failure"},
		{number: 2, started: "2026-12-24T14:00:14Z", running: "2026-12-24T14:00:15Z", done: "2026-12-24T14:57:22Z", result: "cancelled"},
	} {
		for _, envelope := range []struct {
			action, status, updated string
			conclusion              any
		}{
			{action: "requested", status: "queued", updated: attempt.started},
			{action: "in_progress", status: "in_progress", updated: attempt.running},
			{action: "completed", status: "completed", updated: attempt.done, conclusion: attempt.result},
		} {
			body := relayedChecksDelivery(t, map[string]any{
				"run_attempt": float64(attempt.number), "run_started_at": attempt.started,
				"status": envelope.status, "conclusion": envelope.conclusion, "updated_at": envelope.updated,
			})
			body["action"] = envelope.action
			answer, jobs := relayedChecksAnswer(body)
			github.put(relayedChecksRun, answer, jobs)
			routeListenerEnvelopes(t, ctx, pool, github, settings, body, fmt.Sprintf("attempt-%d-%s", attempt.number, envelope.action))
			what := fmt.Sprintf("the intake's handling of attempt %d's %s envelope", attempt.number, envelope.action)
			if envelope.action != "completed" {
				requireAsked(t, what, github.take())
				continue
			}
			requireAsked(t, what, github.take(), runRead, fmt.Sprintf("%s/attempts/%d/jobs", runRead, attempt.number))
			requireRelayedChecksRun(t, ctx, pool, body)
		}
	}
}

func relayedCompletionIntake(t *testing.T, ctx context.Context, pool *store.Pool, github *runsGitHub) *bus.Client {
	t.Helper()
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 1
	startIntake(t, newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), github.client,
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	return natsClient
}

func publishChecksCompletion(t *testing.T, natsClient *bus.Client, settings DeliverySettings, runID int64, created time.Time) string {
	t.Helper()
	payload, err := json.Marshal(map[string]string{
		"kind": "workflow", "action": "completed", "repo": settings.DeployRepo, "path": settings.PRChecksWorkflowPath,
		"event": "pull_request", "status": "completed", "conclusion": "success",
		"run_id": strconv.FormatInt(runID, 10), "run_attempt": "1",
		"created_at": formatWindowBound(created), "head_commit_at": formatWindowBound(created.Add(-time.Minute)),
	})
	if err != nil {
		t.Fatal(err)
	}
	id := testID(t)
	if _, err := natsClient.PublishAckWithin(testwait.Context(t), contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: id, TraceID: "test-trace", IssuedAt: time.Now().UnixMilli(),
		Topic:   contracts.GithubWorkflowSubject("acme", "widgets", "pr-checks.yml", "completed"),
		Payload: string(payload),
	}); err != nil {
		t.Fatalf("publish the completion of run %d: %v", runID, err)
	}
	return id
}

func deliveryEffects(t *testing.T, ctx context.Context, pool *store.Pool, delivery string) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `select effect from applied_deliveries where delivery_id = $1 order by effect`, delivery)
	if err != nil {
		t.Fatalf("read the receipts of delivery %s: %v", delivery, err)
	}
	effects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the receipts of delivery %s: %v", delivery, err)
	}
	return effects
}

func requireReplayedCompletion(t *testing.T, ctx context.Context, pool *store.Pool, github *runsGitHub, runID int64, done time.Time) {
	t.Helper()
	NewReconcile(pool, github.client, events.NewBroker(), NewAttributor()).runOnce(ctx)
	stored, found := readStoredRun(t, ctx, pool, deliveryRepo, runID)
	if !found || stored.run.Kind != DeliveryRunKindPRChecks || stored.run.CompletedAt == nil || !stored.run.CompletedAt.Equal(done) ||
		stored.proof == nil || *stored.proof != 1 {
		t.Fatalf("after the replay run %d is stored as %+v (found %v) with the final proof of attempt %s, want PR-checks attempt 1 completed at %s with attempt 1's proof",
			runID, stored.run, found, describeCount(stored.proof), describeMoment(&done))
	}
	if owed := owedCount(t, ctx, pool); owed != 0 {
		t.Fatalf("%d envelopes are still owed after the replay stored the run, want none", owed)
	}
}

// TestDeliveryRelayedChecksACompletionWhoseRunReadFailsIsOwedAndReplayed: the listener relays a
// same-repository PR-checks run's completion, and GitHub fails the intake's read of the run with a
// 503. The completion is not lost: once the deliveries allowed are spent, the intake keeps the
// envelope in delivery_owed_envelopes before it acknowledges it. After GitHub recovers, the
// reconcile's replay stores the run completed with its jobs and attempt 1's proof, and clears it.
func TestDeliveryRelayedChecksACompletionWhoseRunReadFailsIsOwedAndReplayed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	github := newRunsGitHub(t, settings.DeployRepo)
	const runID = 9901
	created := time.Now().Add(-60 * 24 * time.Hour).UTC().Truncate(time.Second)
	done := created.Add(20 * time.Minute)
	run, jobs := checksRunAnswer(settings.DeployRepo, settings.PRChecksWorkflowPath, runID, 1, created, created, &done)
	github.put(runID, run, jobs)
	github.answerRunWith(runID, http.StatusServiceUnavailable)
	natsClient := relayedCompletionIntake(t, ctx, pool, github)

	publishChecksCompletion(t, natsClient, settings, runID, created)
	awaitAcknowledged(t, natsClient)
	if owed := owedCount(t, ctx, pool); owed != 1 {
		t.Fatalf("the intake acknowledged the completion whose run read failed with %d owed envelopes, want it kept as 1", owed)
	}

	github.answerRunWith(runID, 0)
	requireReplayedCompletion(t, ctx, pool, github, runID, done)
}

// TestDeliveryRelayedChecksACompletionGitHubStillReportsRunningIsOwedUntilItCompletes: the listener
// relays a completion of attempt 1, but GitHub's REST read of the run still reports attempt 1 in
// progress. The intake does not take that as the stored completion: it keeps the envelope in
// delivery_owed_envelopes before it acknowledges it. Once GitHub reports the run completed, the
// reconcile's replay stores it completed with its jobs and attempt 1's proof, and clears it.
func TestDeliveryRelayedChecksACompletionGitHubStillReportsRunningIsOwedUntilItCompletes(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	github := newRunsGitHub(t, settings.DeployRepo)
	const runID = 9902
	created := time.Now().Add(-60 * 24 * time.Hour).UTC().Truncate(time.Second)
	done := created.Add(20 * time.Minute)
	running, runningJobs := checksRunAnswer(settings.DeployRepo, settings.PRChecksWorkflowPath, runID, 1, created, created, nil)
	github.put(runID, running, runningJobs)
	natsClient := relayedCompletionIntake(t, ctx, pool, github)

	publishChecksCompletion(t, natsClient, settings, runID, created)
	awaitAcknowledged(t, natsClient)
	if owed := owedCount(t, ctx, pool); owed != 1 {
		t.Fatalf("the intake acknowledged a completion GitHub still reports running with %d owed envelopes, want it kept as 1", owed)
	}

	completed, jobs := checksRunAnswer(settings.DeployRepo, settings.PRChecksWorkflowPath, runID, 1, created, created, &done)
	github.put(runID, completed, jobs)
	requireReplayedCompletion(t, ctx, pool, github, runID, done)
}

// TestDeliveryRelayedChecksReadsTheJobsOfTheAttemptItsRunReadNamed: the listener relays attempt 2's
// completion. GitHub's read of the run answers attempt 2 completed, and GitHub then starts and
// finishes attempt 3 before the intake reads the jobs. The intake reads attempt 2's own jobs listing
// (/attempts/2/jobs), never the latest attempt's: the row is completed attempt 2 with attempt 2's
// jobs and proof, and no job of attempt 3 is recorded as attempt 2's.
func TestDeliveryRelayedChecksReadsTheJobsOfTheAttemptItsRunReadNamed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	github := newRunsGitHub(t, settings.DeployRepo)
	const runID = 9921
	created := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	secondStart, secondDone := created.Add(10*time.Minute), created.Add(20*time.Minute)
	thirdStart, thirdDone := created.Add(30*time.Minute), created.Add(40*time.Minute)
	second, secondJobs := checksRunAnswer(settings.DeployRepo, settings.PRChecksWorkflowPath, runID, 2, created, secondStart, &secondDone)
	third, thirdJobs := checksRunAnswer(settings.DeployRepo, settings.PRChecksWorkflowPath, runID, 3, created, thirdStart, &thirdDone)
	github.put(runID, second, secondJobs)
	github.onRunRead(runID, func() {
		github.runs[runID], github.jobs[runID] = third, thirdJobs
		github.earlierJobs[fmt.Sprintf("%d/2", runID)] = secondJobs
	})
	in := &Intake{pool: pool, github: github.client, heldDurable: heldDurable{tuning: tuningFor(t), clock: clock.Real()}}
	payload := map[string]string{
		"kind": "workflow", "action": "completed", "repo": settings.DeployRepo, "path": settings.PRChecksWorkflowPath,
		"event": "pull_request", "status": "completed", "conclusion": "success",
		"run_id": strconv.FormatInt(runID, 10), "run_attempt": "2", "created_at": formatWindowBound(created),
	}
	if _, err := in.routeWorkflowEnvelope(withDeliveryID(ctx, "relayed-attempt-2"), &settings, payload); err != nil {
		t.Fatalf("route attempt 2's completion: %v", err)
	}

	requireAsked(t, "the intake's store of attempt 2's completion", github.take(),
		fmt.Sprintf("GET /repos/%s/actions/runs/%d", settings.DeployRepo, runID),
		fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/2/jobs", settings.DeployRepo, runID))
	stored, found := readStoredRun(t, ctx, pool, settings.DeployRepo, runID)
	switch {
	case !found || stored.run.RunAttempt == nil || *stored.run.RunAttempt != 2 || stored.run.CompletedAt == nil || !stored.run.CompletedAt.Equal(secondDone):
		t.Fatalf("run %d is stored as %+v (found %v), want attempt 2 completed at %s", runID, stored.run, found, describeMoment(&secondDone))
	case stored.proof == nil || *stored.proof != 2:
		t.Fatalf("run %d carries the final jobs proof of attempt %s, want attempt 2", runID, describeCount(stored.proof))
	case len(stored.jobs) != 1 || stored.jobs[0].CompletedAt == nil || !stored.jobs[0].CompletedAt.Equal(secondDone):
		t.Fatalf("run %d's stored jobs = %+v, want attempt 2's one job, completed at %s, not attempt 3's", runID, stored.jobs, describeMoment(&secondDone))
	}
}

// TestDeliveryRelayedChecksAShortJobsListingLeavesTheCompletionOwedWithNoJobsReceipt: the listener
// relays a completion, GitHub's read of the run reports it completed, and GitHub's jobs listing of
// that attempt counts one job more than it returns, with no next page. That read proves nothing: the
// intake keeps the envelope in delivery_owed_envelopes before it acknowledges it, and records no
// run_jobs receipt for the delivery. Once GitHub lists the jobs whole, the replay stores them with
// attempt 1's proof and records the delivery's run_jobs receipt.
func TestDeliveryRelayedChecksAShortJobsListingLeavesTheCompletionOwedWithNoJobsReceipt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	github := newRunsGitHub(t, settings.DeployRepo)
	const runID = 9903
	created := time.Now().Add(-60 * 24 * time.Hour).UTC().Truncate(time.Second)
	done := created.Add(20 * time.Minute)
	run, jobs := checksRunAnswer(settings.DeployRepo, settings.PRChecksWorkflowPath, runID, 1, created, created, &done)
	github.put(runID, run, jobs)
	github.countJobsMore(1)
	natsClient := relayedCompletionIntake(t, ctx, pool, github)

	delivery := publishChecksCompletion(t, natsClient, settings, runID, created)
	awaitAcknowledged(t, natsClient)
	if owed := owedCount(t, ctx, pool); owed != 1 {
		t.Fatalf("the intake acknowledged a completion whose jobs listing was short with %d owed envelopes, want it kept as 1", owed)
	}
	if effects := deliveryEffects(t, ctx, pool, delivery); slices.Contains(effects, effectRunJobs) {
		t.Fatalf("delivery %s holds the receipts %v after a short jobs listing, want no %s receipt", delivery, effects, effectRunJobs)
	}

	github.countJobsMore(0)
	requireReplayedCompletion(t, ctx, pool, github, runID, done)
	if effects := deliveryEffects(t, ctx, pool, delivery); !slices.Contains(effects, effectRunJobs) {
		t.Fatalf("delivery %s holds the receipts %v after the replay proved its jobs, want a %s receipt", delivery, effects, effectRunJobs)
	}
}

type owedCompletionRig struct {
	t        *testing.T
	ctx      context.Context
	pool     *store.Pool
	settings DeliverySettings
	github   *runsGitHub
	runID    int64
	created  time.Time
	done     time.Time
	delivery string
}

func newOwedCompletionRig(t *testing.T, runID int64) *owedCompletionRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	github := newRunsGitHub(t, settings.DeployRepo)
	created := time.Now().Add(-60 * 24 * time.Hour).UTC().Truncate(time.Second)
	done := created.Add(20 * time.Minute)
	run, jobs := checksRunAnswer(settings.DeployRepo, settings.PRChecksWorkflowPath, runID, 1, created, created, &done)
	github.put(runID, run, jobs)
	return &owedCompletionRig{t: t, ctx: ctx, pool: pool, settings: settings, github: github, runID: runID, created: created, done: done}
}

func (r *owedCompletionRig) publish() {
	r.t.Helper()
	natsClient := relayedCompletionIntake(r.t, r.ctx, r.pool, r.github)
	r.delivery = publishChecksCompletion(r.t, natsClient, r.settings, r.runID, r.created)
	awaitAcknowledged(r.t, natsClient)
}

func (r *owedCompletionRig) replay() []string {
	r.t.Helper()
	r.github.take()
	reconcile := NewReconcile(r.pool, r.github.client, events.NewBroker(), NewAttributor())
	reconcile.log = tuningFor(r.t).log
	failed, err := reconcile.replayOwedDeliveries(r.ctx, &r.settings, time.Now().Add(2*maxOwedBackoff), true, nil)
	if err != nil || len(failed) != 0 {
		r.t.Fatalf("replay the owed envelopes = %d failures, %v; want each one applied or owed again", len(failed), err)
	}
	return r.github.take()
}

func (r *owedCompletionRig) requireOwed(when string, owed int, jobsReceipt bool) {
	r.t.Helper()
	if got := owedCount(r.t, r.ctx, r.pool); got != owed {
		r.t.Fatalf("%s: %d envelopes are owed, want %d", when, got, owed)
	}
	if effects := deliveryEffects(r.t, r.ctx, r.pool, r.delivery); slices.Contains(effects, effectRunJobs) != jobsReceipt {
		r.t.Fatalf("%s: delivery %s holds the receipts %v; want a %s receipt: %t", when, r.delivery, effects, effectRunJobs, jobsReceipt)
	}
}

func (r *owedCompletionRig) requireStored(when string, jobs bool) {
	r.t.Helper()
	stored, found := readStoredRun(r.t, r.ctx, r.pool, r.settings.DeployRepo, r.runID)
	switch {
	case !found || stored.run.RunAttempt == nil || *stored.run.RunAttempt != 1 || stored.run.CompletedAt == nil || !stored.run.CompletedAt.Equal(r.done):
		r.t.Fatalf("%s: run %d is stored as %+v (found %v), want attempt 1 completed at %s", when, r.runID, stored.run, found, describeMoment(&r.done))
	case !jobs && (len(stored.jobs) != 0 || stored.proof != nil):
		r.t.Fatalf("%s: run %d holds the jobs %+v with the final proof of attempt %s, want no job and no proof", when, r.runID, stored.jobs, describeCount(stored.proof))
	case jobs && (len(stored.jobs) != 1 || stored.jobs[0].CompletedAt == nil || !stored.jobs[0].CompletedAt.Equal(r.done) || stored.proof == nil || *stored.proof != 1):
		r.t.Fatalf("%s: run %d holds the jobs %+v with the final proof of attempt %s, want attempt 1's one job and proof", when, r.runID, stored.jobs, describeCount(stored.proof))
	}
}

func (r *owedCompletionRig) requireNotStored(when string) {
	r.t.Helper()
	if stored, found := readStoredRun(r.t, r.ctx, r.pool, r.settings.DeployRepo, r.runID); found {
		r.t.Fatalf("%s: run %d is stored as %+v, want no row", when, r.runID, stored.run)
	}
}

// TestDeliveryRelayedChecksAJobsListing404KeepsTheCompletionOwed (R2): the listener relays a
// completion of attempt 1, GitHub's read of the run reports attempt 1 completed, and GitHub answers
// that attempt's numbered jobs listing (/attempts/1/jobs) with a 404. The run is there, so its jobs
// are still owed: the intake stores the run, writes its one acceptedRelayLine whether or not the
// jobs read then succeeds, keeps the envelope in delivery_owed_envelopes before it acknowledges it,
// and records no run_jobs receipt for the delivery, and a replay that meets the same 404 keeps the
// envelope owed. Once GitHub answers the listing, the next replay stores attempt 1's job and proof,
// records the delivery's run_jobs receipt and clears the envelope. Neither replay writes a line: the
// delivery's run write committed on the live intake, and the intake's and the replay's loggers write
// to one recorder. The controls answer the run read itself with a 404, on the live intake and on the
// replay of an envelope a 503 left owed: the run is gone, so the envelope ends and no row is stored.
func TestDeliveryRelayedChecksAJobsListing404KeepsTheCompletionOwed(t *testing.T) {
	t.Parallel()
	t.Run("a 404 on the numbered jobs listing", func(t *testing.T) {
		t.Parallel()
		r := newOwedCompletionRig(t, 9904)
		r.github.answerJobsWith(r.runID, "1", http.StatusNotFound)
		var records logtest.Recorder
		tuningFor(t).log = slog.New(&records)
		r.publish()
		r.requireOwed("after the intake met the 404 on attempt 1's jobs listing", 1, false)
		r.requireStored("after the intake met the 404 on attempt 1's jobs listing", false)
		lines := acceptedLines{t: t, records: &records, repo: r.settings.DeployRepo}
		lines.require("the intake's handling of the completion whose jobs listing answered 404 (the line does not wait for the jobs read)",
			&acceptedRelay{runID: r.runID, attempt: 1, conclusion: "success"})

		runRead := fmt.Sprintf("GET /repos/%s/actions/runs/%d", r.settings.DeployRepo, r.runID)
		requireAsked(t, "the replay that meets the same 404", r.replay(), runRead, runRead+"/attempts/1/jobs")
		r.requireOwed("after a replay met the same 404", 1, false)
		lines.require("the replay that meets the same 404, after the delivery's run write committed", nil)

		r.github.answerJobsWith(r.runID, "1", 0)
		requireAsked(t, "the replay once GitHub answers the jobs listing", r.replay(), runRead, runRead+"/attempts/1/jobs")
		r.requireOwed("after the replay read attempt 1's jobs", 0, true)
		r.requireStored("after the replay read attempt 1's jobs", true)
		lines.require("the replay that reads attempt 1's jobs, after the delivery's run write committed", nil)
	})
	t.Run("control: a 404 on the run read", func(t *testing.T) {
		t.Parallel()
		r := newOwedCompletionRig(t, 9905)
		r.github.answerRunWith(r.runID, http.StatusNotFound)
		r.publish()
		r.requireOwed("after the intake met the 404 on the run read", 0, false)
		r.requireNotStored("after the intake met the 404 on the run read")
	})
	t.Run("control: a 404 on the run read at the replay", func(t *testing.T) {
		t.Parallel()
		r := newOwedCompletionRig(t, 9906)
		r.github.answerRunWith(r.runID, http.StatusServiceUnavailable)
		r.publish()
		r.requireOwed("after the intake met a 503 on the run read", 1, false)
		r.github.answerRunWith(r.runID, http.StatusNotFound)
		r.replay()
		r.requireOwed("after the replay met the 404 on the run read", 0, false)
		r.requireNotStored("after the replay met the 404 on the run read")
	})
}

// TestDeliveryRelayedChecksALateInProgressEnvelopeKeepsTheStoredCompletion: the intake stored the
// fixture's same-repository run from its completed envelope: attempt 2 completed, with attempt 2's
// jobs and proof. That attempt's in_progress envelope then arrives late, while GitHub would answer a
// read of the run with a stale snapshot of attempt 2 still in progress. The intake asks GitHub
// nothing for that envelope, and the row keeps its completion, conclusion, proof and jobs.
func TestDeliveryRelayedChecksALateInProgressEnvelopeKeepsTheStoredCompletion(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := relayedChecksSettings(t, ctx, pool, relayedChecksPath)
	github := newRunsGitHub(t, relayedChecksRepo)
	completed := relayedChecksDelivery(t, nil)
	routeRelayedChecks(t, ctx, pool, github, settings, completed)
	requireRelayedChecksRun(t, ctx, pool, completed)

	late := relayedChecksDelivery(t, map[string]any{"status": "in_progress", "conclusion": nil, "updated_at": "2026-12-24T14:00:15Z"})
	late["action"] = "in_progress"
	github.take()
	routeRelayedChecks(t, ctx, pool, github, settings, late)
	requireAsked(t, "the intake's handling of the late in_progress envelope", github.take())
	requireRelayedChecksRun(t, ctx, pool, completed)
}

// TestDeliveryRelayedChecksAnEnvelopeOfAnAttemptGitHubNeverRanWritesNothing (T2): requested and
// in_progress envelopes name attempt 3 of the fixture's same-repository run, an attempt GitHub has
// not run: GitHub's read of the run would answer attempt 2, completed. The intake asks GitHub
// nothing for them and writes nothing: no row of the run, of its attempts or of its jobs changes,
// where Dispatch holds no row of the run and where it holds attempt 2 completed. Attempt 2's
// completed envelope, which GitHub's read confirms, is stored with attempt 2's jobs and proof. Once
// GitHub runs attempt 3 and its completed envelope arrives, the run is stored as attempt 3
// completed, with attempt 3's jobs and proof.
func TestDeliveryRelayedChecksAnEnvelopeOfAnAttemptGitHubNeverRanWritesNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := relayedChecksSettings(t, ctx, pool, relayedChecksPath)
	github := newRunsGitHub(t, relayedChecksRepo)
	runRead := fmt.Sprintf("GET /repos/%s/actions/runs/%d", relayedChecksRepo, relayedChecksRun)
	second := relayedChecksDelivery(t, nil)
	answer, jobs := relayedChecksAnswer(second)
	github.put(relayedChecksRun, answer, jobs)
	neverRun := func(held string) {
		t.Helper()
		for _, envelope := range []struct{ action, status string }{{action: "requested", status: "queued"}, {action: "in_progress", status: "in_progress"}} {
			body := relayedChecksDelivery(t, map[string]any{
				"run_attempt": float64(3), "run_started_at": "2026-12-24T15:00:00Z", "status": envelope.status, "conclusion": nil, "updated_at": "2026-12-24T15:00:05Z",
			})
			body["action"] = envelope.action
			before := runRowsFingerprint(t, ctx, pool, relayedChecksRepo, relayedChecksRun)
			routeListenerEnvelopes(t, ctx, pool, github, settings, body, fmt.Sprintf("attempt-3-%s-over-%s", envelope.action, held))
			requireAsked(t, fmt.Sprintf("the intake's handling of attempt 3's %s envelope where Dispatch holds %s", envelope.action, held), github.take())
			if after := runRowsFingerprint(t, ctx, pool, relayedChecksRepo, relayedChecksRun); after != before {
				t.Fatalf("attempt 3's %s envelope, where Dispatch holds %s, changed the rows of run %d from %q to %q; want no write: an envelope of any action but completed writes nothing",
					envelope.action, held, relayedChecksRun, before, after)
			}
		}
	}

	neverRun("no row of the run")
	routeListenerEnvelopes(t, ctx, pool, github, settings, second, "attempt-2-completed")
	requireAsked(t, "the intake's handling of attempt 2's completed envelope", github.take(), runRead, runRead+"/attempts/2/jobs")
	requireRelayedChecksRun(t, ctx, pool, second)

	neverRun("attempt 2 completed")
	requireRelayedChecksRun(t, ctx, pool, second)

	third := relayedChecksDelivery(t, map[string]any{
		"run_attempt": float64(3), "run_started_at": "2026-12-24T15:00:00Z", "updated_at": "2026-12-24T15:40:00Z", "conclusion": "success",
	})
	routeRelayedChecks(t, ctx, pool, github, settings, third)
	requireAsked(t, "the intake's handling of attempt 3's completed envelope", github.take(), runRead, runRead+"/attempts/3/jobs")
	requireRelayedChecksRun(t, ctx, pool, third)
}

// TestDeliveryRelayedChecksThePollReadsTheAttemptItListsAgain: the intake stored a PR-checks run
// from attempt 1's completed envelope, with attempt 1's jobs and proof. The poll then lists the run
// at attempt 1, completed, as the relay stored it, and reads the jobs of the attempt its listing
// names (/attempts/1/jobs), never the latest attempt's. Where GitHub has run attempt 2 since the
// listing, with a failed job, that read answers attempt 1's own job, and the poll's write leaves
// attempt 1's job row. Where GitHub's answer counts one job more than it lists, or lists one job
// twice, it is partial: the poll writes none of it and returns an error, so the pass reads that
// window again. In each row the run keeps its stored completion, job row and proof.
func TestDeliveryRelayedChecksThePollReadsTheAttemptItListsAgain(t *testing.T) {
	t.Parallel()
	const id = 9986
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rerunStart, rerunDone := done.Add(10*time.Minute), done.Add(15*time.Minute)
	lint := map[string]any{
		"id": id*10 + 9, "name": "lint", "run_attempt": 1, "head_sha": fmt.Sprintf("%040x", id), "status": "completed", "conclusion": "success",
		"started_at": formatWindowBound(created), "completed_at": formatWindowBound(done), "steps": []any{},
	}
	for _, row := range []struct {
		name    string
		answer  func(rig *checksRig, first []map[string]any)
		partial bool
	}{
		{
			name: "GitHub has run attempt 2 since the listing",
			answer: func(rig *checksRig, first []map[string]any) {
				rerun, rerunJobs := checksRunAnswer(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, id, 2, created, rerunStart, &rerunDone)
				rerunJobs[0]["conclusion"] = "failure"
				rig.github.put(id, rerun, rerunJobs)
				rig.github.putAttemptJobs(id, 1, first)
			},
		},
		{
			name: "a jobs answer that counts one job more than it lists", partial: true,
			answer: func(rig *checksRig, _ []map[string]any) {
				rig.github.put(id, rig.github.answerOf(id), []map[string]any{lint})
				rig.github.countJobsMore(1)
			},
		},
		{
			name: "a jobs answer that lists one job twice", partial: true,
			answer: func(rig *checksRig, _ []map[string]any) {
				rig.github.put(id, rig.github.answerOf(id), []map[string]any{lint, lint})
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newChecksRig(t)
			repo := rig.settings.DeployRepo
			listing, first := checksRunAnswer(repo, rig.settings.PRChecksWorkflowPath, id, 1, created, created, &done)
			rig.github.put(id, listing, first)
			rig.relayCompletion(id, 1)
			rig.requireCompleted(id, 1, done)

			row.answer(rig, first)
			owner, name := rig.ownerAndName()
			err := rig.reconcile.storeListedCheckRun(rig.ctx, owner, name, repo, rig.settings.Production(), fetchedOf(t, listing), nil, nil)
			asked := rig.github.take()
			rig.requireCompleted(id, 1, done)
			requireAsked(t, "the poll's write where "+row.name, asked, fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/1/jobs", repo, id))
			switch {
			case row.partial && err == nil:
				t.Fatalf("the poll's write of run %d where %s returned no error, want the partial read reported, so the pass reads the window again", id, row.name)
			case !row.partial && err != nil:
				t.Fatalf("the poll's write of run %d where %s: %v", id, row.name, err)
			}
		})
	}
}

// TestDeliveryRelayedChecksThePollWritingAfterTheIntakeKeepsTheCompletion: the poll lists a
// PR-checks run and decides whose jobs it skips (ListRunIDsSkippingJobs) before the intake stores
// the run's completed envelope with its jobs and proof, and it writes its listing after that
// (storeListedCheckRun). The poll's write keeps the relayed completion: the run keeps its stored
// attempt, completion, proof and jobs. Each row is a listing GitHub answered before the relay: the
// relayed attempt still running; the relayed attempt completed as the relay stored it, after which
// the poll reads that attempt's numbered jobs listing (/attempts/1/jobs); and the attempt before a
// relayed rerun, completed.
func TestDeliveryRelayedChecksThePollWritingAfterTheIntakeKeepsTheCompletion(t *testing.T) {
	t.Parallel()
	const id = 9988
	created := checksStart.Add(-40 * time.Minute)
	firstDone, rerunStart, done := created.Add(5*time.Minute), created.Add(10*time.Minute), checksStart.Add(-20*time.Minute)
	for _, row := range []struct {
		name          string
		relayed       int
		relayedStart  time.Time
		listed        int
		listedDone    *time.Time
		pollReadsJobs bool
	}{
		{name: "a stale listing of the relayed attempt still running", relayed: 1, relayedStart: created, listed: 1},
		{name: "an equal listing of the relayed attempt completed", relayed: 1, relayedStart: created, listed: 1, listedDone: &done, pollReadsJobs: true},
		{name: "a listing of the attempt before a relayed rerun", relayed: 2, relayedStart: rerunStart, listed: 1, listedDone: &firstDone},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newChecksRig(t)
			repo := rig.settings.DeployRepo
			listing, _ := checksRunAnswer(repo, rig.settings.PRChecksWorkflowPath, id, row.listed, created, created, row.listedDone)
			listed := fetchedOf(t, listing)
			skip, err := ListRunIDsSkippingJobs(rig.ctx, rig.pool, repo, []FetchedRun{listed})
			if err != nil || len(skip) != 0 {
				t.Fatalf("the poll's skip set before the relay = %v, %v; want no run, as Dispatch holds none yet", skip, err)
			}
			rig.putChecksRun(id, row.relayed, created, row.relayedStart, &done)
			rig.relayCompletion(id, row.relayed)
			rig.requireCompleted(id, row.relayed, done)

			owner, name := rig.ownerAndName()
			if err := rig.reconcile.storeListedCheckRun(rig.ctx, owner, name, repo, rig.settings.Production(), listed, skip, nil); err != nil {
				t.Fatalf("write %s of run %d as the poll does after the relay: %v", row.name, id, err)
			}
			asked := rig.github.take()
			if row.pollReadsJobs {
				requireAsked(t, "the poll's write of "+row.name, asked, fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/1/jobs", repo, id))
			}
			rig.requireCompleted(id, row.relayed, done)
		})
	}
}

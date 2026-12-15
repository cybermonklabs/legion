package delivery

// The edges of the owed reads (reads_owed.go) and of the scans' tallies (scanRecoveries) that a
// replay, a late event, an earlier attempt, a database away and a scan that failed reach. Every
// case reads only the intake's and the reconcile's effects: its rows, its acknowledgements and its
// log lines.

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

// edgeRun is what edgeRunGitHub's GitHub answers of deploy run 78 of acme/widgets when asked: a 500
// while failing, and otherwise its attempt, completed and successful or still in progress. Where
// rerun, the listing of a later attempt's jobs also holds a job the attempt before it ran, as a
// re-run of some jobs makes. While listingsFail, each listing of its jobs answers 502. listings
// counts the listings of its jobs GitHub answered with the jobs.
type edgeRun struct {
	mu           sync.Mutex
	attempt      int
	completed    bool
	failing      bool
	rerun        bool
	listingsFail bool
	listings     int
}

// answer sets what GitHub answers of the run from now on.
func (r *edgeRun) answer(attempt int, completed, failing bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempt, r.completed, r.failing = attempt, completed, failing
}

// rerunSome has a later attempt's listing hold a job the attempt before it ran, from now on.
func (r *edgeRun) rerunSome() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rerun = true
}

// failListings has each listing of the run's jobs answer 502 while fail, from now on.
func (r *edgeRun) failListings(fail bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listingsFail = fail
}

// listed is how many listings of the run's jobs GitHub has answered.
func (r *edgeRun) listed() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.listings
}

// edgeRunGitHub is a GitHub answering run 78 and its one production job as run holds them when
// asked, and a reconcile pass nothing new (answerGitHub).
func edgeRunGitHub(t *testing.T, run *edgeRun) *fakeGitHub {
	fake := newFakeGitHub(t)
	const started, finished = "2024-01-01T07:00:00Z", "2024-01-01T08:00:00Z"
	read := func() (int, bool, bool) {
		run.mu.Lock()
		defer run.mu.Unlock()
		return run.attempt, run.completed, run.failing
	}
	fake.handle("GET /repos/acme/widgets/actions/runs/78", func(w http.ResponseWriter, _ *http.Request) {
		attempt, completed, failing := read()
		if failing {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		answer := map[string]any{
			"id": 78, "run_attempt": attempt, "head_sha": fmt.Sprintf("%040x", 78), "status": "in_progress", "conclusion": nil,
			"html_url": "https://github.com/acme/widgets/actions/runs/78", "head_branch": "main", "event": "push",
			"created_at": started, "run_started_at": started, "updated_at": finished,
			"head_commit": map[string]any{"id": fmt.Sprintf("%040x", 78), "message": "chore: a commit", "timestamp": started},
		}
		if completed {
			answer["status"], answer["conclusion"] = "completed", "success"
		}
		mustEncode(t, w, answer)
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/78/jobs", func(w http.ResponseWriter, _ *http.Request) {
		run.mu.Lock()
		if run.listingsFail {
			run.mu.Unlock()
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		run.listings++
		attempt, rerun := run.attempt, run.rerun
		run.mu.Unlock()
		jobs := []any{map[string]any{
			"name": "widgets-release / widgets-release", "status": "completed", "conclusion": "success", "run_attempt": attempt,
			"started_at": started, "completed_at": finished,
		}}
		if rerun && attempt > 1 {
			jobs = append(jobs, map[string]any{
				"name": "build", "status": "completed", "conclusion": "success", "run_attempt": attempt - 1,
				"started_at": started, "completed_at": started,
			})
		}
		mustEncode(t, w, map[string]any{"total_count": len(jobs), "jobs": jobs})
	})
	answerGitHub(t, fake, nil)
	return fake
}

// edgeRunEnvelope is the envelope of run 78 of the deploy workflow at path for action, naming
// attempt.
func edgeRunEnvelope(path, action string, attempt int) map[string]string {
	return map[string]string{"kind": "workflow", "action": action, "repo": "acme/widgets", "path": path, "run_id": "78", "run_attempt": fmt.Sprint(attempt)}
}

const (
	edgeOwedRuns      = `select count(*) from delivery_reads_owed where repo = 'acme/widgets' and subject = 'run' and number = 78`
	edgeOwedCompleted = edgeOwedRuns + ` and completed`
	edgeCompletedRuns = `select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 78 and completed_at is not null`
	edgeRunningRuns   = `select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 78 and completed_at is null`
	edgeReleaseJobs   = `select count(*) from delivery_run_jobs where repo = 'acme/widgets' and run_id = 78 and conclusion = 'success'`
)

// TestAReplayOfACompletedRunsDeliveryStoresTheCompletionGitHubReportedLate: a `completed` delivery
// of run 78 is read while GitHub still reports the run in progress, so the read stays owed and the
// running run is stored. The same delivery comes again, as a hand-back or the redelivery sweep
// brings it, once GitHub reports the run completed: its read stores the completion and the
// production job, and ends the owed read, with no reconcile pass between.
// Negative control: a read that stores the running answer as the delivery's run effect has the
// replay skip that write, and run 78 keeps no completion.
func TestAReplayOfACompletedRunsDeliveryStoresTheCompletionGitHubReportedLate(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	run := &edgeRun{}
	run.answer(1, false, false)
	fake := edgeRunGitHub(t, run)
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	topic := contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed")
	completed := edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 1)

	publishDelivery(t, natsClient, topic, "delivery-completed", completed)
	awaitAcknowledged(t, natsClient)
	if running, owed := count(t, ctx, pool, edgeRunningRuns), count(t, ctx, pool, edgeOwedCompleted); running != 1 || owed != 1 {
		t.Fatalf("control: a completed delivery GitHub answered in progress left %d running rows and %d owed completions of run 78, want 1 and 1", running, owed)
	}

	run.answer(1, true, false)
	publishDelivery(t, natsClient, topic, "delivery-completed", completed)
	awaitAcknowledged(t, natsClient)
	if got := count(t, ctx, pool, edgeCompletedRuns); got != 1 {
		t.Errorf("a replay of delivery-completed once GitHub reported run 78 completed left %d completed rows of it, want 1: the in-progress answer was stored as the delivery's run effect, and the replay skipped the completion", got)
	}
	if got := count(t, ctx, pool, edgeReleaseJobs); got != 1 {
		t.Errorf("run 78 has %d successful production jobs after the replay, want 1", got)
	}
	if got := count(t, ctx, pool, edgeOwedRuns); got != 0 {
		t.Errorf("run 78's read is owed %d times after the replay stored its completion, want none", got)
	}
}

// TestAnOwedRunCompletionOutlivesALateRunningEventAndAnEarlierAttempt: a `completed` delivery of
// attempt 2 of run 78 is read while GitHub still reports attempt 2 in progress, so its completion
// is owed. An `in_progress` delivery of the same attempt handled after it, as GitHub's unordered
// deliveries and the redelivery sweep bring one, while GitHub still reports the run in progress,
// leaves that completion owed. A reconcile pass whose read GitHub answers with attempt 1 completed
// leaves it owed too, and stores nothing of attempt 1 over attempt 2. A later `completed` delivery
// read once GitHub reports attempt 2 completed stores it and ends the owed read.
// Negative control: a read that judges only its own envelope's report deletes the owed completion
// at the `in_progress` delivery.
func TestAnOwedRunCompletionOutlivesALateRunningEventAndAnEarlierAttempt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	run := &edgeRun{}
	run.answer(2, false, false)
	fake := edgeRunGitHub(t, run)
	client, broker, attributor := fake.newTestClient(), events.NewBroker(), NewAttributor()
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), client, broker, loadedSettingsCache(t, ctx, pool), attributor))
	awaitBoundDurable(t, natsClient)
	pass, _ := leasedReconciles(t, ctx, pool, NewReconcile(pool, client, broker, attributor))
	base := pathBaseForTest(settings.DeployWorkflowPath)

	publishDelivery(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", base, "completed"), "delivery-completed",
		edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 2))
	awaitAcknowledged(t, natsClient)
	if got := count(t, ctx, pool, edgeOwedCompleted); got != 1 {
		t.Fatalf("control: a completed delivery GitHub answered in progress left %d owed completions of run 78, want 1", got)
	}

	publishDelivery(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", base, "in_progress"), "delivery-in-progress",
		edgeRunEnvelope(settings.DeployWorkflowPath, "in_progress", 2))
	awaitAcknowledged(t, natsClient)
	if got := count(t, ctx, pool, edgeOwedCompleted); got != 1 {
		t.Fatalf("an in_progress delivery handled after the completed one left %d owed completions of run 78, want 1: its read, finished for its own report, ended an obligation it never checked", got)
	}

	run.answer(1, true, false)
	pass()
	if got := count(t, ctx, pool, edgeOwedCompleted); got != 1 {
		t.Fatalf("a repair read GitHub answered with attempt 1 completed left %d owed completions of attempt 2, want 1: an earlier attempt met a later one's obligation", got)
	}
	if got := count(t, ctx, pool, `select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 78 and run_attempt = 2 and completed_at is null`); got != 1 {
		t.Fatalf("run 78 holds %d rows of attempt 2 still running after a read answered attempt 1, want 1: the earlier attempt was stored over the later one", got)
	}

	run.answer(2, true, false)
	publishDelivery(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", base, "completed"), "delivery-completed-again",
		edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 2))
	awaitAcknowledged(t, natsClient)
	if got := count(t, ctx, pool, `select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 78 and run_attempt = 2 and completed_at is not null`); got != 1 {
		t.Errorf("run 78 holds %d completed rows of attempt 2 once GitHub reported it, want 1", got)
	}
	if got := count(t, ctx, pool, edgeOwedRuns); got != 0 {
		t.Errorf("run 78's read is owed %d times once attempt 2's completion was stored, want none", got)
	}
}

// TestTheRepairListsTheJobsOfAnEndedRunWhoseOweReportedNoEnd, with the CI intake off: an
// `in_progress` delivery of run 78 is read once GitHub reports attempt 1 already ended, so the read
// stores the run ended, and GitHub fails the listing of its jobs: the read is owed for the
// delivery's report, attempt 1 with no completion, beside a stored run that ended with no final
// listing. The repair, once GitHub lists the jobs, lists them, records the final listing of
// attempt 1 and ends the owe.
// Negative control: a repair that settles an owe reporting no completion with no final listing,
// whatever the stored run holds, deletes the row unread, and the jobs are never listed.
func TestTheRepairListsTheJobsOfAnEndedRunWhoseOweReportedNoEnd(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	run := &edgeRun{}
	run.answer(1, true, false)
	run.failListings(true)
	fake := edgeRunGitHub(t, run)
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)

	publishDelivery(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "in_progress"),
		"delivery-in-progress", edgeRunEnvelope(settings.DeployWorkflowPath, "in_progress", 1))
	awaitAcknowledged(t, natsClient)
	const owedStart = edgeOwedRuns + ` and run_attempt = 1 and not completed`
	if ended, owed, final := count(t, ctx, pool, edgeCompletedRuns), count(t, ctx, pool, owedStart),
		count(t, ctx, pool, edgeCompletedRuns+` and jobs_final_attempt is not null`); ended != 1 || owed != 1 || final != 0 {
		t.Fatalf("control: the in_progress delivery whose listing failed left %d ended rows of run 78, %d owed reads of attempt 1 with no completion and %d final listings, want 1, 1 and none",
			ended, owed, final)
	}

	run.failListings(false)
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).repairOwedReads(ctx, settings, time.Now())
	if listed := run.listed(); listed != 1 {
		t.Errorf("the repair listed run 78's jobs %d times, want once: an owe of the start of a run stored ended with no final listing was settled unread", listed)
	}
	if got := count(t, ctx, pool, edgeCompletedRuns+` and jobs_final_attempt = 1`); got != 1 {
		t.Errorf("run 78 holds %d final listings of attempt 1 after the repair, want 1", got)
	}
	if got := count(t, ctx, pool, edgeReleaseJobs); got != 1 {
		t.Errorf("run 78 has %d successful production jobs after the repair, want 1", got)
	}
	if got := count(t, ctx, pool, edgeOwedRuns); got != 0 {
		t.Errorf("run 78's read is owed %d times after the repair listed its jobs, want none", got)
	}
}

// TestAnEndedRunsReadListsItsJobsOnlyWhereNoFinalListingOfItsAttemptStands: readDeliveryRun, the
// read the GitHub intake and the repair of an owed read both make, reads run 78 ended at attempt 1
// and lists its jobs once, a final listing of that attempt. A repeated read of the attempt, as a
// redelivered `completed` delivery or the repair makes, asks GitHub for the run again and lists no
// jobs. Each other row changes one fact that listing proves before the counted read, which lists
// the jobs again: the production rule, the job rows, and the attempt GitHub reports ended, while the
// read still names attempt 1. A later attempt that ran some jobs again proves nothing by its
// listing, so the read after it lists them once more and stores the job the attempt before it ran.
// A run marked unfetchable while it ran is listed once it has ended: the mark is no listing.
// Negative control: a read that lists the jobs of every ended run lists them at the repeated reads.
func TestAnEndedRunsReadListsItsJobsOnlyWhereNoFinalListingOfItsAttemptStands(t *testing.T) {
	t.Parallel()
	const (
		releaseJob = `select count(*) from delivery_run_jobs where repo = 'acme/widgets' and run_id = 78 and name = 'widgets-release / widgets-release' and conclusion = 'success'`
		buildJobs  = `select count(*) from delivery_run_jobs where repo = 'acme/widgets' and run_id = 78 and name = 'build'`
	)
	for _, row := range []struct {
		name     string
		delivery string
		// running is whether GitHub reports attempt 1 still running at the first read.
		running bool
		// change runs between the first read and the counted one, and answers the rule the counted
		// read is made under.
		change func(t *testing.T, ctx context.Context, pool *store.Pool, run *edgeRun, production Production) Production
		// lists is how many listings of the jobs the counted read makes, and again how many the
		// read after it makes.
		lists, again int
		// holds counts what the reads must have stored, once.
		holds string
	}{
		{name: "the same delivery again", delivery: "delivery-completed", holds: releaseJob},
		{name: "the repair's read", holds: releaseJob},
		{name: "a changed production rule", lists: 1, holds: releaseJob,
			change: func(_ *testing.T, _ context.Context, _ *store.Pool, _ *edgeRun, production Production) Production {
				production.ApplyStep = new("Run ./.github/actions/apply")
				return production
			}},
		{name: "job rows a write changed", lists: 1, holds: releaseJob,
			change: func(t *testing.T, ctx context.Context, pool *store.Pool, _ *edgeRun, production Production) Production {
				ended := time.Date(2024, 1, 1, 8, 30, 0, 0, time.UTC)
				if err := UpsertRunJobs(ctx, pool, "acme/widgets", 78, []DeliveryRunJob{{
					Repo: "acme/widgets", RunID: 78, Name: "post-release", StartedAt: &ended, CompletedAt: &ended, Conclusion: new(DeliveryJobConclusionSuccess),
				}}, true); err != nil {
					t.Fatalf("write a job of run 78: %v", err)
				}
				return production
			}},
		{name: "a later attempt GitHub reports ended", lists: 1, holds: `select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 78 and jobs_final_attempt = 2`,
			change: func(_ *testing.T, _ context.Context, _ *store.Pool, run *edgeRun, production Production) Production {
				run.answer(2, true, false)
				return production
			}},
		{name: "a later attempt that ran some jobs again", lists: 1, again: 1, holds: buildJobs,
			change: func(_ *testing.T, _ context.Context, _ *store.Pool, run *edgeRun, production Production) Production {
				run.answer(2, true, false)
				run.rerunSome()
				return production
			}},
		{name: "a run marked unfetchable while it ran", running: true, lists: 1,
			holds: `select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 78 and jobs_unfetchable_at is null and jobs_final_attempt = 1`,
			change: func(t *testing.T, ctx context.Context, pool *store.Pool, run *edgeRun, production Production) Production {
				if err := MarkRunJobsUnfetchable(ctx, pool, "acme/widgets", 78, "not found"); err != nil {
					t.Fatalf("mark run 78's jobs unfetchable: %v", err)
				}
				run.answer(1, true, false)
				return production
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			production := seedDeliverySettings(t, ctx, pool).Production()
			run := &edgeRun{}
			run.answer(1, !row.running, false)
			client := edgeRunGitHub(t, run).newTestClient()
			ctx = withDeliveryID(ctx, row.delivery)
			read := func(what string, production Production, need runObligation) int {
				t.Helper()
				before := run.listed()
				if _, reason, err := readDeliveryRun(ctx, clock.Real(), pool, client, "acme", "widgets", "acme/widgets", DeliveryRunKindDeploy, production, 78, need); err != nil || reason != "" {
					t.Fatalf("%s of run 78: %q, %v; want it finished", what, reason, err)
				}
				return run.listed() - before
			}
			first := 1
			if row.running {
				first = 0
			}
			if got := read("the first read", production, runObligation{attempt: new(int64(1)), completed: !row.running}); got != first {
				t.Fatalf("control: the first read of run 78 listed its jobs %d times, want %d", got, first)
			}
			if row.change != nil {
				production = row.change(t, ctx, pool, run, production)
			}
			owed := runObligation{attempt: new(int64(1)), completed: true}
			if got := read("the counted read", production, owed); got != row.lists {
				t.Errorf("the counted read of run 78 listed its jobs %d times, want %d", got, row.lists)
			}
			if got := read("the read after it", production, owed); got != row.again {
				t.Errorf("the read after the counted one listed run 78's jobs %d times, want %d", got, row.again)
			}
			if got := count(t, ctx, pool, row.holds); got != 1 {
				t.Errorf("%s counts %d after the reads, want 1", row.holds, got)
			}
		})
	}
}

// TestAnOweTheDatabaseDidNotTakeIsHandedBackPastTheCapUntilItIsWritten: a `completed` delivery of
// run 78 whose read GitHub fails arrives while the owed reads' table is away, so its owe cannot be
// written either. The envelope is handed back past the cap a head row has (two deliveries here,
// headWriteMaxDeliveries), never acknowledged and never logged as spent, and once the table is
// back its next delivery owes the read under that delivery and is acknowledged.
// Negative control: a deliver that holds this hand-back to the head row's cap acknowledges the
// envelope at its second delivery, and the owed read is never written.
func TestAnOweTheDatabaseDidNotTakeIsHandedBackPastTheCapUntilItIsWritten(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	capHeadWriteDeliveriesAt(t, 2)
	redeliverHeadWritesSoon(t)
	logs := captureIntakeLogs(t)
	run := &edgeRun{}
	run.answer(1, false, true)
	fake := edgeRunGitHub(t, run)
	if _, err := pool.Exec(ctx, `alter table delivery_reads_owed rename to delivery_reads_owed_away`); err != nil {
		t.Fatalf("take the owed reads' table away: %v", err)
	}
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	before := deliveryConsumerInfo(t, natsClient).Delivered.Consumer

	const guid = "delivery-unowed"
	publishDelivery(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed"), guid,
		edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 1))
	var delivered uint64
	waitFor(t, func() bool {
		delivered = deliveryConsumerInfo(t, natsClient).Delivered.Consumer - before
		return delivered >= 5
	}, func() string {
		return fmt.Sprintf("the envelope was delivered %d time(s), not past the cap of 2: an owe the database did not take was acknowledged at the cap", delivered)
	})
	for _, record := range logs() {
		if record["level"] == "ERROR" && record["delivery_guid"] == guid {
			t.Fatalf("the intake gave up on an owe the database did not take: %v", record)
		}
	}

	if _, err := pool.Exec(ctx, `alter table delivery_reads_owed_away rename to delivery_reads_owed`); err != nil {
		t.Fatalf("put the owed reads' table back: %v", err)
	}
	awaitAcknowledged(t, natsClient)
	var deliveryID, reason string
	var completed bool
	if err := pool.QueryRow(ctx, `select delivery_id, reason, completed from delivery_reads_owed where repo = 'acme/widgets' and subject = 'run' and number = 78`).
		Scan(&deliveryID, &reason, &completed); err != nil || deliveryID != guid || reason != "failure" || !completed {
		t.Fatalf("the read owed once the table was back = delivery %q, reason %q, completed %t, %v; want %s's failure, its completion owed", deliveryID, reason, completed, err, guid)
	}
}

// TestAnOwePostgresRefusesIsAcknowledgedAtTheCap: a `completed` delivery of run 78 whose read
// GitHub fails names a delivery GUID holding a NUL byte, which Postgres refuses in any text column,
// so no delivery of it can write its owe. It is handed back under the cap a head row has, two
// deliveries here, and then acknowledged with an ERROR naming it, as a head row that cannot be
// written is: no envelope holds the intake's in-flight window for ever. A merged pull request #79
// whose read GitHub refuses, and whose owe a trigger refuses, is acknowledged at the cap the same
// way. No owe stands for either fact, so each is acknowledged by one ERROR naming its delivery that
// begins ciFactsDropped.
// Negative controls: a deliver that hands every unwritten owe back under no cap delivers the
// envelopes for ever, and the wait for their acknowledgement gives up; one that acknowledges a
// refused owe by any other line fails the prefix check.
func TestAnOwePostgresRefusesIsAcknowledgedAtTheCap(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	capHeadWriteDeliveriesAt(t, 2)
	redeliverHeadWritesSoon(t)
	logs := captureIntakeLogs(t)
	run := &edgeRun{}
	run.answer(1, false, true)
	fake := edgeRunGitHub(t, run)
	for _, statement := range []string{
		`create function delivery_test_refuse_merge_owe() returns trigger language plpgsql as $$
			begin raise exception 'the test refuses the owe of a merge' using errcode = '23514'; end $$`,
		`create trigger delivery_test_refuse_merge_owe before insert or update on delivery_reads_owed for each row
			when (new.subject = 'merge') execute function delivery_test_refuse_merge_owe()`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("refuse every owe of a merge: %v", err)
		}
	}
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	before := deliveryConsumerInfo(t, natsClient).Delivered.Consumer

	const guid, mergeGUID = "delivery-\x00-refused", "delivery-merge-refused"
	publishDelivery(t, natsClient, contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), "completed"), guid,
		edgeRunEnvelope(settings.DeployWorkflowPath, "completed", 1))
	publishDelivery(t, natsClient, contracts.GithubResourceSubject("acme", "widgets", "pr", "79"), mergeGUID, map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets", "number": "79", "author": "octocat",
	})
	awaitAcknowledged(t, natsClient)
	if delivered := deliveryConsumerInfo(t, natsClient).Delivered.Consumer - before; delivered != 4 {
		t.Errorf("the two envelopes whose owes Postgres refused were delivered %d times, want the cap's 2 each", delivered)
	}
	spent := map[string][]string{}
	for _, record := range logs() {
		if delivery, _ := record["delivery_guid"].(string); record["level"] == "ERROR" && (delivery == guid || delivery == mergeGUID) {
			message, _ := record["msg"].(string)
			spent[delivery] = append(spent[delivery], message)
		}
	}
	for _, delivery := range []string{guid, mergeGUID} {
		if lines := spent[delivery]; len(lines) != 1 || !strings.HasPrefix(lines[0], ciFactsDropped) {
			t.Errorf("the intake acknowledged the envelope of delivery %q whose owe Postgres refused by the ERROR lines %q, want one that begins the CI facts dropped prefix: %v",
				delivery, lines, logs())
		}
	}
	if got := count(t, ctx, pool, edgeOwedRuns); got != 0 {
		t.Errorf("run 78's read is owed %d times though Postgres refused its owe, want none", got)
	}
}

// edgeTallies is every line of the scans' tallies in logged, in order.
func edgeTallies(t *testing.T, logged *logtest.Buffer) []map[string]any {
	t.Helper()
	var tallies []map[string]any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		if line["msg"] == "dispatch delivery: what the scans stored that no event or owed read brought" {
			tallies = append(tallies, line)
		}
	}
	return tallies
}

// edgeScan is the group of tally that names scan, failing t where the line holds none.
func edgeScan(t *testing.T, tally map[string]any, scan string) map[string]any {
	t.Helper()
	group, ok := tally[scan].(map[string]any)
	if !ok {
		t.Fatalf("the scans' tally holds %s as %v, not the scan's own status and counts: %v", scan, tally[scan], tally)
	}
	return group
}

// TestAScanCountsAFactNoEventBroughtHoweverRecent: the merged-PR search finds pull request #43,
// merged a minute before the pass, and the deploy listing names run 91, completed a minute before
// it, neither stored nor owed. The pass counts each as a fact its scan alone brought, and as
// lagging, since its event may still be on its way, logs each with its age, and logs both scans
// finished.
// Negative control: a count that waits for a fact to pass the intake's ack wait skips both, and the
// scan stores them meanwhile, so no pass ever counts them.
func TestAScanCountsAFactNoEventBroughtHoweverRecent(t *testing.T) {
	// Not parallel: it replaces the process's default logger, which the reconcile logs its tallies to (logtest.SetDefault).
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	recent := time.Now().UTC().Add(-time.Minute).Truncate(time.Second).Format(time.RFC3339)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		"POST /graphql": func(w http.ResponseWriter, _ *http.Request) {
			node := searchNodeJSON(43, "feat: a recent merge", "octocat", recent, recent)
			node["labels"] = map[string]any{"nodes": []any{map[string]any{"name": "non-task"}}}
			mustEncode(t, w, searchResponseJSON(1, []map[string]any{node}, false, ""))
		},
		deployRunsRoute: func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, map[string]any{"total_count": 1, "workflow_runs": []map[string]any{{
				"id": 91, "run_attempt": 1, "head_sha": fmt.Sprintf("%040x", 91), "html_url": "https://github.com/acme/widgets/actions/runs/91",
				"status": "completed", "conclusion": "success", "run_started_at": recent, "created_at": recent, "updated_at": recent,
				"head_commit": map[string]any{"timestamp": recent}, "pull_requests": []any{},
			}}})
		},
	})
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)

	tallies := edgeTallies(t, &logged)
	if len(tallies) != 1 {
		t.Fatalf("the pass logged %d tallies of its scans, want 1", len(tallies))
	}
	for _, scan := range []string{"merged_pull_requests", "deploy_runs"} {
		group := edgeScan(t, tallies[0], scan)
		examined, _ := group["examined"].(float64)
		if group["status"] != "finished" || examined < 1 || group["recovered"] != float64(1) || group["lagging"] != float64(1) || group["unknown"] != float64(0) {
			t.Errorf("the %s scan's tally = %v, want it finished, the fact a minute old it alone brought examined, recovered and lagging", scan, group)
		}
		if _, found := logtest.LineWhere(logtest.JSONLines(t, logged.String()), func(line map[string]any) bool {
			return line["msg"] == "dispatch delivery: a scan stored a fact no event or owed read brought" && line["scan"] == scan &&
				line["lagging"] == true && line["age"] != nil
		}); !found {
			t.Errorf("the pass logged no line naming the lagging fact its %s scan alone brought, with its age", scan)
		}
	}
}

// TestAScanThatFailedOrNeverRanNeverReadsAsFindingNothing: a pass with no delivery settings runs
// no scan, and its tally logs each skipped, with why. A pass whose merged-PR search GitHub answers
// with a 500 logs that scan failed, with its error, beside the deploy listing that answered nothing,
// which logs finished with nothing examined and nothing recovered.
// Negative control: a tally logged only as counts reads the failed search and the skipped scans as
// zero, and a pass with no settings logs no tally at all.
func TestAScanThatFailedOrNeverRanNeverReadsAsFindingNothing(t *testing.T) {
	// Not parallel: it replaces the process's default logger, which the reconcile logs its tallies to (logtest.SetDefault).
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	pool, ctx := deliveryTestPool(t)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		"POST /graphql": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Server Error"}`)
		},
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	reconcile.runOnce(ctx)
	seedDeliverySettings(t, ctx, pool)
	reconcile.runOnce(ctx)

	tallies := edgeTallies(t, &logged)
	if len(tallies) != 2 {
		t.Fatalf("two passes logged %d tallies of their scans, want one each: a pass that ran no scan logged none", len(tallies))
	}
	for _, scan := range []string{"merged_pull_requests", "deploy_runs", "pr_checks_runs"} {
		if group := edgeScan(t, tallies[0], scan); group["status"] != "skipped" || group["reason"] == "" {
			t.Errorf("the %s scan of a pass with no settings reads %v, want skipped with why", scan, group)
		}
	}
	if group := edgeScan(t, tallies[1], "merged_pull_requests"); group["status"] != "failed" || group["reason"] == "" {
		t.Errorf("a merged-PR search GitHub answered with a 500 reads %v, want failed with its error, never a scan that found nothing", group)
	}
	if group := edgeScan(t, tallies[1], "deploy_runs"); group["status"] != "finished" || group["examined"] != float64(0) || group["recovered"] != float64(0) {
		t.Errorf("control: a deploy listing that answered nothing reads %v, want finished with nothing examined and nothing recovered", group)
	}
}

// The repair keeps every owed read, whatever its age, until a read finishes it or the stored run
// meets it, and drops a held job only where no write and no owed read of its run can take it; each
// drop it makes logs one ERROR line whose message begins ciFactsDropped, which an alert on lost
// facts matches: the jobs held past BackfillWindow for a run attempt of the deploy repository with
// no read of their run owed, one line for each attempt with how many (run 1070's two). Past the
// window it keeps owed, with no such line, a run's and a merged pull request's owe whose read GitHub
// refuses (run 1071, #77: 404), a run's whose read GitHub fails (run 1077: 500), and one not due yet
// (run 1078); deletes the held job and the owed read of a run of a repository the settings no
// longer name the deploy repository, which are no facts of the timeline (run 1072); writes a job
// held past the window whose attempt its run's row now holds (run 1074); keeps one whose run's read
// is still owed, at an earlier attempt, which stores the attempt GitHub reports (run 1075); settles
// an owe the stored run meets (run 1076); and keeps run 1073's held job and owed read, inside the
// window.
// Negative controls: a held-job drop logged without the prefix, one that names a run of another
// repository, one that writes no job first or drops a job some owe of its run can still write, and
// an owe dropped for its age, each fail it.
func TestEachDropOfCIFactsTheRepairMakesLogsTheDropPrefix(t *testing.T) {
	// Not parallel: it replaces the process's default logger, which the repair logs to (logtest.SetDefault).
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	now := time.Now()
	past, inside := now.Add(-BackfillWindow-time.Hour), now.Add(-BackfillWindow+time.Hour)
	for _, runID := range []int64{1074, 1076} {
		if err := UpsertRun(ctx, pool, ciPRChecksRun(runID, 2, false, false)); err != nil {
			t.Fatalf("store run %d at attempt 2: %v", runID, err)
		}
	}
	for _, held := range []struct {
		repo  string
		runID int64
		name  string
		at    time.Time
	}{
		{"acme/widgets", 1070, "lint", past},
		{"acme/widgets", 1070, "test / unit", past},
		{"acme/other", 1072, "lint", past},
		{"acme/widgets", 1073, "lint", inside},
		{"acme/widgets", 1074, "lint", past},
		{"acme/widgets", 1075, "lint", past},
	} {
		if _, err := pool.Exec(ctx, `insert into delivery_held_jobs (repo, run_id, run_attempt, name, head_sha, started_at, held_at)
			values ($1, $2, 2, $3, $4, $5, $5)`, held.repo, held.runID, held.name, ciHeadSHA, held.at); err != nil {
			t.Fatalf("hold job %q of run %d of %s: %v", held.name, held.runID, held.repo, err)
		}
	}
	for _, owe := range []struct {
		key     owedReadKey
		attempt int64
		at, due time.Time
	}{
		{owedReadKey{repo: "acme/widgets", subject: OwedReadRun, number: 1071}, 2, past, past},
		{owedReadKey{repo: "acme/other", subject: OwedReadRun, number: 1072}, 2, past, past},
		{owedReadKey{repo: "acme/widgets", subject: OwedReadMerge, number: 77}, 0, past, past},
		{owedReadKey{repo: "acme/widgets", subject: OwedReadRun, number: 1073}, 2, inside, now.Add(time.Hour)},
		{owedReadKey{repo: "acme/widgets", subject: OwedReadRun, number: 1075}, 1, inside, now.Add(time.Hour)},
		{owedReadKey{repo: "acme/widgets", subject: OwedReadRun, number: 1076}, 2, past, past},
		{owedReadKey{repo: "acme/widgets", subject: OwedReadRun, number: 1077}, 2, past, past},
		{owedReadKey{repo: "acme/widgets", subject: OwedReadRun, number: 1078}, 2, past, now.Add(time.Hour)},
	} {
		read := owedRead{owedReadKey: owe.key, reason: OwedReadFailure}
		if owe.key.subject == OwedReadRun {
			read.runKind, read.need = DeliveryRunKindPRChecks, runObligation{attempt: new(owe.attempt)}
		}
		if err := writeOwedRead(ctx, pool, read, owe.at, owe.due); err != nil {
			t.Fatalf("owe the read of %s %d of %s: %v", owe.key.subject, owe.key.number, owe.key.repo, err)
		}
	}
	github := newFakeGitHub(t)
	github.handle("GET /repos/acme/widgets/actions/runs/1077", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"message":"Server Error"}`)
	})

	NewReconcile(pool, github.newTestClient(), events.NewBroker(), NewAttributor()).repairOwedReads(ctx, settings, now)

	var dropped []string
	for _, line := range logtest.JSONLines(t, logged.String()) {
		message, _ := line["msg"].(string)
		if !strings.Contains(message, strings.TrimSpace(ciFactsDropped)) {
			continue
		}
		if line["level"] != "ERROR" || !strings.HasPrefix(message, ciFactsDropped) {
			t.Errorf("a line carries the CI facts dropped prefix other than as the start of an ERROR line: %v", line)
			continue
		}
		dropped = append(dropped, fmt.Sprintf("%v %v %v %v attempt %v jobs %v",
			line["repo"], line["subject"], line["number"], line["run_id"], line["run_attempt"], line["jobs"]))
	}
	slices.Sort(dropped)
	if want := []string{"acme/widgets <nil> <nil> 1070 attempt 2 jobs 2"}; !slices.Equal(dropped, want) {
		t.Errorf("the repair's lines that begin the CI facts dropped prefix name %q, want %q", dropped, want)
	}
	for statement, want := range map[string]int{
		`select count(*) from delivery_held_jobs where run_id in (1070, 1072, 1074)`:                       0,
		`select count(*) from delivery_run_jobs where run_id = 1074 and name = 'lint' and run_attempt = 2`: 1,
		`select count(*) from delivery_reads_owed where number in (1072, 1076)`:                            0,
		`select count(*) from delivery_held_jobs where run_id in (1073, 1075)`:                             2,
		`select count(*) from delivery_reads_owed where number in (1071, 77, 1073, 1075, 1077, 1078)`:      6,
	} {
		if got := count(t, ctx, pool, statement); got != want {
			t.Errorf("%s = %d after the repair, want %d", statement, got, want)
		}
	}
}

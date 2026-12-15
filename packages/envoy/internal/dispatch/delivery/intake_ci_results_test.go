package delivery

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ciResultsEnvelope is the payload of the listener's workflow envelope of run 7001 of repo, a run of
// path with action whose run_attempt is attempt, as contracts.GithubEnvelopes writes one: every
// member a string.
func ciResultsEnvelope(t *testing.T, repo, path, action, attempt string) string {
	t.Helper()
	encoded, err := json.Marshal(map[string]string{
		"kind": "workflow", "action": action, "repo": repo, "path": path, "event": "push", "branch": "topic",
		"head_branch": "topic", "status": "completed", "conclusion": "failure", "head_sha": ciResultsHead,
		"run_id": strconv.Itoa(ciResultsRunID), "run_attempt": attempt, "pr_numbers": "7",
	})
	if err != nil {
		t.Fatalf("encode the workflow envelope: %v", err)
	}
	return string(encoded)
}

// ciResultsSubject is the topic the listener publishes a run of path of acme/widgets on with
// action: its workflow topic, which names the file's base name.
func ciResultsSubject(path, action string) string {
	file := strings.ReplaceAll(path[strings.LastIndex(path, "/")+1:], ".", "_")
	return contracts.GithubWorkflowSubject("acme", "widgets", file, action)
}

// ciResultsIntakePool is a database of the test's own holding project CIRS with acme/widgets as
// its default repository, and no delivery_settings row.
func ciResultsIntakePool(t *testing.T) *store.Pool {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	seedProjectRepository(t, ctx, pool, ciResultsProject, "CI results", deliveryRepo)
	return pool
}

// storedReadOf is the read recorded of attempt 1 of run 7001 of repo, and whether there is one.
func storedReadOf(t *testing.T, pool *store.Pool, repo string) (specresults.StoredRead, bool) {
	t.Helper()
	stored, found, err := specresults.ReadOf(t.Context(), pool, specresults.RunKey{Repository: repo, RunID: ciResultsRunID, Attempt: 1})
	if err != nil {
		t.Fatalf("ReadOf: %v", err)
	}
	return stored, found
}

// TestIntakeReadsACompletedCIResultsRunAndRecordsItsResults: the listener's envelope of a completed
// push run of ci-results-push.yaml, and of a scheduled run of ci-results.yaml, of a project's
// default repository is handed to the reader of CI-results runs, which records the run's results,
// with no delivery_settings row saved: the read reads no delivery setting. The envelope is
// acknowledged, and the intake logs the read at INFO.
func TestIntakeReadsACompletedCIResultsRunAndRecordsItsResults(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, path string
		change     func(*ciResultsGitHub)
	}{
		{name: "a push run of ci-results-push.yaml", path: contracts.CIResultsPushPath, change: func(*ciResultsGitHub) {}},
		{name: "a scheduled run of ci-results.yaml", path: contracts.CIResultsPath, change: (*ciResultsGitHub).scheduled},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := ciResultsIntakePool(t)
			logs := captureIntakeLogs(t)
			github := newCIResultsGitHub(t)
			github.change(row.change)
			natsClient := intakeTestClient(t)
			startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), github.client, events.NewBroker(), loadedSettingsCache(t, t.Context(), pool), NewAttributor()))
			awaitBoundDurable(t, natsClient)

			publishGitHubEnvelope(t, natsClient, ciResultsSubject(row.path, "completed"), ciResultsEnvelope(t, deliveryRepo, row.path, "completed", "1"))
			awaitAcknowledged(t, natsClient)

			stored, found := storedReadOf(t, pool, deliveryRepo)
			if !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 2 || stored.Project != ciResultsProject || stored.WorkflowPath != row.path {
				t.Fatalf("the record of the read = %+v, %v; want recorded for %s with 2 results, of %s", stored, found, ciResultsProject, row.path)
			}
			results, err := specresults.Results(t.Context(), pool, ciResultsProject, ciResultsHead, "")
			if err != nil || len(results) != 2 {
				t.Fatalf("the results read = %d results, %v; want 2", len(results), err)
			}
			logged := false
			for _, record := range logs() {
				if record["level"] == "INFO" && record["msg"] == "dispatch delivery: read a CI-results run" && record["outcome"] == specresults.ReadRecorded {
					logged = true
				}
			}
			if !logged {
				t.Errorf("no INFO \"dispatch delivery: read a CI-results run\" naming the recorded read; logged %v", logs())
			}
		})
	}
}

// TestIntakeLogsAPendingOrFailedCIResultsReadAndAcknowledgesTheEnvelope: a read that is pending, an
// attempt GitHub names in progress, one GitHub answers with a 502, and an envelope whose
// run_attempt is past the int32 range, which readCIResultsRun answers as malformed, are logged at
// WARN as the intake logs every failed read (`process event`), and the envelope is acknowledged
// with nothing recorded and the read owed to the delivery reconcile's repair: the run's, or, for
// the envelope that names no run, a listing of its workflow's runs. The intake runs on a
// fake clock of the row's own (intakeTuning.clock), which its reader of CI-results runs waits on
// between the tries of a page read (newIntake): a read GitHub answers 502 asks again after 1 s and
// then 2 s (githubPageRetryWait), and the row moves the fake past each of those waits and reads
// the waits made. The negative control is a reader left on the real clock: it arms no wait on the
// fake, and the row fails naming the waits it saw, none.
func TestIntakeLogsAPendingOrFailedCIResultsReadAndAcknowledgesTheEnvelope(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, words, attempt string
		change               func(*ciResultsGitHub)
		waits                []time.Duration
		owedRuns, owedLists  int
	}{
		{name: "a pending read", words: "its read is pending", attempt: "1", change: func(g *ciResultsGitHub) { g.run["status"] = "in_progress" }, owedRuns: 1},
		{name: "a failed read", words: "read CI-results run 7001 attempt 1", attempt: "1", change: func(g *ciResultsGitHub) { g.runStatus = http.StatusBadGateway },
			waits: []time.Duration{githubPageRetryWait, 2 * githubPageRetryWait}, owedRuns: 1},
		{name: "an attempt past the int32 range", words: "malformed run_attempt", attempt: "2147483648", change: func(*ciResultsGitHub) {}, owedLists: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := ciResultsIntakePool(t)
			logs := captureIntakeLogs(t)
			github := newCIResultsGitHub(t)
			github.change(row.change)
			natsClient := intakeTestClient(t)
			tuning := tuningFor(t)
			waits := fakeIntakeClock()
			tuning.clock = waits
			startIntake(t, newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), github.client, events.NewBroker(), loadedSettingsCache(t, t.Context(), pool), NewAttributor()))
			awaitBoundDurable(t, natsClient)

			topic := ciResultsSubject(contracts.CIResultsPushPath, "completed")
			publishGitHubEnvelope(t, natsClient, topic, ciResultsEnvelope(t, deliveryRepo, contracts.CIResultsPushPath, "completed", row.attempt))
			if spans := acknowledgePastPageWaits(t, natsClient, waits); !slices.Equal(spans, row.waits) {
				t.Fatalf("%s waited %v before asking GitHub again, want %v", row.name, spans, row.waits)
			}

			warned := false
			for _, record := range logs() {
				if record["level"] == "WARN" && record["msg"] == "dispatch delivery: process event" && record["subject"] == topic &&
					strings.Contains(fmt.Sprint(record["error"]), row.words) {
					warned = true
				}
			}
			if !warned {
				t.Errorf("no WARN \"dispatch delivery: process event\" for %s whose error holds %q; logged %v", topic, row.words, logs())
			}
			if reads, err := specresults.ReadsAt(t.Context(), pool, ciResultsProject, ciResultsHead); err != nil || len(reads) != 0 {
				t.Fatalf("the %s recorded the reads %+v, %v; want none", row.name, reads, err)
			}
			var runs, lists int
			if err := pool.QueryRow(t.Context(), `
				select (select count(*) from ci_results_runs_owed where repository = $1 and run_id = $2 and attempt = 1),
					(select count(*) from ci_results_listings_owed where repository = $1 and workflow_path = $3)`,
				deliveryRepo, ciResultsRunID, contracts.CIResultsPushPath).Scan(&runs, &lists); err != nil {
				t.Fatalf("count the owed reads: %v", err)
			}
			if runs != row.owedRuns || lists != row.owedLists {
				t.Fatalf("the %s owes %d reads of run %d and %d listings of its workflow, want %d and %d", row.name, runs, ciResultsRunID, lists, row.owedRuns, row.owedLists)
			}
		})
	}
}

// TestIntakeHandsBackACIResultsRunWhoseReadItCouldNotOwe: a completed run whose read is pending is
// owed to the delivery reconcile's repair, which reads no run no failure owed. Where the table of
// owed reads is away, so the read is neither recorded nor owed, the intake hands the envelope back
// rather than acknowledging it, and logs the hand-back at WARN; once the table is back a
// redelivery owes the read and the envelope is acknowledged.
func TestIntakeHandsBackACIResultsRunWhoseReadItCouldNotOwe(t *testing.T) {
	t.Parallel()
	pool := ciResultsIntakePool(t)
	ctx := t.Context()
	logs := captureIntakeLogs(t)
	if _, err := pool.Exec(ctx, `alter table ci_results_runs_owed rename to ci_results_runs_owed_away`); err != nil {
		t.Fatalf("take the owed reads' table away: %v", err)
	}
	github := newCIResultsGitHub(t)
	github.change(func(g *ciResultsGitHub) { g.run["status"] = "in_progress" })
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), github.client, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	before := deliveryConsumerInfo(t, natsClient).Delivered.Consumer

	topic := ciResultsSubject(contracts.CIResultsPushPath, "completed")
	publishGitHubEnvelope(t, natsClient, topic, ciResultsEnvelope(t, deliveryRepo, contracts.CIResultsPushPath, "completed", "1"))
	var info *natsgo.ConsumerInfo
	waitFor(t, func() bool {
		info = deliveryConsumerInfo(t, natsClient)
		return info.Delivered.Consumer-before >= 2
	}, func() string {
		return fmt.Sprintf("the envelope was delivered %d time(s) and never handed back, though its read was neither recorded nor owed: %+v",
			info.Delivered.Consumer-before, info)
	})
	handedBack := 0
	for _, record := range logs() {
		if record["level"] == "WARN" && record["subject"] == topic &&
			record["msg"] == "dispatch delivery: the read of a CI-results run was neither recorded nor owed; handing the envelope back" {
			handedBack++
		}
	}
	if handedBack == 0 {
		t.Fatalf("the intake logged no hand-back of %s: %v", topic, logs())
	}

	if _, err := pool.Exec(ctx, `alter table ci_results_runs_owed_away rename to ci_results_runs_owed`); err != nil {
		t.Fatalf("put the owed reads' table back: %v", err)
	}
	stream, err := natsClient.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	waitFor(t, func() bool {
		info = deliveryConsumerInfo(t, natsClient)
		return info.AckFloor.Stream >= stream.State.LastSeq && info.NumAckPending == 0
	}, func() string {
		return fmt.Sprintf("the envelope handed back was never acknowledged once the owed reads' table was back: %+v", info)
	})
	var owed int
	if err := pool.QueryRow(ctx, `select count(*) from ci_results_runs_owed where repository = $1 and run_id = $2 and attempt = 1`,
		deliveryRepo, ciResultsRunID).Scan(&owed); err != nil {
		t.Fatalf("count the owed reads: %v", err)
	}
	if owed != 1 {
		t.Fatalf("once the envelope was acknowledged, run %d attempt 1 is owed %d times, want once", ciResultsRunID, owed)
	}
}

// acknowledgePastPageWaits waits for the intake to have acknowledged every message the test's
// stream holds, as awaitAcknowledged does, and meanwhile moves waits, the intake's own clock, past
// each wait its reader of CI-results runs arms before it asks a GitHub page again. It moves the
// fake only to the deadline of the read's next wait, githubPageRetryWait times the attempt the
// wait follows, counted from where the fake stands: the intake arms other deadlines on that clock
// too, the handling's message deadline (Intake.deliver) among them, and a move past one of those
// would end the handling. It returns the span of each wait it moved past, in order. A read retries
// at most githubPageAttempts-1 times, so past that many waits it only waits for the
// acknowledgement. An intake that neither acknowledges nor arms the next wait fails the row at
// testwait's give-up, naming the stream's last sequence, the consumer's state and its error, and
// what the fake holds armed.
func acknowledgePastPageWaits(t *testing.T, natsClient *bus.Client, waits *clocktest.Fake) []time.Duration {
	t.Helper()
	last := streamLastSeq(t, natsClient)
	var spans []time.Duration
	for attempt := 1; attempt < githubPageAttempts; attempt++ {
		next := waits.Now().Add(time.Duration(attempt) * githubPageRetryWait)
		acknowledged := false
		testwait.Until(t, "the intake to acknowledge the stream, or its read to arm its wait before asking a page again", func() (failureText, bool) {
			info, err := natsClient.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
			acknowledged = err == nil && info.AckFloor.Stream >= last && info.NumAckPending == 0
			armed := waits.Armed()
			return func() string {
				return fmt.Sprintf("intake has not acknowledged through stream sequence %d: %+v, %v; the read's next wait until %v is not armed, the fake holds %v armed", last, info, err, next, armed)
			}, acknowledged || slices.ContainsFunc(armed, next.Equal)
		})
		if acknowledged {
			return spans
		}
		spans = append(spans, next.Sub(waits.Now()))
		waits.Set(next)
	}
	awaitAcknowledged(t, natsClient)
	return spans
}

// TestIntakeReadsNoOtherWorkflowRunAsACIResultsRun: a completed run of another workflow path, a
// completed run of ci-results-push.yaml of a repository no project defaults to, and a requested and
// an in_progress run of a project's default repository are not CI-results runs to read: route asks
// GitHub nothing for any of them and records no read.
func TestIntakeReadsNoOtherWorkflowRunAsACIResultsRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, repo, path, action string }{
		{name: "another workflow path", repo: deliveryRepo, path: ".github/workflows/ci.yaml", action: "completed"},
		{name: "another repository", repo: "acme/gadgets", path: contracts.CIResultsPushPath, action: "completed"},
		{name: "a requested run", repo: deliveryRepo, path: contracts.CIResultsPushPath, action: "requested"},
		{name: "an in_progress run", repo: deliveryRepo, path: contracts.CIResultsPath, action: "in_progress"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := ciResultsIntakePool(t)
			github := newCIResultsGitHub(t)
			intake := newIntake(tuningFor(t), nil, pool, nil, github.client, events.NewBroker(), nil, NewAttributor())
			handled, err := intake.route(t.Context(), nil, &contracts.Envelope{Payload: ciResultsEnvelope(t, row.repo, row.path, row.action, "1")})
			if handled || err != nil {
				t.Fatalf("route = %v, %v; want not handled and no error", handled, err)
			}
			if asked := github.asked.Load(); asked != 0 {
				t.Fatalf("route asked GitHub %d times, want none", asked)
			}
			if stored, found := storedReadOf(t, pool, row.repo); found {
				t.Fatalf("route recorded %+v, want no read", stored)
			}
		})
	}
}

// TestIntakeRefusesARunOfARepositoryTwoProjectsDefaultTo: two projects may default to one
// repository (projects.default_repo has no unique index). The intake reads such a repository's
// completed CI-results run for the first project by key, and the read refuses it with words naming
// both projects rather than recording it for one of them.
func TestIntakeRefusesARunOfARepositoryTwoProjectsDefaultTo(t *testing.T) {
	t.Parallel()
	pool := ciResultsIntakePool(t)
	seedProjectRepository(t, t.Context(), pool, "CIRT", "CI results too", deliveryRepo)
	github := newCIResultsGitHub(t)
	intake := newIntake(tuningFor(t), nil, pool, nil, github.client, events.NewBroker(), nil, NewAttributor())
	if handled, err := intake.route(t.Context(), nil, &contracts.Envelope{Payload: ciResultsEnvelope(t, deliveryRepo, contracts.CIResultsPushPath, "completed", "1")}); handled || err != nil {
		t.Fatalf("route = %v, %v; want not handled and no error", handled, err)
	}
	stored, found := storedReadOf(t, pool, deliveryRepo)
	if !found || stored.Outcome != specresults.ReadRefused || stored.Code != "REPOSITORY_NOT_THE_PROJECTS" || !strings.Contains(stored.Words, "the projects CIRS, CIRT") {
		t.Fatalf("the record of the read = %+v, %v; want refused REPOSITORY_NOT_THE_PROJECTS naming CIRS and CIRT", stored, found)
	}
	for _, project := range []string{"CIRS", "CIRT"} {
		if results, err := specresults.Results(t.Context(), pool, project, ciResultsHead, ""); err != nil || len(results) != 0 {
			t.Fatalf("%s's results = %d, %v; want none", project, len(results), err)
		}
	}
}

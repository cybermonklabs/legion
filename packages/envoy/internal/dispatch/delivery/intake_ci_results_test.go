package delivery

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
			startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), github.client, events.NewBroker(), loadedSettingsCache(t, t.Context(), pool), unrenamed()))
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
// with nothing recorded: the CI reconcile pass reads the run once it can.
func TestIntakeLogsAPendingOrFailedCIResultsReadAndAcknowledgesTheEnvelope(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, words, attempt string
		change               func(*ciResultsGitHub)
	}{
		{name: "a pending read", words: "its read is pending", attempt: "1", change: func(g *ciResultsGitHub) { g.run["status"] = "in_progress" }},
		{name: "a failed read", words: "read CI-results run 7001 attempt 1", attempt: "1", change: func(g *ciResultsGitHub) { g.runStatus = http.StatusBadGateway }},
		{name: "an attempt past the int32 range", words: "malformed run_attempt", attempt: "2147483648", change: func(*ciResultsGitHub) {}},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := ciResultsIntakePool(t)
			logs := captureIntakeLogs(t)
			github := newCIResultsGitHub(t)
			github.change(row.change)
			natsClient := intakeTestClient(t)
			startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), github.client, events.NewBroker(), loadedSettingsCache(t, t.Context(), pool), unrenamed()))
			awaitBoundDurable(t, natsClient)

			topic := ciResultsSubject(contracts.CIResultsPushPath, "completed")
			publishGitHubEnvelope(t, natsClient, topic, ciResultsEnvelope(t, deliveryRepo, contracts.CIResultsPushPath, "completed", row.attempt))
			awaitAcknowledged(t, natsClient)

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
		})
	}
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
			intake := newIntake(tuningFor(t), nil, pool, nil, github.client, events.NewBroker(), nil, unrenamed())
			// A workflow envelope is a kind route hands to a handler, so it answers it handled and
			// names its repository, and deliver records the event's time only on a source that reads
			// that repository, of which no rules (nil) hold any (route's doc).
			handled, repo, err := intake.route(t.Context(), nil, ciResultsEnvelope(t, row.repo, row.path, row.action, "1"))
			if !handled || repo != row.repo || err != nil {
				t.Fatalf("route = %v, %q, %v; want handled, %q and no error", handled, repo, err, row.repo)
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
	intake := newIntake(tuningFor(t), nil, pool, nil, github.client, events.NewBroker(), nil, unrenamed())
	handled, repo, err := intake.route(t.Context(), nil, ciResultsEnvelope(t, deliveryRepo, contracts.CIResultsPushPath, "completed", "1"))
	if !handled || repo != deliveryRepo || err != nil {
		t.Fatalf("route = %v, %q, %v; want handled, %q and no error", handled, repo, err, deliveryRepo)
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

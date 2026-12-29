package delivery

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// The runs and pull requests of the ordinary-path tests, which no other test of the package names.
const (
	ordinaryDisabledRun = 6631
	ordinaryActiveRun   = 6632
	ordinaryNonTaskPR   = 6641
	ordinaryTaskPR      = 6642
)

// actionsReads counts the Actions reads of acme/widgets among requests (its runs, its workflows,
// their listings, jobs and artifacts) by "<caller kind> <method> <path>". It leaves out the
// installation lookups and token mints, whose count depends on what the client cached before.
func actionsReads(requests []replayRequest) map[string]int {
	reads := map[string]int{}
	for _, r := range requests {
		if strings.HasPrefix(r.path, "/repos/"+rowRepository+"/actions/") {
			reads[r.caller+" "+r.method+" "+r.path]++
		}
	}
	return reads
}

// TestAFailedCIResultsReadOfADisabledWorkflowRecordsNoResultOnTheOrdinaryPath: the delivery of a
// completed run of ci-results.yaml goes through the production intake (NATS and Intake.deliver)
// while GitHub answers the read of the run 502 on each of its githubPageAttempts tries. The intake
// logs the failed read and acknowledges the envelope: it is not handed back, and NATS delivers it
// once. Then GitHub answers the run by ID again, both CI-results workflows are disabled, and one
// reconcile pass runs the CI-results repair. The repair reads the state of each workflow, finds
// it not active, and lists neither, so no result is recorded for the run.
//
// This is the ordinary path, with no take-over and no replay of the stream, and it is the same at
// main and at #15952's head: the delivery makes three Actions reads, all of them the intake's
// read of the run by ID, the repair makes two, the reads of the two workflows' states, and no
// result is recorded. So the head's results-owed receipt, which only a replay or a redelivery of
// the same delivery reads, loses no result that main's ordinary path records.
//
// The control row leaves both workflows active: the same repair lists the run, reads it by ID and
// records its result. So the fixture's run and report can be recorded, and the empty result of the
// disabled row comes from the disabled workflows.
func TestAFailedCIResultsReadOfADisabledWorkflowRecordsNoResultOnTheOrdinaryPath(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, state string
		runID       int64
		recorded    bool
	}{
		{name: "both CI-results workflows disabled", state: "disabled_manually", runID: ordinaryDisabledRun},
		{name: "control: both CI-results workflows active", state: "active", runID: ordinaryActiveRun, recorded: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			start := time.Now().UTC().Truncate(time.Second)
			h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			runs.addAt(row.runID, "completed", start.Add(-2*time.Hour))

			// One client for the intake and the repair, whose requests carry their caller kind.
			requests := &replayRequests{}
			server := githubtest.Serve(t, githubtest.Spec{Record: requests.record, Handle: h.github.serve})
			_, pemText := githubtest.Key(t)
			client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.ordinarypath", PEM: pemText}, server.URL,
				githubapp.WithHTTPClient(&http.Client{Transport: callerMarking{base: server.Client().Transport}}))
			if err != nil {
				t.Fatalf("new GitHub client: %v", err)
			}
			h.reconciler.GitHub = client
			h.reconciler.CIResults = NewCIResults(h.pool, client)
			projects, err := specresults.DefaultRepositoryProjects(h.ctx, h.pool, rowRepository)
			if err != nil || len(projects) != 1 {
				t.Fatalf("the projects %s is the default repository of = %v, %v; want one", rowRepository, projects, err)
			}

			runRead := workflowRunRead(row.runID)
			h.github.answerStatus(runRead, http.StatusBadGateway)
			logs := captureIntakeLogs(t)
			tuning := tuningFor(t)
			waits := fakeIntakeClock()
			tuning.clock = waits
			natsClient := intakeTestClient(t)
			startIntake(t, newIntake(tuning, natsClient, h.pool, deliveryTestLeases(t, h.pool), client, events.NewBroker(), loadedSettingsCache(t, h.ctx, h.pool), NewAttributor()))
			awaitBoundDurable(t, natsClient)

			before := requests.mark()
			topic := ciResultsSubject(contracts.CIResultsPath, "completed")
			publishGitHubEnvelope(t, natsClient, topic, replayPayload(t, map[string]string{
				"kind": "workflow", "action": "completed", "repo": rowRepository, "path": contracts.CIResultsPath,
				"event": "schedule", "branch": "main", "head_branch": "main", "status": "completed", "conclusion": "success",
				"head_sha": runsHead, "run_id": strconv.FormatInt(row.runID, 10), "run_attempt": "1",
			}))
			if spans, want := acknowledgePastPageWaits(t, natsClient, waits), []time.Duration{githubPageRetryWait, 2 * githubPageRetryWait}; !slices.Equal(spans, want) {
				t.Fatalf("the intake waited %v before asking GitHub for run %d again, want %v", spans, row.runID, want)
			}
			info, err := natsClient.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
			if err != nil || info.NumAckPending != 0 || info.NumRedelivered != 0 {
				t.Fatalf("the delivery durable after the failed read = %+v, %v; want the envelope acknowledged and delivered once", info, err)
			}
			delivered := requests.mark()
			words := fmt.Sprintf("read CI-results run %d attempt 1", row.runID)
			warned := slices.ContainsFunc(logs(), func(record map[string]any) bool {
				return record["level"] == "WARN" && record["msg"] == "dispatch delivery: process event" && record["subject"] == topic &&
					strings.Contains(fmt.Sprint(record["error"]), words)
			})
			if !warned {
				t.Errorf("no WARN \"dispatch delivery: process event\" for %s whose error holds %q; logged %v", topic, words, logs())
			}
			delivery := requests.between(before, delivered)
			if got, want := actionsReads(delivery), map[string]int{IntakeCaller + " GET " + runRead: githubPageAttempts}; !maps.Equal(got, want) {
				t.Errorf("the delivery made the Actions reads %v, want %v; every request by caller / credential: %v", got, want, byCallerAndCredential(delivery))
			}

			h.github.answerStatus(runRead, 0)
			runs.setWorkflowState(contracts.CIResultsPushPath, row.state)
			runs.setWorkflowState(contracts.CIResultsPath, row.state)
			h.pass()
			repair := requests.between(delivered, requests.mark())
			reads := actionsReads(repair)
			t.Logf("the repair made the Actions reads %v; every request by caller / credential: %v", reads, byCallerAndCredential(repair))
			if pages := number(t, h.passLine(), "ci_results_run_pages"); (pages > 0) != row.recorded {
				t.Errorf("the repair pass listed %d pages of runs; want pages listed %v", pages, row.recorded)
			}
			if row.recorded {
				if read := reads[CIResultsRepairCaller+" GET "+runRead]; read == 0 {
					t.Errorf("control: the repair read run %d by ID %d times, want at least once: %v", row.runID, read, reads)
				}
			} else {
				want := map[string]int{
					CIResultsRepairCaller + " GET /repos/" + rowRepository + "/actions/workflows/" + contracts.CIResultsPushPath: 1,
					CIResultsRepairCaller + " GET /repos/" + rowRepository + "/actions/workflows/" + contracts.CIResultsPath:     1,
				}
				if !maps.Equal(reads, want) {
					t.Errorf("the repair made the Actions reads %v, want %v: each workflow's state, and no listing or read of a run", reads, want)
				}
			}
			for read := range reads {
				if !strings.HasPrefix(read, CIResultsRepairCaller+" ") {
					t.Errorf("a request of another caller came during the repair, want none (no redelivery of the envelope): %s", read)
				}
			}

			stored, found := h.readOf(row.runID)
			if recorded := found && stored.Outcome == specresults.ReadRecorded; recorded != row.recorded {
				t.Errorf("the record of run %d's read = %+v, %v; recorded %v, want %v", row.runID, stored, found, recorded, row.recorded)
			}
			results, err := specresults.Results(h.ctx, h.pool, projects[0], runsHead, "")
			if err != nil || (len(results) > 0) != row.recorded {
				t.Errorf("%s's results at %s = %d, %v; want results recorded %v", projects[0], runsHead, len(results), err, row.recorded)
			}
		})
	}
}

// TestARelabelAfterTheMergeLeavesTheMergedPullRequestsClassificationOnTheOrdinaryPath: a pull
// request of a population author is merged, and its closed delivery goes through the production
// intake (NATS and Intake.deliver), which reads the pull request and classifies it by its live
// labels. Then its live label changes to the other class, and GitHub sends a labeled delivery of
// the merged pull request. The intake stores the merged row only for a closed and merged
// delivery (pullRequestWriter.apply), so the labeled delivery leaves the classification of the
// merge as it was: a pull request merged without the task label keeps its row of
// delivery_pull_requests after it is labelled task, and one merged as a task gets no row after it
// is labelled non-task.
//
// This is the ordinary path, with no take-over and no replay of the stream, and it is the same at
// main and at #15952's head. So the head's effectPullRequest receipt, which only a replay or a
// redelivery of the closed delivery reads, loses no row that main's ordinary path writes or
// deletes.
//
// The controls: the two rows store different rows at the merge, so the count of rows sees the
// classification; and IsPopulationPR classifies each new label the other way, so a labeled
// delivery that classified the pull request again would change the count.
func TestARelabelAfterTheMergeLeavesTheMergedPullRequestsClassificationOnTheOrdinaryPath(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		number          int
		merged, relabel string
		rows            int
	}{
		{name: "merged as a non-task pull request, then labelled task", number: ordinaryNonTaskPR, merged: "non-task", relabel: "task", rows: 1},
		{name: "merged as a task pull request, then labelled non-task", number: ordinaryTaskPR, merged: "task", relabel: "non-task", rows: 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			url := fmt.Sprintf("https://github.com/acme/widgets/pull/%d", row.number)
			var mu sync.Mutex
			label := row.merged
			fake := newFakeGitHub(t)
			fake.handle(fmt.Sprintf("GET /repos/acme/widgets/pulls/%d", row.number), func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				live := label
				mu.Unlock()
				mustEncode(t, w, map[string]any{
					"number": row.number, "title": "feat: a widget", "html_url": url,
					"user": map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": live}},
					"created_at": "2026-12-28T00:00:00Z", "merged_at": "2026-12-28T02:00:00Z",
					"merge_commit_sha": fmt.Sprintf("%040x", row.number*101), "additions": 10, "deletions": 2, "body": "",
					"head": map[string]any{"ref": "topic/widget"},
				})
			})
			fake.handle(fmt.Sprintf("GET /repos/acme/widgets/pulls/%d/commits", row.number), func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("page") == "2" {
					mustEncode(t, w, []any{})
					return
				}
				mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "feat: a widget", "author": map[string]any{"date": "2026-12-28T00:00:00Z"}}}})
			})
			natsClient := intakeTestClient(t)
			startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
			awaitBoundDurable(t, natsClient)

			delivery := func(action, updated string) map[string]string {
				return map[string]string{
					"kind": "pr", "action": action, "merged": "true", "repo": deliveryRepo, "number": strconv.Itoa(row.number),
					"title": "feat: a widget", "author": "octocat", "url": url,
					"head_repo": deliveryRepo, "head_ref": "topic/widget", "base_ref": "main",
					"head_sha": fmt.Sprintf("%040x", row.number*100+41), "merge_commit_sha": fmt.Sprintf("%040x", row.number*101),
					"updated_at": updated, "merged_at": "2026-12-28T02:00:00Z",
				}
			}
			const stored = `select count(*) from delivery_pull_requests where repo = $1 and number = $2`

			publishPullRequestEnvelope(t, natsClient, "acme", "widgets", row.number, delivery("closed", "2026-12-28T02:00:00Z"))
			awaitAcknowledged(t, natsClient)
			if got := count(t, ctx, pool, stored, deliveryRepo, row.number); got != row.rows {
				t.Fatalf("the merge of #%d labelled %s stored %d rows of delivery_pull_requests, want %d", row.number, row.merged, got, row.rows)
			}

			mergedAt := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)
			for _, classified := range []struct {
				label      string
				population bool
			}{{row.merged, row.rows == 1}, {row.relabel, row.rows == 0}} {
				population, err := IsPopulationPR(RawPullRequest{Repo: deliveryRepo, Number: row.number, Title: "feat: a widget", Author: "octocat",
					Labels: []string{classified.label}, MergedAt: mergedAt}, settings)
				if err != nil || population != classified.population {
					t.Fatalf("control: #%d labelled %s classifies as population %v, %v; want %v", row.number, classified.label, population, err, classified.population)
				}
			}
			mu.Lock()
			label = row.relabel
			mu.Unlock()
			publishPullRequestEnvelope(t, natsClient, "acme", "widgets", row.number, delivery("labeled", "2026-12-28T03:00:00Z"))
			awaitAcknowledged(t, natsClient)
			if got := count(t, ctx, pool, stored, deliveryRepo, row.number); got != row.rows {
				t.Errorf("after #%d was labelled %s and its labeled delivery came, delivery_pull_requests holds %d rows of it, want %d: the classification of the merge",
					row.number, row.relabel, got, row.rows)
			}
		})
	}
}

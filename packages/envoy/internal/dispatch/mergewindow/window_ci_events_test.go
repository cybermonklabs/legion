package mergewindow_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// The ids of the one whole head the CI lane feeds: a GitHub Actions check suite, its one check
// run, its workflow run and the repository's.
const (
	laneSuite       = 7001
	laneRun         = 7101
	laneWorkflowRun = 7201
	laneRepository  = 1
)

// The window takes a head's checks from Dispatch's CI record as the CI intake writes it from the
// GitHub lane's deliveries, and reads GitHub only for its own facts and the approval check. One
// whole head of mergewindowtest.Repo is fed through the intake's apply (cievents.ApplyBatch with
// the intake's handlers): build's failed run, its GitHub Actions suite and its workflow run, and for
// the context ci/legacy a success, then a newer pending status; the intake then records the
// window's view of the head (delivery.CIWindow.RecordHead). One complete pass of the reconcile,
// reading that record (cievents.StoreReader), with the approval check Legion verification of App
// 5341240 configured, against a fake GitHub that counts each request by kind (githubtest.Counter):
// the window's view fails build and runs ci/legacy, not passed; the pass reads no check run, check
// suite, commit status or status rollup of GitHub; and its only GraphQL reads of check suites are the
// open pull requests' list, asking each pull request's approval check runs (approvalCheck:).
// Negative controls, each with the production change that makes it fail: an empty record, the
// window's view taken from a reader that answers no row of the head or an intake that applies none
// ("the window recorded no failed run"); a record keeping only terminal statuses, Dispatch's status
// handler storing a context's newest status only when it is a success, failure or error, as the
// listener's record does (statuses.go, incomingStatus.onto) ("ci/legacy read passing after a newer
// pending status").
func TestTheWindowRecordsAFailedRunFromTheEventFedRecordAndReadsOnlyItsApprovalCheck(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	database := storetest.Open(t)
	// The record holds a head whole only on a lane activated before its facts' GitHub times
	// (cievents.GapLaneNotActive, GapBeforeActivation); the feed's times all come after
	// cieventstest.LaneActivatedAt.
	cieventstest.ActivateLongAgo(t, database.Pool)
	record := cievents.StoreReader{Queryer: database.Pool}
	h := mergewindowtest.NewHarness(t, database, mergewindowtest.WithApprovalCheck(legionVerification), mergewindowtest.CountGitHub(),
		mergewindowtest.WithCIReader(record))
	h.Issue("ACME-1", "ACME", 2, "A")
	head := h.Commit(h.Origin.SHA("main"), "add a file", map[string]string{"evented.txt": "fed through the CI lane\n"})
	short := head[:7]
	h.Open(1, "ACME-1", head, "b1", "main")

	repository := map[string]any{"id": laneRepository, "name": "r", "owner": map[string]any{"login": "o"}, "full_name": mergewindowtest.Repo}
	feedWindowLane(t, database,
		laneEnvelope(t, contracts.GithubCheckRun, "completed", "lane-run", map[string]any{"action": "completed", "repository": repository,
			"check_run": map[string]any{"id": laneRun, "head_sha": head, "name": "build", "status": "completed", "conclusion": "failure",
				"started_at": "2026-12-19T05:00:00Z", "completed_at": "2026-12-19T05:01:00Z",
				"html_url": fmt.Sprintf("https://github.com/%s/runs/%d", mergewindowtest.Repo, laneRun),
				"app":      map[string]any{"id": 15368, "slug": "github-actions"}, "check_suite": map[string]any{"id": laneSuite},
				"output": map[string]any{"title": "", "summary": ""}}}),
		laneEnvelope(t, contracts.GithubCheckSuite, "completed", "lane-suite", map[string]any{"action": "completed", "repository": repository,
			"check_suite": map[string]any{"id": laneSuite, "head_sha": head, "head_branch": "b1", "status": "completed", "conclusion": "failure",
				"latest_check_runs_count": 1, "app": map[string]any{"id": 15368, "slug": "github-actions"},
				"pull_requests": []any{map[string]any{"number": 1}}, "created_at": "2026-12-19T04:59:00Z", "updated_at": "2026-12-19T05:02:00Z"}}),
		laneEnvelope(t, contracts.GithubWorkflowRun, "completed", "lane-workflow-run", map[string]any{"action": "completed",
			"repository": map[string]any{"id": laneRepository, "full_name": mergewindowtest.Repo, "default_branch": "main"},
			"workflow_run": map[string]any{"id": laneWorkflowRun, "name": "CI", "run_attempt": 1, "check_suite_id": laneSuite, "head_sha": head,
				"head_branch": "b1", "path": ".github/workflows/ci.yaml", "event": "pull_request", "status": "completed", "conclusion": "failure",
				"run_started_at": "2026-12-19T04:59:00Z", "updated_at": "2026-12-19T05:02:00Z"}}),
		laneEnvelope(t, contracts.GithubStatusKind, "success", "lane-status-success", legacyStatus(head, repository, 8001, "success", "2026-12-19T05:00:00Z")),
		laneEnvelope(t, contracts.GithubStatusKind, "pending", "lane-status-pending", legacyStatus(head, repository, 8002, "pending", "2026-12-19T05:03:00Z")),
	)
	// The feed's record, read straight from the database: the window's reader (record) is what a
	// control empties, and the feed itself must still be whole for the control to say anything.
	fed, err := cievents.Read(t.Context(), database.Pool, mergewindowtest.Repo, head)
	if err != nil || !fed.Known || !fed.Whole() {
		t.Fatalf("the record of %s holds no whole head after the feed (known %t, gaps %+v): %v", short, fed.Known, fed.Missing, err)
	}
	window := delivery.CIWindow{Repos: []string{mergewindowtest.Repo}, ApprovalCheck: legionVerification}
	if err := window.RecordHead(t.Context(), database.Pool, record, mergewindowtest.Repo, head); err != nil {
		t.Fatalf("record the window's view of %s as the intake does after its batch: %v", short, err)
	}

	h.Reconcile()

	var views int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_event_window_checks where repo = $1 and number = 1 and head_sha = $2`,
		mergewindowtest.Repo, head).Scan(&views); err != nil {
		t.Fatalf("count the window's views of %s: %v", short, err)
	}
	if views == 0 {
		t.Fatalf("the window recorded no failed run: it holds no view of %s at all", short)
	}
	view, failedColumn := recordedWindowView(t, h, 1, head)
	if view.Failed["build"] != "failure" || !slices.Contains(failedColumn, "build") {
		t.Errorf("the window recorded no failed run: its view of %s fails %v (failed_checks %v, not passed %v), want build failed",
			short, view.Failed, failedColumn, view.NotPassed)
	}
	if detail, passed := view.Passed["ci/legacy"]; passed {
		t.Errorf("ci/legacy read passing after a newer pending status: the view of %s passes it (%q)", short, detail)
	}
	if detail, running := view.Running["ci/legacy"]; !running {
		t.Errorf("the view of %s runs %v, want ci/legacy running after its newer pending status (%q)", short, view.Running, detail)
	}

	t.Logf("the reconcile's requests by kind: %s", h.Counter.Summary())
	for _, kind := range []githubtest.Kind{githubtest.CheckRuns, githubtest.CheckSuites, githubtest.Statuses, githubtest.Rollups} {
		if n := h.Counter.Count(kind); n != 0 {
			t.Errorf("the reconcile made %d requests of kind %s, want none: %s", n, kind, h.Counter.Summary())
		}
	}
	var approvalLists int
	for i, query := range h.GitHub.GraphQLQueries() {
		openList := strings.Contains(query, "pullRequests(states:OPEN") && strings.Contains(query, "approvalCheck:")
		t.Logf("GraphQL query %d (the open list with the approval check: %t): %.160s", i+1, openList, query)
		switch {
		case openList:
			approvalLists++
		case strings.Contains(query, "checkSuites"):
			t.Errorf("GraphQL query %d reads check suites outside the open list's approval check: %s", i+1, query)
		}
	}
	if n := h.Counter.Count(githubtest.GraphQLCheckSuites); n < 1 || n != approvalLists {
		t.Errorf("the reconcile made %d GraphQL reads of check suites, want at least one and exactly the %d open-list queries holding approvalCheck:",
			n, approvalLists)
	}
}

// laneEnvelope is the GitHub lane's copy of the delivery delivery of event, whose body is body, on
// its copy subject of mergewindowtest.Repo with the last token token (the action, or a status's
// state), as the listener publishes it.
func laneEnvelope(t *testing.T, event, token, delivery string, body map[string]any) contracts.Envelope {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	envelope := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{Event: event, Delivery: delivery, Body: body}, raw)
	owner, name, _ := strings.Cut(mergewindowtest.Repo, "/")
	envelope.Topic = contracts.GithubCICopySubject(owner, name, event, token)
	return envelope
}

// legacyStatus is the body of a status delivery of the context ci/legacy at head, of GitHub's id
// id, in state, created at createdAt.
func legacyStatus(head string, repository map[string]any, id int, state, createdAt string) map[string]any {
	return map[string]any{"id": id, "sha": head, "name": mergewindowtest.Repo, "context": "ci/legacy", "state": state,
		"target_url": fmt.Sprintf("https://ci.example.com/%s/%d", mergewindowtest.Repo, id), "description": "the legacy build is " + state,
		"commit": map[string]any{"sha": head}, "branches": []any{}, "created_at": createdAt, "updated_at": createdAt,
		"sender": map[string]any{"login": "legacy-ci[bot]", "id": 41, "type": "Bot"}, "repository": repository}
}

// feedWindowLane applies messages, CI copies of the GitHub lane, to Dispatch's CI record in
// database in one transaction, at stream positions 1 on, as the CI intake applies a batch
// (cievents.ApplyBatch with the intake's handlers), and fails the test where the record did not
// apply one.
func feedWindowLane(t *testing.T, database *store.Store, messages ...contracts.Envelope) {
	t.Helper()
	raws := make([]cievents.Raw, 0, len(messages))
	for i, message := range messages {
		data, err := json.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		raws = append(raws, cievents.Raw{Subject: message.Topic, Data: data, StreamEpoch: 1, StreamSeq: uint64(i + 1), PublishedAt: time.Now().UTC()})
	}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	results, err := cievents.ApplyBatch(t.Context(), tx, cievents.Default(), raws)
	if err != nil {
		t.Fatalf("apply the CI lane's batch: %v", err)
	}
	for i, result := range results {
		if result.Err != nil || result.Parked != "" || result.Refused != "" {
			t.Fatalf("the record did not apply message %d (%s): parked %q, refused %q: %v", i+1, messages[i].PayloadSummary, result.Parked,
				result.Refused, result.Err)
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

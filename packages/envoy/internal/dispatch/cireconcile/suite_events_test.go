package cireconcile

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// workflowRunsPath is the path GitHub lists the harness repository's workflow runs at, which a read
// asks for the runs of one head commit (head_sha).
const workflowRunsPath = "/repos/" + gitHubRepository + "/actions/runs"

// The lines of a read whose GitHub Actions suites' workflow events it could not learn: a listing of
// the head's workflow runs that failed, and the suites whose event neither the record nor the
// listing gave.
const (
	eventsUnreadLine    = "ci reconcile read no workflow event of a head's check suites"
	eventsUnlearnedLine = "ci reconcile counts check suites whose workflow event it could not learn"
)

// workflowRun is one GitHub Actions workflow run as GitHub lists it at a head commit: its id, the
// check suite it runs as and the event that started it.
func workflowRun(id, suite int64, event string) object {
	return object{"id": id, "check_suite_id": suite, "event": event, "status": "completed"}
}

// inSuite is run, a check run object, as GitHub lists it in check suite suite.
func inSuite(run object, suite int64) object {
	run["check_suite"] = object{"id": suite, "head_branch": "feature/x"}
	return run
}

// commitStatus is one commit status as GitHub lists it, with the account that created it.
func commitStatus(context, state, createdAt, creator string, creatorID int64) object {
	return object{
		"context": context, "state": state, "created_at": createdAt,
		"target_url": "https://ci.example.invalid/" + context, "description": context + " " + state,
		"creator": object{"login": creator, "id": creatorID},
	}
}

// workflowRunReads is how many times the stand-in was asked for the workflow runs at head commit
// sha.
func workflowRunReads(h *harness, sha string) int {
	h.t.Helper()
	read := 0
	for _, request := range h.github.received() {
		path, query, _ := strings.Cut(request.url, "?")
		values, err := url.ParseQuery(query)
		if err != nil {
			h.t.Fatalf("the stand-in was sent the query %q, which does not parse: %v", query, err)
		}
		if path == workflowRunsPath && values.Get("head_sha") == sha {
			read++
		}
	}
	return read
}

// writeLog is a CI record writer that names each record call in the order a read makes it and keeps
// each commit status it is handed. Every call goes to the writer it wraps, which is the listener's
// own bucket.
type writeLog struct {
	Writer

	mu       sync.Mutex
	calls    []string
	statuses []contracts.StatusObservation
}

func (w *writeLog) note(call string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, call)
}

func (w *writeLog) RecordRuns(ctx context.Context, observations []contracts.CIObservation) (bool, error) {
	w.note("RecordRuns")
	return w.Writer.RecordRuns(ctx, observations)
}

func (w *writeLog) RecordSuiteEvents(ctx context.Context, observations []contracts.SuiteEventObservation) (bool, error) {
	w.note("RecordSuiteEvents")
	return w.Writer.RecordSuiteEvents(ctx, observations)
}

func (w *writeLog) RecordStatusRead(ctx context.Context, head contracts.CIHead, statuses []contracts.StatusObservation, since uint64) (bool, error) {
	w.mu.Lock()
	w.calls = append(w.calls, "RecordStatusRead")
	w.statuses = append(w.statuses, statuses...)
	w.mu.Unlock()
	return w.Writer.RecordStatusRead(ctx, head, statuses, since)
}

// written is the record calls the writer was handed, in order, and the commit statuses among them.
func (w *writeLog) written() ([]string, []contracts.StatusObservation) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.calls), slices.Clone(w.statuses)
}

// logWrites makes the passes and the verify loop bind a writeLog, around Open as failWrites wraps
// it.
func (h *harness) logWrites() *writeLog {
	h.t.Helper()
	logged := &writeLog{}
	bind := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		bound, err := bind()
		if err != nil {
			return nil, err
		}
		logged.Writer = bound
		return logged, nil
	}
	return logged
}

// byHandAtTheHead makes GitHub answer the harness head as a pull request's head on which someone
// also ran the workflow by hand: ci-ok failed in the pull_request workflow run's suite 900, and its
// workflow_dispatch run in suite 901 has the higher id and passed. Only the listing of the head's
// workflow runs names which suite ran for which event.
func byHandAtTheHead(h *harness) {
	h.github.setCheckRuns(gitHubRepository, headSHA,
		inSuite(checkRun(1, "ci-ok", "completed", "failure", githubActionsApp, "2026-11-05T03:01:00Z"), 900),
		inSuite(checkRun(2, "ci-ok", "completed", "success", githubActionsApp, "2026-11-05T03:02:00Z"), 901),
	)
	h.github.setCheckSuites(gitHubRepository, headSHA,
		checkSuite(900, "completed", "failure", githubActionsApp, "2026-11-05T03:01:05Z"),
		checkSuite(901, "completed", "success", githubActionsApp, "2026-11-05T03:02:05Z"),
	)
	h.github.setWorkflowRuns(gitHubRepository, headSHA, workflowRun(7001, 900, "pull_request"), workflowRun(7002, 901, "workflow_dispatch"))
}

// wantPullRequestRun fails the test unless the head's record proves ci-ok by the pull request
// workflow's failed run 1 and knows suite 901 as workflow_dispatch, holding none of it.
func wantPullRequestRun(t *testing.T, h *harness, after string) {
	t.Helper()
	state, _, ok := h.record()
	if !ok {
		t.Fatalf("%s the head has no record", after)
	}
	if run, found := state.CIRun("ci-ok", contracts.GithubActionsAppID); !found || run.CheckRunID != 1 || run.Conclusion != "failure" {
		t.Fatalf("%s the record proves ci-ok by %+v (found %v), want the pull request workflow's run 1, failed", after, run, found)
	}
	if check := state.Checks["ci-ok"]; check.CheckRunID != 1 || check.SuiteID != "900" {
		t.Fatalf("%s the record holds ci-ok as %+v, want run 1 of suite 900", after, check)
	}
	for suite, run := range state.SuiteRuns["ci-ok"] {
		if run.CheckRunID == 2 {
			t.Fatalf("%s the record keeps the workflow_dispatch run under suite %q: %+v", after, suite, state.SuiteRuns)
		}
	}
	if event := state.SuiteEvents["901"]; event != "workflow_dispatch" {
		t.Fatalf("%s the record knows suite 901's event as %q, want workflow_dispatch: %v", after, event, state.SuiteEvents)
	}
	if _, held := state.Suites["901"]; held {
		t.Fatalf("%s the record holds the workflow_dispatch suite: %+v", after, state.Suites)
	}
}

// A read learns the GitHub Actions workflow event of each suite the head's record does not know from
// GitHub's listing of the workflow runs at the head, and writes those events before the head's
// runs: ci-ok's workflow_dispatch run at the same commit, with the higher id and a success, never
// stands in for the pull request run's failure, which the record holds and the settlement names.
// The control is a read that learns no event, under which the by-hand run's success stands.
func TestAReadLearnsASuitesWorkflowEventAndCountsThePullRequestRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	writes := h.logWrites()
	byHandAtTheHead(h)
	settlements := h.subscribe()

	h.pass()

	wantPullRequestRun(t, h, "after the pass")
	state, _, _ := h.record()
	if want := map[string]string{"900": "pull_request", "901": "workflow_dispatch"}; !maps.Equal(state.SuiteEvents, want) {
		t.Fatalf("the record knows the suites' events as %v, want %v", state.SuiteEvents, want)
	}
	settled := h.settlement(settlements, "after the pass")
	if settled.Failed.Count != 1 || settled.Passed.Count != 0 || len(settled.FailingChecks) != 1 || settled.FailingChecks[0].Name != "ci-ok" {
		t.Fatalf("settlement = %+v, want ci-ok failed and nothing passed", settled)
	}
	if read := workflowRunReads(h, headSHA); read != 1 {
		t.Fatalf("the pass listed the head's workflow runs %d times, want once", read)
	}
	calls, _ := writes.written()
	events, runs := slices.Index(calls, "RecordSuiteEvents"), slices.Index(calls, "RecordRuns")
	if events < 0 || runs < 0 || events > runs {
		t.Fatalf("the pass wrote %v, want the suites' events written before the head's runs", calls)
	}
	if lines := h.lines(eventsUnlearnedLine); len(lines) != 0 {
		t.Fatalf("the pass named suites whose event it learned: %v", lines)
	}
}

// The verify loop's whole read of a head a read request names learns the suites' events as the
// pass's does, so the record it writes proves ci-ok by the pull request workflow's run. The control
// is a verify read that learns no event, under which the by-hand run's success stands.
func TestAVerifyReadLearnsASuitesWorkflowEventAndCountsThePullRequestRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	byHandAtTheHead(h)
	h.writeReadRequest(fakePull{number: 7, sha: headSHA})

	h.verifyPass()

	wantPullRequestRun(t, h, "after the verify read")
	if read := workflowRunReads(h, headSHA); read != 1 {
		t.Fatalf("the verify read listed the head's workflow runs %d times, want once", read)
	}
}

// A record an earlier writer left -- ci-ok's workflow_dispatch run with no suite id, the higher id
// and a success, standing in for the pull request run's failure, and the by-hand run's suite beside
// the pull request's -- is repaired by one pass that reads the head: the read learns the by-hand
// suite's event and writes it, and the runs it writes then move the earlier run into its suite,
// which drops it. The record proves ci-ok by the pull request's failure and holds no by-hand run or
// suite, and the pass names the repair. The control is a read that learns no event, under which the
// stale success stands.
func TestOnePassThatReadsTheHeadRepairsARecordWhoseByHandRunNamesNoSuite(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	h.putRecordAt(gitHubOwner, gitHubName, fakePull{number: 7, sha: headSHA}, cistore.State{
		Checks: map[string]cistore.Check{
			"ci-ok": {Name: "ci-ok", CheckRunID: 2, URL: "https://github.com/" + gitHubRepository + "/runs/2", Status: "completed",
				Conclusion: "success", ObservedAt: "2026-11-05T03:02:00Z", AppID: contracts.GithubActionsAppID},
		},
		Suites: map[string]cistore.Suite{
			"900": {ID: "900", AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-05T03:01:05Z"},
			"901": {ID: "901", AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success", ObservedAt: "2026-11-05T03:02:05Z"},
		},
		LastEventAt: h.ciClock.Now().UnixMilli(),
	})
	byHandAtTheHead(h)

	h.pass()

	wantPullRequestRun(t, h, "after the pass")
	if lines := h.lines(repairedLine); len(lines) != 1 {
		t.Fatalf("the pass named %d repairs, want one:\n%s", len(lines), h.logs.String())
	}
}

// A GitHub Actions suite whose workflow event neither the head's record nor GitHub's listing of the
// head's workflow runs gives counts, as a suite of a known counted event does: its runs and the
// suite itself are in the record. The read names such suites once for the head at INFO, sorted, and
// names no suite whose event it learned and no suite of another App. The control is a read that
// names nothing, or names the suite the listing gave.
func TestASuiteWithNoWorkflowRunCountsAndIsNamed(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	h.github.setCheckRuns(gitHubRepository, headSHA,
		inSuite(checkRun(1, "ci-ok", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z"), 900),
		inSuite(checkRun(3, "lint", "completed", "failure", githubActionsApp, "2026-11-05T03:01:10Z"), 902),
	)
	h.github.setCheckSuites(gitHubRepository, headSHA,
		checkSuite(902, "completed", "failure", githubActionsApp, "2026-11-05T03:01:15Z"),
		checkSuite(900, "completed", "success", githubActionsApp, "2026-11-05T03:01:05Z"),
		checkSuite(901, "completed", "success", githubActionsApp, "2026-11-05T03:01:20Z"),
		checkSuite(903, "completed", "success", otherApp, "2026-11-05T03:01:25Z"),
	)
	h.github.setWorkflowRuns(gitHubRepository, headSHA, workflowRun(7001, 900, "pull_request"))

	h.pass()

	state, _, ok := h.record()
	if !ok {
		t.Fatal("the head has no record after the pass")
	}
	if check := state.Checks["lint"]; check.CheckRunID != 3 || check.Conclusion != "failure" {
		t.Fatalf("the record holds lint as %+v, want run 3 of the suite of no known event, failed", check)
	}
	for _, suite := range []string{"900", "901", "902"} {
		if _, held := state.Suites[suite]; !held {
			t.Fatalf("the record lacks Actions suite %s: %+v", suite, state.Suites)
		}
	}
	lines := h.lines(eventsUnlearnedLine)
	if len(lines) != 1 {
		t.Fatalf("the pass named the suites it could not learn the event of on %d lines, want one:\n%s", len(lines), h.logs.String())
	}
	line := lines[0]
	if line["level"] != "INFO" || line["repository"] != gitHubRepository || line["pr"] != pullNumber || line["sha"] != headSHA || line["suites"] != "901,902" {
		t.Fatalf("the line is %v, want INFO naming %s#%s at %s and suites 901,902", line, gitHubRepository, pullNumber, headSHA)
	}
}

// A read keeps the newest commit status of each context, by GitHub's created_at and, of two created
// at one moment, the one GitHub lists first, which is the newer: a pending status is recorded with
// the account that created it, and no older status of its context is written at all. The control is
// a read that writes every status GitHub lists, or drops the creator, or keeps no pending status.
func TestAReadRecordsTheNewestStatusOfEachContextWithItsCreator(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"})
	h.listHead()
	writes := h.logWrites()
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "build", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	h.github.setStatuses(gitHubRepository, headSHA,
		commitStatus("lint", "pending", "2026-11-05T03:03:00Z", "lint-bot[bot]", 77),
		commitStatus("lint", "success", "2026-11-05T03:03:00Z", "lint-bot[bot]", 77),
		commitStatus("ci", "pending", "2026-11-05T03:02:00Z", "ci-bot[bot]", 4242),
		commitStatus("ci", "success", "2026-11-05T03:01:00Z", "ci-bot[bot]", 4242),
	)

	h.pass()

	state, _, ok := h.record()
	if !ok {
		t.Fatal("the head has no record after the pass")
	}
	if got := state.Statuses["ci"]; got.State != "pending" || got.CreatedAt != "2026-11-05T03:02:00Z" || got.CreatorLogin != "ci-bot[bot]" || got.CreatorID != 4242 {
		t.Fatalf("the record holds ci as %+v, want the pending status of 03:02 by ci-bot[bot], 4242", got)
	}
	if got := state.Statuses["lint"]; got.State != "pending" || got.CreatorLogin != "lint-bot[bot]" || got.CreatorID != 77 {
		t.Fatalf("the record holds lint as %+v, want the pending status GitHub lists first, by lint-bot[bot], 77", got)
	}
	_, statuses := writes.written()
	written := make([]string, 0, len(statuses))
	for _, status := range statuses {
		written = append(written, status.Context+"="+status.State)
	}
	slices.Sort(written)
	if want := []string{"ci=pending", "lint=pending"}; !slices.Equal(written, want) {
		t.Fatalf("the pass wrote the statuses %v, want %v and no older status of either context", written, want)
	}
}

// A head whose record holds the workflow event of every GitHub Actions suite GitHub lists for it
// costs no listing of its workflow runs; a head whose record lacks one costs one. The control is a
// read that lists the runs of every head, or of none.
func TestAHeadWhoseRecordHoldsEveryEventListsNoWorkflowRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	known, unknown := head(41), head(42)
	h.listHeads(known, unknown)
	for pull, events := range map[fakePull]map[string]string{
		known:   {"900": "pull_request", "901": "push"},
		unknown: {"900": "pull_request"},
	} {
		h.putRecordAt(gitHubOwner, gitHubName, pull, cistore.State{
			Checks: map[string]cistore.Check{}, Suites: map[string]cistore.Suite{}, SuiteEvents: events,
			LastEventAt: h.ciClock.Now().UnixMilli(),
		})
		h.github.setCheckRuns(gitHubRepository, pull.sha, atHead(gitHubRepository, pull.sha,
			inSuite(checkRun(pull.number, "ci-ok", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z"), 900)))
		h.github.setCheckSuites(gitHubRepository, pull.sha,
			atHead(gitHubRepository, pull.sha, checkSuite(900, "completed", "success", githubActionsApp, "2026-11-05T03:01:05Z")),
			atHead(gitHubRepository, pull.sha, checkSuite(901, "completed", "success", githubActionsApp, "2026-11-05T03:01:10Z")),
			atHead(gitHubRepository, pull.sha, checkSuite(902, "completed", "success", otherApp, "2026-11-05T03:01:15Z")),
		)
	}

	h.pass()

	if read := workflowRunReads(h, known.sha); read != 0 {
		t.Fatalf("the pass listed the workflow runs of the head whose record holds every event %d times, want none", read)
	}
	if read := workflowRunReads(h, unknown.sha); read != 1 {
		t.Fatalf("the pass listed the workflow runs of the head whose record lacks an event %d times, want once", read)
	}
	for _, line := range h.lines(eventsUnlearnedLine) {
		if line["sha"] == known.sha {
			t.Fatalf("the pass named suites of the head whose record holds every event: %v", line)
		}
	}
}

// A listing of the head's workflow runs that GitHub refuses costs the head the suites' events alone:
// the read records the head's runs, suites and statuses, names the refused listing at WARN and as a
// failure of the pass's attempt (githubreads), counts the head as read and not failed, and names the
// suites whose event it could not learn. A rate limit on the listing ends the pass instead, with the
// head left unread and nothing written. The control is a read that fails the head for a refused
// listing, writes on through a limit, or names neither.
func TestARefusedWorkflowRunListingCostsTheHeadItsEventsAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		limited bool
	}{{name: "refused"}, {name: "rate limited", limited: true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"})
			reads := &readRecorder{}
			h.reconciler.GitHubReads = reads.record
			h.listHead()
			h.github.setCheckRuns(gitHubRepository, headSHA, inSuite(checkRun(1, "ci-ok", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z"), 900))
			h.github.setCheckSuites(gitHubRepository, headSHA, checkSuite(900, "completed", "success", githubActionsApp, "2026-11-05T03:01:05Z"))
			h.github.setStatuses(gitHubRepository, headSHA, commitStatus("ci", "success", "2026-11-05T03:01:30Z", "ci-bot[bot]", 4242))
			h.github.setWorkflowRuns(gitHubRepository, headSHA, workflowRun(7001, 900, "workflow_dispatch"))
			if row.limited {
				h.github.rateLimitNext(workflowRunsPath)
			} else {
				h.github.answerStatus(workflowRunsPath, http.StatusForbidden)
			}

			h.pass()

			line := h.passLine()
			if row.limited {
				if _, _, ok := h.record(); ok {
					t.Fatal("a read whose listing of workflow runs met a rate limit wrote the head a record")
				}
				if line["rate_limited"] != true {
					t.Fatalf("the pass line is %v, want it rate-limited", line)
				}
				if h.logged(eventsUnreadLine) {
					t.Fatalf("a rate limit was named as a refused listing:\n%s", h.logs.String())
				}
				return
			}
			state, _, ok := h.record()
			if !ok {
				t.Fatal("the head has no record after the pass")
			}
			if _, held := state.Checks["ci-ok"]; !held || len(state.SuiteEvents) != 0 {
				t.Fatalf("the record is %+v, want ci-ok and no suite's event", state)
			}
			if _, held := state.Suites["900"]; !held {
				t.Fatalf("the record lacks the Actions suite: %+v", state.Suites)
			}
			if got := state.Statuses["ci"]; got.State != "success" || got.CreatorID != 4242 {
				t.Fatalf("the record holds ci as %+v, want the success by 4242", got)
			}
			warned := h.lines(eventsUnreadLine)
			if len(warned) != 1 || warned[0]["level"] != "WARN" || warned[0]["repository"] != gitHubRepository || warned[0]["pr"] != pullNumber || warned[0]["sha"] != headSHA {
				t.Fatalf("the refused listing is named as %v, want one WARN naming the head", warned)
			}
			if named := h.lines(eventsUnlearnedLine); len(named) != 1 || named[0]["suites"] != "900" {
				t.Fatalf("the suites whose event the read could not learn are named as %v, want suite 900", named)
			}
			if number(t, line, "heads") != 1 || number(t, line, "heads_failed") != 0 || number(t, line, "records") != 1 {
				t.Fatalf("the pass line is %v, want the head read, its record written and nothing failed", line)
			}
			got := reads.take()
			if len(got) != 1 || got[0].read != githubreads.CIReconcile || got[0].succeeded || !strings.Contains(got[0].cause, "ci reconcile read no workflow event of "+gitHubRepository+"#"+pullNumber) {
				t.Fatalf("the pass recorded %+v, want one failed attempt naming the head's unread workflow events", got)
			}
		})
	}
}

// A GitHub Actions suite whose workflow event GitHub does not count for the pull request, still
// running, holds no verify answer: its runs are in no list of the record, so the settlement the
// answer lets out does not wait on them. The control is the same suite of an event the read did not
// learn, which holds as any running Actions suite does.
func TestARunningSuiteOfAnUncountedEventHoldsNoVerifyAnswer(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 5, 3, 30, 0, 0, time.UTC)
	// Each list is decoded from JSON as a listing's answer is, into go-github's typed values.
	var suites []github.CheckSuite
	asListed(t, &suites,
		object{"id": 900, "status": "completed", "conclusion": "success", "latest_check_runs_count": 1, "updated_at": "2026-11-05T03:01:00Z", "app": object{"slug": githubActionsSlug}},
		object{"id": 901, "status": "in_progress", "latest_check_runs_count": 1, "updated_at": "2026-11-05T03:02:00Z", "app": object{"slug": githubActionsSlug}},
	)
	var runs []github.CheckRun
	asListed(t, &runs,
		inSuite(checkRun(1, "ci-ok", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z"), 900),
		inSuite(checkRun(2, "ci-ok", "in_progress", "", githubActionsApp, "2026-11-05T03:02:00Z"), 901),
	)
	if judged := judgeSuites(suites, runs, map[string]bool{"901": true}, nil, now); judged.held != "" {
		t.Fatalf("the running workflow_dispatch suite held the answer (%s: %s), want no hold", judged.held, judged.reason)
	}
	if judged := judgeSuites(suites, runs, nil, nil, now); judged.held != "901" {
		t.Fatalf("the running suite of an unlearned event held %q, want 901", judged.held)
	}
}

// asListed decodes objects into listed as a listing's answer decodes, through their JSON.
func asListed[T any](t *testing.T, listed *[]T, objects ...object) {
	t.Helper()
	encoded, err := json.Marshal(objects)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, listed); err != nil {
		t.Fatal(err)
	}
}

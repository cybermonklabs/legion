package cireconcile

import (
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cirecord"
)

func (h *harness) putOlderListenerRecord(st cirecord.State) {
	h.t.Helper()
	h.putRecordAt(gitHubOwner, gitHubName, fakePull{number: 7, sha: headSHA}, st)
}

func (h *harness) retainIncompleteRunCensus(runs ...object) (cirecord.State, uint64) {
	h.t.Helper()
	for i, run := range runs {
		h.post("check_run", webhookBody("check_run", run), "incomplete-census-"+strconv.Itoa(i))
	}
	state, _, ok := h.record()
	if !ok || !state.RunsWhole {
		h.t.Fatalf("the webhook seed has no complete run census: %+v, found %t", state, ok)
	}
	state.Runs, state.RunsWhole = nil, false
	state.SettledEmitted, state.EmittedCount = true, 1
	state.SettledHash = state.Hash()
	h.putOlderListenerRecord(state)
	state, revision, ok := h.record()
	if !ok || state.RunsWhole {
		h.t.Fatalf("the retained record has no incomplete census: %+v, found %t", state, ok)
	}
	requireIncompleteRunCensus(h.t, cirecord.SummaryOf(state))
	return state, revision
}

func requireIncompleteRunCensus(t *testing.T, summary cirecord.Summary) {
	t.Helper()
	if len(summary.CheckRunDetails) == 0 || !reflect.DeepEqual(summary.RunCounts, &cirecord.RunCounts{Unresolved: len(summary.CheckRunDetails)}) ||
		!slices.ContainsFunc(summary.CheckRunDetails, func(run cirecord.CheckRunDetail) bool { return run.ID == 102 && run.Conclusion == "success" }) {
		t.Fatalf("the incomplete census does not report its surviving runs as unresolved alone: %+v", summary)
	}
}

func requireRecoveredRunCensus(t *testing.T, h *harness, before cirecord.State, previous uint64) cirecord.State {
	t.Helper()
	state, revision, ok := h.record()
	wantSettledHash := ""
	if state.Hash() == before.Hash() {
		wantSettledHash = before.SettledHash
	}
	if !ok || !state.RunsWhole || revision <= previous || state.Generation <= before.Generation ||
		state.SettledEmitted || state.SettledHash != wantSettledHash || state.LastEventAt != h.ciClock.Now().UnixMilli() {
		t.Fatalf("the whole-head read did not recover and rearm the census: before %+v at %d, after %+v at %d, found %t",
			before, previous, state, revision, ok)
	}
	return state
}

func requireMixedRunCensus(t *testing.T, summary cirecord.Summary) {
	t.Helper()
	if !reflect.DeepEqual(summary.RunCounts, &cirecord.RunCounts{Passed: 1, Failed: 1}) ||
		len(summary.CheckRunDetails) != 2 {
		t.Fatalf("the recovered census does not report one passed and one failed run: %+v", summary)
	}
	failed, passed := summary.CheckRunDetails[0], summary.CheckRunDetails[1]
	if failed.Name != "test" || failed.ID != 101 || failed.Conclusion != "failure" ||
		failed.Group != "failed" || failed.Disposition != "current" ||
		passed.Name != "test" || passed.ID != 102 || passed.Conclusion != "success" ||
		passed.Group != "passed" || passed.Disposition != "current" {
		t.Fatalf("the recovered census reports the wrong distinct runs: %+v", summary.CheckRunDetails)
	}
	if summary.Passed.Count != 1 || summary.Failed.Count != 0 ||
		len(summary.CheckRuns) != 1 || summary.CheckRuns[0].ID != 102 {
		t.Fatalf("run-census recovery changed the legacy name-level result: %+v", summary)
	}
}

func TestAReadRecoversAMarkedIncompleteRunCensus(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	settlements := h.subscribe()
	failed := checkRun(101, "test", "completed", "failure", otherApp, "2026-11-05T02:58:00Z")
	passed := checkRun(102, "test", "completed", "success", otherApp+1, "2026-11-05T02:59:00Z")
	before, revision := h.retainIncompleteRunCensus(failed, passed)
	h.github.setCheckRuns(gitHubRepository, headSHA, failed, passed)
	h.noSettlement(settlements, "before the ordinary pass recovers the incomplete census")
	from := h.github.count()

	h.readHead()

	recovered := requireRecoveredRunCensus(t, h, before, revision)
	if !recovered.Webhook || recovered.Checks["test"].CheckRunID != 102 ||
		len(recovered.Runs["test"]) != 1 || recovered.Runs["test"][0].CheckRunID != 101 {
		t.Fatalf("the ordinary pass did not restore the retained same-name failure: %+v", recovered)
	}
	requireMixedRunCensus(t, cirecord.SummaryOf(recovered))
	for _, path := range []string{checkRunsPath, checkSuitesPath} {
		if asked := h.github.sincePath(from, path); len(asked) != 1 {
			t.Fatalf("the ordinary recovery read %s %d times, want once", path, len(asked))
		}
	}
	settled := h.settlement(settlements, "after the ordinary pass restored every run")
	requireMixedRunCensus(t, settled)
	if settled.Generation != recovered.Generation || settled.Snapshot != recovered.Hash() {
		t.Fatalf("the settlement does not name the recovered census version: %+v, record %+v", settled, recovered)
	}
}

func TestAReadRecoversCompletenessFromAnEmptyRunListing(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	settlements := h.subscribe()
	before, revision := h.retainIncompleteRunCensus(
		checkRun(102, "test", "completed", "success", otherApp, "2026-11-05T02:59:00Z"))
	h.noSettlement(settlements, "before the empty whole-head listing")

	h.readHead()

	recovered := requireRecoveredRunCensus(t, h, before, revision)
	if recovered.Hash() != before.Hash() || !reflect.DeepEqual(recovered.Checks, before.Checks) ||
		!reflect.DeepEqual(recovered.Runs, before.Runs) || !reflect.DeepEqual(recovered.ChecksByApp, before.ChecksByApp) {
		t.Fatalf("an empty listing changed surviving run evidence or its canonical hash: before %+v, after %+v", before, recovered)
	}
	h.advanceSummaryTo(time.UnixMilli(recovered.LastEventAt).Add(listenerDebounce - time.Millisecond))
	if err := h.queuedSettlementError(settlements, "before recovery's ordinary quiet period ended"); err != nil {
		t.Fatal(err)
	}
	settled := h.settlement(settlements, "after completeness-only recovery's quiet period")
	if !reflect.DeepEqual(settled.RunCounts, &cirecord.RunCounts{Passed: 1}) ||
		len(settled.CheckRunDetails) != 1 || settled.CheckRunDetails[0].ID != 102 ||
		settled.Generation != recovered.Generation || settled.Snapshot != before.Hash() {
		t.Fatalf("the empty listing did not publish the retained run as known at its new generation: %+v", settled)
	}
}

func TestAReadLeavesAnIncompleteRunCensusOnAnUnfinishedListing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		configure func(*harness)
	}{
		{name: "failed_runs", configure: func(h *harness) {
			h.github.answerStatus(checkRunsPath, http.StatusBadGateway)
		}},
		{name: "failed_later_page", configure: func(h *harness) {
			runs := make([]object, 101)
			for i := range runs {
				runs[i] = checkRun(int64(200+i), "lint", "completed", "success", otherApp, "2026-11-05T02:59:00Z")
			}
			h.github.setCheckRuns(gitHubRepository, headSHA, runs...)
			h.github.onRequest(checkRunsPath, func() { h.github.answerStatus(checkRunsPath, http.StatusBadGateway) })
		}},
		{name: "failed_suites_after_runs", configure: func(h *harness) {
			h.github.answerStatus(checkSuitesPath, http.StatusBadGateway)
		}},
		{name: "unreadable_run_head", configure: func(h *harness) {
			run := checkRun(103, "lint", "completed", "success", otherApp, "2026-11-05T02:59:00Z")
			delete(run, "head_sha")
			h.github.setCheckRuns(gitHubRepository, headSHA, run)
		}},
		{name: "mismatched_run_head", configure: func(h *harness) {
			run := atHead(gitHubRepository, head(8).sha,
				checkRun(103, "lint", "completed", "success", otherApp, "2026-11-05T02:59:00Z"))
			h.github.setCheckRuns(gitHubRepository, headSHA, run)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.listHead()
			settlements := h.subscribe()
			passed := checkRun(102, "test", "completed", "success", otherApp, "2026-11-05T02:59:00Z")
			before, revision := h.retainIncompleteRunCensus(passed)
			h.github.setCheckRuns(gitHubRepository, headSHA, passed)
			row.configure(h)
			h.noSettlement(settlements, "before the incomplete listing")
			from := h.github.count()

			h.readHead()

			if asked := h.github.sincePath(from, checkRunsPath); len(asked) == 0 {
				t.Fatal("the read did not attempt the incomplete listing")
			}
			state, after, ok := h.record()
			if !ok || state.RunsWhole || after != revision || !reflect.DeepEqual(state, before) {
				t.Fatalf("an unfinished listing changed the retained incomplete record: before %+v at %d, after %+v at %d",
					before, revision, state, after)
			}
			if wrong := h.stateAt(gitHubRepository, 7, head(8).sha); wrong != nil {
				t.Fatalf("the listing wrote evidence under another head: %+v", wrong)
			}
			h.noSettlement(settlements, "after the incomplete listing")
		})
	}
}

func TestRequestedReadsRecoverAnIncompleteRunCensus(t *testing.T) {
	t.Parallel()
	for _, verify := range []bool{true, false} {
		name := "read_answer"
		if verify {
			name = "verify_answer"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.listHead()
			settlements := h.subscribe()
			failed := checkRun(101, "test", "completed", "failure", otherApp, "2026-11-05T02:58:00Z")
			passed := checkRun(102, "test", "completed", "success", otherApp+1, "2026-11-05T02:59:00Z")
			before, revision := h.retainIncompleteRunCensus(failed, passed)
			h.github.setCheckRuns(gitHubRepository, headSHA, failed, passed)
			h.noSettlement(settlements, "before the requested whole-head recovery")
			var requested uint64
			if verify {
				head := ciHeadOf(fakePull{number: 7, sha: headSHA})
				requested = h.mustPutVerifyRequest(h.ciBucket(), head, before.Generation)
				h.waitListed(head, requested)
			} else {
				h.writeReadRequest(fakePull{number: 7, sha: headSHA})
			}
			from := h.github.count()

			h.verifyPass()

			recovered := requireRecoveredRunCensus(t, h, before, revision)
			if verify && recovered.VerifiedRev != requested {
				t.Fatalf("the recovered record answered revision %d, want %d", recovered.VerifiedRev, requested)
			}
			if left := h.requests(); len(left) != 0 {
				t.Fatalf("the whole-head recovery left verify requests: %+v", left)
			}
			if left := h.readRequests(); len(left) != 0 {
				t.Fatalf("the whole-head recovery left read requests: %+v", left)
			}
			for _, path := range []string{checkRunsPath, checkSuitesPath} {
				if asked := h.github.sincePath(from, path); len(asked) != 1 {
					t.Fatalf("the requested recovery read %s %d times, want once", path, len(asked))
				}
			}
			requireMixedRunCensus(t, cirecord.SummaryOf(recovered))
			settled := h.settlement(settlements, "after the requested whole-head recovery")
			requireMixedRunCensus(t, settled)
			if settled.Generation != recovered.Generation || settled.Snapshot != recovered.Hash() {
				t.Fatalf("the requested recovery published another census version: %+v", settled)
			}
		})
	}
}

func TestAHeadWhoseSuiteCameWithNoRunCountSettlesOnceTheReadItAsksForGivesOne(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	settlements := h.subscribe()
	run := checkRun(1, "test", "completed", "failure", githubActionsApp, "2026-11-05T03:01:00Z")
	suite := checkSuite(900, "completed", "failure", githubActionsApp, "2026-11-05T03:01:05Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.github.setCheckSuites(gitHubRepository, headSHA, suite)
	uncounted := maps.Clone(suite)
	delete(uncounted, "latest_check_runs_count")
	h.post("workflow_run", webhookBody("workflow_run", object{
		"id": 700, "name": "tests", "path": ".github/workflows/tests.yaml", "event": "pull_request", "check_suite_id": 900,
		"head_sha": headSHA, "status": "completed", "run_attempt": 1, "run_started_at": "2026-11-05T03:00:00Z", "updated_at": "2026-11-05T03:01:05Z",
	}), "uncounted-workflow-run")
	h.post("check_run", webhookBody("check_run", run), "uncounted-run")
	h.post("check_suite", webhookBody("check_suite", uncounted), "uncounted-suite")
	held, _, ok := h.record()
	if !ok || held.Suites["900"].LatestRuns != 0 || len(held.SuiteFacts["900"].Attempts) != 1 {
		t.Fatalf("the record holds suite %+v with facts %+v (held %t), want its first attempt and no run count", held.Suites["900"], held.SuiteFacts["900"], ok)
	}
	h.noSettlement(settlements, "while the run count of its suite is not known")
	bound := time.UnixMilli(held.LastEventAt).Add(10 * time.Minute)
	h.advanceSummaryTo(bound.Add(-time.Millisecond))
	if reads := h.readRequests(); len(reads) != 0 {
		t.Fatalf("the head asked for a read before the ten-minute hold: %+v", reads)
	}
	h.advanceSummaryTo(bound.Add(listenerTick))
	if reads := h.readRequests(); len(reads) != 1 || reads[0].Head != ciHeadOf(fakePull{number: 7, sha: headSHA}) {
		t.Fatalf("at the ten-minute hold the head asked for %+v, want one read of it", reads)
	}
	from := h.github.count()

	h.verifyPass()

	settled := h.settlement(settlements, "once the read gave the suite's run count")
	if !reflect.DeepEqual(settled.RunCounts, &cirecord.RunCounts{Failed: 1}) || len(settled.CheckRunDetails) != 1 || settled.CheckRunDetails[0].ID != 1 {
		t.Fatalf("settlement = %+v, want run 1 failed", settled)
	}
	for _, path := range []string{checkRunsPath, checkSuitesPath} {
		if asked := h.github.sincePath(from, path); len(asked) != 1 {
			t.Fatalf("the answer read %s %d times, want once", path, len(asked))
		}
	}
	h.advanceSummaryTo(bound.Add(time.Hour))
	if reads := h.readRequests(); len(reads) != 0 {
		t.Fatalf("the settled head asked for another read: %+v", reads)
	}
}

func TestAReadLeavesAnIncompleteRunCensusWhenItsWriteIsRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	settlements := h.subscribe()
	passed := checkRun(102, "test", "completed", "success", otherApp, "2026-11-05T02:59:00Z")
	before, revision := h.retainIncompleteRunCensus(passed)
	h.github.setCheckRuns(gitHubRepository, headSHA, passed)
	h.github.setCheckSuites(gitHubRepository, headSHA,
		checkSuite(900, "completed", "success", githubActionsApp, "2026-11-05T02:59:00Z"))
	h.failWrites(1)
	h.noSettlement(settlements, "before the refused census recovery")

	h.readHead()

	state, after, ok := h.record()
	if !ok || state.RunsWhole || after != revision || !reflect.DeepEqual(state, before) {
		t.Fatalf("a refused recovery or its later suite write changed the incomplete record: before %+v at %d, after %+v at %d",
			before, revision, state, after)
	}
	h.noSettlement(settlements, "after the refused census recovery")
}

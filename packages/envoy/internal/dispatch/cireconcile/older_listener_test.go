package cireconcile

import (
	"bytes"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// putOlderListenerRecord writes st as the head's record, keyed and named as the head is, at
// generation 1 and schema 1, in the form a listener of the release before #6376 writes it: st's
// Webhook and every suite's NoPullRequest are left false, and both fields are omitempty, so the
// record holds neither a `webhook` field nor a `no_pull_request` one. That listener's State and
// Suite have neither.
func (h *harness) putOlderListenerRecord(st cistore.State) {
	h.t.Helper()
	st.Owner, st.Repo, st.Number, st.SHA = gitHubOwner, gitHubName, pullNumber, headSHA
	st.Schema, st.Generation = 1, 1
	raw, err := json.Marshal(st)
	if err != nil {
		h.t.Fatalf("encode the record a listener of the release before writes: %v", err)
	}
	kv, err := h.bus.JS().KeyValue(bus.CIStateBucket)
	if err != nil {
		h.t.Fatalf("open the CI bucket: %v", err)
	}
	if _, err := kv.Put(cistore.Key(gitHubOwner, gitHubName, pullNumber, headSHA), raw); err != nil {
		h.t.Fatalf("store the record a listener of the release before writes: %v", err)
	}
}

// rewriteAsTheOlderListener writes the head's record again as a listener of the release before
// #6376 leaves it at its next write: with no `webhook` field, and no `no_pull_request` on any
// suite. That listener decodes a record into a State that has neither field, so it judges the
// record as if neither were there, and its own next write drops both. This listener's own rule on
// a record with neither field is the older one's -- suiteHolds and settlementReady read only a
// suite's status, conclusion and App where it carries no no_pull_request -- so the test shows the
// record to this listener as the older listener reads it. The write is a compare-and-swap at the
// revision it read, as that listener's writes are, and one another write overtook is made again
// from a new read; any other failure fails the test.
func (h *harness) rewriteAsTheOlderListener() {
	h.t.Helper()
	kv, err := h.bus.JS().KeyValue(bus.CIStateBucket)
	if err != nil {
		h.t.Fatalf("open the CI bucket: %v", err)
	}
	key := cistore.Key(gitHubOwner, gitHubName, pullNumber, headSHA)
	testwait.Eventually(h.t, "the older listener's write of the head's record to land", func() bool {
		entry, err := kv.Get(key)
		if err != nil {
			h.t.Fatalf("read the head's record: %v", err)
		}
		decoder := json.NewDecoder(bytes.NewReader(entry.Value()))
		decoder.UseNumber()
		var record map[string]any
		if err := decoder.Decode(&record); err != nil {
			h.t.Fatalf("the head's record is not a JSON object: %v", err)
		}
		delete(record, "webhook")
		suites, _ := record["suites"].(map[string]any)
		for _, suite := range suites {
			if fields, ok := suite.(map[string]any); ok {
				delete(fields, "no_pull_request")
			}
		}
		value, err := json.Marshal(record)
		if err != nil {
			h.t.Fatalf("encode the head's record: %v", err)
		}
		_, err = kv.Update(key, value, entry.Revision())
		if err != nil && !bus.IsCASConflict(err) {
			h.t.Fatalf("write the head's record as the older listener writes it: %v", err)
		}
		return err == nil
	})
}

// A head whose record a listener of the release before #6376 wrote -- with no webhook mark, which
// that listener neither writes nor keeps, and no no_pull_request on any suite -- is held on a check
// run GitHub has not finished, and the run's completion webhook is lost. That listener asks
// Dispatch for no read of the head, so only the pass's own read brings the run's end to the record,
// and Dispatch of the release before, legion-envoy-v35.68.1, read every open head at each pass of
// its 5-minute Interval. The test asserts that the pass one Interval after the first reads the
// head's check runs again, and that the head then settles green. The control is the pass of #6376,
// which reads such a held head again only after UnrecordedRetry, so the pass one Interval on reads
// nothing and the head stays held on a run GitHub has finished.
func TestBesideAnOlderListenerAHeadHeldOnARunIsReadAtEachPass(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	advance := h.clockAt(time.Now())
	h.listHead()
	settlements := h.subscribe()
	h.putOlderListenerRecord(cistore.State{
		Checks: map[string]cistore.Check{
			"deploy": {Name: "deploy", CheckRunID: 1, Status: "in_progress", ObservedAt: "2026-11-05T03:01:00Z"},
		},
		Suites:      map[string]cistore.Suite{},
		LastEventAt: time.Now().UnixMilli(),
	})
	h.github.setCheckRuns(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))

	h.pass()

	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 1 {
		t.Fatalf("the first pass read the check runs of the head the older listener holds %d times, want once", len(asked))
	}
	h.noSettlement(settlements, "beside an older listener, while the run is unfinished")

	// GitHub finishes the run, and its completion webhook is lost.
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T03:06:00Z"))
	advance(Interval)
	h.pass()

	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 2 {
		t.Fatalf("beside an older listener the check runs of the head it holds were read %d times in all by the pass one Interval on, want twice: "+
			"the release before, legion-envoy-v35.68.1, read every open head at each pass of its 5-minute Interval", len(asked))
	}
	if settled := h.settlement(settlements, "after the pass that found the run ended"); settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want deploy passed", settled)
	}
}

// A fork head whose record a listener of the release before #6376 writes -- with no webhook mark,
// and no no_pull_request on GitHub Actions' suite, a field that listener's Suite does not have --
// waits for a person to approve its workflow run. GitHub answers the suite completed with the
// conclusion action_required, no run and no pull request listed, beside a workflow that needed no
// approval and passed; the pass records both, and the older listener then writes the record again
// and drops no_pull_request. The test asserts that no settlement is published, green or otherwise:
// a green settlement here is CI GitHub has not run, the hazard #6376's changelog names for a
// listener of the release before. It asserts too that the pass one Interval on reads the head
// again, as the release before read every open head at each pass of its 5-minute Interval, and that
// once the person approves and GitHub holds the approved suite's failed run, a pass's read writes
// it and the head, rewritten by the older listener, settles red, naming the failure. The control is
// the pass of #6376, which writes the hold only as no_pull_request, which the older listener drops,
// so the head settles green.
func TestBesideAnOlderListenerAForkHeadWaitingForApprovalNeitherSettlesNorWaits(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	advance := h.clockAt(time.Now())
	h.listHead()
	settlements := h.subscribe()
	h.putOlderListenerRecord(cistore.State{
		Checks: map[string]cistore.Check{
			"lint": {Name: "lint", CheckRunID: 1, Status: "in_progress", ObservedAt: "2026-11-30T05:32:30Z"},
		},
		// The suite has no NoPullRequest: the read of the release before, legion-envoy-v35.68.1,
		// wrote it so.
		Suites: map[string]cistore.Suite{
			"900": {ID: "900", AppID: strconv.Itoa(githubActionsApp), Status: "completed", Conclusion: "action_required", ObservedAt: "2026-11-30T05:32:05Z"},
		},
		LastEventAt: time.Now().UnixMilli(),
	})
	waiting := checkSuite(900, "completed", "action_required", githubActionsApp, "2026-11-30T05:32:05Z")
	waiting["latest_check_runs_count"] = 0
	waiting["pull_requests"] = []any{}
	ran := checkSuite(901, "completed", "success", githubActionsApp, "2026-11-30T05:33:00Z")
	ran["latest_check_runs_count"] = 1
	ran["pull_requests"] = []any{}
	// The workflow that needed no approval finished.
	lint := checkRun(1, "lint", "completed", "success", otherApp, "2026-11-30T05:33:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, lint)
	h.github.setCheckSuites(gitHubRepository, headSHA, waiting, ran)

	h.pass()
	h.rewriteAsTheOlderListener()

	h.noSettlement(settlements, "beside an older listener, while a workflow run waits for a person to approve it")
	if state, _, ok := h.record(); !ok || state.Suites["900"].Conclusion != "action_required" {
		t.Fatalf("the record holds the suites %+v (held %t), want suite 900 waiting for approval", state.Suites, ok)
	}

	advance(Interval)
	h.pass()

	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 2 {
		t.Fatalf("beside an older listener the check runs of the fork head waiting for approval were read %d times in all by the pass one Interval on, want twice: "+
			"the release before, legion-envoy-v35.68.1, read every open head at each pass of its 5-minute Interval", len(asked))
	}

	// The person approves the run; GitHub runs the suite, and its job fails.
	approved := checkSuite(900, "completed", "failure", githubActionsApp, "2026-11-30T06:10:00Z")
	approved["latest_check_runs_count"] = 1
	approved["pull_requests"] = []any{}
	h.github.setCheckRuns(gitHubRepository, headSHA, lint, checkRun(2, "test", "completed", "failure", otherApp, "2026-11-30T06:09:00Z"))
	h.github.setCheckSuites(gitHubRepository, headSHA, approved, ran)
	advance(Interval)
	h.pass()
	h.rewriteAsTheOlderListener()

	settled := h.settlement(settlements, "beside an older listener, after the read that followed the approval")
	if settled.Failed.Count != 1 || len(settled.FailingChecks) != 1 || settled.FailingChecks[0].Name != "test" {
		t.Fatalf("settlement = %+v, want the approved suite's test run failing", settled)
	}
}

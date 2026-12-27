package cireconcile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (h *harness) putOlderListenerRecord(st cistore.State) {
	h.t.Helper()
	h.putRecordAt(gitHubOwner, gitHubName, fakePull{number: 7, sha: headSHA}, st)
}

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
		delete(record, "webhook_at")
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

func TestBesideAnOlderListenerAHeadHeldOnARunIsReadAtEachPass(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.listHead()
	settlements := h.subscribe()
	h.putOlderListenerRecord(cistore.State{
		Checks: map[string]cistore.Check{
			"deploy": {Name: "deploy", CheckRunID: 1, Status: "in_progress", ObservedAt: "2026-11-05T03:01:00Z"},
		},
		Suites:      map[string]cistore.Suite{},
		LastEventAt: h.ciClock.Now().UnixMilli(),
	})
	h.github.setCheckRuns(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))

	h.pass()

	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 1 {
		t.Fatalf("the first pass read the check runs of the head the older listener holds %d times, want once", len(asked))
	}
	h.noSettlement(settlements, "beside an older listener, while the run is unfinished")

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

func TestBesideAnOlderListenerAForkHeadWaitingForApprovalNeitherSettlesNorWaits(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.listHead()
	settlements := h.subscribe()
	h.putOlderListenerRecord(cistore.State{
		Checks: map[string]cistore.Check{
			"lint": {Name: "lint", CheckRunID: 1, Status: "in_progress", ObservedAt: "2026-11-30T05:32:30Z"},
		},
		Suites: map[string]cistore.Suite{
			"900": {ID: "900", AppID: strconv.Itoa(githubActionsApp), Status: "completed", Conclusion: "action_required", ObservedAt: "2026-11-30T05:32:05Z"},
		},
		LastEventAt: h.ciClock.Now().UnixMilli(),
	})
	waiting := checkSuite(900, "completed", "action_required", githubActionsApp, "2026-11-30T05:32:05Z")
	waiting["latest_check_runs_count"] = 0
	waiting["pull_requests"] = []any{}
	ran := checkSuite(901, "completed", "success", githubActionsApp, "2026-11-30T05:33:00Z")
	ran["latest_check_runs_count"] = 1
	ran["pull_requests"] = []any{}
	lint := inActionsSuite(901, checkRun(1, "lint", "completed", "success", githubActionsApp, "2026-11-30T05:33:00Z"))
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

	approved := checkSuite(900, "completed", "failure", githubActionsApp, "2026-11-30T06:10:00Z")
	approved["latest_check_runs_count"] = 1
	approved["pull_requests"] = []any{}
	h.github.setCheckRuns(gitHubRepository, headSHA, lint, checkRun(2, "test", "completed", "failure", githubActionsApp, "2026-11-30T06:09:00Z"))
	h.github.setCheckSuites(gitHubRepository, headSHA, approved, ran)
	advance(Interval)
	h.pass()
	h.rewriteAsTheOlderListener()

	settled := h.settlement(settlements, "beside an older listener, after the read that followed the approval")
	if settled.Failed.Count != 1 || len(settled.FailingChecks) != 1 || settled.FailingChecks[0].Name != "test" {
		t.Fatalf("settlement = %+v, want the approved suite's test run failing", settled)
	}
}

func (h *harness) besideAListenerThatMarksRecords() {
	h.t.Helper()
	marking := head(990)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	run := atHead(gitHubRepository, marking.sha, checkRun(990, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	h.post("check_run", webhookFor("check_run", run, marking.number), "marking-listener")
	h.seedHead(gitHubRepository, marking.number, marking.sha, "open", longAgo)

	h.pass()

	if read := h.ciReadSHA(gitHubRepository, marking.number); read != marking.sha {
		h.t.Fatalf("the head whose record the listener's webhook marked is stamped read at %q, want %q", read, marking.sha)
	}
	if asked := h.github.sincePath(0, runsOf(marking)); len(asked) != 0 {
		h.t.Fatalf("the pass read the check runs of the head whose record the listener's webhook marked %d times, want none", len(asked))
	}
}

func TestBesideAListenerThatMarksRecordsAnUnmarkedHeadWaitsAndNoOpenPullRequestIsListed(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.besideAListenerThatMarksRecords()
	h.listHead()
	h.putOlderListenerRecord(cistore.State{
		Checks: map[string]cistore.Check{
			"deploy": {Name: "deploy", CheckRunID: 1, Status: "in_progress", ObservedAt: "2026-11-05T03:01:00Z"},
		},
		Suites:      map[string]cistore.Suite{},
		LastEventAt: h.ciClock.Now().UnixMilli(),
	})
	h.github.setCheckRuns(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))

	h.pass()

	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 1 {
		t.Fatalf("the first pass read the check runs of the unmarked head %d times, want once", len(asked))
	}

	advance(Interval)
	h.pass()

	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 1 {
		t.Fatalf("beside a listener that marks records the pass one Interval on read the unmarked head: %d reads in all, want the first alone, "+
			"since #6376 reads such a head again only after UnrecordedRetry", len(asked))
	}
	line := h.passLine()
	if line["listener_marks"] != true || number(t, line, "heads_held") != 1 || number(t, line, "heads_unread") != 0 {
		t.Fatalf("the pass line inside the wait is %v, want it beside a listener that marks records, the head held and none taken up", line)
	}

	advance(UnrecordedRetry - Interval)
	h.pass()

	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 2 {
		t.Fatalf("the pass UnrecordedRetry after the read read the unmarked head %d times in all, want twice", len(asked))
	}
	if asked := h.github.sincePath(0, runsOf(head(990))); len(asked) != 0 {
		t.Fatalf("a pass read the check runs of the head whose record the bucket carries on by itself %d times, want none", len(asked))
	}
	for _, request := range h.github.received() {
		if strings.Contains(request.url, "/pulls") {
			t.Fatalf("a pass asked GitHub for %s %s, want no listing of open pull requests", request.method, request.url)
		}
	}
}

func TestAProcessStartedAfterARollbackReadsAgainTheHeadsAnotherProcessStamped(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	settlements := h.subscribe()
	h.post("check_run", webhookBody("check_run", atHead(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))), "restart-1")
	h.pass()
	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		t.Fatalf("beside a listener that marks records the held head is stamped read at %q, want %q", read, headSHA)
	}

	h.rewriteAsTheOlderListener()
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T03:06:00Z"))
	successor := h.replica()
	successor.Pass(h.ctx)

	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 1 {
		t.Fatalf("the first pass of the process started after the rollback read the held head %d times, want once", len(asked))
	}
	if settled := h.settlement(settlements, "after the new process's first pass"); settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want deploy passed", settled)
	}
}

func (h *harness) successorAt(at time.Time) (*Reconciler, func(time.Duration)) {
	h.t.Helper()
	successor := h.replica()
	successor.now = func() time.Time { return at }
	successor.Logger = h.reconciler.Logger
	return successor, func(by time.Duration) { at = at.Add(by) }
}

func TestANewProcessBesideAListenerThatMarkedARecordInTheLastHourClearsNoStamp(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.pass()
	h.post("check_run", webhookBody("check_run", atHead(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))), "restart-marks-1")
	h.listHead()
	h.pass()
	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		t.Fatalf("beside a listener that marks records the held head is stamped read at %q, want %q", read, headSHA)
	}
	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 0 {
		t.Fatalf("the pass read the check runs of the head whose marked record carries it %d times, want none", len(asked))
	}

	successor, _ := h.successorAt(h.ciClock.Now().Add(30 * time.Minute))
	successor.Pass(h.ctx)

	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		t.Fatalf("the new process's first pass, half an hour after a webhook marked a record, left the held head at %q, want it stamped at %q", read, headSHA)
	}
	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 0 {
		t.Fatalf("the new process's first pass read the check runs of the head an event left read %d times, want none", len(asked))
	}
	if line := h.passLine(); line["listener_marks"] != true || number(t, line, "heads_unread") != 0 {
		t.Fatalf("the new process's first pass line is %v, want it beside a listener that marks records and no head taken up", line)
	}
}

func TestANewProcessBesideABucketWhoseNewestMarkIsOlderThanAnHourReadsEachHeldHeadAtEachPass(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	marked := head(990)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	running := atHead(gitHubRepository, marked.sha, unfinished(checkRun(990, "build", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))
	h.post("check_run", webhookFor("check_run", running, marked.number), "restart-old-1")
	h.github.setCheckRuns(gitHubRepository, marked.sha, running)
	h.seedHead(gitHubRepository, marked.number, marked.sha, "open", longAgo)
	marking := h.ciClock.Now()
	h.listHead()
	settlements := h.subscribe()
	h.putOlderListenerRecord(cistore.State{
		Checks: map[string]cistore.Check{
			"deploy": {Name: "deploy", CheckRunID: 1, Status: "in_progress", ObservedAt: "2026-11-05T03:01:00Z"},
		},
		Suites:      map[string]cistore.Suite{},
		LastEventAt: h.ciClock.Now().UnixMilli(),
	})
	h.github.setCheckRuns(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))

	h.pass()
	if read := h.ciReadSHA(gitHubRepository, marked.number); read != marked.sha {
		t.Fatalf("beside a listener that marks records the head whose marked record holds it is stamped read at %q, want %q", read, marked.sha)
	}

	successor, advance := h.successorAt(marking.Add(time.Hour + Interval))
	reads := func() (int, int) {
		return len(h.github.sincePath(0, runsOf(marked))), len(h.github.sincePath(0, checkRunsPath))
	}
	markedBefore, heldBefore := reads()
	successor.Pass(h.ctx)
	markedFirst, heldFirst := reads()
	if markedFirst == markedBefore || heldFirst == heldBefore {
		t.Fatalf("the new process's first pass, an hour and an Interval after the last mark, read the marked head %d and the unmarked one %d times, want each once: "+
			"the release before, legion-envoy-v35.68.1, read every open head at each pass of its 5-minute Interval", markedFirst-markedBefore, heldFirst-heldBefore)
	}
	if line := h.passLine(); line["listener_marks"] != false {
		t.Fatalf("the new process's first pass says listener_marks %v, want false: the bucket's newest mark is more than an hour old", line["listener_marks"])
	}

	advance(Interval)
	successor.Pass(h.ctx)
	if markedNext, heldNext := reads(); markedNext == markedFirst || heldNext == heldFirst {
		t.Fatalf("the new process's pass one Interval on read the marked head %d and the unmarked one %d times, want each again: "+
			"the release before, legion-envoy-v35.68.1, read every open head at each pass of its 5-minute Interval", markedNext-markedFirst, heldNext-heldFirst)
	}
	h.noSettlement(settlements, "while neither held head's run has finished")
}

type marksUnread struct{ Writer }

func (marksUnread) ReadMarks(context.Context, time.Time, time.Time, cistore.MarksCursor) (cistore.Marks, error) {
	return cistore.Marks{}, errors.New("the read of the webhook marks passed its bound")
}

func TestAProcessWhoseReadOfTheMarksFailsReadsEachHeldHeadAtEachPassAndClearsNoStamp(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	stamped := head(990)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.post("check_run", webhookFor("check_run", atHead(gitHubRepository, stamped.sha, unfinished(checkRun(990, "build", "in_progress", "", otherApp, "2026-11-05T03:01:00Z"))), stamped.number), "unread-marks-1")
	h.seedHead(gitHubRepository, stamped.number, stamped.sha, "open", longAgo)
	earlier, _ := h.successorAt(h.ciClock.Now())
	earlier.Pass(h.ctx)
	if read := h.ciReadSHA(gitHubRepository, stamped.number); read != stamped.sha {
		t.Fatalf("beside a listener that marks records the head whose marked record carries it is stamped read at %q, want %q", read, stamped.sha)
	}

	h.listHead()
	settlements := h.subscribe()
	h.putOlderListenerRecord(cistore.State{
		Checks: map[string]cistore.Check{
			"deploy": {Name: "deploy", CheckRunID: 1, Status: "in_progress", ObservedAt: "2026-11-05T03:01:00Z"},
		},
		Suites:      map[string]cistore.Suite{},
		LastEventAt: h.ciClock.Now().UnixMilli(),
	})
	h.github.setCheckRuns(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))
	failingMarks(h.reconciler)
	wantPass := func(why string, passes int) {
		t.Helper()
		if asked := h.github.sincePath(0, checkRunsPath); len(asked) != passes {
			t.Fatalf("%s: the check runs of the held head were read %d times in all, want %d: "+
				"the pass that listed every open pull request read every open head at each pass of its 5-minute Interval", why, len(asked), passes)
		}
		if read := h.ciReadSHA(gitHubRepository, stamped.number); read != stamped.sha {
			t.Fatalf("%s: the head another process stamped is at %q, want it stamped at %q", why, read, stamped.sha)
		}
		if asked := h.github.sincePath(0, runsOf(stamped)); len(asked) != 0 {
			t.Fatalf("%s: the check runs of the stamped head were read %d times, want none: a pass with no read of the marks read a stamped head", why, len(asked))
		}
		if line := h.passLine(); line["listener_marks"] != false || line["marks_read"] != false {
			t.Fatalf("%s: the pass line is %v, want listener_marks false and marks_read false", why, line)
		}
		if warned := len(h.lines("ci reconcile did not read the webhook marks of the CI bucket")); warned != passes {
			t.Fatalf("%s: %d lines named the failed read of the marks, want one for each of the %d passes", why, warned, passes)
		}
	}

	h.pass()
	wantPass("the first pass", 1)
	advance(Interval)
	h.pass()
	wantPass("the pass one Interval on", 2)
	h.noSettlement(settlements, "while the held head's run has not finished")

	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T03:06:00Z"))
	advance(Interval)
	h.pass()
	wantPass("the pass after the run ended", 3)
	if settled := h.settlement(settlements, "after the pass that found the run ended"); settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want deploy passed", settled)
	}
}

func TestAfterALeaseMoveThePassReadsTheHeadsAnotherProcessStampedBesideAMarkingListener(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	start := h.ciClock.Now()
	advance := h.clockAt(start)
	h.pass()
	if line := h.passLine(); line["listener_marks"] != false || line["marks_read"] != true {
		t.Fatalf("process B's first pass line is %v, want it beside a listener that writes no mark, with its read of the marks", line)
	}

	h.listHead()
	settlements := h.subscribe()
	h.post("check_run", webhookBody("check_run", atHead(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))), "lease-1")
	marked := h.ciClock.Now()
	a, _ := h.successorAt(start.Add(Interval))
	a.Pass(h.ctx)
	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		t.Fatalf("beside a listener that marks records process A left the held head at %q, want it stamped at %q", read, headSHA)
	}
	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 0 {
		t.Fatalf("process A read the check runs of the head whose marked record carries it %d times, want none", len(asked))
	}

	h.rewriteAsTheOlderListener()
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T03:06:00Z"))
	h.noSettlement(settlements, "beside the rolled-back listener, while the run's end is not in the record")

	advance(marked.Sub(start) + time.Hour + Interval)
	h.pass()
	if line := h.passLine(); line["listener_marks"] != false || line["marks_read"] != true {
		t.Fatalf("process B's pass an hour and an Interval after the mark says %v, want it beside the older listener, with its read of the marks", line)
	}
	if asked := h.github.sincePath(0, checkRunsPath); len(asked) == 0 {
		t.Fatal("process B's pass an hour and an Interval after the mark read no check run of the head process A stamped: " +
			"the server reads again each head stamped beside the listener that marked records")
	}
	if settled := h.settlement(settlements, "after process B's pass that found the run ended"); settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want deploy passed", settled)
	}
}

func TestAStaleMarkThatComesBackOnDispatchsOwnWriteKeepsTheOlderListenersRound(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	h.post("check_run", webhookBody("check_run", atHead(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))), "stale-clear-1")
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T03:06:00Z"))

	process, advance := h.successorAt(h.ciClock.Now().Add(2 * time.Hour))
	process.Pass(h.ctx)
	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 1 {
		t.Fatalf("the first pass, which reads the bucket whole, read the held head's check runs %d times, want once", len(asked))
	}
	if record := h.stateAt(gitHubRepository, 7, headSHA); record == nil || !record.Webhook || record.Checks["deploy"].Status != "completed" {
		t.Fatalf("after the first pass the held head's record is %+v, want it still marked and holding the run's end", record)
	}
	for i := range 2 {
		advance(Interval)
		process.Pass(h.ctx)
		if line := h.passLine(); line["listener_marks"] != false || line["marks_read"] != true {
			t.Fatalf("pass %d after the first says %v, want it beside a listener that writes no mark, with its read of the marks", i+1, line)
		}
		if asked := h.github.sincePath(0, checkRunsPath); len(asked) != i+2 {
			t.Fatalf("pass %d after the first left the held head's check runs read %d times in all, want %d: a mark more than an hour old that Dispatch's own write brought back stopped the older listener's round",
				i+1, len(asked), i+2)
		}
	}
}

func failingMarks(reconciler *Reconciler) {
	open := reconciler.Open
	reconciler.Open = func() (Writer, error) {
		writer, err := open()
		if err != nil {
			return nil, err
		}
		return marksUnread{writer}, nil
	}
}

func TestAProcessBackFromALeaseGapWhoseReadOfTheMarksFailsClearsNoStamp(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	stamped := head(990)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.post("check_run", webhookFor("check_run", atHead(gitHubRepository, stamped.sha, unfinished(checkRun(990, "build", "in_progress", "", otherApp, "2026-11-05T03:01:00Z"))), stamped.number), "gap-failed-1")
	h.seedHead(gitHubRepository, stamped.number, stamped.sha, "open", longAgo)
	p, advance := h.successorAt(h.ciClock.Now())
	p.Pass(h.ctx)
	if read := h.ciReadSHA(gitHubRepository, stamped.number); read != stamped.sha {
		t.Fatalf("beside a listener that marks records P left the head whose marked record carries it at %q, want it stamped at %q", read, stamped.sha)
	}

	h.listHead()
	h.putOlderListenerRecord(cistore.State{
		Checks: map[string]cistore.Check{
			"deploy": {Name: "deploy", CheckRunID: 1, Status: "in_progress", ObservedAt: "2026-11-05T03:01:00Z"},
		},
		Suites:      map[string]cistore.Suite{},
		LastEventAt: h.ciClock.Now().UnixMilli(),
	})
	h.github.setCheckRuns(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))
	failingMarks(p)

	advance(time.Hour + 2*Interval)
	for pass := 1; pass <= 2; pass++ {
		p.Pass(h.ctx)
		if asked := h.github.sincePath(0, checkRunsPath); len(asked) != pass {
			t.Fatalf("P's pass %d after the gap read the held head's check runs %d times in all, want %d: "+
				"the pass that listed every open pull request read every open head at each pass of its 5-minute Interval", pass, len(asked), pass)
		}
		if read := h.ciReadSHA(gitHubRepository, stamped.number); read != stamped.sha {
			t.Fatalf("P's pass %d after the gap left the stamped head at %q, want it stamped at %q", pass, read, stamped.sha)
		}
		if asked := h.github.sincePath(0, runsOf(stamped)); len(asked) != 0 {
			t.Fatalf("P's pass %d after the gap read the stamped head's check runs %d times, want none: a process that served no period of the last hour read a stamped head", pass, len(asked))
		}
		if line := h.passLine(); line["listener_marks"] != false || line["marks_read"] != false {
			t.Fatalf("P's pass %d after the gap says %v, want listener_marks false and marks_read false", pass, line)
		}
		advance(Interval)
	}
}

func TestAProcessWhoseReadsOfTheMarksFailForAnHourLeavesTheMarkingMode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		unavailable time.Duration
	}{
		{name: "failed mark reads"},
		{name: "one unavailable writer", unavailable: 30 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			p, advance := h.stampedThenEveryReadOfTheMarksFails("failed-mark-reads")
			bindFailures := 0

			for elapsed := Interval; elapsed < time.Hour; elapsed += Interval {
				advance(Interval)
				if elapsed == tc.unavailable {
					open := p.Open
					p.Open = func() (Writer, error) {
						bindFailures++
						return nil, errors.New("NATS is not connected")
					}
					p.Pass(h.ctx)
					p.Open = open
				} else {
					p.Pass(h.ctx)
				}
			}
			if tc.unavailable != 0 && bindFailures != 1 {
				t.Fatalf("the unavailable writer refused %d binds, want one", bindFailures)
			}
			if reads := h.github.sincePath(0, checkRunsPath); len(reads) != 0 {
				t.Fatalf("before one hour elapsed GitHub served %d requests for the stamped head, want none", len(reads))
			}

			advance(Interval)
			p.Pass(h.ctx)
			if reads := h.github.sincePath(0, checkRunsPath); len(reads) != 1 {
				t.Fatalf("at one hour GitHub served %d requests for the stamped head, want one", len(reads))
			}
		})
	}
}

func (h *harness) stampedThenEveryReadOfTheMarksFails(delivery string) (*Reconciler, func(time.Duration)) {
	h.t.Helper()
	h.listHead()
	h.post("check_run", webhookBody("check_run", atHead(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))), delivery)
	p, advance := h.successorAt(h.ciClock.Now())
	p.Pass(h.ctx)
	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		h.t.Fatalf("beside a listener that marks records P left the held head at %q, want it stamped at %q", read, headSHA)
	}
	failingMarks(p)
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T03:06:00Z"))
	return p, advance
}

func (h *harness) stampedByAnotherProcessThenRolledBack(delivery string) (advance func(time.Duration), settlements *nats.Subscription) {
	h.t.Helper()
	start := h.ciClock.Now()
	advance = h.clockAt(start)
	h.pass()

	h.listHead()
	settlements = h.subscribe()
	h.post("check_run", webhookBody("check_run", atHead(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))), delivery)
	b, _ := h.successorAt(start.Add(Interval))
	b.Pass(h.ctx)
	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		h.t.Fatalf("beside a listener that marks records process B left the held head at %q, want it stamped at %q", read, headSHA)
	}

	h.rewriteAsTheOlderListener()
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T03:06:00Z"))
	h.noSettlement(settlements, "beside the rolled-back listener, while the run's end is not in the record")
	return advance, settlements
}

func TestAfterALeaseMoveUnderAnHourThePassReadsAgainAHeadStampedBesideMarksTheOlderListenerOverwrote(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance, settlements := h.stampedByAnotherProcessThenRolledBack("short-move-1")

	advance(2 * Interval)
	h.pass()
	if line := h.passLine(); line["listener_marks"] != false || line["marks_read"] != true {
		t.Fatalf("process A's pass after the move says %v, want it beside the older listener, with its read of the marks", line)
	}
	if asked := h.github.sincePath(0, checkRunsPath); len(asked) == 0 {
		t.Fatal("process A's pass after a move of the lease under an hour read no check run of the head process B stamped beside a listener that marks records, " +
			"whose record the older listener wrote again without the mark: the server reads again each head stamped beside the listener that marked records")
	}
	if settled := h.settlement(settlements, "after process A's pass that found the run ended"); settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want deploy passed", settled)
	}
}

func TestAfterALeaseMoveAndAFailedReadOfTheMarksThePassReadsAgainAHeadStampedBesideMarks(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance, settlements := h.stampedByAnotherProcessThenRolledBack("move-failed-1")

	open := h.reconciler.Open
	failingMarks(h.reconciler)
	advance(2 * Interval)
	h.pass()
	if line := h.passLine(); line["listener_marks"] != false || line["marks_read"] != false {
		t.Fatalf("process A's pass after the move says %v, want it beside the older listener, with a failed read of the marks", line)
	}
	if asked := h.github.sincePath(0, checkRunsPath); len(asked) == 0 {
		t.Fatal("process A's pass after a move of the lease, whose read of the marks failed, read no check run of the head process B stamped beside a listener " +
			"that marks records: a failed read of a process that knows the last hour keeps the older listener's round")
	}
	h.reconciler.Open = open

	advance(Interval)
	h.pass()
	if line := h.passLine(); line["listener_marks"] != false || line["marks_read"] != true {
		t.Fatalf("process A's pass after its failed read says %v, want it beside the older listener, with its read of the marks", line)
	}
	if asked := h.github.sincePath(0, checkRunsPath); len(asked) == 0 {
		t.Fatal("process A's pass after a move of the lease and a failed read of the marks read no check run of the head process B stamped beside a listener " +
			"that marks records, whose record the older listener wrote again without the mark: the server reads again each head stamped beside the listener that marked records")
	}
	if settled := h.settlement(settlements, "after process A's pass that found the run ended"); settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want deploy passed", settled)
	}
}

func TestBesideAnOlderListenerAGivenUpHeadIsNotReadAgainInTheRound(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	gaveUp, waiting := head(71), head(72)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.seedHead(gitHubRepository, gaveUp.number, gaveUp.sha, "open", longAgo)
	h.seedHead(gitHubRepository, waiting.number, waiting.sha, "open", longAgo.Add(time.Hour))
	h.github.answerStatus(runsOf(gaveUp), http.StatusNotFound)
	h.github.setCheckRuns(gitHubRepository, waiting.sha, atHead(gitHubRepository, waiting.sha, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
	firstRead := func(from int) string {
		t.Helper()
		for _, request := range h.github.received()[from:] {
			switch path, _, _ := strings.Cut(request.url, "?"); path {
			case runsOf(gaveUp):
				return "the given-up head"
			case runsOf(waiting):
				return "the head whose record carries nothing"
			}
		}
		return "no head"
	}

	from := h.github.count()
	h.pass()
	if first := firstRead(from); first != "the head whose record carries nothing" {
		t.Fatalf("the first pass read %s first, want the head whose event is the newer", first)
	}
	if line := h.passLine(); line["listener_marks"] != false || number(t, line, "heads_given_up") != 1 {
		t.Fatalf("the first pass line is %v, want it beside the older listener and one head given up", line)
	}
	if read := h.ciReadSHA(gitHubRepository, gaveUp.number); read != gaveUp.sha {
		t.Fatalf("the head GitHub answered 404 for is at %q, want it stamped at %q", read, gaveUp.sha)
	}

	advance(Interval)
	from = h.github.count()
	h.pass()
	if asked := h.github.sincePath(from, runsOf(waiting)); len(asked) != 1 {
		t.Fatalf("the pass one Interval on read the head whose record carries nothing %d times, want once: the round reads it again", len(asked))
	}
	if asked := h.github.sincePath(from, runsOf(gaveUp)); len(asked) != 0 {
		t.Fatalf("the pass one Interval on read the given-up head %d times, want none: no pass reads it again at that commit", len(asked))
	}
	if line := h.passLine(); number(t, line, "heads_unread") != 1 || number(t, line, "heads_given_up") != 0 {
		t.Fatalf("the pass one Interval on is %v, want the one head it has not given up taken up and none given up", line)
	}
}

func (h *harness) retainIncompleteRunCensus(runs ...object) (cistore.State, uint64) {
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
	requireIncompleteRunCensus(h.t, cistore.SummaryOf(state))
	return state, revision
}

func requireIncompleteRunCensus(t *testing.T, summary cistore.Summary) {
	t.Helper()
	if len(summary.CheckRunDetails) == 0 || !reflect.DeepEqual(summary.RunCounts, &cistore.RunCounts{Unresolved: len(summary.CheckRunDetails)}) ||
		!slices.ContainsFunc(summary.CheckRunDetails, func(run cistore.CheckRunDetail) bool { return run.ID == 102 && run.Conclusion == "success" }) {
		t.Fatalf("the incomplete census does not report its surviving runs as unresolved alone: %+v", summary)
	}
}

func requireRecoveredRunCensus(t *testing.T, h *harness, before cistore.State, previous uint64) cistore.State {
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

func requireMixedRunCensus(t *testing.T, summary cistore.Summary) {
	t.Helper()
	if !reflect.DeepEqual(summary.RunCounts, &cistore.RunCounts{Passed: 1, Failed: 1}) ||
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

func TestAPassRecoversAMarkedIncompleteRunCensus(t *testing.T) {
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

	h.pass()

	recovered := requireRecoveredRunCensus(t, h, before, revision)
	if !recovered.Webhook || recovered.Checks["test"].CheckRunID != 102 ||
		len(recovered.Runs["test"]) != 1 || recovered.Runs["test"][0].CheckRunID != 101 {
		t.Fatalf("the ordinary pass did not restore the retained same-name failure: %+v", recovered)
	}
	requireMixedRunCensus(t, cistore.SummaryOf(recovered))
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

func TestAStampedHeadRecoversRunCensusLossThroughTheListenersReadRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		emitted bool
		alias   bool
	}{
		{name: "before_first_settlement"},
		{name: "after_emitted_settlement", emitted: true},
		{name: "unmarked_incomplete_alias_after_emitted_settlement", emitted: true, alias: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.listHead()
			settlements, err := h.bus.Conn.SubscribeSync("notifications.github.*.*.pr." + pullNumber + ".checks")
			if err != nil {
				t.Fatalf("subscribe to settlements under both repository spellings: %v", err)
			}
			t.Cleanup(func() { _ = settlements.Unsubscribe() })
			failed := checkRun(101, "test", "completed", "failure", otherApp, "2026-11-05T02:58:00Z")
			passed := checkRun(102, "test", "completed", "success", otherApp+1, "2026-11-05T02:59:00Z")
			h.post("check_run", webhookBody("check_run", failed), "complete-failed")
			h.post("check_run", webhookBody("check_run", passed), "complete-passed")
			h.github.setCheckRuns(gitHubRepository, headSHA, failed, passed)
			from := h.github.count()
			h.pass()
			if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
				t.Fatalf("the ordinary pass stamped %q, want the complete webhook head %q", read, headSHA)
			}
			var headVersion, readVersion int64
			if err := h.pool.QueryRow(h.ctx, `select ci_head_version, ci_read_version from pull_request_heads
				where repo = $1 and number = 7`, gitHubRepository).Scan(&headVersion, &readVersion); err != nil ||
				headVersion <= 0 || headVersion != readVersion {
				t.Fatalf("the ordinary pass did not stamp the current head version: head %d, read %d, %v", headVersion, readVersion, err)
			}
			if asked := h.github.sincePath(from, checkRunsPath); len(asked) != 0 {
				t.Fatalf("the complete marked head was read %d times before being stamped, want none", len(asked))
			}
			complete, revision, ok := h.record()
			if row.emitted {
				requireMixedRunCensus(t, h.settlement(settlements, "before the earlier writer removes the census"))
				complete, revision = h.settledRecord()
				ok = true
			}
			if !ok || !complete.RunsWhole || !complete.Webhook || complete.SettledEmitted != row.emitted ||
				complete.Claim != nil || complete.EmittedCount != 0 && !row.emitted {
				t.Fatalf("the pre-rewrite head has the wrong census/publication state: %+v, found %t", complete, ok)
			}
			requireMixedRunCensus(t, cistore.SummaryOf(complete))
			targetRepository, targetOwner, targetName := gitHubRepository, gitHubOwner, gitHubName
			before := complete
			if row.alias {
				targetRepository, targetOwner, targetName = rowRepository, rowOwner, rowName
				before.Owner, before.Repo = rowOwner, rowName
				before.Webhook, before.WebhookAt = false, 0
			}
			raw, err := json.Marshal(before)
			if err != nil {
				t.Fatalf("encode the record before the earlier-writer rewrite: %v", err)
			}
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.UseNumber()
			var wire map[string]any
			if err := decoder.Decode(&wire); err != nil {
				t.Fatalf("decode the record before the earlier-writer rewrite: %v", err)
			}
			for _, field := range []string{"runs", "runs_whole", "suite_facts"} {
				delete(wire, field)
			}
			for _, check := range wire["checks"].(map[string]any) {
				for _, field := range []string{"suite_id", "started_at", "completed_at"} {
					delete(check.(map[string]any), field)
				}
			}
			raw, err = json.Marshal(wire)
			if err != nil {
				t.Fatalf("encode the earlier writer's record: %v", err)
			}
			key := cistore.Key(targetOwner, targetName, pullNumber, headSHA)
			if row.alias {
				revision, err = h.ci.Put(key, raw)
			} else {
				revision, err = h.ci.Update(key, raw, revision)
			}
			if err != nil {
				t.Fatalf("rewrite the already-stamped head without its run census: %v", err)
			}
			incomplete, storedRevision := h.recordAt(targetRepository, 7, headSHA)
			if incomplete == nil || storedRevision != revision || incomplete.RunsWhole ||
				incomplete.SettledEmitted != row.emitted || incomplete.Webhook == row.alias ||
				incomplete.Generation != complete.Generation || incomplete.LastEventAt != complete.LastEventAt {
				t.Fatalf("the earlier writer did not retain the intended incomplete record: %+v at %d, want revision %d", incomplete, storedRevision, revision)
			}
			before = *incomplete
			requireIncompleteRunCensus(t, cistore.SummaryOf(before))
			emitted := before.EmittedCount
			if !row.emitted {
				partial := h.settlement(settlements, "after census loss on the unsettled stamped head")
				requireIncompleteRunCensus(t, partial)
				if partial.Generation != before.Generation || partial.Snapshot != before.Hash() {
					t.Fatalf("the incomplete settlement names another record version: %+v, record %+v", partial, before)
				}
				emitted++
				testwait.Until(t, "the incomplete settlement marked on its record", func() (cistore.State, bool) {
					state, at := h.recordAt(targetRepository, 7, headSHA)
					revision = at
					return *state, state.SettledEmitted && state.Claim == nil
				})
			}
			h.noSettlementAt(settlements, "after census loss on the stamped head", targetOwner, targetName, pullNumber)
			if row.alias {
				partial := h.settlement(settlements, "of the complete marked record beside its incomplete unmarked alias")
				requireIncompleteRunCensus(t, partial)
				if partial.Repo != gitHubRepository {
					t.Fatalf("the settlement beside the incomplete alias is of %s, want %s", partial.Repo, gitHubRepository)
				}
				h.noSettlement(settlements, "once the complete marked record settled as incomplete")
			}
			from = h.github.count()
			h.pass()
			for _, path := range []string{checkRunsPath, checkSuitesPath} {
				if asked := h.github.sincePath(from, path); len(asked) != 0 {
					t.Fatalf("the ordinary pass reread the already-stamped head at %s %d times", path, len(asked))
				}
			}
			var retainedVersion int64
			if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
				t.Fatalf("census loss cleared the ordinary pass's stamp: %q", read)
			}
			if err := h.pool.QueryRow(h.ctx, `select ci_read_version from pull_request_heads
				where repo = $1 and number = 7`, gitHubRepository).Scan(&retainedVersion); err != nil || retainedVersion != readVersion {
				t.Fatalf("census loss changed the stamped version from %d to %d: %v", readVersion, retainedVersion, err)
			}
			bound := time.UnixMilli(before.LastEventAt).Add(10 * time.Minute)
			if row.alias {
				bound = time.UnixMilli(h.stateAt(gitHubRepository, 7, headSHA).LastEventAt).Add(10 * time.Minute)
			}
			h.advanceSummaryTo(bound.Add(-time.Millisecond))
			if reads := h.readRequests(); len(reads) != 0 {
				t.Fatalf("the incomplete census asked for a read before the existing ten-minute hold: %+v", reads)
			}
			h.advanceSummaryTo(bound.Add(listenerTick))
			reads := h.readRequests()
			if len(reads) != 1 || reads[0].Head != ciHeadOf(fakePull{number: 7, sha: headSHA}) {
				t.Fatalf("the listener generated no unique canonical read request for the stamped incomplete head: %+v; emitted=%t, unmarked_alias=%t",
					reads, row.emitted, row.alias)
			}
			if err := h.queuedSettlementError(settlements, "while the census is incomplete at its held-read bound"); err != nil {
				t.Fatal(err)
			}
			from = h.github.count()
			h.verifyPass()
			recovered, after := h.recordAt(targetRepository, 7, headSHA)
			if recovered == nil || !recovered.RunsWhole || after <= revision ||
				recovered.Generation <= before.Generation || recovered.SettledEmitted ||
				recovered.LastEventAt <= before.LastEventAt || recovered.LastEventAt != h.ciClock.Now().UnixMilli() {
				t.Fatalf("the generated read's real answer did not recover and rearm the census: before %+v at %d, after %+v at %d",
					before, revision, recovered, after)
			}
			requireMixedRunCensus(t, cistore.SummaryOf(*recovered))
			if left := h.readRequests(); len(left) != 0 {
				t.Fatalf("the recovered head still owes a read request: %+v", left)
			}
			for _, path := range []string{checkRunsPath, checkSuitesPath} {
				if asked := h.github.sincePath(from, path); len(asked) != 1 {
					t.Fatalf("the generated read's answer read %s %d times, want once", path, len(asked))
				}
			}
			canonical := h.stateAt(gitHubRepository, 7, headSHA)
			if canonical == nil || !canonical.RunsWhole ||
				!cistore.MergeStates(*canonical, *recovered).RunsWhole {
				t.Fatalf("the read answer left the effective folded census incomplete: canonical %+v, recovered %+v", canonical, recovered)
			}
			h.advanceSummaryTo(time.UnixMilli(recovered.LastEventAt).Add(listenerDebounce - time.Millisecond))
			if err := h.queuedSettlementError(settlements, "before the recovered census's new quiet period"); err != nil {
				t.Fatal(err)
			}
			settled := h.settlement(settlements, "after the generated read restored the stamped head's complete census")
			if row.alias {
				other := h.settlement(settlements, "of the head's other record once its alias is complete")
				if settled.Repo != targetRepository {
					settled, other = other, settled
				}
				requireMixedRunCensus(t, other)
			}
			requireMixedRunCensus(t, settled)
			if settled.Generation != recovered.Generation || settled.Snapshot != recovered.Hash() {
				t.Fatalf("the emitted settlement names another recovered version: %+v, record %+v", settled, recovered)
			}
			published, _ := h.settledRecordAt(targetRepository, 7, headSHA)
			if published.EmittedCount != emitted+1 {
				t.Fatalf("recovery published %d total settlements, want exactly one after %d", published.EmittedCount, emitted)
			}
			from = h.github.count()
			h.post("check_run", webhookBody("check_run", failed), "unchanged-failed")
			h.post("check_run", webhookBody("check_run", passed), "unchanged-passed")
			h.pass()
			h.advanceSummaryTo(bound.Add(20*time.Minute + listenerTick))
			h.verifyPass()
			h.noSettlementAt(settlements, "after unchanged complete redelivery and the next old read-backoff boundary", targetOwner, targetName, pullNumber)
			h.noSettlement(settlements, "after unchanged complete facts at the canonical head")
			if left := h.readRequests(); len(left) != 0 {
				t.Fatalf("complete recovery kept requesting reads: %+v", left)
			}
			for _, path := range []string{checkRunsPath, checkSuitesPath} {
				if asked := h.github.sincePath(from, path); len(asked) != 0 {
					t.Fatalf("unchanged complete facts reread %s %d times", path, len(asked))
				}
			}
			unchanged, _ := h.recordAt(targetRepository, 7, headSHA)
			if unchanged == nil || unchanged.Generation != published.Generation ||
				unchanged.LastEventAt != published.LastEventAt || unchanged.EmittedCount != published.EmittedCount ||
				!unchanged.SettledEmitted || unchanged.Hash() != published.Hash() {
				t.Fatalf("unchanged complete facts rearmed the recovered head: published %+v, afterward %+v", published, unchanged)
			}
		})
	}
}

func TestAPassRecoversCompletenessFromAnEmptyRunListing(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	settlements := h.subscribe()
	before, revision := h.retainIncompleteRunCensus(
		checkRun(102, "test", "completed", "success", otherApp, "2026-11-05T02:59:00Z"))
	h.noSettlement(settlements, "before the empty whole-head listing")

	h.pass()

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
	if !reflect.DeepEqual(settled.RunCounts, &cistore.RunCounts{Passed: 1}) ||
		len(settled.CheckRunDetails) != 1 || settled.CheckRunDetails[0].ID != 102 ||
		settled.Generation != recovered.Generation || settled.Snapshot != before.Hash() {
		t.Fatalf("the empty listing did not publish the retained run as known at its new generation: %+v", settled)
	}
}

func TestAPassLeavesAnIncompleteRunCensusOnAnUnfinishedListing(t *testing.T) {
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

			h.pass()

			if asked := h.github.sincePath(from, checkRunsPath); len(asked) == 0 {
				t.Fatal("the ordinary pass did not attempt the incomplete listing")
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
			requireMixedRunCensus(t, cistore.SummaryOf(recovered))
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
	if !ok || held.Suites["900"].LatestRuns != 0 || held.Suites["900"].NoRuns || len(held.SuiteFacts["900"].Attempts) != 1 {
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
	if !reflect.DeepEqual(settled.RunCounts, &cistore.RunCounts{Failed: 1}) || len(settled.CheckRunDetails) != 1 || settled.CheckRunDetails[0].ID != 1 {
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

func TestAPassReadsAnIncompleteRunCensusBesideACompleteAlias(t *testing.T) {
	t.Parallel()
	for _, incompleteRepository := range []string{gitHubRepository, rowRepository} {
		t.Run(incompleteRepository, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.listHead()
			settlements, err := h.bus.Conn.SubscribeSync("notifications.github.*.*.pr." + pullNumber + ".checks")
			if err != nil {
				t.Fatalf("subscribe to settlements under both repository spellings: %v", err)
			}
			t.Cleanup(func() { _ = settlements.Unsubscribe() })
			passed := checkRun(102, "test", "completed", "success", otherApp, "2026-11-05T02:59:00Z")
			before, _ := h.retainIncompleteRunCensus(passed)
			alias := before
			alias.RunsWhole = true
			if incompleteRepository == gitHubRepository {
				h.putRecordAt(rowOwner, rowName, fakePull{number: 7, sha: headSHA}, alias)
			} else {
				h.putOlderListenerRecord(alias)
				h.putRecordAt(rowOwner, rowName, fakePull{number: 7, sha: headSHA}, before)
			}
			incomplete, revision := h.recordAt(incompleteRepository, 7, headSHA)
			h.github.setCheckRuns(gitHubRepository, headSHA, passed)
			requireIncompleteRunCensus(t, h.settlement(settlements, "of the complete record beside its incomplete one"))
			h.noSettlement(settlements, "before the incomplete alias is recovered")
			h.noSettlementAt(settlements, "before the incomplete alias is recovered", rowOwner, rowName, pullNumber)
			from := h.github.count()

			h.pass()

			recovered, after := h.recordAt(incompleteRepository, 7, headSHA)
			if recovered == nil || !recovered.RunsWhole || after <= revision ||
				recovered.Generation <= incomplete.Generation || recovered.SettledEmitted ||
				recovered.SettledHash != incomplete.SettledHash || recovered.Hash() != incomplete.Hash() ||
				recovered.LastEventAt != h.ciClock.Now().UnixMilli() {
				t.Fatalf("the ordinary pass did not recover the incomplete spelling %s: before %+v at %d, after %+v at %d",
					incompleteRepository, incomplete, revision, recovered, after)
			}
			for _, path := range []string{checkRunsPath, checkSuitesPath} {
				if asked := h.github.sincePath(from, path); len(asked) != 1 {
					t.Fatalf("a complete alias hid the incomplete member or added a read: %s read %d times", path, len(asked))
				}
			}
			folded := cistore.MergeStates(*h.stateAt(rowRepository, 7, headSHA), *h.stateAt(gitHubRepository, 7, headSHA))
			if !folded.RunsWhole || !reflect.DeepEqual(cistore.SummaryOf(folded).RunCounts, &cistore.RunCounts{Passed: 1}) {
				t.Fatalf("recovery did not make the effective alias census complete: %+v", folded)
			}
			settled := h.settlement(settlements, "after recovery beside the complete alias")
			if !reflect.DeepEqual(settled.RunCounts, &cistore.RunCounts{Passed: 1}) ||
				len(settled.CheckRunDetails) != 1 || settled.CheckRunDetails[0].ID != 102 {
				t.Fatalf("recovery beside the complete alias did not publish the retained run: %+v", settled)
			}
		})
	}
}

func TestAPassLeavesAnIncompleteRunCensusWhenItsWriteIsRefused(t *testing.T) {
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

	h.pass()

	state, after, ok := h.record()
	if !ok || state.RunsWhole || after != revision || !reflect.DeepEqual(state, before) {
		t.Fatalf("a refused recovery or its later suite write changed the incomplete record: before %+v at %d, after %+v at %d",
			before, revision, state, after)
	}
	h.noSettlement(settlements, "after the refused census recovery")
}

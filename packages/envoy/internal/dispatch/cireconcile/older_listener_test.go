package cireconcile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
)

func (h *harness) putOlderListenerRecord(st cirecord.State) {
	h.t.Helper()
	h.putRecordAt(gitHubOwner, gitHubName, fakePull{number: 7, sha: headSHA}, st)
}

func (h *harness) rewriteAsTheOlderListener() {
	h.t.Helper()
	kv, err := h.bus.JS().KeyValue(cievidence.BucketName)
	if err != nil {
		h.t.Fatalf("open the CI bucket: %v", err)
	}
	key := cirecord.Key(gitHubOwner, gitHubName, pullNumber, headSHA)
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
		if err != nil && !envoybustest.IsCASConflict(err) {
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
	h.putOlderListenerRecord(cirecord.State{
		Checks: map[string]cirecord.Check{
			"deploy": {Name: "deploy", CheckRunID: 1, Status: "in_progress", ObservedAt: "2026-11-05T03:01:00Z"},
		},
		Suites:      map[string]cirecord.Suite{},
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
	h.putOlderListenerRecord(cirecord.State{
		Checks: map[string]cirecord.Check{
			"lint": {Name: "lint", CheckRunID: 1, Status: "in_progress", ObservedAt: "2026-11-30T05:32:30Z"},
		},
		Suites: map[string]cirecord.Suite{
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
	h.putOlderListenerRecord(cirecord.State{
		Checks: map[string]cirecord.Check{
			"deploy": {Name: "deploy", CheckRunID: 1, Status: "in_progress", ObservedAt: "2026-11-05T03:01:00Z"},
		},
		Suites:      map[string]cirecord.Suite{},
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
	h.putOlderListenerRecord(cirecord.State{
		Checks: map[string]cirecord.Check{
			"deploy": {Name: "deploy", CheckRunID: 1, Status: "in_progress", ObservedAt: "2026-11-05T03:01:00Z"},
		},
		Suites:      map[string]cirecord.Suite{},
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

func (marksUnread) ReadMarks(context.Context, time.Time, time.Time, cirecord.MarksCursor) (cirecord.Marks, error) {
	return cirecord.Marks{}, errors.New("the read of the webhook marks passed its bound")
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
	h.putOlderListenerRecord(cirecord.State{
		Checks: map[string]cirecord.Check{
			"deploy": {Name: "deploy", CheckRunID: 1, Status: "in_progress", ObservedAt: "2026-11-05T03:01:00Z"},
		},
		Suites:      map[string]cirecord.Suite{},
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
	partly := func(once bool) func(*Reconciler) {
		return func(p *Reconciler) {
			open, reads := p.Open, new([]cirecord.MarksCursor)
			p.Open = func() (Writer, error) {
				writer, err := open()
				return marksPartlyUnread{writer, reads, once}, err
			}
		}
	}
	for _, read := range []struct {
		name      string
		setup     func(*Reconciler)
		thenReads bool
	}{
		{"no record read", failingMarks, false},
		{"one record not read", partly(false), false},
		{"one record not read by the first pass", partly(true), true},
	} {
		t.Run(read.name, func(t *testing.T) {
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
			h.putOlderListenerRecord(cirecord.State{
				Checks: map[string]cirecord.Check{
					"deploy": {Name: "deploy", CheckRunID: 1, Status: "in_progress", ObservedAt: "2026-11-05T03:01:00Z"},
				},
				Suites:      map[string]cirecord.Suite{},
				LastEventAt: h.ciClock.Now().UnixMilli(),
			})
			h.github.setCheckRuns(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))
			read.setup(p)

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
				marksRead := read.thenReads && pass == 2
				if line := h.passLine(); line["listener_marks"] != false || line["marks_read"] != marksRead {
					t.Fatalf("P's pass %d after the gap says %v, want listener_marks false and marks_read %t", pass, line, marksRead)
				}
				advance(Interval)
			}
		})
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

type marksPartlyUnread struct {
	Writer
	reads *[]cirecord.MarksCursor
	once  bool
}

func (w marksPartlyUnread) ReadMarks(ctx context.Context, now, since time.Time, cursor cirecord.MarksCursor) (cirecord.Marks, error) {
	marks, err := w.Writer.ReadMarks(ctx, now, since, cursor)
	if err != nil {
		return marks, err
	}
	first := len(*w.reads) == 0
	*w.reads = append(*w.reads, cursor, marks.Cursor)
	if w.once && !first {
		return marks, nil
	}
	return marks, fmt.Errorf("one record's mark: %w", envoybustest.ErrUnreadableSubject)
}

// TestAPassGoesOnWithTheMarksItReadsBesideARecordTheLeaderCannotRead: one record whose block the stream's
// leader cannot open costs the pass that record's mark alone, and a WARN.
func TestAPassGoesOnWithTheMarksItReadsBesideARecordTheLeaderCannotRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	marked := head(991)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.post("check_run", webhookFor("check_run", atHead(gitHubRepository, marked.sha, unfinished(checkRun(991, "build", "in_progress", "", otherApp, "2026-11-05T03:01:00Z"))), marked.number), "partly-unread-marks-1")
	var cursors []cirecord.MarksCursor
	open := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		writer, err := open()
		return marksPartlyUnread{writer, &cursors, false}, err
	}
	for pass := 1; pass <= 2; pass++ {
		h.pass()
		if line := h.passLine(); line["listener_marks"] != true || line["marks_read"] != false {
			t.Fatalf("pass %d says %v, want it beside the listener whose mark it read, with marks_read false", pass, line)
		}
		if warned := len(h.lines("ci reconcile did not read the webhook marks of the CI bucket")); warned != pass {
			t.Fatalf("after pass %d %d lines named the record it did not read, want one for each pass", pass, warned)
		}
		advance(Interval)
	}
	if len(cursors) != 4 || cursors[1].Revision == 0 || cursors[2] != cursors[1] {
		t.Fatalf("the passes read the marks past and up to %+v, want the second read to go on where the first ended", cursors)
	}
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

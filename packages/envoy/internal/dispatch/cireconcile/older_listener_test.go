package cireconcile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// putOlderListenerRecord writes st as the head's record, keyed and named as the head is, at
// generation 1 and schema 1, in the form a listener that writes no mark writes it: st's Webhook and
// every suite's NoPullRequest are left false, and both fields are omitempty, so the record holds
// neither a `webhook` field nor a `no_pull_request` one. That listener's State and Suite have
// neither.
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

// rewriteAsTheOlderListener writes the head's record again as a listener that writes no mark
// leaves it at its next write: with no `webhook` field and no `webhook_at`, and no
// `no_pull_request` on any suite. That listener decodes a record into a State that has none of
// them, so it judges the record as if none were there, and its own next write drops them. This
// listener's own rule on a record with none of them is the older one's -- suiteHolds and
// settlementReady read only a suite's status, conclusion and App where it carries no
// no_pull_request -- so the test shows the record to this listener as the older listener reads it.
// The write is a compare-and-swap at the revision it read, as that listener's writes are, and one
// another write overtook is made again from a new read; any other failure fails the test.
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

// A head whose record a listener that writes no mark wrote -- with no webhook mark, which that
// listener neither writes nor keeps, and no no_pull_request on any suite -- is held on a check run
// GitHub has not finished, and the run's completion webhook is lost. That listener asks Dispatch
// for no read of the head, so only the pass's own read brings the run's end to the record, and the
// pass that listed every open pull request read every open head at each pass of its 5-minute
// Interval. The test asserts that the pass one Interval after the first reads the head's check runs
// again, and that the head then settles green. The control is a pass that keeps the doubling wait
// beside every listener, which reads such a held head again only after UnrecordedRetry, so the pass
// one Interval on reads nothing and the head stays held on a run GitHub has finished.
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

// A fork head whose record a listener that writes no mark writes -- with no webhook mark, and no
// no_pull_request on GitHub Actions' suite, a field that listener's Suite does not have -- waits
// for a person to approve its workflow run. GitHub answers the suite completed with the conclusion
// action_required, no run and no pull request listed, beside a workflow that needed no approval and
// passed; the pass records both, and the older listener then writes the record again and drops
// no_pull_request. The test asserts that no settlement is published, green or otherwise: a green
// settlement here is CI GitHub has not run, the hazard of a listener that writes no mark. It
// asserts too that the pass one Interval on reads the head again, as the pass that listed every
// open pull request read every open head at each pass of its 5-minute Interval, and that once the
// person approves and GitHub holds the approved suite's failed run, a pass's read writes it and the
// head, rewritten by the older listener, settles red, naming the failure. The control is a pass
// that writes the hold only as no_pull_request, which the older listener drops, so the head settles
// green.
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
		// The suite has no NoPullRequest: the pass that listed every open pull request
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

// besideAListenerThatMarksRecords makes this harness's passes run beside a listener that marks
// records, as a test of that listener's waits needs. The pass tells the listener it runs beside by
// the newest webhook mark the bucket's records hold (readMarks, besideMarks), and a bucket whose
// records hold no mark is what a listener that writes no mark leaves, so a test that wants the
// waits of a listener that marks records has that listener write a marked record first. It posts a
// check run webhook for a head of its own, whose record the listener's webhook
// route marks, seeds that head's open row with its event long ago, and runs one pass, which finds
// the mark in the bucket, finds the record carrying its head and stamps the head with no GitHub
// read; it fails the test otherwise. A test calls it before it seeds its own heads, so that pass
// takes up this head alone.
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

// Beside a listener that marks records, whose webhook writes mark the records, a head whose record
// no webhook marked -- here one a listener that writes no mark wrote, held on a run GitHub has not
// finished -- keeps the marking listener's waits: the pass reads it once, the pass one Interval on
// reads it not at all and counts it held, and the pass UnrecordedRetry after the read reads it
// again. The pass reads GitHub for no head whose record the bucket carries on by itself (the marked
// head), its line says it runs beside a listener that marks records, and no pass asks GitHub for a
// listing of open pull requests. The control is a pass that reads every unmarked head at each pass
// whatever the bucket holds, under which the pass one Interval on reads the head.
func TestBesideAListenerThatMarksRecordsAnUnmarkedHeadWaitsAndNoOpenPullRequestIsListed(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	advance := h.clockAt(time.Now())
	h.besideAListenerThatMarksRecords()
	h.listHead()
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

// The pass line says whether the pass runs beside a listener that marks records (listener_marks),
// as it stood once the pass's read of the marks ended: false for a pass whose bucket holds no
// record with the webhook mark, as beside a listener that writes no mark; true for the pass that
// begins after a webhook marked a record, and for the pass after it; and false again once
// MarkWindow has passed since the webhook wrote that mark. The controls are a mode kept for good
// from the first mark, under which the last pass reads true, and one that never leaves the older
// listener, under which the second reads false.
func TestThePassLineSaysWhetherThePassRunsBesideAListenerThatMarksRecords(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	advance := h.clockAt(time.Now())
	h.listHead()
	h.putOlderListenerRecord(cistore.State{
		Checks: map[string]cistore.Check{
			"deploy": {Name: "deploy", CheckRunID: 1, Status: "in_progress", ObservedAt: "2026-11-05T03:01:00Z"},
		},
		Suites:      map[string]cistore.Suite{},
		LastEventAt: time.Now().UnixMilli(),
	})
	h.github.setCheckRuns(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))
	marksOf := func(why string) any {
		t.Helper()
		line := h.passLine()
		marks, ok := line["listener_marks"]
		if !ok {
			t.Fatalf("%s: the pass line has no listener_marks: %v", why, line)
		}
		return marks
	}

	h.pass()
	if marks := marksOf("the first pass"); marks != false {
		t.Fatalf("the first pass, whose bucket holds no mark, ran beside a listener that marks records (%v), want false", marks)
	}

	// A listener that marks records writes the run's end, and its webhook marks the record.
	h.post("check_run", webhookBody("check_run", atHead(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T03:06:00Z"))), "d1")
	advance(Interval)
	h.pass()
	if marks := marksOf("the pass after the webhook marked the record"); marks != true {
		t.Fatalf("the pass that began after a webhook marked a record says %v, want true: the bucket holds the mark", marks)
	}

	advance(Interval)
	h.pass()
	if marks := marksOf("the pass after it"); marks != true {
		t.Fatalf("the pass after the one that found the mark says %v, want true", marks)
	}

	advance(MarkWindow)
	h.pass()
	if marks := marksOf("the pass MarkWindow on"); marks != false {
		t.Fatalf("the pass MarkWindow after the webhook wrote the mark says %v, want false", marks)
	}
}

// A process of Dispatch that starts after the listener was rolled back to one that writes no mark remembers
// nothing of the listener before it, while the heads an earlier process stamped beside the
// listener that marked records stay stamped in Postgres. The rolled-back listener's write dropped
// the only mark the bucket held, so its first pass runs beside the older listener and leaves every
// open head unread again (unstampOpenHeads): it reads the held head whose record the rolled-back
// listener wrote again without the mark, and whose completion webhook was lost, and the head
// settles green. The control is a process that leaves the stamps an earlier process made, under
// which no pass of it takes the head up again and the head stays held on a run GitHub has finished.
func TestAProcessStartedAfterARollbackReadsAgainTheHeadsAnotherProcessStamped(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	h.listHead()
	settlements := h.subscribe()
	h.post("check_run", webhookBody("check_run", atHead(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))), "restart-1")
	h.pass()
	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		t.Fatalf("beside a listener that marks records the held head is stamped read at %q, want %q", read, headSHA)
	}

	// The listener is rolled back to one that writes no mark and drops the mark at its next write; GitHub finishes
	// the run, and the completion webhook is lost. A new process of Dispatch takes the pass over.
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

// successorAt is a new process of Dispatch over this harness's database, bucket and GitHub (replica),
// whose clock stands at at until the test moves it with the function it answers, and which logs
// where the harness's own Reconciler does, so passLine reads its pass lines.
func (h *harness) successorAt(at time.Time) (*Reconciler, func(time.Duration)) {
	h.t.Helper()
	successor := h.replica()
	successor.now = func() time.Time { return at }
	successor.Logger = h.reconciler.Logger
	return successor, func(by time.Duration) { at = at.Add(by) }
}

// A new process of Dispatch beside a listener that marks records decides the listener it runs
// beside from the newest webhook mark the bucket holds, not from what it has read itself. A process
// of Dispatch has run a pass; then the listener's webhook marks the record of a head held on a run
// GitHub has not finished, and the process's next pass stamps the head with no GitHub read. Half
// an hour later, with no webhook since, a new process takes the
// pass over. Its first pass runs beside a listener that marks records (listener_marks true), clears
// no stamp, and reads no head an event left read: the held head stays stamped, GitHub is asked for
// none of its check runs, and no line says the pass reads every open head again. The control is a
// process that decides from what it has read itself, taking no mark from its first read of the
// bucket: the earlier process still stamps the head at its second pass, and the new one begins
// beside the older listener and clears the stamp of each open head at its first pass.
func TestANewProcessBesideAListenerThatMarkedARecordInTheLastHourClearsNoStamp(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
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

	const unstampLine = "ci reconcile reads every open head again: it runs beside a listener that marks no record"
	unstamped := len(h.lines(unstampLine))
	successor, _ := h.successorAt(time.Now().Add(30 * time.Minute))
	successor.Pass(h.ctx)

	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		t.Fatalf("the new process's first pass, half an hour after a webhook marked a record, left the held head at %q, want it stamped at %q: it cleared the stamp", read, headSHA)
	}
	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 0 {
		t.Fatalf("the new process's first pass read the check runs of the head an event left read %d times, want none", len(asked))
	}
	if len(h.lines(unstampLine)) != unstamped {
		t.Fatal("the new process's first pass left every open head unread again beside a listener that wrote a mark half an hour before")
	}
	if line := h.passLine(); line["listener_marks"] != true || number(t, line, "heads_unread") != 0 {
		t.Fatalf("the new process's first pass line is %v, want it beside a listener that marks records and no head taken up", line)
	}
}

// A new process of Dispatch whose bucket's newest webhook mark is more than an hour old runs beside
// a listener that writes no mark from its first pass. A listener that marks records marked the
// record of one head held on a run GitHub has not finished, and a pass stamped that head; beside
// it a listener that writes no mark holds another head on an unfinished run, whose record has no
// mark. The listener is then rolled back to one that writes no mark, and no webhook writes a mark
// after that. An hour and an Interval after that mark, a new process takes the pass over. Its
// first pass runs beside the older listener (listener_marks false) and reads both held heads'
// check runs, and its pass one Interval on reads each again, as the pass that listed every open
// pull request read every open head at each pass of its 5-minute Interval; no settlement is
// published, since neither run has finished. The controls are a pass that keeps the stamp and
// reads the unmarked head only on the doubling wait, and a window of six hours after the last
// mark, under which the new process runs beside a listener that marks records and reads the marked
// head at neither pass.
func TestANewProcessBesideABucketWhoseNewestMarkIsOlderThanAnHourReadsEachHeldHeadAtEachPass(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	marked := head(990)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	running := atHead(gitHubRepository, marked.sha, unfinished(checkRun(990, "build", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))
	h.post("check_run", webhookFor("check_run", running, marked.number), "restart-old-1")
	h.github.setCheckRuns(gitHubRepository, marked.sha, running)
	h.seedHead(gitHubRepository, marked.number, marked.sha, "open", longAgo)
	marking := time.Now()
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
	if read := h.ciReadSHA(gitHubRepository, marked.number); read != marked.sha {
		t.Fatalf("beside a listener that marks records the head whose marked record holds it is stamped read at %q, want %q", read, marked.sha)
	}

	// From here on no listener writes a mark: the listener is rolled back to one that writes no mark. A new
	// process takes the pass over an hour and an Interval after the mark.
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

// marksUnread is a CI record writer whose read of the bucket's webhook marks fails, as a read past
// cistore.MarksWait or one the bucket does not answer does; every other call is the writer's own.
type marksUnread struct{ Writer }

func (marksUnread) ReadMarks(context.Context, time.Time, time.Time, cistore.MarksCursor) (cistore.Marks, error) {
	return cistore.Marks{}, errors.New("the read of the webhook marks passed its bound")
}

// A process of Dispatch whose read of the CI bucket's webhook marks fails cannot tell which
// listener runs, and goes on with what its reads found before; one none of whose reads has
// succeeded takes up the unread heads by the older listener's rule and clears no stamp. Another
// process, beside a listener that marks records, stamped the head whose marked record carries it.
// A new process whose every read of the marks fails then runs the pass beside a head a listener
// that writes no mark holds on a run whose completion webhook is lost. Its first pass reads that
// head's check runs, and so does its pass one Interval on, as the pass that listed every open pull
// request read every open head at each pass of its 5-minute Interval; the stamped head stays
// stamped and no pass reads it, no line says the pass reads every open head again, each pass
// names the failed read at WARN and its line reads listener_marks false and marks_read false; and
// once the run has ended the next pass's read settles the head green. The controls are a failed
// read that ends the pass, under which the first pass reads nothing, and a process that clears the
// stamps with no read of the marks behind it, under which the stamped head is read again.
func TestAProcessWhoseReadOfTheMarksFailsReadsEachHeldHeadAtEachPassAndClearsNoStamp(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	advance := h.clockAt(time.Now())
	stamped := head(990)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.post("check_run", webhookFor("check_run", atHead(gitHubRepository, stamped.sha, unfinished(checkRun(990, "build", "in_progress", "", otherApp, "2026-11-05T03:01:00Z"))), stamped.number), "unread-marks-1")
	h.seedHead(gitHubRepository, stamped.number, stamped.sha, "open", longAgo)
	earlier, _ := h.successorAt(time.Now())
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
		LastEventAt: time.Now().UnixMilli(),
	})
	h.github.setCheckRuns(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))
	open := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		writer, err := open()
		if err != nil {
			return nil, err
		}
		return marksUnread{writer}, nil
	}
	const unstampLine = "ci reconcile reads every open head again: it runs beside a listener that marks no record"
	wantPass := func(why string, passes int) {
		t.Helper()
		if asked := h.github.sincePath(0, checkRunsPath); len(asked) != passes {
			t.Fatalf("%s: the check runs of the held head were read %d times in all, want %d: "+
				"the pass that listed every open pull request read every open head at each pass of its 5-minute Interval", why, len(asked), passes)
		}
		if read := h.ciReadSHA(gitHubRepository, stamped.number); read != stamped.sha {
			t.Fatalf("%s: the head another process stamped is at %q, want it stamped at %q: a pass with no read of the marks cleared the stamp", why, read, stamped.sha)
		}
		if asked := h.github.sincePath(0, runsOf(stamped)); len(asked) != 0 {
			t.Fatalf("%s: the check runs of the stamped head were read %d times, want none", why, len(asked))
		}
		if len(h.lines(unstampLine)) != 0 {
			t.Fatalf("%s: a pass with no read of the marks left every open head unread again", why)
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

	// GitHub finishes the run, and its completion webhook is lost.
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T03:06:00Z"))
	advance(Interval)
	h.pass()
	wantPass("the pass after the run ended", 3)
	if settled := h.settlement(settlements, "after the pass that found the run ended"); settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want deploy passed", settled)
	}
}

// The stamps are in the database every process shares, so what owes their clear is what the bucket
// shows and not what one process did. Process B runs a pass beside a listener that writes no mark,
// which clears the stamps. The lease then moves to process A, a listener that marks records writes
// the record of a head held on a run GitHub has not finished, and A's pass stamps that head with no
// GitHub read. The listener is rolled back: its next write drops the mark, GitHub finishes the run,
// and the completion webhook is lost. More than an hour after that mark, before A runs a pass beside
// the older listener, the lease comes back to B. B's last read of the marks began more than an hour
// before, so its read reads the bucket whole since an hour ago, which owes a clear: its pass runs
// beside the older listener (listener_marks false), leaves every open head unread again, reads the
// held head's check runs and the head settles green. The control is a clear owed only after this
// process's own pass beside a listener that marks records, under which B clears nothing and no
// pass reads the held head again.
func TestAfterALeaseMoveThePassClearsTheStampsAnotherProcessMadeBesideAMarkingListener(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	start := time.Now()
	advance := h.clockAt(start)
	h.pass()
	if line := h.passLine(); line["listener_marks"] != false || line["marks_read"] != true {
		t.Fatalf("process B's first pass line is %v, want it beside a listener that writes no mark, with its read of the marks", line)
	}

	// The lease moves to A, beside a listener that marks records.
	h.listHead()
	settlements := h.subscribe()
	h.post("check_run", webhookBody("check_run", atHead(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))), "lease-1")
	marked := time.Now()
	a, _ := h.successorAt(start.Add(Interval))
	a.Pass(h.ctx)
	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		t.Fatalf("beside a listener that marks records process A left the held head at %q, want it stamped at %q", read, headSHA)
	}
	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 0 {
		t.Fatalf("process A read the check runs of the head whose marked record carries it %d times, want none", len(asked))
	}

	// The listener is rolled back to one that writes no mark; GitHub finishes the run,
	// and the completion webhook is lost.
	h.rewriteAsTheOlderListener()
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T03:06:00Z"))
	h.noSettlement(settlements, "beside the rolled-back listener, while the run's end is not in the record")

	// More than an hour after the mark, the lease comes back to B.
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

// A mark older than MarkWindow owes no second clear of the stamps. A listener that marks records
// wrote the record of a head held on a run GitHub has not finished, and was then rolled back; the
// run ends and its completion webhook is lost. More than an hour later a new process takes the
// pass over. Its first read reads the bucket whole since an hour ago, which misses the stale marked
// record and owes a clear, so its first pass clears the stamps once, reads the held head and writes
// the run's end into the record, which keeps the record's old mark. The next read, past the
// cursor, finds that old mark, which is newer than any the process knew but more than an hour old:
// the passes after the first clear nothing again, so the log holds one line that the pass reads
// every open head again. The control is a read that owes a clear for any mark newer than the
// process knew, under which the second pass clears the stamps again.
func TestAStaleMarkThatComesBackOnDispatchsOwnWriteOwesNoSecondClear(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	h.listHead()
	h.post("check_run", webhookBody("check_run", atHead(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))), "stale-clear-1")
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T03:06:00Z"))
	const unstampLine = "ci reconcile reads every open head again: it runs beside a listener that marks no record"

	process, advance := h.successorAt(time.Now().Add(2 * time.Hour))
	process.Pass(h.ctx)
	if cleared := len(h.lines(unstampLine)); cleared != 1 {
		t.Fatalf("the first pass, which reads the bucket whole, cleared the stamps %d times, want once", cleared)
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
	}
	if cleared := len(h.lines(unstampLine)); cleared != 1 {
		t.Fatalf("the passes cleared the stamps %d times in all, want once: a mark more than an hour old that Dispatch's own write brought back owed a clear again", cleared)
	}
}

// failingMarks makes reconciler's passes bind a CI record writer whose read of the bucket's webhook
// marks fails (marksUnread), from its next pass on.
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

// A process that did not serve for more than an hour, and whose first read of the marks after that
// fails, cannot tell which listener ran in that hour, so it clears no stamp, as a process none of
// whose reads has succeeded clears none. Process P2 runs a pass beside a listener that marks records
// and stamps the head whose marked record carries it; then another process serves every period for
// more than an hour, and P2's next read of the marks, which reads the bucket whole, fails. Beside it
// a listener that writes no mark holds another head on a run GitHub has not finished. P2's pass and
// its pass one Interval on read that head's check runs each time, as the pass that listed every
// open pull request read every open head at each pass of its 5-minute Interval; the stamped head
// stays stamped and no line says the pass reads every open head again; each line reads
// listener_marks false and marks_read false. The control is a process whose failed read decides
// from its own last read that succeeded whatever the gap, under which P2 clears every stamp.
func TestAProcessBackFromALeaseGapWhoseReadOfTheMarksFailsClearsNoStamp(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	stamped := head(990)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.post("check_run", webhookFor("check_run", atHead(gitHubRepository, stamped.sha, unfinished(checkRun(990, "build", "in_progress", "", otherApp, "2026-11-05T03:01:00Z"))), stamped.number), "gap-failed-1")
	h.seedHead(gitHubRepository, stamped.number, stamped.sha, "open", longAgo)
	p2, advance := h.successorAt(time.Now())
	p2.Pass(h.ctx)
	if read := h.ciReadSHA(gitHubRepository, stamped.number); read != stamped.sha {
		t.Fatalf("beside a listener that marks records P2 left the head whose marked record carries it at %q, want it stamped at %q", read, stamped.sha)
	}

	h.listHead()
	h.putOlderListenerRecord(cistore.State{
		Checks: map[string]cistore.Check{
			"deploy": {Name: "deploy", CheckRunID: 1, Status: "in_progress", ObservedAt: "2026-11-05T03:01:00Z"},
		},
		Suites:      map[string]cistore.Suite{},
		LastEventAt: time.Now().UnixMilli(),
	})
	h.github.setCheckRuns(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))
	failingMarks(p2)
	const unstampLine = "ci reconcile reads every open head again: it runs beside a listener that marks no record"
	cleared := len(h.lines(unstampLine))

	// Another process serves every period for more than an hour; then P2 takes a period again.
	advance(time.Hour + 2*Interval)
	for pass := 1; pass <= 2; pass++ {
		p2.Pass(h.ctx)
		if asked := h.github.sincePath(0, checkRunsPath); len(asked) != pass {
			t.Fatalf("P2's pass %d after the gap read the held head's check runs %d times in all, want %d: "+
				"the pass that listed every open pull request read every open head at each pass of its 5-minute Interval", pass, len(asked), pass)
		}
		if read := h.ciReadSHA(gitHubRepository, stamped.number); read != stamped.sha {
			t.Fatalf("P2's pass %d after the gap left the stamped head at %q, want it stamped at %q: a process that did not serve the last hour cleared the stamps", pass, read, stamped.sha)
		}
		if len(h.lines(unstampLine)) != cleared {
			t.Fatalf("P2's pass %d after the gap left every open head unread again", pass)
		}
		if line := h.passLine(); line["listener_marks"] != false || line["marks_read"] != false {
			t.Fatalf("P2's pass %d after the gap says %v, want listener_marks false and marks_read false", pass, line)
		}
		advance(Interval)
	}
}

// A process that keeps serving while every read of the marks fails for an hour leaves the mode of a
// listener that marks records an hour after the newest mark it read, and clears the stamps then.
// Process P runs a pass beside a listener that marks records, which marks the record of a head held
// on a run GitHub has not finished, and P stamps that head. From then on every read of the marks
// fails, and P runs a pass every Interval. GitHub finishes the run, and its completion webhook is
// lost. The passes in the hour after the mark run beside a listener that marks records
// (listener_marks true) and clear nothing; the first pass past the hour runs beside the older
// listener, clears every open head's stamp once and reads the stamped head's check runs. The
// control is a failed read that knows the last hour only through a read that succeeded in it, under
// which no pass of P clears and no pass reads the stamped head again.
func TestAProcessWhoseReadsOfTheMarksFailForAnHourLeavesTheMarkingModeAndClears(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	h.listHead()
	h.post("check_run", webhookBody("check_run", atHead(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))), "hour-failed-1")
	marked := time.Now()
	p, advance := h.successorAt(marked)
	p.Pass(h.ctx)
	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		t.Fatalf("beside a listener that marks records P left the held head at %q, want it stamped at %q", read, headSHA)
	}
	failingMarks(p)
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T03:06:00Z"))
	const unstampLine = "ci reconcile reads every open head again: it runs beside a listener that marks no record"
	cleared := len(h.lines(unstampLine))

	for elapsed := Interval; elapsed < time.Hour; elapsed += Interval {
		advance(Interval)
		p.Pass(h.ctx)
		if line := h.passLine(); line["listener_marks"] != true {
			t.Fatalf("P's pass %s after the mark says listener_marks %v, want true: it read a mark less than an hour old", elapsed, line["listener_marks"])
		}
	}
	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 0 || len(h.lines(unstampLine)) != cleared {
		t.Fatalf("in the hour after the mark P read the held head's check runs %d times and cleared the stamps %d times, want neither",
			len(asked), len(h.lines(unstampLine))-cleared)
	}

	advance(Interval)
	p.Pass(h.ctx)
	if line := h.passLine(); line["listener_marks"] != false || line["marks_read"] != false {
		t.Fatalf("P's pass past the hour says %v, want listener_marks false and marks_read false", line)
	}
	if got := len(h.lines(unstampLine)) - cleared; got != 1 {
		t.Fatalf("P's pass past the hour cleared the stamps %d times, want once: an hour of failed reads is an hour with no mark", got)
	}
	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 1 {
		t.Fatalf("P's pass past the hour read the stamped head's check runs %d times, want once", len(asked))
	}
}

// After a move of the lease of less than an hour, the older listener may have written again, without
// their marks, the records beside whose marks another process stamped heads, since the bucket keeps
// one revision of each key; the pass reads those heads again all the same. Process A runs a pass
// beside a listener that writes no mark. The lease moves to process B for one period: a listener
// that marks records writes the record of a head held on a run GitHub has not finished, and B's
// pass stamps that head with no GitHub read. The listener is rolled back and writes that record
// again without the mark; GitHub finishes the run, and its completion webhook is lost. A's next
// pass, two Intervals after its last, reads past its cursor, which is less than an hour old, and
// finds no mark; it did not read the marks in the period before, so it owes a clear: it runs beside
// the older listener, leaves every open head unread again, reads the held head's check runs and the
// head settles green. The control is a clear owed only by a read of the bucket whole and by this
// process's own pass beside a listener that marks records, under which A clears nothing and no pass
// reads the held head again.
func TestAfterALeaseMoveUnderAnHourThePassReadsAgainAHeadStampedBesideMarksTheOlderListenerOverwrote(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	start := time.Now()
	advance := h.clockAt(start)
	h.pass()

	h.listHead()
	settlements := h.subscribe()
	h.post("check_run", webhookBody("check_run", atHead(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))), "short-move-1")
	b, _ := h.successorAt(start.Add(Interval))
	b.Pass(h.ctx)
	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		t.Fatalf("beside a listener that marks records process B left the held head at %q, want it stamped at %q", read, headSHA)
	}

	h.rewriteAsTheOlderListener()
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T03:06:00Z"))
	h.noSettlement(settlements, "beside the rolled-back listener, while the run's end is not in the record")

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

// A read of the marks that fails after a move of the lease still leaves the clear owed: the read
// that next succeeds follows that failed read, but this process has missed a period since its last
// read that succeeded. Process A runs a pass beside a listener that writes no mark. The lease moves
// to process B for one period: a listener that marks records writes the record of a head held on a
// run GitHub has not finished, and B's pass stamps that head with no GitHub read. The listener is
// rolled back and writes that record again without the mark; GitHub finishes the run, and its
// completion webhook is lost. A's next pass, two Intervals after its last, fails its read of the
// marks; the pass one Interval on reads them, finds no mark, runs beside the older listener,
// leaves every open head unread again, reads the held head's check runs, and the head settles
// green. The control is a clear owed only by a read that does not follow this process's read of
// the period before, under which the pass after the failed read clears nothing and no pass reads
// the held head again.
func TestAfterALeaseMoveAndAFailedReadOfTheMarksThePassReadsAgainAHeadStampedBesideMarks(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reviewerAppID)
	start := time.Now()
	advance := h.clockAt(start)
	h.pass()

	h.listHead()
	settlements := h.subscribe()
	h.post("check_run", webhookBody("check_run", atHead(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))), "move-failed-1")
	b, _ := h.successorAt(start.Add(Interval))
	b.Pass(h.ctx)
	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		t.Fatalf("beside a listener that marks records process B left the held head at %q, want it stamped at %q", read, headSHA)
	}

	h.rewriteAsTheOlderListener()
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T03:06:00Z"))
	h.noSettlement(settlements, "beside the rolled-back listener, while the run's end is not in the record")

	open := h.reconciler.Open
	failingMarks(h.reconciler)
	advance(2 * Interval)
	h.pass()
	if line := h.passLine(); line["marks_read"] != false {
		t.Fatalf("process A's pass after the move says %v, want marks_read false", line)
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

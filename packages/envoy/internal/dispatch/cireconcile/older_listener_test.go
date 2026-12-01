package cireconcile

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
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

// besideAListenerThatMarksRecords makes this harness's passes run beside a listener of #6376's
// release or later, as a test of #6376's own waits needs. The pass tells the listener it runs
// beside by the webhook mark on the records it reads (besideMarks), and a bucket whose records hold
// no mark is what a listener of the release before leaves, so a test that wants the waits of a
// listener that marks records has that listener write a marked record first. It posts a check run
// webhook for a head of its own, whose record the listener's webhook route marks, seeds that head's
// open row with its event long ago, and runs one pass, which finds the record marked and carrying
// its head and stamps the head with no GitHub read; it fails the test otherwise. A test calls it
// before it seeds its own heads, so that pass takes up this head alone.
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

// Beside a listener of #6376's release or later, whose webhook writes mark the records, a head
// whose record no webhook marked -- here one a listener of the release before wrote, held on a run
// GitHub has not finished -- keeps #6376's waits: the pass reads it once, the pass one Interval on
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
// as it stood when the pass began: false for the first pass of a process that has read no record
// holding the webhook mark, as beside a listener of the release before; false still for the pass
// that reads the first marked record, and true for the pass after it; and false again once
// MarkWindow has passed since the last marked record a pass read. The controls are a mode kept for
// good from the first marked record, under which the last pass reads true, and one that never
// leaves the older listener, under which the third reads false.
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
		t.Fatalf("the first pass, which has read no marked record, ran beside a listener that marks records (%v), want false", marks)
	}

	// A listener of #6376's release writes the run's end, and its webhook marks the record.
	h.post("check_run", webhookBody("check_run", atHead(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T03:06:00Z"))), "d1")
	advance(Interval)
	h.pass()
	if marks := marksOf("the pass that read the marked record"); marks != false {
		t.Fatalf("the pass that read the first marked record says %v, want false: it began beside the older listener", marks)
	}
	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		t.Fatalf("the head whose record the webhook marked is stamped read at %q, want %q", read, headSHA)
	}

	advance(Interval)
	h.pass()
	if marks := marksOf("the pass after it"); marks != true {
		t.Fatalf("the pass after one read a marked record says %v, want true", marks)
	}

	advance(MarkWindow)
	h.pass()
	if marks := marksOf("the pass MarkWindow on"); marks != false {
		t.Fatalf("the pass MarkWindow after the last marked record a pass read says %v, want false", marks)
	}
}

// A process of Dispatch that starts after the listener was rolled back below #6376 remembers
// nothing of the listener before it, while the heads an earlier process stamped beside the
// listener that marked records stay stamped in Postgres. Its first pass runs beside the older
// listener, since it has read no marked record, and leaves every open head unread again
// (unstampOpenHeads), so it reads the held head whose record the rolled-back listener wrote again
// without the mark, and whose completion webhook was lost, and the head settles green. The control
// is a process that leaves the stamps an earlier process made, under which no pass of it takes the
// head up again and the head stays held on a run GitHub has finished.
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

	// The listener is rolled back below #6376 and drops the mark at its next write; GitHub finishes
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

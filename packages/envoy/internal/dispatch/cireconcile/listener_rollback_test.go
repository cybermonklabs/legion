package cireconcile

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
)

func TestAfterTheListenerIsRolledBackBelow6376AHeadStampedBesideAMarkingListenerIsReadAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.listHead()
	settlements := h.subscribe()

	h.post("check_run", webhookBody("check_run", atHead(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))), "rollback-1")
	h.pass()
	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		t.Fatalf("beside a listener that marks records the held head is stamped read at %q, want %q", read, headSHA)
	}
	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 0 {
		t.Fatalf("the pass read the check runs of the head whose marked record carries it %d times, want none", len(asked))
	}

	h.rewriteAsTheOlderListener()
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T03:06:00Z"))
	h.noSettlement(settlements, "beside the rolled-back listener, while the run's end is not in the record")

	advance(time.Hour)
	h.pass()
	marks := h.passLine()["listener_marks"]
	advance(Interval)
	h.pass()

	if asked := h.github.sincePath(0, checkRunsPath); len(asked) == 0 {
		t.Fatalf("beside the rolled-back listener no pass read the check runs of the held head that a pass stamped beside a listener that marks records: " +
			"the release before, legion-envoy-v35.68.1, read every open head at each pass of its 5-minute Interval, and the older listener asks for no read")
	}
	if marks != false {
		t.Fatalf("the pass an hour after the last mark a listener's webhook wrote says listener_marks %v, want false: it runs beside the older listener", marks)
	}
	if settled := h.settlement(settlements, "after the pass that found the run ended"); settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want deploy passed", settled)
	}
}

func TestAStaleMarkLeftByARolledBackListenerDoesNotKeepThePassBesideAMarkingListener(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	stale := head(990)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	suite := atHead(gitHubRepository, stale.sha, checkSuite(990, "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z"))
	h.post("check_suite", webhookFor("check_suite", suite, stale.number), "stale-mark-1")
	listed := checkSuite(990, "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")
	listed["head_sha"] = stale.sha
	listed["latest_check_runs_count"] = 0
	h.github.setCheckRuns(gitHubRepository, stale.sha)
	h.github.setCheckSuites(gitHubRepository, stale.sha, listed)
	h.seedHead(gitHubRepository, stale.number, stale.sha, "open", longAgo)
	if record := h.stateAt(gitHubRepository, stale.number, stale.sha); record == nil || !record.Webhook || len(record.Checks) != 0 {
		t.Fatalf("the record the listener of #6376's release wrote is %+v, want it marked and holding no check run", record)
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

	h.pass()
	for elapsed := Interval; elapsed < time.Hour; elapsed += Interval {
		advance(Interval)
		h.pass()
	}
	if asked := h.github.sincePath(0, runsOf(stale)); len(asked) < 2 {
		t.Fatalf("the pass read the head whose stale record carries nothing %d times in the hour, want it read again", len(asked))
	}

	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T09:01:00Z"))
	before := len(h.github.sincePath(0, checkRunsPath))
	advance(Interval)
	h.pass()
	advance(Interval)
	h.pass()

	if asked := h.github.sincePath(0, checkRunsPath); len(asked) == before {
		t.Fatalf("beside the rolled-back listener the pass did not read the held head after its run ended (%d reads in all): "+
			"the release before, legion-envoy-v35.68.1, read every open head at each pass of its 5-minute Interval", len(asked))
	}
	if line := h.passLine(); line["listener_marks"] != false {
		t.Fatalf("the pass an hour and one Interval after the last mark a listener wrote says listener_marks %v, want false: "+
			"a mark left in the bucket by a listener rolled back below #6376 keeps the pass beside a listener that marks records", line["listener_marks"])
	}
	if settled := h.settlement(settlements, "after the pass that found the run ended"); settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want deploy passed", settled)
	}
}

func TestAfterARollbackDispatchsOwnReadOfAStaleMarkedRecordDoesNotKeepThePassBesideAMarkingListener(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.reconciler.Open = h.openWriter(h.reconciler.now)
	stale := head(990)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	running := func() object {
		return atHead(gitHubRepository, stale.sha, unfinished(checkRun(990, "build", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))
	}
	h.post("check_run", webhookFor("check_run", running(), stale.number), "stale-held-1")
	h.github.setCheckRuns(gitHubRepository, stale.sha, running())
	h.seedHead(gitHubRepository, stale.number, stale.sha, "open", longAgo)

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
	if read := h.ciReadSHA(gitHubRepository, stale.number); read != stale.sha {
		t.Fatalf("beside a listener that marks records the held head whose record it marked is stamped read at %q, want %q", read, stale.sha)
	}

	h.github.setCheckRuns(gitHubRepository, stale.sha, atHead(gitHubRepository, stale.sha, checkRun(990, "build", "completed", "success", otherApp, "2026-11-05T03:30:00Z")))
	for elapsed := Interval; elapsed <= time.Hour+Interval; elapsed += Interval {
		advance(Interval)
		h.pass()
	}
	if record := h.stateAt(gitHubRepository, stale.number, stale.sha); record == nil || !record.Webhook || record.Checks["build"].Status != "completed" {
		t.Fatalf("an hour and an Interval after the rollback the stale head's record is %+v, want it still marked and holding the run's end the pass read", record)
	}

	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T04:06:00Z"))
	before := len(h.github.sincePath(0, checkRunsPath))
	advance(Interval)
	h.pass()
	advance(Interval)
	h.pass()

	if asked := h.github.sincePath(0, checkRunsPath); len(asked) == before {
		t.Fatalf("an hour after the rollback no pass read the held head after its run ended (%d reads in all): Dispatch's own read of a stale marked record "+
			"kept the pass on #6376's wait; the release before, legion-envoy-v35.68.1, read every open head at each pass of its 5-minute Interval", len(asked))
	}
	if line := h.passLine(); line["listener_marks"] != false {
		t.Fatalf("the pass an hour and three Intervals after the last mark a listener wrote says listener_marks %v, want false", line["listener_marks"])
	}
	if record := h.stateAt(gitHubRepository, 7, headSHA); record == nil || record.Checks["deploy"].Status != "completed" {
		t.Fatalf("the held head's record is %+v, want it holding the run's end", record)
	}
}

func TestAProcessThatServedBesideTheOlderListenerReadsAgainTheHeadsItsPassesStampedBesideAMarkingListener(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.pass()
	if line := h.passLine(); line["listener_marks"] != false || line["marks_read"] != true {
		t.Fatalf("P's first pass line is %v, want it beside a listener that writes no mark, with its read of the marks", line)
	}

	h.listHead()
	settlements := h.subscribe()
	h.post("check_run", webhookBody("check_run", atHead(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))), "cleared-marks-1")
	advance(Interval)
	h.pass()
	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		t.Fatalf("beside a listener that marks records P left the held head at %q, want it stamped at %q", read, headSHA)
	}

	h.rewriteAsTheOlderListener()
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T03:06:00Z"))
	h.noSettlement(settlements, "beside the rolled-back listener, while the run's end is not in the record")

	for elapsed := 2 * Interval; ; elapsed += Interval {
		if elapsed > time.Hour+2*Interval {
			t.Fatalf("no pass of P ran beside the older listener in the %s after the mark", elapsed)
		}
		advance(Interval)
		h.pass()
		if h.passLine()["listener_marks"] == false {
			break
		}
		if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 0 {
			t.Fatalf("P's pass %s after its first, beside a listener that marks records, read the held head's check runs %d times, want none", elapsed, len(asked))
		}
	}
	if asked := h.github.sincePath(0, checkRunsPath); len(asked) == 0 {
		t.Fatal("P's first pass beside the rolled-back listener read no check run of the head it stamped beside the listener that marked records: " +
			"the server reads again each head stamped beside the listener that marked records")
	}
	if settled := h.settlement(settlements, "after P's pass that found the run ended"); settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want deploy passed", settled)
	}
}

func TestAStampedHeadTheOlderRoundReadsIsReadAgainOnceTheListenerMovesForward(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.listHead()
	settlements := h.subscribe()
	h.post("check_run", webhookBody("check_run", atHead(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))), "forward-1")
	h.pass()
	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		t.Fatalf("beside a listener that marks records P left the held head at %q, want it stamped at %q", read, headSHA)
	}

	h.rewriteAsTheOlderListener()
	h.github.setCheckRuns(gitHubRepository, headSHA, unfinished(checkRun(1, "deploy", "in_progress", "", otherApp, "2026-11-05T03:01:00Z")))
	advance(time.Hour + Interval)
	h.pass()
	if line := h.passLine(); line["listener_marks"] != false {
		t.Fatalf("P's pass an hour and an Interval after the mark says %v, want it beside the older listener", line)
	}
	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 1 {
		t.Fatalf("P's pass beside the older listener read the stamped head's check runs %d times, want once", len(asked))
	}
	if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
		t.Fatalf("P's read of the stamped head, whose record then carries nothing, left it at %q, want it unread", read)
	}
	h.noSettlement(settlements, "while GitHub still runs the held head's run")

	other := head(990)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.seedHead(gitHubRepository, other.number, other.sha, "open", longAgo)
	h.post("check_run", webhookFor("check_run", atHead(gitHubRepository, other.sha, unfinished(checkRun(990, "build", "in_progress", "", otherApp, "2026-11-05T03:01:00Z"))), other.number), "forward-2")
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", otherApp, "2026-11-05T03:06:00Z"))
	q, _ := h.successorAt(h.ciClock.Now())
	q.Pass(h.ctx)
	if line := h.passLine(); line["listener_marks"] != true {
		t.Fatalf("Q's first pass says %v, want it beside a listener that marks records", line)
	}
	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 2 {
		t.Fatalf("beside the listener that moved forward the held head's check runs were read %d times in all, want twice: "+
			"a head whose record carries nothing is read again on #6376's wait", len(asked))
	}
	if settled := h.settlement(settlements, "after Q's pass that found the run ended"); settled.Passed.Count != 1 {
		t.Fatalf("settlement = %+v, want deploy passed", settled)
	}
}

func TestAStampedHeadWhoseWorkflowListingFailsIsReadAgainOnceTheListenerMovesForward(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.listHead()
	running := func() object {
		return unfinished(checkRun(1, "deploy", "in_progress", "", githubActionsApp, "2026-11-05T03:01:00Z"))
	}
	h.post("check_run", webhookBody("check_run", atHead(gitHubRepository, headSHA, running())), "failed-listing-1")
	h.pass()
	if read := h.ciReadSHA(gitHubRepository, 7); read != headSHA {
		t.Fatalf("beside a listener that marks records P left the held head at %q, want it stamped at %q", read, headSHA)
	}

	h.rewriteAsTheOlderListener()
	h.github.setCheckRuns(gitHubRepository, headSHA, running())
	h.github.answerStatus(workflowRunsPath, http.StatusForbidden)
	advance(time.Hour + Interval)
	h.pass()
	if line := h.passLine(); line["listener_marks"] != false {
		t.Fatalf("P's pass an hour and an Interval after the mark says %v, want it beside the older listener", line)
	}
	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 1 {
		t.Fatalf("P's pass beside the older listener read the stamped head's check runs %d times, want once", len(asked))
	}

	other := head(990)
	h.seedHead(gitHubRepository, other.number, other.sha, "open", longAgo)
	h.post("check_run", webhookFor("check_run", atHead(gitHubRepository, other.sha, unfinished(checkRun(990, "build", "in_progress", "", otherApp, "2026-11-05T03:01:00Z"))), other.number), "failed-listing-2")
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "deploy", "completed", "success", githubActionsApp, "2026-11-05T03:06:00Z"))
	h.github.answerStatus(workflowRunsPath, 0)
	h.github.setWorkflowRuns(gitHubRepository, headSHA, ciRun())
	q, _ := h.successorAt(h.ciClock.Now())
	q.Pass(h.ctx)
	if line := h.passLine(); line["listener_marks"] != true {
		t.Fatalf("Q's pass says %v, want it beside a listener that marks records", line)
	}
	if state, _, _ := h.record(); state.Checks["deploy"].Status != "completed" {
		t.Fatalf("beside the listener that moved forward no pass read the run's end of the head whose workflow listing failed: %+v", state.Checks)
	}
}

func TestOnlyAPassBesideAListenerThatMarksRecordsStampsAHeadFromItsRead(t *testing.T) {
	t.Parallel()
	for _, beside := range []struct {
		name  string
		setup func(*harness)
	}{
		{"beside a listener of the release before", func(*harness) {}},
		{"in a process that cannot tell which listener runs", func(h *harness) { failingMarks(h.reconciler) }},
	} {
		t.Run(beside.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			advance := h.clockAt(h.ciClock.Now())
			beside.setup(h)
			h.listHead()
			h.github.setCheckRuns(gitHubRepository, headSHA,
				listsPulls(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"), gitHubRepository, 7))

			h.pass()

			if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 1 {
				t.Fatalf("the first pass read the head's check runs %d times, want once", len(asked))
			}
			if line := h.passLine(); line["listener_marks"] != false || number(t, line, "heads_answered") != 0 {
				t.Errorf("the pass line is %v, want listener_marks false and no head answered", line)
			}
			wantStampLines(t, h, map[int64]string{})
			if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
				t.Errorf("the head whose answer names its pull request is stamped at %q by a pass not beside a listener that marks records, want it unread", read)
			}

			advance(Interval)
			sent := h.github.count()
			h.pass()

			if asked := h.github.sincePath(sent, checkRunsPath); len(asked) != 1 {
				t.Errorf("the pass one Interval on read the head's check runs %d times, want once (ci_read_sha %q)",
					len(asked), h.ciReadSHA(gitHubRepository, 7))
			}
		})
	}
}

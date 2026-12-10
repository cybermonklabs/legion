package cireconcile

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

// pacedBound gives the pass a fake clock that its own pace moves: each pause the pass leaves
// before a request to GitHub (Reconciler.pace) moves the fake on by that pause, firing the pass's
// bound once the pauses reach it, so a pass's bound ends after as many requests as its pace fits
// in it, as on the real clock, with no wall time spent. checkedPassClock still checks that the
// pass bound itself at its PassTimeout.
func (h *harness) pacedBound() {
	h.t.Helper()
	h.bound = clocktest.New(harnessStart)
	h.reconciler.passClock = pacedPassClock{
		checkedPassClock: checkedPassClock{Clock: h.bound, h: h},
		fake:             h.bound,
	}
}

// pacedPassClock checks the pass's configured bound and moves its clock through its pacing gaps,
// so the requests a pass fits in that bound cost no wall time.
type pacedPassClock struct {
	checkedPassClock
	fake *clocktest.Fake
}

// Sleep moves the fake on by d, firing the pass's bound where d reaches it, and answers ctx's
// error then, as a sleep that its context's end cut short answers.
func (c pacedPassClock) Sleep(ctx context.Context, d time.Duration) error {
	c.fake.Advance(d)
	return ctx.Err()
}

// readByAnEarlierProcess records a read of attempt 1 of each of runs of the harness's repository,
// as the reads of a process before the one under test left them: refused, which a later listing
// finds recorded, so it reads nothing of the run. No read looks at the project of a read it finds.
func (h *harness) readByAnEarlierProcess(runs ...int64) {
	h.t.Helper()
	for _, id := range runs {
		if _, err := specresults.RefuseRead(h.ctx, h.pool, specresults.RunRead{
			RunKey:       specresults.RunKey{Repository: rowRepository, RunID: id, Attempt: 1},
			Project:      "CIR1",
			WorkflowPath: contracts.CIResultsPath,
			Event:        "schedule",
			HeadSHA:      runsHead,
		}, "READ_BEFORE", "a process before this one read the run"); err != nil {
			h.t.Fatalf("record a read of CI-results run %d: %v", id, err)
		}
	}
}

// A process that starts with no waits repairs a completed head's missing CI record and records a
// completed CI-results run in its first pass, even behind more held heads than its bound fits and
// a 72-day sweep of more CI-results runs than its share of the bound lists. The preceding process
// reads completed fork heads no webhook marked, leaving each unread and waiting; a restart forgets
// those waits. The restarted process's first pass runs one Interval after the restart, as its loop
// first ticks, and begins its CI-results runs where its heads leave the rest of its bound to them
// (CIResultsShare). The witness is a completed head with no record whose event is older than every
// held head's, and the run is the oldest CI-results run created in the hour before the restart, 59
// minutes before it, with no read recorded, ahead of 12 more with none, more than the runs' share
// of the bound reads at a call each five seconds; the sweep's older windows hold a run with no
// read in its oldest window and 150 runs whose reads an earlier process recorded. The first pass
// writes the witness's record and the run's result and ends in its listing of the hour, so the
// oldest window's run has no read after it, and a later pass records that run. A pass that takes
// the newest event first with no start read, that lists a new process's runs as a sweep alone,
// oldest window first, or that lists the hour before its runs began rather than the hour before
// the restart, leaves the witness unread or the run unlisted; that is the control.
func TestAProcessThatStartsBehindAHeldBacklogRepairsACompletedHeadAndRecordsACIResultsRunInItsFirstPass(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	runs := newCIResultsRuns(t, h)
	h.besideAListenerThatMarksRecords()

	const backlogPace = 5 * time.Second
	held := int(Interval/(2*backlogPace)) + 10
	for i := range held {
		pull := head(int64(100 + i))
		h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
		h.github.setCheckRuns(gitHubRepository, pull.sha,
			atHead(gitHubRepository, pull.sha, checkRun(int64(1000+i), "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
	}

	h.pass()
	if waiting := number(t, h.passLine(), "heads_waiting"); waiting != held {
		t.Fatalf("the preceding process left %d heads waiting, want the whole backlog of %d", waiting, held)
	}

	h.restart()
	restarted := h.ciClock.Now()
	h.logs = &syncBuffer{}
	h.reconciler.Logger = slog.New(slog.NewJSONHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h.reconciler.Pace = backlogPace
	h.reconciler.PassTimeout = Interval
	h.pacedBound()
	paced := h.bound.Now()
	// The restarted process's loop first runs a pass one Interval after the restart, as
	// cmd/dispatch's loop first ticks, on a clock its paced bound moves from paced on, so the pass
	// begins its CI-results runs where the heads' share of its bound ends.
	h.reconciler.now = func() time.Time { return restarted.Add(Interval + h.bound.Now().Sub(paced)) }

	h.seedHead(gitHubRepository, 7, headSHA, "open", longAgo.Add(-time.Hour))
	h.github.setCheckRuns(gitHubRepository, headSHA,
		checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	if state := h.stateAt(gitHubRepository, 7, headSHA); state != nil {
		t.Fatalf("the completed witness already has a CI record before the new process's first pass: %+v", state)
	}
	// The sweep's older windows: run 6000 completed with no read, the oldest of them, then 150 runs
	// an earlier process read, one each 11 hours from 71 days before the restart.
	const oldest, swept = int64(6000), 150
	runs.addAt(oldest, "completed", restarted.Add(-71*24*time.Hour-12*time.Hour))
	for i := range swept {
		id := int64(6001 + i)
		runs.addAt(id, "completed", restarted.Add(-71*24*time.Hour+time.Duration(i)*11*time.Hour))
		h.readByAnEarlierProcess(id)
	}
	// The hour before the restart: run 8001, 59 minutes before it, then hourRuns more with no read,
	// one each 4 minutes from 50 minutes before it, more than the runs' share of the first pass
	// reads, so that pass's listing of the hour ends at its bound before the sweep begins.
	const hourRuns = 12
	runs.addAt(8001, "completed", restarted.Add(-59*time.Minute))
	for i := range hourRuns {
		runs.addAt(int64(8002+i), "completed", restarted.Add(-50*time.Minute+time.Duration(i)*4*time.Minute))
	}
	for _, id := range []int64{oldest, 8001} {
		if stored, found := h.readOf(id); found {
			t.Fatalf("CI-results run %d already has a read before the new process's first pass: %+v", id, stored)
		}
	}
	settlements := h.subscribe()

	h.pass()

	state := h.stateAt(gitHubRepository, 7, headSHA)
	if state == nil {
		t.Errorf("the new process's first pass left the completed witness without a CI record")
	} else if check := state.Checks["ci-ok"]; check.Status != "completed" || check.Conclusion != "success" {
		t.Errorf("the new process's first pass recorded ci-ok as %+v, want completed with success", check)
	}
	if stored, found := h.readOf(8001); !found || stored.Outcome != specresults.ReadRecorded {
		t.Errorf("the new process's first pass left CI-results run 8001 with outcome %q, found %t; want %q", stored.Outcome, found, specresults.ReadRecorded)
	}
	if stored, found := h.readOf(oldest); found {
		t.Errorf("the new process's first pass read CI-results run %d, in the sweep's oldest window: %+v; want it left to a later pass", oldest, stored)
	}
	line := h.passLine()
	if line["deadline_reached"] != true {
		t.Errorf("the new process's first pass reached its deadline = %v, want true", line["deadline_reached"])
	}
	if read := number(t, line, "heads"); read >= held+1 {
		t.Errorf("the new process's first pass read %d heads, want fewer than the backlog and witness, %d", read, held+1)
	}

	missing := h.lines(startMissingLine)
	if len(missing) != 1 {
		t.Errorf("the new process logged %d start lines for missing records, want only the witness's one", len(missing))
	} else if line := missing[0]; line["repository"] != gitHubRepository || line["pr"] != float64(7) || line["sha"] != headSHA {
		t.Errorf("the start line is %v, want %s#7 at %s", line, gitHubRepository, headSHA)
	}
	// The start read inspects the backlog and the witness, finds only the witness's record
	// missing, and finds the backlog's records carrying nothing.
	wantStartCounts(t, startSummary(t, h), held+1, 1, held, true)
	repairs := h.lines(repairedLine)
	if len(repairs) != 1 {
		t.Errorf("the new process logged %d repairs, want only the witness's one", len(repairs))
	} else if line := repairs[0]; line["repository"] != gitHubRepository || line["pr"] != float64(7) || line["sha"] != headSHA {
		t.Errorf("the repair line is %v, want %s#7 at %s", line, gitHubRepository, headSHA)
	}
	logs := h.logs.String()
	summaryAt := strings.Index(logs, startSummaryLine)
	repairAt := strings.Index(logs, repairedLine)
	if summaryAt < 0 || repairAt < 0 || summaryAt >= repairAt {
		t.Errorf("the start summary at %d must precede the repair line at %d", summaryAt, repairAt)
	}

	h.pass()
	if missing := h.lines(startMissingLine); len(missing) != 1 {
		t.Errorf("after the second pass the new process logged %d start lines for missing records, want still one", len(missing))
	}
	if summaries := h.lines(startSummaryLine); len(summaries) != 1 {
		t.Errorf("after the second pass the new process logged %d start summaries, want still one", len(summaries))
	}
	if stored, found := h.readOf(oldest); !found || stored.Outcome != specresults.ReadRecorded {
		t.Errorf("by the new process's second pass CI-results run %d, in the sweep's oldest window, has outcome %q, found %t; want %q",
			oldest, stored.Outcome, found, specresults.ReadRecorded)
	}

	if t.Failed() {
		return
	}
	settled := h.settlement(settlements, "after the new process's first pass")
	if settled.Number != pullNumber || settled.SHA != headSHA {
		t.Errorf("the settlement is of %s at %s, want %s at %s", settled.Number, settled.SHA, pullNumber, headSHA)
	}
	if settled.Failed.Count != 0 {
		t.Errorf("settlement = %+v, want no failed checks", settled)
	}
}

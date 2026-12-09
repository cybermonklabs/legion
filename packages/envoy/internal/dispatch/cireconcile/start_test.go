package cireconcile

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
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

// A process that starts with no waits repairs a completed head's missing CI record and records a
// completed CI-results run in its first pass, even behind more held heads than its bound fits.
// The preceding process reads completed fork heads no webhook marked, leaving each unread and
// waiting; a restart forgets those waits, and a completed head pushed after them is the witness.
// A pass that takes the oldest event first and spends its whole bound on those heads leaves the
// witness unread and lists no CI-results run; that is the control.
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
	h.logs = &syncBuffer{}
	h.reconciler.Logger = slog.New(slog.NewJSONHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h.reconciler.Pace = backlogPace
	h.reconciler.PassTimeout = Interval
	h.pacedBound()

	h.seedHead(gitHubRepository, 7, headSHA, "open", h.databaseTime(UnreadGrace+time.Minute))
	h.github.setCheckRuns(gitHubRepository, headSHA,
		checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	if state := h.stateAt(gitHubRepository, 7, headSHA); state != nil {
		t.Fatalf("the completed witness already has a CI record before the new process's first pass: %+v", state)
	}
	runs.add(8001, "completed")
	if stored, found := h.readOf(8001); found {
		t.Fatalf("CI-results run 8001 already has a read before the new process's first pass: %+v", stored)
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
	line := h.passLine()
	if line["deadline_reached"] != true {
		t.Errorf("the new process's first pass reached its deadline = %v, want true", line["deadline_reached"])
	}
	if read := number(t, line, "heads"); read >= held+1 {
		t.Errorf("the new process's first pass read %d heads, want fewer than the backlog and witness, %d", read, held+1)
	}

	const (
		missingMessage = "ci reconcile start: no record for head"
		summaryMessage = "ci reconcile start: records read"
		repairMessage  = "ci reconcile repaired a head's CI record"
	)
	missing := h.lines(missingMessage)
	if len(missing) != 1 {
		t.Errorf("the new process logged %d start lines for missing records, want only the witness's one", len(missing))
	} else if line := missing[0]; line["repository"] != gitHubRepository || line["pr"] != float64(7) || line["sha"] != headSHA {
		t.Errorf("the start line is %v, want %s#7 at %s", line, gitHubRepository, headSHA)
	}
	summaries := h.lines(summaryMessage)
	if len(summaries) != 1 {
		t.Errorf("the new process logged %d start summaries, want one", len(summaries))
	} else {
		summary := summaries[0]
		if inspected := number(t, summary, "heads_inspected"); inspected != held+1 {
			t.Errorf("the start read inspected %d heads, want the backlog and witness, %d", inspected, held+1)
		}
		if missing := number(t, summary, "records_missing"); missing != 1 {
			t.Errorf("the start read found %d missing records, want only the witness's one", missing)
		}
		if uncarried := number(t, summary, "records_uncarried"); uncarried != held {
			t.Errorf("the start read found %d records carrying nothing, want the backlog's %d", uncarried, held)
		}
		if summary["complete"] != true {
			t.Errorf("the start read's complete = %v, want true", summary["complete"])
		}
	}
	repairs := h.lines(repairMessage)
	if len(repairs) != 1 {
		t.Errorf("the new process logged %d repairs, want only the witness's one", len(repairs))
	} else if line := repairs[0]; line["repository"] != gitHubRepository || line["pr"] != float64(7) || line["sha"] != headSHA {
		t.Errorf("the repair line is %v, want %s#7 at %s", line, gitHubRepository, headSHA)
	}
	logs := h.logs.String()
	summaryAt := strings.Index(logs, summaryMessage)
	repairAt := strings.Index(logs, repairMessage)
	if summaryAt < 0 || repairAt < 0 || summaryAt >= repairAt {
		t.Errorf("the start summary at %d must precede the repair line at %d", summaryAt, repairAt)
	}

	h.pass()
	if missing := h.lines(missingMessage); len(missing) != 1 {
		t.Errorf("after the second pass the new process logged %d start lines for missing records, want still one", len(missing))
	}
	if summaries := h.lines(summaryMessage); len(summaries) != 1 {
		t.Errorf("after the second pass the new process logged %d start summaries, want still one", len(summaries))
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

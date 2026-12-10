package delivery

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

// The original CI-results repair cases run through delivery's actual runOnce.
// Request and store assertions replace the deleted CI-head pass's summary-line
// counters; the GitHub-read recorder distinguishes a tolerated 404 from a failed
// listing without swapping the process-wide logger in these parallel tests.
func TestAPassRecordsACIResultsRunNoEventBrought(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	start := h.moments.Now()
	h.github.addAt(8001, "completed", start.Add(-3*time.Hour))
	h.github.addAt(8002, "completed", start.Add(-2*time.Hour))
	h.github.addAt(8003, "in_progress", start.Add(-time.Hour))
	if _, err := specresults.RefuseRead(h.ctx, h.pool, specresults.RunRead{
		RunKey: specresults.RunKey{Repository: deliveryRepo, RunID: 8002, Attempt: 1}, Project: repairProject,
		WorkflowPath: contracts.CIResultsPath, Event: "schedule", HeadSHA: ciResultsHead,
	}, "RUN_NOT_THE_PAIRS", "an earlier read refused it"); err != nil {
		t.Fatalf("record the read of run 8002: %v", err)
	}
	if stored, found := h.readOf(8001); found {
		t.Fatalf("before any event or pass, run 8001 has read %+v; want none", stored)
	}

	h.pass()
	h.requireRecorded(8001)
	results, err := specresults.Results(h.ctx, h.pool, repairProject, ciResultsHead, "")
	if err != nil || len(results) != 1 || results[0].Attestation.Predicate.Check != "widget-passes" || results[0].Attestation.Predicate.Verdict != "pass" {
		t.Fatalf("the results = %+v, %v; want widget-passes pass alone", results, err)
	}
	if asked := h.github.countPath(0, repairRunRead(8002)) + h.github.countPath(0, repairRunRead(8003)); asked != 0 {
		t.Fatalf("the pass read run 8002 or 8003 from GitHub %d times, want none: one is read already, the other not completed", asked)
	}
	h.requireReads(1)

	h.pass()
	if again := h.github.countPath(h.lastSent, repairRunRead(8001)); again != 0 {
		t.Fatalf("the second pass read run 8001 from GitHub %d times, want none", again)
	}
	h.requireReads(0)
}

func TestARateLimitEndsAPassAtTheCIResultsRuns(t *testing.T) {
	t.Parallel()
	pushListing := repairListing(contracts.CIResultsPushPath)
	for _, row := range []struct{ name, limited string }{
		{name: "at the listing", limited: pushListing},
		{name: "at a run's read", limited: repairRunRead(8001)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newRepairRig(t)
			h.github.add(8001, "completed")
			h.github.rateLimitNext(row.limited)

			h.pass()
			h.requireAttempt(false, "rate-limited")
			h.requireReads(0)
			if stored, found := h.readOf(8001); found {
				t.Fatalf("the rate-limited pass recorded %+v, want run 8001 unread", stored)
			}
			if row.limited == pushListing && h.github.pages(0) != 1 {
				t.Fatalf("the pass listed %d times, want once: the limit at the first listing ends the pass", h.github.pages(0))
			}
			if row.limited != pushListing && h.github.countPath(0, row.limited) != 1 {
				t.Fatalf("the pass asked for the rate-limited run %d times, want once", h.github.countPath(0, row.limited))
			}
		})
	}
}

// No App client is the existing no-reader path: no new production toggle is
// needed. The configured control also makes omission of repair fail this test.
func TestAPassWithNoReaderListsNoCIResultsRun(t *testing.T) {
	t.Parallel()
	for _, reader := range []bool{false, true} {
		name := "no App client"
		if reader {
			name = "with the App client"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newRepairRig(t)
			h.github.add(8001, "completed")
			if !reader {
				h.useClient(nil)
			}
			h.pass()
			if !reader {
				if listed := h.github.pages(0); listed != 0 {
					t.Fatalf("the pass listed CI-results runs %d times, want none", listed)
				}
				if stored, found := h.readOf(8001); found {
					t.Fatalf("the pass with no reader recorded %+v, want no read", stored)
				}
				return
			}
			h.requireRecorded(8001)
		})
	}
}

func TestAListingOfAWorkflowTheRepositoryDoesNotHoldIsNoFailure(t *testing.T) {
	t.Parallel()
	pushListing := repairListing(contracts.CIResultsPushPath)
	for _, status := range []int{http.StatusNotFound, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			h := newRepairRig(t)
			h.github.add(8001, "completed")
			h.github.answerStatus(pushListing, status)

			h.pass()
			if status == http.StatusNotFound {
				h.requireAttempt(true, "")
			} else {
				h.requireAttempt(false, "500")
				if !strings.Contains(h.attempts[0].cause, "ci-results-push.yaml") {
					t.Fatalf("the failure %q does not name the workflow listing", h.attempts[0].cause)
				}
			}
			h.requireRecorded(8001)
			h.requireReads(1)
		})
	}
}

func TestASecondPassListsCIResultsRunsFromTheWatermark(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	start := h.moments.Now()
	for k := int64(1); k <= 25; k++ {
		h.github.addAt(8000+k, "completed", start.Add(-time.Duration(k)*6*time.Hour))
	}

	h.pass()
	first := h.github.windows(0)
	if len(first) < 3 || !first[0].since.Equal(start.Add(-repairSweepReach)) {
		t.Fatalf("the first pass asked for %v, want windows from %s", first, start.Add(-repairSweepReach))
	}
	h.requireReads(25)
	for id := int64(8001); id <= 8025; id++ {
		h.requireRecorded(id)
	}
	pages := h.github.pages(h.lastSent)

	h.advance(ReconcileInterval)
	h.pass()
	second := h.github.windows(len(first))
	newest := first[len(first)-1]
	if len(second) == 0 || !second[0].since.Equal(newest.since.Add(-time.Second)) || !second[0].until.Equal(start.Add(ReconcileInterval)) {
		t.Fatalf("the second pass asked for %v, want its first window from %s, a second before the first pass's newest window %v, to %s",
			second, newest.since.Add(-time.Second), newest, start.Add(ReconcileInterval))
	}
	listed := 0
	for k := int64(1); k <= 25; k++ {
		created := start.Add(-time.Duration(k) * 6 * time.Hour)
		if !created.Before(second[0].since) {
			listed++
		}
	}
	if listed == 0 || listed > repairRunsPerWindow {
		t.Fatalf("the second pass lists %d completed runs, want only the newest window's 1..%d", listed, repairRunsPerWindow)
	}
	h.requireReads(0)
	if again := h.github.pages(h.lastSent); again >= pages {
		t.Fatalf("the second pass listed %d pages, the first %d; want fewer", again, pages)
	}
}

func TestARunTheListingDidNotFinishIsListedAndReadInTheNextPass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		reads  int
		unread func(*repairRig)
		mend   func(*repairRig)
	}{
		{"a run not completed", 2,
			func(h *repairRig) { h.github.setStatus(8003, "in_progress") },
			func(h *repairRig) { h.github.setStatus(8003, "completed") }},
		{"a run whose read failed", 3,
			func(h *repairRig) { h.github.answerStatus(repairRunRead(8003), http.StatusInternalServerError) },
			func(h *repairRig) { h.github.answerStatus(repairRunRead(8003), 0) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newRepairRig(t)
			start := h.moments.Now()
			h.github.addAt(8001, "completed", start.Add(-3*time.Hour))
			h.github.addAt(8003, "completed", start.Add(-2*time.Hour))
			h.github.addAt(8004, "completed", start.Add(-time.Hour))
			row.unread(h)

			h.pass()
			h.requireReads(row.reads)
			h.requireRecorded(8001, 8004)
			if _, found := h.readOf(8003); found {
				t.Fatal("the first pass recorded run 8003, want it unread")
			}
			row.mend(h)
			asked := len(h.github.windows(0))

			h.advance(ReconcileInterval)
			h.pass()
			second := h.github.windows(asked)
			if len(second) == 0 || !second[0].since.Equal(start.Add(-2*time.Hour)) {
				t.Fatalf("the second pass asked for %v, want windows from run 8003's creation, %s", second, start.Add(-2*time.Hour))
			}
			h.requireReads(1)
			h.requireRecorded(8003)
		})
	}
}

func TestAPassCutShortGoesOnFromWhereItStopped(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	start := h.moments.Now()
	created := func(id int64) time.Time { return start.Add(-time.Duration(8041-id) * 4 * time.Hour) }
	for id := int64(8001); id <= 8040; id++ {
		h.github.addAt(id, "completed", created(id))
	}
	h.github.rateLimitNext(repairRunRead(8030))

	h.pass()
	h.requireAttempt(false, "rate-limited")
	read := h.github.reads(h.lastSent)
	if _, found := h.readOf(8030); found || read == 0 || read >= 40 {
		t.Fatalf("the first pass read %d runs and recorded run 8030 %v, want some runs read and 8030 unread", read, found)
	}
	first := h.github.windows(0)

	h.advance(ReconcileInterval)
	h.pass()
	second := h.github.windows(len(first))
	if len(second) == 0 || !second[0].since.After(first[0].since) || second[0].since.After(created(8030)) {
		t.Fatalf("the second pass asked for %v, want its first window from after the first pass's %s and no later than run 8030's creation, %s",
			second, first[0].since, created(8030))
	}
	h.requireAttempt(true, "")
	if again := h.github.reads(h.lastSent); read+again != 40 {
		t.Fatalf("the passes read %d and %d runs, want the 40 runs read once", read, again)
	}
	for id := int64(8001); id <= 8040; id++ {
		h.requireRecorded(id)
	}
}

func TestTheCIResultsListingNeverReachesPastItsFloors(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	start := h.moments.Now()
	h.github.addAt(8001, "completed", start.Add(-repairSweepReach-time.Hour))
	h.github.addAt(8004, "completed", start.Add(-repairRerunLimit-time.Hour))
	h.github.addAt(8002, "in_progress", start.Add(-repairRetention+time.Hour))
	h.github.addAt(8003, "completed", start.Add(-time.Hour))

	h.pass()
	first := h.github.windows(0)
	if len(first) == 0 || !first[0].since.Equal(start.Add(-repairSweepReach)) {
		t.Fatalf("the first pass asked for %v, want windows from %s", first, start.Add(-repairSweepReach))
	}
	h.requireRecorded(8003, 8004)

	h.advance(2 * time.Hour)
	h.pass()
	second := h.github.windows(len(first))
	if floor := start.Add(2*time.Hour - repairRetention); len(second) == 0 || !second[0].since.Equal(floor) {
		t.Fatalf("the second pass asked for %v, want windows from %s, 7 days before it, and not from run 8002's creation", second, floor)
	}
	if asked := h.github.countPath(0, repairRunRead(8001)); asked != 0 {
		t.Fatalf("the passes read run 8001, created before the 72-day sweep reach, %d times, want none", asked)
	}
}

func TestAResumedSweepNeverReachesPastCIResultsSweepReach(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	start := h.moments.Now()
	h.github.addAt(8001, "in_progress", start.Add(-repairSweepReach+time.Hour))
	h.github.addAt(8002, "completed", start.Add(-time.Hour))

	h.pass()
	first := h.github.windows(0)
	if len(first) == 0 || !first[0].since.Equal(start.Add(-repairSweepReach)) {
		t.Fatalf("the first pass asked for %v, want windows from %s", first, start.Add(-repairSweepReach))
	}

	h.advance(2 * time.Hour)
	h.pass()
	second := h.github.windows(len(first))
	if floor := start.Add(2*time.Hour - repairSweepReach); len(second) == 0 || !second[0].since.Equal(floor) {
		t.Fatalf("the second pass asked for %v, want windows from %s, 72 days before it, and not from run 8001's creation, where the sweep stopped", second, floor)
	}
}

func TestAPassReadsAtMostCIResultsReadsPerPassRuns(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	start := h.moments.Now()
	created := func(k int64) time.Time { return start.Add(-time.Duration(k) * time.Hour) }
	for k := int64(1); k <= 105; k++ {
		h.github.addAt(9000-k, "completed", created(k))
	}

	h.pass()
	h.requireReads(repairReadsPerPass)
	for k := int64(6); k <= 105; k++ {
		h.requireRecorded(9000 - k)
	}
	for k := int64(1); k <= 5; k++ {
		if stored, found := h.readOf(9000 - k); found {
			t.Fatalf("the cap recorded %+v, want the newest 5 runs left unread", stored)
		}
	}
	first := h.github.windows(0)

	h.advance(ReconcileInterval)
	h.pass()
	second := h.github.windows(len(first))
	if len(second) == 0 || !second[0].since.Equal(created(5)) {
		t.Fatalf("the second pass asked for %v, want windows from the 101st run's creation, %s", second, created(5))
	}
	h.requireReads(5)
	for k := int64(1); k <= 105; k++ {
		h.requireRecorded(9000 - k)
	}
}

func TestTheDailySweepReadsAReRunOfARunOlderThanTheWatermark(t *testing.T) {
	t.Parallel()
	for _, failsOnce := range []bool{false, true} {
		name := "read by the sweep"
		if failsOnce {
			name = "its first read failing"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newRepairRig(t)
			start := h.moments.Now()
			for k := int64(1); k <= 25; k++ {
				h.github.addAt(8000+k, "completed", start.Add(-time.Duration(k)*6*time.Hour))
			}
			const rerun = 8020
			created := start.Add(-120 * time.Hour)
			readOfSecond := func() bool {
				_, found := h.readOfAttempt(rerun, 2)
				return found
			}

			h.pass()
			h.requireRecorded(rerun)
			h.github.rerun(rerun, 2)

			h.advance(ReconcileInterval)
			asked, sent := len(h.github.windows(0)), h.github.count()
			h.pass()
			if before := h.github.windows(asked); len(before) == 0 || !before[0].since.After(created) {
				t.Fatalf("the pass before the sweep asked for %v, want windows from the watermark, after run %d's creation", before, rerun)
			}
			if readOfSecond() || h.github.countPath(sent, repairRunRead(rerun)) != 0 {
				t.Fatalf("the pass before the sweep read the second attempt of run %d, want it left to the sweep", rerun)
			}

			h.advance(repairSweepInterval)
			if failsOnce {
				h.github.answerStatus(repairRunRead(rerun), http.StatusInternalServerError)
			}
			asked = len(h.github.windows(0))
			h.pass()
			sweep := h.github.windows(asked)
			if floor := start.Add(ReconcileInterval + repairSweepInterval - repairSweepReach); len(sweep) == 0 || !sweep[0].since.Equal(floor) {
				t.Fatalf("the sweep asked for %v, want windows from %s, 72 days ago", sweep, floor)
			}
			h.requireReads(1)
			if !failsOnce {
				if !readOfSecond() {
					t.Fatalf("the sweep did not record a read of the second attempt of run %d", rerun)
				}
				return
			}
			if readOfSecond() {
				t.Fatalf("the sweep recorded a failed read of the second attempt of run %d", rerun)
			}
			h.requireAttempt(false, "500")
			h.github.answerStatus(repairRunRead(rerun), 0)

			h.advance(ReconcileInterval)
			asked, sent = len(h.github.windows(0)), h.github.count()
			h.pass()
			if next := h.github.windows(asked); len(next) == 0 || !next[0].since.Equal(created) {
				t.Fatalf("the pass after the sweep asked for %v, want windows from run %d's creation, %s, where the sweep stopped", next, rerun, created)
			}
			if !readOfSecond() {
				t.Fatalf("the pass after the sweep did not record a read of the second attempt of run %d", rerun)
			}
			h.requireReads(1)
			if again := h.github.countPath(sent, repairRunRead(rerun)); again != 1 {
				t.Fatalf("the pass asked GitHub for run %d %d times, want the second attempt read once", rerun, again)
			}

			h.advance(ReconcileInterval)
			asked, sent = len(h.github.windows(0)), h.github.count()
			h.pass()
			if after := h.github.windows(asked); len(after) == 0 || !after[0].since.After(created) {
				t.Fatalf("the pass after that asked for %v, want windows from the watermark, after run %d's creation: the sweep is finished", after, rerun)
			}
			h.requireReads(0)
			if again := h.github.countPath(sent, repairRunRead(rerun)); again != 0 {
				t.Fatalf("the pass after that asked GitHub for run %d %d times, want none", rerun, again)
			}
		})
	}
}

func TestTheDailySweepReadsAReRunOfARunCreatedMoreThanSevenDaysAgo(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	start := h.moments.Now()
	const rerun = 8001
	h.github.addAt(rerun, "completed", start.Add(-10*24*time.Hour))
	h.github.addAt(8002, "completed", start.Add(-time.Hour))

	h.pass()
	h.requireRecorded(rerun)
	h.github.rerun(rerun, 2)

	h.advance(ReconcileInterval)
	asked := len(h.github.windows(0))
	h.pass()
	if before, floor := h.github.windows(asked), start.Add(ReconcileInterval-repairRetention); len(before) == 0 || !before[0].since.Equal(floor) {
		t.Fatalf("the pass before the sweep asked for %v, want windows from %s, 7 days ago", before, floor)
	}
	if stored, found := h.readOfAttempt(rerun, 2); found {
		t.Fatalf("the pass before the sweep recorded %+v, want the second attempt of run %d left to the sweep", stored, rerun)
	}

	h.advance(repairSweepInterval)
	asked = len(h.github.windows(0))
	h.pass()
	if sweep, floor := h.github.windows(asked), start.Add(ReconcileInterval+repairSweepInterval-repairSweepReach); len(sweep) == 0 || !sweep[0].since.Equal(floor) {
		t.Fatalf("the sweep asked for %v, want windows from %s, 72 days ago", sweep, floor)
	}
	if stored, found := h.readOfAttempt(rerun, 2); !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 1 {
		t.Fatalf("the record of the read of run %d's second attempt = %+v, %v; want recorded with 1 result", rerun, stored, found)
	}
	h.requireReads(1)
}

func TestTheSweepReadsAReRunThatCompletedPastTheRerunLimit(t *testing.T) {
	t.Parallel()
	for _, restart := range []bool{false, true} {
		name := "by the sweep that saw it running"
		if restart {
			name = "after a restart"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newRepairRig(t)
			start := h.moments.Now()
			now := start
			moveTo := func(when time.Time) { h.advance(when.Sub(now)); now = when }
			const rerun = 8001
			created := start.Add(repairSweepInterval - time.Hour - repairRerunLimit)
			limit := created.Add(repairRerunLimit)
			h.github.addAt(rerun, "completed", created)

			h.pass()
			h.requireRecorded(rerun)
			moveTo(limit.Add(-30 * time.Minute))
			h.github.rerun(rerun, 2)
			h.github.setStatus(rerun, "in_progress")

			moveTo(limit.Add(time.Hour))
			asked, sent := len(h.github.windows(0)), h.github.count()
			h.pass()
			if sweep := h.github.windows(asked); len(sweep) == 0 || !sweep[0].since.Equal(now.Add(-repairSweepReach)) {
				t.Errorf("the sweep past the limit asked for %v, want windows from %s, 72 days ago, before run %d's creation, %s", sweep, now.Add(-repairSweepReach), rerun, created)
			}
			if stored, found := h.readOfAttempt(rerun, 2); found || h.github.countPath(sent, repairRunRead(rerun)) != 0 {
				t.Fatalf("the sweep past the limit read run %d, whose second attempt is in progress, and recorded %+v, %v; want no read", rerun, stored, found)
			}

			if restart {
				h.restart()
			}
			moveTo(limit.Add(2 * time.Hour))
			h.github.setStatus(rerun, "completed")
			moveTo(limit.Add(3 * time.Hour))
			asked, sent = len(h.github.windows(0)), h.github.count()
			h.pass()
			if stored, found := h.readOfAttempt(rerun, 2); !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 1 {
				t.Errorf("the record of the read of run %d's second attempt = %+v, %v; want recorded with 1 result", rerun, stored, found)
			}
			h.requireReads(1)
			if again := h.github.countPath(sent, repairRunRead(rerun)); again != 1 {
				t.Errorf("the pass asked GitHub for run %d %d times, want the second attempt read once", rerun, again)
			}
			want, from := created, "the run's creation, where the sweep stopped"
			if restart {
				want, from = now.Add(-repairSweepReach), "72 days ago: the restarted process's first pass is a sweep"
			}
			if next := h.github.windows(asked); len(next) == 0 || !next[0].since.Equal(want) {
				t.Errorf("the pass after the attempt completed asked for %v, want windows from %s, %s", next, want, from)
			}

			moveTo(now.Add(ReconcileInterval))
			sent = h.github.count()
			h.pass()
			h.requireReads(0)
			if again := h.github.countPath(sent, repairRunRead(rerun)); again != 0 {
				t.Fatalf("the pass after that asked GitHub for run %d %d times, want none", rerun, again)
			}
		})
	}
}

func TestAPassRecordsACIResultsRunTheIntakeAcknowledgedWithoutARead(t *testing.T) {
	t.Parallel()
	for _, pending := range []bool{false, true} {
		name := "a failed read"
		if pending {
			name = "a pending read"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newRepairRig(t)
			start := h.moments.Now()
			h.github.addAt(8001, "completed", start.Add(-time.Hour))
			h.pass()
			h.requireRecorded(8001)

			h.github.addAt(8002, "completed", start.Add(time.Minute))
			if pending {
				h.github.setStatus(8002, "in_progress")
			} else {
				h.github.answerStatus(repairRunRead(8002), http.StatusBadGateway)
			}
			// This is intake's real reader, not a read fabricated in the repair rig.
			intake := NewCIResults(h.pool, h.github.client, refs.Renames{})
			waits := clocktest.New(start)
			intake.clock = waits
			var read CIRunRead
			var err error
			movePastPageRetries(t, waits, func() {
				read, err = intake.Read(h.ctx, repairProject, specresults.RunKey{Repository: deliveryRepo, RunID: 8002, Attempt: 1})
			})
			if pending && (err != nil || read.Outcome != CIRunPending) || !pending && err == nil {
				t.Fatalf("the intake's read of run 8002 = %+v, %v; want %s", read, err, name)
			}
			if stored, found := h.readOf(8002); found {
				t.Fatalf("the intake's %s recorded %+v, want no read stored", name, stored)
			}
			h.github.answerStatus(repairRunRead(8002), 0)
			h.github.setStatus(8002, "completed")

			h.advance(ReconcileInterval)
			h.pass()
			h.requireRecorded(8002)
			h.requireReads(1)
			if again := h.github.countPath(h.lastSent, repairRunRead(8002)); again != 1 {
				t.Fatalf("the pass asked GitHub for run 8002 %d times, want once", again)
			}

			h.advance(ReconcileInterval)
			h.pass()
			h.requireReads(0)
			if again := h.github.countPath(h.lastSent, repairRunRead(8002)); again != 0 {
				t.Fatalf("the pass after it asked GitHub for run 8002 %d times, want no read", again)
			}
		})
	}
}

func TestADailySweepCutShortGoesOnFromItsOwnPosition(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                 string
		older, stop, failing int64
		firstRead, nextRead  int
	}{
		{name: "by the read cap", older: 110, stop: 10, firstRead: repairReadsPerPass, nextRead: 12},
		{name: "by a failed read", older: 12, stop: 3, failing: 8003, firstRead: 14, nextRead: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newRepairRig(t)
			start := h.moments.Now()
			created := func(k int64) time.Time { return start.Add(-8*24*time.Hour - time.Duration(k)*4*time.Hour) }
			for k := int64(1); k <= row.older; k++ {
				h.github.addAt(8000+k, "completed", created(k))
			}
			h.github.addAt(9001, "completed", start.Add(-2*time.Hour))
			h.github.addAt(9002, "completed", start.Add(-time.Hour))
			if row.failing != 0 {
				h.github.answerStatus(repairRunRead(row.failing), http.StatusInternalServerError)
			}

			h.pass()
			h.requireReads(row.firstRead)
			if stored, found := h.readOf(8000 + row.stop); found {
				t.Fatalf("the first pass recorded %+v, want run %d unread", stored, 8000+row.stop)
			}
			h.github.answerStatus(repairRunRead(row.failing), 0)

			h.advance(ReconcileInterval)
			asked := len(h.github.windows(0))
			h.pass()
			if next := h.github.windows(asked); len(next) == 0 || !next[0].since.Equal(created(row.stop)) {
				t.Fatalf("the second pass asked for %v, want windows from run %d's creation, %s, where the sweep stopped, not from %s, the watermark's floor",
					next, 8000+row.stop, created(row.stop), start.Add(ReconcileInterval-repairRetention))
			}
			h.requireReads(row.nextRead)
			h.requireRecorded(9001, 9002)
			for k := int64(1); k <= row.older; k++ {
				h.requireRecorded(8000 + k)
			}

			h.advance(ReconcileInterval)
			asked = len(h.github.windows(0))
			h.pass()
			if after := h.github.windows(asked); len(after) == 0 || after[0].since.Before(start.Add(2*ReconcileInterval-repairRetention)) {
				t.Fatalf("the third pass asked for %v, want windows from the watermark, no earlier than %s: the sweep is finished", after, start.Add(2*ReconcileInterval-repairRetention))
			}
			h.requireReads(0)
		})
	}
}

func TestTheCIResultsRepairRunsWithNoDeliverySettings(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	h.github.add(8001, "completed")
	if settings, err := GetSettings(h.ctx, h.pool); !errors.Is(err, ErrNoSettings) {
		t.Fatalf("before the pass, settings = %+v, %v; want no delivery settings", settings, err)
	}

	h.pass()
	h.requireRecorded(8001)
	h.requireReads(1)
	if settings, err := GetSettings(h.ctx, h.pool); !errors.Is(err, ErrNoSettings) {
		t.Fatalf("after the pass, settings = %+v, %v; want no delivery settings created", settings, err)
	}
	for _, path := range []string{"/graphql", "/repos/" + deliveryRepo + "/actions/workflows/.github/workflows/deploy.yml/runs", "/repos/" + deliveryRepo + "/actions/workflows/.github/workflows/pr-checks.yml/runs"} {
		if asked := h.github.countPath(0, path); asked != 0 {
			t.Errorf("the pass with no delivery settings asked %s %d times, want delivery-timeline steps idle", path, asked)
		}
	}
	var stored int
	if err := h.pool.QueryRow(h.ctx, `select (select count(*) from delivery_pull_requests) + (select count(*) from delivery_runs)`).Scan(&stored); err != nil {
		t.Fatalf("count delivery timeline rows: %v", err)
	}
	if stored != 0 {
		t.Fatalf("the repair stored %d delivery timeline rows, want none", stored)
	}
}

func TestACIResultsRepairFailureSetsNoDeliveryError(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, path string
		limited    bool
	}{
		{name: "a failed listing", path: repairListing(contracts.CIResultsPath)},
		{name: "a failed run read", path: repairRunRead(8001)},
		{name: "a rate-limited run read", path: repairRunRead(8001), limited: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newRepairRig(t)
			seedDeliverySettings(t, h.ctx, h.pool)
			if err := RecordReconcileSuccess(h.ctx, h.pool, h.moments.Now().Add(-ReconcileInterval)); err != nil {
				t.Fatalf("record the earlier delivery success: %v", err)
			}
			h.github.add(8001, "completed")
			if row.limited {
				h.github.rateLimitNext(row.path)
			} else {
				h.github.answerStatus(row.path, http.StatusInternalServerError)
			}

			h.pass()
			if asked := h.github.countPath(h.lastSent, row.path); asked != 1 {
				t.Fatalf("the repair attempted %s %d times, want once: a missing repair cannot pass the delivery-error check", row.path, asked)
			}
			if stored, found := h.readOf(8001); found {
				t.Fatalf("the failed repair recorded %+v, want no read", stored)
			}
			cause := "500"
			if row.limited {
				cause = "rate-limited"
			}
			h.requireAttempt(false, cause)
			settings, err := GetSettings(h.ctx, h.pool)
			if err != nil || settings.LastError != nil || settings.LastReconcileAt == nil || !settings.LastReconcileAt.Equal(h.moments.Now()) {
				t.Fatalf("the settings after the repair failed = %+v, %v; want no delivery error and last_reconcile_at advanced to %s", settings, err, h.moments.Now())
			}
		})
	}
}

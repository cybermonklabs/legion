package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

// The CI-results repair cases run through the delivery reconcile's runOnce and check what the
// pass asked GitHub and what it stored; the GitHub-read recorder tells a tolerated 404 from a
// failed listing without swapping the process-wide logger in these parallel tests.
//
// GitHub holds completed runs of ci-results.yaml that no event brought and no read is recorded
// of, and no failed read owes any of them: the intake reads each run its event names, and
// Dispatch's webhook redelivery brings an event that never arrived. Two passes, the second past a
// restart, ask GitHub nothing and record nothing: no listing of either workflow's runs and no read
// of a run. A pass that lists the workflows' runs fails naming each request it sent.
func TestAPassThatOwesNoCIResultsReadAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	start := h.moments.Now()
	h.github.addAt(8001, "completed", start.Add(-3*time.Hour))
	h.github.addAt(8002, "completed", start.Add(-2*time.Hour))

	h.pass()
	h.restart()
	h.advance(ReconcileInterval)
	h.pass()

	if sent := h.github.since(0); len(sent) != 0 {
		t.Fatalf("the passes asked GitHub %d CI-results requests %+v, want none: no read is owed", len(sent), sent)
	}
	for _, id := range []int64{8001, 8002} {
		if stored, found := h.readOf(id); found {
			t.Fatalf("the passes recorded %+v of run %d, want no read", stored, id)
		}
	}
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

// A pass with no App client returns without a panic: it has no client to list or read a run with,
// so it records nothing. The same rig with the client records the run, so a pass that left the
// repair out fails this test.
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
				h.pass()
				return
			}
			h.pass()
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
	asked := h.github.windows(0)
	first := h.afterTheRecentListing(asked, start)
	if len(first) < 3 || !first[0].since.Equal(start.Add(-repairSweepReach)) {
		t.Fatalf("the first pass's sweep asked for %v, want windows from %s", first, start.Add(-repairSweepReach))
	}
	h.requireReads(25)
	for id := int64(8001); id <= 8025; id++ {
		h.requireRecorded(id)
	}
	pages := h.github.pages(h.lastSent)

	h.advance(ReconcileInterval)
	h.pass()
	second := h.github.windows(len(asked))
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
	asked := h.github.windows(0)
	first := h.afterTheRecentListing(asked, start)

	h.advance(ReconcileInterval)
	h.pass()
	second := h.github.windows(len(asked))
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
	asked := h.github.windows(0)
	first := h.afterTheRecentListing(asked, start)
	if len(first) == 0 || !first[0].since.Equal(start.Add(-repairSweepReach)) {
		t.Fatalf("the first pass's sweep asked for %v, want windows from %s", first, start.Add(-repairSweepReach))
	}
	h.requireRecorded(8003, 8004)

	h.advance(2 * time.Hour)
	h.pass()
	second := h.github.windows(len(asked))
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
	asked := h.github.windows(0)
	first := h.afterTheRecentListing(asked, start)
	if len(first) == 0 || !first[0].since.Equal(start.Add(-repairSweepReach)) {
		t.Fatalf("the first pass's sweep asked for %v, want windows from %s", first, start.Add(-repairSweepReach))
	}

	h.advance(2 * time.Hour)
	h.pass()
	second := h.github.windows(len(asked))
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
	// The recent listing reads run 8999 first. The sweep then reads the oldest 99; the cap
	// leaves runs 8994 through 8998, not the recent run.
	for k := int64(1); k <= 105; k++ {
		if 1 < k && k <= 6 {
			if stored, found := h.readOf(9000 - k); found {
				t.Fatalf("the cap recorded %+v, want runs 8994 through 8998 left unread", stored)
			}
			continue
		}
		h.requireRecorded(9000 - k)
	}
	first := h.github.windows(0)

	h.advance(ReconcileInterval)
	h.pass()
	second := h.github.windows(len(first))
	if len(second) == 0 || !second[0].since.Equal(created(6)) {
		t.Fatalf("the second pass asked for %v, want windows from the oldest run the cap left, %s", second, created(6))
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
			next := h.github.windows(asked)
			if restart {
				want, from = now.Add(-repairSweepReach), "72 days ago: the restarted process's first pass is a sweep"
				next = h.afterTheRecentListing(next, now)
			}
			if len(next) == 0 || !next[0].since.Equal(want) {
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

// A read the GitHub intake makes of the run an envelope names, and that fails (GitHub answers
// 500) or is pending, owes the run in Postgres: one row, keyed by the repository, the run and the
// attempt, however often the same envelope fails. The delivery reconcile's repair reads the run at
// the next pass, of a process restarted since: a read that records the run deletes the row, and no
// later pass reads it. A read that fails again keeps the row, read once; the pass before its
// backoff has passed asks GitHub nothing of it, and the first pass after reads it and deletes the
// row.
func TestAPassRecordsACIResultsRunTheIntakeAcknowledgedWithoutARead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                string
		pending, failsAgain bool
	}{
		{name: "a failed read"},
		{name: "a pending read", pending: true},
		{name: "a failed read that fails again", failsAgain: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newRepairRig(t)
			start := h.moments.Now()
			h.github.addAt(8002, "completed", start.Add(-time.Hour))
			if row.pending {
				h.github.setStatus(8002, "in_progress")
			} else {
				h.github.answerStatus(repairRunRead(8002), http.StatusInternalServerError)
			}
			envelope := repairEnvelope(t, "8002", "1", start)
			for delivery := 1; delivery <= 2; delivery++ {
				if err := h.deliver(envelope); err == nil {
					t.Fatalf("delivery %d: the intake answered no failure of its %s of run 8002", delivery, row.name)
				}
				if owed := h.owedRuns(); !slices.Equal(owed, []string{"8002 1 0"}) {
					t.Fatalf("after delivery %d of the envelope whose read failed, the owed runs are %q, want run 8002 attempt 1 owed once, read 0 times", delivery, owed)
				}
			}
			if stored, found := h.readOf(8002); found {
				t.Fatalf("the intake's %s recorded %+v, want no read stored", row.name, stored)
			}
			if !row.failsAgain {
				h.github.answerStatus(repairRunRead(8002), 0)
				h.github.setStatus(8002, "completed")
			}

			h.restart()
			h.advance(ReconcileInterval)
			h.pass()
			h.requireReads(1)
			if row.failsAgain {
				if owed := h.owedRuns(); !slices.Equal(owed, []string{"8002 1 1"}) {
					t.Fatalf("after the repair's read failed again, the owed runs are %q, want run 8002 attempt 1 still owed, read once", owed)
				}
				h.github.answerStatus(repairRunRead(8002), 0)
				h.advance(ReconcileInterval)
				h.pass()
				if again := h.github.countPath(h.lastSent, repairRunRead(8002)); again != 0 {
					t.Fatalf("the pass inside the backoff after the failed read asked GitHub for run 8002 %d times, want none", again)
				}
				h.advance(ReconcileInterval)
				h.pass()
				h.requireReads(1)
			}
			h.requireRecorded(8002)
			if owed := h.owedRuns(); len(owed) != 0 {
				t.Fatalf("after the repair recorded the read, the owed runs are %q, want none", owed)
			}

			h.advance(ReconcileInterval)
			h.pass()
			if again := h.github.countPath(h.lastSent, repairRunRead(8002)); again != 0 {
				t.Fatalf("the pass after the read was recorded asked GitHub for run 8002 %d times, want none", again)
			}
		})
	}
}

// An envelope of a completed run whose run_attempt is malformed names no run the intake can read.
// The intake owes one listing of the envelope's workflow, over the day before the run's completion
// as the envelope gives it (updated_at), once however often the envelope comes. The next pass
// lists that window alone, once, reads the completed run of it no read is recorded of, and owes
// nothing after: the pass after it asks GitHub nothing. A run created before the window is not read.
func TestAnEnvelopeThatNamesNoRunOwesOneListingOfItsWindow(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	start := h.moments.Now()
	completed := start.Add(-10 * time.Minute)
	window := repairWindow{since: completed.Add(-24 * time.Hour), until: completed}
	h.github.addAt(8001, "completed", window.since.Add(-time.Hour))
	h.github.addAt(8002, "completed", completed.Add(-30*time.Minute))
	envelope := repairEnvelope(t, "8002", "2147483648", completed)
	want := []string{fmt.Sprintf("%s %s %s 0", contracts.CIResultsPath, window.since.Format(time.RFC3339), window.until.Format(time.RFC3339))}
	for delivery := 1; delivery <= 2; delivery++ {
		if err := h.deliver(envelope); err == nil || !strings.Contains(err.Error(), "malformed run_attempt") {
			t.Fatalf("delivery %d: the intake answered %v, want its malformed run_attempt", delivery, err)
		}
		if owed := h.owedListings(); !slices.Equal(owed, want) {
			t.Fatalf("after delivery %d of the envelope that names no run, the owed listings are %q, want %q", delivery, owed, want)
		}
	}
	if owed := h.owedRuns(); len(owed) != 0 {
		t.Fatalf("the envelope that names no run owes the runs %q, want none", owed)
	}

	h.pass()
	if asked := h.github.windows(0); len(asked) != 1 || !asked[0].since.Equal(window.since) || !asked[0].until.Equal(window.until) {
		t.Fatalf("the pass listed the windows %v, want the owed window %v alone", asked, window)
	}
	h.requireReads(1)
	h.requireRecorded(8002)
	if stored, found := h.readOf(8001); found {
		t.Fatalf("the pass recorded %+v of run 8001, created before the owed window; want no read", stored)
	}
	if owed := h.owedListings(); len(owed) != 0 {
		t.Fatalf("after the owed listing read every run of its window, the owed listings are %q, want none", owed)
	}

	h.advance(ReconcileInterval)
	h.pass()
	if sent := h.github.since(h.lastSent); len(sent) != 0 {
		t.Fatalf("the pass after the owed listing asked GitHub %+v, want nothing", sent)
	}
}

func TestADailySweepCutShortGoesOnFromItsOwnPosition(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                 string
		older, stop, failing int64
		firstRead, nextRead  int
	}{
		{name: "by the read cap", older: 110, stop: 11, firstRead: repairReadsPerPass, nextRead: 12},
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
		asked      int
	}{
		{name: "a failed listing", path: repairListing(contracts.CIResultsPath), asked: 2},
		{name: "a failed run read", path: repairRunRead(8001), asked: 2},
		{name: "a rate-limited run read", path: repairRunRead(8001), limited: true, asked: 1},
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
			if asked := h.github.countPath(h.lastSent, row.path); asked != row.asked {
				t.Fatalf("the repair attempted %s %d times, want %d across the recent listing and sweep: a missing repair cannot pass the delivery-error check", row.path, asked, row.asked)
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

// A secondary GraphQL limit holds this installation's REST calls too. Repair must therefore
// record the unseen run before a merged-PR backlog reaches that limit, in this same pass.
func TestACIResultsRunIsReadInAPassBehindADeliveryBacklog(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	settings := seedDeliverySettings(t, h.ctx, h.pool)
	start := h.moments.Now()
	h.github.add(8001, "completed")
	// The deploy repository, its excluded search population and the CI-results repository all
	// belong to installation 1. Excluded PRs cost no completing GitHub reads after the search.
	h.github.fake.installationRepos = []string{deliveryRepo, "acme/playground"}
	const backlog = 1200
	const limitedPage = 9
	var pages, cursorPages atomic.Int64
	limits := h.limitedClient(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || r.URL.Path != "/graphql" {
			return false
		}
		variables, ok := decodeGraphQLRequest(t, w, r)
		if !ok {
			return true
		}
		if pages.Add(1) == limitedPage {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `{"message":"You have exceeded a secondary rate limit"}`)
			return true
		}
		var since, until time.Time
		var err error
		for _, field := range strings.Fields(variables["q"].(string)) {
			if window, found := strings.CutPrefix(field, "merged:"); found {
				since, until, err = parseCreatedWindow(window)
				break
			}
		}
		if err != nil || since.IsZero() || until.IsZero() {
			refuseRequest(t, w, "merged-PR query has no valid window: %v, %v", variables, err)
			return true
		}
		var nodes []map[string]any
		for i := range backlog {
			merged := start.Add(-BackfillWindow + time.Duration(i)*(BackfillWindow/backlog) + time.Second)
			if merged.Before(since) || merged.After(until) {
				continue
			}
			node := searchNodeJSON(i+1, "an excluded repository's merge", "octocat",
				merged.Add(-time.Hour).Format(time.RFC3339), merged.Format(time.RFC3339))
			node["url"] = fmt.Sprintf("https://github.com/acme/playground/pull/%d", i+1)
			nodes = append(nodes, node)
		}
		offset := 0
		if cursor, _ := variables["after"].(string); cursor != "" {
			cursorPages.Add(1)
			offset, err = strconv.Atoi(cursor)
			if err != nil || offset < 0 || offset >= len(nodes) {
				refuseRequest(t, w, "invalid merged-PR cursor %q for %d nodes", cursor, len(nodes))
				return true
			}
		}
		end := min(offset+100, len(nodes))
		mustEncode(t, w, searchResponseJSON(len(nodes), nodes[offset:end], end < len(nodes), strconv.Itoa(end)))
		return true
	})
	token, err := h.github.client.RepositoryToken(h.ctx, "acme", "widgets")
	if err != nil || h.github.client.TokenScope(token) != githubapp.InstallationScope(1) {
		t.Fatalf("resolve the shared installation's token: scope %q, %v", h.github.client.TokenScope(token), err)
	}

	h.pass()

	if pages.Load() != limitedPage || cursorPages.Load() < 2 {
		t.Fatalf("the search read %d pages, %d with a cursor, want multiple pages before its secondary limit on page %d", pages.Load(), cursorPages.Load(), limitedPage)
	}
	through, err := ReconcileProgressThrough(h.ctx, h.pool, mergedPullRequestsStep(1), searchProgressScope(settings))
	if err != nil || !through.After(start.Add(-BackfillWindow)) || !through.Before(start) {
		t.Fatalf("search progress = %s, %v; want a completed older window and backlog left before %s", through, err, start)
	}
	if held, found, err := limits.InForce(h.ctx, githubapp.InstallationScope(1)); err != nil || !found {
		t.Fatalf("the secondary search limit did not hold the shared installation: %+v, %t, %v", held, found, err)
	}
	if primary, found, err := limits.Get(h.ctx, githubapp.GraphQLInstallationScope(1)); err != nil || found {
		t.Fatalf("the search recorded a primary GraphQL-only limit instead of a secondary installation limit: %+v, %t, %v", primary, found, err)
	}
	sent := h.github.count()
	_, _, _, err = h.github.client.Read(h.ctx, token, repairRunRead(8001))
	if held, ok := githubapp.AsRateLimit(err); !ok || !held.Held || held.Scope != githubapp.InstallationScope(1) {
		t.Fatalf("a REST read after the search's secondary limit = %v; want the shared installation's held limit", err)
	}
	if asked := h.github.count() - sent; asked != 0 {
		t.Fatalf("the held REST read sent %d HTTP requests, want none", asked)
	}
	h.requireRecorded(8001)
}

// The repair has its own one-minute deadline, not a deadline on the delivery pass. Its oldest-
// first sweep must leave a resume position at that deadline while delivery still records a run.
func TestACIResultsSweepLongerThanItsBoundStopsThereAndTheDeliveryStepsRun(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	settings := seedDeliverySettings(t, h.ctx, h.pool)
	start := h.moments.Now()
	const deployRun = int64(9001)
	deploy := &backfillFake{t: t, runs: []map[string]any{backfillRun(deployRun, start.Add(-time.Hour))}, perPage: 10}
	h.limitedClient(func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/repos/" + deliveryRepo + "/actions/workflows/" + settings.DeployWorkflowPath + "/runs":
			deploy.list(w, r)
			return true
		case fmt.Sprintf("/repos/%s/actions/runs/%d/jobs", deliveryRepo, deployRun):
			mustEncode(t, w, map[string]any{"total_count": 0, "jobs": []any{}})
			return true
		}
		return false
	})
	// Every old run already has a read, so the 100-read cap cannot stop this sweep. Its 640
	// runs require more than 120 pages at ten runs per window, hence more than a minute at
	// the real 500 ms request pace. None is inside the process-first recent window.
	const sweptRuns = 640
	for i := range sweptRuns {
		id := int64(10000 + i)
		h.github.addAt(id, "completed", start.Add(-repairSweepReach+time.Hour+time.Duration(i)*(71*24*time.Hour/sweptRuns)))
		if _, err := specresults.RefuseRead(h.ctx, h.pool, specresults.RunRead{
			RunKey: specresults.RunKey{Repository: deliveryRepo, RunID: id, Attempt: 1}, Project: repairProject,
			WorkflowPath: contracts.CIResultsPath, Event: "schedule", HeadSHA: ciResultsHead,
		}, "READ_BEFORE", "an earlier process read the run"); err != nil {
			t.Fatalf("record the earlier read of run %d: %v", id, err)
		}
	}
	requireRecordedDeployRun(t, h, deployRun, 0)

	bound := h.passAtRepairBound()

	if !bound.reached || !errors.Is(bound.atBound, context.DeadlineExceeded) {
		t.Fatalf("at the repair's one-minute bound: reached=%t, repair context error=%v; want its own deadline reached, without cancelling delivery", bound.reached, bound.atBound)
	}
	requireRecordedDeployRun(t, h, deployRun, 1)
	// The deploy row is the durable witness; both its listing and the repair used the real App
	// client and installation 1's ledger. The sweep's private position must survive this pass.
	key := ciRunsKey{repository: deliveryRepo, path: contracts.CIResultsPath}
	position := h.reconciler.ciRuns[key]
	if position.resume.IsZero() || !position.resume.After(start.Add(-repairSweepReach)) || !position.sweptAt.IsZero() {
		t.Fatalf("the bounded sweep's state = %+v; want an unfinished sweep with forward progress", position)
	}
	if reads := h.github.reads(h.lastSent); reads != 0 {
		t.Fatalf("the sweep re-read %d runs whose reads were already recorded, want none", reads)
	}
	asked := len(h.github.windows(0))
	h.advance(ReconcileInterval)

	nextBound := h.passAtRepairBound()

	if nextBound.reached && !errors.Is(nextBound.atBound, context.DeadlineExceeded) {
		t.Fatalf("the next repair exceeded its own bound: %v", nextBound.atBound)
	}
	next := h.github.windows(asked)
	if len(next) == 0 || !next[0].since.Equal(position.resume.Truncate(time.Second)) {
		t.Fatalf("the next pass asked for %v; want the sweep resumed from %s, not restarted at its floor", next, position.resume)
	}
	after := h.reconciler.ciRuns[key]
	if after.sweptAt.IsZero() && !after.resume.After(position.resume) {
		t.Fatalf("the resumed sweep made no progress: before %+v, after %+v", position, after)
	}
	if got := storedRunIDs(t, h.reconciler); !slices.Equal(got, []int64{deployRun}) {
		t.Fatalf("delivery's stored runs = %v, want only the unseen deploy run %d", got, deployRun)
	}
}

package delivery

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

// TestAPassRecordsACIResultsRunNoEventBrought: a pass lists the completed CI-results runs of a
// project's default repository and reads the one whose latest attempt no read is recorded of: it
// records its result, as an event's read would. It reads nothing of a run whose read is recorded
// already, nor of a run that is not completed, and its line counts the runs it listed, read and
// recorded. The pass after it lists from the run not completed, the newest, so it lists no
// completed run and reads none.
func TestAPassRecordsACIResultsRunNoEventBrought(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	runs := newCIResultsRuns(t, h)
	start := h.reconciler.clock().UTC()
	runs.addAt(8001, "completed", start.Add(-3*time.Hour))
	runs.addAt(8002, "completed", start.Add(-2*time.Hour))
	runs.addAt(8003, "in_progress", start.Add(-time.Hour))
	if _, err := specresults.RefuseRead(h.ctx, h.pool, specresults.RunRead{
		RunKey: specresults.RunKey{Repository: rowRepository, RunID: 8002, Attempt: 1}, Project: "CIR1",
		WorkflowPath: contracts.CIResultsPath, Event: "schedule", HeadSHA: runsHead,
	}, "RUN_NOT_THE_PAIRS", "an earlier read refused it"); err != nil {
		t.Fatalf("record the read of run 8002: %v", err)
	}

	h.pass()
	stored, found := h.readOf(8001)
	if !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 1 || stored.Project != "CIR1" {
		t.Fatalf("the record of run 8001's read = %+v, %v; want recorded for CIR1 with 1 result", stored, found)
	}
	results, err := specresults.Results(h.ctx, h.pool, "CIR1", runsHead, "")
	if err != nil || len(results) != 1 || results[0].Attestation.Predicate.Check != "widget-passes" || results[0].Attestation.Predicate.Verdict != "pass" {
		t.Fatalf("the results = %+v, %v; want widget-passes pass alone", results, err)
	}
	if asked := h.github.countPath(workflowRunRead(8002)) + h.github.countPath(workflowRunRead(8003)); asked != 0 {
		t.Fatalf("the pass read run 8002 or 8003 from GitHub %d times, want none: one is read already, the other not completed", asked)
	}
	if got, want := runCounts(t, h.passLine()), [6]int{2, 1, 1, 0, 0, 0}; got != want {
		t.Fatalf("the pass line's run counts (listed, read, recorded, refused, pending, failed) = %v, want %v", got, want)
	}

	sent := h.github.count()
	h.pass()
	if again := len(h.github.sincePath(sent, workflowRunRead(8001))); again != 0 {
		t.Fatalf("the second pass read run 8001 from GitHub %d times, want none", again)
	}
	if got, want := runCounts(t, h.passLine()), [6]int{0, 0, 0, 0, 0, 0}; got != want {
		t.Fatalf("the second pass line's run counts = %v, want %v", got, want)
	}
}

// TestARateLimitEndsAPassAtTheCIResultsRuns: a rate limit GitHub answers the listing of
// ci-results-push.yaml's runs with ends the pass there, so it lists no run of ci-results.yaml; one
// it answers the read of a listed run with ends the pass at that run, which stays unread. Either
// way the line says the pass was rate limited.
func TestARateLimitEndsAPassAtTheCIResultsRuns(t *testing.T) {
	t.Parallel()
	pushListing := "/repos/" + rowRepository + "/actions/workflows/" + contracts.CIResultsPushPath + "/runs"
	for _, row := range []struct {
		name, limited string
		counts        [6]int
	}{
		{name: "at the listing", limited: pushListing},
		{name: "at a run's read", limited: workflowRunRead(8001), counts: [6]int{1, 0, 0, 0, 0, 0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			runs := newCIResultsRuns(t, h)
			runs.add(8001, "completed")
			h.github.rateLimitNext(row.limited)

			h.pass()
			line := h.passLine()
			if line["rate_limited"] != true {
				t.Fatalf("the pass line = %v, want rate_limited", line)
			}
			if got := runCounts(t, line); got != row.counts {
				t.Fatalf("the pass line's run counts = %v, want %v", got, row.counts)
			}
			if stored, found := h.readOf(8001); found {
				t.Fatalf("the rate-limited pass recorded %+v, want run 8001 unread", stored)
			}
			if row.limited == pushListing && h.github.byRoute()["GET /repos/{owner}/{repo}/actions/workflows/{file}/runs"] != 1 {
				t.Fatalf("the pass listed %d times, want once: the limit at the first listing ends the pass",
					h.github.byRoute()["GET /repos/{owner}/{repo}/actions/workflows/{file}/runs"])
			}
		})
	}
}

// TestAPassWithNoReaderListsNoCIResultsRun: a repair with no reader of CI-results runs, a
// test's that is not about them, lists no run.
func TestAPassWithNoReaderListsNoCIResultsRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	runs := newCIResultsRuns(t, h)
	runs.add(8001, "completed")
	h.reconciler.CIResults = nil
	h.pass()
	if listed := h.github.byRoute()["GET /repos/{owner}/{repo}/actions/workflows/{file}/runs"]; listed != 0 {
		t.Fatalf("the pass listed CI-results runs %d times, want none", listed)
	}
}

// TestAListingOfAWorkflowTheRepositoryDoesNotHoldIsNoFailure: GitHub answers the listing of a
// workflow file the repository does not hold 404, which every repository a project defaults to but
// one whose CI runs the two workflows answers. The pass reads that as no run, names nothing at WARN,
// and lists the other workflow's runs. GitHub's 500 to the listing is the control: a failure the
// pass names at WARN, after which it still lists the other workflow's runs.
func TestAListingOfAWorkflowTheRepositoryDoesNotHoldIsNoFailure(t *testing.T) {
	t.Parallel()
	pushListing := "/repos/" + rowRepository + "/actions/workflows/" + contracts.CIResultsPushPath + "/runs"
	const warning = "dispatch: CI-results repair listed no CI-results runs of a workflow"
	for _, row := range []struct {
		status int
		warned bool
	}{
		{status: http.StatusNotFound},
		{status: http.StatusInternalServerError, warned: true},
	} {
		t.Run(http.StatusText(row.status), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			runs := newCIResultsRuns(t, h)
			runs.add(8001, "completed")
			h.github.answerStatus(pushListing, row.status)

			h.pass()
			if warned := h.logged(warning); warned != row.warned {
				t.Fatalf("the pass logged %q: %v, want %v; logged:\n%s", warning, warned, row.warned, h.logs.String())
			}
			if stored, found := h.readOf(8001); !found || stored.Outcome != specresults.ReadRecorded {
				t.Fatalf("the record of run 8001's read = %+v, %v; want recorded: the other workflow's runs are listed", stored, found)
			}
			// Run 8001, created an hour before the pass, is listed by the hour's listing, which
			// reads it (readRecentRuns), and again by the sweep.
			if got, want := runCounts(t, h.passLine()), [6]int{2, 1, 1, 0, 0, 0}; got != want {
				t.Fatalf("the pass line's run counts = %v, want %v", got, want)
			}
		})
	}
}

// clearLimits forgets every rate limit the shared ledger holds, as their end passing does.
func (h *harness) clearLimits() {
	h.t.Helper()
	if _, err := h.pool.Exec(h.ctx, `delete from github_rate_limits`); err != nil {
		h.t.Fatalf("clear the rate limits: %v", err)
	}
}

// TestASecondPassListsCIResultsRunsFromTheWatermark: a process's first pass lists the hour before
// it (readRecentRuns), then, a sweep, the runs of the last CIResultsSweepReach, in windows of a page
// that it walks oldest first, and reads every one. The pass after it asks GitHub for the runs
// created from the start of the first pass's newest window alone, the end of the window before
// it, so it lists that window again and no older run, and costs fewer pages.
func TestASecondPassListsCIResultsRunsFromTheWatermark(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	for k := int64(1); k <= 25; k++ {
		runs.addAt(8000+k, "completed", start.Add(-time.Duration(k)*6*time.Hour))
	}

	h.pass()
	asked := runs.windows(0)
	first := afterTheRecentListing(t, h.reconcile, asked, start)
	if len(first) < 3 || !first[0].since.Equal(start.Add(-CIResultsSweepReach)) {
		t.Fatalf("the first pass's sweep asked for %v, want windows from %s", first, start.Add(-CIResultsSweepReach))
	}
	if got, want := runCounts(t, h.passLine()), [6]int{25, 25, 25, 0, 0, 0}; got != want {
		t.Fatalf("the first pass line's run counts = %v, want %v", got, want)
	}
	pages := number(t, h.passLine(), "ci_results_run_pages")

	advance(ReconcileInterval)
	h.pass()
	second := runs.windows(len(asked))
	newest := first[len(first)-1]
	if len(second) == 0 || !second[0].since.Equal(newest.since.Add(-time.Second)) || !second[0].until.Equal(start.Add(ReconcileInterval)) {
		t.Fatalf("the second pass asked for %v, want its first window from %s, a second before the first pass's newest window %v, to %s",
			second, newest.since.Add(-time.Second), newest, start.Add(ReconcileInterval))
	}
	line := h.passLine()
	if counts := runCounts(t, line); counts[0] == 0 || counts[0] > ciResultsRunsPerWindow || counts[1] != 0 {
		t.Fatalf("the second pass line's run counts = %v, want the newest window's runs listed and none read", counts)
	}
	if again := number(t, line, "ci_results_run_pages"); again >= pages {
		t.Fatalf("the second pass listed %d pages, the first %d; want fewer", again, pages)
	}
}

// TestARunTheListingDidNotFinishIsListedAndReadInTheNextPass: a run the first pass saw and did not
// finish, one not completed or one whose read failed, holds the watermark at its creation time, so
// the pass after it lists from that run, lists no older run, and reads it.
func TestARunTheListingDidNotFinishIsListedAndReadInTheNextPass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		first  [6]int
		unread func(*harness, *ciResultsRuns)
		mend   func(*harness, *ciResultsRuns)
	}{
		// Run 8004, created an hour before the first pass, is listed by the hour's listing, which
		// reads it (readRecentRuns), and again by the sweep.
		{
			name:   "a run not completed",
			first:  [6]int{3, 2, 2, 0, 0, 0},
			unread: func(_ *harness, runs *ciResultsRuns) { runs.setStatus(8003, "in_progress") },
			mend:   func(_ *harness, runs *ciResultsRuns) { runs.setStatus(8003, "completed") },
		},
		{
			name:  "a run whose read failed",
			first: [6]int{4, 3, 2, 0, 0, 1},
			unread: func(h *harness, _ *ciResultsRuns) {
				h.github.answerStatus(workflowRunRead(8003), http.StatusInternalServerError)
			},
			mend: func(h *harness, _ *ciResultsRuns) { h.github.answerStatus(workflowRunRead(8003), 0) },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			runs.addAt(8001, "completed", start.Add(-3*time.Hour))
			runs.addAt(8003, "completed", start.Add(-2*time.Hour))
			runs.addAt(8004, "completed", start.Add(-time.Hour))
			row.unread(h, runs)

			h.pass()
			if got := runCounts(t, h.passLine()); got != row.first {
				t.Fatalf("the first pass line's run counts = %v, want %v", got, row.first)
			}
			if _, found := h.readOf(8003); found {
				t.Fatal("the first pass recorded run 8003, want it unread")
			}
			row.mend(h, runs)
			asked := len(runs.windows(0))

			advance(ReconcileInterval)
			h.pass()
			second := runs.windows(asked)
			if len(second) == 0 || !second[0].since.Equal(start.Add(-2*time.Hour)) {
				t.Fatalf("the second pass asked for %v, want windows from run 8003's creation, %s", second, start.Add(-2*time.Hour))
			}
			if got, want := runCounts(t, h.passLine()), [6]int{2, 1, 1, 0, 0, 0}; got != want {
				t.Fatalf("the second pass line's run counts = %v, want %v: runs 8003 and 8004 listed, 8003 read", got, want)
			}
			if stored, found := h.readOf(8003); !found || stored.Outcome != specresults.ReadRecorded {
				t.Fatalf("the record of run 8003's read = %+v, %v; want recorded", stored, found)
			}
		})
	}
}

// TestAPassCutShortGoesOnFromWhereItStopped: a rate limit ends a process's first pass in the middle
// of its listing, at the read of run 8030. The pass after it lists from the last window the first
// finished, not from CIResultsSweepReach ago, where the first pass's sweep began and which that
// sweep, holding no run older than the watermark's floor, finished, and from no later than that
// run, and reads the runs the first did not: every run is read once.
func TestAPassCutShortGoesOnFromWhereItStopped(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	created := func(id int64) time.Time { return start.Add(-time.Duration(8041-id) * 4 * time.Hour) }
	for id := int64(8001); id <= 8040; id++ {
		runs.addAt(id, "completed", created(id))
	}
	h.github.rateLimitNext(workflowRunRead(8030))

	h.pass()
	line := h.passLine()
	if line["rate_limited"] != true {
		t.Fatalf("the first pass line = %v, want rate_limited", line)
	}
	read := number(t, line, "ci_results_runs_read")
	if _, found := h.readOf(8030); found || read == 0 || read >= 40 {
		t.Fatalf("the first pass read %d runs and recorded run 8030 %v, want some runs read and 8030 unread", read, found)
	}
	asked := runs.windows(0)
	first := afterTheRecentListing(t, h.reconcile, asked, start)
	h.clearLimits()

	advance(ReconcileInterval)
	h.pass()
	second := runs.windows(len(asked))
	if len(second) == 0 || !second[0].since.After(first[0].since) || second[0].since.After(created(8030)) {
		t.Fatalf("the second pass asked for %v, want its first window from after the first pass's %s and no later than run 8030's creation, %s",
			second, first[0].since, created(8030))
	}
	line = h.passLine()
	if again := number(t, line, "ci_results_runs_read"); line["rate_limited"] != false || read+again != 40 {
		t.Fatalf("the passes read %d and %d runs (second line %v), want the 40 runs read once", read, again, line)
	}
	for id := int64(8001); id <= 8040; id++ {
		if stored, found := h.readOf(id); !found || stored.Outcome != specresults.ReadRecorded {
			t.Fatalf("the record of run %d's read = %+v, %v; want recorded", id, stored, found)
		}
	}
}

// TestTheCIResultsListingNeverReachesPastItsFloors: a process's first pass, a sweep, lists from
// CIResultsSweepReach ago, so a run created before that is never listed, and it reads a run created
// more than CIResultsRerunLimit ago, whose re-run may have completed since. A run not completed
// holds the watermark at its creation, and once that is more than CIResultsRetention ago, two
// hours on, before the next sweep, the pass lists from CIResultsRetention ago, not from the run.
func TestTheCIResultsListingNeverReachesPastItsFloors(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	runs.addAt(8001, "completed", start.Add(-CIResultsSweepReach-time.Hour))
	runs.addAt(8004, "completed", start.Add(-CIResultsRerunLimit-time.Hour))
	runs.addAt(8002, "in_progress", start.Add(-CIResultsRetention+time.Hour))
	runs.addAt(8003, "completed", start.Add(-time.Hour))

	h.pass()
	asked := runs.windows(0)
	first := afterTheRecentListing(t, h.reconcile, asked, start)
	if len(first) == 0 || !first[0].since.Equal(start.Add(-CIResultsSweepReach)) {
		t.Fatalf("the first pass's sweep asked for %v, want windows from %s", first, start.Add(-CIResultsSweepReach))
	}
	for _, id := range []int64{8003, 8004} {
		if stored, found := h.readOf(id); !found || stored.Outcome != specresults.ReadRecorded {
			t.Fatalf("the record of run %d's read = %+v, %v; want recorded", id, stored, found)
		}
	}

	advance(2 * time.Hour)
	h.pass()
	second := runs.windows(len(asked))
	if floor := start.Add(2*time.Hour - CIResultsRetention); len(second) == 0 || !second[0].since.Equal(floor) {
		t.Fatalf("the second pass asked for %v, want windows from %s, CIResultsRetention before it, and not from run 8002's creation", second, floor)
	}
	if asked := h.github.countPath(workflowRunRead(8001)); asked != 0 {
		t.Fatalf("the passes read run 8001, created before CIResultsSweepReach, %d times, want none", asked)
	}
}

// TestAResumedSweepNeverReachesPastCIResultsSweepReach: a run not completed, created an hour after
// CIResultsSweepReach ago, holds the position of a process's first sweep at its creation. Two hours
// on, the sweep goes on from CIResultsSweepReach before that pass, not from the run, which GitHub
// would have ended, and whose report would have expired, long before.
func TestAResumedSweepNeverReachesPastCIResultsSweepReach(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	runs.addAt(8001, "in_progress", start.Add(-CIResultsSweepReach+time.Hour))
	runs.addAt(8002, "completed", start.Add(-time.Hour))

	h.pass()
	asked := runs.windows(0)
	first := afterTheRecentListing(t, h.reconcile, asked, start)
	if len(first) == 0 || !first[0].since.Equal(start.Add(-CIResultsSweepReach)) {
		t.Fatalf("the first pass's sweep asked for %v, want windows from %s", first, start.Add(-CIResultsSweepReach))
	}

	advance(2 * time.Hour)
	h.pass()
	second := runs.windows(len(asked))
	if floor := start.Add(2*time.Hour - CIResultsSweepReach); len(second) == 0 || !second[0].since.Equal(floor) {
		t.Fatalf("the second pass asked for %v, want windows from %s, CIResultsSweepReach before it, and not from run 8001's creation, where the sweep stopped", second, floor)
	}
}

// TestAPassReadsAtMostCIResultsReadsPerPassRuns: of 105 runs no read is recorded of, a process's
// first pass reads the one created in the hour before it, by the hour's listing (readRecentRuns),
// and then the oldest CIResultsReadsPerPass less that one, so the hour's read counts among them;
// it says on its line that the cap left runs unread, and lists no window past the one it reached
// the cap in. The pass after it lists from the oldest run the cap left, the 6th newest, and reads
// the 5 left, finding the newest recorded; every run is read once.
func TestAPassReadsAtMostCIResultsReadsPerPassRuns(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	created := func(k int64) time.Time { return start.Add(-time.Duration(k) * time.Hour) }
	for k := int64(1); k <= 105; k++ {
		runs.addAt(9000-k, "completed", created(k))
	}

	h.pass()
	line := h.passLine()
	if read, capped := number(t, line, "ci_results_runs_read"), number(t, line, "ci_results_runs_capped"); read != CIResultsReadsPerPass || capped == 0 {
		t.Fatalf("the first pass read %d runs and left %d to the cap, want %d read and some left", read, capped, CIResultsReadsPerPass)
	}
	// The hour's listing read run 8999, created an hour before the pass, and the sweep the oldest
	// CIResultsReadsPerPass less one, runs 8895 to 8993; the cap left runs 8994 to 8998.
	for k := int64(1); k <= 105; k++ {
		if 1 < k && k <= 6 {
			continue
		}
		if _, found := h.readOf(9000 - k); !found {
			t.Fatalf("the first pass left run %d, created %s, unread; want the one of the hour before it and the oldest %d read", 9000-k, created(k), CIResultsReadsPerPass-1)
		}
	}
	first := runs.windows(0)

	advance(ReconcileInterval)
	h.pass()
	second := runs.windows(len(first))
	if len(second) == 0 || !second[0].since.Equal(created(6)) {
		t.Fatalf("the second pass asked for %v, want windows from the oldest run the cap left, %s", second, created(6))
	}
	if got, want := runCounts(t, h.passLine()), [6]int{6, 5, 5, 0, 0, 0}; got != want {
		t.Fatalf("the second pass line's run counts = %v, want %v", got, want)
	}
	for k := int64(1); k <= 105; k++ {
		if stored, found := h.readOf(9000 - k); !found || stored.Outcome != specresults.ReadRecorded {
			t.Fatalf("the record of run %d's read = %+v, %v; want recorded", 9000-k, stored, found)
		}
	}
}

// TestTheDailySweepReadsAReRunOfARunOlderThanTheWatermark: a re-run of a run keeps the run's
// creation time, so its second attempt, whose event was lost, is older than the watermark. A pass
// before the day is out lists from the watermark and does not read it; the sweep a day after the
// process's first pass lists from CIResultsSweepReach ago and reads the second attempt. Where the
// sweep's read of it fails once, the sweep keeps its own position at the run: the next pass, with
// no new event and before the next day, lists from the run's creation and stores the attempt with
// one read, which finishes the sweep, so the pass after it lists from the watermark and reads
// nothing.
func TestTheDailySweepReadsAReRunOfARunOlderThanTheWatermark(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		failsOnce bool
	}{
		{name: "read by the sweep"},
		{name: "its first read failing", failsOnce: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			for k := int64(1); k <= 25; k++ {
				runs.addAt(8000+k, "completed", start.Add(-time.Duration(k)*6*time.Hour))
			}
			const rerun = 8020 // created 120 hours before start
			created := start.Add(-120 * time.Hour)
			readOfSecond := func() bool {
				t.Helper()
				_, found := h.readOfAttempt(rerun, 2)
				return found
			}

			h.pass()
			runs.rerun(rerun, 2)

			advance(ReconcileInterval)
			asked := len(runs.windows(0))
			sent := h.github.count()
			h.pass()
			if before := runs.windows(asked); len(before) == 0 || !before[0].since.After(created) {
				t.Fatalf("the pass before the sweep asked for %v, want windows from the watermark, after run %d's creation", before, rerun)
			}
			if readOfSecond() || len(h.github.sincePath(sent, workflowRunRead(rerun))) != 0 {
				t.Fatalf("the pass before the sweep read the second attempt of run %d, want it left to the sweep", rerun)
			}

			advance(CIResultsSweepInterval)
			if row.failsOnce {
				h.github.answerStatus(workflowRunRead(rerun), http.StatusInternalServerError)
			}
			asked = len(runs.windows(0))
			h.pass()
			sweep := runs.windows(asked)
			if floor := start.Add(ReconcileInterval + CIResultsSweepInterval - CIResultsSweepReach); len(sweep) == 0 || !sweep[0].since.Equal(floor) {
				t.Fatalf("the sweep asked for %v, want windows from %s, CIResultsSweepReach ago", sweep, floor)
			}
			if got := number(t, h.passLine(), "ci_results_runs_read"); got != 1 {
				t.Fatalf("the sweep read %d runs, want the one re-run alone", got)
			}
			if !row.failsOnce {
				if !readOfSecond() {
					t.Fatalf("the sweep did not record a read of the second attempt of run %d", rerun)
				}
				return
			}
			if readOfSecond() || number(t, h.passLine(), "ci_results_runs_failed") != 1 {
				t.Fatalf("the sweep's read of the second attempt of run %d, which GitHub failed, is recorded or not counted failed: %v", rerun, h.passLine())
			}
			h.github.answerStatus(workflowRunRead(rerun), 0)

			advance(ReconcileInterval)
			asked = len(runs.windows(0))
			sent = h.github.count()
			h.pass()
			if next := runs.windows(asked); len(next) == 0 || !next[0].since.Equal(created) {
				t.Fatalf("the pass after the sweep asked for %v, want windows from run %d's creation, %s, where the sweep stopped", next, rerun, created)
			}
			if !readOfSecond() {
				t.Fatalf("the pass after the sweep did not record a read of the second attempt of run %d", rerun)
			}
			if got, again := number(t, h.passLine(), "ci_results_runs_read"), len(h.github.sincePath(sent, workflowRunRead(rerun))); got != 1 || again != 1 {
				t.Fatalf("the pass after the sweep read %d runs and asked GitHub for run %d %d times, want the second attempt read once", got, rerun, again)
			}

			advance(ReconcileInterval)
			asked = len(runs.windows(0))
			sent = h.github.count()
			h.pass()
			if after := runs.windows(asked); len(after) == 0 || !after[0].since.After(created) {
				t.Fatalf("the pass after that asked for %v, want windows from the watermark, after run %d's creation: the sweep is finished", after, rerun)
			}
			if got, again := number(t, h.passLine(), "ci_results_runs_read"), len(h.github.sincePath(sent, workflowRunRead(rerun))); got != 0 || again != 0 {
				t.Fatalf("the pass after that read %d runs and asked GitHub for run %d %d times, want none", got, rerun, again)
			}
		})
	}
}

// TestTheDailySweepReadsAReRunOfARunCreatedMoreThanSevenDaysAgo: GitHub lets a run be re-run up to
// CIResultsRerunLimit after its creation, and the re-run uploads a fresh report, kept
// CIResultsRetention from then. A run created 10 days ago is re-run after its first attempt's read,
// with no event: the listing from the watermark, which reaches no further back than
// CIResultsRetention, does not list it, and the next day's sweep lists from CIResultsSweepReach ago
// and records the second attempt's read.
func TestTheDailySweepReadsAReRunOfARunCreatedMoreThanSevenDaysAgo(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	const rerun = 8001
	runs.addAt(rerun, "completed", start.Add(-10*24*time.Hour))
	runs.addAt(8002, "completed", start.Add(-time.Hour))

	h.pass()
	if stored, found := h.readOf(rerun); !found || stored.Outcome != specresults.ReadRecorded {
		t.Fatalf("the record of the read of run %d's first attempt = %+v, %v; want recorded by the first pass's sweep", rerun, stored, found)
	}
	runs.rerun(rerun, 2)

	advance(ReconcileInterval)
	asked := len(runs.windows(0))
	h.pass()
	if before, floor := runs.windows(asked), start.Add(ReconcileInterval-CIResultsRetention); len(before) == 0 || !before[0].since.Equal(floor) {
		t.Fatalf("the pass before the sweep asked for %v, want windows from %s, CIResultsRetention ago", before, floor)
	}
	if stored, found := h.readOfAttempt(rerun, 2); found {
		t.Fatalf("the pass before the sweep recorded %+v, want the second attempt of run %d left to the sweep", stored, rerun)
	}

	advance(CIResultsSweepInterval)
	asked = len(runs.windows(0))
	h.pass()
	if sweep, floor := runs.windows(asked), start.Add(ReconcileInterval+CIResultsSweepInterval-CIResultsSweepReach); len(sweep) == 0 || !sweep[0].since.Equal(floor) {
		t.Fatalf("the sweep asked for %v, want windows from %s, CIResultsSweepReach ago", sweep, floor)
	}
	if stored, found := h.readOfAttempt(rerun, 2); !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 1 {
		t.Fatalf("the record of the read of run %d's second attempt = %+v, %v; want recorded with 1 result", rerun, stored, found)
	}
	if got, want := runCounts(t, h.passLine()), [6]int{2, 1, 1, 0, 0, 0}; got != want {
		t.Fatalf("the sweep line's run counts = %v, want %v: runs %d and 8002 listed, the re-run read", got, want, rerun)
	}
}

// restart stands for a restart of the process h's repair runs in: h's repair is a new one, with a
// GitHub client and a reader of CI-results runs of its own over the same stand-in, database and
// shared rate limits, on h's log and clock, and with nothing the passes before it kept in memory:
// no listing's watermark, sweep position or sweep time.
func (h *harness) restart() {
	h.t.Helper()
	limits := ratelimit.New(h.pool)
	github := h.github.client(limits)
	h.reconciler = &CIResultsRepair{
		Pool: h.pool, GitHub: github, Limits: limits, CIResults: NewCIResults(h.pool, github),
		Logger: h.reconciler.Logger, now: h.reconciler.now,
	}
}

// TestTheSweepReadsAReRunThatCompletedPastTheRerunLimit: GitHub lets a run be re-run up to
// CIResultsRerunLimit after its creation, and the attempt runs on past that limit, so its fresh
// report comes after it. A run's second attempt starts half an hour before the limit, and no
// workflow_run event of it reaches Dispatch. The day's sweep, an hour past the limit, lists the run
// in progress, more than CIResultsRerunLimit old, and reads nothing of it. The attempt completes,
// and with no event and no read of the intake the next pass, the sweep going on from its position
// at the run, reads the second attempt once and records it. A process restarted after that sweep
// knows nothing of its position: its first pass, past the limit too, sweeps from
// CIResultsSweepReach ago and reads the second attempt once. The pass after either reads the run
// no more.
func TestTheSweepReadsAReRunThatCompletedPastTheRerunLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		restart bool
	}{
		{name: "by the sweep that saw it running"},
		{name: "after a restart", restart: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			now := start
			moveTo := func(when time.Time) { advance(when.Sub(now)); now = when }
			runs := newCIResultsRuns(t, h)
			const rerun = 8001
			// The run's re-run limit ends an hour before the day's sweep after the first pass is due.
			created := start.Add(CIResultsSweepInterval - time.Hour - CIResultsRerunLimit)
			limit := created.Add(CIResultsRerunLimit)
			runs.addAt(rerun, "completed", created)
			readsOfTheRun := func(sent int) int {
				t.Helper()
				return len(h.github.sincePath(sent, workflowRunRead(rerun)))
			}

			h.pass()
			if stored, found := h.readOf(rerun); !found || stored.Outcome != specresults.ReadRecorded {
				t.Fatalf("the record of the read of run %d's first attempt = %+v, %v; want recorded by the first pass's sweep", rerun, stored, found)
			}

			moveTo(limit.Add(-30 * time.Minute))
			runs.rerun(rerun, 2)
			runs.setStatus(rerun, "in_progress")

			moveTo(limit.Add(time.Hour))
			asked, sent := len(runs.windows(0)), h.github.count()
			h.pass()
			if sweep := runs.windows(asked); len(sweep) == 0 || !sweep[0].since.Equal(now.Add(-CIResultsSweepReach)) {
				t.Errorf("the sweep past the limit asked for %v, want windows from %s, CIResultsSweepReach ago, before run %d's creation, %s",
					sweep, now.Add(-CIResultsSweepReach), rerun, created)
			}
			if stored, found := h.readOfAttempt(rerun, 2); found || readsOfTheRun(sent) != 0 {
				t.Fatalf("the sweep past the limit read run %d, whose second attempt is in progress, and recorded %+v, %v; want no read", rerun, stored, found)
			}

			if row.restart {
				h.restart()
			}
			moveTo(limit.Add(2 * time.Hour))
			runs.setStatus(rerun, "completed")

			moveTo(limit.Add(3 * time.Hour))
			asked, sent = len(runs.windows(0)), h.github.count()
			h.pass()
			if stored, found := h.readOfAttempt(rerun, 2); !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 1 {
				t.Errorf("the record of the read of run %d's second attempt = %+v, %v; want recorded with 1 result", rerun, stored, found)
			}
			if got, again := number(t, h.passLine(), "ci_results_runs_read"), readsOfTheRun(sent); got != 1 || again != 1 {
				t.Errorf("the pass after the attempt completed read %d runs and asked GitHub for run %d %d times, want the second attempt read once", got, rerun, again)
			}
			want, from := created, "the run's creation, where the sweep stopped"
			next := runs.windows(asked)
			if row.restart {
				// The restarted process's first listing lists its recent window first.
				want, from = now.Add(-CIResultsSweepReach), "CIResultsSweepReach ago: the restarted process's first pass is a sweep"
				next = afterTheRecentListing(t, h.reconcile, next, now)
			}
			if len(next) == 0 || !next[0].since.Equal(want) {
				t.Errorf("the pass after the attempt completed asked for %v, want windows from %s, %s", next, want, from)
			}

			moveTo(now.Add(ReconcileInterval))
			sent = h.github.count()
			h.pass()
			if got, again := number(t, h.passLine(), "ci_results_runs_read"), readsOfTheRun(sent); got != 0 || again != 0 {
				t.Fatalf("the pass after that read %d runs and asked GitHub for run %d %d times, want none", got, rerun, again)
			}
		})
	}
}

// TestAPassRecordsACIResultsRunTheIntakeAcknowledgedWithoutARead: the GitHub intake hands the event
// of a completed run to its reader of CI-results runs, and acknowledges the envelope with no read
// stored where that read failed, GitHub answering it 502, or was pending, GitHub naming the run in
// progress still. With no new event, the next pass lists the run from the watermark and stores the
// attempt's read with one read of it, and the pass after it reads it no more.
func TestAPassRecordsACIResultsRunTheIntakeAcknowledgedWithoutARead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		pending bool
		unread  func(*harness, *ciResultsRuns)
		mend    func(*harness, *ciResultsRuns)
	}{
		{
			name: "a failed read",
			unread: func(h *harness, _ *ciResultsRuns) {
				h.github.answerStatus(workflowRunRead(8002), http.StatusBadGateway)
			},
			mend: func(h *harness, _ *ciResultsRuns) { h.github.answerStatus(workflowRunRead(8002), 0) },
		},
		{
			name: "a pending read", pending: true,
			unread: func(_ *harness, runs *ciResultsRuns) { runs.setStatus(8002, "in_progress") },
			mend:   func(_ *harness, runs *ciResultsRuns) { runs.setStatus(8002, "completed") },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			runs.addAt(8001, "completed", start.Add(-time.Hour))
			h.pass()

			runs.addAt(8002, "completed", start.Add(time.Minute))
			row.unread(h, runs)
			// The intake's reader, as newIntake builds it: on the same pool and App client.
			intake := NewCIResults(h.pool, h.reconciler.GitHub)
			read, err := intake.Read(h.ctx, "CIR1", specresults.RunKey{Repository: rowRepository, RunID: 8002, Attempt: 1})
			if row.pending && (err != nil || read.Outcome != CIRunPending) || !row.pending && err == nil {
				t.Fatalf("the intake's read of run 8002 = %+v, %v; want %s", read, err, row.name)
			}
			if stored, found := h.readOf(8002); found {
				t.Fatalf("the intake's %s recorded %+v, want no read stored", row.name, stored)
			}
			row.mend(h, runs)

			advance(ReconcileInterval)
			sent := h.github.count()
			h.pass()
			if stored, found := h.readOf(8002); !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 1 {
				t.Fatalf("the record of run 8002's read = %+v, %v; want recorded with 1 result", stored, found)
			}
			if again := len(h.github.sincePath(sent, workflowRunRead(8002))); again != 1 {
				t.Fatalf("the pass asked GitHub for run 8002 %d times, want once", again)
			}
			if got, want := runCounts(t, h.passLine()), [6]int{2, 1, 1, 0, 0, 0}; got != want {
				t.Fatalf("the pass line's run counts = %v, want %v: runs 8001 and 8002 listed, 8002 read", got, want)
			}

			advance(ReconcileInterval)
			sent = h.github.count()
			h.pass()
			if again := len(h.github.sincePath(sent, workflowRunRead(8002))); again != 0 || number(t, h.passLine(), "ci_results_runs_read") != 0 {
				t.Fatalf("the pass after it asked GitHub for run 8002 %d times (line %v), want no read", again, h.passLine())
			}
		})
	}
}

// TestTheDeliveryReconcileRunsTheCIResultsRepairWithNoDeliverySettings: with no delivery settings
// saved, one leased pass of the delivery reconcile still runs its CI-results repair, which lists
// the run an event missed and records its read; the pass then stops at the settings gate, which
// leaves the settings unsaved.
func TestTheDeliveryReconcileRunsTheCIResultsRepairWithNoDeliverySettings(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	runs := newCIResultsRuns(t, h)
	runs.add(8001, "completed")
	if _, err := GetSettings(h.ctx, h.pool); !errors.Is(err, ErrNoSettings) {
		t.Fatalf("the delivery settings before the pass: %v, want none saved", err)
	}

	h.reconcile.WithCIResults(h.reconciler).leasedPass(h.ctx, deliveryTestLeases(t, h.pool), time.Now())
	if stored, found := h.readOf(8001); !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 1 {
		t.Fatalf("the record of run 8001's read = %+v, %v; want recorded with 1 result by the leased pass", stored, found)
	}
	// Run 8001, created an hour before the pass, is listed by the hour's listing, which reads it,
	// and again by the sweep.
	if lines := h.lines("dispatch: CI-results repair pass"); len(lines) != 1 || runCounts(t, lines[0]) != [6]int{2, 1, 1, 0, 0, 0} {
		t.Fatalf("the repair logged the pass lines %v, want one, with run 8001 listed twice and read once", lines)
	}
	if _, err := GetSettings(h.ctx, h.pool); !errors.Is(err, ErrNoSettings) {
		t.Fatalf("the delivery settings after the pass: %v, want none saved", err)
	}
}

// TestTheCIResultsRepairsShareEndsAFifthOfThePassBoundAfterThePassBegan: the CI-results repair's
// bound (Reconcile.ciResultsUntil) is CIResultsShare's part of the pass's bound after the pass
// began, not after the repair began: of the reconcile's tick interval where PassTimeout is zero,
// and of PassTimeout where it is set. A test's PassDeadline replaces it: its moment, or no end.
func TestTheCIResultsRepairsShareEndsAFifthOfThePassBoundAfterThePassBegan(t *testing.T) {
	t.Parallel()
	began := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	giveUp := began.Add(time.Hour)
	for _, row := range []struct {
		name  string
		set   func(*Reconcile)
		until time.Time
	}{
		{name: "a deployment's", set: func(*Reconcile) {}, until: began.Add(time.Minute)},
		{name: "a shorter tick", set: func(r *Reconcile) { r.TickEvery(10 * time.Second) }, until: began.Add(2 * time.Second)},
		{name: "a pass timeout of its own", set: func(r *Reconcile) { r.PassTimeout = 10 * time.Minute }, until: began.Add(2 * time.Minute)},
		{name: "a test's deadline", set: func(r *Reconcile) { r.PassDeadline = clock.DeadlineAt(giveUp, true) }, until: giveUp},
		{name: "a test with no deadline", set: func(r *Reconcile) { r.PassDeadline = clock.DeadlineAt(time.Time{}, false) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := NewReconcile(nil, nil, nil, nil)
			// The repair begins a second into the pass, after the head pass and the close step.
			r.clock = clocktest.New(began.Add(time.Second))
			row.set(r)
			if until := r.ciResultsUntil(began); !until.Equal(row.until) {
				t.Fatalf("the repair's share ends at %s, want %s", until, row.until)
			}
		})
	}
}

// A project's default repository the App is installed on nowhere is named at WARN, with the other
// such repositories in one line, and at most once an hour: a pass inside the hour checks nothing,
// and the pass an hour on names it again. A repository the App is on, spelled in another case, is
// not named. The control is a check at every pass, which names it at the second pass too.
func TestAPassNamesAProjectDefaultTheAppIsMissingFromOnceAnHour(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	advance := h.clockAt(harnessStart)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.projectDefault("acme/widgets")
	h.projectDefault("acme/gone")
	const warning = "dispatch: CI-results repair skipped a repository it holds no token for"

	h.pass()

	lines := h.lines(warning)
	if len(lines) != 1 || lines[0]["repositories_without_app"] != "acme/gone" || number(t, lines[0], "count") != 1 {
		t.Fatalf("the first pass logged %v, want one line naming acme/gone alone", lines)
	}
	advance(AppCheckInterval - time.Second)
	h.pass()
	if lines := h.lines(warning); len(lines) != 1 {
		t.Fatalf("a pass inside the hour logged the warning again: %v", lines)
	}
	advance(time.Second)
	h.pass()
	if lines := h.lines(warning); len(lines) != 2 {
		t.Fatalf("the pass an hour on logged %d warnings in all, want two", len(lines))
	}
}

// A suspended installation is skipped without a mint and cannot cover a project
// default. A live installation whose mint fails is instead unreadable, and its
// failure does not prevent the pass from checking other accounts.
func TestAnInstallationWhoseRepositoriesCannotBeReadLeavesTheOthersChecked(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	advance := h.clockAt(harnessStart)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	reads := &readRecorder{}
	h.reconcile.RecordGitHubReads(reads.record)
	h.github.refuseInstallationMint(2, "Frozen", true)
	h.github.refuseInstallationMint(3, "Broken", false)
	h.projectDefault("acme/widgets")
	h.projectDefault("acme/gone")
	h.projectDefault("frozen/tools")
	h.projectDefault("broken/tools")
	const (
		missing    = "dispatch: CI-results repair skipped a repository it holds no token for"
		suspended  = "dispatch: CI-results repair skipped a repository whose App installation is suspended"
		unreadable = "dispatch: CI-results repair did not read the repositories of an App installation"
	)

	h.pass()

	got := reads.take()
	if len(got) != 1 || got[0].read != githubreads.DeliveryReconcile || got[0].succeeded {
		t.Fatalf("the pass recorded %+v, want one failed delivery reconcile attempt", got)
	}
	cause := got[0].cause
	if !strings.Contains(cause, "the App installation on Frozen is suspended") || !strings.Contains(cause, "frozen/tools") {
		t.Errorf("the cause was %q, want a suspended installation cause for Frozen and frozen/tools", cause)
	}
	_, missingCause, _ := strings.Cut(cause, "installed on no repository")
	if !strings.Contains(missingCause, "acme/gone") || strings.Contains(strings.ToLower(missingCause), "frozen") {
		t.Errorf("the cause was %q, want only acme/gone named in the missing installation cause", cause)
	}
	if lines := h.lines(missing); len(lines) != 1 || lines[0]["repositories_without_app"] != "acme/gone" || number(t, lines[0], "count") != 1 {
		t.Errorf("the pass logged %v, want one missing line naming acme/gone alone", lines)
	}
	if lines := h.lines(suspended); len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["account"] != "Frozen" || lines[0]["defaults_unchecked"] != "frozen/tools" {
		t.Errorf("the pass logged %v, want one suspended warning naming Frozen and frozen/tools", lines)
	}
	lines := h.lines(unreadable)
	if len(lines) != 1 || number(t, lines[0], "installation") != 3 || lines[0]["account"] != "Broken" || lines[0]["defaults_unchecked"] != "broken/tools" {
		t.Fatalf("the pass logged %v, want one unreadable line naming installation 3 on Broken and broken/tools", lines)
	}
	if calls := h.github.sincePath(0, "/app/installations/2/access_tokens"); len(calls) != 0 {
		t.Fatalf("the pass tried to mint a token for a suspended installation: %v", calls)
	}
	advance(AppCheckInterval - time.Second)
	h.pass()
	if absent, frozen, unread := h.lines(missing), h.lines(suspended), h.lines(unreadable); len(absent) != 1 || len(frozen) != 1 || len(unread) != 1 {
		t.Fatalf("a pass inside the hour logged %d missing, %d suspended and %d unreadable lines in all, want one each", len(absent), len(frozen), len(unread))
	}
}

package delivery

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

func TestADailySweepCutShortGoesOnFromItsOwnPosition(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                 string
		older, stop, failing int64
		firstRead, nextRead  int
	}{
		{name: "by the read cap", older: 110, stop: 11, firstRead: CIResultsReadsPerPass, nextRead: 12},
		{name: "by a failed read", older: 12, stop: 3, failing: 8003, firstRead: 14, nextRead: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			created := func(k int64) time.Time { return start.Add(-8*24*time.Hour - time.Duration(k)*4*time.Hour) }
			for k := int64(1); k <= row.older; k++ {
				runs.addAt(8000+k, "completed", created(k))
			}
			runs.addAt(9001, "completed", start.Add(-2*time.Hour))
			runs.addAt(9002, "completed", start.Add(-time.Hour))
			if row.failing != 0 {
				h.github.answerStatus(workflowRunRead(row.failing), http.StatusInternalServerError)
			}

			h.pass()
			if got := number(t, h.passLine(), "ci_results_runs_read"); got != row.firstRead {
				t.Fatalf("the first pass, a sweep, read %d runs, want %d", got, row.firstRead)
			}
			if stored, found := h.readOf(8000 + row.stop); found {
				t.Fatalf("the first pass recorded %+v, want run %d unread", stored, 8000+row.stop)
			}
			if row.failing != 0 {
				h.github.answerStatus(workflowRunRead(row.failing), 0)
			}

			advance(ReconcileInterval)
			asked := len(runs.windows(0))
			h.pass()
			if next := runs.windows(asked); len(next) == 0 || !next[0].since.Equal(created(row.stop)) {
				t.Fatalf("the second pass asked for %v, want windows from run %d's creation, %s, where the sweep stopped, not from %s, the watermark's floor",
					next, 8000+row.stop, created(row.stop), start.Add(ReconcileInterval-CIResultsRetention))
			}
			if got := number(t, h.passLine(), "ci_results_runs_read"); got != row.nextRead {
				t.Fatalf("the second pass read %d runs, want %d, the runs the sweep left", got, row.nextRead)
			}
			ids := []int64{9001, 9002}
			for k := int64(1); k <= row.older; k++ {
				ids = append(ids, 8000+k)
			}
			for _, id := range ids {
				if stored, found := h.readOf(id); !found || stored.Outcome != specresults.ReadRecorded {
					t.Fatalf("the record of run %d's read = %+v, %v; want recorded", id, stored, found)
				}
			}

			advance(ReconcileInterval)
			asked = len(runs.windows(0))
			h.pass()
			if after := runs.windows(asked); len(after) == 0 || after[0].since.Before(start.Add(2*ReconcileInterval-CIResultsRetention)) {
				t.Fatalf("the third pass asked for %v, want windows from the watermark, no earlier than %s: the sweep is finished", after, start.Add(2*ReconcileInterval-CIResultsRetention))
			}
			if got := number(t, h.passLine(), "ci_results_runs_read"); got != 0 {
				t.Fatalf("the third pass read %d runs, want none", got)
			}
		})
	}
}

const skippedLine = "dispatch: CI-results repair skips a CI-results run GitHub left queued for more than a day"

func TestASweepPassesARunGitHubLeftQueuedWithNoJob(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	stuck := start.Add(-8 * 24 * time.Hour)
	runs.addAt(8001, "completed", start.Add(-9*24*time.Hour))
	runs.addAt(8002, "queued", stuck)
	runs.withoutJobs(8002)
	runs.addAt(8003, "completed", start.Add(-time.Hour))

	h.pass()
	first := h.passLine()
	asked := len(runs.windows(0))

	advance(ReconcileInterval)
	h.pass()
	if next, floor := runs.windows(asked), start.Add(ReconcileInterval-CIResultsRetention); len(next) == 0 || !next[0].since.Equal(floor) {
		t.Fatalf("the pass after the sweep asked for %v, want windows from %s, the watermark's floor, not from run 8002's creation, %s", next, floor, stuck)
	}
	if abandoned, notFound, failed := number(t, first, "ci_results_runs_abandoned"), number(t, first, "ci_results_runs_not_found"), number(t, first, "ci_results_runs_failed"); abandoned != 1 || notFound != 0 || failed != 0 {
		t.Fatalf("the first pass line counts %d runs abandoned, %d not found and %d failed, want run 8002 abandoned alone: %v", abandoned, notFound, failed, first)
	}
	for _, id := range []int64{8001, 8003} {
		if stored, found := h.readOf(id); !found || stored.Outcome != specresults.ReadRecorded {
			t.Fatalf("the record of run %d's read = %+v, %v; want recorded", id, stored, found)
		}
	}

	advance(CIResultsSweepInterval)
	asked = len(runs.windows(0))
	h.pass()
	if sweep, floor := runs.windows(asked), start.Add(ReconcileInterval+CIResultsSweepInterval-CIResultsSweepReach); len(sweep) == 0 || !sweep[0].since.Equal(floor) {
		t.Fatalf("the next day's sweep asked for %v, want windows from %s, CIResultsSweepReach ago", sweep, floor)
	}
	if got := number(t, h.passLine(), "ci_results_runs_abandoned"); got != 1 {
		t.Fatalf("the next day's sweep counts %d runs abandoned, want run 8002", got)
	}
	if jobs, read := h.github.countPath(jobsRead(8002, 1)), h.github.countPath(workflowRunRead(8002)); jobs != 1 || read != 0 {
		t.Fatalf("the passes listed the jobs of run 8002 %d times and read it %d times, want its jobs listed once and the run never read", jobs, read)
	}
	lines := h.lines(skippedLine)
	if len(lines) != 1 || lines[0]["reason"] != "no_job" || lines[0]["repository"] != rowRepository || lines[0]["run_id"] != float64(8002) || lines[0]["created_at"] != stuck.Format(time.RFC3339) {
		t.Fatalf("the passes logged %q as %v, want one line with the reason no_job naming %s, run 8002 and its creation, %s", skippedLine, lines, rowRepository, stuck.Format(time.RFC3339))
	}
}

func TestARunQueuedLessThanADayStillHoldsTheListing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	queued := start.Add(-2 * time.Hour)
	runs.addAt(8001, "completed", start.Add(-3*time.Hour))
	runs.addAt(8002, "queued", queued)
	runs.withoutJobs(8002)

	h.pass()
	asked := len(runs.windows(0))

	advance(ReconcileInterval)
	h.pass()
	if next := runs.windows(asked); len(next) == 0 || !next[0].since.Equal(queued) {
		t.Fatalf("the second pass asked for %v, want windows from run 8002's creation, %s", next, queued)
	}
	if jobs := h.github.countPath(jobsRead(8002, 1)); jobs != 0 {
		t.Fatalf("the passes listed the jobs of run 8002 %d times, want none", jobs)
	}
}

func TestAnOldRunGitHubDidNotAbandonStillHoldsTheListing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, status string
		jobless      bool
		jobs         int
	}{
		{name: "queued with a job", status: "queued", jobs: 1},
		{name: "in progress with no job", status: "in_progress", jobless: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			created := start.Add(-8 * 24 * time.Hour)
			runs.addAt(8001, "completed", start.Add(-9*24*time.Hour))
			runs.addAt(8002, row.status, created)
			if row.jobless {
				runs.withoutJobs(8002)
			}

			h.pass()
			first := h.passLine()
			asked := len(runs.windows(0))

			advance(ReconcileInterval)
			h.pass()
			if next := runs.windows(asked); len(next) == 0 || !next[0].since.Equal(created) {
				t.Fatalf("the second pass asked for %v, want windows from run 8002's creation, %s", next, created)
			}
			if abandoned := number(t, first, "ci_results_runs_abandoned"); abandoned != 0 {
				t.Fatalf("the first pass line counts %d runs abandoned, want none: %v", abandoned, first)
			}
			if jobs := h.github.countPath(jobsRead(8002, 1)); jobs != row.jobs {
				t.Fatalf("the passes listed the jobs of run 8002 %d times, want %d", jobs, row.jobs)
			}
		})
	}
}

func TestTheWatermarkPassesAnAbandonedRunInsideTheRetention(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		jobless bool
	}{
		{name: "with no job", jobless: true},
		{name: "with a job"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			queued := start.Add(-3 * 24 * time.Hour)
			runs.addAt(8002, "queued", queued)
			if row.jobless {
				runs.withoutJobs(8002)
			}
			for k := int64(1); k <= 15; k++ {
				runs.addAt(9000+k, "completed", start.Add(-time.Duration(k)*time.Hour))
			}

			h.pass()
			asked := len(runs.windows(0))

			advance(ReconcileInterval)
			h.pass()
			next := runs.windows(asked)
			if len(next) == 0 {
				t.Fatal("the second pass asked for no window")
			}
			if passed := next[0].since.After(queued); passed != row.jobless || !row.jobless && !next[0].since.Equal(queued) {
				t.Fatalf("the second pass asked for %v: it lists from after run 8002's creation, %s, %v; want %v, and from its creation where it holds", next, queued, passed, row.jobless)
			}
		})
	}
}

func TestAnAbandonedRunThatCompletesIsReadByTheNextSweep(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		completes bool
	}{
		{name: "completed", completes: true},
		{name: "left queued"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			runs.addAt(8001, "completed", start.Add(-9*24*time.Hour))
			runs.addAt(8002, "queued", start.Add(-8*24*time.Hour))
			runs.withoutJobs(8002)

			h.pass()
			if abandoned := number(t, h.passLine(), "ci_results_runs_abandoned"); abandoned != 1 {
				t.Fatalf("the first pass counts %d runs abandoned, want run 8002", abandoned)
			}
			if row.completes {
				runs.withJobs(8002)
				runs.setStatus(8002, "completed")
			}

			advance(CIResultsSweepInterval)
			h.pass()
			stored, found := h.readOf(8002)
			if recorded := found && stored.Outcome == specresults.ReadRecorded && stored.Results == 1; recorded != row.completes {
				t.Fatalf("the record of run 8002's read = %+v, %v; recorded %v, want %v", stored, found, recorded, row.completes)
			}
			want := 0
			if !row.completes {
				want = 1
			}
			if abandoned := number(t, h.passLine(), "ci_results_runs_abandoned"); abandoned != want {
				t.Fatalf("the next day's sweep counts %d runs abandoned, want %d", abandoned, want)
			}
		})
	}
}

func TestAStopAtTheJobsListingLeavesTheRunHolding(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		limited bool
	}{
		{name: "rate limited", limited: true},
		{name: "not limited"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			runs.addAt(8001, "completed", start.Add(-9*24*time.Hour))
			runs.addAt(8002, "queued", start.Add(-8*24*time.Hour))
			runs.withoutJobs(8002)
			if row.limited {
				h.github.rateLimitNext(jobsRead(8002, 1))
			}

			h.pass()
			first := h.passLine()
			wantAbandoned := 1
			if row.limited {
				wantAbandoned = 0
			}
			if first["rate_limited"] != row.limited || number(t, first, "ci_results_runs_abandoned") != wantAbandoned || number(t, first, "ci_results_runs_failed") != 0 {
				t.Fatalf("the first pass line = %v, want rate_limited %v, %d runs abandoned and none failed", first, row.limited, wantAbandoned)
			}
			h.clearLimits()
			asked := len(runs.windows(0))

			advance(ReconcileInterval)
			h.pass()
			next := runs.windows(asked)
			from, jobs := start.Add(ReconcileInterval-CIResultsRetention), 1
			if row.limited {
				from, jobs = start.Add(ReconcileInterval-CIResultsSweepReach), 2
			}
			if len(next) == 0 || !next[0].since.Equal(from) {
				t.Fatalf("the second pass asked for %v, want windows from %s", next, from)
			}
			if listed := h.github.countPath(jobsRead(8002, 1)); listed != jobs {
				t.Fatalf("the passes listed the jobs of run 8002 %d times, want %d", listed, jobs)
			}
		})
	}
}

func TestThePassBoundAtTheJobsListingLeavesTheRunHolding(t *testing.T) {
	t.Parallel()
	const unlisted = "dispatch: CI-results repair did not list the jobs of a CI-results run GitHub holds queued; the next pass lists them again"
	h := newHarness(t)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	runs.addAt(8001, "completed", start.Add(-9*24*time.Hour))
	runs.addAt(8002, "queued", start.Add(-8*24*time.Hour))
	runs.withoutJobs(8002)
	h.reconcile.PassTimeout = ReconcileInterval
	h.boundEndsAtTheStall()
	h.github.stall(jobsRead(8002, 1))

	h.pass()
	first := h.passLine()
	if first["deadline_reached"] != true || first["rate_limited"] != false || number(t, first, "ci_results_runs_abandoned") != 0 || number(t, first, "ci_results_runs_failed") != 0 {
		t.Fatalf("the first pass line = %v, want deadline_reached true, rate_limited false, and no run abandoned or failed", first)
	}
	if lines := h.lines(unlisted); len(lines) != 0 {
		t.Fatalf("the first pass logged %q as %v, want no line: its own bound ended the listing of the jobs", unlisted, lines)
	}
	asked := len(runs.windows(0))

	advance(ReconcileInterval)
	h.pass()
	if next, from := runs.windows(asked), start.Add(ReconcileInterval-CIResultsSweepReach); len(next) == 0 || !next[0].since.Equal(from) {
		t.Fatalf("the second pass asked for %v, want windows from %s, where the sweep the bound cut short began", next, from)
	}
	if listed := h.github.countPath(jobsRead(8002, 1)); listed != 2 {
		t.Fatalf("the passes listed the jobs of run 8002 %d times, want 2: one at each pass", listed)
	}
}

func TestAReRunIsQueuedFromItsOwnStart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		queued time.Duration
		holds  bool
		jobs   int
	}{
		{name: "for 2 hours", queued: 2 * time.Hour, holds: true},
		{name: "for 2 days", queued: 48 * time.Hour, jobs: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			created := start.Add(-8 * 24 * time.Hour)
			runs.addAt(8001, "completed", start.Add(-9*24*time.Hour))
			runs.addAt(8002, "completed", created)
			runs.requeue(8002, 2, start.Add(-row.queued))
			runs.withoutJobs(8002)

			h.pass()
			asked := len(runs.windows(0))

			advance(ReconcileInterval)
			h.pass()
			from := start.Add(ReconcileInterval - CIResultsRetention)
			if row.holds {
				from = created
			}
			if next := runs.windows(asked); len(next) == 0 || !next[0].since.Equal(from) {
				t.Fatalf("the second pass asked for %v, want windows from %s", next, from)
			}
			if listed := h.github.countPath(jobsRead(8002, 2)); listed != row.jobs {
				t.Fatalf("the passes listed the jobs of run 8002's second attempt %d times, want %d", listed, row.jobs)
			}
		})
	}
}

func TestARunLeftQueuedThatGitHubNoLongerHoldsHoldsNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		status           int
		holds            bool
		notFound, failed int
		jobs             int
	}{
		{status: http.StatusNotFound, notFound: 1, jobs: 1},
		{status: http.StatusInternalServerError, holds: true, failed: 1, jobs: 3},
	} {
		t.Run(http.StatusText(row.status), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			stuck := start.Add(-8 * 24 * time.Hour)
			runs.addAt(8001, "completed", start.Add(-9*24*time.Hour))
			runs.addAt(8002, "queued", stuck)
			h.github.answerStatus(jobsRead(8002, 1), row.status)

			h.pass()
			first := h.passLine()
			asked := len(runs.windows(0))

			advance(ReconcileInterval)
			h.pass()
			next := runs.windows(asked)
			if holds := len(next) > 0 && next[0].since.Equal(stuck); holds != row.holds {
				t.Fatalf("the second pass asked for %v: run 8002, created %s, holds the listing %v, want %v", next, stuck, holds, row.holds)
			}
			if abandoned, notFound, failed := number(t, first, "ci_results_runs_abandoned"), number(t, first, "ci_results_runs_not_found"), number(t, first, "ci_results_runs_failed"); abandoned != 0 || notFound != row.notFound || failed != row.failed {
				t.Fatalf("the first pass line counts %d runs abandoned, %d not found and %d failed, want none, %d and %d: %v", abandoned, notFound, failed, row.notFound, row.failed, first)
			}

			advance(CIResultsSweepInterval)
			h.pass()
			if listed := h.github.countPath(jobsRead(8002, 1)); listed != row.jobs {
				t.Fatalf("the three passes listed the jobs of run 8002 %d times, want %d", listed, row.jobs)
			}
			lines := h.lines(skippedLine)
			if named := len(lines) == 1 && lines[0]["reason"] == "run_not_found" && lines[0]["run_id"] == float64(8002); named != (row.notFound == 1) {
				t.Fatalf("the passes logged %q as %v; one line with the reason run_not_found %v, want %v", skippedLine, lines, named, row.notFound == 1)
			}
		})
	}
}

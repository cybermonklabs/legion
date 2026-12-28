package delivery

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specresults"
)

// TestADailySweepCutShortGoesOnFromItsOwnPosition: a sweep the cap cuts short, or one a failed read
// leaves a run unread in, keeps its own resume position at the oldest run it did not finish, which
// is older than the watermark's floor, CIResultsRetention ago. The next pass, a day before the next
// sweep is due, goes on with the sweep from that position rather than from the watermark, reads the
// runs it left, and finishes it: the pass after that lists from the watermark and reads nothing.
// Every run is recorded.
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

// TestASweepListsUpToFiftyRunsInOneRequest: a process's first pass sweeps CIResultsSweepReach of
// runs, and asks GitHub for a window of up to 50 runs in one request; a range of more runs is still
// halved. The pass still reads at most CIResultsReadsPerPass runs
// (TestADailySweepCutShortGoesOnFromItsOwnPosition).
func TestASweepListsUpToFiftyRunsInOneRequest(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := time.Now().UTC().Truncate(time.Second)
	h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	const swept = 45
	for k := int64(1); k <= swept; k++ {
		runs.addAt(8000+k, "completed", start.Add(-2*time.Hour-time.Duration(k)*12*time.Hour))
	}

	h.pass()
	sweep := afterTheRecentListing(t, h.reconcile, runs.windows(0), start)
	if len(sweep) != 1 || !sweep[0].since.Equal(start.Add(-CIResultsSweepReach)) || !sweep[0].until.Equal(start) {
		t.Fatalf("the sweep of %d runs asked GitHub for %d windows %v, want one request from %s to %s", swept, len(sweep), sweep, start.Add(-CIResultsSweepReach), start)
	}
	if got, want := runCounts(t, h.passLine()), [6]int{swept, swept, swept, 0, 0, 0}; got != want {
		t.Fatalf("the pass line's run counts = %v, want %v", got, want)
	}
}

// TestAPassListsAtMostCIResultsPagesPerPassPages: a sweep of more runs than a pass's pages reach
// stops at CIResultsPagesPerPass listing pages, says so on its pass line, and the next pass goes on
// with the sweep from where it stopped, not from CIResultsSweepReach ago.
func TestAPassListsAtMostCIResultsPagesPerPassPages(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reconciler.runsPerWindow = 10
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	for k := int64(1); k <= 400; k++ {
		runs.addAt(8000+k, "completed", start.Add(-2*time.Hour-time.Duration(k)*2*time.Hour))
	}

	h.pass()
	first := h.passLine()
	if pages, capped := number(t, first, "ci_results_run_pages"), first["ci_results_pages_capped"]; pages != CIResultsPagesPerPass || capped != true {
		t.Fatalf("the first pass listed %d pages, pages capped %v; want %d and true", pages, capped, CIResultsPagesPerPass)
	}
	if capped := number(t, first, "ci_results_runs_capped"); capped != 0 {
		t.Fatalf("the first pass left %d runs to the read cap, want none: the page cap must end it first", capped)
	}
	asked := len(runs.windows(0))

	advance(ReconcileInterval)
	h.pass()
	floor := start.Add(ReconcileInterval - CIResultsSweepReach)
	if next := runs.windows(asked); len(next) == 0 || !next[0].since.After(floor) {
		t.Fatalf("the second pass asked for %v, want windows from where the first pass's sweep stopped, after %s", next, floor)
	}
}

// TestARecentListingCutShortGoesOnAndTheSweepIsReached: runs created in the first second of a
// process's recent window make its listing halve the window down to that second, 11 requests,
// before it lists the second's runs and the windows beside the way down. 51 completed runs take
// two pages, 24 in all, more than CIResultsPagesPerPass: the first pass reads them and the cap ends
// it inside that listing. 451 runs in progress take ten pages: the window of that second is started
// under the cap and gets all its pages, 22 in the first pass, and the cap ends the pass at the next
// window. In both, the next pass goes on from the end of the last window the first one finished,
// not from the recent window's start, finishes the recent listing, and reaches the sweep, which
// reads a run created 3 days ago.
func TestARecentListingCutShortGoesOnAndTheSweepIsReached(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name              string
		runs              int64
		status            string
		firstPages, reads int
	}{
		{name: "51 completed runs", runs: 51, status: "completed", firstPages: CIResultsPagesPerPass, reads: 51},
		{name: "451 runs in progress", runs: 451, status: "in_progress", firstPages: 22, reads: 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			recentSince := start.Add(-h.reconcile.tickInterval() - CIResultsRecentReach)
			for k := int64(1); k <= row.runs; k++ {
				runs.addAt(8000+k, row.status, recentSince)
			}
			const old = 9001
			runs.addAt(old, "completed", start.Add(-3*24*time.Hour))

			h.pass()
			first := h.passLine()
			if pages, capped := number(t, first, "ci_results_run_pages"), first["ci_results_pages_capped"]; pages != row.firstPages || capped != true {
				t.Fatalf("the first pass listed %d pages, pages capped %v; want %d and true", pages, capped, row.firstPages)
			}
			if read := number(t, first, "ci_results_runs_read"); read != row.reads {
				t.Fatalf("the first pass read %d runs, want %d", read, row.reads)
			}
			if stored, found := h.readOf(old); found {
				t.Fatalf("the first pass recorded %+v for run %d, want it unread: the cap ended the pass before the sweep", stored, old)
			}
			asked := len(runs.windows(0))

			advance(ReconcileInterval)
			h.pass()
			if next := runs.windows(asked); len(next) == 0 || !next[0].since.After(recentSince) || !next[0].until.Equal(start) {
				t.Fatalf("the second pass asked for %v, want the rest of the recent window first: from after %s, where the first pass's listing finished windows, to %s", next, recentSince, start)
			}
			if stored, found := h.readOf(old); !found || stored.Outcome != specresults.ReadRecorded {
				t.Fatalf("the record of run %d's read = %+v, %v; want recorded by the second pass's sweep", old, stored, found)
			}
		})
	}
}

// TestARecentWindowTheReadCapCutShortIsListedAgainFirst: 120 runs no read is recorded of, one every
// 30 seconds from the start of a process's recent window, and 110 created 2 days ago. The first
// pass's recent listing reads CIResultsReadsPerPass of the recent runs, and the read cap leaves the
// last 20, in the listing's last window, unread. The next pass lists that window again ahead of the
// sweep, which would reach the older runs first, and reads the 20: every recent run is recorded
// after it.
func TestARecentWindowTheReadCapCutShortIsListedAgainFirst(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	recentSince := start.Add(-h.reconcile.tickInterval() - CIResultsRecentReach)
	created := func(k int64) time.Time { return recentSince.Add(time.Duration(k) * 30 * time.Second) }
	const recent = 120
	for k := int64(0); k < recent; k++ {
		runs.addAt(8000+k, "completed", created(k))
	}
	for k := int64(1); k <= 110; k++ {
		runs.addAt(10000+k, "completed", start.Add(-48*time.Hour-time.Duration(k)*time.Minute))
	}

	h.pass()
	first := h.passLine()
	if read, capped := number(t, first, "ci_results_runs_read"), number(t, first, "ci_results_runs_capped"); read != CIResultsReadsPerPass || capped == 0 {
		t.Fatalf("the first pass read %d runs and left %d to the read cap; want %d and some", read, capped, CIResultsReadsPerPass)
	}
	deferred := int64(-1)
	for k := int64(0); k < recent; k++ {
		if _, found := h.readOf(8000 + k); !found {
			deferred = k
			break
		}
	}
	if deferred < 0 {
		t.Fatal("the first pass recorded every recent run, want the read cap to leave some unread")
	}
	asked := len(runs.windows(0))

	advance(ReconcileInterval)
	h.pass()
	if next := runs.windows(asked); len(next) == 0 || next[0].since.After(created(deferred)) {
		t.Fatalf("the second pass asked for %v, want the recent window again first, from no later than %s, the creation of run %d, the first the read cap left", next, created(deferred), 8000+deferred)
	}
	for k := int64(0); k < recent; k++ {
		if stored, found := h.readOf(8000 + k); !found || stored.Outcome != specresults.ReadRecorded {
			t.Fatalf("after the second pass the record of recent run %d's read = %+v, %v; want recorded ahead of the sweep's older runs", 8000+k, stored, found)
		}
	}
}

// TestASweepWhoseFirstSecondHoldsManyRunsFinishesThatWindow: 51 runs created in the first second of
// a process's first sweep, CIResultsSweepReach ago, make the sweep halve its 72 days 22 times down
// to that second, more requests than CIResultsPagesPerPass leaves after the recent listings. The
// cap ends a listing only between windows, so the first pass lists the second's two pages and
// reads its 51 runs, past the cap, rather than asking for the same halvings again each pass.
func TestASweepWhoseFirstSecondHoldsManyRunsFinishesThatWindow(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := time.Now().UTC().Truncate(time.Second)
	h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	for k := int64(1); k <= 51; k++ {
		runs.addAt(8000+k, "completed", start.Add(-CIResultsSweepReach))
	}

	h.pass()
	first := h.passLine()
	if pages, capped := number(t, first, "ci_results_run_pages"), first["ci_results_pages_capped"]; pages <= CIResultsPagesPerPass || capped != true {
		t.Fatalf("the first pass listed %d pages, pages capped %v; want more than %d, the way down to the sweep's first second, and true", pages, capped, CIResultsPagesPerPass)
	}
	for k := int64(1); k <= 51; k++ {
		if stored, found := h.readOf(8000 + k); !found || stored.Outcome != specresults.ReadRecorded {
			t.Fatalf("the record of run %d's read = %+v, %v; want recorded by the first pass's sweep", 8000+k, stored, found)
		}
	}
}

func listingsOf(h *harness, repository, file string) int {
	want := "/repos/" + repository + "/actions/workflows/.github/workflows/" + file + "/runs"
	listed := 0
	for _, request := range h.github.received() {
		escaped, _, _ := strings.Cut(request.url, "?")
		if path, err := url.PathUnescape(escaped); err == nil && strings.EqualFold(path, want) {
			listed++
		}
	}
	return listed
}

// TestEveryRepositoryIsListedThoughThePageCapEndsEachPass: with more default repositories than
// CIResultsPagesPerPass pages reach in one pass, each pass starts at the repository after the one
// where the last pass stopped, so a repository late in the order is listed again within a few
// passes rather than never.
func TestEveryRepositoryIsListedThoughThePageCapEndsEachPass(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	newCIResultsRuns(t, h)
	repositories := []string{rowRepository}
	for i := 1; i <= 11; i++ {
		name := fmt.Sprintf("acme/r%02d", i)
		h.github.setRepository(name, name, int64(5000+i))
		h.projectDefault(name)
		repositories = append(repositories, name)
	}

	for pass := range 6 {
		if pass > 0 {
			advance(ReconcileInterval)
		}
		h.pass()
	}
	for _, repository := range repositories {
		if listed := listingsOf(h, repository, "ci-results.yaml"); listed < 3 {
			t.Errorf("six passes listed the ci-results.yaml runs of %s %d times, want at least 3: its recent listing and later ones", repository, listed)
		}
	}
}

// TestALongSweepBesideOtherRepositoriesKeepsMovingOn: a repository whose sweep needs more pages
// than the other default repositories leave it gets a pass that starts with it, so the sweep
// finishes windows and reads runs, and the other repositories are still listed.
func TestALongSweepBesideOtherRepositoriesKeepsMovingOn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reconciler.runsPerWindow = 10
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	for k := int64(1); k <= 3000; k++ {
		runs.addAt(10000+k, "completed", start.Add(-2*time.Hour-time.Duration(k)*20*time.Minute))
	}
	var others []string
	for i := 1; i <= 6; i++ {
		name := fmt.Sprintf("acme/r%02d", i)
		h.github.setRepository(name, name, int64(5000+i))
		h.projectDefault(name)
		h.github.answerStatus("/repos/"+name+"/actions/workflows/.github/workflows/ci-results.yaml/runs", http.StatusOK)
		others = append(others, name)
	}

	read := 0
	for pass := range 8 {
		if pass > 0 {
			advance(ReconcileInterval)
		}
		h.pass()
		if pass >= 2 {
			read += number(t, h.passLine(), "ci_results_runs_read")
		}
	}
	if read == 0 {
		t.Fatal("passes 3 to 8 read no run of the long sweep: it never had the pages to finish a window")
	}
	for _, repository := range others {
		if listed := listingsOf(h, repository, "ci-results.yaml"); listed < 3 {
			t.Errorf("eight passes listed the ci-results.yaml runs of %s %d times, want at least 3", repository, listed)
		}
	}
}

// TestAWorkflowListingAnswered404IsSkippedForCIResultsMissingWorkflowWait: a repository without a
// CI-results workflow answers 404 to its listing, and a pass asks for that listing again only once
// CIResultsMissingWorkflowWait has passed, so a repository that adds the workflow is listed again
// within that time.
func TestAWorkflowListingAnswered404IsSkippedForCIResultsMissingWorkflowWait(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	newCIResultsRuns(t, h)
	push := "/repos/" + rowRepository + "/actions/workflows/.github/workflows/ci-results-push.yaml/runs"
	h.github.answerStatus(push, http.StatusNotFound)

	h.pass()
	if listed := listingsOf(h, rowRepository, "ci-results-push.yaml"); listed != 1 {
		t.Fatalf("the first pass listed ci-results-push.yaml %d times, want 1: its 404 makes the sweep skip it", listed)
	}
	advance(ReconcileInterval)
	h.pass()
	if listed := listingsOf(h, rowRepository, "ci-results-push.yaml"); listed != 1 {
		t.Fatalf("two passes listed ci-results-push.yaml %d times, want 1", listed)
	}
	if listed := listingsOf(h, rowRepository, "ci-results.yaml"); listed < 2 {
		t.Fatalf("two passes listed ci-results.yaml %d times, want at least 2: only the 404 listing is skipped", listed)
	}
	h.github.answerStatus(push, 0)
	advance(CIResultsMissingWorkflowWait)
	h.pass()
	if listed := listingsOf(h, rowRepository, "ci-results-push.yaml"); listed < 2 {
		t.Fatalf("a pass %s after the 404 listed ci-results-push.yaml %d times in all, want it listed again", CIResultsMissingWorkflowWait, listed)
	}
}

func workflowReadsOf(h *harness, repository, file string) int {
	want := "/repos/" + repository + "/actions/workflows/.github/workflows/" + file
	read := 0
	for _, request := range h.github.received() {
		escaped, _, _ := strings.Cut(request.url, "?")
		if path, err := url.PathUnescape(escaped); err == nil && strings.EqualFold(path, want) {
			read++
		}
	}
	return read
}

// TestAWorkflowGitHubNamesNotActiveIsNotListed: GitHub answers the read of a CI-results workflow
// whose file the repository deleted, or that a person disabled, 200 with its state, deleted or
// disabled_manually, and lists its runs as it lists an active workflow's. A listing whose workflow's
// state no pass read in the last CIResultsMissingWorkflowWait reads it first, and a workflow that
// is not active is listed by no pass for that wait: over three passes, the last an hour after the
// first, neither workflow is listed, each pass line counts no listing page, run 8001 stays unread,
// and each workflow's state is read once an hour. The control is both workflows active: each pass
// lists them, and run 8001 is recorded.
func TestAWorkflowGitHubNamesNotActiveIsNotListed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, push, results string
		listed              bool
	}{
		{name: "deleted and disabled", push: "disabled_manually", results: "deleted"},
		{name: "active", push: "active", results: "active", listed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			start := time.Now().UTC().Truncate(time.Second)
			advance := h.clockAt(start)
			runs := newCIResultsRuns(t, h)
			runs.addAt(8001, "completed", start.Add(-2*time.Hour))
			runs.setWorkflowState(contracts.CIResultsPushPath, row.push)
			runs.setWorkflowState(contracts.CIResultsPath, row.results)

			for pass, by := range []time.Duration{0, ReconcileInterval, CIResultsMissingWorkflowWait} {
				advance(by)
				h.pass()
				if pages := number(t, h.passLine(), "ci_results_run_pages"); (pages > 0) != row.listed {
					t.Fatalf("pass %d listed %d pages; want pages listed %v", pass+1, pages, row.listed)
				}
			}
			for _, file := range []string{"ci-results-push.yaml", "ci-results.yaml"} {
				if listed := listingsOf(h, rowRepository, file); (listed > 0) != row.listed {
					t.Fatalf("three passes listed the runs of %s %d times; want listed %v", file, listed, row.listed)
				}
				if read := workflowReadsOf(h, rowRepository, file); read != 2 {
					t.Fatalf("three passes read the state of %s %d times, want 2: once an hour", file, read)
				}
			}
			stored, found := h.readOf(8001)
			if recorded := found && stored.Outcome == specresults.ReadRecorded; recorded != row.listed {
				t.Fatalf("the record of run 8001's read = %+v, %v; recorded %v, want %v", stored, found, recorded, row.listed)
			}
		})
	}
}

// TestAWorkflowThatTurnsActiveIsListedAfterTheHour: the first pass reads ci-results.yaml deleted,
// and GitHub then names it active again. A pass inside the hour still lists none of its runs; the
// pass an hour after the first reads its state again, finds it active, lists its runs and records
// run 8001.
func TestAWorkflowThatTurnsActiveIsListedAfterTheHour(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	runs.addAt(8001, "completed", start.Add(-2*time.Hour))
	runs.setWorkflowState(contracts.CIResultsPath, "deleted")

	h.pass()
	runs.setWorkflowState(contracts.CIResultsPath, "active")
	advance(CIResultsMissingWorkflowWait - time.Second)
	h.pass()
	if listed := listingsOf(h, rowRepository, "ci-results.yaml"); listed != 0 {
		t.Fatalf("two passes inside the hour listed the runs of ci-results.yaml %d times, want none: its state was last read deleted", listed)
	}
	if stored, found := h.readOf(8001); found {
		t.Fatalf("a pass inside the hour recorded %+v, want run 8001 unread", stored)
	}

	advance(time.Second)
	h.pass()
	if listed := listingsOf(h, rowRepository, "ci-results.yaml"); listed == 0 {
		t.Fatal("the pass an hour after the first listed no run of ci-results.yaml, want it listed: its state is active")
	}
	if stored, found := h.readOf(8001); !found || stored.Outcome != specresults.ReadRecorded {
		t.Fatalf("the record of run 8001's read = %+v, %v; want recorded", stored, found)
	}
}

// TestAFailedWorkflowStateReadListsAsBefore: GitHub answers the read of ci-results.yaml's state
// 500. Each pass lists the workflow's runs as it would with no read of the state, records run
// 8001, and names the failed read at WARN, and the next pass reads the state again, once a pass.
func TestAFailedWorkflowStateReadListsAsBefore(t *testing.T) {
	t.Parallel()
	const warning = "dispatch: CI-results repair did not read the state of a CI-results workflow; it lists the workflow and the next pass reads the state again"
	h := newHarness(t)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	runs.addAt(8001, "completed", start.Add(-2*time.Hour))
	h.github.answerStatus("/repos/"+rowRepository+"/actions/workflows/"+contracts.CIResultsPath, http.StatusInternalServerError)

	h.pass()
	advance(ReconcileInterval)
	h.pass()
	if listed := listingsOf(h, rowRepository, "ci-results.yaml"); listed < 2 {
		t.Fatalf("two passes listed the runs of ci-results.yaml %d times, want at least 2: a failed read of its state lists it as before", listed)
	}
	if read := workflowReadsOf(h, rowRepository, "ci-results.yaml"); read != 2 {
		t.Fatalf("two passes read the state of ci-results.yaml %d times, want 2: once a pass while it fails", read)
	}
	if stored, found := h.readOf(8001); !found || stored.Outcome != specresults.ReadRecorded {
		t.Fatalf("the record of run 8001's read = %+v, %v; want recorded", stored, found)
	}
	if lines := h.lines(warning); len(lines) != 2 {
		t.Fatalf("the passes logged %q %d times, want 2: %v", warning, len(lines), lines)
	}
}

// TestAStalledWorkflowStateReadStillListsInThePass: GitHub holds back its answer to the read of
// ci-results.yaml's state past CIResultsStateProbeTimeout. The pass gives up the read when its own
// deadline ends, not at the pass's bound, lists the workflow's runs as before in the same pass and
// records run 8001, and its line says the pass's bound did not end it. The next pass reads the
// state again.
func TestAStalledWorkflowStateReadStillListsInThePass(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := time.Now().UTC().Truncate(time.Second)
	advance := h.clockAt(start)
	runs := newCIResultsRuns(t, h)
	runs.addAt(8001, "completed", start.Add(-2*time.Hour))
	h.reconcile.PassTimeout = ReconcileInterval
	h.boundEndsAtTheStall()
	held := "/repos/" + rowRepository + "/actions/workflows/" + contracts.CIResultsPath
	h.github.stall(held)

	h.pass()
	if read := workflowReadsOf(h, rowRepository, "ci-results.yaml"); read != 1 {
		t.Fatalf("the first pass read the state of ci-results.yaml %d times, want 1", read)
	}
	if first := h.passLine(); first["deadline_reached"] != false {
		t.Fatalf("the first pass line = %v, want deadline_reached false: the held read ends at its own deadline", first)
	}
	if listed := listingsOf(h, rowRepository, "ci-results.yaml"); listed == 0 {
		t.Fatal("the first pass listed no run of ci-results.yaml, want it listed as before once the held read ended")
	}
	if stored, found := h.readOf(8001); !found || stored.Outcome != specresults.ReadRecorded {
		t.Fatalf("the record of run 8001's read = %+v, %v; want recorded by the first pass", stored, found)
	}
	h.github.unstall(held)

	advance(ReconcileInterval)
	h.pass()
	if read := workflowReadsOf(h, rowRepository, "ci-results.yaml"); read != 2 {
		t.Fatalf("two passes read the state of ci-results.yaml %d times, want 2: the second reads it again", read)
	}
}

const skippedLine = "dispatch: CI-results repair skips a CI-results run GitHub left queued for more than a day"

// TestASweepPassesARunGitHubLeftQueuedWithNoJob: GitHub can leave a run queued with no job for
// good, and a run not completed holds a sweep's position at its creation, so such a run created 8
// days ago, before the watermark's floor, would keep every sweep from finishing. A process's first
// pass reads the run's jobs, finds none, and moves past the run unread: its sweep finishes, and
// the pass after it lists from the watermark's floor, not from the run. The next day's sweep lists
// the run again and moves past it with no read of its jobs, and the process names the run once.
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

// TestARunQueuedLessThanADayStillHoldsTheListing: GitHub can still give a run it has held queued
// for less than a day its jobs, so a run queued 2 hours, of which GitHub lists no job yet, holds the
// watermark at its creation, as any run not completed does: the next pass lists from it. No pass
// asks GitHub for its jobs.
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

// TestAnOldRunGitHubDidNotAbandonStillHoldsTheListing: a run created 8 days ago that GitHub may
// still run holds the sweep's position at its creation, as any run not completed does, and the next
// pass lists from it: one queued that GitHub lists a job of, whose jobs the first pass lists once,
// and one in progress with no job listed, whose jobs no pass asks for, since only a queued run can
// be abandoned.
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

// TestTheWatermarkPassesAnAbandonedRunInsideTheRetention: a run queued with no job since 3 days ago
// is inside the watermark's floor, so the listing from the watermark, not only a sweep, would stop
// at it. Fifteen runs created since then make the first pass walk windows of a page past it, and
// once it moves past the run unread the watermark goes on to its newest window: the next pass lists
// from after the run. The control is the same run with a job, which holds the watermark at its
// creation, so the next pass lists from it.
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
			h.reconciler.runsPerWindow = 10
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

// TestAnAbandonedRunThatCompletesIsReadByTheNextSweep: a process remembers that GitHub left a run
// queued with no job, but the run can still be given its jobs and complete. A run the first pass
// moved past that GitHub then completes is read by the next day's sweep, which lists it again, and
// its results are recorded. The control is the same run left queued: the next day's sweep moves past
// it again, unread.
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

// TestAStopAtTheJobsListingLeavesTheRunHolding: a rate limit GitHub answers the listing of the jobs
// of a run queued since 8 days ago with ends the pass there. The run counts as neither abandoned nor
// failed, the sweep stays where it was, and the next pass lists the run's jobs again and moves past
// it. The control is no limit: the first pass moves past the run, and the next pass lists from the
// watermark's floor and lists its jobs no more.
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

// TestThePassBoundAtTheJobsListingLeavesTheRunHolding: the pass's bound ends while GitHub holds back
// its answer to the listing of the jobs of a run queued since 8 days ago, and the pass ends there,
// as it ends at a read of a run its bound cut short. The run counts as neither abandoned nor failed
// and is named at no WARN, no answer about it is kept, and the sweep stays where it was: the next
// pass lists from CIResultsSweepReach ago again and lists the run's jobs again.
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

// TestAReRunIsQueuedFromItsOwnStart: a re-run keeps its run's creation time and starts its own
// queue time, run_started_at. A run created 8 days ago whose second attempt GitHub has held queued
// with no job for 2 hours holds the sweep's position at the run's creation, and no pass lists the
// attempt's jobs. The control is the same attempt queued for 2 days: the first pass lists its jobs
// once and moves past it, and the next pass lists from the watermark's floor.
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

// TestARunLeftQueuedThatGitHubNoLongerHoldsHoldsNothing: GitHub answers 404 for the jobs of a run
// deleted since a listing named it. A run listed queued since 8 days ago whose jobs GitHub answers
// so holds neither the sweep nor the watermark, counts as not found and not failed, is named with
// that reason, and the next day's sweep, which lists it again, asks GitHub for its jobs no more.
// GitHub's 500 to that read is the control: the run holds the listing at its creation, as a run
// whose read failed does, the read counts as failed, and each pass that lists the run asks again.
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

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
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// A rate limit at the page of an owed listing, or at an owed run's read, ends the repair there:
// the pass's attempt fails naming the limit, nothing is recorded, and the owed row stays as it was,
// due at once and read no more times, for the next pass.
func TestARateLimitEndsAPassAtTheCIResultsRuns(t *testing.T) {
	t.Parallel()
	listing := repairListing(contracts.CIResultsPath)
	for _, row := range []struct{ name, limited string }{
		{name: "at an owed listing", limited: listing},
		{name: "at an owed run's read", limited: repairRunRead(8001)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newRepairRig(t)
			h.github.add(8001, "completed")
			if row.limited == listing {
				h.oweListing(contracts.CIResultsPath, h.moments.Now())
			} else {
				h.oweRun(8001, 1)
			}
			runs, listings := h.owedRuns(), h.owedListings()
			h.github.rateLimitNext(row.limited)

			h.pass()
			h.requireAttempt(false, "rate-limited")
			h.requireReads(0)
			if stored, found := h.readOf(8001); found {
				t.Fatalf("the rate-limited pass recorded %+v, want run 8001 unread", stored)
			}
			if asked := h.github.countPath(0, row.limited); asked != 1 {
				t.Fatalf("the pass asked for %s %d times, want once: the limit ends the repair there", row.limited, asked)
			}
			if after, listed := h.owedRuns(), h.owedListings(); !slices.Equal(after, runs) || !slices.Equal(listed, listings) {
				t.Fatalf("after the rate limit the owed runs are %q and listings %q, want them as they were, %q and %q", after, listed, runs, listings)
			}
		})
	}
}

// A pass with no App client returns without a panic and leaves the owed run owed: it has no client
// to read the run with. The same rig with the client records the run and deletes its row, so a pass
// that left the repair out fails this test.
func TestAPassWithNoReaderReadsNoOwedCIResultsRun(t *testing.T) {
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
			h.oweRun(8001, 1)
			if !reader {
				h.useClient(nil)
				h.pass()
				if owed := h.owedRuns(); !slices.Equal(owed, []string{"8001 1 0"}) {
					t.Fatalf("the pass with no reader left the owed runs %q, want run 8001 attempt 1 owed as it was", owed)
				}
				return
			}
			h.pass()
			h.requireRecorded(8001)
			if owed := h.owedRuns(); len(owed) != 0 {
				t.Fatalf("the pass with the reader left the owed runs %q, want none", owed)
			}
		})
	}
}

// An owed listing of a workflow the repository does not hold, which GitHub answers 404, is no
// failure: the pass's attempt succeeds and the listing is owed no more. A listing GitHub answers
// 500 fails the attempt, naming the workflow, and stays owed, listed once. Either way the repair
// has read the owed run before it.
func TestAListingOfAWorkflowTheRepositoryDoesNotHoldIsNoFailure(t *testing.T) {
	t.Parallel()
	pushListing := repairListing(contracts.CIResultsPushPath)
	for _, status := range []int{http.StatusNotFound, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			h := newRepairRig(t)
			h.github.add(8001, "completed")
			h.oweRun(8001, 1)
			window := h.oweListing(contracts.CIResultsPushPath, h.moments.Now())
			h.github.answerStatus(pushListing, status)

			h.pass()
			var want []string
			if status == http.StatusNotFound {
				h.requireAttempt(true, "")
			} else {
				h.requireAttempt(false, "500")
				if !strings.Contains(h.attempts[0].cause, "ci-results-push.yaml") {
					t.Fatalf("the failure %q does not name the workflow listing", h.attempts[0].cause)
				}
				want = []string{fmt.Sprintf("%s %s %s 1", contracts.CIResultsPushPath, window.since.Format(time.RFC3339), window.until.Format(time.RFC3339))}
			}
			if owed := h.owedListings(); !slices.Equal(owed, want) {
				t.Fatalf("after GitHub answered the listing %d, the owed listings are %q, want %q", status, owed, want)
			}
			h.requireRecorded(8001)
			h.requireReads(1)
		})
	}
}

// An owed listing that names a run not completed, or one whose read fails, records the runs it
// finished and stays owed, listed once. Fifteen older runs split the listing into windows, oldest
// first: the row keeps how far the listing got, the end of the last window before the one that
// holds the run it left, so before that run. A pass inside its backoff asks GitHub nothing of it;
// the first pass after lists from that point, never a window before it, reads the run it left,
// asking nothing of the runs it recorded before, and the listing is owed no more.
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
			older := func(k int64) time.Time { return start.Add(-23*time.Hour + time.Duration(k)*5*time.Minute) }
			for k := int64(1); k <= 15; k++ {
				h.github.addAt(9000+k, "completed", older(k))
			}
			row.unread(h)
			window := h.oweListing(contracts.CIResultsPath, start)

			h.pass()
			h.requireReads(row.reads + 15)
			h.requireRecorded(8001, 8004)
			if _, found := h.readOf(8003); found {
				t.Fatal("the first pass recorded run 8003, want it unread")
			}
			want := []string{fmt.Sprintf("%s %s %s 1", contracts.CIResultsPath, window.since.Format(time.RFC3339), window.until.Format(time.RFC3339))}
			if owed := h.owedListings(); !slices.Equal(owed, want) {
				t.Fatalf("after the listing left run 8003 unread, the owed listings are %q, want %q", owed, want)
			}
			through, listed := h.listedThrough(contracts.CIResultsPath)
			if !listed || through.Before(older(15)) || !through.Before(start.Add(-2*time.Hour)) {
				t.Fatalf("the listing that left run 8003 unread got through %s (%t), want from run 9015's creation, %s, to before run 8003's, %s",
					through, listed, older(15), start.Add(-2*time.Hour))
			}
			row.mend(h)
			asked := len(h.github.windows(0))

			h.advance(repairFirstBackoff - time.Minute)
			h.pass()
			if again := h.github.windows(asked); len(again) != 0 {
				t.Fatalf("the pass inside the listing's backoff asked for %v, want nothing", again)
			}
			h.advance(time.Minute)
			h.pass()
			again := h.github.windows(asked)
			if len(again) == 0 || !again[0].since.Equal(through) || !again[len(again)-1].until.Equal(window.until) {
				t.Fatalf("the pass after the listing's backoff asked for %v, want windows from where the listing got, %s, to %s", again, through, window.until)
			}
			h.requireReads(1)
			h.requireRecorded(8003)
			if owed := h.owedListings(); len(owed) != 0 {
				t.Fatalf("after the listing read every run of its window, the owed listings are %q, want none", owed)
			}
		})
	}
}

// A rate limit at the read of the 30th of 40 owed runs ends the pass there: the runs before it are
// recorded and owed no more, and it and the runs after it stay owed as they were. The next pass
// reads those, so each run is read once.
func TestAPassCutShortGoesOnFromWhereItStopped(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	start := h.moments.Now()
	for id := int64(8001); id <= 8040; id++ {
		h.github.addAt(id, "completed", start.Add(-time.Duration(8041-id)*4*time.Hour))
		h.oweRun(id, 1)
	}
	h.github.rateLimitNext(repairRunRead(8030))

	h.pass()
	h.requireAttempt(false, "rate-limited")
	h.requireReads(29)
	owed := h.owedRuns()
	if _, found := h.readOf(8030); found || len(owed) != 11 || owed[0] != "8030 1 0" {
		t.Fatalf("after the limit at run 8030, its read recorded = %t and the owed runs are %q, want runs 8030 through 8040 owed as they were", found, owed)
	}

	h.advance(ReconcileInterval)
	h.pass()
	h.requireAttempt(true, "")
	h.requireReads(11)
	for id := int64(8001); id <= 8040; id++ {
		h.requireRecorded(id)
	}
	if owed := h.owedRuns(); len(owed) != 0 {
		t.Fatalf("after the second pass the owed runs are %q, want none", owed)
	}
}

// An owed read no report of which can still be fresh is dropped unread: a run owed more than 72
// days ago (30 days to re-run a run, 35 for an attempt to run, 7 that its report is kept), and a
// listing whose window ended more than 72 days ago. A run owed less long ago is read.
func TestTheRepairDropsAnOwedReadNoReportOfWhichCanBeFresh(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	start := h.moments.Now()
	h.github.addAt(8001, "completed", start.Add(-repairReportReach-2*time.Hour))
	h.github.addAt(8002, "completed", start.Add(-repairReportReach))
	h.oweRunAt(8001, 1, start.Add(-repairReportReach-time.Hour))
	h.oweRunAt(8002, 1, start.Add(-repairReportReach+time.Hour))
	h.oweListing(contracts.CIResultsPath, start.Add(-repairReportReach-time.Minute))

	h.pass()
	if asked := h.github.countPath(0, repairRunRead(8001)); asked != 0 {
		t.Fatalf("the pass read run 8001, owed more than 72 days ago, %d times, want none", asked)
	}
	if pages := h.github.pages(0); pages != 0 {
		t.Fatalf("the pass listed %d pages of a window that ended more than 72 days ago, want none", pages)
	}
	if stored, found := h.readOf(8001); found {
		t.Fatalf("the pass recorded %+v of run 8001, owed more than 72 days ago; want no read", stored)
	}
	h.requireRecorded(8002)
	if runs, listings := h.owedRuns(), h.owedListings(); len(runs) != 0 || len(listings) != 0 {
		t.Fatalf("after the pass the owed runs are %q and listings %q, want none", runs, listings)
	}
}

// A pass reads at most 100 owed runs, and the next pass reads the rest.
func TestAPassReadsAtMostCIResultsReadsPerPassRuns(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	start := h.moments.Now()
	for k := int64(1); k <= repairReadsPerPass+5; k++ {
		h.github.addAt(8000+k, "completed", start.Add(-time.Duration(k)*time.Hour))
		h.oweRun(8000+k, 1)
	}

	h.pass()
	h.requireReads(repairReadsPerPass)
	if owed := h.owedRuns(); len(owed) != 5 {
		t.Fatalf("after the first pass the owed runs are %q, want the 5 past the cap", owed)
	}

	h.advance(ReconcileInterval)
	h.pass()
	h.requireReads(5)
	for k := int64(1); k <= repairReadsPerPass+5; k++ {
		h.requireRecorded(8000 + k)
	}
	if owed := h.owedRuns(); len(owed) != 0 {
		t.Fatalf("after the second pass the owed runs are %q, want none", owed)
	}
}

// An owed read of attempt 1 of a run GitHub has since re-run, naming attempt 2 its latest, can
// never be made: a read takes a run's latest attempt alone. The pass deletes the row with no read
// recorded and no failure, and asks GitHub nothing of it after; attempt 2's own event brings its
// read.
func TestAnOwedReadOfAnAttemptGitHubHasReRunIsOwedNoMore(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	h.github.add(8001, "completed")
	h.github.rerun(8001, 2)
	h.oweRun(8001, 1)

	h.pass()
	h.requireAttempt(true, "")
	h.requireReads(1)
	for attempt := int64(1); attempt <= 2; attempt++ {
		if stored, found := h.readOfAttempt(8001, attempt); found {
			t.Fatalf("the pass recorded %+v of attempt %d of run 8001, want no read", stored, attempt)
		}
	}
	if owed := h.owedRuns(); len(owed) != 0 {
		t.Fatalf("after GitHub named a later attempt, the owed runs are %q, want none", owed)
	}

	h.advance(ReconcileInterval)
	h.pass()
	h.requireReads(0)
}

// An owed read waits two passes after the first read that left it owed, twice as long after each
// further one, and never more than six hours, however many reads it has had.
func TestTheBackoffOfAnOwedReadDoublesToItsLimit(t *testing.T) {
	t.Parallel()
	for reads, want := range map[int64]time.Duration{
		1: repairFirstBackoff, 2: 2 * repairFirstBackoff, 6: 32 * repairFirstBackoff, 7: repairBackoffLimit, 1 << 40: repairBackoffLimit,
	} {
		if got := ciResultsOwedBackoff(reads); got != want {
			t.Errorf("the backoff after %d reads = %s, want %s", reads, got, want)
		}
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
				err := h.deliver(envelope)
				if err == nil {
					t.Fatalf("delivery %d: the intake answered no failure of its %s of run 8002", delivery, row.name)
				}
				if errors.Is(err, errCIResultsReadNotOwed) {
					t.Fatalf("delivery %d: the intake could not owe its %s of run 8002, which deliver hands back: %v", delivery, row.name, err)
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
	window := repairWindow{since: completed.Add(-repairWindowReach), until: completed}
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

// The release before this one owed no read: it listed the CI-results runs itself, so a completed
// run whose read it acknowledged undone, and which its listing had not yet reached when it stopped,
// is read by nothing this release does but the rollout's migration, which owes one listing of each
// CI-results workflow of each default repository over the 72 hours before it runs. After that
// migration a pass lists both workflows' windows and reads the completed run no read is recorded
// of, and not a run created before the window; the pass after it lists nothing.
func TestTheRolloutReadsACIResultsRunTheReleaseBeforeLeftUnread(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	rollout, err := store.MigrationText(20261215041015)
	if err != nil {
		t.Fatalf("read the rollout's migration: %v", err)
	}
	if _, err := h.pool.Exec(h.ctx, rollout); err != nil {
		t.Fatalf("apply the rollout's migration: %v", err)
	}
	var since, until time.Time
	if err := h.pool.QueryRow(h.ctx, `select created_since, created_until from ci_results_listings_owed
		where repository = $1 and workflow_path = $2`, deliveryRepo, contracts.CIResultsPath).Scan(&since, &until); err != nil {
		t.Fatalf("read the listing of %s the rollout owes: %v", contracts.CIResultsPath, err)
	}
	if owed := h.owedListings(); len(owed) != 2 || until.Sub(since) != 72*time.Hour {
		t.Fatalf("after the rollout the owed listings are %q, want one of each CI-results workflow over the 72 hours before it", owed)
	}
	h.moments.Set(until.Add(time.Minute))
	h.github.addAt(8001, "completed", until.Add(-2*time.Hour))
	h.github.addAt(8002, "completed", since.Add(-time.Hour))

	h.pass()
	window := repairWindow{since: since.Truncate(time.Second), until: until.Truncate(time.Second)}
	if asked := h.github.windows(0); len(asked) != 1 || !asked[0].since.Equal(window.since) || !asked[0].until.Equal(window.until) {
		t.Fatalf("the pass listed the %s windows %v, want the rollout's window %v", contracts.CIResultsPath, asked, window)
	}
	if listed := h.github.countPath(0, repairListing(contracts.CIResultsPushPath)); listed != 1 {
		t.Fatalf("the pass listed the %s runs %d times, want once", contracts.CIResultsPushPath, listed)
	}
	h.requireReads(1)
	h.requireRecorded(8001)
	if stored, found := h.readOf(8002); found {
		t.Fatalf("the pass recorded %+v of run 8002, created before the rollout's window; want no read", stored)
	}
	if owed := h.owedListings(); len(owed) != 0 {
		t.Fatalf("after the pass the owed listings are %q, want none", owed)
	}

	h.advance(ReconcileInterval)
	h.pass()
	if pages := h.github.pages(h.lastSent); pages != 0 {
		t.Fatalf("the pass after the rollout's listings listed %d pages, want none", pages)
	}
}

// A rollout listing too long for one pass's bound goes on where it stopped. The window of
// ci-results.yaml holds 640 runs whose reads are recorded already, so only its pages cost calls,
// more than 120 at ten runs a window and two calls a second: the repair's one-minute bound cuts the
// walk, and the row keeps how far it got and is owed again after a failed listing's backoff. The
// next pass after that backoff, of a process restarted since, lists from there alone, asking GitHub
// for no window the first pass finished, and finishes the listing.
func TestARolloutListingLongerThanItsBoundGoesOnWhereItStopped(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	rollout, err := store.MigrationText(20261215041015)
	if err != nil {
		t.Fatalf("read the rollout's migration: %v", err)
	}
	if _, err := h.pool.Exec(h.ctx, rollout); err != nil {
		t.Fatalf("apply the rollout's migration: %v", err)
	}
	var since, until time.Time
	if err := h.pool.QueryRow(h.ctx, `select created_since, created_until from ci_results_listings_owed
		where repository = $1 and workflow_path = $2`, deliveryRepo, contracts.CIResultsPath).Scan(&since, &until); err != nil {
		t.Fatalf("read the listing of %s the rollout owes: %v", contracts.CIResultsPath, err)
	}
	h.moments.Set(until.Add(time.Minute))
	const runs = 640
	for i := range runs {
		id := int64(10000 + i)
		h.github.addAt(id, "completed", since.Add(time.Minute+time.Duration(i)*(70*time.Hour/runs)))
		if _, err := specresults.RefuseRead(h.ctx, h.pool, specresults.RunRead{
			RunKey: specresults.RunKey{Repository: deliveryRepo, RunID: id, Attempt: 1}, Project: repairProject,
			WorkflowPath: contracts.CIResultsPath, Event: "schedule", HeadSHA: ciResultsHead,
		}, "READ_BEFORE", "an earlier process read the run"); err != nil {
			t.Fatalf("record the earlier read of run %d: %v", id, err)
		}
	}

	bound := h.passAtRepairBound()

	if !bound.reached || !errors.Is(bound.atBound, context.DeadlineExceeded) {
		t.Fatalf("at the repair's one-minute bound: reached=%t, repair context error=%v; want its own deadline reached", bound.reached, bound.atBound)
	}
	through, listed := h.listedThrough(contracts.CIResultsPath)
	if !listed || !through.After(since) || !through.Before(until) {
		t.Fatalf("the listing the bound cut got through %s (%t), want a point inside its window, %s to %s", through, listed, since, until)
	}
	if reads := h.github.reads(h.lastSent); reads != 0 {
		t.Fatalf("the listing read %d runs whose reads were recorded already, want none", reads)
	}
	resume := through.Truncate(time.Second)
	asked := len(h.github.windows(0))
	h.useClient(h.github.client)
	h.advance(repairFirstBackoff)

	h.pass()

	next := h.github.windows(asked)
	if len(next) == 0 || !next[0].since.Equal(resume) {
		t.Fatalf("the next pass asked for %v, want windows from where the first pass got, %s", next, resume)
	}
	for _, window := range next {
		if window.until.Before(resume) {
			t.Fatalf("the next pass asked for the window %v again, which the first pass finished before %s", window, resume)
		}
	}
	h.requireReads(0)
	if owed := h.owedListings(); len(owed) != 0 {
		t.Fatalf("after the next pass the owed listings are %q, want the listing finished", owed)
	}
}

func TestTheCIResultsRepairRunsWithNoDeliverySettings(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	h.github.add(8001, "completed")
	h.oweRun(8001, 1)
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
		{name: "a failed owed listing", path: repairListing(contracts.CIResultsPath)},
		{name: "a failed owed run read", path: repairRunRead(8001)},
		{name: "a rate-limited owed run read", path: repairRunRead(8001), limited: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newRepairRig(t)
			seedDeliverySettings(t, h.ctx, h.pool)
			if err := RecordReconcileSuccess(h.ctx, h.pool, h.moments.Now().Add(-ReconcileInterval)); err != nil {
				t.Fatalf("record the earlier delivery success: %v", err)
			}
			h.github.add(8001, "completed")
			if row.path == repairRunRead(8001) {
				h.oweRun(8001, 1)
			} else {
				h.oweListing(contracts.CIResultsPath, h.moments.Now())
			}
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

// A secondary GraphQL limit holds this installation's REST calls too. Repair must therefore
// record the owed run before a merged-PR backlog reaches that limit, in this same pass.
func TestACIResultsRunIsReadInAPassBehindADeliveryBacklog(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	settings := seedDeliverySettings(t, h.ctx, h.pool)
	start := h.moments.Now()
	h.github.add(8001, "completed")
	h.oweRun(8001, 1)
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

// The repair has its own one-minute deadline, not a deadline on the delivery pass. Owed reads
// longer than that bound stop at it, the read it cut owed again after its backoff as the reads
// that failed before it are, the rows it did not reach left as they were, while delivery still
// records a run; the next pass reads the rows the first left.
func TestACIResultsRepairLongerThanItsBoundStopsThereAndTheDeliveryStepsRun(t *testing.T) {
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
	// GitHub answers each owed run's read 502, which the read asks again after 1 s and then 2 s:
	// with the 500 ms pace a read takes 3.5 s of the pass's clock, so forty of them take more than
	// the repair's minute, and fewer than the 100-read cap.
	const owed = 40
	for i := range owed {
		id := int64(10001 + i)
		h.github.add(id, "completed")
		h.github.answerStatus(repairRunRead(id), http.StatusBadGateway)
		h.oweRun(id, 1)
	}
	requireRecordedDeployRun(t, h, deployRun, 0)

	bound := h.passAtRepairBound()

	if !bound.reached || !errors.Is(bound.atBound, context.DeadlineExceeded) {
		t.Fatalf("at the repair's one-minute bound: reached=%t, repair context error=%v; want its own deadline reached, without cancelling delivery", bound.reached, bound.atBound)
	}
	requireRecordedDeployRun(t, h, deployRun, 1)
	// The deploy row is the durable witness; both its listing and the repair used the real App
	// client and installation 1's ledger.
	runs := h.owedRuns()
	read, left := 0, 0
	for _, run := range runs {
		switch {
		case strings.HasSuffix(run, " 1 1"):
			read++
		case strings.HasSuffix(run, " 1 0"):
			left++
		}
	}
	if len(runs) != owed || read == 0 || left == 0 || read+left != owed {
		t.Fatalf("after the bounded repair the owed runs are %q; want all %d still owed, some read once and the rest left as they were", runs, owed)
	}
	for i := range owed {
		h.github.answerStatus(repairRunRead(int64(10001+i)), 0)
	}
	h.advance(ReconcileInterval)

	nextBound := h.passAtRepairBound()

	if nextBound.reached && !errors.Is(nextBound.atBound, context.DeadlineExceeded) {
		t.Fatalf("the next repair exceeded its own bound: %v", nextBound.atBound)
	}
	h.requireReads(left)
	if after := h.owedRuns(); len(after) != read {
		t.Fatalf("after the next pass the owed runs are %q; want the %d the first pass read, inside their backoff, and none it left", after, read)
	}
	if got := storedRunIDs(t, h.reconciler); !slices.Equal(got, []int64{deployRun}) {
		t.Fatalf("delivery's stored runs = %v, want only the unseen deploy run %d", got, deployRun)
	}
}

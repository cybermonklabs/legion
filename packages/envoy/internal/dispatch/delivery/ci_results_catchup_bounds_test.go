package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

type pausingClock struct {
	clock.Clock
	note func(time.Duration)
}

func (c pausingClock) Sleep(ctx context.Context, d time.Duration) error {
	if c.note != nil {
		c.note(d)
	}
	return ctx.Err()
}

const (
	catchUpFailedTotal   = "envoy_dispatch_ci_results_catchup_failed_total"
	catchUpGaveUpRun     = "dispatch delivery: CI-results catch-up gave up a run; its results are not read"
	catchUpGaveUpRequest = "dispatch delivery: CI-results catch-up gave up a request; the runs of its range it did not read are not read"
)

var catchUpFailureCounted = regexp.MustCompile(`(?m)^` + catchUpFailedTotal + `\{[^}]*\} [1-9][0-9]*$`)

func linesOf(logs *logtest.Buffer, msg string) []map[string]any {
	var lines []map[string]any
	for _, record := range loggedRecords(logs) {
		if record["msg"] == msg {
			lines = append(lines, record)
		}
	}
	return lines
}

func requireGaveUp(t *testing.T, logs *logtest.Buffer, registry *metrics.Registry, msg, repo, reason string, runID int64) {
	t.Helper()
	lines := linesOf(logs, msg)
	switch {
	case len(lines) != 1:
		t.Errorf("the passes logged %d lines %q, want one naming %s and the reason %q:\n%s", len(lines), msg, repo, reason, logs.String())
	case lines[0]["level"] != "ERROR" || lines[0]["repo"] != repo || lines[0]["catchup_failed"] != reason || (runID != 0 && lines[0]["run_id"] != float64(runID)):
		t.Errorf("the line = %v, want ERROR naming %s, catchup_failed %q and run %d (0: no run)", lines[0], repo, reason, runID)
	}
	want := fmt.Sprintf(`%s{reason=%q} 1`, catchUpFailedTotal, reason)
	text := string(registry.Text(catchUpFailedTotal))
	if !strings.Contains(text, want+"\n") {
		t.Errorf("the registry's %s reads %q, want the line %q", catchUpFailedTotal, text, want)
	}
	if counted := catchUpFailureCounted.FindAllString(text, -1); len(counted) > 1 {
		t.Errorf("the registry's %s counts %v, want the reason %q alone", catchUpFailedTotal, counted, reason)
	}
}

func requireNothingGivenUp(t *testing.T, logs *logtest.Buffer, registry *metrics.Registry, when string) {
	t.Helper()
	if lines := append(linesOf(logs, catchUpGaveUpRun), linesOf(logs, catchUpGaveUpRequest)...); len(lines) != 0 {
		t.Errorf("%s the passes logged %v, want no line of a catch-up that gave up", when, lines)
	}
	if counted := catchUpFailureCounted.FindAllString(string(registry.Text(catchUpFailedTotal)), -1); len(counted) != 0 {
		t.Errorf("%s the registry's %s counts %v, want nothing", when, catchUpFailedTotal, counted)
	}
}

func (rig *catchUpRig) requestListed(t *testing.T, runID int64) time.Time {
	t.Helper()
	requested := rig.requestRange(t, rig.since, rig.until, 0)
	if _, err := rig.pool.Exec(t.Context(), `
		insert into ci_results_catchup_gaps (repo, requested_at, run_id, attempt, run_started_at) values ($1, $2, $3, 1, $4)`,
		deliveryRepo, requested, runID, rig.since.Add(30*time.Minute)); err != nil {
		t.Fatalf("record run %d as the gap of the catch-up request: %v", runID, err)
	}
	if _, err := rig.pool.Exec(t.Context(), `update ci_results_catchups set enumerated_at = now(), gaps = 1, open = 1 where repo = $1 and requested_at = $2`,
		deliveryRepo, requested); err != nil {
		t.Fatalf("mark the catch-up request listed with one open gap: %v", err)
	}
	return requested
}

func (rig *catchUpRig) requestRange(t *testing.T, since, until time.Time, ago time.Duration) time.Time {
	t.Helper()
	var requestedAt time.Time
	if err := rig.pool.QueryRow(t.Context(), `
		insert into ci_results_catchups (repo, since, until, requested_at) values ($1, $2, $3, now() - make_interval(secs => $4))
		returning requested_at`, deliveryRepo, since, until, ago.Seconds()).Scan(&requestedAt); err != nil {
		t.Fatalf("request a CI-results catch-up of %s from %s to %s: %v", deliveryRepo, since, until, err)
	}
	return requestedAt
}

func (rig *catchUpRig) stateAt(t *testing.T, requestedAt time.Time) (state catchUpState, ended string) {
	t.Helper()
	if err := rig.pool.QueryRow(t.Context(), `
		select enumerated_at is not null, gaps, open, coalesce(ended, '') from ci_results_catchups where repo = $1 and requested_at = $2`,
		deliveryRepo, requestedAt).Scan(&state.enumerated, &state.gaps, &state.open, &ended); err != nil {
		t.Fatalf("read the CI-results catch-up request of %s made at %s: %v", deliveryRepo, requestedAt, err)
	}
	return state, ended
}

func (rig *catchUpRig) gap(t *testing.T, requestedAt time.Time, runID int64) (closed bool, outcome string) {
	t.Helper()
	if err := rig.pool.QueryRow(t.Context(), `
		select closed_at is not null, coalesce(outcome, '') from ci_results_catchup_gaps where repo = $1 and requested_at = $2 and run_id = $3`,
		deliveryRepo, requestedAt, runID).Scan(&closed, &outcome); err != nil {
		t.Fatalf("read the gap of run %d of the catch-up request made at %s: %v", runID, requestedAt, err)
	}
	return closed, outcome
}

func (rig *catchUpRig) readOf(t *testing.T, runID int64) (specresults.StoredRead, bool) {
	t.Helper()
	stored, found, err := specresults.ReadOf(t.Context(), rig.pool, specresults.RunKey{Repository: deliveryRepo, RunID: runID, Attempt: 1})
	if err != nil {
		t.Fatalf("ReadOf run %d: %v", runID, err)
	}
	return stored, found
}

// TestACIResultsCatchUpReadsAtMostItsLimitOfGapsInAPassAndPausesBetweenRequests: a catch-up
// request's range holds 3 completed runs no read is stored of. The first delivery reconcile pass
// must read exactly 2 of them and leave one open; the next pass must read the last one, so each run
// is read once in all and recorded. In each pass every request the catch-up sends GitHub (each
// listing page, each request of a read, the installation lookup and the token mint) must be paced:
// one pause or more of 500 ms on the reconcile's clock before each request but the first, none
// before the first, and no pause of another length. A download of an artifact from its storage,
// which the stand-in for GitHub does not see, is paced too, so two pauses may come between two
// requests it sees, and a pause after the last. The values are written here, not taken from
// CIResultsCatchUpReadsPerPass and CIResultsCatchUpPace, so changing either fails the test.
func TestACIResultsCatchUpReadsAtMostItsLimitOfGapsInAPassAndPausesBetweenRequests(t *testing.T) {
	t.Parallel()
	const limit = 2
	const pace = 500 * time.Millisecond
	paced := regexp.MustCompile(`^U(P+U)*P*$`)
	rig := newCatchUpRig(t, false)
	unread := []int64{ciResultsRunID}
	for k := range limit {
		id := int64(catchUpRecordedRun + 1 + k)
		rig.github.addRun(id, "completed", rig.since.Add(time.Duration(40+k)*time.Minute))
		unread = append(unread, id)
	}
	rig.reconcile.clock = pausingClock{Clock: clock.Real(), note: rig.github.notePause}
	rig.request(t)

	first := rig.pass(t)
	if read := rig.github.readsOf(first); len(read) != limit {
		t.Fatalf("the first pass read the runs %v, want exactly %d of the %d gaps", read, limit, limit+1)
	}
	if state := rig.state(t); !state.is(limit+1, 1) {
		t.Fatalf("after the first pass the catch-up request is %s, want enumerated with %d gaps and 1 open", state, limit+1)
	}
	if got := rig.github.pacing(first, pace); !paced.MatchString(got) {
		t.Fatalf("the first pass's requests to GitHub (U) and pauses on the reconcile's clock (P a pause of %s, S any other) came as %q, want one P or more between each two U and none before the first", pace, got)
	}

	second := rig.pass(t)
	if read := rig.github.readsOf(second); len(read) != 1 {
		t.Fatalf("the second pass read the runs %v, want the one gap the first pass left", read)
	}
	if state := rig.state(t); !state.is(limit+1, 0) {
		t.Fatalf("after the second pass the catch-up request is %s, want enumerated with %d gaps and 0 open", state, limit+1)
	}
	if got := rig.github.pacing(second, pace); !paced.MatchString(got) {
		t.Fatalf("the second pass's requests to GitHub and pauses came as %q, want one P or more between each two U and none before the first", got)
	}
	for _, id := range unread {
		if asked := rig.github.count(runPath(id)); asked != 1 {
			t.Errorf("the two passes read run %d %d times, want once", id, asked)
		}
		if stored, found := rig.readOf(t, id); !found || stored.Outcome != specresults.ReadRecorded {
			t.Errorf("after the two passes the record of run %d's read = %+v, %v; want recorded", id, stored, found)
		}
	}
}

// TestACatchUpGapThatFailsCIResultsCatchUpTriesPassesClosesAsFailedAndANewerRequestRuns: an older
// catch-up request's one gap, run 7001, answers 403 to every read, and a newer request covers a later
// range holding run 7003, no read of it stored. Each of the first 5 passes must read run 7001 once
// and keep the gap open until the fifth, which must close it with the outcome "failed", leaving the
// older request with no gap open, log one ERROR line "dispatch delivery: CI-results catch-up gave up
// a run; its results are not read" naming the run and catchup_failed "failed", and count
// envoy_dispatch_ci_results_catchup_failed_total{reason="failed"} 1; the passes before it log no
// such line and count nothing. The next pass must run the newer request: list its range alone,
// read run 7003 once and record it, and not read run 7001 again. The 5 is written here, not taken
// from CIResultsCatchUpTries, so changing the constant fails the test.
func TestACatchUpGapThatFailsCIResultsCatchUpTriesPassesClosesAsFailedAndANewerRequestRuns(t *testing.T) {
	t.Parallel()
	const tries = 5
	rig := newCatchUpRig(t, false)
	rig.reconcile.clock = pausingClock{Clock: clock.Real()}
	registry := metrics.New()
	countLostEnvelopes[*Reconcile](t, rig.reconcile, registry)
	newerSince, newerUntil := rig.until, rig.until.Add(30*time.Minute)
	const newerRun = catchUpRecordedRun + 1
	rig.github.addRun(newerRun, "completed", newerSince.Add(10*time.Minute))
	read := runPath(ciResultsRunID)
	rig.github.answer(read, http.StatusForbidden)
	older := rig.requestRange(t, rig.since, rig.until, time.Minute)
	newer := rig.requestRange(t, newerSince, newerUntil, 0)

	for pass := 1; pass <= tries; pass++ {
		rig.pass(t)
		if asked := rig.github.count(read); asked != pass {
			t.Fatalf("after %d passes run %d was read %d times, want once a pass", pass, ciResultsRunID, asked)
		}
		if closed, outcome := rig.gap(t, older, ciResultsRunID); pass < tries && closed {
			t.Fatalf("after %d failed reads the gap of run %d closed with the outcome %q, want it open until the %dth", pass, ciResultsRunID, outcome, tries)
		}
		if pass < tries {
			requireNothingGivenUp(t, rig.logs, registry, fmt.Sprintf("control: after %d failed reads", pass))
		}
	}
	if closed, outcome := rig.gap(t, older, ciResultsRunID); !closed || outcome != "failed" {
		t.Fatalf("after %d failed reads the gap of run %d is closed=%t with the outcome %q, want closed as \"failed\"", tries, ciResultsRunID, closed, outcome)
	}
	requireGaveUp(t, rig.logs, registry, catchUpGaveUpRun, deliveryRepo, "failed", ciResultsRunID)
	if state, _ := rig.stateAt(t, older); !state.is(1, 0) {
		t.Fatalf("after its gap closed as failed the older request is %s, want enumerated with 1 gap and 0 open", state)
	}

	next := rig.pass(t)
	if asked := rig.github.count(read); asked != tries {
		t.Fatalf("the pass after the gap closed read run %d again: %d reads in all, want %d", ciResultsRunID, asked, tries)
	}
	if outside := rig.github.listingsOutside(next, newerSince, newerUntil); len(outside) != 0 {
		t.Fatalf("the pass that runs the newer request listed outside its range [%s, %s): %v", newerSince, newerUntil, outside)
	}
	if state, _ := rig.stateAt(t, newer); !state.is(1, 0) {
		t.Fatalf("after the older request finished, the next pass left the newer request %s, want enumerated with 1 gap and 0 open", state)
	}
	if asked := rig.github.count(runPath(newerRun)); asked != 1 {
		t.Fatalf("the newer request read run %d %d times, want once", newerRun, asked)
	}
	if stored, found := rig.readOf(t, newerRun); !found || stored.Outcome != specresults.ReadRecorded {
		t.Fatalf("after the newer request ran the record of run %d's read = %+v, %v; want recorded", newerRun, stored, found)
	}
}

// TestACatchUpListingThatFailsCIResultsCatchUpTriesPassesEndsTheRequest: GitHub answers the older
// catch-up request's listing of ci-results-push.yaml 403 in every pass. Each of the first 5 passes
// must ask for that listing once and leave the request unenumerated until the fifth, which must end
// it: enumerated_at set, gaps unset, open 0 and ended "listing_failed", with run 7001 unread, and
// log one ERROR line "dispatch delivery: CI-results catch-up gave up a request; the runs of its
// range it did not read are not read" naming the repository and catchup_failed "listing_failed",
// and count envoy_dispatch_ci_results_catchup_failed_total{reason="listing_failed"} 1; the passes
// before it log no such line and count nothing. Once GitHub answers the listing, the next pass must
// run the newer request alone: list its range, read run 7003 once and record it. The 5 is written
// here, not taken from CIResultsCatchUpTries.
func TestACatchUpListingThatFailsCIResultsCatchUpTriesPassesEndsTheRequest(t *testing.T) {
	t.Parallel()
	const tries = 5
	rig := newCatchUpRig(t, false)
	rig.reconcile.clock = pausingClock{Clock: clock.Real()}
	registry := metrics.New()
	countLostEnvelopes[*Reconcile](t, rig.reconcile, registry)
	newerSince, newerUntil := rig.until, rig.until.Add(30*time.Minute)
	const newerRun = catchUpRecordedRun + 1
	rig.github.addRun(newerRun, "completed", newerSince.Add(10*time.Minute))
	listing := listingPath(contracts.CIResultsPushPath)
	rig.github.answer(listing, http.StatusForbidden)
	older := rig.requestRange(t, rig.since, rig.until, time.Minute)
	newer := rig.requestRange(t, newerSince, newerUntil, 0)

	for pass := 1; pass <= tries; pass++ {
		rig.pass(t)
		if asked := rig.github.count(listing); asked != pass {
			t.Fatalf("after %d passes the listing of %s was asked %d times, want once a pass", pass, contracts.CIResultsPushPath, asked)
		}
		if state, ended := rig.stateAt(t, older); pass < tries && (state.enumerated || ended != "") {
			t.Fatalf("after %d failed listings the older request is %s, ended %q, want unenumerated until the %dth", pass, state, ended, tries)
		}
		if pass < tries {
			requireNothingGivenUp(t, rig.logs, registry, fmt.Sprintf("control: after %d failed listings", pass))
		}
	}
	if state, ended := rig.stateAt(t, older); !state.enumerated || state.gaps != nil || state.open == nil || *state.open != 0 || ended != "listing_failed" {
		t.Fatalf("after %d failed listings the older request is %s, ended %q; want enumerated, gaps unset, 0 open, ended \"listing_failed\"", tries, state, ended)
	}
	requireGaveUp(t, rig.logs, registry, catchUpGaveUpRequest, deliveryRepo, "listing_failed", 0)
	if read := rig.github.readsOf(0); len(read) != 0 {
		t.Fatalf("the passes whose listing failed read the runs %v, want none", read)
	}

	rig.github.answer(listing, 0)
	next := rig.pass(t)
	if outside := rig.github.listingsOutside(next, newerSince, newerUntil); len(outside) != 0 {
		t.Fatalf("the pass after the older request ended listed outside the newer request's range [%s, %s): %v", newerSince, newerUntil, outside)
	}
	if got, want := rig.github.readsOf(next), []int64{newerRun}; !slices.Equal(got, want) {
		t.Fatalf("the pass after the older request ended read the runs %v, want %v", got, want)
	}
	if state, _ := rig.stateAt(t, newer); !state.is(1, 0) {
		t.Fatalf("the newer request is %s, want enumerated with 1 gap and 0 open", state)
	}
	if stored, found := rig.readOf(t, newerRun); !found || stored.Outcome != specresults.ReadRecorded {
		t.Fatalf("after the newer request ran the record of run %d's read = %+v, %v; want recorded", newerRun, stored, found)
	}
	if stored, found := rig.readOf(t, ciResultsRunID); found {
		t.Fatalf("the ended request's run %d has the read %+v, want none", ciResultsRunID, stored)
	}
}

// TestACatchUpGapGitHubLeftQueuedWithNoJobForADayClosesAsAbandoned: an older catch-up request covers
// a range two to three days back holding run 7005, created 60 hours ago, whose latest attempt GitHub
// still names queued; a newer request covers the range holding run 7001, no read of it stored.
//
// Where the attempt started 60 hours ago and GitHub names no job of it, GitHub has left it queued:
// the first pass must read the run once, list that attempt's jobs once, and close the gap with the
// outcome "abandoned", leaving the older request with no gap open, log one ERROR line "dispatch
// delivery: CI-results catch-up gave up a run; its results are not read" naming run 7005 and
// catchup_failed "abandoned", and count
// envoy_dispatch_ci_results_catchup_failed_total{reason="abandoned"} 1. The next pass must run the
// newer request: list its range alone, read run 7001 once and record it, and not read run 7005
// again.
//
// Where the attempt started 60 hours ago but GitHub names a job of it, or it is a rerun that started
// an hour ago with no job yet, the run may still run: after two passes its gap is still open with no
// outcome, the newer request is not enumerated, and no pass logs that line or counts anything.
func TestACatchUpGapGitHubLeftQueuedWithNoJobForADayClosesAsAbandoned(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		attempt    int
		startedAgo time.Duration
		jobless    bool
		abandoned  bool
	}{
		{name: "queued 60 hours with no job", attempt: 1, startedAgo: 60 * time.Hour, jobless: true, abandoned: true},
		{name: "queued 60 hours with a job", attempt: 1, startedAgo: 60 * time.Hour},
		{name: "a rerun queued an hour with no job", attempt: 2, startedAgo: time.Hour, jobless: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCatchUpRig(t, false)
			rig.reconcile.clock = pausingClock{Clock: clock.Real()}
			registry := metrics.New()
			countLostEnvelopes[*Reconcile](t, rig.reconcile, registry)
			now := time.Now().UTC().Truncate(time.Second)
			const queuedRun = catchUpRecordedRun + 3
			rig.github.addRun(queuedRun, "queued", now.Add(-60*time.Hour))
			rig.github.queue(queuedRun, row.attempt, now.Add(-row.startedAgo))
			if row.jobless {
				rig.github.withoutJobs(queuedRun)
			}
			older := rig.requestRange(t, now.Add(-72*time.Hour), now.Add(-48*time.Hour), time.Minute)
			newer := rig.requestRange(t, rig.since, rig.until, 0)

			rig.pass(t)
			closed, outcome := rig.gap(t, older, queuedRun)
			if !row.abandoned {
				if closed || outcome != "" {
					t.Fatalf("after one pass the gap of run %d is closed=%t with the outcome %q, want it open: the run may still run", queuedRun, closed, outcome)
				}
				rig.pass(t)
				if closed, outcome := rig.gap(t, older, queuedRun); closed || outcome != "" {
					t.Fatalf("after two passes the gap of run %d is closed=%t with the outcome %q, want it open", queuedRun, closed, outcome)
				}
				if state, _ := rig.stateAt(t, newer); state.enumerated {
					t.Fatalf("while the older request's gap is open the newer request is %s, want it unenumerated", state)
				}
				requireNothingGivenUp(t, rig.logs, registry, "control: after two passes over a run that may still run")
				return
			}
			if !closed || outcome != "abandoned" {
				t.Fatalf("after one pass the gap of run %d, queued 60 hours with no job, is closed=%t with the outcome %q, want closed as \"abandoned\"", queuedRun, closed, outcome)
			}
			requireGaveUp(t, rig.logs, registry, catchUpGaveUpRun, deliveryRepo, "abandoned", queuedRun)
			if asked := rig.github.count(runPath(queuedRun)); asked != 1 {
				t.Fatalf("the pass read run %d %d times, want once", queuedRun, asked)
			}
			if asked := rig.github.count(jobsPath(queuedRun, row.attempt)); asked != 1 {
				t.Fatalf("the pass listed the jobs of attempt %d of run %d %d times, want once", row.attempt, queuedRun, asked)
			}
			if state, _ := rig.stateAt(t, older); !state.is(1, 0) {
				t.Fatalf("after its gap closed as abandoned the older request is %s, want enumerated with 1 gap and 0 open", state)
			}

			next := rig.pass(t)
			if outside := rig.github.listingsOutside(next, rig.since, rig.until); len(outside) != 0 {
				t.Fatalf("the pass that runs the newer request listed outside its range [%s, %s): %v", rig.since, rig.until, outside)
			}
			if got, want := rig.github.readsOf(next), []int64{ciResultsRunID}; !slices.Equal(got, want) {
				t.Fatalf("the pass after the older request finished read the runs %v, want %v", got, want)
			}
			if state, _ := rig.stateAt(t, newer); !state.is(1, 0) {
				t.Fatalf("after the older request finished, the next pass left the newer request %s, want enumerated with 1 gap and 0 open", state)
			}
			rig.recorded(t, "after the newer request ran")
		})
	}
}

func (rig *catchUpRig) listingFailures(t *testing.T) int {
	t.Helper()
	var failures int
	if err := rig.pool.QueryRow(t.Context(), `select listing_failures from ci_results_catchups where repo = $1`, deliveryRepo).Scan(&failures); err != nil {
		t.Fatalf("read the listing failures of the CI-results catch-up request of %s: %v", deliveryRepo, err)
	}
	return failures
}

// TestACatchUpPassSendsGitHubAtMost60RequestsWhateverItsReadsCost: the spec files at the runs'
// commit are 101 files, so one read of a gap is more than 100 requests (the run, the tree, a read
// of each file, the jobs, the artifacts, the zip and the workflow file), and the range holds 3
// completed runs no read is stored of. Each of three delivery reconcile passes must send GitHub at
// most 60 requests, every request counted (the installation lookup and the token mint included),
// however many reads its gaps need. The 60 is written here, not taken from the constant.
func TestACatchUpPassSendsGitHubAtMost60RequestsWhateverItsReadsCost(t *testing.T) {
	t.Parallel()
	const most = 60
	rig := newCatchUpRig(t, false)
	rig.reconcile.clock = pausingClock{Clock: clock.Real()}
	rig.github.addSpecFiles(100)
	for k := range 2 {
		rig.github.addRun(int64(catchUpRecordedRun+1+k), "completed", rig.since.Add(time.Duration(40+k)*time.Minute))
	}
	rig.request(t)
	for pass := 1; pass <= 3; pass++ {
		from := rig.pass(t)
		if sent := len(rig.github.since(from)); sent > most {
			t.Fatalf("pass %d sent GitHub %d requests, want at most %d; its listings and reads of runs: %v", pass, sent, most, rig.github.runRequests(from))
		}
	}
	if state := rig.state(t); !state.enumerated {
		t.Fatalf("after three passes the catch-up request is %s, want enumerated: its listing is two requests", state)
	}
}

// TestACatchUpReadLongerThanAPassesRequestsGoesOnFromWhereItStopped: the spec files at the runs'
// commit are 101 files, so the read of run 7001, the range's one gap, is more than 100 requests
// (the run, the tree, a read of each file, the workflow file, the jobs, the artifacts and the zip),
// more than the 60 one delivery reconcile pass may send. Each pass must send GitHub at most 60
// requests; a pass whose bound cuts the read short must count no failed read of the gap, and the
// next pass must go on with the read from where it stopped, so GitHub is asked for each spec file
// once in all, and within 4 passes the run's results are recorded and its gap closes "recorded".
// The 60 is written here, not taken from the constant.
//
// Fails where a read cut short by the pass's bound begins again from the run in the next pass: no
// pass can finish it, each pass reads the same first files again, and the gap counts a failed read
// in each pass the read begins.
func TestACatchUpReadLongerThanAPassesRequestsGoesOnFromWhereItStopped(t *testing.T) {
	t.Parallel()
	const (
		most   = 60
		passes = 4
	)
	rig := newCatchUpRig(t, false)
	rig.reconcile.clock = pausingClock{Clock: clock.Real()}
	rig.github.addSpecFiles(100)
	requested := rig.requestRange(t, rig.since, rig.until, 0)
	for pass := 1; pass <= passes; pass++ {
		from := rig.pass(t)
		if sent := len(rig.github.since(from)); sent > most {
			t.Fatalf("pass %d sent GitHub %d requests, want at most %d; its listings and reads of runs: %v", pass, sent, most, rig.github.runRequests(from))
		}
		if closed, _ := rig.gap(t, requested, ciResultsRunID); closed {
			break
		}
	}
	if stored, found := rig.readOf(t, ciResultsRunID); !found || stored.Outcome != specresults.ReadRecorded {
		t.Errorf("after %d passes the record of run %d's read = %+v, %v; want recorded: each pass must go on with the read from where the last stopped", passes, ciResultsRunID, stored, found)
	}
	if closed, outcome := rig.gap(t, requested, ciResultsRunID); !closed || outcome != specresults.ReadRecorded {
		t.Errorf("after %d passes the gap of run %d is closed=%t with the outcome %q, want closed as %q", passes, ciResultsRunID, closed, outcome, specresults.ReadRecorded)
	}
	reads := map[string]int{}
	for _, request := range rig.github.since(0) {
		if strings.HasPrefix(request.path, ciEventsRepoPath+"/git/blobs/") {
			reads[request.path]++
		}
	}
	if len(reads) == 0 {
		t.Errorf("GitHub was asked for no spec file in %d passes, want each of the 101 once", passes)
	}
	var again []string
	for path, n := range reads {
		if n > 1 {
			again = append(again, fmt.Sprintf("%s %d times", strings.TrimPrefix(path, ciEventsRepoPath+"/git/blobs/"), n))
		}
	}
	slices.Sort(again)
	if len(again) != 0 {
		t.Errorf("the passes asked GitHub for %d of %d spec files more than once (%s ...), want each once: a pass goes on from where the last stopped",
			len(again), len(reads), again[0])
	}
	var failures int
	if err := rig.pool.QueryRow(t.Context(), `select failures from ci_results_catchup_gaps where repo = $1 and requested_at = $2 and run_id = $3`,
		deliveryRepo, requested, ciResultsRunID).Scan(&failures); err != nil {
		t.Fatalf("read the failed reads of the gap of run %d: %v", ciResultsRunID, err)
	}
	if failures != 0 {
		t.Errorf("the gap of run %d counts %d failed reads, want 0: a read the pass's bound cut short goes on and has not failed", ciResultsRunID, failures)
	}
}

func (rig *catchUpRig) restart(t *testing.T) {
	t.Helper()
	client := newAppClient(t, githubtest.Spec{Record: rig.github.record, Handle: rig.github.serve})
	restarted := NewReconcile(rig.pool, client, events.NewBroker(), NewAttributor())
	restarted.log, restarted.clock = rig.reconcile.log, rig.reconcile.clock
	rig.reconcile = restarted
}

// TestACatchUpReadGoesOnAcrossProcessRestarts: the spec files at the runs' commit are 124 files, so
// the read of run 7001, the range's one gap, is 130 requests (the run, the spec directory, a read of
// each file, the jobs, the artifacts, the zip and the workflow file), more than the 60 one delivery
// reconcile pass may send. The process restarts before each pass after the first: a new Reconcile
// with a new GitHub client on the same database, so nothing the last process held in memory is
// left. Each pass must send GitHub at most 60 requests, the installation lookup and the token of
// each new client among them; within 3 passes the run's results must be recorded and its gap
// closed "recorded", and GitHub must be asked for each spec file and the workflow file once in all.
// The 60 and the 3 are written here, not taken from the constants.
//
// Fails where the answers of a read the pass's bound cut short live only in the process's memory:
// each new process asks GitHub for the same first files again, and no pass gets further than the
// last.
func TestACatchUpReadGoesOnAcrossProcessRestarts(t *testing.T) {
	t.Parallel()
	const (
		most   = 60
		passes = 3
	)
	rig := newCatchUpRig(t, false)
	rig.reconcile.clock = pausingClock{Clock: clock.Real()}
	rig.github.addSpecFiles(123)
	requested := rig.requestRange(t, rig.since, rig.until, 0)
	for pass := 1; pass <= passes; pass++ {
		if pass > 1 {
			rig.restart(t)
		}
		from := rig.pass(t)
		if sent := len(rig.github.since(from)); sent > most {
			t.Fatalf("pass %d sent GitHub %d requests, want at most %d; its listings and reads of runs: %v", pass, sent, most, rig.github.runRequests(from))
		}
		if closed, _ := rig.gap(t, requested, ciResultsRunID); closed {
			break
		}
	}
	if stored, found := rig.readOf(t, ciResultsRunID); !found || stored.Outcome != specresults.ReadRecorded {
		t.Errorf("after %d passes, each in a new process, the record of run %d's read = %+v, %v; want recorded: each process must go on with the read from where the last stopped", passes, ciResultsRunID, stored, found)
	}
	if closed, outcome := rig.gap(t, requested, ciResultsRunID); !closed || outcome != specresults.ReadRecorded {
		t.Errorf("after %d passes the gap of run %d is closed=%t with the outcome %q, want closed as %q", passes, ciResultsRunID, closed, outcome, specresults.ReadRecorded)
	}
	reads := map[string]int{}
	for _, request := range rig.github.since(0) {
		if strings.HasPrefix(request.path, ciEventsRepoPath+"/git/blobs/") || strings.HasPrefix(request.path, ciEventsRepoPath+"/contents/") {
			reads[request.path]++
		}
	}
	if len(reads) == 0 {
		t.Errorf("GitHub was asked for no spec file in %d passes, want each of the 124 once", passes)
	}
	var again []string
	for path, n := range reads {
		if n > 1 {
			again = append(again, fmt.Sprintf("%s %d times", strings.TrimPrefix(path, ciEventsRepoPath+"/"), n))
		}
	}
	slices.Sort(again)
	if len(again) != 0 {
		t.Errorf("the passes asked GitHub for %d of %d files more than once (%s ...), want each once: a new process goes on from where the last stopped",
			len(again), len(reads), again[0])
	}
}

// TestACatchUpReadStuckForFivePassesClosesFailedWithAnErrorAndACount: a catch-up request's one
// gap is run 7001, and GitHub holds each read of the run 6 seconds before it answers 503. With the
// delivery reconcile ticking every 5 seconds (TickEvery), each pass's catch-up ends 1 second after
// it starts, so its read of the gap, the first of the pass's requests, makes no progress: it keeps
// no answer. The fifth such pass in a row must close the gap as "failed", log one ERROR line
// "dispatch delivery: CI-results catch-up gave up a run; its results are not read" naming the
// repository, the run and catchup_failed "failed", and count
// envoy_dispatch_ci_results_catchup_failed_total{reason="failed"} 1; the pass after it must not
// read the run, log the line or count it again. Controls: after each of the first four passes the
// gap is open, with no such line and nothing counted. The 5 is written here, not taken from
// CIResultsCatchUpTries.
//
// Fails where a catch-up that gives a run up says so only at WARN and counts nothing: no operator
// alarm sees the run, whose results are never recorded.
func TestACatchUpReadStuckForFivePassesClosesFailedWithAnErrorAndACount(t *testing.T) {
	t.Parallel()
	const tries = 5
	rig := newCatchUpRig(t, false)
	rig.reconcile.clock = pausingClock{Clock: clock.Real()}
	rig.reconcile.TickEvery(5 * time.Second)
	registry := metrics.New()
	countLostEnvelopes[*Reconcile](t, rig.reconcile, registry)
	rig.github.hold(runPath(ciResultsRunID), 6*time.Second)
	requested := rig.requestListed(t, ciResultsRunID)
	for pass := 1; pass < tries; pass++ {
		rig.pass(t)
		if closed, outcome := rig.gap(t, requested, ciResultsRunID); closed {
			t.Fatalf("after %d passes with no progress the gap of run %d closed with the outcome %q, want it open until the %dth", pass, ciResultsRunID, outcome, tries)
		}
		requireNothingGivenUp(t, rig.logs, registry, fmt.Sprintf("control: after %d passes with no progress", pass))
	}
	rig.pass(t)
	if closed, outcome := rig.gap(t, requested, ciResultsRunID); !closed || outcome != "failed" {
		t.Fatalf("after %d passes with no progress the gap of run %d is closed=%t with the outcome %q, want closed as \"failed\"", tries, ciResultsRunID, closed, outcome)
	}
	requireGaveUp(t, rig.logs, registry, catchUpGaveUpRun, deliveryRepo, "failed", ciResultsRunID)
	asked := rig.github.count(runPath(ciResultsRunID))
	rig.pass(t)
	if again := rig.github.count(runPath(ciResultsRunID)); again != asked {
		t.Errorf("the pass after the gap closed asked GitHub for run %d %d more times, want none", ciResultsRunID, again-asked)
	}
	requireGaveUp(t, rig.logs, registry, catchUpGaveUpRun, deliveryRepo, "failed", ciResultsRunID)
}

func oweCIResultsRun(t *testing.T, pool *store.Pool, run int64, started, received time.Time, due time.Duration) {
	t.Helper()
	at := started.UTC().Format(time.RFC3339)
	payload, err := json.Marshal(map[string]string{
		"kind": "workflow", "action": "completed", "repo": deliveryRepo, "path": contracts.CIResultsPath, "event": "schedule",
		"head_branch": "main", "status": "completed", "conclusion": "success", "head_sha": ciResultsHead,
		"run_id": strconv.FormatInt(run, 10), "run_attempt": "1", "run_started_at": at, "updated_at": at,
	})
	if err != nil {
		t.Fatalf("encode the envelope of run %d: %v", run, err)
	}
	guid := fmt.Sprintf("owed-run-%d", run)
	if _, err := saveOwedEnvelope(t.Context(), pool, guid, ciResultsSubject(contracts.CIResultsPath, "completed"), string(payload),
		"GitHub answered 502", received); err != nil {
		t.Fatalf("owe the CI-results envelope of run %d: %v", run, err)
	}
	if _, err := pool.Exec(t.Context(), `
		update delivery_owed_envelopes set owed_since = $2, next_attempt_at = now() - make_interval(secs => $3) where delivery_guid = $1`,
		guid, received, due.Seconds()); err != nil {
		t.Fatalf("date the owed envelope of run %d: %v", run, err)
	}
}

// TestCIResultsDebtNearItsReportsRetentionRaisesAnAlert: GitHub keeps the report of a CI-results
// run 7 days from the run, not from when Dispatch heard of it, so a run whose read Dispatch still
// owes 6½ days after it started has half a day left to be read, however late its envelope came,
// and an operator must hear of it while it can still be. GitHub answers each read of run 7001 502,
// so the debt stays owed through two delivery reconcile passes, and the second pass must log one
// ERROR line "dispatch delivery: CI-results runs still owed are near or past their reports'
// retention; they are read first" counting it, for each kind of debt:
//   - an owed completed CI-results envelope of run 7001, whose payload names the run started 6½
//     days ago, received an hour ago (a late redelivery): owed 1;
//   - an open gap of a catch-up request whose range holds run 7001, started 6½ days ago: gaps 1.
//
// Controls, where neither pass may log the line: an owed envelope received 6½ days ago whose
// payload names a run started an hour ago, and a gap of a run started an hour ago.
//
// Fails where an owed envelope is aged by when Dispatch received it (received_at): the late
// envelope of the old run raises nothing before its report expires, and the old envelope of the
// young run raises a false alert.
func TestCIResultsDebtNearItsReportsRetentionRaisesAnAlert(t *testing.T) {
	t.Parallel()
	const alert = "dispatch delivery: CI-results runs still owed are near or past their reports' retention; they are read first"
	for _, row := range []struct {
		name              string
		started, received time.Duration
		owed, alerted     bool
	}{
		{name: "an owed envelope of a run started 6½ days ago, received an hour ago", started: 156 * time.Hour, received: time.Hour, owed: true, alerted: true},
		{name: "a catch-up gap of a run started 6½ days ago", started: 156 * time.Hour, alerted: true},
		{name: "control: an owed envelope received 6½ days ago of a run started an hour ago", started: time.Hour, received: 156 * time.Hour, owed: true},
		{name: "control: a catch-up gap of a run started an hour ago", started: time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCatchUpRig(t, false)
			rig.reconcile.clock = pausingClock{Clock: clock.Real()}
			now := time.Now().UTC().Truncate(time.Second)
			started := now.Add(-row.started)
			rig.github.addRun(ciResultsRunID, "completed", started)
			rig.github.answer(runPath(ciResultsRunID), http.StatusBadGateway)
			if row.owed {
				oweCIResultsRun(t, rig.pool, ciResultsRunID, started, now.Add(-row.received), 0)
			} else {
				rig.requestRange(t, started.Add(-30*time.Minute), started.Add(30*time.Minute), 0)
			}
			alerts := func() []map[string]any {
				var lines []map[string]any
				for _, record := range loggedRecords(rig.logs) {
					if record["msg"] == alert {
						lines = append(lines, record)
					}
				}
				return lines
			}
			rig.pass(t)
			first := len(alerts())
			rig.pass(t)
			lines := alerts()[first:]
			if !row.alerted {
				if all := alerts(); len(all) != 0 {
					t.Errorf("two passes logged %v for debt of a run started an hour ago, want no line %q", all, alert)
				}
				return
			}
			if len(lines) != 1 {
				t.Fatalf("the second pass logged %d lines %q for debt of a run started 6½ days ago, want one:\n%s", len(lines), alert, rig.logs.String())
			}
			owed, gaps := float64(0), float64(1)
			if row.owed {
				owed, gaps = 1, 0
			}
			if line := lines[0]; line["level"] != "ERROR" || line["owed"] != owed || line["gaps"] != gaps {
				t.Errorf("the line = %v, want ERROR counting %v owed envelopes and %v gaps", line, owed, gaps)
			}
		})
	}
}

// TestCIResultsDebtNearItsReportsRetentionIsReadFirst: GitHub keeps the report of a CI-results run
// 7 days, and the catch-up reads at most 2 runs a pass. Run 6990 of ci-results.yaml started 6½
// days ago and no read of it is stored, so its report expires within half a day; runs 7001, 7003
// and 7004 started hours ago and their reports have days left. The read of run 6990 must come
// before the reads of the others:
//   - across requests: an older catch-up request covers the young runs, and a newer request, made a
//     minute after it, covers run 6990. The first delivery reconcile pass must read run 6990 first
//     and record its results, though the older request was made first.
//   - within a request: one request covers the four runs, and in the first pass GitHub answers the
//     read of run 6990 502, so its gap was tried and the gaps of runs 7003 and 7004 were not. With
//     GitHub answering, the second pass must read run 6990 first and record its results.
//   - owed envelopes: Dispatch owes the completed CI-results envelopes of run 7003, due 10 minutes
//     ago, and of run 6990, due a minute ago, each received a minute after its run started. The
//     first pass's replay of owed envelopes must read run 6990 first and record its results, though
//     the envelope of run 7003 fell due first.
//   - owed envelopes received late: the same, but both envelopes were received a minute ago (a
//     late redelivery), so run 6990's age shows only in its envelope's payload (run_started_at).
//
// Fails where the catch-up takes requests by their request time alone or a request's gaps never
// tried first, or the replay takes owed envelopes by when they fell due alone, or ages them by when
// Dispatch received them (received_at), so the run whose report expires soonest waits behind runs
// whose reports have days left.
func TestCIResultsDebtNearItsReportsRetentionIsReadFirst(t *testing.T) {
	t.Parallel()
	const atRisk = int64(6990)
	for _, row := range []struct {
		name                 string
		within, owed, recent bool
	}{
		{name: "across requests"},
		{name: "within a request", within: true},
		{name: "owed envelopes", owed: true},
		{name: "owed envelopes received late", owed: true, recent: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCatchUpRig(t, false)
			rig.reconcile.clock = pausingClock{Clock: clock.Real()}
			started := time.Now().UTC().Truncate(time.Second).Add(-156 * time.Hour)
			rig.github.addRun(atRisk, "completed", started)
			for k := range 2 {
				rig.github.addRun(int64(catchUpRecordedRun+1+k), "completed", rig.since.Add(time.Duration(40+k)*time.Minute))
			}
			pass := 1
			switch {
			case row.within:
				rig.requestRange(t, started.Add(-30*time.Minute), rig.until, 0)
				rig.github.answer(runPath(atRisk), http.StatusBadGateway)
				rig.pass(t)
				if asked := rig.github.count(runPath(atRisk)); asked == 0 {
					t.Fatalf("control: the first pass did not try run %d, whose read GitHub answers 502: %v", atRisk, rig.github.runRequests(0))
				}
				rig.github.answer(runPath(atRisk), 0)
				pass = 2
			case row.owed:
				for _, owed := range []struct {
					run     int64
					started time.Time
					due     time.Duration
				}{
					{run: catchUpRecordedRun + 1, started: rig.since.Add(40 * time.Minute), due: 10 * time.Minute},
					{run: atRisk, started: started, due: time.Minute},
				} {
					received := owed.started.Add(time.Minute)
					if row.recent {
						received = time.Now().Add(-time.Minute)
					}
					oweCIResultsRun(t, rig.pool, owed.run, owed.started, received, owed.due)
				}
			default:
				rig.requestRange(t, rig.since, rig.until, time.Minute)
				rig.requestRange(t, started.Add(-30*time.Minute), started.Add(30*time.Minute), 0)
			}
			from := rig.pass(t)
			if read := rig.github.readsOf(from); len(read) == 0 || read[0] != atRisk {
				t.Errorf("pass %d read the runs %v, want run %d first: it started 6½ days ago and its report expires within half a day", pass, read, atRisk)
			}
			if stored, found, err := specresults.ReadOf(t.Context(), rig.pool, specresults.RunKey{Repository: deliveryRepo, RunID: atRisk, Attempt: 1}); err != nil || !found || stored.Outcome != specresults.ReadRecorded {
				t.Errorf("after pass %d the record of run %d's read = %+v, %t, %v; want recorded", pass, atRisk, stored, found, err)
			}
		})
	}
}

// TestACatchUpListingLongerThanAPassesRequestsGoesOnInTheNextPass: the requested range holds 7,000
// more completed runs of ci-results.yaml, each with a read stored, so listing the range takes more
// than 70 pages of 100 runs; run 7001 is the range's one run no read is stored of. Each delivery
// reconcile pass must send GitHub at most 60 requests. A pass that stops the listing short leaves
// the request unenumerated and counts no failed listing (listing_failures 0); the next pass goes
// on with the listing, so within 5 passes the request is enumerated with run 7001 its one gap, and
// the run is read and recorded.
func TestACatchUpListingLongerThanAPassesRequestsGoesOnInTheNextPass(t *testing.T) {
	t.Parallel()
	const (
		most  = 60
		more  = 7000
		first = 100000
	)
	rig := newCatchUpRig(t, false)
	rig.reconcile.clock = pausingClock{Clock: clock.Real()}
	for k := range more {
		rig.github.addRun(int64(first+k), "completed", rig.since.Add(time.Duration(k+1)*time.Second))
	}
	if _, err := rig.pool.Exec(t.Context(), `
		insert into spec_check_run_reads (repository, run_id, attempt, project_key, workflow_path, event, head_sha, outcome, reason_code, reason, results)
		select $1, id, 1, $2, $3, 'schedule', $4, $5, 'RUN_NOT_THE_PAIRS', 'an earlier read refused it', 0
		from generate_series($6::bigint, $7::bigint) as id`,
		deliveryRepo, ciResultsProject, contracts.CIResultsPath, ciResultsHead, specresults.ReadRefused, first, first+more-1); err != nil {
		t.Fatalf("record the reads of runs %d to %d: %v", first, first+more-1, err)
	}
	rig.request(t)
	for pass := 1; pass <= 5; pass++ {
		from := rig.pass(t)
		if sent := len(rig.github.since(from)); sent > most {
			t.Fatalf("pass %d sent GitHub %d requests, want at most %d", pass, sent, most)
		}
		if failures := rig.listingFailures(t); failures != 0 {
			t.Fatalf("after pass %d the request counts %d failed listings, want 0: a listing a pass stops short has not failed", pass, failures)
		}
	}
	if state := rig.state(t); !state.is(1, 0) {
		t.Fatalf("after five passes the catch-up request is %s, want enumerated with 1 gap and 0 open", state)
	}
	rig.recorded(t, "after five passes")
}

// TestACatchUpStepEndsAFifthOfTheTickIntervalAfterItStarts: GitHub holds each request for the
// listing of ci-results-push.yaml 6 seconds and then answers 503. With the delivery reconcile
// ticking every 5 seconds (TickEvery), the catch-up step must end a fifth of that, 1 second, after
// it starts, so the pass returns within 3 seconds; the listing it cut short leaves the request
// unenumerated and counts no failed listing. Without a deadline the pass waits out each of the 3
// tries of the page, 6 seconds each.
func TestACatchUpStepEndsAFifthOfTheTickIntervalAfterItStarts(t *testing.T) {
	t.Parallel()
	rig := newCatchUpRig(t, false)
	rig.reconcile.TickEvery(5 * time.Second)
	rig.github.hold(listingPath(contracts.CIResultsPushPath), 6*time.Second)
	rig.request(t)
	began := time.Now()
	rig.pass(t)
	if took := time.Since(began); took >= 3*time.Second {
		t.Fatalf("a pass whose catch-up listing GitHub held 6 seconds a request took %s, want under 3 seconds: the step ends 1 second, a fifth of the 5-second tick, after it starts", took)
	}
	if state := rig.state(t); state.enumerated {
		t.Fatalf("after the step's deadline cut its listing short the request is %s, want unenumerated", state)
	}
	if failures := rig.listingFailures(t); failures != 0 {
		t.Fatalf("the listing the deadline cut short counts %d failed listings, want 0", failures)
	}
}

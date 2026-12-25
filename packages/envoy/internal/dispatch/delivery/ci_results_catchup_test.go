package delivery

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

const catchUpRecordedRun = ciResultsRunID + 1

type catchUpRig struct {
	pool         *store.Pool
	github       *ciEventsGitHub
	reconcile    *Reconcile
	logs         *logtest.Buffer
	since, until time.Time
}

func newCatchUpRig(t *testing.T, configured bool) *catchUpRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	seedProjectRepository(t, ctx, pool, ciResultsProject, "CI results", deliveryRepo)
	if configured {
		seedDeliverySettings(t, ctx, pool)
	}
	github := newCIEventsGitHub(t)
	logs := &logtest.Buffer{}
	reconcile := NewReconcile(pool, github.client, events.NewBroker(), NewAttributor())
	reconcile.log = slog.New(slog.NewJSONHandler(logs, nil))
	until := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	rig := &catchUpRig{pool: pool, github: github, reconcile: reconcile, logs: logs, since: until.Add(-2 * time.Hour), until: until}
	github.addRun(ciResultsRunID, "completed", rig.since.Add(30*time.Minute))
	github.addRun(catchUpRecordedRun, "completed", rig.since.Add(time.Hour))
	if _, err := specresults.RefuseRead(ctx, pool, specresults.RunRead{
		RunKey: specresults.RunKey{Repository: deliveryRepo, RunID: catchUpRecordedRun, Attempt: 1}, Project: ciResultsProject,
		WorkflowPath: contracts.CIResultsPath, Event: "schedule", HeadSHA: ciResultsHead,
	}, "RUN_NOT_THE_PAIRS", "an earlier read refused it"); err != nil {
		t.Fatalf("record the read of run %d: %v", catchUpRecordedRun, err)
	}
	return rig
}

func (rig *catchUpRig) request(t *testing.T) {
	t.Helper()
	if _, err := rig.pool.Exec(t.Context(), `insert into ci_results_catchups (repo, since, until) values ($1, $2, $3)`,
		deliveryRepo, rig.since, rig.until); err != nil {
		t.Fatalf("request a CI-results catch-up of %s from %s to %s: %v", deliveryRepo, rig.since, rig.until, err)
	}
}

func (rig *catchUpRig) pass(t *testing.T) (sent int) {
	t.Helper()
	sent = rig.github.sent()
	rig.reconcile.runOnce(t.Context())
	return sent
}

type catchUpState struct {
	enumerated bool
	gaps, open *int
}

func (s catchUpState) String() string {
	shown := func(n *int) string {
		if n == nil {
			return "null"
		}
		return fmt.Sprint(*n)
	}
	return fmt.Sprintf("enumerated %t, gaps %s, open %s", s.enumerated, shown(s.gaps), shown(s.open))
}

func (s catchUpState) is(gaps, open int) bool {
	return s.enumerated && s.gaps != nil && *s.gaps == gaps && s.open != nil && *s.open == open
}

func (rig *catchUpRig) state(t *testing.T) catchUpState {
	t.Helper()
	var state catchUpState
	if err := rig.pool.QueryRow(t.Context(), `
		select enumerated_at is not null, gaps, open from ci_results_catchups where repo = $1`, deliveryRepo).Scan(&state.enumerated, &state.gaps, &state.open); err != nil {
		t.Fatalf("read the CI-results catch-up request of %s: %v", deliveryRepo, err)
	}
	return state
}

func (rig *catchUpRig) recorded(t *testing.T, when string) {
	t.Helper()
	if stored, found := storedReadOf(t, rig.pool, deliveryRepo); !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 2 {
		t.Fatalf("%s the record of run %d's read = %+v, %v; want recorded with 2 results", when, ciResultsRunID, stored, found)
	}
}

func (rig *catchUpRig) unread(t *testing.T, when string) {
	t.Helper()
	if stored, found := storedReadOf(t, rig.pool, deliveryRepo); found {
		t.Fatalf("%s the record of run %d's read = %+v, want none", when, ciResultsRunID, stored)
	}
}

func enumerationRequests() []string {
	want := []string{"list " + contracts.CIResultsPushPath, "list " + contracts.CIResultsPath, fmt.Sprintf("read run %d", ciResultsRunID)}
	slices.Sort(want)
	return want
}

// TestACIResultsCatchUpReadsOnlyTheRunWithNoStoredReadOnce: an operator requests a catch-up of
// acme/widgets over a range that holds two completed runs of ci-results.yaml: run 7001, whose
// workflow_run event never reached Dispatch, so no read of it is stored, and run 7002, whose read is
// recorded. With delivery configured or not, the first delivery reconcile pass must list each
// CI-results workflow's runs in the range once, read run 7001 once and record its results, send
// GitHub no request about run 7002, mark the request enumerated with one gap and none open, and log
// one INFO line naming the repository and those counts. The next pass must send GitHub no request for
// CI results.
func TestACIResultsCatchUpReadsOnlyTheRunWithNoStoredReadOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		configured bool
	}{
		{name: "delivery configured", configured: true},
		{name: "delivery not configured"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCatchUpRig(t, row.configured)
			rig.request(t)
			first := rig.pass(t)
			if state := rig.state(t); !state.is(1, 0) {
				t.Fatalf("after the first pass the catch-up request is %s, want enumerated with 1 gap and 0 open", state)
			}
			if got, want := rig.github.runRequests(first), enumerationRequests(); !slices.Equal(got, want) {
				t.Fatalf("the first pass asked GitHub for %v, want %v: one listing of the range for each CI-results workflow and one read of the run no read is stored of", got, want)
			}
			if asked := rig.github.askedAbout(first, catchUpRecordedRun); len(asked) != 0 {
				t.Fatalf("the first pass asked GitHub about run %d, whose read is recorded: %v", catchUpRecordedRun, asked)
			}
			if outside := rig.github.listingsOutside(first, rig.since, rig.until); len(outside) != 0 {
				t.Fatalf("the first pass listed runs outside the requested range [%s, %s): %v", rig.since, rig.until, outside)
			}
			rig.recorded(t, "after the first pass")
			logged := 0
			for _, record := range loggedRecords(rig.logs) {
				if record["msg"] == "dispatch delivery: CI-results catch-up" {
					logged++
					if record["level"] != "INFO" || record["repo"] != deliveryRepo || record["enumerated"] != true ||
						record["gaps"] != float64(1) || record["open"] != float64(0) || record["reads"] != float64(1) {
						t.Errorf("the catch-up line = %v, want INFO naming %s, enumerated, 1 gap, 0 open and 1 read", record, deliveryRepo)
					}
				}
			}
			if logged != 1 {
				t.Errorf("the first pass logged %d \"dispatch delivery: CI-results catch-up\" lines, want 1:\n%s", logged, rig.logs.String())
			}

			second := rig.pass(t)
			if asked := rig.github.ciResultsRequests(second); len(asked) != 0 {
				t.Fatalf("the pass after the catch-up finished asked GitHub for CI results: %v", asked)
			}
			if state := rig.state(t); !state.is(1, 0) {
				t.Fatalf("after the second pass the catch-up request is %s, want enumerated with 1 gap and 0 open", state)
			}
		})
	}
}

// TestAFailedCatchUpListingLeavesTheRequestUnenumerated: GitHub answers the catch-up's listing of
// the runs of ci-results-push.yaml 500. The pass must ask for that listing once, leave the request
// unenumerated (enumerated_at, gaps and open unset) and read no run. Once GitHub answers the listing,
// the next pass must list each CI-results workflow's runs in the range once, read run 7001 once,
// record its results, and mark the request enumerated with one gap and none open.
func TestAFailedCatchUpListingLeavesTheRequestUnenumerated(t *testing.T) {
	t.Parallel()
	rig := newCatchUpRig(t, true)
	listing := listingPath(contracts.CIResultsPushPath)
	rig.github.answer(listing, http.StatusInternalServerError)
	rig.request(t)
	first := rig.pass(t)
	if asked := rig.github.count(listing); asked != 1 {
		t.Fatalf("the pass asked GitHub for the listing of %s %d times, want once", contracts.CIResultsPushPath, asked)
	}
	if state := rig.state(t); state.enumerated || state.gaps != nil || state.open != nil {
		t.Fatalf("after a failed listing the catch-up request is %s, want unenumerated with gaps and open unset", state)
	}
	for _, named := range rig.github.runRequests(first) {
		if strings.HasPrefix(named, "read run ") {
			t.Fatalf("the pass whose listing failed asked GitHub for %v, want no read of a run", rig.github.runRequests(first))
		}
	}
	rig.unread(t, "after the failed listing")

	rig.github.answer(listing, 0)
	second := rig.pass(t)
	if got, want := rig.github.runRequests(second), enumerationRequests(); !slices.Equal(got, want) {
		t.Fatalf("the pass after GitHub answered the listing asked GitHub for %v, want %v", got, want)
	}
	if state := rig.state(t); !state.is(1, 0) {
		t.Fatalf("after the listing succeeded the catch-up request is %s, want enumerated with 1 gap and 0 open", state)
	}
	rig.recorded(t, "after the listing succeeded")
}

// TestAFailedCatchUpGapReadKeepsTheGapForTheNextPass: GitHub answers the read of run 7001, the one
// gap of the range, 500. The first pass must list each CI-results workflow's runs in the range once,
// read run 7001 once, record nothing, and mark the request enumerated with one gap still open. Once
// GitHub answers, the next pass must read run 7001 once more without listing the range again, record
// its results and close the gap; the pass after it must send GitHub no request for CI results.
func TestAFailedCatchUpGapReadKeepsTheGapForTheNextPass(t *testing.T) {
	t.Parallel()
	rig := newCatchUpRig(t, true)
	read := runPath(ciResultsRunID)
	rig.github.answer(read, http.StatusInternalServerError)
	rig.request(t)
	first := rig.pass(t)
	if got, want := rig.github.runRequests(first), enumerationRequests(); !slices.Equal(got, want) {
		t.Fatalf("the first pass asked GitHub for %v, want %v", got, want)
	}
	if state := rig.state(t); !state.is(1, 1) {
		t.Fatalf("after the read of the gap failed the catch-up request is %s, want enumerated with 1 gap and 1 open", state)
	}
	rig.unread(t, "after the failed read")

	rig.github.answer(read, 0)
	second := rig.pass(t)
	if got, want := rig.github.runRequests(second), []string{fmt.Sprintf("read run %d", ciResultsRunID)}; !slices.Equal(got, want) {
		t.Fatalf("the pass after GitHub answered asked GitHub for %v, want %v: the open gap's read alone", got, want)
	}
	if state := rig.state(t); !state.is(1, 0) {
		t.Fatalf("after the gap was read the catch-up request is %s, want enumerated with 1 gap and 0 open", state)
	}
	rig.recorded(t, "after the gap was read")

	third := rig.pass(t)
	if asked := rig.github.ciResultsRequests(third); len(asked) != 0 {
		t.Fatalf("the pass after the gap closed asked GitHub for CI results: %v", asked)
	}
}

// TestARunInProgressWhenTheCatchUpListsItIsAGapReadOnceItCompletes: when the catch-up lists the
// range, run 7001, no read of it stored, is still in progress. The first pass must record it as a gap
// and keep it open: it reads the run once, the read is pending, and nothing is recorded. Once the run
// completes, the next pass must read it once without listing the range again, record its results
// and close the gap.
func TestARunInProgressWhenTheCatchUpListsItIsAGapReadOnceItCompletes(t *testing.T) {
	t.Parallel()
	rig := newCatchUpRig(t, true)
	rig.github.setStatus(ciResultsRunID, "in_progress")
	rig.request(t)
	first := rig.pass(t)
	if state := rig.state(t); !state.is(1, 1) {
		t.Fatalf("after a pass listed run %d in progress the catch-up request is %s, want enumerated with 1 gap and 1 open", ciResultsRunID, state)
	}
	if got, want := rig.github.runRequests(first), enumerationRequests(); !slices.Equal(got, want) {
		t.Fatalf("the first pass asked GitHub for %v, want %v", got, want)
	}
	rig.unread(t, "after the pending read")

	rig.github.setStatus(ciResultsRunID, "completed")
	second := rig.pass(t)
	if got, want := rig.github.runRequests(second), []string{fmt.Sprintf("read run %d", ciResultsRunID)}; !slices.Equal(got, want) {
		t.Fatalf("the pass after run %d completed asked GitHub for %v, want %v: the open gap's read alone", ciResultsRunID, got, want)
	}
	if state := rig.state(t); !state.is(1, 0) {
		t.Fatalf("after the completed run was read the catch-up request is %s, want enumerated with 1 gap and 0 open", state)
	}
	rig.recorded(t, "after the completed run was read")
}

// TestACatchUpRequestWhoseUntilIsAfterItsRequestTimeIsRefused: a request whose range ends after the
// moment it is requested would be listed once, before the range's last runs exist, and those runs
// would never be read. ci_results_catchups must refuse it with its check ci_results_catchups_range
// (SQLSTATE 23514): an until an hour after now with requested_at left to its default, and an until an
// hour before now with requested_at two hours before now. An until equal to the request time must be
// accepted, so the check refuses only an until after the request time.
func TestACatchUpRequestWhoseUntilIsAfterItsRequestTimeIsRefused(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for _, row := range []struct {
		name, insert string
		refused      bool
	}{
		{name: "an until an hour after now", refused: true,
			insert: `insert into ci_results_catchups (repo, since, until) values ($1, now() - interval '1 hour', now() + interval '1 hour')`},
		{name: "an until after an explicit requested_at", refused: true,
			insert: `insert into ci_results_catchups (repo, since, until, requested_at) values ($1, now() - interval '3 hours', now() - interval '1 hour', now() - interval '2 hours')`},
		{name: "an until equal to the request time",
			insert: `insert into ci_results_catchups (repo, since, until) values ($1, now() - interval '1 hour', now())`},
	} {
		_, err := pool.Exec(ctx, row.insert, deliveryRepo)
		var refusal *pgconn.PgError
		byRange := errors.As(err, &refusal) && refusal.Code == "23514" && refusal.ConstraintName == "ci_results_catchups_range"
		switch {
		case row.refused && !byRange:
			t.Errorf("%s: the insert answered %v, want the check ci_results_catchups_range to refuse it (SQLSTATE 23514)", row.name, err)
		case !row.refused && err != nil:
			t.Errorf("%s: the insert answered %v, want it accepted", row.name, err)
		}
	}
}

// TestACatchUpReadsTheRerunOfARunCreatedBeforeItsRange: run 7010 of ci-results.yaml was created
// ten days before the requested range and read then, and its second attempt ran within the range
// (run_started_at 20 minutes after since, completed 50 minutes after since), during an outage that
// lost its workflow_run event, so no read of attempt 2 is stored. The catch-up of the range must
// read attempt 2 and record its results, as it does run 7001, created in the range: a re-run in
// the range is a run of the range, though GitHub keeps the run's creation time.
func TestACatchUpReadsTheRerunOfARunCreatedBeforeItsRange(t *testing.T) {
	t.Parallel()
	rig := newCatchUpRig(t, true)
	const rerunRun = catchUpRecordedRun + 8
	rig.github.addRun(rerunRun, "completed", rig.since.Add(-10*24*time.Hour))
	if _, err := specresults.RefuseRead(t.Context(), rig.pool, specresults.RunRead{
		RunKey: specresults.RunKey{Repository: deliveryRepo, RunID: rerunRun, Attempt: 1}, Project: ciResultsProject,
		WorkflowPath: contracts.CIResultsPath, Event: "schedule", HeadSHA: ciResultsHead,
	}, "RUN_NOT_THE_PAIRS", "the read of the first attempt"); err != nil {
		t.Fatalf("record the read of attempt 1 of run %d: %v", rerunRun, err)
	}
	rig.github.rerun(rerunRun, 2, rig.since.Add(20*time.Minute), rig.since.Add(50*time.Minute))
	rig.request(t)
	for range 3 {
		rig.pass(t)
	}
	rig.recorded(t, "after the catch-up")
	stored, found, err := specresults.ReadOf(t.Context(), rig.pool, specresults.RunKey{Repository: deliveryRepo, RunID: rerunRun, Attempt: 2})
	if err != nil {
		t.Fatalf("ReadOf attempt 2 of run %d: %v", rerunRun, err)
	}
	if !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 2 {
		t.Fatalf("after the catch-up of [%s, %s) the record of attempt 2 of run %d, created %s and re-run at %s, = %+v, %v; want recorded with 2 results",
			rig.since, rig.until, rerunRun, rig.since.Add(-10*24*time.Hour), rig.since.Add(20*time.Minute), stored, found)
	}
}

// TestACatchUpRequestOfARepositoryTheAppIsNotInstalledOnEndsAsNotInstalled: GitHub answers the
// App's installation lookup of acme/widgets 404, so the App is not installed on it and the
// catch-up can list none of its runs. The first pass must end the request with the reason in
// ended, "not_installed", enumerated and 0 open, so an operator reading ci_results_catchups sees
// why it found nothing, log one ERROR line "dispatch delivery: CI-results catch-up gave up a
// request; the runs of its range it did not read are not read" naming acme/widgets and
// catchup_failed "not_installed", and count
// envoy_dispatch_ci_results_catchup_failed_total{reason="not_installed"} 1; the pass after it must
// ask GitHub nothing for CI results and log or count nothing more.
func TestACatchUpRequestOfARepositoryTheAppIsNotInstalledOnEndsAsNotInstalled(t *testing.T) {
	t.Parallel()
	rig := newCatchUpRig(t, true)
	registry := metrics.New()
	countLostEnvelopes[*Reconcile](t, rig.reconcile, registry)
	rig.github.fake.answerInstallation(deliveryRepo, http.StatusNotFound)
	requestedAt := rig.requestRange(t, rig.since, rig.until, 0)
	first := rig.pass(t)
	lookups := 0
	for _, request := range rig.github.since(first) {
		if request.path == ciEventsRepoPath+"/installation" {
			lookups++
		}
	}
	if lookups == 0 {
		t.Fatalf("control: the first pass never asked GitHub for the App's installation on %s, so it did not meet the 404", deliveryRepo)
	}
	if state, ended := rig.stateAt(t, requestedAt); !state.enumerated || state.open == nil || *state.open != 0 || ended != "not_installed" {
		t.Fatalf("after a pass whose installation lookup GitHub answered 404 the request is %s, ended %q; want enumerated, 0 open, ended \"not_installed\"", state, ended)
	}
	second := rig.pass(t)
	if asked := rig.github.ciResultsRequests(second); len(asked) != 0 {
		t.Fatalf("the pass after the request ended asked GitHub for CI results: %v", asked)
	}
	requireGaveUp(t, rig.logs, registry, catchUpGaveUpRequest, deliveryRepo, "not_installed", 0)
}

// TestACatchUpRequestNoPassCanServeEndsWithAnErrorAndACount: an operator requests a catch-up of a
// range of acme/nobody, a repository no project defaults to, or of "acme", which names no
// repository. The first pass must end the request (ended "no_project" or "not_a_repository"), ask
// GitHub nothing for CI results, log one ERROR line "dispatch delivery: CI-results catch-up gave up
// a request; the runs of its range it did not read are not read" naming the request's repository
// and catchup_failed with that reason, and count
// envoy_dispatch_ci_results_catchup_failed_total{reason=...} 1; the pass after it must log or count
// nothing more.
//
// Fails where a request that gives up says so only at WARN and counts nothing.
func TestACatchUpRequestNoPassCanServeEndsWithAnErrorAndACount(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ repo, reason string }{
		{repo: "acme/nobody", reason: "no_project"},
		{repo: "acme", reason: "not_a_repository"},
	} {
		t.Run(row.reason, func(t *testing.T) {
			t.Parallel()
			rig := newCatchUpRig(t, false)
			registry := metrics.New()
			countLostEnvelopes[*Reconcile](t, rig.reconcile, registry)
			if _, err := rig.pool.Exec(t.Context(), `insert into ci_results_catchups (repo, since, until) values ($1, $2, $3)`,
				row.repo, rig.since, rig.until); err != nil {
				t.Fatalf("request a CI-results catch-up of %s: %v", row.repo, err)
			}
			first := rig.pass(t)
			var ended string
			if err := rig.pool.QueryRow(t.Context(), `select coalesce(ended, '') from ci_results_catchups where repo = $1`, row.repo).Scan(&ended); err != nil {
				t.Fatalf("read the catch-up request of %s: %v", row.repo, err)
			}
			if ended != row.reason {
				t.Fatalf("after one pass the catch-up request of %s ended %q, want %q", row.repo, ended, row.reason)
			}
			if asked := rig.github.ciResultsRequests(first); len(asked) != 0 {
				t.Fatalf("the pass that ended the request of %s asked GitHub for CI results: %v", row.repo, asked)
			}
			rig.pass(t)
			requireGaveUp(t, rig.logs, registry, catchUpGaveUpRequest, row.repo, row.reason, 0)
		})
	}
}

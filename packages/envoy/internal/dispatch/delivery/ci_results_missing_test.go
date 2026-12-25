package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/metrics"
)

type fakeCIRunStore struct {
	mu    sync.Mutex
	read  telemetry.CIResultsRuns
	err   error
	asked []ciRunStoreAsk
}

type ciRunStoreAsk struct {
	repositories []string
	since        time.Time
	afterRunID   int64
}

var _ CIRunStore = (*fakeCIRunStore)(nil)

func (s *fakeCIRunStore) CIResultsRuns(_ context.Context, repositories []string, since time.Time, afterRunID int64) (telemetry.CIResultsRuns, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, ciRunStoreAsk{repositories: slices.Clone(repositories), since: since, afterRunID: afterRunID})
	if s.err != nil {
		return telemetry.CIResultsRuns{}, s.err
	}
	read := s.read
	read.Runs, read.Unresolved = slices.Clone(s.read.Runs), slices.Clone(s.read.Unresolved)
	return read, nil
}

func (s *fakeCIRunStore) edit(change func(read *telemetry.CIResultsRuns, err *error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(&s.read, &s.err)
}

func (s *fakeCIRunStore) add(runs ...telemetry.CIResultsRun) {
	s.edit(func(read *telemetry.CIResultsRuns, _ *error) { read.Runs = append(read.Runs, runs...) })
}

func (s *fakeCIRunStore) asks() []ciRunStoreAsk {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

func storedCIRun(repo string, run, attempt int64, at time.Time) telemetry.CIResultsRun {
	return telemetry.CIResultsRun{
		Repository: repo, RunID: run, Attempt: attempt, Path: contracts.CIResultsPath, Event: "schedule", HeadBranch: "main",
		Completed: true, RunStartedAt: at.Add(-5 * time.Minute), UpdatedAt: at,
		Jobs: 1, JobsCompleted: 1, JobsCompletedAt: at.Add(-time.Minute),
	}
}

type missingRig struct {
	*catchUpRig
	store    *fakeCIRunStore
	registry *metrics.Registry
}

func newMissingRig(t *testing.T) *missingRig {
	t.Helper()
	rig := newCatchUpRig(t, false)
	rig.reconcile.clock = pausingClock{Clock: clock.Real()}
	registry := metrics.New()
	countLostEnvelopes[*Reconcile](t, rig.reconcile, registry)
	store := &fakeCIRunStore{read: telemetry.CIResultsRuns{
		NewestWrittenAt: time.Now().UTC(),
		Runs:            []telemetry.CIResultsRun{storedCIRun(deliveryRepo, catchUpRecordedRun, 1, rig.since.Add(time.Hour))},
	}}
	rig.reconcile.ReadEventStore(store)
	rig.github.answer(listingPath(contracts.CIResultsPushPath), http.StatusInternalServerError)
	return &missingRig{catchUpRig: rig, store: store, registry: registry}
}

func runMissingRequests(t *testing.T, rig *missingRig, repo string) []catchUpRow {
	t.Helper()
	var requested []catchUpRow
	for _, row := range catchUpRowsOf(t, rig.pool, repo) {
		if row.reason == "run_missing" {
			requested = append(requested, row)
		}
	}
	return requested
}

func (rig *missingRig) requireMissing(t *testing.T, want ...string) {
	t.Helper()
	if kept := missingRunsKept(t, rig.pool); !slices.Equal(kept, want) {
		t.Errorf("ci_results_missing_runs holds %v, want %v", kept, want)
	}
	var named []string
	for _, line := range linesOf(rig.logs, missingRunLine) {
		if line["level"] != "ERROR" {
			t.Errorf("the line of a missing run = %v, want it at ERROR", line)
		}
		named = append(named, fmt.Sprintf("%s %v %v missing", strings.ToLower(fmt.Sprint(line["repo"])), line["run_id"], line["attempt"]))
	}
	slices.Sort(named)
	if !slices.Equal(named, want) {
		t.Errorf("the passes logged lines %q naming %v, want one naming each of %v:\n%s", missingRunLine, named, want, rig.logs.String())
	}
	counted := fmt.Sprintf(`%s{reason="missing",kind="ci_results"} %d`, lostEnvelopesTotal, len(want))
	if text := string(rig.registry.Text(lostEnvelopesTotal)); !strings.Contains(text, counted+"\n") {
		t.Errorf("the registry's %s reads %q, want the line %q", lostEnvelopesTotal, text, counted)
	}
	for _, repo := range []string{deliveryRepo, catchUpGadgetsRepo} {
		wanted := slices.ContainsFunc(want, func(kept string) bool { return strings.HasPrefix(kept, repo+" ") })
		if requested := runMissingRequests(t, rig, repo); wanted && len(requested) != 1 {
			t.Errorf("the CI-results catch-up requests of %s for a missing run are %v, want one", repo, requested)
		} else if !wanted && len(requested) != 0 {
			t.Errorf("the CI-results catch-up requests of %s for a missing run are %v, want none", repo, requested)
		}
	}
}

// TestACIResultsRunTheEventStoreHoldsAndDispatchNeverReadIsMissingOnce: the event store holds run
// 7001 of ci-results.yaml on acme/widgets, the default repository of a project, scheduled at main,
// its one attempt completed two and a half hours ago, and Dispatch holds no record of it of either
// kind: no workflow_run or workflow_job event in the CI lane, no read, no owed envelope, no
// catch-up gap. GitHub answers the catch-up's listing 500, so no read records the run. The first
// delivery reconcile pass must find the attempt missing: keep it in ci_results_missing_runs
// (reason missing), log one ERROR line "dispatch delivery: a CI-results run completed and no read
// of it is recorded; requested a CI-results catch-up of its repository" naming the repository, the
// run and the attempt, count
// envoy_dispatch_delivery_envelopes_lost_total{reason="missing",kind="ci_results"} 1, and request
// one CI-results catch-up of acme/widgets (reason run_missing) whose range holds the attempt's
// start. The second pass, with still no read of the run, must add none of these and leave the
// request as it was. Once GitHub answers, the next pass reads the run through that catch-up and
// records its results, and still counts nothing more. Each pass asks the store once, for
// acme/widgets, from no earlier than 7 days and no later than 6 days ago, and sets
// envoy_dispatch_ci_results_missing_check_unknown to 0. Control: run 7002, which the store holds
// too and Dispatch read, is never missing.
//
// Fails where the missing-run check reads only the CI lane: a run whose events never reached the
// lane is never counted, and nothing requests its read.
func TestACIResultsRunTheEventStoreHoldsAndDispatchNeverReadIsMissingOnce(t *testing.T) {
	t.Parallel()
	rig := newMissingRig(t)
	run := storedCIRun(deliveryRepo, ciResultsRunID, 1, rig.since.Add(30*time.Minute))
	rig.store.add(run)
	want := fmt.Sprintf("%s %d 1 missing", deliveryRepo, ciResultsRunID)
	before := time.Now()

	rig.pass(t)
	rig.requireMissing(t, want)
	requested := runMissingRequests(t, rig, deliveryRepo)
	if len(requested) != 1 || requested[0].since.After(run.RunStartedAt) || !requested[0].until.After(run.RunStartedAt) {
		t.Fatalf("after the first pass the CI-results catch-up requests of %s for a missing run are %v, want one whose range holds the attempt's start %s",
			deliveryRepo, requested, run.RunStartedAt.Format(time.RFC3339))
	}

	rig.pass(t)
	rig.unread(t, "control: after two passes with GitHub answering the catch-up's listing 500")
	rig.requireMissing(t, want)
	if again := runMissingRequests(t, rig, deliveryRepo); fmt.Sprint(again) != fmt.Sprint(requested) {
		t.Errorf("the second pass changed the CI-results catch-up requests of %s for a missing run from %v to %v, want them as they were", deliveryRepo, requested, again)
	}
	requireMissingCheckRan(t, rig.logs, rig.registry)
	asks := rig.store.asks()
	if len(asks) != 2 {
		t.Errorf("two passes asked the store %d times, want once a pass: %+v", len(asks), asks)
	}
	for _, ask := range asks {
		if !slices.ContainsFunc(ask.repositories, func(repo string) bool { return strings.EqualFold(repo, deliveryRepo) }) ||
			ask.since.Before(before.Add(-CIResultsRetention)) || ask.since.After(time.Now().Add(-(CIResultsRetention - CIResultsRetentionMargin))) {
			t.Errorf("a pass asked the store for %v since %s, want %s among the repositories and a since 6 to 7 days back", ask.repositories, ask.since.Format(time.RFC3339), deliveryRepo)
		}
	}

	rig.github.answer(listingPath(contracts.CIResultsPushPath), 0)
	rig.pass(t)
	rig.recorded(t, "after GitHub answered the catch-up's listing")
	rig.requireMissing(t, want)
}

// TestTheStoreIsAskedOnlyForRunsAfterTheNewestRunKnownOlderThanTheirReach: GitHub's run ids grow
// with a run's creation, and a run changes at most CIResultsRerunLimit (30 days) and two queue
// limits after it was created, so no run Dispatch knew before 6 + 32 = 38 days ago can be in the
// check's 6-day window again. A delivery reconcile pass must ask the event store only for runs
// after the newest such run id (afterRunID), the newest of a read recorded before then
// (spec_check_run_reads.read_at) and a catch-up gap of a run started before then
// (ci_results_catchup_gaps.run_started_at), so the store's read does not grow with its history:
//   - a read of run 500 recorded 40 days ago: 500;
//   - that read and a gap of run 600 started 40 days ago: 600.
//
// Controls: with no such read or gap (run 7002's read is today's) the pass asks from 0; a read of
// run 900 recorded 30 days ago, and a gap of run 950 started 30 days ago, are within the reach and
// do not raise the bound above 500.
//
// Fails where the store's read is bounded by time alone, which its table's order cannot prune: each
// pass reads every run the store ever held of each default repository.
func TestTheStoreIsAskedOnlyForRunsAfterTheNewestRunKnownOlderThanTheirReach(t *testing.T) {
	t.Parallel()
	readAgo := func(t *testing.T, rig *missingRig, runID int64, ago time.Duration) {
		t.Helper()
		if _, err := specresults.RefuseRead(t.Context(), rig.pool, specresults.RunRead{
			RunKey: specresults.RunKey{Repository: deliveryRepo, RunID: runID, Attempt: 1}, Project: ciResultsProject,
			WorkflowPath: contracts.CIResultsPath, Event: "schedule", HeadSHA: ciResultsHead,
		}, "RUN_NOT_THE_PAIRS", "an earlier read refused it"); err != nil {
			t.Fatalf("record a read of run %d: %v", runID, err)
		}
		if _, err := rig.pool.Exec(t.Context(), `update spec_check_run_reads set read_at = now() - make_interval(secs => $2) where run_id = $1`,
			runID, ago.Seconds()); err != nil {
			t.Fatalf("date the read of run %d %s back: %v", runID, ago, err)
		}
	}
	gapStartedAgo := func(t *testing.T, rig *missingRig, runID int64, ago time.Duration) {
		t.Helper()
		rig.requestListed(t, runID)
		if _, err := rig.pool.Exec(t.Context(), `update ci_results_catchup_gaps set run_started_at = now() - make_interval(secs => $2) where run_id = $1`,
			runID, ago.Seconds()); err != nil {
			t.Fatalf("date the start of the gap's run %d %s back: %v", runID, ago, err)
		}
	}
	const days = 24 * time.Hour
	for _, row := range []struct {
		name  string
		seed  func(t *testing.T, rig *missingRig)
		after int64
	}{
		{name: "control: no read or gap older than the reach"},
		{name: "a read recorded 40 days ago", after: 500, seed: func(t *testing.T, rig *missingRig) {
			readAgo(t, rig, 500, 40*days)
		}},
		{name: "control: a later read recorded 30 days ago", after: 500, seed: func(t *testing.T, rig *missingRig) {
			readAgo(t, rig, 500, 40*days)
			readAgo(t, rig, 900, 30*days)
		}},
		{name: "a catch-up gap of a run started 40 days ago", after: 600, seed: func(t *testing.T, rig *missingRig) {
			readAgo(t, rig, 500, 40*days)
			gapStartedAgo(t, rig, 600, 40*days)
		}},
		{name: "control: a later gap of a run started 30 days ago", after: 500, seed: func(t *testing.T, rig *missingRig) {
			readAgo(t, rig, 500, 40*days)
			gapStartedAgo(t, rig, 950, 30*days)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newMissingRig(t)
			if row.seed != nil {
				row.seed(t, rig)
			}
			rig.pass(t)
			if asks := rig.store.asks(); len(asks) != 1 || asks[0].afterRunID != row.after {
				t.Errorf("the pass asked the store %+v, want once, for runs after run %d", asks, row.after)
			}
		})
	}
}

// TestTheMissingRunCheckJudgesOnlyTheLatestAttemptOfAPairRunInItsWindow: the event store holds
// run 7001 in one shape per case beside run 7002, which Dispatch read; GitHub answers the
// catch-up's listing 500. After two delivery reconcile passes ci_results_missing_runs, the ERROR
// lines of missing runs, the count
// envoy_dispatch_delivery_envelopes_lost_total{reason="missing",kind="ci_results"} and the run_missing
// catch-up requests must name exactly these attempts, and the check must have run
// (envoy_dispatch_ci_results_missing_check_unknown 0, no UNKNOWN line):
//   - a scheduled run of ci-results.yaml at main, completed two and a half hours ago: attempt 1;
//   - a push run of ci-results-push.yaml: attempt 1;
//   - a re-run, attempt 1 completed two and a half hours ago and attempt 2 an hour and a half ago,
//     no read of either: attempt 2 alone.
//
// Controls, where nothing is missing: a re-run whose attempt 2 still runs (attempt 1 is no longer
// the run's latest, so it is not judged); a run Dispatch read; a run that completed half an hour
// ago (within the lateness bound of an hour); a run that completed 6½ days ago (past the window's
// start, 6 days back); a run of another workflow; ci-results.yaml on a push; ci-results.yaml on a
// schedule at a branch other than main; a run of a repository no project defaults to; a run an
// owed envelope names; and a run an open catch-up gap names, GitHub answering the read of each of
// the last two 502 so they stay owed and open. In each control but those two, whose replay and
// catch-up read the run, the passes send GitHub no request for CI results: the check reads the
// store alone.
//
// Fails where the check judges an attempt that is not its run's latest, a run Dispatch reads
// nothing of, a run still within reach of its webhook, a run past the window, or a run Dispatch
// still owes or is reading, or where it asks GitHub about a run.
func TestTheMissingRunCheckJudgesOnlyTheLatestAttemptOfAPairRunInItsWindow(t *testing.T) {
	t.Parallel()
	widgets := func(attempt int64) []string {
		return []string{fmt.Sprintf("%s %d %d missing", deliveryRepo, ciResultsRunID, attempt)}
	}
	at := func(rig *missingRig) time.Time { return rig.since.Add(30 * time.Minute) }
	one := func(change func(run *telemetry.CIResultsRun)) func(rig *missingRig) []telemetry.CIResultsRun {
		return func(rig *missingRig) []telemetry.CIResultsRun {
			run := storedCIRun(deliveryRepo, ciResultsRunID, 1, at(rig))
			if change != nil {
				change(&run)
			}
			return []telemetry.CIResultsRun{run}
		}
	}
	for _, row := range []struct {
		name  string
		runs  func(rig *missingRig) []telemetry.CIResultsRun
		setup func(t *testing.T, rig *missingRig)
		want  []string
		reads bool
	}{
		{name: "a scheduled run of ci-results.yaml at main", runs: one(nil), want: widgets(1)},
		{name: "a push run of ci-results-push.yaml", runs: one(func(run *telemetry.CIResultsRun) {
			run.Path, run.Event, run.HeadBranch = contracts.CIResultsPushPath, "push", "topic"
		}), want: widgets(1)},
		{name: "the latest attempt of a re-run", runs: func(rig *missingRig) []telemetry.CIResultsRun {
			return []telemetry.CIResultsRun{storedCIRun(deliveryRepo, ciResultsRunID, 1, at(rig)), storedCIRun(deliveryRepo, ciResultsRunID, 2, at(rig).Add(time.Hour))}
		}, want: widgets(2)},
		{name: "control: a re-run whose latest attempt still runs", runs: func(rig *missingRig) []telemetry.CIResultsRun {
			rerun := storedCIRun(deliveryRepo, ciResultsRunID, 2, time.Now().UTC().Add(-20*time.Minute))
			rerun.Completed, rerun.JobsCompleted, rerun.JobsCompletedAt = false, 0, time.Time{}
			return []telemetry.CIResultsRun{storedCIRun(deliveryRepo, ciResultsRunID, 1, at(rig)), rerun}
		}},
		{name: "control: a run Dispatch read", runs: one(nil), setup: func(t *testing.T, rig *missingRig) {
			if read, err := NewCIResults(rig.pool, rig.github.client).Read(t.Context(), ciResultsProject, ciResultsKey); err != nil || read.Outcome != specresults.ReadRecorded {
				t.Fatalf("control: read run %d before the passes: %+v, %v; want it recorded", ciResultsRunID, read, err)
			}
		}},
		{name: "control: a run that completed half an hour ago", runs: func(*missingRig) []telemetry.CIResultsRun {
			return []telemetry.CIResultsRun{storedCIRun(deliveryRepo, ciResultsRunID, 1, time.Now().UTC().Add(-30*time.Minute))}
		}},
		{name: "control: a run that completed 6½ days ago", runs: func(*missingRig) []telemetry.CIResultsRun {
			return []telemetry.CIResultsRun{storedCIRun(deliveryRepo, ciResultsRunID, 1, time.Now().UTC().Add(-156*time.Hour))}
		}},
		{name: "control: a run of another workflow", runs: one(func(run *telemetry.CIResultsRun) { run.Path = ".github/workflows/ci.yaml" })},
		{name: "control: ci-results.yaml on a push", runs: one(func(run *telemetry.CIResultsRun) { run.Event, run.HeadBranch = "push", "topic" })},
		{name: "control: ci-results.yaml on a schedule at another branch", runs: one(func(run *telemetry.CIResultsRun) { run.HeadBranch = "topic" })},
		{name: "control: a run of a repository no project defaults to", runs: one(func(run *telemetry.CIResultsRun) { run.Repository = "acme/other" })},
		{name: "control: a run an owed envelope names", reads: true, runs: one(nil), setup: func(t *testing.T, rig *missingRig) {
			rig.github.answer(runPath(ciResultsRunID), http.StatusBadGateway)
			oweCIResultsRun(t, rig.pool, ciResultsRunID, at(rig).Add(-5*time.Minute), time.Now().Add(-10*time.Minute), 0)
		}},
		{name: "control: a run an open catch-up gap names", reads: true, runs: one(nil), setup: func(t *testing.T, rig *missingRig) {
			rig.github.answer(runPath(ciResultsRunID), http.StatusBadGateway)
			rig.requestListed(t, ciResultsRunID)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newMissingRig(t)
			rig.store.add(row.runs(rig)...)
			if row.setup != nil {
				row.setup(t, rig)
			}
			from := rig.github.sent()
			for range 2 {
				rig.pass(t)
			}
			rig.requireMissing(t, row.want...)
			requireMissingCheckRan(t, rig.logs, rig.registry)
			if asked := rig.github.ciResultsRequests(from); len(row.want) == 0 && !row.reads && len(asked) != 0 {
				t.Errorf("with nothing missing two passes asked GitHub for CI results: %v; want nothing, the check reads the store alone", asked)
			}
		})
	}
}

// TestAnAttemptWhoseJobsAllCompletedIsMissingThoughItsRunNeverCompleted: the event store holds
// attempt 1 of run 7001 of ci-results.yaml on acme/widgets in progress: GitHub never sent its
// completed workflow_run, or the listener lost it. Its jobs are in the store. Where every job of
// the attempt completed an hour and a half ago, after two delivery reconcile passes the attempt
// must be missing once: kept in ci_results_missing_runs (reason missing), one ERROR line, the count
// envoy_dispatch_delivery_envelopes_lost_total{reason="missing",kind="ci_results"} 1 and one
// run_missing catch-up request of acme/widgets whose range holds the attempt's start.
//
// Controls, where nothing is missing: every job completed half an hour ago (its completed
// workflow_run may still come); one of the two jobs still runs; and no job is stored.
//
// Fails where only an attempt the store holds completed is judged: a run whose completed event
// never came stays in progress in the store and is never counted.
func TestAnAttemptWhoseJobsAllCompletedIsMissingThoughItsRunNeverCompleted(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		jobs, completed int64
		ago             time.Duration
		missing         bool
	}{
		{name: "every job completed an hour and a half ago", jobs: 2, completed: 2, ago: 90 * time.Minute, missing: true},
		{name: "control: every job completed half an hour ago", jobs: 2, completed: 2, ago: 30 * time.Minute},
		{name: "control: one job of two still runs", jobs: 2, completed: 1, ago: 90 * time.Minute},
		{name: "control: no job stored", ago: 90 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newMissingRig(t)
			done := time.Now().UTC().Truncate(time.Second).Add(-row.ago)
			run := telemetry.CIResultsRun{
				Repository: deliveryRepo, RunID: ciResultsRunID, Attempt: 1, Path: contracts.CIResultsPath, Event: "schedule", HeadBranch: "main",
				RunStartedAt: done.Add(-10 * time.Minute), UpdatedAt: done.Add(-10 * time.Minute), Jobs: row.jobs, JobsCompleted: row.completed,
			}
			if row.completed > 0 {
				run.JobsCompletedAt = done
			}
			rig.store.add(run)
			for range 2 {
				rig.pass(t)
			}
			requireMissingCheckRan(t, rig.logs, rig.registry)
			if !row.missing {
				rig.requireMissing(t)
				return
			}
			rig.requireMissing(t, fmt.Sprintf("%s %d 1 missing", deliveryRepo, ciResultsRunID))
			if requested := runMissingRequests(t, rig, deliveryRepo); len(requested) == 1 && (requested[0].since.After(run.RunStartedAt) || !requested[0].until.After(run.RunStartedAt)) {
				t.Errorf("the CI-results catch-up request for the missing attempt is %s, want a range holding the attempt's start %s", requested[0], run.RunStartedAt.Format(time.RFC3339))
			}
		})
	}
}

func (rig *missingRig) recordCIRun(t *testing.T, runID int64, delivered *time.Time, message time.Time) {
	t.Helper()
	var err error
	if delivered == nil {
		_, err = rig.pool.Exec(t.Context(), `
			insert into ci_workflow_runs (run_id, run_attempt, repo, head_sha, stub, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
			values ($1::bigint, 1, $2, $3, true, $4, $4, $1::bigint, 1, 'repair-answer')`, runID, deliveryRepo, ciResultsHead, message)
	} else {
		_, err = rig.pool.Exec(t.Context(), `
			insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, conclusion,
				run_started_at, updated_at, first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
			values ($1::bigint, 1, $1::bigint + 1, $2, $3, '.github/workflows/ci.yaml', 'pull_request', 'completed', 'success', $4, $4, $4, $4, $4, $5, $1::bigint, 1, 'delivered')`,
			runID, deliveryRepo, ciResultsHead, *delivered, message)
	}
	if err != nil {
		t.Fatalf("record workflow run %d in the CI record, delivered %v, last message %s: %v", runID, delivered, message.Format(time.RFC3339), err)
	}
}

func (rig *missingRig) storeWrittenAt(at time.Time) {
	rig.store.edit(func(read *telemetry.CIResultsRuns, _ *error) { read.NewestWrittenAt = at })
}

// TestAMissingRunCheckThatCannotTrustTheStoreIsUnknown: the event store holds run 7001 of
// ci-results.yaml on acme/widgets, completed two and a half hours ago with no read recorded, and run
// 7002, which Dispatch read just now. Where the store cannot be trusted, each of two delivery
// reconcile passes must say the check is UNKNOWN rather than report none missing: set
// envoy_dispatch_ci_results_missing_check_unknown to 1 and log one ERROR line "dispatch delivery:
// the CI-results missing-run check is UNKNOWN" with check ci_results_missing and unknown naming the
// cause, and keep, log, count and request nothing of acme/widgets:
//   - the store's read fails: read_failed;
//   - the store's newest write of the CI stream is three hours old, and Dispatch's CI record holds a
//     workflow_run of another workflow delivered ten minutes ago (ci_workflow_runs.last_delivery_at),
//     more than the lateness bound of an hour after that write, with the CI copy intake off (no
//     position of dispatch-ci or dispatch-ci-copies): store_stale;
//   - the store's newest write is two hours old, and Dispatch received an owed completed CI-results
//     envelope since: store_stale;
//   - the store holds no write of the CI stream in the last day, and the CI record holds a
//     workflow_run delivered since: store_stale;
//   - the store holds no run of acme/widgets in the window, while Dispatch recorded a read of one
//     today: store_empty;
//   - the store holds a completed workflow_run marker of acme/widgets it cannot resolve to a
//     workflow: marker_unresolved. That cause stops the judging of acme/widgets alone: run 8001 of
//     acme/gadgets, the default repository of another project, completed two and a half hours ago
//     with no read, is still missing.
//
// Controls, where the check runs (the gauge 0, no UNKNOWN line) and keeps run 7001 missing: the
// store read and fresh; a store whose newest write is two hours old while Dispatch received nothing
// since (a quiet CI stream: run 7002's read is Dispatch's own read of GitHub, not a delivery); the
// same store with a workflow_run delivered half an hour after that write, within the lateness bound;
// the same, but a repair answer moved the run's last message to now, which is no delivery; and the
// same store with a stub row a repair answer wrote now, which holds no delivery. And an empty store
// where Dispatch has read nothing for six days, where nothing is missing.
//
// Fails where a check that could not read, or read a stale or empty store, reports nothing
// missing, which reads the same as a check that found every run read; where a store is stale for
// its age alone, so a quiet CI stream turns the check UNKNOWN; where the store is judged against
// the CI copy intake's position alone, so with copies off a stalled store reads clean; or where
// Dispatch's own repair answers count as deliveries.
func TestAMissingRunCheckThatCannotTrustTheStoreIsUnknown(t *testing.T) {
	t.Parallel()
	const (
		gadgetsRun = 8001
		owedRun    = catchUpRecordedRun + 2
	)
	widgets := fmt.Sprintf("%s %d 1 missing", deliveryRepo, ciResultsRunID)
	gadgets := fmt.Sprintf("%s %d 1 missing", catchUpGadgetsRepo, gadgetsRun)
	for _, row := range []struct {
		name, kind string
		change     func(t *testing.T, rig *missingRig)
		want       []string
	}{
		{name: "the store's read fails", kind: "read_failed", change: func(_ *testing.T, rig *missingRig) {
			rig.store.edit(func(_ *telemetry.CIResultsRuns, err *error) {
				*err = errors.New("code: 159. DB::Exception: Timeout exceeded: elapsed 5.000 seconds, maximum: 5")
			})
		}},
		{name: "the store's newest write is three hours old, a workflow_run delivered ten minutes ago, copies off", kind: "store_stale", change: func(t *testing.T, rig *missingRig) {
			rig.storeWrittenAt(time.Now().UTC().Add(-3 * time.Hour))
			delivered := time.Now().UTC().Add(-10 * time.Minute)
			rig.recordCIRun(t, 9101, &delivered, delivered)
		}},
		{name: "the store's newest write is two hours old and Dispatch received a CI-results envelope since", kind: "store_stale", change: func(t *testing.T, rig *missingRig) {
			rig.storeWrittenAt(time.Now().UTC().Add(-2 * time.Hour))
			rig.github.addRun(owedRun, "completed", rig.since.Add(90*time.Minute))
			rig.github.answer(runPath(owedRun), http.StatusBadGateway)
			oweCIResultsRun(t, rig.pool, owedRun, rig.since.Add(90*time.Minute), time.Now(), 0)
		}},
		{name: "the store holds no write in the last day and a workflow_run was delivered since", kind: "store_stale", change: func(t *testing.T, rig *missingRig) {
			rig.storeWrittenAt(time.Time{})
			delivered := time.Now().UTC()
			rig.recordCIRun(t, 9101, &delivered, delivered)
		}},
		{name: "the store holds no run of a repository Dispatch read today", kind: "store_empty", change: func(_ *testing.T, rig *missingRig) {
			rig.store.edit(func(read *telemetry.CIResultsRuns, _ *error) { read.Runs = nil })
		}},
		{name: "a marker the store cannot resolve", kind: "marker_unresolved", want: []string{gadgets}, change: func(t *testing.T, rig *missingRig) {
			seedProjectRepository(t, t.Context(), rig.pool, "GDGT", "Gadgets", catchUpGadgetsRepo)
			rig.store.add(storedCIRun(catchUpGadgetsRepo, gadgetsRun, 1, rig.since.Add(30*time.Minute)))
			rig.store.edit(func(read *telemetry.CIResultsRuns, _ *error) { read.Unresolved = []string{deliveryRepo} })
		}},
		{name: "control: a store read and fresh", want: []string{widgets}},
		{name: "control: a store whose newest write is two hours old while Dispatch received nothing since", want: []string{widgets}, change: func(_ *testing.T, rig *missingRig) {
			rig.storeWrittenAt(time.Now().UTC().Add(-2 * time.Hour))
		}},
		{name: "control: a workflow_run delivered within the lateness bound of the store's newest write", want: []string{widgets}, change: func(t *testing.T, rig *missingRig) {
			written := time.Now().UTC().Add(-2 * time.Hour)
			rig.storeWrittenAt(written)
			delivered := written.Add(30 * time.Minute)
			rig.recordCIRun(t, 9101, &delivered, delivered)
		}},
		{name: "control: a repair answer moved a run's last message since, its last delivery within the bound", want: []string{widgets}, change: func(t *testing.T, rig *missingRig) {
			written := time.Now().UTC().Add(-2 * time.Hour)
			rig.storeWrittenAt(written)
			delivered := written.Add(30 * time.Minute)
			rig.recordCIRun(t, 9101, &delivered, time.Now().UTC())
		}},
		{name: "control: a stub row a repair answer wrote since", want: []string{widgets}, change: func(t *testing.T, rig *missingRig) {
			rig.storeWrittenAt(time.Now().UTC().Add(-2 * time.Hour))
			rig.recordCIRun(t, 9101, nil, time.Now().UTC())
		}},
		{name: "control: an empty store where Dispatch read nothing for six days", change: func(t *testing.T, rig *missingRig) {
			rig.store.edit(func(read *telemetry.CIResultsRuns, _ *error) { read.Runs = nil })
			if _, err := rig.pool.Exec(t.Context(), `delete from spec_check_run_reads`); err != nil {
				t.Fatalf("forget the reads Dispatch recorded: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newMissingRig(t)
			rig.store.add(storedCIRun(deliveryRepo, ciResultsRunID, 1, rig.since.Add(30*time.Minute)))
			if row.change != nil {
				row.change(t, rig)
			}
			for range 2 {
				rig.pass(t)
			}
			rig.requireMissing(t, row.want...)
			if row.kind == "" {
				requireMissingCheckRan(t, rig.logs, rig.registry)
				return
			}
			requireMissingCheckUnknown(t, rig.logs, rig.registry, 2, row.kind)
			if row.kind == "marker_unresolved" {
				for _, line := range linesOf(rig.logs, missingCheckUnknownLine) {
					if repos := fmt.Sprint(line["repos"]); !strings.Contains(repos, deliveryRepo) || strings.Contains(repos, catchUpGadgetsRepo) {
						t.Errorf("the UNKNOWN line names the repositories %q, want %s and not %s", repos, deliveryRepo, catchUpGadgetsRepo)
					}
				}
			}
		})
	}
}

// TestAnAttemptCountedMissingIsNotCountedAgainWhenItsReadFindsTheReportExpired: the event store
// holds run 7001 of ci-results.yaml on acme/widgets, completed two and a half hours ago with no read
// recorded, and GitHub answers the download of its report 410. The first delivery reconcile pass
// counts the attempt missing and its catch-up reads the run, which records the refusal
// ARTIFACT_EXPIRED. Seven days and an hour later (the attempt found missing then, its read recorded
// six days ago, the run past the store's window), two more passes must count the attempt no more:
// across the four passes envoy_dispatch_delivery_envelopes_lost_total reads
// {reason="missing",kind="ci_results"} 1 and {reason="artifact_expired",kind="ci_results"} 0, with
// one ERROR line of a missing run and none of an expired report. The time is moved by dating the
// attempt's row of ci_results_missing_runs and its read back, not by waiting.
//
// Control: an attempt never counted missing whose read was refused ARTIFACT_EXPIRED six days ago is
// counted once as artifact_expired, with one ERROR line of an expired report, and not as missing; so
// a read six days old is within the expired-report count's reach.
//
// Fails where the attempt's record of its count is forgotten seven days after it was counted while
// its read stays within the expired-report count's seven days: the attempt is counted lost twice.
func TestAnAttemptCountedMissingIsNotCountedAgainWhenItsReadFindsTheReportExpired(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		missing bool
	}{
		{name: "an attempt counted missing whose catch-up read found its report expired", missing: true},
		{name: "control: an attempt never counted missing whose read found its report expired"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newMissingRig(t)
			rig.github.answer(listingPath(contracts.CIResultsPushPath), 0)
			rig.github.answer(fmt.Sprintf("%s/actions/artifacts/%d/zip", ciEventsRepoPath, ciEventsArtifact(ciResultsRunID)), http.StatusGone)
			counted := func(reason string) string {
				series := fmt.Sprintf(`%s{reason=%q,kind="ci_results"} `, lostEnvelopesTotal, reason)
				for _, line := range strings.Split(string(rig.registry.Text(lostEnvelopesTotal)), "\n") {
					if value, found := strings.CutPrefix(line, series); found {
						return value
					}
				}
				return "no series"
			}
			if row.missing {
				rig.store.add(storedCIRun(deliveryRepo, ciResultsRunID, 1, rig.since.Add(30*time.Minute)))
				for range 2 {
					rig.pass(t)
				}
				if stored, found := storedReadOf(t, rig.pool, deliveryRepo); !found || stored.Outcome != specresults.ReadRefused || stored.Code != "ARTIFACT_EXPIRED" {
					t.Fatalf("control: after two passes the record of run %d's read = %+v, %v; want refused ARTIFACT_EXPIRED, GitHub answering its report's download 410", ciResultsRunID, stored, found)
				}
				if missing, expired := counted("missing"), counted("artifact_expired"); missing != "1" || expired != "0" {
					t.Fatalf("control: after two passes the attempt is counted missing %s and artifact_expired %s, want 1 and 0", missing, expired)
				}
				rig.store.edit(func(read *telemetry.CIResultsRuns, _ *error) {
					for i := range read.Runs {
						if read.Runs[i].RunID == ciResultsRunID {
							for _, at := range []*time.Time{&read.Runs[i].RunStartedAt, &read.Runs[i].UpdatedAt, &read.Runs[i].JobsCompletedAt} {
								*at = at.Add(-7 * 24 * time.Hour)
							}
						}
					}
				})
				if _, err := rig.pool.Exec(t.Context(), `update ci_results_missing_runs set detected_at = now() - interval '7 days 1 hour' where run_id = $1`, ciResultsRunID); err != nil {
					t.Fatalf("date the count of run %d seven days and an hour back: %v", ciResultsRunID, err)
				}
			} else if _, err := specresults.RefuseRead(t.Context(), rig.pool, specresults.RunRead{
				RunKey: ciResultsKey, Project: ciResultsProject, WorkflowPath: contracts.CIResultsPath, Event: "schedule", HeadSHA: ciResultsHead,
			}, "ARTIFACT_EXPIRED", "GitHub no longer holds the report"); err != nil {
				t.Fatalf("record the refused read of run %d: %v", ciResultsRunID, err)
			}
			if _, err := rig.pool.Exec(t.Context(), `update spec_check_run_reads set read_at = now() - interval '6 days' where repository = $1 and run_id = $2`,
				deliveryRepo, ciResultsRunID); err != nil {
				t.Fatalf("date the read of run %d six days back: %v", ciResultsRunID, err)
			}
			for range 2 {
				rig.pass(t)
			}
			want := map[string]string{"missing": "0", "artifact_expired": "1"}
			if row.missing {
				want = map[string]string{"missing": "1", "artifact_expired": "0"}
			}
			for _, reason := range []string{"missing", "artifact_expired"} {
				if got := counted(reason); got != want[reason] {
					t.Errorf("the attempt is counted %s %s times, want %s", reason, got, want[reason])
				}
			}
			if lines, expired := len(linesOf(rig.logs, missingRunLine)), len(linesOf(rig.logs, expiredReportLine)); fmt.Sprint(lines) != want["missing"] || fmt.Sprint(expired) != want["artifact_expired"] {
				t.Errorf("the passes logged %d lines %q and %d lines %q, want %s and %s:\n%s",
					lines, missingRunLine, expired, expiredReportLine, want["missing"], want["artifact_expired"], rig.logs.String())
			}
			requireMissingCheckRan(t, rig.logs, rig.registry)
		})
	}
}

package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

func cutRunRow(t *testing.T, ctx context.Context, pool *store.Pool, repo string, id int64) string {
	t.Helper()
	var row string
	if err := pool.QueryRow(ctx, `select to_jsonb(r)::text from delivery_runs r where repo = $1 and run_id = $2`, repo, id).Scan(&row); err != nil {
		t.Fatalf("read the row of run %d of %s: %v", id, repo, err)
	}
	return row
}

func cutAcceptedLines(records *logtest.Recorder) int {
	lines := 0
	for _, record := range records.Records() {
		if record.Message == acceptedRelayLine {
			lines++
		}
	}
	return lines
}

func cutHistoryListing(settings DeliverySettings, since time.Time) string {
	return "GET /repos/" + settings.DeployRepo + "/actions/workflows/" + url.PathEscape(settings.PRChecksWorkflowPath) +
		"/runs?created=" + formatWindowBound(since) + ".." + formatWindowBound(since.Add(backfillWindow-time.Second))
}

func describeStatus(status *string) string {
	if status == nil {
		return "null"
	}
	return *status
}

func saveSettingsAsAnEarlierRelease(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into delivery_settings
		(deploy_repo, deploy_workflow_path, pr_checks_workflow_path, production_job_names, population_authors, excluded_repos, updated_by)
		values ($1, '.github/workflows/deploy.yml', '.github/workflows/pr-checks.yml', $2, array['octocat'], array[]::text[],
			'{"kind":"system","id":"delivery-test"}')`, deliveryRepo, seededProduction.JobNames); err != nil {
		t.Fatalf("save the delivery settings as an earlier release did: %v", err)
	}
}

func enrollAsTheMigrationDid(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into delivery_check_history (repo, workflow_path, starts_at, ends_at, through, automatic)
		select deploy_repo, pr_checks_workflow_path, date_trunc('second', updated_at),
			date_trunc('second', updated_at), date_trunc('second', updated_at), true
		from delivery_settings where singleton`); err != nil {
		t.Fatalf("record the configured repository as saved, with nothing to import, as the migration does: %v", err)
	}
}

// TestDeliveryChecksAPassWithNoRecordedWorkMakesNoInstallationTokenRequest: the settings name a
// PR-checks workflow, saved as an earlier release saved them before the migration, which recorded
// the repository as saved with nothing to import; no catch-up is requested and no envelope is owed.
// A reconcile pass then sends GitHub no request with an installation token: nothing lists the
// PR-checks workflow on a timer. The control queues one ended hour of history, and the same pass
// lists exactly that hour, so the recorder sees the pass's PR-checks reads.
func TestDeliveryChecksAPassWithNoRecordedWorkMakesNoInstallationTokenRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		queue bool
	}{
		{name: "no recorded work"},
		{name: "control: an ended history range left to import", queue: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			saveSettingsAsAnEarlierRelease(t, ctx, pool)
			enrollAsTheMigrationDid(t, ctx, pool)
			settings, err := GetSettings(ctx, pool)
			if err != nil {
				t.Fatalf("read the delivery settings: %v", err)
			}
			pass := settings.UpdatedAt.Add(time.Hour).Truncate(time.Second)
			var want []string
			if row.queue {
				since := pass.Add(-2 * time.Hour)
				if _, err := pool.Exec(ctx, `insert into delivery_check_history (repo, workflow_path, starts_at, ends_at, through, automatic)
					values ($1, $2, $3, $4, $3, false)`, settings.DeployRepo, settings.PRChecksWorkflowPath, since, since.Add(time.Hour)); err != nil {
					t.Fatalf("queue an hour of PR-checks history: %v", err)
				}
				want = append(want, cutHistoryListing(settings, since))
			}
			github := newRunsGitHub(t, settings.DeployRepo)
			reconcile := NewReconcile(pool, github.client, events.NewBroker(), NewAttributor())
			reconcile.clock = clocktest.New(pass)
			reconcile.runOnce(ctx)
			requireAsked(t, "a reconcile pass where "+row.name, github.take(), want...)
		})
	}
}

// TestDeliveryChecksTheFirstSettingsSaveImportsItsRangeOnce: the first save of a repository's
// delivery settings queues the 28 days before the save as one fixed range of PR-checks history.
// The passes after the save list each hour of that range once, oldest first, 24 hours a pass, and
// nothing else; once the range is imported a pass lists nothing. A later save, with the same
// settings or naming another PR-checks workflow, queues nothing, and the pass after it lists
// nothing. A repository an earlier release configured, which recorded no range, gets its range at
// this release's first save in the same way.
func TestDeliveryChecksTheFirstSettingsSaveImportsItsRangeOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		before func(t *testing.T, ctx context.Context, pool *store.Pool)
	}{
		{name: "a repository no release configured"},
		{name: "a repository an earlier release configured", before: saveSettingsAsAnEarlierRelease},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			if row.before != nil {
				row.before(t, ctx, pool)
			}
			settings := seedDeliverySettings(t, ctx, pool)
			end := settings.UpdatedAt.Truncate(time.Second)
			start := end.Add(-BackfillWindow)
			var want []string
			for since := start; since.Before(end); since = since.Add(backfillWindow) {
				want = append(want, cutHistoryListing(settings, since))
			}
			github := newRunsGitHub(t, settings.DeployRepo)
			passes := clocktest.New(settings.UpdatedAt.Add(time.Minute))
			reconcile := NewReconcile(pool, github.client, events.NewBroker(), NewAttributor())
			reconcile.clock = passes
			var asked []string
			for range len(want)/backfillWindowsPerPass + 1 {
				reconcile.runOnce(ctx)
				asked = append(asked, github.take()...)
			}
			requireAsked(t, fmt.Sprintf("the %d passes after the first save", len(want)/backfillWindowsPerPass+1), asked, want...)

			for _, later := range []struct {
				name   string
				change func(*DeliverySettings)
			}{
				{name: "the same settings", change: func(*DeliverySettings) {}},
				{name: "another PR-checks workflow", change: func(s *DeliverySettings) { s.PRChecksWorkflowPath = ".github/workflows/other-checks.yml" }},
			} {
				next := settings
				later.change(&next)
				saved, err := PutSettings(ctx, pool, next, model.Actor{Kind: "system", ID: "delivery-test"})
				if err != nil {
					t.Fatalf("save %s again: %v", later.name, err)
				}
				passes.Set(saved.UpdatedAt.Add(time.Minute))
				reconcile.runOnce(ctx)
				requireAsked(t, "the pass after a later save of "+later.name, github.take())
			}

			var ranges int
			var gotStart, gotEnd, through time.Time
			if err := pool.QueryRow(ctx, `select count(*), min(starts_at), min(ends_at), min(through) from delivery_check_history
				where lower(repo) = lower($1) and automatic`, settings.DeployRepo).Scan(&ranges, &gotStart, &gotEnd, &through); err != nil {
				t.Fatalf("read the queued PR-checks history of %s: %v", settings.DeployRepo, err)
			}
			if ranges != 1 || !gotStart.Equal(start) || !gotEnd.Equal(end) || !through.Equal(end) {
				t.Fatalf("%s holds %d automatic history ranges, from %s to %s through %s; want the first save's one range, from %s to %s, imported",
					settings.DeployRepo, ranges, describeMoment(&gotStart), describeMoment(&gotEnd), describeMoment(&through), describeMoment(&start), describeMoment(&end))
			}
		})
	}
}

// TestDeliveryChecksAPassQueuesTheRangeOfARepositorySavedWithNone: a pod of the release before saves
// the settings of a repository after the migration enrolled the configured ones, during the roll or
// after an image rollback, so that repository has no automatic range of PR-checks history. The next
// pass queues its range as a first save does, the BackfillWindow before the settings' save,
// unstarted, and imports its first 24 hours; the pass after it queues no other range and imports
// the next 24 hours.
func TestDeliveryChecksAPassQueuesTheRangeOfARepositorySavedWithNone(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	saveSettingsAsAnEarlierRelease(t, ctx, pool)
	settings, err := GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("read the delivery settings: %v", err)
	}
	end := settings.UpdatedAt.Truncate(time.Second)
	start := end.Add(-BackfillWindow)
	automatic := func() (int, *time.Time, *time.Time, *time.Time) {
		t.Helper()
		var ranges int
		var gotStart, gotEnd, through *time.Time
		if err := pool.QueryRow(ctx, `select count(*), min(starts_at), min(ends_at), min(through) from delivery_check_history
			where lower(repo) = lower($1) and automatic`, settings.DeployRepo).Scan(&ranges, &gotStart, &gotEnd, &through); err != nil {
			t.Fatalf("read the automatic PR-checks history of %s: %v", settings.DeployRepo, err)
		}
		return ranges, gotStart, gotEnd, through
	}
	if ranges, _, _, _ := automatic(); ranges != 0 {
		t.Fatalf("%s holds %d automatic history ranges before any pass, want none, or the pass's range proves nothing", settings.DeployRepo, ranges)
	}

	github := newRunsGitHub(t, settings.DeployRepo)
	reconcile := NewReconcile(pool, github.client, events.NewBroker(), NewAttributor())
	reconcile.clock = clocktest.New(settings.UpdatedAt.Add(time.Minute))
	for pass := 1; pass <= 2; pass++ {
		from := start.Add(time.Duration(pass-1) * backfillWindowsPerPass * backfillWindow)
		var want []string
		for since := from; since.Before(from.Add(backfillWindowsPerPass * backfillWindow)); since = since.Add(backfillWindow) {
			want = append(want, cutHistoryListing(settings, since))
		}
		reconcile.runOnce(ctx)
		requireAsked(t, fmt.Sprintf("pass %d after a save that queued no range", pass), github.take(), want...)
		through := from.Add(backfillWindowsPerPass * backfillWindow)
		if ranges, gotStart, gotEnd, gotThrough := automatic(); ranges != 1 || !gotStart.Equal(start) || !gotEnd.Equal(end) || !gotThrough.Equal(through) {
			t.Fatalf("after pass %d %s holds %d automatic history ranges, from %s to %s through %s; want the one range a first save queues, from %s to %s, through %s",
				pass, settings.DeployRepo, ranges, describeMoment(gotStart), describeMoment(gotEnd), describeMoment(gotThrough),
				describeMoment(&start), describeMoment(&end), describeMoment(&through))
		}
	}
}

func TestDeliveryChecksHistoryRetriesItsShortListing(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	clearQueuedCheckHistory(t, rig.pool)
	start := checksStart.Add(-2 * time.Hour)
	end := start.Add(time.Hour)
	queueCheckHistory(t, rig.pool, start, end, start)
	created := start.Add(time.Minute)
	done := start.Add(5 * time.Minute)
	rig.putChecksRun(7501, 1, created, created, &done)
	rig.putChecksRun(7502, 1, created, created, &done)
	rig.github.listOnly(1)
	rig.reconcile.backfillChecks(t, checksStart)
	if _, _, through, _ := checkHistoryBounds(t, rig.pool); !through.Equal(start) {
		t.Fatalf("a listing returned 1 of 2 runs, history through %s, want %s", through, start)
	}
	if ids := storedRunIDs(t, rig.reconcile); len(ids) != 0 {
		t.Fatalf("a short listing stored runs %v, want no runs", ids)
	}
	rig.github.listOnly(0)
	rig.reconcile.backfillChecks(t, checksStart)
	if _, _, through, _ := checkHistoryBounds(t, rig.pool); !through.Equal(end) {
		t.Fatalf("the complete retry advanced through %s, want %s", through, end)
	}
	rig.requireFinalJobsProof(7501)
	rig.requireFinalJobsProof(7502)
}

func TestDeliveryChecksHistoryCapsGitHubRequestsAndResumes(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	clearQueuedCheckHistory(t, rig.pool)
	start := checksStart.Add(-2 * time.Hour)
	end := start.Add(time.Hour)
	queueCheckHistory(t, rig.pool, start, end, start)
	created := start.Add(time.Minute)
	done := start.Add(5 * time.Minute)
	const firstID, lastID = 7601, 7805
	for id := int64(firstID); id <= lastID; id++ {
		rig.putChecksRun(id, 1, created, created, &done)
	}
	rig.reconcile.backfillChecks(t, checksStart)
	if asked := len(rig.github.takeServed()); asked != 200 {
		t.Fatalf("the first pass sent %d GitHub requests, want the cap of 200", asked)
	}
	if _, _, through, _ := checkHistoryBounds(t, rig.pool); !through.Equal(start) {
		t.Fatalf("a capped pass advanced history through %s, want %s", through, start)
	}
	rig.reconcile.backfillChecks(t, checksStart)
	if _, _, through, _ := checkHistoryBounds(t, rig.pool); !through.Equal(end) {
		t.Fatalf("the pass that finished the hour advanced through %s, want %s", through, end)
	}
	rig.requireFinalJobsProof(firstID)
	rig.requireFinalJobsProof(lastID)
}

// TestDeliveryChecksARunThatCrossesTheRollIsReadOnceAtItsNewAttempt: the previous build's
// five-minute listing stored attempt 1 of a PR-checks run completed, with its jobs and proof and
// no order columns. A rerun starts during the roll, and this build's intake takes attempt 2's
// envelopes: the in_progress envelope stores attempt 2 running from its payload and reads nothing;
// a stale listing of attempt 1 by the previous build, written next, changes nothing; the completed
// envelope stores attempt 2 completed and reads that attempt's jobs once, by number, and no run.
// The previous build's listing of attempt 2 completed then finds its final proof and reads nothing.
// The completed envelope writes the one accepted line.
func TestDeliveryChecksARunThatCrossesTheRollIsReadOnceAtItsNewAttempt(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	var records logtest.Recorder
	tuningFor(t).log = slog.New(&records)
	const id = 7001
	created := checksStart.Add(-3 * time.Hour)
	firstStart, firstDone := created.Add(time.Minute), created.Add(10*time.Minute)
	secondStart, secondDone := created.Add(30*time.Minute), created.Add(50*time.Minute)

	rig.putChecksRun(id, 1, created, firstStart, &firstDone)
	firstListed := fetchedOf(t, rig.github.answerOf(id))
	if err := rig.previousBuildPoll(firstListed, nil); err != nil {
		t.Fatalf("store attempt 1 as the previous build's listing does: %v", err)
	}
	rig.github.take()
	rig.requireCompleted(id, 1, firstDone)

	rig.putChecksRun(id, 2, created, secondStart, nil)
	requireAsked(t, "the intake's handling of attempt 2's in_progress envelope", rig.relayEnvelope(id, 2, "in_progress"))
	stored, found := readStoredRun(t, rig.ctx, rig.pool, rig.settings.DeployRepo, id)
	if !found || stored.run.RunAttempt == nil || *stored.run.RunAttempt != 2 || stored.run.CompletedAt != nil || !stored.run.StartedAt.Equal(secondStart) {
		t.Fatalf("after attempt 2's in_progress envelope run %d is stored as %+v (found %v), want attempt 2 running since %s",
			id, stored.run, found, describeMoment(&secondStart))
	}
	running := cutRunRow(t, rig.ctx, rig.pool, rig.settings.DeployRepo, id)
	if err := rig.previousBuildPoll(firstListed, nil); err != nil {
		t.Fatalf("write the previous build's stale listing of attempt 1: %v", err)
	}
	requireAsked(t, "the previous build's stale listing of attempt 1", rig.github.take())
	if after := cutRunRow(t, rig.ctx, rig.pool, rig.settings.DeployRepo, id); after != running {
		t.Fatalf("the previous build's stale listing of attempt 1 changed run %d from\n%s\nto\n%s\nwant attempt 2 running kept", id, running, after)
	}

	rig.putChecksRun(id, 2, created, secondStart, &secondDone)
	requireAsked(t, "the intake's handling of attempt 2's completed envelope", rig.relayEnvelope(id, 2, "completed"),
		fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/2/jobs", rig.settings.DeployRepo, id))
	rig.requireCompleted(id, 2, secondDone)

	secondListed := fetchedOf(t, rig.github.answerOf(id))
	skip, err := ListRunIDsSkippingJobs(rig.ctx, rig.pool, rig.settings.DeployRepo, []FetchedRun{secondListed})
	if err != nil {
		t.Fatalf("the previous build's skip set for run %d: %v", id, err)
	}
	if err := rig.previousBuildPoll(secondListed, skip); err != nil {
		t.Fatalf("write the previous build's listing of attempt 2 completed: %v", err)
	}
	requireAsked(t, "the previous build's listing of attempt 2 completed", rig.github.take())
	rig.requireCompleted(id, 2, secondDone)
	if lines := cutAcceptedLines(&records); lines != 1 {
		t.Fatalf("the run across the roll wrote %d %q lines, want the completed envelope's one", lines, acceptedRelayLine)
	}
}

// TestDeliveryChecksAnUnorderedSameAttemptWriteKeepsTheOrderedRunningAttempt (T rule 3): this
// build's intake stored attempt 2 of a PR-checks run running from its in_progress envelope, which
// orders the row. A writer that does not order snapshots then writes a queued snapshot of the same
// attempt, which carries the start of attempt 1: the previous build's five-minute listing (its
// not-older guard lets a running attempt be written again) and the release before's (no guard).
// delivery_runs_keep_newer_check_run skips that write: the row keeps every column, and no jobs are
// read.
func TestDeliveryChecksAnUnorderedSameAttemptWriteKeepsTheOrderedRunningAttempt(t *testing.T) {
	t.Parallel()
	const id = 7101
	created := checksStart.Add(-2 * time.Hour)
	firstStart, secondStart := created.Add(time.Minute), created.Add(40*time.Minute)
	for _, row := range []struct {
		name  string
		write func(rig *checksRig, run FetchedRun) error
	}{
		{name: "the previous build's five-minute listing", write: func(rig *checksRig, run FetchedRun) error {
			return rig.previousBuildPoll(run, nil)
		}},
		{name: "the release before's five-minute listing", write: func(rig *checksRig, run FetchedRun) error {
			return rig.releaseBefore().storeListedCheckRun(rig.ctx, run, nil)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newChecksRig(t)
			rig.putChecksRun(id, 2, created, secondStart, nil)
			requireAsked(t, "the intake's handling of attempt 2's in_progress envelope", rig.relayEnvelope(id, 2, "in_progress"))
			stored, found := readStoredRun(t, rig.ctx, rig.pool, rig.settings.DeployRepo, id)
			if !found || stored.run.RunAttempt == nil || *stored.run.RunAttempt != 2 || stored.run.CompletedAt != nil || !stored.run.StartedAt.Equal(secondStart) {
				t.Fatalf("after attempt 2's in_progress envelope run %d is stored as %+v (found %v), want attempt 2 running since %s",
					id, stored.run, found, describeMoment(&secondStart))
			}
			ordered := cutRunRow(t, rig.ctx, rig.pool, rig.settings.DeployRepo, id)

			queued, _ := checksRunAnswer(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, id, 2, created, firstStart, nil)
			queued["status"], queued["updated_at"] = "queued", formatWindowBound(secondStart.Add(-time.Minute))
			if err := row.write(rig, fetchedOf(t, queued)); err != nil {
				t.Fatalf("write the queued snapshot of attempt 2 as %s does: %v", row.name, err)
			}
			requireAsked(t, row.name+"'s write of the queued snapshot", rig.github.take())
			if after := cutRunRow(t, rig.ctx, rig.pool, rig.settings.DeployRepo, id); after != ordered {
				t.Fatalf("%s's queued snapshot of attempt 2 changed run %d from\n%s\nto\n%s\nwant every column kept: the row is ordered and the write names no order",
					row.name, id, ordered, after)
			}
		})
	}
}

// TestDeliveryChecksTheUnorderedCompletionOfTheOrderedRunningAttemptIsKept (T rule 3, its one
// exception): this build's intake stored attempt 2 of a PR-checks run running from its in_progress
// envelope. The previous build's five-minute listing then lists attempt 2 completed: its write
// completes the attempt the row holds running, so delivery_runs_keep_newer_check_run keeps it and
// clears the order columns, and that listing reads the attempt's jobs. The attempt's completed
// envelope, at the stored completion, then orders the row again, writes the accepted line and
// reads the attempt's jobs by number.
func TestDeliveryChecksTheUnorderedCompletionOfTheOrderedRunningAttemptIsKept(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	var records logtest.Recorder
	tuningFor(t).log = slog.New(&records)
	const id = 7151
	repo := rig.settings.DeployRepo
	created := checksStart.Add(-2 * time.Hour)
	start, done := created.Add(time.Minute), created.Add(20*time.Minute)
	jobs := fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/2/jobs", repo, id)

	rig.putChecksRun(id, 2, created, start, nil)
	requireAsked(t, "the intake's handling of attempt 2's in_progress envelope", rig.relayEnvelope(id, 2, "in_progress"))
	if status, _ := storedRunOrder(t, rig.ctx, rig.pool, repo, id); status == nil || *status != "in_progress" {
		t.Fatalf("after attempt 2's in_progress envelope run %d holds run_status %s, want in_progress", id, describeStatus(status))
	}

	rig.putChecksRun(id, 2, created, start, &done)
	if err := rig.previousBuildPoll(fetchedOf(t, rig.github.answerOf(id)), nil); err != nil {
		t.Fatalf("write the previous build's listing of attempt 2 completed: %v", err)
	}
	requireAsked(t, "the previous build's listing of attempt 2 completed", rig.github.take(), jobs)
	rig.requireCompleted(id, 2, done)
	if status, updated := storedRunOrder(t, rig.ctx, rig.pool, repo, id); status != nil || updated != nil {
		t.Fatalf("after the previous build's completion run %d holds run_status %s and run_updated_at %s, want both cleared",
			id, describeStatus(status), describeMoment(updated))
	}

	requireAsked(t, "the intake's handling of attempt 2's completed envelope", rig.relayEnvelope(id, 2, "completed"), jobs)
	rig.requireCompleted(id, 2, done)
	status, updated := storedRunOrder(t, rig.ctx, rig.pool, repo, id)
	if lines := cutAcceptedLines(&records); status == nil || *status != "completed" || updated == nil || !updated.Equal(done) || lines != 1 {
		t.Fatalf("after attempt 2's completed envelope run %d holds run_status %s, run_updated_at %s and %d accepted lines; want completed at %s and one line",
			id, describeStatus(status), describeMoment(updated), lines, describeMoment(&done))
	}
}

// TestDeliveryChecksTheReleaseBeforeCannotLowerOrReopenACompletedAttempt (T rules 1 and 2): the
// release before, whose run write has no guard, stores attempt 3 of a PR-checks run completed, then
// a delayed snapshot of attempt 2 completed and a queued snapshot of attempt 3.
// delivery_runs_keep_newer_check_run skips both writes: the row stays completed attempt 3, every
// column as it was.
func TestDeliveryChecksTheReleaseBeforeCannotLowerOrReopenACompletedAttempt(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	before := rig.releaseBefore()
	const id = 7201
	repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	created := checksStart.Add(-4 * time.Hour)
	secondStart, secondDone := created.Add(20*time.Minute), created.Add(30*time.Minute)
	thirdStart, thirdDone := created.Add(40*time.Minute), created.Add(50*time.Minute)
	third, _ := checksRunAnswer(repo, path, id, 3, created, thirdStart, &thirdDone)
	second, _ := checksRunAnswer(repo, path, id, 2, created, secondStart, &secondDone)
	queued, _ := checksRunAnswer(repo, path, id, 3, created, secondStart, nil)
	queued["status"], queued["updated_at"] = "queued", formatWindowBound(thirdStart.Add(-time.Minute))

	if err := before.upsertRun(rig.ctx, StoredRun(repo, DeliveryRunKindPRChecks, fetchedOf(t, third))); err != nil {
		t.Fatalf("store attempt 3 completed as the release before does: %v", err)
	}
	completed := cutRunRow(t, rig.ctx, rig.pool, repo, id)
	for _, write := range []struct {
		name string
		run  map[string]any
	}{
		{name: "a delayed snapshot of attempt 2 completed (rule 1)", run: second},
		{name: "a queued snapshot of attempt 3 (rule 2)", run: queued},
	} {
		if err := before.upsertRun(rig.ctx, StoredRun(repo, DeliveryRunKindPRChecks, fetchedOf(t, write.run))); err != nil {
			t.Fatalf("write %s as the release before does: %v", write.name, err)
		}
		if after := cutRunRow(t, rig.ctx, rig.pool, repo, id); after != completed {
			t.Fatalf("the release before's write of %s changed run %d from\n%s\nto\n%s\nwant completed attempt 3 kept", write.name, id, completed, after)
		}
	}
}

// TestDeliveryChecksAnEnvelopeCompletionAtTheStoredCompletionOrdersTheRow (equal completion): the
// previous build's five-minute listing stored attempt 1 of a PR-checks run completed, with no order
// columns. The attempt's completed envelope, whose updated_at is the stored completion, stores
// run_status completed and run_updated_at at that completion, writes the accepted line and reads
// the attempt's jobs by number. The row is then ordered: the previous build's later snapshot of the
// same attempt, which names another start, changes nothing. The control's envelope names a
// completion a minute before the stored one: it writes no order and no line, and the previous
// build's snapshot then replaces the start, as an unordered row allows.
func TestDeliveryChecksAnEnvelopeCompletionAtTheStoredCompletionOrdersTheRow(t *testing.T) {
	t.Parallel()
	const id = 7301
	created := checksStart.Add(-time.Hour)
	start, done := created.Add(time.Minute), created.Add(20*time.Minute)
	for _, row := range []struct {
		name     string
		envelope time.Time
		ordered  bool
	}{
		{name: "an envelope at the stored completion", envelope: done, ordered: true},
		{name: "control: an envelope a minute before the stored completion", envelope: done.Add(-time.Minute)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newChecksRig(t)
			var records logtest.Recorder
			tuningFor(t).log = slog.New(&records)
			repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
			rig.putChecksRun(id, 1, created, start, &done)
			if err := rig.previousBuildPoll(fetchedOf(t, rig.github.answerOf(id)), nil); err != nil {
				t.Fatalf("store attempt 1 completed as the previous build's listing does: %v", err)
			}
			rig.github.take()
			if status, updated := storedRunOrder(t, rig.ctx, rig.pool, repo, id); status != nil || updated != nil {
				t.Fatalf("the previous build's write left run %d with run_status %s and run_updated_at %s, want neither", id, describeStatus(status), describeMoment(updated))
			}

			answer, jobs := checksRunAnswer(repo, path, id, 1, created, start, &done)
			answer["updated_at"] = formatWindowBound(row.envelope)
			rig.github.put(id, answer, jobs)
			rig.relayEnvelope(id, 1, "completed")
			status, updated := storedRunOrder(t, rig.ctx, rig.pool, repo, id)
			lines := cutAcceptedLines(&records)
			switch {
			case row.ordered && (status == nil || *status != "completed" || updated == nil || !updated.Equal(done) || lines != 1):
				t.Fatalf("after %s run %d holds run_status %s, run_updated_at %s and %d accepted lines; want completed at %s and one line",
					row.name, id, describeStatus(status), describeMoment(updated), lines, describeMoment(&done))
			case !row.ordered && (status != nil || updated != nil || lines != 0):
				t.Fatalf("after %s run %d holds run_status %s, run_updated_at %s and %d accepted lines; want no order and no line",
					row.name, id, describeStatus(status), describeMoment(updated), lines)
			}
			rig.requireCompleted(id, 1, done)

			later, _ := checksRunAnswer(repo, path, id, 1, created, start.Add(time.Minute), &done)
			if err := rig.previousBuildPoll(fetchedOf(t, later), map[int64]bool{id: true}); err != nil {
				t.Fatalf("write the previous build's later snapshot of attempt 1: %v", err)
			}
			stored, _ := readStoredRun(t, rig.ctx, rig.pool, repo, id)
			if kept := stored.run.StartedAt.Equal(start); kept != row.ordered {
				t.Fatalf("after the previous build's snapshot naming the start %s run %d starts at %s; want the stored start %s kept: %v",
					describeMoment(new(start.Add(time.Minute))), id, describeMoment(&stored.run.StartedAt), describeMoment(&start), row.ordered)
			}
		})
	}
}

// TestDeliveryChecksALaterAttemptReplacesACompletedAttempt: the intake stored attempt 2 of a
// PR-checks run completed from its envelope. Attempt 3's requested envelope stores attempt 3, not
// completed, from its payload, and reads nothing. A late copy of attempt 2's completion, in a new
// delivery, then changes nothing and reads nothing: attempt 3 is kept.
func TestDeliveryChecksALaterAttemptReplacesACompletedAttempt(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const id = 7401
	created := checksStart.Add(-2 * time.Hour)
	secondStart, secondDone := created.Add(10*time.Minute), created.Add(20*time.Minute)
	thirdStart := created.Add(40 * time.Minute)
	rig.putChecksRun(id, 2, created, secondStart, &secondDone)
	requireAsked(t, "the intake's handling of attempt 2's completed envelope", rig.relayEnvelope(id, 2, "completed"),
		fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/2/jobs", rig.settings.DeployRepo, id))
	rig.requireCompleted(id, 2, secondDone)
	secondAnswer, secondJobs := checksRunAnswer(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, id, 2, created, secondStart, &secondDone)

	rig.putChecksRun(id, 3, created, thirdStart, nil)
	requireAsked(t, "the intake's handling of attempt 3's requested envelope", rig.relayEnvelope(id, 3, "requested"))
	requireThird := func(when string) {
		t.Helper()
		stored, found := readStoredRun(t, rig.ctx, rig.pool, rig.settings.DeployRepo, id)
		if !found || stored.run.RunAttempt == nil || *stored.run.RunAttempt != 3 || stored.run.CompletedAt != nil || stored.run.Conclusion != nil {
			t.Fatalf("%s run %d is stored as %+v (found %v), want attempt 3, not completed", when, id, stored.run, found)
		}
	}
	requireThird("after attempt 3's requested envelope")

	rig.github.put(id, secondAnswer, secondJobs)
	requireAsked(t, "the intake's handling of a late copy of attempt 2's completion", rig.relayEnvelopeAs("late-copy", id, 2, "completed"))
	requireThird("after a late copy of attempt 2's completion")
}

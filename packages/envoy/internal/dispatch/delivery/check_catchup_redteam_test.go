package delivery

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func redTeamJob(run int64, attempt, n int, name string, done *time.Time) map[string]any {
	status, conclusion, completed := "in_progress", any(nil), any(nil)
	if done != nil {
		status, conclusion, completed = "completed", "success", done.UTC().Format("2006-01-02T15:04:05Z")
	}
	return map[string]any{
		"id": run*100 + int64(attempt*10+n), "name": name, "run_attempt": attempt, "head_sha": fmt.Sprintf("%040x", run),
		"status": status, "conclusion": conclusion, "started_at": "2026-12-24T17:00:00Z", "completed_at": completed, "steps": []any{},
	}
}

func (r *checksRig) storedJobNames(id int64) []string {
	r.t.Helper()
	stored, _ := readStoredRun(r.t, r.ctx, r.pool, r.settings.DeployRepo, id)
	var names []string
	for _, job := range stored.jobs {
		names = append(names, job.Name)
	}
	slices.Sort(names)
	return names
}

func (r *checksRig) enumerationStopRecorded(requested time.Time) bool {
	r.t.Helper()
	var reason *string
	if err := r.pool.QueryRow(r.ctx, `select to_jsonb(c) ->> 'stop_reason' from delivery_check_catchups c where repo = $1 and requested_at = $2`,
		r.settings.DeployRepo, requested).Scan(&reason); err != nil {
		r.t.Fatalf("read the request's stop reason: %v", err)
	}
	return reason != nil && *reason != ""
}

func (r *checksRig) repositoryRead() string {
	return "GET /repos/" + r.settings.DeployRepo
}

func (r *checksRig) requireDeletedCount(when string, requested time.Time, want int) {
	r.t.Helper()
	var got *string
	if err := r.pool.QueryRow(r.ctx, `select to_jsonb(c) ->> 'deleted' from delivery_check_catchups c where repo = $1 and requested_at = $2`,
		r.settings.DeployRepo, requested).Scan(&got); err != nil {
		r.t.Fatalf("%s: read the deleted count of the request: %v", when, err)
	}
	if describeText(got) != strconv.Itoa(want) {
		r.t.Fatalf("%s: the request counts deleted %s, want %d: a run proved deleted is counted apart from the runs read and the runs unavailable",
			when, describeText(got), want)
	}
}

func (r *checksRig) requireDeletionReads(when string, requested time.Time, id int64, runStatus, repositoryStatus string) {
	r.t.Helper()
	var run, repository *string
	if err := r.pool.QueryRow(r.ctx, `select to_jsonb(g) ->> 'run_read_status', to_jsonb(g) ->> 'repository_read_status'
		from delivery_check_catchup_gaps g where repo = $1 and requested_at = $2 and run_id = $3`,
		r.settings.DeployRepo, requested, id).Scan(&run, &repository); err != nil {
		r.t.Fatalf("%s: read the recorded reads of the gap of run %d: %v", when, id, err)
	}
	if describeText(run) != runStatus || describeText(repository) != repositoryStatus {
		r.t.Fatalf("%s: the gap of run %d records the run's read as %s and the repository's read as %s, want %s and %s: a 404 is judged only with both responses of its pass recorded",
			when, id, describeText(run), describeText(repository), runStatus, repositoryStatus)
	}
}

func (r *checksRig) checkCatchupGate() (bool, map[string]any, string) {
	r.t.Helper()
	request, err := NewestCheckCatchup(r.ctx, r.pool, r.settings.DeployRepo)
	if err != nil {
		r.t.Fatalf("read the newest check catch-up as the settings routes answer it: %v", err)
	}
	raw, err := json.Marshal(request.ScopedTo(r.settings))
	if err != nil {
		r.t.Fatalf("encode the check catch-up answer: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		r.t.Fatalf("decode the check catch-up answer %s: %v", raw, err)
	}
	passes := fields != nil && fields["reread_proved"] == true && fields["enumerated_at"] != nil &&
		fields["open"] == float64(0) && fields["unavailable"] == float64(0) && fields["stop_reason"] == nil
	return passes, fields, string(raw)
}

func TestDeliveryCheckCatchUpRereadProvesDeletedAPathlessLegacyRunGitHubDeletedBeforeListing(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const legacy = 70011
	repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	created := checksStart.Add(-30 * time.Minute)
	running, _ := checksRunAnswer(repo, path, legacy, 1, created, created.Add(time.Minute), nil)
	rig.github.put(legacy, running, nil)
	if err := rig.releaseBefore().upsertRun(rig.ctx, StoredRun(repo, DeliveryRunKindPRChecks, fetchedOf(t, running))); err != nil {
		t.Fatalf("store run %d running as the release before does: %v", legacy, err)
	}
	if _, err := rig.pool.Exec(rig.ctx, `update delivery_runs set workflow_path = null where repo = $1 and run_id = $2`, repo, legacy); err != nil {
		t.Fatalf("leave run %d with no workflow path as an earlier writer did: %v", legacy, err)
	}
	rig.github.remove(legacy)
	requested := checksStart.Add(-time.Minute)
	rig.requestRereadProved(requested, legacy)

	rig.catchUp(checksStart)
	if !rig.gapKept(requested, legacy) {
		t.Fatalf("the reread kept no gap of run %d, a running kind='pr_checks' row with no workflow path that GitHub deleted before the listing; want a gap: a run the old poll's window held must be read or proved deleted", legacy)
	}
	rig.requireGap("after the reread request's pass", requested, legacy, "deleted", "", 1)
	rig.requireDeletionReads("after the reread request's pass", requested, legacy, "404", "200")
	rig.requireOutcomes("after the reread request's pass", requested, 0, 0, 0)
	rig.requireDeletedCount("after the reread request's pass", requested, 1)
}

func TestDeliveryCheckCatchUpRereadProvesDeletedADeployRowOfThePRChecksWorkflowGitHubDeletedBeforeListing(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const deployRow = 70012
	repo, workflowA := rig.settings.DeployRepo, rig.settings.DeployWorkflowPath
	created, done := checksStart.Add(-35*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putPushRun(deployRow, workflowA, created, &done)
	rig.relayEnvelope(deployRow, 1, "completed")
	if stored, found := readStoredRun(t, rig.ctx, rig.pool, repo, deployRow); !found || stored.run.Kind != DeliveryRunKindDeploy {
		t.Fatalf("control: run %d is stored as a %s run (found %v), want the deploy run the intake stored", deployRow, stored.run.Kind, found)
	}
	switched := rig.settings
	switched.PRChecksWorkflowPath, switched.DeployWorkflowPath = workflowA, ".github/workflows/release.yml"
	rig.saveSettings("make workflow A the PR-checks workflow and another the deploy workflow", switched)
	rig.github.remove(deployRow)
	requested := checksStart.Add(-time.Minute)
	rig.requestRereadProved(requested, deployRow)

	rig.catchUp(checksStart)
	if !rig.gapKept(requested, deployRow) {
		t.Fatalf("the reread kept no gap of run %d, a completed deploy row of the workflow now named for PR checks that GitHub deleted before the listing; want a gap: a run the old poll's window held must be read or proved deleted", deployRow)
	}
	rig.requireGap("after the reread request's pass", requested, deployRow, "deleted", "", 1)
	rig.requireDeletionReads("after the reread request's pass", requested, deployRow, "404", "200")
	rig.requireOutcomes("after the reread request's pass", requested, 0, 0, 0)
	rig.requireDeletedCount("after the reread request's pass", requested, 1)
}

func (r *checksRig) storeARunGitHubDeletedBeforeTheReread(id int64) (requested, done time.Time) {
	r.t.Helper()
	created := checksStart.Add(-30 * time.Minute)
	done = checksStart.Add(-20 * time.Minute)
	r.putChecksRun(id, 1, created, created.Add(time.Minute), &done)
	r.storeAsThePoll(id)
	r.github.remove(id)
	requested = checksStart.Add(-time.Minute)
	r.requestRereadProved(requested, id)
	return requested, done
}

func TestDeliveryCheckCatchUpRereadPassesTheGateOverARunProvedDeleted(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const deleted = 70081
	requested, done := rig.storeARunGitHubDeletedBeforeTheReread(deleted)

	asked := rig.catchUp(checksStart)
	rig.requireGap("after the reread request's pass", requested, deleted, "deleted", "", 1)
	rig.requireDeletionReads("after the reread request's pass", requested, deleted, "404", "200")
	rig.requireOutcomes("after the reread request's pass", requested, 0, 0, 0)
	rig.requireDeletedCount("after the reread request's pass", requested, 1)
	if i := slices.Index(asked, rig.runRead(deleted)); i < 0 || i+1 >= len(asked) || asked[i+1] != rig.repositoryRead() {
		t.Fatalf("the reread request's pass asked GitHub %v, want the run's read by its id followed at once by the repository's read in the same pass", asked)
	}
	if passes, fields, raw := rig.checkCatchupGate(); !passes || fields["deleted"] != float64(1) {
		t.Fatalf("the settings routes answer the reread as %s; want it to pass the gate (enumerated, open 0, unavailable 0, no stop_reason) with deleted 1: a run proved deleted needs no read", raw)
	}
	rig.requireCompleted(deleted, 1, done)
}

func TestDeliveryCheckCatchUpRereadCountsARunWhoseRepositoryReadFailsAsUnavailable(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const deleted = 70082
	requested, _ := rig.storeARunGitHubDeletedBeforeTheReread(deleted)
	rig.github.answerRepositoryWith(http.StatusInternalServerError)

	rig.catchUp(checksStart)
	rig.requireGap("after the reread request's pass", requested, deleted, "unavailable", "run_not_found", 1)
	rig.requireDeletionReads("after the reread request's pass", requested, deleted, "404", "500")
	rig.requireOutcomes("after the reread request's pass", requested, 0, 0, 1)
	rig.requireDeletedCount("after the reread request's pass", requested, 0)
	if passes, _, raw := rig.checkCatchupGate(); passes {
		t.Fatalf("the settings routes answer the reread as %s, which passes the gate; want it blocked: a 404 proves no deletion while the repository's read in the same pass fails", raw)
	}
}

func TestDeliveryCheckCatchUpCarriesTheOwedGapOfAnEarlierRequestIntoTheNewest(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const owed = 70401
	first, _ := rig.storeARunGitHubDeletedBeforeTheReread(owed)
	rig.github.answerRepositoryWith(http.StatusInternalServerError)
	rig.catchUp(checksStart)
	rig.requireGap("control: after the first request's pass", first, owed, "unavailable", "run_not_found", 1)

	scope := runsStepScope(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, rig.settings.Production())
	if err := RecordReconcileProgress(rig.ctx, rig.pool, checksRunsStep, scope, checksStart.Add(50*time.Minute)); err != nil {
		t.Fatalf("move the poll's cursor past run %d's creation: %v", owed, err)
	}
	rig.github.answerRepositoryWith(http.StatusOK)
	newest := checksStart.Add(55 * time.Minute)
	rig.request(newest)
	rig.catchUp(checksStart.Add(time.Hour))
	if !rig.gapKept(newest, owed) {
		t.Fatalf("the newest request, whose window starts after run %d's creation, kept no gap of it, which the request at %s left unavailable; want it carried: a newer request may not drop a run an earlier one still owes",
			owed, first.Format(time.RFC3339))
	}
	rig.requireGap("after the newest request's pass", newest, owed, "deleted", "", 1)
}

func TestDeliveryCheckCatchUpRereadBoundToANewerRunStillReadsAnOlderRunOfThePollsWindow(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const older, newer = 70021, 70022
	olderCreated, newerCreated := checksStart.Add(-50*time.Minute), checksStart.Add(-30*time.Minute)
	rig.putChecksRun(older, 1, olderCreated, olderCreated.Add(time.Minute), nil)
	rig.storeAsThePoll(older)
	newerDone := newerCreated.Add(5 * time.Minute)
	rig.putChecksRun(newer, 1, newerCreated, newerCreated.Add(time.Minute), &newerDone)
	rig.storeAsThePoll(newer)
	olderDone := checksStart.Add(-5 * time.Minute)
	rig.putChecksRun(older, 1, olderCreated, olderCreated.Add(time.Minute), &olderDone)
	requested := checksStart.Add(-time.Minute)
	rig.requestRereadProved(requested, newer)

	rig.catchUp(checksStart)
	if !rig.gapKept(requested, older) {
		t.Fatalf("the reread bound to run %d (created %s) kept no gap of run %d, created %s inside the old poll's window and completed during the roll; want it read: the lower bound may not be later than the old poll's floor",
			newer, newerCreated.Format(time.RFC3339), older, olderCreated.Format(time.RFC3339))
	}
	rig.requireCompleted(older, 1, olderDone)
}

func TestDeliveryCheckCatchUpBoundsAnOrdinaryRequestByTheCursorAtRequestTime(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)
	scope := runsStepScope(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, rig.settings.Production())
	if err := RecordReconcileProgress(rig.ctx, rig.pool, checksRunsStep, scope, checksStart.Add(-2*time.Minute)); err != nil {
		t.Fatalf("move the poll's cursor after the request: %v", err)
	}

	asked := rig.catchUp(checksStart)
	if len(asked) == 0 {
		t.Fatalf("the request's pass asked GitHub nothing, want a listing from the cursor at request time")
	}
	since, listed := listingFrom(t, asked[0])
	if want := checksStart.Add(-70 * time.Minute); !listed || !since.Equal(want) {
		t.Fatalf("the request's first listing is %q (since %s), want a listing since %s: the bound is the cursor when the request was recorded, not when it was first processed",
			asked[0], since.Format(time.RFC3339), want.Format(time.RFC3339))
	}
}

func TestDeliveryCheckCatchUpTreatsACompletedRunWithAnUnfetchableMarkAndNoProofAsAGap(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const marked = 70041
	repo := rig.settings.DeployRepo
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(marked, 1, created, created.Add(time.Minute), &done)
	rig.storeAsThePoll(marked)
	if _, err := rig.pool.Exec(rig.ctx, `delete from delivery_run_jobs where repo = $1 and run_id = $2`, repo, marked); err != nil {
		t.Fatalf("drop run %d's jobs: %v", marked, err)
	}
	if _, err := rig.pool.Exec(rig.ctx, `update delivery_runs set jobs_final_attempt = null, jobs_complete = false,
		jobs_unfetchable_at = now(), jobs_unfetchable_reason = 'jobs listing answered 404', jobs_unfetchable_attempt = 1, jobs_unfetchable_attempt_at = now()
		where repo = $1 and run_id = $2`, repo, marked); err != nil {
		t.Fatalf("mark run %d's jobs unfetchable with no final jobs proof: %v", marked, err)
	}
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	rig.catchUp(checksStart)
	if !rig.gapKept(requested, marked) {
		t.Fatalf("the ordinary request kept no gap of run %d, completed with a jobs-unfetchable mark and no final jobs proof; want a gap: the mark is no proof the run's jobs were read", marked)
	}
}

func TestDeliveryCheckCatchUpStoresExactlyTheNumberedJobsOfTheNewAttempt(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const rerun = 70051
	repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	created := checksStart.Add(-30 * time.Minute)
	firstDone := created.Add(5 * time.Minute)
	first, _ := checksRunAnswer(repo, path, rerun, 1, created, created.Add(time.Minute), &firstDone)
	oldJobs := []map[string]any{redTeamJob(rerun, 1, 1, "lint", &firstDone), redTeamJob(rerun, 1, 2, "build", &firstDone)}
	rig.github.put(rerun, first, oldJobs)
	rig.storeAsThePoll(rerun)
	if got := rig.storedJobNames(rerun); !slices.Equal(got, []string{"build", "lint"}) {
		t.Fatalf("control: run %d holds jobs %v after the poll stored attempt 1, want [build lint]", rerun, got)
	}
	done := checksStart.Add(-10 * time.Minute)
	second, _ := checksRunAnswer(repo, path, rerun, 2, created, created.Add(10*time.Minute), &done)
	rig.github.put(rerun, second, []map[string]any{redTeamJob(rerun, 2, 1, "test", &done)})
	rig.github.putAttemptJobs(rerun, 1, oldJobs)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	rig.catchUp(checksStart)
	if got := rig.storedJobNames(rerun); !slices.Equal(got, []string{"test"}) {
		t.Fatalf("run %d holds jobs %v after attempt 2's numbered listing answered exactly [test]; want exactly [test]: names of an older attempt may not stay in the proof", rerun, got)
	}
	rig.requireFinalJobsProof(rerun)
}

func TestDeliveryCheckCatchUpWritesAnEmptyJobsProofForANewAttemptWithNoJobs(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const rerun = 70052
	repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	created := checksStart.Add(-30 * time.Minute)
	firstDone := created.Add(5 * time.Minute)
	first, _ := checksRunAnswer(repo, path, rerun, 1, created, created.Add(time.Minute), &firstDone)
	oldJobs := []map[string]any{redTeamJob(rerun, 1, 1, "lint", &firstDone), redTeamJob(rerun, 1, 2, "build", &firstDone)}
	rig.github.put(rerun, first, oldJobs)
	rig.storeAsThePoll(rerun)
	if got := rig.storedJobNames(rerun); !slices.Equal(got, []string{"build", "lint"}) {
		t.Fatalf("control: run %d holds jobs %v after the poll stored attempt 1, want [build lint]", rerun, got)
	}
	done := checksStart.Add(-10 * time.Minute)
	second, _ := checksRunAnswer(repo, path, rerun, 2, created, created.Add(10*time.Minute), &done)
	rig.github.put(rerun, second, []map[string]any{})
	rig.github.putAttemptJobs(rerun, 1, oldJobs)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	rig.catchUp(checksStart)
	stored, _ := readStoredRun(t, rig.ctx, rig.pool, repo, rerun)
	if got := rig.storedJobNames(rerun); len(got) != 0 || stored.proof == nil || *stored.proof != 2 {
		t.Fatalf("run %d holds jobs %v and the final jobs proof of attempt %s after attempt 2's numbered listing answered total_count 0; want no job and attempt 2's proof: an empty attempt must replace the old names before its gap closes",
			rerun, got, describeCount(stored.proof))
	}
}

func TestDeliveryCheckCatchUpRefusesAListingOfRunsWithNoTotalCount(t *testing.T) {
	t.Parallel()
	for _, body := range []string{`{}`, `{"workflow_runs": []}`} {
		t.Run(body, func(t *testing.T) {
			t.Parallel()
			rig := newChecksRig(t)
			rig.github.answerListingBody(body)
			requested := checksStart.Add(-time.Minute)
			rig.request(requested)

			rig.catchUp(checksStart)
			rig.requireUnenumerated("after a listing that answered 200 with "+body, requested)
		})
	}
}

func TestDeliveryCheckCatchUpRefusesAnEmptyCountedPageThatLinksANextPage(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	rig.github.answerListingBody(`{"total_count": 0, "workflow_runs": []}`)
	rig.github.linkNextListingPage()
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	rig.catchUp(checksStart)
	rig.requireUnenumerated("after an empty page with total_count 0 and a next link", requested)
}

func TestDeliveryCheckCatchUpCountsARunTheSplitParentNamedThatIsDeletedBeforeItsChildren(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	created := checksStart.Add(-40 * time.Minute)
	const first = 70061
	vanishing := int64(first)
	for n := range int64(checkCatchupWindowRuns + 1) {
		id := first + n
		at := created.Add(time.Duration(n) * time.Second)
		run, jobs := checksRunAnswer(repo, path, id, 1, at, at, nil)
		rig.github.put(id, run, jobs)
	}
	parentRead := false
	rig.github.answerListingsBy(func(since, until time.Time) (int, int) {
		if parentRead {
			rig.github.removeLocked(vanishing)
		}
		parentRead = true
		return 0, 0
	})
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	rig.catchUp(checksStart)
	if !rig.gapKept(requested, vanishing) {
		t.Fatalf("the request kept no gap of run %d, which the split's parent page named and GitHub deleted before the child windows were read; want it counted unavailable", vanishing)
	}
}

func TestDeliveryCheckCatchUpReadsARunWithAFractionalCreationAtTheListingsUpperEdge(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const fractional = 70071
	repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	requested := checksStart.Add(-time.Minute + 700*time.Millisecond)
	created := requested.Add(-400 * time.Millisecond)
	run, jobs := checksRunAnswer(repo, path, fractional, 1, created, created, nil)
	run["created_at"] = created.UTC().Format("2006-01-02T15:04:05.000Z")
	rig.github.put(fractional, run, jobs)
	rig.request(requested)

	rig.catchUp(checksStart)
	if !rig.gapKept(requested, fractional) {
		t.Fatalf("the request kept no gap of run %d, created %s, after its last whole second and before the request at %s; want it read: a fraction may not fall between the listing's upper edge and the request",
			fractional, run["created_at"], requested.Format(time.RFC3339))
	}
}

func TestDeliveryCheckCatchUpResumesInsideAWindowThatCannotBeHalved(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	created := checksStart.Add(-30 * time.Minute)
	const first, count = 70100, 1100
	for n := range int64(count) {
		run, jobs := checksRunAnswer(repo, path, first+n, 1, created, created, nil)
		rig.github.put(first+n, run, jobs)
	}
	rig.github.pageListings(10)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	for pass := range 3 {
		rig.catchUp(checksStart.Add(time.Duration(pass) * time.Minute))
	}
	got := newestCatchUpRequest(t, rig.ctx, rig.pool, repo)
	if got.enumeratedAt == nil && !rig.enumerationStopRecorded(requested) {
		t.Fatalf("after 3 passes over a one-second window of %d runs listed 10 to a page, the request is %s: neither enumerated nor stopped with a recorded reason; want progress across passes or a recorded stop, never pending forever", count, got)
	}
}

func (r *checksRig) storeARunWithALongJobsListing(id int64, count int) (requested time.Time, names []string) {
	r.t.Helper()
	repo, path := r.settings.DeployRepo, r.settings.PRChecksWorkflowPath
	created := checksStart.Add(-30 * time.Minute)
	r.putChecksRun(id, 1, created, created.Add(time.Minute), nil)
	r.storeAsThePoll(id)
	done := checksStart.Add(-10 * time.Minute)
	run, _ := checksRunAnswer(repo, path, id, 1, created, created.Add(time.Minute), &done)
	var jobs []map[string]any
	for n := range count {
		name := fmt.Sprintf("job-%03d", n)
		jobs = append(jobs, redTeamJob(id, 1, n+1, name, &done))
		names = append(names, name)
	}
	r.github.put(id, run, jobs)
	r.github.pageJobs(1)
	requested = checksStart.Add(-time.Minute)
	r.request(requested)
	r.github.takeServed()
	return requested, names
}

func jobsPagesServed(t *testing.T, served []string, jobsPath string) map[int]int {
	t.Helper()
	pages := map[int]int{}
	for _, request := range served {
		path, query, _ := strings.Cut(request, "?")
		if path != jobsPath {
			continue
		}
		values, err := url.ParseQuery(query)
		if err != nil {
			t.Fatalf("read the query of %s: %v", request, err)
		}
		page := 1
		if text := values.Get("page"); text != "" {
			if page, err = strconv.Atoi(text); err != nil {
				t.Fatalf("read the page of %s: %v", request, err)
			}
		}
		pages[page]++
	}
	return pages
}

func (r *checksRig) gapOutcome(requested time.Time, id int64) (outcome, reason *string) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.ctx, `select outcome, reason from delivery_check_catchup_gaps where repo = $1 and requested_at = $2 and run_id = $3`,
		r.settings.DeployRepo, requested, id).Scan(&outcome, &reason); err != nil {
		r.t.Fatalf("read the gap of run %d: %v", id, err)
	}
	return outcome, reason
}

func (r *checksRig) requireInProgress(when string, requested time.Time, want int) {
	r.t.Helper()
	var got *string
	if err := r.pool.QueryRow(r.ctx, `select to_jsonb(c) ->> 'in_progress' from delivery_check_catchups c where repo = $1 and requested_at = $2`,
		r.settings.DeployRepo, requested).Scan(&got); err != nil {
		r.t.Fatalf("%s: read the in_progress count of the request: %v", when, err)
	}
	if describeText(got) != strconv.Itoa(want) {
		r.t.Fatalf("%s: the request counts in_progress %s, want %d: a gap whose numbered jobs listing is partway is owed work, counted in progress",
			when, describeText(got), want)
	}
}

func TestDeliveryCheckCatchUpResumesAJobsListingAcrossPassesReadingEachPageOnce(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const long, count = 70201, 250
	requested, names := rig.storeARunWithALongJobsListing(long, count)

	pages := map[int]int{}
	for pass := range 3 {
		rig.catchUp(checksStart.Add(time.Duration(pass) * time.Minute))
		for page, reads := range jobsPagesServed(t, rig.github.takeServed(), rig.attemptJobs(long, 1)) {
			pages[page] += reads
		}
		if pass == 2 {
			break
		}
		when := fmt.Sprintf("after pass %d over attempt 1's numbered jobs listing of %d jobs one to a page", pass+1, count)
		if outcome, reason := rig.gapOutcome(requested, long); outcome != nil {
			t.Fatalf("%s: the gap of run %d holds outcome %s (reason %s), want it open: a listing longer than one pass is owed work, resumed by the next pass",
				when, long, *outcome, describeText(reason))
		}
		rig.requireInProgress(when, requested, 1)
	}
	when := fmt.Sprintf("after 3 passes over attempt 1's numbered jobs listing of %d jobs one to a page", count)
	if got := rig.storedJobNames(long); !slices.Equal(got, names) {
		t.Fatalf("%s: run %d holds %d jobs, want exactly the %d the listing named", when, long, len(got), count)
	}
	for page := 1; page <= count; page++ {
		if pages[page] != 1 {
			t.Fatalf("%s: page %d was read %d times (pages read: %v); want each page read exactly once: a pass resumes the listing at the page after the last one recorded",
				when, page, pages[page], slices.Sorted(maps.Keys(pages)))
		}
	}
	if len(pages) != count {
		t.Fatalf("%s: pages %v were read, want exactly pages 1 to %d", when, slices.Sorted(maps.Keys(pages)), count)
	}
	rig.requireFinalJobsProof(long)
	rig.requireOutcomes(when, requested, 0, 1, 0)
	rig.requireInProgress(when, requested, 0)
}

func TestDeliveryCheckCatchUpRestartsAJobsListingOnceWhenItsCountChangesThenRecordsItUnknown(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const long, count = 70202, 150
	requested, _ := rig.storeARunWithALongJobsListing(long, count)

	rig.catchUp(checksStart)
	first := jobsPagesServed(t, rig.github.takeServed(), rig.attemptJobs(long, 1))
	if first[1] != 1 || len(first) < 2 || len(first) >= count {
		t.Fatalf("control: the first pass read pages %v of attempt 1's numbered jobs listing of %d jobs one to a page; want page 1 once and the listing left partway",
			slices.Sorted(maps.Keys(first)), count)
	}
	rig.requireInProgress("after the first pass", requested, 1)

	rig.github.countJobsMore(1)
	rig.catchUp(checksStart.Add(time.Minute))
	second := jobsPagesServed(t, rig.github.takeServed(), rig.attemptJobs(long, 1))
	if second[1] != 1 {
		t.Fatalf("after GitHub's count of attempt 1's jobs changed from %d to %d between passes, the second pass read page 1 %d times (pages read: %v); want the listing restarted from page 1 once",
			count, count+1, second[1], slices.Sorted(maps.Keys(second)))
	}
	if outcome, reason := rig.gapOutcome(requested, long); outcome != nil {
		t.Fatalf("after the first change of GitHub's count, the gap of run %d holds outcome %s (reason %s), want it open: the first change restarts the listing",
			long, *outcome, describeText(reason))
	}
	rig.requireInProgress("after the restarted listing's first pass", requested, 1)

	rig.github.countJobsMore(2)
	rig.catchUp(checksStart.Add(2 * time.Minute))
	when := "after GitHub's count of attempt 1's jobs changed a second time"
	if outcome, reason := rig.gapOutcome(requested, long); describeText(outcome) != "unavailable" || describeText(reason) != "jobs_listing_changed" {
		t.Fatalf("%s: the gap of run %d holds outcome %s and reason %s, want unavailable and jobs_listing_changed: after one restart a changed count leaves the run's jobs UNKNOWN, which blocks the gate",
			when, long, describeText(outcome), describeText(reason))
	}
	one := 1
	rig.requireFailedAttempt(when, requested, long, &one)
	rig.requireInProgress(when, requested, 0)
	rig.requireOutcomes(when, requested, 0, 0, 1)
}

func TestDeliveryCheckCatchUpReadsARunWithAFractionalCreationAtTheSplitBoundary(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	const first, fractional = 70300, 70999
	crowded := checksStart.Add(-time.Hour)
	for n := range int64(500) {
		at := crowded.Add(time.Duration(n) * time.Second)
		run, jobs := checksRunAnswer(repo, path, first+n, 1, at, at, nil)
		rig.github.put(first+n, run, jobs)
	}
	requested := checksStart.Add(-time.Minute)
	since := checksStart.Add(-70 * time.Minute)
	created := since.Add(requested.Sub(since)/2 + 600*time.Millisecond)
	run, jobs := checksRunAnswer(repo, path, fractional, 1, created, created, nil)
	run["created_at"] = created.UTC().Format("2006-01-02T15:04:05.000Z")
	rig.github.put(fractional, run, jobs)
	rig.request(requested)

	rig.catchUp(checksStart)
	if !rig.gapKept(requested, fractional) {
		t.Fatalf("the request kept no gap of run %d, created %s between the split's left upper edge and the right lower edge one second later; want it read: a fraction may not fall between two child windows",
			fractional, run["created_at"])
	}
}

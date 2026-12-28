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

	"github.com/sjawhar/envoy/internal/githubtest"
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

const nightlyWorkflow = ".github/workflows/nightly.yml"

func (r *checksRig) stopReason(requested time.Time) *string {
	r.t.Helper()
	var reason *string
	if err := r.pool.QueryRow(r.ctx, `select to_jsonb(c) ->> 'stop_reason' from delivery_check_catchups c where repo = $1 and requested_at = $2`,
		r.settings.DeployRepo, requested).Scan(&reason); err != nil {
		r.t.Fatalf("read the request's stop reason: %v", err)
	}
	return reason
}

func (r *checksRig) pendingUntil(requested time.Time) *string {
	r.t.Helper()
	var until *string
	if err := r.pool.QueryRow(r.ctx, `select to_jsonb(c) ->> 'pending_until' from delivery_check_catchups c where repo = $1 and requested_at = $2`,
		r.settings.DeployRepo, requested).Scan(&until); err != nil {
		r.t.Fatalf("read the request's pending window: %v", err)
	}
	return until
}

func (r *checksRig) storedWorkflowPath(id int64) *string {
	r.t.Helper()
	var path *string
	if err := r.pool.QueryRow(r.ctx, `select workflow_path from delivery_runs where repo = $1 and run_id = $2`, r.settings.DeployRepo, id).Scan(&path); err != nil {
		r.t.Fatalf("read the workflow path of run %d: %v", id, err)
	}
	return path
}

// storeAPathlessRunOf puts run id in progress under the workflow at path on GitHub, and stores it
// as the release before stored a PR-checks run: in progress, with no workflow path.
func (r *checksRig) storeAPathlessRunOf(id int64, path string, created time.Time) {
	r.t.Helper()
	run, jobs := checksRunAnswer(r.settings.DeployRepo, path, id, 1, created, created.Add(time.Minute), nil)
	r.github.put(id, run, jobs)
	if err := r.releaseBefore().upsertRun(r.ctx, StoredRun(r.settings.DeployRepo, DeliveryRunKindPRChecks, fetchedOf(r.t, run))); err != nil {
		r.t.Fatalf("store run %d running as the release before does: %v", id, err)
	}
	if _, err := r.pool.Exec(r.ctx, `update delivery_runs set workflow_path = null where repo = $1 and run_id = $2`, r.settings.DeployRepo, id); err != nil {
		r.t.Fatalf("leave run %d with no workflow path as an earlier writer did: %v", id, err)
	}
}

// TestDeliveryCheckCatchUpCarriesNoGapOfARunALaterRequestFoundUnderAnotherWorkflow: the release
// before stored run X as a PR-checks run with no workflow path, and GitHub names X under another
// workflow. The first request records X as a gap from the stored runs, and GitHub fails X's read,
// so that gap stays open. The second request records X again, reads it, records GitHub's path on
// the stored row and drops its own gap. A third request carries no gap of X from the first: the
// stored row names another workflow, so no PR-checks request owes X, and a gap of it could never
// close. The third request reads nothing of X and ends with gaps 0.
func TestDeliveryCheckCatchUpCarriesNoGapOfARunALaterRequestFoundUnderAnotherWorkflow(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const other = 70501
	rig.storeAPathlessRunOf(other, nightlyWorkflow, checksStart.Add(-30*time.Minute))

	first := checksStart.Add(-time.Minute)
	rig.request(first)
	rig.github.answerRunWith(other, http.StatusInternalServerError)
	rig.catchUp(checksStart)
	rig.requireGap("control: after the first request's pass, whose read of the run failed", first, other, "", "", 1)

	rig.github.answerRunWith(other, 0)
	second := checksStart.Add(4 * time.Minute)
	rig.request(second)
	rig.catchUp(checksStart.Add(5 * time.Minute))
	if rig.gapKept(second, other) {
		t.Fatalf("control: the second request kept its gap of run %d after GitHub's read named workflow %s; want it dropped", other, nightlyWorkflow)
	}
	if got := rig.storedWorkflowPath(other); describeText(got) != nightlyWorkflow {
		t.Fatalf("control: run %d is stored with workflow path %s after the second request's read, want %s", other, describeText(got), nightlyWorkflow)
	}

	third := checksStart.Add(9 * time.Minute)
	rig.request(third)
	asked := rig.catchUp(checksStart.Add(10 * time.Minute))
	if kept := rig.gapKept(third, other); kept || slices.Contains(asked, rig.runRead(other)) {
		t.Fatalf("the third request kept a gap of run %d (%v) and asked GitHub %v; want no gap and no read of it: the stored row names GitHub's path %s, another workflow, so the first request's open gap of it is owed by no PR-checks request, and the third request could never pass the gate",
			other, kept, asked, nightlyWorkflow)
	}
	rig.requireOutcomes("after the third request's pass", third, 0, 0, 0)
}

// TestDeliveryCheckCatchUpDropsTheGapOfARunGitHubsReadPlacesUnderAnotherWorkflow: the PR-checks
// listing names run X, but GitHub's read of X by its id names another workflow. Dispatch stores no
// row of X, or a row that already names that other workflow. The gap is no PR-checks run's: the
// pass drops it (gaps 0, open 0) rather than keep it open for ever, and stores no new row.
func TestDeliveryCheckCatchUpDropsTheGapOfARunGitHubsReadPlacesUnderAnotherWorkflow(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		stored bool
	}{{"no stored row", false}, {"a stored row that names GitHub's path", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newChecksRig(t)
			const moved = 70511
			repo := rig.settings.DeployRepo
			created := checksStart.Add(-30 * time.Minute)
			if row.stored {
				rig.storeAPathlessRunOf(moved, nightlyWorkflow, created)
				if _, err := rig.pool.Exec(rig.ctx, `update delivery_runs set workflow_path = $3 where repo = $1 and run_id = $2`, repo, moved, nightlyWorkflow); err != nil {
					t.Fatalf("record GitHub's path %s on run %d: %v", nightlyWorkflow, moved, err)
				}
			}
			listed, jobs := checksRunAnswer(repo, rig.settings.PRChecksWorkflowPath, moved, 1, created, created.Add(time.Minute), nil)
			rig.github.put(moved, listed, jobs)
			rig.github.onRunRead(moved, func() { listed["path"] = nightlyWorkflow })
			requested := checksStart.Add(-time.Minute)
			rig.request(requested)

			asked := rig.catchUp(checksStart)
			if !slices.Contains(asked, rig.runRead(moved)) {
				t.Fatalf("control: the pass asked GitHub %v, want the read of run %d, which its listing named", asked, moved)
			}
			if rig.gapKept(requested, moved) {
				outcome, reason := rig.gapOutcome(requested, moved)
				t.Fatalf("the request kept its gap of run %d (outcome %s, reason %s) after GitHub's read named workflow %s; want it dropped: a run of another workflow is no PR-checks gap, and no read can close it",
					moved, describeText(outcome), describeText(reason), nightlyWorkflow)
			}
			rig.requireOutcomes("after the pass", requested, 0, 0, 0)
			if _, found := readStoredRun(t, rig.ctx, rig.pool, repo, moved); found != row.stored {
				t.Fatalf("run %d is stored %v after the pass, want %v: dropping the gap writes no row", moved, found, row.stored)
			}
		})
	}
}

// TestDeliveryCheckCatchUpCarriesTheOwedGapOfARunDispatchNeverStored: the first request's listing
// names run X, which Dispatch never stored, and GitHub answers X's read with 410, so the gap is
// unavailable and no row of X exists. A newer request whose window starts after X's creation still
// carries the gap, reads X again and closes it: a missing row is no sign of another workflow, and
// leaving X out would let the newer request pass the gate with X never read.
func TestDeliveryCheckCatchUpCarriesTheOwedGapOfARunDispatchNeverStored(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const unstored = 70521
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(unstored, 1, created, created.Add(time.Minute), &done)
	first := checksStart.Add(-time.Minute)
	rig.request(first)
	rig.github.answerRunWith(unstored, http.StatusGone)
	rig.catchUp(checksStart)
	rig.requireGap("control: after the first request's pass", first, unstored, "unavailable", "run_not_found", 1)
	if _, found := readStoredRun(t, rig.ctx, rig.pool, rig.settings.DeployRepo, unstored); found {
		t.Fatalf("control: run %d is stored after its only read answered 410, want no row", unstored)
	}

	scope := runsStepScope(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, rig.settings.Production())
	if err := RecordReconcileProgress(rig.ctx, rig.pool, checksRunsStep, scope, checksStart.Add(50*time.Minute)); err != nil {
		t.Fatalf("move the poll's cursor past run %d's creation: %v", unstored, err)
	}
	rig.github.answerRunWith(unstored, 0)
	newest := checksStart.Add(55 * time.Minute)
	rig.request(newest)
	rig.catchUp(checksStart.Add(time.Hour))
	if !rig.gapKept(newest, unstored) {
		t.Fatalf("the newest request, whose window starts after run %d's creation, kept no gap of it, which the request at %s left unavailable with no stored row; want it carried: a missing row is no proof the run belongs to another workflow",
			unstored, first.Format(time.RFC3339))
	}
	rig.requireGap("after the newest request's pass", newest, unstored, "closed", "", 1)
	rig.requireCompleted(unstored, 1, done)
}

// TestDeliveryCheckCatchUpKeepsAJobsListingsRestartAcrossAClear: a gap's numbered jobs listing
// changes its total_count between pages, so the pass lists it again from page 1 once; that page
// then lists no job and proves nothing, which clears the listing and keeps the gap open. The next
// pass finds the listing changed again: the one restart is spent, so the gap becomes unavailable
// with reason jobs_listing_changed and failed_attempt 1, and the pass reads no further page. A
// clear that lost the restart would list it again and close the gap on a later, stable listing.
func TestDeliveryCheckCatchUpKeepsAJobsListingsRestartAcrossAClear(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const flaky = 70531
	repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(flaky, 1, created, created.Add(time.Minute), nil)
	rig.storeAsThePoll(flaky)
	completed, _ := checksRunAnswer(repo, path, flaky, 1, created, created.Add(time.Minute), &done)
	lint, build := redTeamJob(flaky, 1, 1, "lint", &done), redTeamJob(flaky, 1, 2, "build", &done)
	rig.github.put(flaky, completed, []map[string]any{lint, build})
	script := []struct {
		page int
		body map[string]any
		next bool
	}{
		{1, map[string]any{"total_count": 2, "jobs": []any{lint}}, true},
		{2, map[string]any{"total_count": 3, "jobs": []any{build}}, false},
		{1, map[string]any{"jobs": []any{}}, false},
		{1, map[string]any{"total_count": 2, "jobs": []any{lint}}, true},
		{2, map[string]any{"total_count": 3, "jobs": []any{build}}, false},
	}
	served := 0
	rig.github.answerJobsBy(flaky, func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		page = max(page, 1)
		body, next := map[string]any{"total_count": 2, "jobs": []any{[]any{lint, build}[min(page, 2)-1]}}, page == 1
		if served < len(script) {
			if script[served].page != page {
				t.Errorf("jobs read %d asked page %d, want page %d", served+1, page, script[served].page)
			}
			body, next = script[served].body, script[served].next
		}
		served++
		if next {
			githubtest.LinkNextPage(w, r, page+1)
		}
		mustEncode(t, w, body)
	})
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	pages := func() int {
		rig.github.mu.Lock()
		defer rig.github.mu.Unlock()
		return served
	}
	rig.catchUp(checksStart)
	if outcome, reason := rig.gapOutcome(requested, flaky); outcome != nil || pages() != 3 {
		t.Fatalf("control: after the first pass the gap of run %d holds outcome %s (reason %s) and GitHub served %d jobs pages; want it open after 3 pages: a changed count, its restart, and an empty page that proves nothing",
			flaky, describeText(outcome), describeText(reason), pages())
	}

	rig.catchUp(checksStart.Add(5 * time.Minute))
	if outcome, reason := rig.gapOutcome(requested, flaky); describeText(outcome) != "unavailable" || describeText(reason) != checkGapJobsListingChanged {
		t.Fatalf("after the listing changed again in the next pass, the gap of run %d holds outcome %s and reason %s, with %d jobs pages served in all; want unavailable and %s: the restart from page 1 happens once, and the clear of the empty page's listing must not give the listing a second one",
			flaky, describeText(outcome), describeText(reason), pages(), checkGapJobsListingChanged)
	}
	one := 1
	rig.requireFailedAttempt("after the listing changed again", requested, flaky, &one)
	if pages() != len(script) {
		t.Fatalf("GitHub served %d jobs pages, want %d: the pass reads no page after the second change", pages(), len(script))
	}
}

// TestDeliveryCheckCatchUpHalvesAWindowWhoseShortPagesOutrunOnePassBeforeStoppingIt: the request's
// window holds 120 runs, spread over it, and GitHub lists them one to a page. The whole window
// could be halved, so its 120 pages, more than one pass's budget, halve it rather than stop the
// request: its halves of about 60 pages each are listed over two passes, and the request is
// enumerated with gaps 120 and no stop_reason.
func TestDeliveryCheckCatchUpHalvesAWindowWhoseShortPagesOutrunOnePassBeforeStoppingIt(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	const first, count = 70600, 120
	since := checksStart.Add(-70 * time.Minute)
	for n := range int64(count) {
		at := since.Add(5*time.Minute + time.Duration(n)*30*time.Second)
		run, jobs := checksRunAnswer(repo, path, first+n, 1, at, at, nil)
		rig.github.put(first+n, run, jobs)
	}
	rig.github.pageListings(1)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	for pass := range 3 {
		rig.catchUp(checksStart.Add(time.Duration(pass) * time.Minute))
		if reason := rig.stopReason(requested); reason != nil {
			t.Fatalf("pass %d stopped the request with stop_reason %s; want the window halved: a window that can be halved is halved before a pass's budget stops it",
				pass+1, *reason)
		}
	}
	if got := newestCatchUpRequest(t, rig.ctx, rig.pool, repo); got.enumeratedAt == nil || got.gaps == nil || *got.gaps != count {
		t.Fatalf("after 3 passes over a window of %d runs listed one to a page, the request is %s; want it enumerated with gaps %d", count, got, count)
	}
}

// TestDeliveryCheckCatchUpListsAWindowThatCannotBeHalvedAcrossTheBudgetCut: 900 runs share one
// second, so the listing halves the window down to parts of one second, which cannot be halved,
// each of 90 pages: within the 98 pages a pass can spend on one, but not after the first pass's
// token and halving pages. The budget cuts the first pass inside such a part, which it records as
// pending_until with no stop; the next passes list each pending part first and whole, and the
// request is enumerated with gaps 900 and no stop_reason.
func TestDeliveryCheckCatchUpListsAWindowThatCannotBeHalvedAcrossTheBudgetCut(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	const first, count = 71000, 900
	created := checksStart.Add(-30*time.Minute + time.Second)
	for n := range int64(count) {
		run, jobs := checksRunAnswer(repo, path, first+n, 1, created, created, nil)
		rig.github.put(first+n, run, jobs)
	}
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	rig.catchUp(checksStart)
	if got := newestCatchUpRequest(t, rig.ctx, rig.pool, repo); got.enumeratedAt != nil || rig.stopReason(requested) != nil || rig.pendingUntil(requested) == nil {
		t.Fatalf("control: after the first pass the request is %s with stop_reason %s and pending_until %s; want it unenumerated, unstopped, and the part the budget cut recorded as pending_until",
			got, describeText(rig.stopReason(requested)), describeText(rig.pendingUntil(requested)))
	}
	for pass := 1; pass < 6 && newestCatchUpRequest(t, rig.ctx, rig.pool, repo).enumeratedAt == nil; pass++ {
		rig.catchUp(checksStart.Add(time.Duration(pass) * time.Minute))
		if reason := rig.stopReason(requested); reason != nil {
			t.Fatalf("pass %d stopped the request with stop_reason %s; want each part of 90 pages listed whole by a later pass", pass+1, *reason)
		}
	}
	if got := newestCatchUpRequest(t, rig.ctx, rig.pool, repo); got.enumeratedAt == nil || got.gaps == nil || *got.gaps != count {
		t.Fatalf("after up to 6 passes over %d runs of one second, the request is %s; want it enumerated with gaps %d: a part that cannot be halved and fits one pass's pages is listed whole by the pass after the cut",
			count, got, count)
	}
}

// TestDeliveryCheckCatchUpKeepsAGapWhoseEmptyJobsListingNamesNoJobsKey: GitHub answers the read of
// a gap's run with its attempt completed, and the attempt's numbered jobs listing with a total_count
// of 0 and no jobs key at all. That page lists nothing GitHub said, so it proves no empty attempt:
// the gap stays open through four passes and ends unavailable with reason jobs_empty_unproved at
// the fifth, as an empty listing with no total_count does.
func TestDeliveryCheckCatchUpKeepsAGapWhoseEmptyJobsListingNamesNoJobsKey(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const keyless = 70541
	rig.storeARunWhoseCompletedAttemptsJobsAnswer(keyless, func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0})
	})
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)
	rig.requireUnavailableAfterFiveTries(requested, keyless, "jobs_empty_unproved")
}

// narrowestListing answers the narrowest creation window among the listings in asked, and whether
// asked holds a listing at all.
func narrowestListing(t *testing.T, asked []string) (time.Duration, bool) {
	t.Helper()
	var narrowest time.Duration
	found := false
	for _, request := range asked {
		_, created, listing := strings.Cut(request, "?created=")
		if !listing {
			continue
		}
		created, _, _ = strings.Cut(created, "&")
		from, to, _ := strings.Cut(created, "..")
		since, sinceErr := time.Parse(time.RFC3339, from)
		until, untilErr := time.Parse(time.RFC3339, to)
		if sinceErr != nil || untilErr != nil {
			t.Fatalf("read the creation window of the listing %s: %v %v", request, sinceErr, untilErr)
		}
		if width := until.Sub(since); !found || width < narrowest {
			narrowest, found = width, true
		}
	}
	return narrowest, found
}

// TestDeliveryCheckCatchUpStopsOnlyAWindowThatCannotBeHalvedWhosePagesOutrunOnePass: 300 runs share
// one second, and GitHub lists them two to a page. The whole window holds 300 runs, no more than a
// window can hold, but its 150 pages outrun one pass; it can be halved, so the pass halves it down
// to a part of under two seconds, which cannot be halved, and only that part's 150 pages stop the
// request with stop_reason window_over_pass_budget. The request is finished, never enumerated.
func TestDeliveryCheckCatchUpStopsOnlyAWindowThatCannotBeHalvedWhosePagesOutrunOnePass(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	const first, count = 72000, 300
	created := checksStart.Add(-30*time.Minute + time.Second)
	for n := range int64(count) {
		run, jobs := checksRunAnswer(repo, path, first+n, 1, created, created, nil)
		rig.github.put(first+n, run, jobs)
	}
	rig.github.pageListings(2)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	asked := rig.catchUp(checksStart)
	if reason := rig.stopReason(requested); describeText(reason) != checkStopWindowOverPassBudget {
		t.Fatalf("the pass left the request with stop_reason %s, want %s: a part of 300 runs in one second at two a page cannot be listed in one pass",
			describeText(reason), checkStopWindowOverPassBudget)
	}
	narrowest, listed := narrowestListing(t, asked)
	if !listed || narrowest >= 2*time.Second {
		t.Fatalf("the pass stopped the request with %s, and the narrowest window it listed spans %s (listed %v); want a window of under two seconds first: a window that can be halved is halved before a pass's budget stops it, and only a part that cannot be halved stops the request",
			checkStopWindowOverPassBudget, narrowest, listed)
	}
	if got := newestCatchUpRequest(t, rig.ctx, rig.pool, repo); got.enumeratedAt != nil {
		t.Fatalf("the stopped request is %s, want it never enumerated", got)
	}
}

// TestDeliveryCheckCatchUpTreatsAJobOfAnotherAttemptAsAChangedJobsListing: GitHub answers the read
// of a gap's run with attempt 1 completed, and every read of attempt 1's numbered jobs listing with
// one job that names attempt 2. A job of another attempt is a change of the listing, as a changed
// count is: the pass lists it again from page 1 once, and when that page names attempt 2 again the
// gap ends unavailable with reason jobs_listing_changed and failed_attempt 1, in that one pass,
// after two jobs reads. A read error that keeps the gap open would keep it open for ever.
func TestDeliveryCheckCatchUpTreatsAJobOfAnotherAttemptAsAChangedJobsListing(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const mixed = 70551
	done := checksStart.Add(-20 * time.Minute)
	served := 0
	rig.storeARunWhoseCompletedAttemptsJobsAnswer(mixed, func(w http.ResponseWriter, _ *http.Request) {
		served++
		mustEncode(t, w, map[string]any{"total_count": 1, "jobs": []any{redTeamJob(mixed, 2, 1, "lint", &done)}})
	})
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	rig.catchUp(checksStart)
	rig.github.mu.Lock()
	reads := served
	rig.github.mu.Unlock()
	if outcome, reason := rig.gapOutcome(requested, mixed); describeText(outcome) != "unavailable" || describeText(reason) != checkGapJobsListingChanged || reads != 2 {
		t.Fatalf("after the pass the gap of run %d holds outcome %s and reason %s, after %d jobs reads; want unavailable and %s after 2: a job naming attempt 2 in attempt 1's listing changes the listing, which starts again once and then ends unknown",
			mixed, describeText(outcome), describeText(reason), reads, checkGapJobsListingChanged)
	}
	one := 1
	rig.requireFailedAttempt("after the pass", requested, mixed, &one)
}

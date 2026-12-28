package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type catchUpRequest struct {
	found        bool
	requestedAt  time.Time
	enumeratedAt *time.Time
	gaps, open   *int
}

func (c catchUpRequest) String() string {
	if !c.found {
		return "no request"
	}
	return fmt.Sprintf("requested_at %s, enumerated_at %s, gaps %s, open %s",
		describeMoment(&c.requestedAt), describeMoment(c.enumeratedAt), describeCount(c.gaps), describeCount(c.open))
}

func newestCatchUpRequest(t *testing.T, ctx context.Context, pool *store.Pool, repo string) catchUpRequest {
	t.Helper()
	var row catchUpRequest
	err := pool.QueryRow(ctx, `select requested_at, enumerated_at, gaps, open from delivery_check_catchups
		where repo = $1 order by requested_at desc limit 1`, repo).Scan(&row.requestedAt, &row.enumeratedAt, &row.gaps, &row.open)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return row
	case err != nil:
		t.Fatalf("read the newest check catch-up request of %s: %v", repo, err)
	}
	row.found = true
	return row
}

func (r *checksRig) pass(at time.Time) []string {
	r.t.Helper()
	r.github.take()
	r.clock.Set(at)
	r.reconcile.runOnce(r.ctx)
	return r.github.take()
}

func (r *checksRig) catchUp(at time.Time) []string {
	r.t.Helper()
	r.github.take()
	r.clock.Set(at)
	owner, name := r.ownerAndName()
	r.reconcile.catchUpChecks(r.ctx, owner, name, r.settings, at)
	return r.github.take()
}

func (r *checksRig) request(at time.Time) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, `insert into delivery_check_catchups (repo, requested_at) values ($1, $2)`, r.settings.DeployRepo, at); err != nil {
		r.t.Fatalf("record an operator's check catch-up request: %v", err)
	}
}

func (r *checksRig) listing(since, until time.Time) string {
	return "GET /repos/" + r.settings.DeployRepo + "/actions/workflows/" + url.PathEscape(r.settings.PRChecksWorkflowPath) +
		"/runs?created=" + formatWindowBound(since) + ".." + formatWindowBound(until)
}

func (r *checksRig) runRead(id int64) string {
	return fmt.Sprintf("GET /repos/%s/actions/runs/%d", r.settings.DeployRepo, id)
}

func (r *checksRig) attemptJobs(id int64, attempt int) string {
	return fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/%d/jobs", r.settings.DeployRepo, id, attempt)
}

func (r *checksRig) listingPages(since, until time.Time, first, last int) []string {
	var asked []string
	for page := first; page <= last; page++ {
		request := r.listing(since, until)
		if page > 1 {
			request += "&page=" + strconv.Itoa(page)
		}
		asked = append(asked, request)
	}
	return asked
}

func (r *checksRig) runReads(first, last int64) []string {
	var asked []string
	for id := first; id <= last; id++ {
		asked = append(asked, r.runRead(id))
	}
	return asked
}

func listingFrom(t *testing.T, asked string) (time.Time, bool) {
	t.Helper()
	_, created, listing := strings.Cut(asked, "?created=")
	if !listing {
		return time.Time{}, false
	}
	from, _, _ := strings.Cut(created, "..")
	start, err := time.Parse(time.RFC3339, from)
	if err != nil {
		t.Fatalf("read the start of the listing %s: %v", asked, err)
	}
	return start, true
}

func (r *checksRig) storeAsThePoll(id int64) {
	r.t.Helper()
	owner, name := r.ownerAndName()
	fetched, err := FetchWorkflowRun(r.ctx, r.clock, r.github.client, owner, name, id)
	if err != nil {
		r.t.Fatalf("read run %d as the poll lists it: %v", id, err)
	}
	if err := r.reconcile.storeListedCheckRun(r.ctx, owner, name, r.settings.DeployRepo, r.settings.Production(), fetched, nil, nil); err != nil {
		r.t.Fatalf("store run %d as the poll does: %v", id, err)
	}
	r.github.take()
}

func (r *checksRig) storeAsThePollWithUnfinishedJobs(id int64) {
	r.t.Helper()
	owner, name := r.ownerAndName()
	fetched, err := FetchWorkflowRun(r.ctx, r.clock, r.github.client, owner, name, id)
	if err != nil {
		r.t.Fatalf("read run %d as the poll lists it: %v", id, err)
	}
	if err := r.reconcile.storeListedCheckRun(r.ctx, owner, name, r.settings.DeployRepo, r.settings.Production(), fetched, nil, nil); !errors.Is(err, errJobsNotProved) {
		r.t.Fatalf("store run %d as the poll does while its jobs are unfinished: %v, want the run stored and its jobs refused as unproved", id, err)
	}
	r.github.take()
}

func (r *checksRig) storeAsThePollWhileItsJobsAreGone(answer map[string]any) {
	r.t.Helper()
	owner, name := r.ownerAndName()
	run := fetchedOf(r.t, answer)
	if err := r.reconcile.storeListedCheckRun(r.ctx, owner, name, r.settings.DeployRepo, r.settings.Production(), run, nil, nil); err != nil {
		r.t.Fatalf("store run %d attempt %s as the poll does while GitHub answers its jobs listing with 404: %v", run.RunID, describeCount(run.RunAttempt), err)
	}
	r.github.take()
	r.requireJobsUnfetchable(run.RunID)
}

func (r *checksRig) jobsMarkedUnfetchable(id int64) bool {
	r.t.Helper()
	var marked bool
	if err := r.pool.QueryRow(r.ctx, `select jobs_unfetchable_at is not null from delivery_runs where repo = $1 and run_id = $2`,
		r.settings.DeployRepo, id).Scan(&marked); err != nil {
		r.t.Fatalf("read the jobs unfetchable marker of run %d: %v", id, err)
	}
	return marked
}

func (r *checksRig) requireJobsUnfetchable(id int64) {
	r.t.Helper()
	marked := r.jobsMarkedUnfetchable(id)
	if stored, _ := readStoredRun(r.t, r.ctx, r.pool, r.settings.DeployRepo, id); !marked || len(stored.jobs) != 0 {
		r.t.Fatalf("run %d holds jobs %+v and the jobs unfetchable marker %v, want no jobs and the marker", id, stored.jobs, marked)
	}
}

func (r *checksRig) pushRunAnswer(id int64, path string, attempt int, created, started time.Time, done *time.Time) (map[string]any, []map[string]any) {
	run, jobs := checksRunAnswer(r.settings.DeployRepo, path, id, attempt, created, started, done)
	run["event"], run["head_branch"], run["pull_requests"] = "push", "main", []any{}
	return run, jobs
}

func (r *checksRig) putPushRun(id int64, path string, created time.Time, done *time.Time) {
	run, jobs := r.pushRunAnswer(id, path, 1, created, created, done)
	r.github.put(id, run, jobs)
}

func (r *checksRig) saveSettings(what string, settings DeliverySettings) {
	r.t.Helper()
	saved, err := PutSettings(r.ctx, r.pool, settings, model.Actor{Kind: "system", ID: "delivery-test"})
	if err != nil {
		r.t.Fatalf("%s: %v", what, err)
	}
	r.settings = saved
	if err := StartBackfillProgress(r.ctx, r.pool, checksBackfillStep, runsProgressScope(saved.DeployRepo, saved.PRChecksWorkflowPath), checksStart, checksStart); err != nil {
		r.t.Fatalf("finish the checks backfill of %s: %v", saved.PRChecksWorkflowPath, err)
	}
	scope := runsStepScope(saved.DeployRepo, saved.PRChecksWorkflowPath, saved.Production())
	if err := RecordReconcileProgress(r.ctx, r.pool, checksRunsStep, scope, checksStart.Add(-10*time.Minute)); err != nil {
		r.t.Fatalf("record the poll's progress over %s: %v", saved.PRChecksWorkflowPath, err)
	}
}

func (r *checksRig) requireNoRequest(when string) {
	r.t.Helper()
	if got := newestCatchUpRequest(r.t, r.ctx, r.pool, r.settings.DeployRepo); got.found {
		r.t.Fatalf("%s: the newest check catch-up of %s is %s, want none: only an operator records a request", when, r.settings.DeployRepo, got)
	}
}

func (r *checksRig) requireEnumerated(when string, requested, enumerated time.Time, gaps, open int) {
	r.t.Helper()
	got := newestCatchUpRequest(r.t, r.ctx, r.pool, r.settings.DeployRepo)
	if !got.found || !got.requestedAt.Equal(requested) || got.enumeratedAt == nil || !got.enumeratedAt.Equal(enumerated) ||
		got.gaps == nil || *got.gaps != gaps || got.open == nil || *got.open != open {
		r.t.Fatalf("%s: the newest check catch-up of %s is %s, want requested_at %s enumerated at %s with %d gaps and %d open",
			when, r.settings.DeployRepo, got, describeMoment(&requested), describeMoment(&enumerated), gaps, open)
	}
}

func (r *checksRig) requireUnenumerated(when string, requested time.Time) {
	r.t.Helper()
	got := newestCatchUpRequest(r.t, r.ctx, r.pool, r.settings.DeployRepo)
	if !got.found || !got.requestedAt.Equal(requested) || got.enumeratedAt != nil {
		r.t.Fatalf("%s: the newest check catch-up of %s is %s, want requested_at %s with no enumerated_at",
			when, r.settings.DeployRepo, got, describeMoment(&requested))
	}
}

func (r *checksRig) requireRunning(id int64, attempt int) {
	r.t.Helper()
	stored, found := readStoredRun(r.t, r.ctx, r.pool, r.settings.DeployRepo, id)
	if !found || stored.run.Kind != DeliveryRunKindPRChecks || stored.run.RunAttempt == nil || *stored.run.RunAttempt != attempt || stored.run.CompletedAt != nil {
		r.t.Fatalf("run %d is stored as %+v (found %v), want PR-checks attempt %d still running", id, stored.run, found, attempt)
	}
}

func (r *checksRig) requireFinalJobsProof(id int64) {
	r.t.Helper()
	stored, found := readStoredRun(r.t, r.ctx, r.pool, r.settings.DeployRepo, id)
	if !found || stored.run.CompletedAt == nil {
		r.t.Fatalf("run %d is stored as %+v (found %v), want it completed with its final jobs proof", id, stored.run, found)
	}
	skip, err := ListRunIDsSkippingJobs(r.ctx, r.pool, r.settings.DeployRepo, []FetchedRun{{RunID: id, RunAttempt: stored.run.RunAttempt, CompletedAt: stored.run.CompletedAt}})
	if err != nil {
		r.t.Fatalf("the five-minute listing's skip set for run %d: %v", id, err)
	}
	if marked := r.jobsMarkedUnfetchable(id); !skip[id] || marked {
		r.t.Fatalf("run %d holds no final jobs proof of its stored attempt %s that its job rows still match (skipped %v, jobs marked unfetchable %v), want one: the five-minute listing must skip its jobs for that proof",
			id, describeCount(stored.run.RunAttempt), skip[id], marked)
	}
}

func (r *checksRig) requirePollSkips(id int64, when string) {
	r.t.Helper()
	skip, err := ListRunIDsSkippingJobs(r.ctx, r.pool, r.settings.DeployRepo, []FetchedRun{fetchedOf(r.t, r.github.answerOf(id))})
	if err != nil {
		r.t.Fatalf("%s: the five-minute listing's skip set for run %d: %v", when, id, err)
	}
	if !skip[id] || r.jobsMarkedUnfetchable(id) {
		r.t.Fatalf("%s: the five-minute listing's own rule does not skip the jobs of run %d as GitHub lists it on its final jobs proof (skipped %v), want it skipped: only the stored row's kind or completion may make the run a gap",
			when, id, skip[id])
	}
}

func (r *checksRig) requireReleaseBeforeRow(id int64, completed bool, when string) {
	r.t.Helper()
	stored, found := readStoredRun(r.t, r.ctx, r.pool, r.settings.DeployRepo, id)
	var pathless bool
	if err := r.pool.QueryRow(r.ctx, `select workflow_path is null from delivery_runs where repo = $1 and run_id = $2`,
		r.settings.DeployRepo, id).Scan(&pathless); err != nil {
		r.t.Fatalf("%s: read the workflow path of run %d: %v", when, id, err)
	}
	if !found || stored.run.Kind != DeliveryRunKindPRChecks || (stored.run.CompletedAt != nil) != completed || stored.proof == nil || *stored.proof != 1 || !pathless {
		r.t.Fatalf("%s: run %d is stored as a %s run completed %s with the final jobs proof of attempt %s, no workflow path %v (found %v); want the PR-checks run the release before wrote, completed %v, with attempt 1's proof and no workflow path",
			when, id, stored.run.Kind, describeMoment(stored.run.CompletedAt), describeCount(stored.proof), pathless, found, completed)
	}
}

func (r *checksRig) requestRereadProved(at time.Time, boundRun int64) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, `insert into delivery_check_catchups (repo, requested_at, reread_proved, reread_from_run_id) values ($1, $2, true, $3)`,
		r.settings.DeployRepo, at, boundRun); err != nil {
		r.t.Fatalf("record an operator's post-drain reread request (reread_proved) bound to run %d: %v", boundRun, err)
	}
}

func (r *checksRig) warmToken() {
	r.t.Helper()
	owner, name := r.ownerAndName()
	if _, err := r.reconcile.github.RepositoryToken(r.ctx, owner, name); err != nil {
		r.t.Fatalf("mint the installation token before the pass: %v", err)
	}
	r.github.take()
	r.github.takeServed()
}

func (r *checksRig) gapKept(requested time.Time, id int64) bool {
	r.t.Helper()
	var kept bool
	if err := r.pool.QueryRow(r.ctx, `select exists (select from delivery_check_catchup_gaps where repo = $1 and requested_at = $2 and run_id = $3)`,
		r.settings.DeployRepo, requested, id).Scan(&kept); err != nil {
		r.t.Fatalf("read whether the gap of run %d is kept: %v", id, err)
	}
	return kept
}

func describeText(text *string) string {
	if text == nil {
		return "null"
	}
	return *text
}

func (r *checksRig) requireGap(when string, requested time.Time, id int64, outcome, reason string, tries int) {
	r.t.Helper()
	var gotOutcome, gotReason *string
	var gotTries int
	err := r.pool.QueryRow(r.ctx, `select outcome, reason, tries from delivery_check_catchup_gaps where repo = $1 and requested_at = $2 and run_id = $3`,
		r.settings.DeployRepo, requested, id).Scan(&gotOutcome, &gotReason, &gotTries)
	if err != nil {
		r.t.Fatalf("%s: read the gap of run %d: %v", when, id, err)
	}
	if describeText(gotOutcome) != cmp.Or(outcome, "null") || describeText(gotReason) != cmp.Or(reason, "null") || gotTries != tries {
		r.t.Fatalf("%s: the gap of run %d holds outcome %s, reason %s and %d tries, want outcome %s, reason %s and %d tries",
			when, id, describeText(gotOutcome), describeText(gotReason), gotTries, cmp.Or(outcome, "null"), cmp.Or(reason, "null"), tries)
	}
}

func (r *checksRig) requireFailedAttempt(when string, requested time.Time, id int64, want *int) {
	r.t.Helper()
	var got *int
	if err := r.pool.QueryRow(r.ctx, `select failed_attempt from delivery_check_catchup_gaps where repo = $1 and requested_at = $2 and run_id = $3`,
		r.settings.DeployRepo, requested, id).Scan(&got); err != nil {
		r.t.Fatalf("%s: read the failed attempt of the gap of run %d: %v", when, id, err)
	}
	if describeCount(got) != describeCount(want) {
		r.t.Fatalf("%s: the gap of run %d holds failed_attempt %s, want %s", when, id, describeCount(got), describeCount(want))
	}
}

func (r *checksRig) requireOutcomes(when string, requested time.Time, open, closed, unavailable int) {
	r.t.Helper()
	var gotOpen, gotClosed, gotUnavailable *int
	if err := r.pool.QueryRow(r.ctx, `select open, closed, unavailable from delivery_check_catchups where repo = $1 and requested_at = $2`,
		r.settings.DeployRepo, requested).Scan(&gotOpen, &gotClosed, &gotUnavailable); err != nil {
		r.t.Fatalf("%s: read the counts of the request at %s: %v", when, describeMoment(&requested), err)
	}
	if describeCount(gotOpen) != strconv.Itoa(open) || describeCount(gotClosed) != strconv.Itoa(closed) || describeCount(gotUnavailable) != strconv.Itoa(unavailable) {
		r.t.Fatalf("%s: the request counts open %s, closed %s and unavailable %s, want %d, %d and %d",
			when, describeCount(gotOpen), describeCount(gotClosed), describeCount(gotUnavailable), open, closed, unavailable)
	}
}

func loggedLines(records *logtest.Recorder, level slog.Level, message string) []map[string]string {
	var lines []map[string]string
	for _, record := range records.Records() {
		if record.Level != level || record.Message != message {
			continue
		}
		fields := map[string]string{}
		record.Attrs(func(attr slog.Attr) bool {
			fields[attr.Key] = attr.Value.Resolve().String()
			return true
		})
		lines = append(lines, fields)
	}
	return lines
}

const checkCatchUpRunUnavailable = "dispatch delivery: check catch-up: run unavailable"

type unavailableLine struct {
	reason, failedAttempt string
}

func requireUnavailableLines(t *testing.T, records *logtest.Recorder, what, repo string, want map[int64]unavailableLine) {
	t.Helper()
	lines := loggedLines(records, slog.LevelError, checkCatchUpRunUnavailable)
	if len(lines) != len(want) {
		t.Fatalf("%s logged %d `%s` ERROR lines (%v), want %d, one for each unavailable run", what, len(lines), checkCatchUpRunUnavailable, lines, len(want))
	}
	unlogged := maps.Clone(want)
	for _, line := range lines {
		id, _ := strconv.ParseInt(line["run_id"], 10, 64)
		owed, held := unlogged[id]
		if !held || line["reason"] != owed.reason || line["failed_attempt"] != owed.failedAttempt || line["repo"] != repo {
			t.Fatalf("%s logged the ERROR line %v, want one for each run of %+v not logged before it, naming repo %s, the run, its reason and the attempt that failed (failed_attempt)",
				what, line, want, repo)
		}
		delete(unlogged, id)
	}
}

// TestDeliveryCheckCatchUpStoresTheDroppedCompletionOfAStoredRun: the poll stored a PR-checks run
// in progress, created in the poll's window, and the run completed after the poll's last pass; its
// completion envelope reached an old listener pod, which published nothing. A relay of another run
// is stored from its envelope. A pass with no request, while GitHub still reports the run in
// progress, makes only the poll's listing and leaves no request: check 2 before the listing stops,
// the catch-up's, fails, as no enumeration finished. After an operator's request the next pass
// lists the poll's window up to the request time once, finds the stored run as the one gap, reads
// that run once and its completed attempt's jobs once by number, stores both with the final jobs
// proof, and leaves enumerated_at at the pass time, gaps 1 and open 0; the poll's own listing then
// finds the run proved and reads nothing more. The pass after it makes no catch-up request.
func TestDeliveryCheckCatchUpStoresTheDroppedCompletionOfAStoredRun(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const dropped, relayed = 9101, 9102
	created := checksStart.Add(-30 * time.Minute)
	rig.putChecksRun(dropped, 1, created, created.Add(time.Minute), nil)
	rig.storeAsThePoll(dropped)

	relayedCreated, relayedDone := checksStart.Add(-150*time.Minute), checksStart.Add(-130*time.Minute)
	rig.putChecksRun(relayed, 1, relayedCreated, relayedCreated.Add(time.Minute), &relayedDone)
	rig.relayCompletion(relayed, 1)
	rig.requireCompleted(relayed, 1, relayedDone)

	requireAsked(t, "the pass before any request", rig.pass(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), checksStart))
	rig.requireRunning(dropped, 1)
	rig.requireNoRequest("before any request")

	done := checksStart.Add(30 * time.Second)
	rig.putChecksRun(dropped, 1, created, created.Add(time.Minute), &done)
	requested, at := checksStart.Add(time.Minute), checksStart.Add(5*time.Minute)
	rig.request(requested)
	requireAsked(t, "the pass after the request", rig.pass(at),
		rig.listing(checksStart.Add(-time.Hour), requested),
		rig.runRead(dropped),
		rig.attemptJobs(dropped, 1),
		rig.listing(checksStart.Add(-time.Hour), at))
	rig.requireCompleted(dropped, 1, done)
	rig.requireFinalJobsProof(dropped)
	rig.requireEnumerated("after the request's pass", requested, at, 1, 0)

	later := at.Add(5 * time.Minute)
	requireAsked(t, "the pass after the finished request", rig.pass(later), rig.listing(at.Add(-time.Hour), later))
	rig.requireEnumerated("after the next pass", requested, at, 1, 0)
}

// TestDeliveryCheckCatchUpReadsNoStoredRunCreatedBeforeThePollWindow: while the poll's window held
// them, the poll stored two PR-checks runs in progress, and each run's completion envelope reached
// an old listener pod, which published nothing. The poll's window now starts at its progress less
// reconcileOverlap, 70 minutes before the pass; one run was created 5 minutes before that start, the
// other 5 minutes after it. The old poll lists no run created before its window, so the drain cannot
// have dropped anything the poll would have stored of that run: after an operator's request the pass
// reads only the run inside the window, once with its attempt's numbered jobs, and stores it
// completed with the proof. No GitHub request of the pass names the earlier run, which stays stored
// in progress, and the request ends with gaps 1 and open 0.
func TestDeliveryCheckCatchUpReadsNoStoredRunCreatedBeforeThePollWindow(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const before, inside = 9111, 9112
	since := checksStart.Add(-70 * time.Minute)
	beforeCreated, insideCreated := since.Add(-5*time.Minute), since.Add(5*time.Minute)
	rig.putChecksRun(before, 1, beforeCreated, beforeCreated.Add(time.Minute), nil)
	rig.storeAsThePoll(before)
	rig.putChecksRun(inside, 1, insideCreated, insideCreated.Add(time.Minute), nil)
	rig.storeAsThePoll(inside)
	done := checksStart.Add(-20 * time.Minute)
	rig.putChecksRun(before, 1, beforeCreated, beforeCreated.Add(time.Minute), &done)
	rig.putChecksRun(inside, 1, insideCreated, insideCreated.Add(time.Minute), &done)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	requireAsked(t, "the pass after the request", rig.pass(checksStart),
		rig.listing(since, requested),
		rig.runRead(inside),
		rig.attemptJobs(inside, 1),
		rig.listing(since, checksStart))
	rig.requireRunning(before, 1)
	rig.requireCompleted(inside, 1, done)
	rig.requireEnumerated("after the request's pass", requested, checksStart, 1, 0)
}

// TestDeliveryCheckCatchUpStoresARunWithNoStoredRowFromTheListing: a run created and completed
// after the poll's last pass, whose envelopes both reached an old listener pod, has no row. Before
// the request no catch-up row exists, so check 2 before the listing stops fails, and the pass
// before the run makes only the poll's listing. After the request, the next pass's one listing up
// to the request time names the run as a gap; the catch-up reads the run by its id, as it reads
// every gap, stores it, and reads that attempt's jobs once by number; the poll's own listing then
// finds the run's jobs proved and reads nothing more. The request ends with gaps 1 and open 0, and
// the pass after it makes no catch-up request.
func TestDeliveryCheckCatchUpStoresARunWithNoStoredRowFromTheListing(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	requireAsked(t, "the pass before the run", rig.pass(checksStart), rig.listing(checksStart.Add(-70*time.Minute), checksStart))
	rig.requireNoRequest("before any request")

	const unseen = 9201
	created, done := checksStart.Add(time.Minute), checksStart.Add(3*time.Minute)
	rig.putChecksRun(unseen, 1, created, created, &done)
	if stored, found := readStoredRun(t, rig.ctx, rig.pool, rig.settings.DeployRepo, unseen); found {
		t.Fatalf("run %d is stored as %+v before the catch-up, want no row: its envelopes were dropped", unseen, stored.run)
	}

	requested, at := checksStart.Add(4*time.Minute), checksStart.Add(5*time.Minute)
	rig.request(requested)
	requireAsked(t, "the pass after the request", rig.pass(at),
		rig.listing(checksStart.Add(-time.Hour), requested),
		rig.runRead(unseen),
		rig.attemptJobs(unseen, 1),
		rig.listing(checksStart.Add(-time.Hour), at))
	rig.requireCompleted(unseen, 1, done)
	rig.requireEnumerated("after the request's pass", requested, at, 1, 0)

	later := at.Add(5 * time.Minute)
	requireAsked(t, "the pass after the finished request", rig.pass(later), rig.listing(at.Add(-time.Hour), later))
	rig.requireEnumerated("after the next pass", requested, at, 1, 0)
}

// TestDeliveryCheckCatchUpStoresARerunTheListingNamesAtItsAttempt: the intake stored attempt 1 of a
// run in the poll's window from its relayed completion, completed, with attempt 1's final jobs proof
// from that attempt's numbered listing, and every envelope of the rerun's attempt 2 reached an old
// listener pod. The pass before the request reads nothing but the poll's listing, which still names
// attempt 1, and records no request. After the request the catch-up's one listing names attempt 2: a
// proof for attempt 1 does not hide it, so it is a gap. The catch-up reads the run by its id, which
// GitHub answers at attempt 2, stores it and reads attempt 2's jobs once (/attempts/2/jobs), and the
// row ends as completed attempt 2 with attempt 2's final jobs proof, gaps 1 and open 0.
func TestDeliveryCheckCatchUpStoresARerunTheListingNamesAtItsAttempt(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const rerun = 9301
	created, firstDone := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(rerun, 1, created, created, &firstDone)
	rig.relayCompletion(rerun, 1)
	rig.requireCompleted(rerun, 1, firstDone)

	requireAsked(t, "the pass before the rerun", rig.pass(checksStart), rig.listing(checksStart.Add(-70*time.Minute), checksStart))
	rig.requireNoRequest("before any request")

	secondStart, secondDone := checksStart.Add(time.Minute), checksStart.Add(3*time.Minute)
	rig.putChecksRun(rerun, 2, created, secondStart, &secondDone)
	requested, at := checksStart.Add(4*time.Minute), checksStart.Add(5*time.Minute)
	rig.request(requested)
	requireAsked(t, "the pass after the request", rig.pass(at),
		rig.listing(checksStart.Add(-time.Hour), requested),
		rig.runRead(rerun),
		rig.attemptJobs(rerun, 2),
		rig.listing(checksStart.Add(-time.Hour), at))
	rig.requireCompleted(rerun, 2, secondDone)
	rig.requireFinalJobsProof(rerun)
	rig.requireEnumerated("after the request's pass", requested, at, 1, 0)

	later := at.Add(5 * time.Minute)
	requireAsked(t, "the pass after the finished request", rig.pass(later), rig.listing(at.Add(-time.Hour), later))
}

// TestDeliveryCheckCatchUpReadsNothingOfARunStoredCompleteAtTheListedAttempt is the control: the
// intake stored a run in the poll's window, from its relayed completion, completed at the attempt
// GitHub lists, with that attempt's final jobs proof from its numbered listing. The catch-up's
// listing names it, and it is no gap: the request's pass makes the catch-up's one listing and the
// poll's, reads no run and no jobs, and ends with gaps 0 and open 0.
func TestDeliveryCheckCatchUpReadsNothingOfARunStoredCompleteAtTheListedAttempt(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const complete = 9401
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(complete, 1, created, created, &done)
	rig.relayCompletion(complete, 1)

	requireAsked(t, "the pass before any request", rig.pass(checksStart), rig.listing(checksStart.Add(-70*time.Minute), checksStart))
	rig.requireNoRequest("before any request")

	requested, at := checksStart.Add(4*time.Minute), checksStart.Add(5*time.Minute)
	rig.request(requested)
	requireAsked(t, "the pass after the request", rig.pass(at),
		rig.listing(checksStart.Add(-time.Hour), requested),
		rig.listing(checksStart.Add(-time.Hour), at))
	rig.requireCompleted(complete, 1, done)
	rig.requireEnumerated("after the request's pass", requested, at, 0, 0)

	later := at.Add(5 * time.Minute)
	requireAsked(t, "the pass after the finished request", rig.pass(later), rig.listing(at.Add(-time.Hour), later))
}

// TestDeliveryCheckCatchUpLeavesTheRequestUnenumeratedWhenItsListingFails: a stored PR-checks run
// in the poll's window had its completion dropped, and the operator requested a catch-up. GitHub
// fails every runs listing in the next pass: the catch-up's listing fails, so the request keeps no
// enumerated_at and check 2 before the listing stops cannot pass, and the catch-up reads no run, as
// it recorded no gap. The pass after GitHub recovers enumerates the request: one listing, one read
// of the stored run and one numbered jobs read, gaps 1 and open 0.
func TestDeliveryCheckCatchUpLeavesTheRequestUnenumeratedWhenItsListingFails(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const running = 9501
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(running, 1, created, created.Add(time.Minute), nil)
	rig.storeAsThePoll(running)
	rig.putChecksRun(running, 1, created, created.Add(time.Minute), &done)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	rig.github.answerListingsWith(http.StatusInternalServerError)
	since := checksStart.Add(-70 * time.Minute)
	requireAsked(t, "the pass whose listings fail", rig.pass(checksStart), rig.listing(since, requested), rig.listing(since, checksStart))
	rig.requireRunning(running, 1)
	rig.requireUnenumerated("after the failed listing", requested)

	rig.github.answerListingsWith(0)
	at := checksStart.Add(5 * time.Minute)
	requireAsked(t, "the pass after GitHub recovers", rig.pass(at),
		rig.listing(since, requested),
		rig.runRead(running),
		rig.attemptJobs(running, 1),
		rig.listing(since, at))
	rig.requireCompleted(running, 1, done)
	rig.requireEnumerated("after the pass that enumerated", requested, at, 1, 0)
}

// TestDeliveryCheckCatchUpKeepsAGapWhoseRunReadFailedForTheNextPass: the catch-up enumerates one
// gap, a stored run in the poll's window whose completion was dropped, and GitHub fails that run's
// read. The gap stays open (gaps 1, open 1), and the run stays as stored. The next pass makes no
// second listing: it reads the run again, stores its completion and its attempt's jobs, and leaves
// open 0, with enumerated_at still the first pass's. The pass after that makes no catch-up request.
// The catch-up step runs alone: the old poll, later in a pass, lists the same run.
func TestDeliveryCheckCatchUpKeepsAGapWhoseRunReadFailedForTheNextPass(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const running = 9601
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(running, 1, created, created.Add(time.Minute), nil)
	rig.storeAsThePoll(running)
	rig.putChecksRun(running, 1, created, created.Add(time.Minute), &done)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	rig.github.answerRunWith(running, http.StatusInternalServerError)
	requireAsked(t, "the pass whose run read fails", rig.catchUp(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), requested),
		rig.runRead(running))
	rig.requireRunning(running, 1)
	rig.requireEnumerated("after the failed read", requested, checksStart, 1, 1)

	rig.github.answerRunWith(running, 0)
	at := checksStart.Add(5 * time.Minute)
	requireAsked(t, "the pass after the failed read", rig.catchUp(at),
		rig.runRead(running),
		rig.attemptJobs(running, 1))
	rig.requireCompleted(running, 1, done)
	rig.requireEnumerated("after the read succeeded", requested, checksStart, 1, 0)

	requireAsked(t, "the pass after the finished request", rig.catchUp(at.Add(5*time.Minute)))
}

// TestDeliveryCheckCatchUpRunsNoReadWhereTheChecksWorkflowIsTheDeployWorkflow: where both settings
// name one workflow, deploy wins and the poll lists no checks, so a catch-up request is not acted on:
// a pass with a request and a stored PR-checks run in the poll's window left running makes no GitHub
// request with an installation token, and the request keeps no enumerated_at.
func TestDeliveryCheckCatchUpRunsNoReadWhereTheChecksWorkflowIsTheDeployWorkflow(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const running = 9701
	created := checksStart.Add(-30 * time.Minute)
	rig.putChecksRun(running, 1, created, created.Add(time.Minute), nil)
	rig.storeAsThePoll(running)
	done := checksStart.Add(-20 * time.Minute)
	rig.putChecksRun(running, 1, created, created.Add(time.Minute), &done)

	same := rig.settings
	same.PRChecksWorkflowPath = same.DeployWorkflowPath
	saved, err := PutSettings(rig.ctx, rig.pool, same, model.Actor{Kind: "system", ID: "delivery-test"})
	if err != nil {
		t.Fatalf("name the deploy workflow as the PR-checks workflow: %v", err)
	}
	rig.settings = saved
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	requireAsked(t, "a pass where one workflow is both settings", rig.pass(checksStart))
	rig.requireRunning(running, 1)
	rig.requireUnenumerated("after the pass", requested)
}

// TestDeliveryCheckCatchUpLeavesTheRequestUnenumeratedAfterAShortListing: GitHub answers the
// catch-up's listing with success, counting two runs in its window but returning one, with no link
// to a next page. The run it leaves out has no row. That listing is incomplete, so the request
// keeps no enumerated_at and check 2 before the listing stops cannot pass. Once GitHub lists the
// window whole, the next pass enumerates it: the left-out run is the one gap, stored with its jobs,
// and open is 0.
func TestDeliveryCheckCatchUpLeavesTheRequestUnenumeratedAfterAShortListing(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const listed, dropped = 9801, 9802
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(listed, 1, created, created, &done)
	rig.relayCompletion(listed, 1)
	droppedCreated, droppedDone := checksStart.Add(-25*time.Minute), checksStart.Add(-15*time.Minute)
	rig.putChecksRun(dropped, 1, droppedCreated, droppedCreated, &droppedDone)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	rig.github.listOnly(1)
	rig.pass(checksStart)
	rig.requireUnenumerated("after a listing that counted 2 runs and returned 1", requested)

	rig.github.listOnly(0)
	at := checksStart.Add(5 * time.Minute)
	rig.pass(at)
	rig.requireCompleted(dropped, 1, droppedDone)
	rig.requireEnumerated("after a whole listing", requested, at, 1, 0)
}

// TestDeliveryCheckCatchUpKeepsTheGapOfARunGitHubStillReportsRunning: the catch-up's read of a gap,
// a stored run in the poll's window, finds the run still in progress. Nothing proves its completion,
// so the gap stays open (gaps 1, open 1) after one listing and one run read, with no jobs read. Once
// GitHub reports it completed, the next pass reads the run and that attempt's jobs, stores both with
// the proof, and open is 0.
func TestDeliveryCheckCatchUpKeepsTheGapOfARunGitHubStillReportsRunning(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const running = 9811
	created := checksStart.Add(-30 * time.Minute)
	rig.putChecksRun(running, 1, created, created.Add(time.Minute), nil)
	rig.storeAsThePoll(running)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	requireAsked(t, "the pass while GitHub reports the run running", rig.pass(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), requested),
		rig.runRead(running),
		rig.listing(checksStart.Add(-70*time.Minute), checksStart))
	rig.requireRunning(running, 1)
	rig.requireEnumerated("while GitHub reports the run running", requested, checksStart, 1, 1)

	done := checksStart.Add(2 * time.Minute)
	rig.putChecksRun(running, 1, created, created.Add(time.Minute), &done)
	at := checksStart.Add(5 * time.Minute)
	requireAsked(t, "the pass after the run completed", rig.pass(at),
		rig.runRead(running),
		rig.attemptJobs(running, 1),
		rig.listing(checksStart.Add(-time.Hour), at))
	rig.requireCompleted(running, 1, done)
	rig.requireEnumerated("after the run completed", requested, checksStart, 1, 0)
}

// TestDeliveryCheckCatchUpKeepsTheGapOfARunWhoseJobsAreUnfinished: the gap's run, stored in the
// poll's window, has completed, but its attempt's jobs listing still holds a job that has not
// finished. The jobs write carries no final proof, so the gap stays open (gaps 1, open 1). Once the
// job has finished, the next pass reads the run and its jobs again, stores the jobs with the proof,
// and open is 0. The catch-up step runs alone: the old poll, later in a pass, lists the same run.
func TestDeliveryCheckCatchUpKeepsTheGapOfARunWhoseJobsAreUnfinished(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const running = 9821
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(running, 1, created, created.Add(time.Minute), nil)
	rig.storeAsThePoll(running)
	completed, _ := checksRunAnswer(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, running, 1, created, created.Add(time.Minute), &done)
	_, unfinished := checksRunAnswer(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, running, 1, created, created.Add(time.Minute), nil)
	rig.github.put(running, completed, unfinished)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	requireAsked(t, "the pass whose jobs listing holds an unfinished job", rig.catchUp(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), requested),
		rig.runRead(running),
		rig.attemptJobs(running, 1))
	if stored, _ := readStoredRun(t, rig.ctx, rig.pool, rig.settings.DeployRepo, running); stored.proof != nil {
		t.Fatalf("run %d carries the final jobs proof of attempt %d after a listing with an unfinished job, want none", running, *stored.proof)
	}
	rig.requireEnumerated("after the unfinished jobs listing", requested, checksStart, 1, 1)

	rig.putChecksRun(running, 1, created, created.Add(time.Minute), &done)
	requireAsked(t, "the pass after the job finished", rig.catchUp(checksStart.Add(5*time.Minute)),
		rig.runRead(running),
		rig.attemptJobs(running, 1))
	rig.requireCompleted(running, 1, done)
	rig.requireEnumerated("after the job finished", requested, checksStart, 1, 0)
}

// TestDeliveryCheckCatchUpKeepsTheGapOfARunReadWhileTheAppIsNotInstalled: a gap, a stored run in
// the poll's window, stays open after a failed run read. The next read of it meets a repository the
// App is not installed on, as during a temporary loss of the installation: that is no recovery of
// the run, so the gap stays open (open 1) and the run stays as stored. Once the App is installed
// again, a pass reads the run and its jobs, and open is 0. The catch-up step runs alone: the old
// poll, later in a pass, lists the same run.
func TestDeliveryCheckCatchUpKeepsTheGapOfARunReadWhileTheAppIsNotInstalled(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const running = 9831
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(running, 1, created, created.Add(time.Minute), nil)
	rig.storeAsThePoll(running)
	rig.putChecksRun(running, 1, created, created.Add(time.Minute), &done)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)
	rig.github.answerRunWith(running, http.StatusInternalServerError)
	rig.catchUp(checksStart)
	rig.requireEnumerated("after the failed read", requested, checksStart, 1, 1)

	rig.github.answerRunWith(running, 0)
	rig.github.fake.answerInstallation(rig.settings.DeployRepo, http.StatusNotFound)
	rig.reconcile.github = rig.github.recordingClient()
	at := checksStart.Add(5 * time.Minute)
	rig.catchUp(at)
	rig.requireRunning(running, 1)
	rig.requireEnumerated("after a read while the App was not installed", requested, checksStart, 1, 1)

	rig.github.fake.answerInstallation(rig.settings.DeployRepo, 0)
	requireAsked(t, "the pass after the App was installed again", rig.catchUp(at.Add(5*time.Minute)),
		rig.runRead(running),
		rig.attemptJobs(running, 1))
	rig.requireCompleted(running, 1, done)
	rig.requireEnumerated("after the App was installed again", requested, checksStart, 1, 0)
}

// TestDeliveryCheckCatchUpLeavesANewerStoredAttemptOverAStaleListing: the intake stored a run's
// attempt 3, completed, with attempt 3's final jobs proof, from its relayed completion. GitHub still
// answers attempt 2 for the run, in its listing and in its read by id, as a lagging replica does, so
// the catch-up's enumeration finds it a gap of attempt 2. The pass reads the gap's run by its id
// alone: GitHub's answer names an attempt below the later of the gap's attempt and the stored
// attempt 3, so it is a stale answer of a lagging replica, and no jobs of it are read. Dispatch's
// proof of attempt 3 closes no gap either, as no read of the catch-up's own proved it: the row stays
// completed attempt 3, with attempt 3's proof and jobs, and the gap stays open (gaps 1, open 1). The
// old poll does not run here, so only the catch-up writes.
func TestDeliveryCheckCatchUpLeavesANewerStoredAttemptOverAStaleListing(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const rerun = 9841
	created := checksStart.Add(-30 * time.Minute)
	secondStart, secondDone := checksStart.Add(-25*time.Minute), checksStart.Add(-20*time.Minute)
	thirdStart, thirdDone := checksStart.Add(-15*time.Minute), checksStart.Add(-5*time.Minute)
	rig.putChecksRun(rerun, 3, created, thirdStart, &thirdDone)
	rig.relayCompletion(rerun, 3)
	rig.requireCompleted(rerun, 3, thirdDone)
	stale, staleJobs := checksRunAnswer(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, rerun, 2, created, secondStart, &secondDone)
	rig.github.put(rerun, stale, staleJobs)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	requireAsked(t, "the request's pass", rig.catchUp(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), requested), rig.runRead(rerun))
	rig.requireCompleted(rerun, 3, thirdDone)
	rig.requireEnumerated("after the request's pass", requested, checksStart, 1, 1)
}

// TestDeliveryCheckCatchUpReadsAgainARunWhoseStoredJobsNoLongerMatchTheirProof is the control of
// TestDeliveryCheckCatchUpReadsNoRunThePollWouldSkip: the poll stored a completed run in its window
// with attempt 1's final jobs proof from that attempt's numbered listing, but a stored job row has
// changed since that proof, so the rows no longer match its digest. The poll's skip rule would read
// the run's jobs again, and the catch-up does not trust that proof either: the run is a gap, read
// once with its attempt's jobs, which restores the job, and the request ends with gaps 1 and open 0.
func TestDeliveryCheckCatchUpReadsAgainARunWhoseStoredJobsNoLongerMatchTheirProof(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const proved = 9851
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(proved, 1, created, created.Add(time.Minute), &done)
	rig.storeAsThePoll(proved)
	if _, err := rig.pool.Exec(rig.ctx, `update delivery_run_jobs set conclusion = 'failure' where repo = $1 and run_id = $2`,
		rig.settings.DeployRepo, int64(proved)); err != nil {
		t.Fatalf("change the stored job after its proof: %v", err)
	}
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	requireAsked(t, "the pass after the request", rig.pass(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), requested),
		rig.runRead(proved),
		rig.attemptJobs(proved, 1),
		rig.listing(checksStart.Add(-70*time.Minute), checksStart))
	rig.requireCompleted(proved, 1, done)
	if stored, _ := readStoredRun(t, rig.ctx, rig.pool, rig.settings.DeployRepo, proved); len(stored.jobs) != 1 ||
		stored.jobs[0].Conclusion == nil || *stored.jobs[0].Conclusion != DeliveryJobConclusionSuccess {
		t.Fatalf("run %d's stored jobs = %+v, want its one job read again from GitHub as a success", proved, stored.jobs)
	}
	rig.requireEnumerated("after the request's pass", requested, checksStart, 1, 0)
}

// TestDeliveryCheckCatchUpActsOnNoRequestOfAWorkflowTheSettingsNoLongerName: an operator requested a
// catch-up while the settings named PR-checks workflow A, and a stored run of A in the poll's window
// was left running. The settings then name workflow B. The request belongs to A, so the next pass
// neither enumerates it nor reads anything for it: it makes only the poll's listing of B, the request
// keeps no enumerated_at, and the run stays as stored.
func TestDeliveryCheckCatchUpActsOnNoRequestOfAWorkflowTheSettingsNoLongerName(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const running = 9861
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(running, 1, created, created.Add(time.Minute), nil)
	rig.storeAsThePoll(running)
	rig.putChecksRun(running, 1, created, created.Add(time.Minute), &done)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	other := rig.settings
	other.PRChecksWorkflowPath = ".github/workflows/checks-b.yml"
	saved, err := PutSettings(rig.ctx, rig.pool, other, model.Actor{Kind: "system", ID: "delivery-test"})
	if err != nil {
		t.Fatalf("name workflow B as the PR-checks workflow: %v", err)
	}
	rig.settings = saved
	if err := StartBackfillProgress(rig.ctx, rig.pool, checksBackfillStep, runsProgressScope(saved.DeployRepo, saved.PRChecksWorkflowPath), checksStart, checksStart); err != nil {
		t.Fatalf("finish workflow B's checks backfill: %v", err)
	}
	scope := runsStepScope(saved.DeployRepo, saved.PRChecksWorkflowPath, saved.Production())
	if err := RecordReconcileProgress(rig.ctx, rig.pool, checksRunsStep, scope, checksStart.Add(-10*time.Minute)); err != nil {
		t.Fatalf("record the poll's progress over workflow B: %v", err)
	}

	requireAsked(t, "a pass after the settings named workflow B", rig.pass(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), checksStart))
	rig.requireRunning(running, 1)
	rig.requireUnenumerated("after the pass", requested)
}

// TestDeliveryCheckCatchUpReadsAGapWhoseRunWasProvedSinceItsLastRead: a gap, a stored run in the
// poll's window, stays open after a failed run read, and the run's completion and its final jobs
// proof, from the attempt's numbered listing, are then stored by the intake from its relayed
// completion. A stored proof closes no gap: only the catch-up's own read of the run by its id and of
// that attempt's whole numbered jobs listing does, so the next pass reads both and closes the gap
// (open 0, closed 1). The catch-up step runs alone: the old poll, later in a pass, lists the same
// run.
func TestDeliveryCheckCatchUpReadsAGapWhoseRunWasProvedSinceItsLastRead(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const running = 9871
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(running, 1, created, created.Add(time.Minute), nil)
	rig.storeAsThePoll(running)
	rig.putChecksRun(running, 1, created, created.Add(time.Minute), &done)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)
	rig.github.answerRunWith(running, http.StatusInternalServerError)
	rig.catchUp(checksStart)
	rig.requireEnumerated("after the failed read", requested, checksStart, 1, 1)

	rig.github.answerRunWith(running, 0)
	rig.relayCompletion(running, 1)
	rig.requireCompleted(running, 1, done)
	requireAsked(t, "the pass after the run was proved", rig.catchUp(checksStart.Add(5*time.Minute)),
		rig.runRead(running), rig.attemptJobs(running, 1))
	rig.requireCompleted(running, 1, done)
	rig.requireEnumerated("after the pass", requested, checksStart, 1, 0)
	rig.requireOutcomes("after the pass", requested, 0, 1, 0)
	rig.requireGap("after the pass", requested, running, "closed", "", 2)
}

func requireCatchUpLine(t *testing.T, records *logtest.Recorder, what string, want map[string]string) {
	t.Helper()
	var lines []map[string]string
	for _, record := range records.Records() {
		if record.Message != "dispatch delivery: check catch-up" {
			continue
		}
		fields := map[string]string{}
		record.Attrs(func(attr slog.Attr) bool {
			fields[attr.Key] = attr.Value.Resolve().String()
			return true
		})
		lines = append(lines, fields)
	}
	if len(lines) != 1 {
		t.Fatalf("%s logged %d `dispatch delivery: check catch-up` lines (%v), want one", what, len(lines), lines)
	}
	for name, value := range want {
		if got, held := lines[0][name]; !held || got != value {
			t.Errorf("%s: the check catch-up line's %s = %q (logged %v), want %s", what, name, got, held, value)
		}
	}
}

// TestDeliveryCheckCatchUpLogsTheGitHubRequestsItSpent: a pass reads one gap whose attempt's jobs
// GitHub lists on two pages, with the installation token already minted. Its GitHub requests are
// the catch-up's listing page, one run read and two jobs pages, beside the poll's own listing. The
// pass's one `dispatch delivery: check catch-up` line counts the 4 requests the pass's budget let
// through (requests), says the budget did not end the pass (capped false), and counts the request's
// gaps by outcome: gaps 1, open 0, closed 1, unavailable 0.
func TestDeliveryCheckCatchUpLogsTheGitHubRequestsItSpent(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	var records logtest.Recorder
	rig.reconcile.log = slog.New(&records)
	const running = 9881
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(running, 1, created, created.Add(time.Minute), nil)
	rig.storeAsThePoll(running)
	completed, _ := checksRunAnswer(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, running, 1, created, created.Add(time.Minute), &done)
	var jobs []map[string]any
	for i, name := range []string{"checks-a", "checks-b"} {
		jobs = append(jobs, map[string]any{
			"id": int64(running*10 + i), "name": name, "run_attempt": 1, "head_sha": completed["head_sha"], "status": "completed",
			"conclusion": "success", "started_at": formatWindowBound(created.Add(time.Minute)), "completed_at": formatWindowBound(done), "steps": []any{},
		})
	}
	rig.github.put(running, completed, jobs)
	rig.github.pageJobs(1)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	requireAsked(t, "the pass after the request", rig.pass(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), requested),
		rig.runRead(running),
		rig.attemptJobs(running, 1),
		rig.attemptJobs(running, 1),
		rig.listing(checksStart.Add(-70*time.Minute), checksStart))
	if stored, _ := readStoredRun(t, rig.ctx, rig.pool, rig.settings.DeployRepo, running); stored.proof == nil || *stored.proof != 1 || len(stored.jobs) != 2 {
		t.Fatalf("run %d holds jobs %+v with the final proof of attempt %s, want both jobs with attempt 1's proof", running, stored.jobs, describeCount(stored.proof))
	}
	rig.requireEnumerated("after the request's pass", requested, checksStart, 1, 0)
	requireCatchUpLine(t, &records, "the pass", map[string]string{
		"requests": "4", "capped": "false", "reread_proved": "false", "enumerated": "true",
		"gaps": "1", "open": "0", "closed": "1", "unavailable": "0",
	})
}

// TestDeliveryCheckCatchUpReadsNoRunThePollWouldSkip: the poll stored a completed PR-checks run
// created in its window, with attempt 1's final jobs proof from GitHub's numbered listing of that
// attempt's jobs, and its job rows still match that proof. The poll's own rule
// (ListRunIDsSkippingJobs) reads nothing more of such a run, so the drain cannot have dropped
// anything the poll would have stored of it, and it is no gap: after an operator's request the pass
// makes only the catch-up's one listing and the poll's, reads no run and no jobs, and the request
// ends with gaps 0 and open 0.
// TestDeliveryCheckCatchUpReadsAgainARunWhoseStoredJobsNoLongerMatchTheirProof is its control.
func TestDeliveryCheckCatchUpReadsNoRunThePollWouldSkip(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const polled = 9931
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(polled, 1, created, created.Add(time.Minute), &done)
	rig.storeAsThePoll(polled)
	rig.requireCompleted(polled, 1, done)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	requireAsked(t, "the pass after the request", rig.pass(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), requested),
		rig.listing(checksStart.Add(-70*time.Minute), checksStart))
	rig.requireCompleted(polled, 1, done)
	rig.requireEnumerated("after the request's pass", requested, checksStart, 0, 0)
}

// TestDeliveryCheckCatchUpSendsAtMostOneHundredRequestsAPass: 101 PR-checks runs were created and
// completed in the poll's window after its last pass, and every envelope of each reached an old
// listener pod, so none has a row. The installation token is minted before the passes (the cold
// token's requests are TestDeliveryCheckCatchUpSpendsItsBudgetOnTheTokenAndEachRedirectHop's). After
// an operator's request, a pass of the catch-up sends exactly 100 GitHub requests, the budget of one
// pass: the 11 pages of its listing, which GitHub answers ten runs a page, the read by id and the
// numbered jobs listing of each of the 44 lowest runs, each run stored with its proof, and the read
// of the 45th, whose jobs listing the budget refuses: that gap stays open with its try. Its `dispatch
// delivery: check catch-up` line says the budget ended it (requests 100, capped true), with gaps 101,
// open 57 and closed 44. The next pass reads the 50 lowest gaps no pass has tried, run and jobs, and
// the budget refuses the read of the 51st, which keeps its try too (requests 100, capped true, open
// 7). The pass after it reads the 5 gaps no pass has tried, then the gap the first pass tried, then
// the one the second tried, each with its run and its jobs (requests 14, capped false), and leaves
// open 0 and closed 101. The catch-up step runs alone: the old poll, later in a pass, lists the same
// runs.
func TestDeliveryCheckCatchUpSendsAtMostOneHundredRequestsAPass(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const first, runs, perPass, listingPages = int64(20001), 101, 100, 11
	const proved = (perPass - listingPages) / 2
	created := func(i int64) time.Time { return checksStart.Add(-50*time.Minute + time.Duration(i)*10*time.Second) }
	done := func(i int64) time.Time { return created(i).Add(5 * time.Minute) }
	for i := int64(0); i < runs; i++ {
		at, end := created(i), done(i)
		rig.putChecksRun(first+i, 1, at, at, &end)
	}
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)
	rig.warmToken()
	readGaps := func(from, to int64) []string {
		var asked []string
		for i := from; i <= to; i++ {
			asked = append(asked, rig.runRead(first+i), rig.attemptJobs(first+i, 1))
		}
		return asked
	}

	var records logtest.Recorder
	rig.reconcile.log = slog.New(&records)
	asked := rig.catchUp(checksStart)
	if len(asked) != perPass {
		t.Fatalf("the first pass sent %d GitHub requests, want exactly %d, the budget of one pass", len(asked), perPass)
	}
	want := append(rig.listingPages(checksStart.Add(-70*time.Minute), requested, 1, listingPages), readGaps(0, proved-1)...)
	requireAsked(t, "the first pass", asked, append(want, rig.runRead(first+proved))...)
	rig.requireCompleted(first, 1, done(0))
	rig.requireCompleted(first+proved-1, 1, done(proved-1))
	rig.requireEnumerated("after the first pass", requested, checksStart, runs, runs-proved)
	rig.requireGap("after the first pass, whose budget refused the gap's jobs read", requested, first+proved, "", "", 1)
	requireCatchUpLine(t, &records, "the first pass", map[string]string{
		"requests": "100", "capped": "true", "enumerated": "true", "gaps": "101", "open": "57", "closed": "44", "unavailable": "0",
	})

	var second logtest.Recorder
	rig.reconcile.log = slog.New(&second)
	requireAsked(t, "the second pass", rig.catchUp(checksStart.Add(5*time.Minute)), readGaps(proved+1, proved+50)...)
	rig.requireGap("after the second pass, whose budget refused the gap's run read", requested, first+proved+51, "", "", 1)
	rig.requireEnumerated("after the second pass", requested, checksStart, runs, 7)
	requireCatchUpLine(t, &second, "the second pass", map[string]string{
		"requests": "100", "capped": "true", "open": "7", "closed": "94", "unavailable": "0",
	})

	var third logtest.Recorder
	rig.reconcile.log = slog.New(&third)
	want = append(readGaps(proved+52, runs-1), readGaps(proved, proved)...)
	requireAsked(t, "the third pass", rig.catchUp(checksStart.Add(10*time.Minute)), append(want, readGaps(proved+51, proved+51)...)...)
	for i := int64(proved); i < runs; i++ {
		rig.requireCompleted(first+i, 1, done(i))
	}
	rig.requireEnumerated("after the third pass", requested, checksStart, runs, 0)
	requireCatchUpLine(t, &third, "the third pass", map[string]string{
		"requests": "14", "capped": "false", "open": "0", "closed": "101", "unavailable": "0",
	})
}

// TestDeliveryCheckCatchUpResumesItsListingAfterTheWindowsItListedInFull: 1,510 PR-checks runs were
// created and completed after the poll's last pass, in its window: from 16:50:00, 70 minutes before
// the first pass, to the request 4,000 seconds later. Every envelope of each reached an old listener
// pod, so none has a row. The installation token is minted before the passes. GitHub lists ten runs
// a page, and the catch-up halves each window GitHub counts more than 500 runs in, so the listing
// takes more than two passes' 100 requests. The first pass sends the first page of the whole window
// and of its first half, the 50 pages of the 500 runs in the first quarter, and 48 pages of the
// second quarter, where the budget ends it with the request unenumerated and the second quarter
// recorded as the window it began (pending_until). The next pass lists no run created before the end
// of the first quarter, the last window the first pass listed in full; it starts at that end, since
// windows meet at their shared second, so no fraction of a second falls between them. It lists the
// second quarter first, whole, in 50 pages, then sends the first page of the second half, lists the
// 470 runs of that half's first half (created from second 2,500 to 2,969) in 47 pages, and sends 2
// pages of the 40 runs after them, where the budget ends it. The third pass lists only those 40
// runs, in 4 pages, and records the enumeration with gaps 1,510. With the rest of its 100 requests
// it reads the 48 lowest gaps, each by its id and its attempt's numbered jobs, and leaves open
// 1,462. Each pass's check catch-up line counts its 100 requests and says the budget ended it. The
// catch-up step runs alone: the old poll, later in a pass, lists the same runs.
func TestDeliveryCheckCatchUpResumesItsListingAfterTheWindowsItListedInFull(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	since := checksStart.Add(-70 * time.Minute)
	at := func(seconds int) time.Time { return since.Add(time.Duration(seconds) * time.Second) }
	done := func(seconds int) time.Time { return at(seconds).Add(5 * time.Minute) }
	const first, read = int64(30001), 48
	id := first
	for _, cluster := range []struct{ from, runs int }{{10, 500}, {1100, 500}, {2500, 470}, {3300, 40}} {
		for i := range cluster.runs {
			end := done(cluster.from + i)
			rig.putChecksRun(id, 1, at(cluster.from+i), at(cluster.from+i), &end)
			id++
		}
	}
	runs := int(id - first)
	requested := at(4000)
	rig.request(requested)
	rig.warmToken()

	var firstLog logtest.Recorder
	rig.reconcile.log = slog.New(&firstLog)
	firstPass := rig.catchUp(checksStart)
	rig.requireUnenumerated("after the first pass", requested)
	requireCatchUpLine(t, &firstLog, "the first pass", map[string]string{"enumerated": "false", "requests": "100", "capped": "true"})

	var secondLog logtest.Recorder
	rig.reconcile.log = slog.New(&secondLog)
	secondPass := rig.catchUp(checksStart.Add(5 * time.Minute))
	for _, asked := range secondPass {
		if from, listing := listingFrom(t, asked); listing && from.Before(at(1000)) {
			t.Fatalf("the second pass asked %s, which lists again runs created before %s, the end of the window the first pass listed in full; want each listing of the second pass to start at it or later",
				asked, formatWindowBound(at(1000)))
		}
	}
	want := append([]string{rig.listing(since, requested), rig.listing(since, at(2000))}, rig.listingPages(since, at(1000), 1, 50)...)
	requireAsked(t, "the first pass", firstPass, append(want, rig.listingPages(at(1000), at(2000), 1, 48)...)...)
	want = append(rig.listingPages(at(1000), at(2000), 1, 50), rig.listing(at(2000), requested))
	want = append(want, rig.listingPages(at(2000), at(3000), 1, 47)...)
	requireAsked(t, "the second pass", secondPass, append(want, rig.listingPages(at(3000), requested, 1, 2)...)...)
	rig.requireUnenumerated("after the second pass", requested)
	requireCatchUpLine(t, &secondLog, "the second pass", map[string]string{"enumerated": "false", "requests": "100", "capped": "true"})

	var thirdLog logtest.Recorder
	rig.reconcile.log = slog.New(&thirdLog)
	third := checksStart.Add(10 * time.Minute)
	want = rig.listingPages(at(3000), requested, 1, 4)
	for gap := first; gap < first+read; gap++ {
		want = append(want, rig.runRead(gap), rig.attemptJobs(gap, 1))
	}
	requireAsked(t, "the third pass", rig.catchUp(third), want...)
	rig.requireEnumerated("after the third pass", requested, third, runs, runs-read)
	rig.requireCompleted(first, 1, done(10))
	rig.requireCompleted(first+read-1, 1, done(10+read-1))
	requireCatchUpLine(t, &thirdLog, "the third pass", map[string]string{
		"enumerated": "true", "gaps": strconv.Itoa(runs), "open": strconv.Itoa(runs - read), "closed": strconv.Itoa(read), "unavailable": "0",
		"requests": "100", "capped": "true",
	})
}

// TestDeliveryCheckCatchUpReadsTheLeastRecentlyTriedGapsFirst: the poll stored 120 PR-checks runs of
// its window in progress, and GitHub still reports each running, so each gap the catch-up reads costs
// one run read and stays open. The first pass lists the runs in 12 pages and reads the 88 lowest; the
// budget refuses the read of the 89th, which keeps the try the pass recorded before it. The next pass
// reads first the 31 gaps no pass has tried, then the 69 lowest of those the first pass tried, and the
// budget refuses the 70th, which keeps that pass's try. The pass after it reads first the 19 gaps only
// the first pass tried, then the 81 lowest of those the second pass tried. So a pass reads first the
// open gaps no pass has tried, then the others by the pass that last tried them, oldest first, and by
// run within a pass, and a read the budget refused counts as a try. The catch-up step runs alone: the
// old poll, later in a pass, lists the same runs.
func TestDeliveryCheckCatchUpReadsTheLeastRecentlyTriedGapsFirst(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const first, runs = int64(40001), 120
	last := first + runs - 1
	for i := range int64(runs) {
		created := checksStart.Add(-60*time.Minute + time.Duration(i)*10*time.Second)
		rig.putChecksRun(first+i, 1, created, created.Add(time.Minute), nil)
		rig.storeAsThePoll(first + i)
	}
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	requireAsked(t, "the first pass", rig.catchUp(checksStart),
		append(rig.listingPages(checksStart.Add(-70*time.Minute), requested, 1, 12), rig.runReads(first, first+87)...)...)
	rig.requireEnumerated("after the first pass", requested, checksStart, runs, runs)
	requireAsked(t, "the second pass, which reads the 31 gaps no pass tried before a gap the first pass tried",
		rig.catchUp(checksStart.Add(5*time.Minute)), append(rig.runReads(first+89, last), rig.runReads(first, first+68)...)...)
	rig.requireGap("after the second pass: the first pass's budget refused the gap's read and kept its try", requested, first+88, "", "", 1)
	third := append(rig.runReads(first+70, first+88), rig.runReads(first, first+69)...)
	requireAsked(t, "the third pass, which reads the 19 gaps only the first pass tried before a gap the second pass tried",
		rig.catchUp(checksStart.Add(10*time.Minute)), append(third, rig.runReads(first+89, first+99)...)...)
	rig.requireEnumerated("after the third pass", requested, checksStart, runs, runs)
	rig.requireRunning(first, 1)
}

// TestDeliveryCheckCatchUpReadsAnAttemptLaterThanItsUnfetchableJobsMark: the poll stored three
// PR-checks runs of its window completed, each while GitHub answered its jobs listing with 404, so it
// marked the jobs of each unfetchable: runs A and B at attempt 1, run C at attempt 2. Attempt 2 of A
// and C completes, and every envelope of those attempts reached an old listener pod. The poll's next
// pass lists A and C at attempt 2. It reads nothing of C, whose mark is of the attempt listed. A's
// mark is of attempt 1, so the poll stores A as attempt 2 completed and reads attempt 2's jobs, which
// GitHub answers with 500: A keeps attempt 1's mark and no jobs, and the poll records no progress.
// B's attempt 2 completes after that pass. After an operator's request the catch-up's one listing
// names all three at attempt 2. A jobs-unfetchable mark hides no gap, whichever attempt it was set
// at: A is a gap at its stored attempt 2, read once and with attempt 2's numbered jobs, B is a gap
// the listing names at attempt 2, read by its id and stored with attempt 2's numbered jobs, and C,
// marked at the attempt GitHub lists, with no final jobs proof, is a gap too, read once and with
// attempt 2's numbered jobs. All three end proved at attempt 2, C's mark cleared by the write of its
// jobs. The request ends with gaps 3 and open 0.
func TestDeliveryCheckCatchUpReadsAnAttemptLaterThanItsUnfetchableJobsMark(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const a, b, c = 9991, 9992, 9993
	repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	created, firstDone := checksStart.Add(-40*time.Minute), checksStart.Add(-35*time.Minute)
	secondStart, secondDone := checksStart.Add(-30*time.Minute), checksStart.Add(-25*time.Minute)
	for _, id := range []int64{a, b} {
		markedAtOne, _ := checksRunAnswer(repo, path, id, 1, created, created, &firstDone)
		rig.storeAsThePollWhileItsJobsAreGone(markedAtOne)
	}
	markedAtTwo, _ := checksRunAnswer(repo, path, c, 2, created, secondStart, &secondDone)
	rig.storeAsThePollWhileItsJobsAreGone(markedAtTwo)
	rig.putChecksRun(a, 2, created, secondStart, &secondDone)
	rig.putChecksRun(c, 2, created, secondStart, &secondDone)
	rig.github.answerJobsWith(a, "2", http.StatusInternalServerError)

	since := checksStart.Add(-70 * time.Minute)
	requireAsked(t, "the poll's pass before the request", rig.pass(checksStart), rig.listing(since, checksStart), rig.attemptJobs(a, 2))
	if stored, _ := readStoredRun(t, rig.ctx, rig.pool, repo, a); stored.run.RunAttempt == nil || *stored.run.RunAttempt != 2 ||
		stored.run.CompletedAt == nil || !stored.run.CompletedAt.Equal(secondDone) {
		t.Fatalf("after the poll's pass run %d is stored as attempt %s completed %s, want attempt 2 completed at %s",
			a, describeCount(stored.run.RunAttempt), describeMoment(stored.run.CompletedAt), describeMoment(&secondDone))
	}
	rig.requireJobsUnfetchable(a)

	rig.github.answerJobsWith(a, "2", 0)
	laterStart, laterDone := checksStart.Add(time.Minute), checksStart.Add(3*time.Minute)
	rig.putChecksRun(b, 2, created, laterStart, &laterDone)
	requested, at := checksStart.Add(4*time.Minute), checksStart.Add(5*time.Minute)
	rig.request(requested)
	requireAsked(t, "the pass after the request", rig.pass(at),
		rig.listing(since, requested),
		rig.runRead(a), rig.attemptJobs(a, 2),
		rig.runRead(b), rig.attemptJobs(b, 2),
		rig.runRead(c), rig.attemptJobs(c, 2),
		rig.listing(since, at))
	rig.requireCompleted(a, 2, secondDone)
	rig.requireCompleted(b, 2, laterDone)
	rig.requireCompleted(c, 2, secondDone)
	if rig.jobsMarkedUnfetchable(c) {
		t.Fatalf("run %d keeps its jobs-unfetchable mark after the catch-up wrote attempt 2's numbered jobs, want it cleared", c)
	}
	rig.requireEnumerated("after the request's pass", requested, at, 3, 0)
}

// TestDeliveryCheckCatchUpReadsAnAttemptStoredWhileThePollReadAnEarlierAttemptsJobs: the poll lists
// a PR-checks run at attempt 1, completed, and stores it. While its read of attempt 1's numbered jobs
// waits on GitHub, another pass stores the rerun's attempt 2 in progress from GitHub's listing, and
// GitHub then answers the poll's jobs read with 404. That failure was attempt 1's: it sets no jobs
// mark on the row, which holds attempt 2 now, and hides no attempt 2 from the catch-up. Attempt 2
// then completes, and every envelope of its completion reached an old listener pod. After an
// operator's request the catch-up's listing names the run at attempt 2, and the run is a gap: the
// pass reads the run once and attempt 2's numbered jobs, stores both with the proof, and the request
// ends with gaps 1 and open 0. The poll's own listing then reads nothing more of the run.
func TestDeliveryCheckCatchUpReadsAnAttemptStoredWhileThePollReadAnEarlierAttemptsJobs(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const rerun = 9995
	created, firstDone := checksStart.Add(-40*time.Minute), checksStart.Add(-35*time.Minute)
	secondStart, secondDone := checksStart.Add(-2*time.Minute), checksStart.Add(2*time.Minute)
	rig.putChecksRun(rerun, 1, created, created, &firstDone)
	secondRunning, secondJobs := checksRunAnswer(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, rerun, 2, created, secondStart, nil)
	listedRunning := StoredRun(rig.settings.DeployRepo, DeliveryRunKindPRChecks, fetchedOf(t, secondRunning))
	rig.github.answerJobsWith(rerun, "1", http.StatusNotFound)
	rig.github.onJobsRead(rerun, func() {
		rig.github.put(rerun, secondRunning, secondJobs)
		if _, err := storeRunNotOlder(rig.ctx, rig.pool, listedRunning); err != nil {
			t.Errorf("store attempt 2 from GitHub's listing while the poll reads attempt 1's jobs: %v", err)
		}
	})
	requireAsked(t, "the poll's pass whose jobs read of attempt 1 GitHub answers with 404", rig.pass(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), checksStart), rig.attemptJobs(rerun, 1))
	rig.requireRunning(rerun, 2)
	if rig.jobsMarkedUnfetchable(rerun) {
		t.Fatalf("run %d holds a jobs unfetchable marker after GitHub answered the jobs read of attempt 1 with 404, want none: the row holds attempt 2", rerun)
	}

	rig.github.answerJobsWith(rerun, "1", 0)
	rig.putChecksRun(rerun, 2, created, secondStart, &secondDone)
	requested, at := checksStart.Add(4*time.Minute), checksStart.Add(5*time.Minute)
	rig.request(requested)
	requireAsked(t, "the pass after the request", rig.pass(at),
		rig.listing(checksStart.Add(-time.Hour), requested),
		rig.runRead(rerun), rig.attemptJobs(rerun, 2),
		rig.listing(checksStart.Add(-time.Hour), at))
	rig.requireCompleted(rerun, 2, secondDone)
	rig.requireEnumerated("after the request's pass", requested, at, 1, 0)
}

// TestDeliveryCheckCatchUpReadsNoStoredRunOfTheWorkflowTheSettingsMadeTheDeployWorkflow: while the
// settings named PR-checks workflow A, the poll stored a push run of A on main, in progress, as a
// PR-checks run. An operator then saves settings that make A the deploy workflow and B the PR-checks
// workflow, and requests a catch-up. The request is B's: its pass lists B's runs once and selects no
// stored run of A, so it reads nothing of that run and ends with gaps 0 and open 0. The run then
// completes, and the intake stores its completion as a deploy run. The next pass makes no catch-up
// request, and the row stays the deploy run the intake stored. The catch-up step runs alone: the old
// poll, later in a pass, lists B's runs.
func TestDeliveryCheckCatchUpReadsNoStoredRunOfTheWorkflowTheSettingsMadeTheDeployWorkflow(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const mainRun = 9997
	repo, workflowA := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(2*time.Minute)
	rig.putPushRun(mainRun, workflowA, created, nil)
	rig.storeAsThePoll(mainRun)
	rig.requireRunning(mainRun, 1)

	switched := rig.settings
	switched.DeployWorkflowPath, switched.PRChecksWorkflowPath = workflowA, ".github/workflows/checks-b.yml"
	rig.saveSettings("make workflow A the deploy workflow and B the PR-checks workflow", switched)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	first := rig.catchUp(checksStart)
	rig.putPushRun(mainRun, workflowA, created, &done)
	rig.relayEnvelope(mainRun, 1, "completed")
	requireDeployRun := func(when string) {
		t.Helper()
		stored, found := readStoredRun(t, rig.ctx, rig.pool, repo, mainRun)
		if !found || stored.run.Kind != DeliveryRunKindDeploy || stored.run.CompletedAt == nil || !stored.run.CompletedAt.Equal(done) {
			t.Fatalf("%s: run %d is stored as a %s run completed %s (found %v), want the deploy run the intake stored, completed at %s",
				when, mainRun, stored.run.Kind, describeMoment(stored.run.CompletedAt), found, describeMoment(&done))
		}
	}
	requireDeployRun("after the intake stored the completion")
	second := rig.catchUp(checksStart.Add(5 * time.Minute))
	requireDeployRun("after the next catch-up pass")
	requireAsked(t, "the request's pass", first, rig.listing(checksStart.Add(-70*time.Minute), requested))
	requireAsked(t, "the pass after the finished request", second)
	rig.requireEnumerated("after the request's pass", requested, checksStart, 0, 0)
}

// TestDeliveryCheckCatchUpProvesAndSettlesDeployRowsOfTheWorkflowNowNamedForPRChecks: while the
// settings named workflow A the deploy workflow, the intake stored two push runs of A on main, X and
// Y, in progress, as deploy runs. Both complete, and every envelope of each completion reached an old
// listener pod. An operator saves settings that name A the PR-checks workflow and another workflow
// the deploy workflow, and requests a catch-up. Its pass lists A once and finds both runs as gaps,
// and reads each by its id. GitHub deletes X after that read, so the numbered jobs read of X answers
// 404 and its gap stays open, its first try counted. Y is stored as a PR-checks run, completed, with
// its final jobs proof: its row was stored as a deploy run of A, and A is the PR-checks workflow now.
// The next pass reads X, and GitHub answers 404, and the read of the repository in the same pass
// answers 200: X is proved deleted, and the request ends with gaps 2, open 0, closed 1, deleted 1
// and unavailable 0, while X's row stays the deploy run the intake stored, with no jobs mark. The
// catch-up step runs alone: the old poll, later in a pass, lists A.
func TestDeliveryCheckCatchUpProvesAndSettlesDeployRowsOfTheWorkflowNowNamedForPRChecks(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const deleted, kept = 9998, 9999
	workflowA := rig.settings.DeployWorkflowPath
	created := map[int64]time.Time{deleted: checksStart.Add(-40 * time.Minute), kept: checksStart.Add(-35 * time.Minute)}
	done := map[int64]time.Time{deleted: checksStart.Add(-25 * time.Minute), kept: checksStart.Add(-20 * time.Minute)}
	requireDeployRunInProgress := func(id int64, when string) {
		t.Helper()
		stored, found := readStoredRun(t, rig.ctx, rig.pool, rig.settings.DeployRepo, id)
		if marked := rig.jobsMarkedUnfetchable(id); !found || stored.run.Kind != DeliveryRunKindDeploy || stored.run.CompletedAt != nil || marked {
			t.Fatalf("%s: run %d is stored as a %s run completed %s, jobs marked unfetchable %v (found %v), want the deploy run in progress the intake stored, with no jobs mark",
				when, id, stored.run.Kind, describeMoment(stored.run.CompletedAt), marked, found)
		}
	}
	for _, id := range []int64{deleted, kept} {
		rig.putPushRun(id, workflowA, created[id], nil)
		rig.relayEnvelope(id, 1, "in_progress")
		requireDeployRunInProgress(id, "after the intake stored the run")
		end := done[id]
		rig.putPushRun(id, workflowA, created[id], &end)
	}

	switched := rig.settings
	switched.PRChecksWorkflowPath, switched.DeployWorkflowPath = workflowA, ".github/workflows/release.yml"
	rig.saveSettings("make workflow A the PR-checks workflow and another the deploy workflow", switched)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)
	rig.github.onJobsRead(deleted, func() { rig.github.remove(deleted) })
	first := rig.catchUp(checksStart)
	second := rig.catchUp(checksStart.Add(5 * time.Minute))

	rig.requireEnumerated("after GitHub answered the read of the deleted run with 404", requested, checksStart, 2, 0)
	rig.requireCompleted(kept, 1, done[kept])
	rig.requireFinalJobsProof(kept)
	requireDeployRunInProgress(deleted, "after the catch-up settled its gap")
	requireAsked(t, "the request's pass", first, rig.listing(checksStart.Add(-70*time.Minute), requested),
		rig.runRead(deleted), rig.attemptJobs(deleted, 1), rig.runRead(kept), rig.attemptJobs(kept, 1))
	requireAsked(t, "the pass after GitHub deleted run X", second, rig.runRead(deleted), rig.repositoryRead())
	rig.requireOutcomes("after GitHub answered the read of the deleted run with 404", requested, 0, 1, 0)
	rig.requireDeletedCount("after GitHub answered the read of the deleted run with 404", requested, 1)
	rig.requireGap("after GitHub answered the read of the deleted run with 404", requested, deleted, "deleted", "", 2)
	rig.requireDeletionReads("after GitHub answered the read of the deleted run with 404", requested, deleted, "404", "200")
}

// TestDeliveryCheckCatchUpClassifiesADeployRowOfThePRChecksPathBeforeItsProof: while the settings
// named workflow A the deploy workflow, the intake stored two push runs of A on main from their
// completed envelopes, as deploy runs, each while GitHub still listed its job as running, so neither
// holds a jobs proof: X at attempt 2, completed at 17:50 as a success, and Y, the control, at attempt
// 1. An operator saves settings that name A the PR-checks workflow and another workflow the deploy
// workflow, and requests a catch-up. GitHub now answers X with a delayed snapshot of attempt 2,
// completed earlier, at 17:40, as a failure, and Y at attempt 2, completed; every envelope of Y's
// attempt 2 reached an old listener pod. The pass lists A once, reads each run by its id and attempt
// 2's jobs of each by number. X's row is a PR-checks run now, keeps its newer completion and its
// conclusion, and holds attempt 2's final jobs proof. Y's row held the older attempt 1, so attempt 2
// is stored over it, a PR-checks run with its final jobs proof. Both gaps close: gaps 2, open 0. The
// catch-up step runs alone: the old poll, later in a pass, lists A.
func TestDeliveryCheckCatchUpClassifiesADeployRowOfThePRChecksPathBeforeItsProof(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const delayed, rerun = 9975, 9976
	repo, workflowA := rig.settings.DeployRepo, rig.settings.DeployWorkflowPath
	created, firstDone := checksStart.Add(-40*time.Minute), checksStart.Add(-35*time.Minute)
	secondStart, staleDone := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rerunDone, newerDone := checksStart.Add(-15*time.Minute), checksStart.Add(-10*time.Minute)
	requireDeployRow := func(id int64, attempt int, done time.Time) {
		t.Helper()
		stored, found := readStoredRun(t, rig.ctx, rig.pool, repo, id)
		if !found || stored.run.Kind != DeliveryRunKindDeploy || stored.run.RunAttempt == nil || *stored.run.RunAttempt != attempt ||
			stored.run.CompletedAt == nil || !stored.run.CompletedAt.Equal(done) || stored.proof != nil {
			t.Fatalf("run %d is stored as a %s run, attempt %s completed %s, with the final jobs proof of attempt %s (found %v); want the deploy run of attempt %d the intake stored, completed at %s, with no jobs proof",
				id, stored.run.Kind, describeCount(stored.run.RunAttempt), describeMoment(stored.run.CompletedAt), describeCount(stored.proof), found, attempt, describeMoment(&done))
		}
	}
	newer, _ := rig.pushRunAnswer(delayed, workflowA, 2, created, secondStart, &newerDone)
	_, running := rig.pushRunAnswer(delayed, workflowA, 2, created, secondStart, nil)
	rig.github.put(delayed, newer, running)
	rig.relayEnvelope(delayed, 2, "completed")
	requireDeployRow(delayed, 2, newerDone)
	first, _ := rig.pushRunAnswer(rerun, workflowA, 1, created, created, &firstDone)
	_, firstRunning := rig.pushRunAnswer(rerun, workflowA, 1, created, created, nil)
	rig.github.put(rerun, first, firstRunning)
	rig.relayEnvelope(rerun, 1, "completed")
	requireDeployRow(rerun, 1, firstDone)

	stale, staleJobs := rig.pushRunAnswer(delayed, workflowA, 2, created, secondStart, &staleDone)
	stale["conclusion"] = "failure"
	rig.github.put(delayed, stale, staleJobs)
	second, secondJobs := rig.pushRunAnswer(rerun, workflowA, 2, created, secondStart, &rerunDone)
	rig.github.put(rerun, second, secondJobs)
	switched := rig.settings
	switched.PRChecksWorkflowPath, switched.DeployWorkflowPath = workflowA, ".github/workflows/release.yml"
	rig.saveSettings("make workflow A the PR-checks workflow and another the deploy workflow", switched)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)
	asked := rig.catchUp(checksStart)

	stored, found := readStoredRun(t, rig.ctx, rig.pool, repo, delayed)
	conclusion := "null"
	if stored.run.Conclusion != nil {
		conclusion = string(*stored.run.Conclusion)
	}
	if !found || stored.run.Kind != DeliveryRunKindPRChecks || stored.run.RunAttempt == nil || *stored.run.RunAttempt != 2 ||
		stored.run.CompletedAt == nil || !stored.run.CompletedAt.Equal(newerDone) || conclusion != string(DeliveryRunConclusionSuccess) ||
		stored.proof == nil || *stored.proof != 2 || len(stored.jobs) != 1 {
		t.Fatalf("run %d is stored as a %s run, attempt %s completed %s as %s, with the final jobs proof of attempt %s and jobs %+v (found %v); want a PR-checks run of attempt 2 that keeps its completion at %s as a success, with attempt 2's proof and its one job",
			delayed, stored.run.Kind, describeCount(stored.run.RunAttempt), describeMoment(stored.run.CompletedAt), conclusion, describeCount(stored.proof), stored.jobs, found, describeMoment(&newerDone))
	}
	rig.requireFinalJobsProof(delayed)
	rig.requireCompleted(rerun, 2, rerunDone)
	rig.requireFinalJobsProof(rerun)
	rig.requireEnumerated("after the request's pass", requested, checksStart, 2, 0)
	requireAsked(t, "the request's pass", asked,
		rig.listing(checksStart.Add(-70*time.Minute), requested),
		rig.runRead(delayed), rig.attemptJobs(delayed, 2), rig.runRead(rerun), rig.attemptJobs(rerun, 2))
}

// TestDeliveryCheckCatchUpClassifiesAProvedDeployRunOfTheWorkflowNowNamedForPRChecks: while the
// settings named workflow A the deploy workflow, the intake stored a push run of A on main from its
// completed envelope, as a deploy run, with the final jobs proof of its attempt's whole listing. An
// operator saves settings that name A the PR-checks workflow, with the same production jobs, and
// requests a catch-up. The five-minute listing's own rule would skip the run's jobs, as the proof
// still holds, and the stored-run scan does not select a deploy row; the row is no completed
// PR-checks run, so the run is a gap all the same. The pass lists A once, reads the run by its id
// and attempt 1's jobs by number, stores the row as a PR-checks run with the proof, and the request
// ends with gaps 1 and open 0. The catch-up step runs alone: the old poll, later in a pass, lists A.
func TestDeliveryCheckCatchUpClassifiesAProvedDeployRunOfTheWorkflowNowNamedForPRChecks(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const proved = 9977
	repo, workflowA := rig.settings.DeployRepo, rig.settings.DeployWorkflowPath
	created, done := checksStart.Add(-35*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putPushRun(proved, workflowA, created, &done)
	rig.relayEnvelope(proved, 1, "completed")
	if stored, found := readStoredRun(t, rig.ctx, rig.pool, repo, proved); !found || stored.run.Kind != DeliveryRunKindDeploy || stored.proof == nil || *stored.proof != 1 {
		t.Fatalf("run %d is stored as a %s run with the final jobs proof of attempt %s (found %v), want the deploy run the intake stored, with attempt 1's proof",
			proved, stored.run.Kind, describeCount(stored.proof), found)
	}

	switched := rig.settings
	switched.PRChecksWorkflowPath, switched.DeployWorkflowPath = workflowA, ".github/workflows/release.yml"
	rig.saveSettings("make workflow A the PR-checks workflow and another the deploy workflow", switched)
	rig.requirePollSkips(proved, "after the settings named A the PR-checks workflow")
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	requireAsked(t, "the request's pass", rig.catchUp(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), requested), rig.runRead(proved), rig.attemptJobs(proved, 1))
	rig.requireCompleted(proved, 1, done)
	rig.requireFinalJobsProof(proved)
	rig.requireEnumerated("after the request's pass", requested, checksStart, 1, 0)
}

// TestDeliveryCheckCatchUpCompletesAProvedRunTheReleaseBeforeSetBackToRunning: the five-minute
// listing of the release before stored a PR-checks run of the poll's window completed, with no
// workflow path, and proved its jobs from the latest attempt's listing. A stale snapshot of the
// same attempt, still running, then reached the release before, whose run write has no guard: the
// row is running again, and keeps the proof and no path. GitHub lists the run completed. The
// five-minute listing's own rule would skip its jobs, as the proof still holds, and the stored-run
// scan does not select a row with no path; the row is no completed PR-checks run, so the run is a
// gap all the same. The pass lists the window once, reads the run by its id and attempt 1's jobs by
// number, stores the completion with the proof, and the request ends with gaps 1 and open 0.
// TestDeliveryCheckCatchUpReadsNothingOfACompletedRunTheReleaseBeforeProved is its control.
func TestDeliveryCheckCatchUpCompletesAProvedRunTheReleaseBeforeSetBackToRunning(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const reverted = 9978
	repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(reverted, 1, created, created.Add(time.Minute), &done)
	before := rig.releaseBefore()
	if err := before.storeListedCheckRun(rig.ctx, fetchedOf(t, rig.github.answerOf(reverted)), nil); err != nil {
		t.Fatalf("store run %d completed as the five-minute listing of the release before does: %v", reverted, err)
	}
	running, _ := checksRunAnswer(repo, path, reverted, 1, created, created.Add(time.Minute), nil)
	if err := before.upsertRun(rig.ctx, StoredRun(repo, DeliveryRunKindPRChecks, fetchedOf(t, running))); err != nil {
		t.Fatalf("store a stale running snapshot of attempt 1 of run %d as the release before does: %v", reverted, err)
	}
	rig.requireReleaseBeforeRow(reverted, false, "after the stale running snapshot")
	rig.requirePollSkips(reverted, "after the stale running snapshot")
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	requireAsked(t, "the request's pass", rig.catchUp(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), requested), rig.runRead(reverted), rig.attemptJobs(reverted, 1))
	rig.requireCompleted(reverted, 1, done)
	rig.requireFinalJobsProof(reverted)
	rig.requireEnumerated("after the request's pass", requested, checksStart, 1, 0)
}

// TestDeliveryCheckCatchUpReadsNothingOfACompletedRunTheReleaseBeforeProved is the control of
// TestDeliveryCheckCatchUpCompletesAProvedRunTheReleaseBeforeSetBackToRunning: the five-minute
// listing of the release before stored a PR-checks run of the poll's window completed, with no
// workflow path, and proved its jobs, and nothing wrote over it. The row is a completed PR-checks
// run of the listed attempt with a proof that holds, so the run is no gap: the pass makes only the
// catch-up's one listing, reads no run and no jobs, leaves the row as it was, and the request ends
// with gaps 0 and open 0.
func TestDeliveryCheckCatchUpReadsNothingOfACompletedRunTheReleaseBeforeProved(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const proved = 9979
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(proved, 1, created, created.Add(time.Minute), &done)
	if err := rig.releaseBefore().storeListedCheckRun(rig.ctx, fetchedOf(t, rig.github.answerOf(proved)), nil); err != nil {
		t.Fatalf("store run %d completed as the five-minute listing of the release before does: %v", proved, err)
	}
	rig.requireReleaseBeforeRow(proved, true, "after the release before stored the run")
	rig.requirePollSkips(proved, "after the release before stored the run")
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	requireAsked(t, "the request's pass", rig.catchUp(checksStart), rig.listing(checksStart.Add(-70*time.Minute), requested))
	rig.requireReleaseBeforeRow(proved, true, "after the request's pass")
	rig.requireEnumerated("after the request's pass", requested, checksStart, 0, 0)
}

// TestDeliveryCheckCatchUpWritesNothingOfSettingsSavedWhileItReads: a catch-up's read of a gap's
// run is in flight when an operator saves settings that make the PR-checks workflow the deploy
// workflow, and the intake then stores the run, completed, as a deploy run. The catch-up writes
// nothing of the settings it started under: the row stays the deploy run, with no PR-checks run
// write and no jobs, and the request stays as enumerated (gaps 1, open 1). The pass after the save
// makes no catch-up request: one workflow is both settings now. The step runs alone, as in the
// tests above: the old poll later in the same pass still lists under the settings the pass read
// at its start, as it does on main, and part 2 of the cut deletes it.
func TestDeliveryCheckCatchUpWritesNothingOfSettingsSavedWhileItReads(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const running = 9941
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(running, 1, created, created.Add(time.Minute), nil)
	rig.storeAsThePoll(running)
	rig.putChecksRun(running, 1, created, created.Add(time.Minute), &done)
	completed, _ := checksRunAnswer(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, running, 1, created, created.Add(time.Minute), &done)
	deployRun := StoredRun(rig.settings.DeployRepo, DeliveryRunKindDeploy, fetchedOf(t, completed))
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)
	rig.github.onRunRead(running, func() {
		deploy := rig.settings
		deploy.DeployWorkflowPath = deploy.PRChecksWorkflowPath
		if _, err := PutSettings(rig.ctx, rig.pool, deploy, model.Actor{Kind: "system", ID: "delivery-test"}); err != nil {
			t.Errorf("save settings that make the PR-checks workflow the deploy workflow: %v", err)
		}
		if err := UpsertRun(rig.ctx, rig.pool, deployRun); err != nil {
			t.Errorf("store the run as a deploy run: %v", err)
		}
	})

	owner, name := rig.ownerAndName()
	rig.clock.Set(checksStart)
	rig.reconcile.catchUpChecks(rig.ctx, owner, name, rig.settings, checksStart)
	stored, found := readStoredRun(t, rig.ctx, rig.pool, rig.settings.DeployRepo, running)
	if !found || stored.run.Kind != DeliveryRunKindDeploy || stored.run.CompletedAt == nil || !stored.run.CompletedAt.Equal(done) || len(stored.jobs) != 0 {
		t.Fatalf("run %d is stored as a %s run completed %s with jobs %+v (found %v), want the deploy run the intake stored, with no PR-checks write and no jobs",
			running, stored.run.Kind, describeMoment(stored.run.CompletedAt), stored.jobs, found)
	}
	rig.requireEnumerated("after the pass", requested, checksStart, 1, 1)
	requireAsked(t, "the pass after the save", rig.pass(checksStart.Add(5*time.Minute)))
}

// TestDeliveryCheckCatchUpKeepsANewerCompletionOfTheSameAttemptOverADelayedRead: Dispatch holds
// attempt 1 of a run in the poll's window completed as a success, with no final jobs proof yet.
// GitHub answers the catch-up's read of it with a delayed snapshot of the same attempt, completed
// earlier as a failure. The catch-up does not write that snapshot over the stored completion:
// completed_at and the conclusion stay the stored ones. The catch-up step runs alone: the old poll,
// later in a pass, lists the same run.
func TestDeliveryCheckCatchUpKeepsANewerCompletionOfTheSameAttemptOverADelayedRead(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const repaired = 9951
	created := checksStart.Add(-30 * time.Minute)
	staleDone, newerDone := checksStart.Add(-20*time.Minute), checksStart.Add(-10*time.Minute)
	newer, _ := checksRunAnswer(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, repaired, 1, created, created.Add(time.Minute), &newerDone)
	_, unfinished := checksRunAnswer(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, repaired, 1, created, created.Add(time.Minute), nil)
	rig.github.put(repaired, newer, unfinished)
	rig.storeAsThePollWithUnfinishedJobs(repaired)
	stale, staleJobs := checksRunAnswer(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, repaired, 1, created, created.Add(time.Minute), &staleDone)
	stale["conclusion"] = "failure"
	rig.github.put(repaired, stale, staleJobs)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	rig.catchUp(checksStart)
	stored, found := readStoredRun(t, rig.ctx, rig.pool, rig.settings.DeployRepo, repaired)
	if !found || stored.run.RunAttempt == nil || *stored.run.RunAttempt != 1 || stored.run.CompletedAt == nil || !stored.run.CompletedAt.Equal(newerDone) ||
		stored.run.Conclusion == nil || *stored.run.Conclusion != DeliveryRunConclusionSuccess {
		t.Fatalf("run %d is stored as attempt %s completed %s as %v, want attempt 1 completed at %s as a success",
			repaired, describeCount(stored.run.RunAttempt), describeMoment(stored.run.CompletedAt), stored.run.Conclusion, describeMoment(&newerDone))
	}
}

// TestDeliveryCheckCatchUpStillRepairsTheJobsOfARunWhoseStoredCompletionIsCurrent is the control
// for the delayed read: Dispatch holds attempt 1 completed, with no final jobs proof, and GitHub
// answers the same completion. The catch-up reads the run and that attempt's numbered jobs once,
// stores the jobs with the proof, and the request ends with gaps 1 and open 0.
func TestDeliveryCheckCatchUpStillRepairsTheJobsOfARunWhoseStoredCompletionIsCurrent(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const current = 9961
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	completed, _ := checksRunAnswer(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, current, 1, created, created.Add(time.Minute), &done)
	_, unfinished := checksRunAnswer(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, current, 1, created, created.Add(time.Minute), nil)
	rig.github.put(current, completed, unfinished)
	rig.storeAsThePollWithUnfinishedJobs(current)
	rig.putChecksRun(current, 1, created, created.Add(time.Minute), &done)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	requireAsked(t, "the pass after the request", rig.pass(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), requested),
		rig.runRead(current),
		rig.attemptJobs(current, 1),
		rig.listing(checksStart.Add(-70*time.Minute), checksStart))
	rig.requireCompleted(current, 1, done)
	rig.requireEnumerated("after the request's pass", requested, checksStart, 1, 0)
}

// TestDeliveryCheckCatchUpCountsOnlyTheGitHubRequestsItSent: the check catch-up line's requests
// counts each request the pass's budget let through, which is each request GitHub received in the
// pass, the installation lookup and the token mint among them. A listing or a run read whose
// installation token is not minted (the App is not installed) sent the installation lookup alone,
// which GitHub answered with 404: the line counts 1. A run read GitHub answers with a 502 was sent
// once; its retry waits, and the context ends during that wait, so no retry is sent: the line counts
// 1. A run read whose installation token is cached, while a rate limit recorded in the shared store
// holds the installation's calls, is refused by the client before it is sent: GitHub receives no
// request, and the line counts 0. None of these passes was ended by the budget (capped false).
func TestDeliveryCheckCatchUpCountsOnlyTheGitHubRequestsItSent(t *testing.T) {
	t.Parallel()
	const running = 9971
	openGap := func(t *testing.T, limited bool) *checksRig {
		t.Helper()
		rig := newChecksRig(t)
		if limited {
			rig.reconcile.github = rig.github.recordingClient(githubapp.WithLimits(ratelimit.New(rig.pool)))
		}
		created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
		rig.putChecksRun(running, 1, created, created.Add(time.Minute), nil)
		rig.storeAsThePoll(running)
		rig.putChecksRun(running, 1, created, created.Add(time.Minute), &done)
		rig.request(checksStart.Add(-time.Minute))
		rig.github.answerRunWith(running, http.StatusInternalServerError)
		rig.catchUp(checksStart)
		rig.requireEnumerated("after the failed read", checksStart.Add(-time.Minute), checksStart, 1, 1)
		rig.github.answerRunWith(running, 0)
		rig.github.takeServed()
		return rig
	}
	notInstalled := func(rig *checksRig) {
		rig.github.fake.answerInstallation(rig.settings.DeployRepo, http.StatusNotFound)
		rig.reconcile.github = rig.github.recordingClient()
	}
	requireRequests := func(t *testing.T, rig *checksRig, records *logtest.Recorder, what string, want ...string) {
		t.Helper()
		requireAsked(t, what+", as GitHub received it with any credential", rig.github.takeServed(), want...)
		requireCatchUpLine(t, records, what, map[string]string{"requests": strconv.Itoa(len(want)), "capped": "false"})
	}
	lookup := "GET /repos/acme/widgets/installation"
	at := checksStart.Add(5 * time.Minute)
	t.Run("a listing whose token is not minted", func(t *testing.T) {
		t.Parallel()
		rig := newChecksRig(t)
		requested := checksStart.Add(-time.Minute)
		rig.request(requested)
		notInstalled(rig)
		var records logtest.Recorder
		rig.reconcile.log = slog.New(&records)
		owner, name := rig.ownerAndName()
		rig.reconcile.catchUpChecks(rig.ctx, owner, name, rig.settings, checksStart)
		rig.requireUnenumerated("after the listing", requested)
		requireRequests(t, rig, &records, "the pass whose listing had no token", lookup)
	})
	t.Run("a run read whose token is not minted", func(t *testing.T) {
		t.Parallel()
		rig := openGap(t, false)
		notInstalled(rig)
		var records logtest.Recorder
		rig.reconcile.log = slog.New(&records)
		owner, name := rig.ownerAndName()
		rig.reconcile.catchUpChecks(rig.ctx, owner, name, rig.settings, at)
		requireRequests(t, rig, &records, "the pass whose run read had no token", lookup)
	})
	t.Run("a run read whose retry wait the context ends", func(t *testing.T) {
		t.Parallel()
		rig := openGap(t, false)
		rig.github.answerRunWith(running, http.StatusBadGateway)
		var records logtest.Recorder
		rig.reconcile.log = slog.New(&records)
		owner, name := rig.ownerAndName()
		ctx, cancel := context.WithCancel(rig.ctx)
		defer cancel()
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			rig.reconcile.catchUpChecks(ctx, owner, name, rig.settings, at)
		}()
		rig.clock.AwaitArmed(t, "the retry wait after GitHub's 502 to the run read", 1)
		cancel()
		testwait.Receive(t, "the catch-up to return once its context ended", returned)
		requireRequests(t, rig, &records, "the pass whose retry wait was cut short", fmt.Sprintf("GET /repos/acme/widgets/actions/runs/%d", running))
	})
	t.Run("a run read the client holds under a shared rate limit", func(t *testing.T) {
		t.Parallel()
		rig := openGap(t, true)
		if _, err := ratelimit.New(rig.pool).Record(rig.ctx, githubapp.InstallationScope(rig.github.fake.installID), time.Hour, githubrate.CauseSecondaryLimit); err != nil {
			t.Fatalf("record a rate limit that holds the installation's calls: %v", err)
		}
		var records logtest.Recorder
		rig.reconcile.log = slog.New(&records)
		owner, name := rig.ownerAndName()
		rig.reconcile.catchUpChecks(rig.ctx, owner, name, rig.settings, at)
		requireAsked(t, "the pass under the held rate limit", rig.github.take())
		rig.requireEnumerated("after the held run read", checksStart.Add(-time.Minute), checksStart, 1, 1)
		requireRequests(t, rig, &records, "the pass whose run read the client held")
	})
}

// TestDeliveryCheckCatchUpReadsAGapTheReleaseBeforeProvedFromALaterAttemptsJobs: the poll stored a
// PR-checks run of its window in progress at attempt 1, and the catch-up's listing names it
// completed at attempt 1, so it is a gap of attempt 1; GitHub fails its read, and the gap stays open.
// GitHub then reruns it, and attempt 2 completes. The five-minute listing of the release before
// still lists attempt 1, completed, and reads the jobs of the latest attempt (filter=latest), which
// are attempt 2's: it stores them under attempt 1 with a final jobs proof that the five-minute
// listing's own rule accepts, though no read of attempt 1's jobs took it. The next pass does not
// close the gap on that proof: it reads the run by its id, which GitHub answers at attempt 2, and
// attempt 2's numbered jobs, stores attempt 2 with its own proof, and only then closes the gap (gaps
// 1, open 0, closed 1).
func TestDeliveryCheckCatchUpReadsAGapTheReleaseBeforeProvedFromALaterAttemptsJobs(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const rerun = 50001
	repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	created, firstDone := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(rerun, 1, created, created.Add(time.Minute), nil)
	rig.storeAsThePoll(rerun)
	rig.putChecksRun(rerun, 1, created, created.Add(time.Minute), &firstDone)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)
	rig.github.answerRunWith(rerun, http.StatusInternalServerError)
	requireAsked(t, "the request's pass, whose run read GitHub fails", rig.catchUp(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), requested), rig.runRead(rerun))
	rig.requireEnumerated("after the failed read", requested, checksStart, 1, 1)

	firstAttempt, firstJobs := checksRunAnswer(repo, path, rerun, 1, created, created.Add(time.Minute), &firstDone)
	secondStart, secondDone := checksStart.Add(time.Minute), checksStart.Add(3*time.Minute)
	rig.putChecksRun(rerun, 2, created, secondStart, &secondDone)
	rig.github.putAttemptJobs(rerun, 1, firstJobs)
	if err := rig.releaseBefore().storeListedCheckRun(rig.ctx, fetchedOf(t, firstAttempt), nil); err != nil {
		t.Fatalf("store attempt 1 of run %d with the latest attempt's jobs as the five-minute listing of the release before does: %v", rerun, err)
	}
	stored, _ := readStoredRun(t, rig.ctx, rig.pool, repo, rerun)
	skip, err := ListRunIDsSkippingJobs(rig.ctx, rig.pool, repo, []FetchedRun{fetchedOf(t, firstAttempt)})
	if err != nil || !skip[rerun] || stored.proof == nil || *stored.proof != 1 || len(stored.jobs) != 1 ||
		stored.jobs[0].CompletedAt == nil || !stored.jobs[0].CompletedAt.Equal(secondDone) {
		t.Fatalf("control: run %d holds the final jobs proof of attempt %s over jobs %+v, and the five-minute listing skips its jobs as listed at attempt 1: %v (%v); want attempt 1's proof over attempt 2's job, completed at %s, which that listing's rule accepts",
			rerun, describeCount(stored.proof), stored.jobs, skip[rerun], err, describeMoment(&secondDone))
	}

	rig.github.answerRunWith(rerun, 0)
	requireAsked(t, "the pass after the release before proved attempt 1 from attempt 2's jobs", rig.catchUp(checksStart.Add(5*time.Minute)),
		rig.runRead(rerun), rig.attemptJobs(rerun, 2))
	rig.requireCompleted(rerun, 2, secondDone)
	rig.requireFinalJobsProof(rerun)
	rig.requireEnumerated("after the pass that read the gap", requested, checksStart, 1, 0)
	rig.requireOutcomes("after the pass that read the gap", requested, 0, 1, 0)
}

// TestDeliveryCheckCatchUpRereadsAProvedRunTheListingNames: as in
// TestDeliveryCheckCatchUpReadsNoRunThePollWouldSkip, its control, the poll stored a completed
// PR-checks run of its window with attempt 1's final jobs proof, which its job rows still match, so
// the five-minute listing's own rule skips it. An operator's post-drain reread request (insert into
// delivery_check_catchups (repo, reread_proved, reread_from_run_id) values (..., true, <run>)) names
// that run as its bound and trusts no stored proof: the pass lists from the earlier of the poll's
// window start and the bound run's creation, the run is a gap all the same, and the pass reads it by
// its id and its attempt's numbered jobs and
// closes it (gaps 1, open 0, closed 1). The pass's check catch-up line says reread_proved true.
func TestDeliveryCheckCatchUpRereadsAProvedRunTheListingNames(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const polled = 50011
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(polled, 1, created, created.Add(time.Minute), &done)
	rig.storeAsThePoll(polled)
	rig.requirePollSkips(polled, "before the request")
	requested := checksStart.Add(-time.Minute)
	rig.requestRereadProved(requested, polled)

	var records logtest.Recorder
	rig.reconcile.log = slog.New(&records)
	requireAsked(t, "the reread request's pass", rig.catchUp(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), requested), rig.runRead(polled), rig.attemptJobs(polled, 1))
	rig.requireCompleted(polled, 1, done)
	rig.requireFinalJobsProof(polled)
	rig.requireEnumerated("after the reread request's pass", requested, checksStart, 1, 0)
	rig.requireOutcomes("after the reread request's pass", requested, 0, 1, 0)
	requireCatchUpLine(t, &records, "the reread request's pass", map[string]string{"reread_proved": "true", "gaps": "1", "closed": "1"})
}

func (r *checksRig) storeAProvedRunGitHubDeleted(id int64) (created, done time.Time) {
	r.t.Helper()
	created, done = checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	r.putChecksRun(id, 1, created, created.Add(time.Minute), &done)
	r.storeAsThePoll(id)
	if err := r.releaseBefore().storeListedCheckRun(r.ctx, fetchedOf(r.t, r.github.answerOf(id)), nil); err != nil {
		r.t.Fatalf("store run %d's jobs as the five-minute listing of the release before does: %v", id, err)
	}
	r.requirePollSkips(id, "after the release before stored its jobs")
	r.github.remove(id)
	return created, done
}

// TestDeliveryCheckCatchUpRereadsAProvedStoredRunGitHubNoLongerLists: the poll stored a completed
// PR-checks run of its window with its workflow path, and the five-minute listing of the release
// before then stored its jobs again from the latest attempt's listing (filter=latest), with a final
// jobs proof that the five-minute listing's own rule skips the run's jobs on. GitHub then deleted
// the run, so no listing names it, and only the scan of the stored runs of the request's workflow
// finds it. A post-drain reread request bound to that run (reread_proved with reread_from_run_id)
// lists from the earlier of the poll's window start and the run's stored creation time and trusts no
// stored proof from either input: the run is a gap, its read by id answers 404 and the read of the
// repository in the same pass answers 200, so the gap ends proved deleted, with both reads recorded
// and no ERROR line (gaps 1, open 0, closed 0, deleted 1, unavailable 0). The row keeps what the poll
// stored, with no jobs mark.
// TestDeliveryCheckCatchUpSkipsAProvedStoredRunGitHubNoLongerLists is its control.
func TestDeliveryCheckCatchUpRereadsAProvedStoredRunGitHubNoLongerLists(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const deleted = 50021
	_, done := rig.storeAProvedRunGitHubDeleted(deleted)
	requested := checksStart.Add(-time.Minute)
	rig.requestRereadProved(requested, deleted)

	var records logtest.Recorder
	rig.reconcile.log = slog.New(&records)
	requireAsked(t, "the reread request's pass", rig.catchUp(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), requested), rig.runRead(deleted), rig.repositoryRead())
	rig.requireEnumerated("after the reread request's pass", requested, checksStart, 1, 0)
	rig.requireOutcomes("after the reread request's pass", requested, 0, 0, 0)
	rig.requireDeletedCount("after the reread request's pass", requested, 1)
	rig.requireGap("after the reread request's pass", requested, deleted, "deleted", "", 1)
	rig.requireDeletionReads("after the reread request's pass", requested, deleted, "404", "200")
	requireUnavailableLines(t, &records, "the reread request's pass", rig.settings.DeployRepo, nil)
	rig.requireCompleted(deleted, 1, done)
	rig.requireFinalJobsProof(deleted)
}

// TestDeliveryCheckCatchUpSkipsAProvedStoredRunGitHubNoLongerLists is the control of
// TestDeliveryCheckCatchUpRereadsAProvedStoredRunGitHubNoLongerLists: the same run, which only the
// scan of the stored runs finds, under an operator's request with no reread_proved. The stored scan
// keeps the five-minute listing's own rule, which skips the run on its proof: the run is no gap, the
// pass makes its one listing alone, and the request ends with gaps 0 and open 0.
func TestDeliveryCheckCatchUpSkipsAProvedStoredRunGitHubNoLongerLists(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const deleted = 50022
	_, done := rig.storeAProvedRunGitHubDeleted(deleted)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	requireAsked(t, "the request's pass", rig.catchUp(checksStart), rig.listing(checksStart.Add(-70*time.Minute), requested))
	rig.requireEnumerated("after the request's pass", requested, checksStart, 0, 0)
	rig.requireCompleted(deleted, 1, done)
}

// TestDeliveryCheckCatchUpRecordsARunGitHubNoLongerHasAsUnavailable: the poll stored two PR-checks
// runs of its window in progress. GitHub then deleted both: it answers the read of one with 404 and
// of the other with 410, and no listing names either, so only the scan of the stored runs finds them
// as gaps. The 404 proves no deletion, since the read of the repository in the same pass answers 500,
// and the 410 never does. Nothing repaired either run, though Dispatch holds no later attempt of it:
// each gap's row stays, unavailable with reason run_not_found, and the request counts them apart from
// the open and closed gaps (gaps 2, open 0, closed 0, unavailable 2), with one ERROR line for each
// naming the repository, the run, its attempt and the reason. Each row stays the run the poll stored,
// with no jobs mark. The request is finished: the next pass reads nothing and logs no ERROR line.
func TestDeliveryCheckCatchUpRecordsARunGitHubNoLongerHasAsUnavailable(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const notFound, gone = 50031, 50032
	created := checksStart.Add(-30 * time.Minute)
	for _, id := range []int64{notFound, gone} {
		rig.putChecksRun(id, 1, created, created.Add(time.Minute), nil)
		rig.storeAsThePoll(id)
		rig.github.remove(id)
	}
	rig.github.answerRunWith(gone, http.StatusGone)
	rig.github.answerRepositoryWith(http.StatusInternalServerError)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	var records logtest.Recorder
	rig.reconcile.log = slog.New(&records)
	requireAsked(t, "the request's pass", rig.catchUp(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), requested), rig.runRead(notFound), rig.repositoryRead(), rig.runRead(gone))
	for _, id := range []int64{notFound, gone} {
		if !rig.gapKept(requested, id) {
			t.Fatalf("the gap of run %d is gone after GitHub answered its read with 404 or 410, want its row kept as unavailable: that answer repairs nothing", id)
		}
	}
	rig.requireEnumerated("after the request's pass", requested, checksStart, 2, 0)
	rig.requireOutcomes("after the request's pass", requested, 0, 0, 2)
	owed := 1
	for _, id := range []int64{notFound, gone} {
		rig.requireGap("after the request's pass", requested, id, "unavailable", "run_not_found", 1)
		if id == notFound {
			rig.requireDeletionReads("after the request's pass", requested, id, "404", "500")
		} else {
			rig.requireDeletionReads("after the request's pass", requested, id, "410", "null")
		}
		rig.requireFailedAttempt("after the request's pass", requested, id, &owed)
		rig.requireRunning(id, 1)
		if rig.jobsMarkedUnfetchable(id) {
			t.Fatalf("run %d holds a jobs unfetchable mark after GitHub answered its read with 404 or 410, want none: the catch-up repaired nothing of it", id)
		}
	}
	requireUnavailableLines(t, &records, "the request's pass", rig.settings.DeployRepo,
		map[int64]unavailableLine{notFound: {"run_not_found", "1"}, gone: {"run_not_found", "1"}})

	var next logtest.Recorder
	rig.reconcile.log = slog.New(&next)
	requireAsked(t, "the pass after the finished request", rig.catchUp(checksStart.Add(5*time.Minute)))
	requireUnavailableLines(t, &next, "the pass after the finished request", rig.settings.DeployRepo, nil)
}

func (r *checksRig) requireUnavailableAfterFiveTries(requested time.Time, id int64, reason string) {
	r.t.Helper()
	var records logtest.Recorder
	r.reconcile.log = slog.New(&records)
	at := checksStart
	for try := 1; try <= 5; try++ {
		want := []string{r.runRead(id), r.attemptJobs(id, 1)}
		if try == 1 {
			want = append([]string{r.listing(checksStart.Add(-70*time.Minute), requested)}, want...)
		}
		requireAsked(r.t, fmt.Sprintf("pass %d", try), r.catchUp(at), want...)
		if try < 5 {
			r.requireEnumerated(fmt.Sprintf("after pass %d, whose read proved nothing", try), requested, checksStart, 1, 1)
		}
		at = at.Add(5 * time.Minute)
	}
	r.requireEnumerated("after the fifth pass, the gap's last try", requested, checksStart, 1, 0)
	r.requireOutcomes("after the fifth pass, the gap's last try", requested, 0, 0, 1)
	r.requireGap("after the fifth pass, the gap's last try", requested, id, "unavailable", reason, 5)
	failed := 1
	r.requireFailedAttempt("after the fifth pass, the gap's last try", requested, id, &failed)
	requireUnavailableLines(r.t, &records, "the five passes", r.settings.DeployRepo, map[int64]unavailableLine{id: {reason, "1"}})
	requireAsked(r.t, "the pass after the finished request", r.catchUp(at))
	requireUnavailableLines(r.t, &records, "the six passes", r.settings.DeployRepo, map[int64]unavailableLine{id: {reason, "1"}})
}

func (r *checksRig) storeARunWhoseCompletedAttemptsJobsAnswer(id int64, answer http.HandlerFunc) {
	r.t.Helper()
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	r.putChecksRun(id, 1, created, created.Add(time.Minute), nil)
	r.storeAsThePoll(id)
	completed, _ := checksRunAnswer(r.settings.DeployRepo, r.settings.PRChecksWorkflowPath, id, 1, created, created.Add(time.Minute), &done)
	r.github.put(id, completed, []map[string]any{})
	r.github.answerJobsBy(id, answer)
}

// TestDeliveryCheckCatchUpKeepsAGapWhoseEmptyJobsListingNamesNoCount: GitHub answers the read of a
// gap's run, which the poll stored in progress, with its attempt completed, and that attempt's
// numbered jobs listing with no job and no total_count. No job listed is no proof that the attempt
// ran none: the gap stays open through four passes, each reading the run and its jobs again. In the
// fifth, its tries run out: it ends unavailable with reason jobs_empty_unproved (gaps 1, open 0,
// closed 0, unavailable 1), with one ERROR line. The pass after reads nothing and logs no other.
// TestDeliveryCheckCatchUpClosesAGapWhoseCompletedAttemptListsNoJob is its control.
func TestDeliveryCheckCatchUpKeepsAGapWhoseEmptyJobsListingNamesNoCount(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const empty = 50041
	rig.storeARunWhoseCompletedAttemptsJobsAnswer(empty, func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"jobs": []any{}})
	})
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)
	rig.requireUnavailableAfterFiveTries(requested, empty, "jobs_empty_unproved")
}

// TestDeliveryCheckCatchUpRecordsJobsGitHubKeepsAnswering404AsUnavailable: GitHub answers the read
// of a gap's run, which the poll stored in progress, with its attempt completed, and that attempt's
// numbered jobs listing with 404, pass after pass. A jobs 404 under a run GitHub still answers
// repairs nothing, and it no longer keeps the request open for ever: the gap stays open through four
// passes, each reading the run and its jobs again, and in the fifth its tries run out: it ends
// unavailable with reason jobs_not_found (gaps 1, open 0, closed 0, unavailable 1), with one ERROR
// line. The pass after reads nothing and logs no other.
func TestDeliveryCheckCatchUpRecordsJobsGitHubKeepsAnswering404AsUnavailable(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const missing = 50051
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(missing, 1, created, created.Add(time.Minute), nil)
	rig.storeAsThePoll(missing)
	rig.putChecksRun(missing, 1, created, created.Add(time.Minute), &done)
	rig.github.answerJobsWith(missing, "1", http.StatusNotFound)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)
	rig.requireUnavailableAfterFiveTries(requested, missing, "jobs_not_found")
}

// TestDeliveryCheckCatchUpClosesAGapWhoseCompletedAttemptListsNoJob is the control of
// TestDeliveryCheckCatchUpKeepsAGapWhoseEmptyJobsListingNamesNoCount: GitHub answers the read of a
// gap's run, which the poll stored in progress, with its attempt completed, and that attempt's
// numbered jobs listing on its only page with total_count 0 and no job. That is GitHub's statement
// that the attempt ran no job: the pass closes the gap at its first read (gaps 1, open 0, closed 1,
// unavailable 0), with no ERROR line. Its negative controls are
// TestDeliveryCheckCatchUpKeepsAGapWhoseEmptyJobsListingCountsBelowZero and
// TestDeliveryCheckCatchUpKeepsAGapWhoseEmptyJobsPageLinksANextPage.
func TestDeliveryCheckCatchUpClosesAGapWhoseCompletedAttemptListsNoJob(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const none = 50061
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(none, 1, created, created.Add(time.Minute), nil)
	rig.storeAsThePoll(none)
	completed, _ := checksRunAnswer(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, none, 1, created, created.Add(time.Minute), &done)
	rig.github.put(none, completed, []map[string]any{})
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	var records logtest.Recorder
	rig.reconcile.log = slog.New(&records)
	requireAsked(t, "the request's pass", rig.catchUp(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), requested), rig.runRead(none), rig.attemptJobs(none, 1))
	rig.requireEnumerated("after the request's pass", requested, checksStart, 1, 0)
	rig.requireOutcomes("after the request's pass", requested, 0, 1, 0)
	rig.requireGap("after the request's pass", requested, none, "closed", "", 1)
	rig.requireFailedAttempt("after the request's pass", requested, none, nil)
	requireUnavailableLines(t, &records, "the request's pass", rig.settings.DeployRepo, nil)
}

func TestDeliveryCheckCatchUpOnlyAcceptsNumberedJobsRedirectsOnTheGitHubAPIOrigin(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		otherOrigin bool
		wantHops    int32
		wantOutcome string
	}{
		{"same_origin_renamed_repo", false, 1, "closed"},
		{"other_origin_same_path", true, 0, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newChecksRig(t)
			const run = 50062
			jobsPath := strings.TrimPrefix(rig.attemptJobs(run, 1), "GET ")
			owner, _ := rig.ownerAndName()
			renamedPath := fmt.Sprintf("/repos/%s/renamed/actions/runs/%d/attempts/1/jobs", owner, run)
			var hops atomic.Int32
			emptyJobs := func(w http.ResponseWriter, _ *http.Request) {
				hops.Add(1)
				_, _ = fmt.Fprint(w, `{"total_count":0,"jobs":[]}`)
			}
			location := func(r *http.Request) string {
				return githubtest.URL(r, renamedPath+"?"+r.URL.RawQuery)
			}
			if row.otherOrigin {
				other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet || githubtest.Path(r.URL.Path) != jobsPath {
						githubtest.Unexpected(t, w, r)
						return
					}
					emptyJobs(w, r)
				}))
				t.Cleanup(other.Close)
				location = func(r *http.Request) string {
					return other.URL + strings.TrimPrefix(githubtest.URL(r, r.URL.RequestURI()), "http://"+r.Host)
				}
			} else {
				rig.github.fake.handle("GET "+renamedPath, emptyJobs)
			}
			rig.storeARunWhoseCompletedAttemptsJobsAnswer(run, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, location(r), http.StatusFound)
			})
			requested := checksStart.Add(-time.Minute)
			rig.request(requested)

			want := []string{rig.listing(checksStart.Add(-70*time.Minute), requested), rig.runRead(run), rig.attemptJobs(run, 1)}
			if !row.otherOrigin {
				want = append(want, "GET "+renamedPath)
			}
			requireAsked(t, "the request's pass", rig.catchUp(checksStart), want...)
			if got := hops.Load(); got != row.wantHops {
				t.Errorf("the redirect target received %d numbered jobs requests, want %d", got, row.wantHops)
			}
			rig.requireGap("after the redirect", requested, run, row.wantOutcome, "", 1)
		})
	}
}

// TestDeliveryCheckCatchUpKeepsAGapWhoseEmptyJobsListingCountsBelowZero, a negative control of
// TestDeliveryCheckCatchUpClosesAGapWhoseCompletedAttemptListsNoJob: GitHub answers the numbered jobs
// listing of the gap's completed attempt with no job and total_count -1. Only an explicit count of 0
// proves an attempt that ran no job, so the gap stays open through four passes, each reading the run
// and its jobs again, and in the fifth it ends unavailable with reason jobs_empty_unproved and
// failed_attempt 1, with one ERROR line.
func TestDeliveryCheckCatchUpKeepsAGapWhoseEmptyJobsListingCountsBelowZero(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const negative = 50421
	rig.storeARunWhoseCompletedAttemptsJobsAnswer(negative, func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": -1, "jobs": []any{}})
	})
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)
	rig.requireUnavailableAfterFiveTries(requested, negative, "jobs_empty_unproved")
}

// TestDeliveryCheckCatchUpKeepsAGapWhoseEmptyJobsPageLinksANextPage, a negative control of
// TestDeliveryCheckCatchUpClosesAGapWhoseCompletedAttemptListsNoJob: GitHub answers the first page of
// the numbered jobs listing of the gap's completed attempt with total_count 0 and no job, and a Link
// header, in each form RFC 8288 allows. GitHub sends a Link header only for a listing of more than
// one page, so a count of 0 proves nothing there, and the gap stays open through four passes, each
// reading the run and the first jobs page again, and in the fifth it ends unavailable with reason
// jobs_empty_unproved and failed_attempt 1, with one ERROR line.
func TestDeliveryCheckCatchUpKeepsAGapWhoseEmptyJobsPageLinksANextPage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		link func(w http.ResponseWriter, r *http.Request)
	}{
		{"quoted", func(w http.ResponseWriter, r *http.Request) { githubtest.LinkNextPage(w, r, 2) }},
		{"unquoted", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Link", fmt.Sprintf(`<%s?page=2>; rel=next`, githubtest.URL(r, r.URL.Path)))
		}},
		{"one of two types, in capitals", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Link", fmt.Sprintf(`<%s?page=2>; REL="last NEXT"`, githubtest.URL(r, r.URL.Path)))
		}},
		{"a semicolon inside a quoted relation list", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Link", fmt.Sprintf(`<%s?page=2>; rel="https://example.org/rel;x next"`, githubtest.URL(r, r.URL.Path)))
		}},
		{"no next relation", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Link", fmt.Sprintf(`<%s?page=1>; rel="first"`, githubtest.URL(r, r.URL.Path)))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newChecksRig(t)
			const linked = 50431
			rig.storeARunWhoseCompletedAttemptsJobsAnswer(linked, func(w http.ResponseWriter, r *http.Request) {
				if page := r.URL.Query().Get("page"); page == "" || page == "1" {
					row.link(w, r)
				}
				mustEncode(t, w, map[string]any{"total_count": 0, "jobs": []any{}})
			})
			requested := checksStart.Add(-time.Minute)
			rig.request(requested)
			rig.requireUnavailableAfterFiveTries(requested, linked, "jobs_empty_unproved")
		})
	}
}

// TestDeliveryCheckCatchUpKeepsOpenAGapWhoseStaleReadFailsUnderALaterStoredAttempt: the poll stored a
// PR-checks run of its window in progress at attempt 1, so the request's first pass finds it a gap of
// attempt 1. GitHub answers its read by id with attempt 1 completed, and that attempt's numbered jobs
// listing with 404. After that pass the intake stores attempt 2 of the run, in progress, while
// GitHub's read by id still answers the stale attempt 1. That answer names an attempt below the later
// of the gap's attempt and the stored attempt 2, so every pass after the insert refuses it and reads
// no jobs on it: the gap stays open, with no outcome, no failed_attempt and no ERROR line, through
// the fifth pass, the gap's fifth try, and the sixth. Once GitHub answers attempt 2 completed, the
// next pass reads it and its numbered jobs and closes the gap.
func TestDeliveryCheckCatchUpKeepsOpenAGapWhoseStaleReadFailsUnderALaterStoredAttempt(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const rerun = 50441
	repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	created, firstDone := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(rerun, 1, created, created.Add(time.Minute), nil)
	rig.storeAsThePoll(rerun)
	rig.putChecksRun(rerun, 1, created, created.Add(time.Minute), &firstDone)
	rig.github.answerJobsWith(rerun, "1", http.StatusNotFound)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	var records logtest.Recorder
	rig.reconcile.log = slog.New(&records)
	requireAsked(t, "the request's pass", rig.catchUp(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), requested), rig.runRead(rerun), rig.attemptJobs(rerun, 1))
	secondStart := checksStart.Add(time.Minute)
	running, _ := checksRunAnswer(repo, path, rerun, 2, created, secondStart, nil)
	if _, err := storeRunNotOlder(rig.ctx, rig.pool, StoredRun(repo, DeliveryRunKindPRChecks, fetchedOf(t, running))); err != nil {
		t.Fatalf("store attempt 2 of run %d in progress as the intake does: %v", rerun, err)
	}
	rig.requireRunning(rerun, 2)
	at := checksStart
	for try := 2; try <= 6; try++ {
		at = at.Add(5 * time.Minute)
		requireAsked(t, fmt.Sprintf("pass %d, whose read by id answers the stale attempt 1", try), rig.catchUp(at),
			rig.runRead(rerun))
		rig.requireEnumerated(fmt.Sprintf("after pass %d", try), requested, checksStart, 1, 1)
	}
	rig.requireGap("after the sixth pass", requested, rerun, "", "", 6)
	rig.requireFailedAttempt("after the sixth pass", requested, rerun, nil)
	requireUnavailableLines(t, &records, "the six passes", repo, nil)
	rig.requireRunning(rerun, 2)

	secondDone := checksStart.Add(28 * time.Minute)
	rig.putChecksRun(rerun, 2, created, secondStart, &secondDone)
	requireAsked(t, "the pass after GitHub answered attempt 2", rig.catchUp(at.Add(5*time.Minute)), rig.runRead(rerun), rig.attemptJobs(rerun, 2))
	rig.requireCompleted(rerun, 2, secondDone)
	rig.requireEnumerated("after the pass that read attempt 2", requested, checksStart, 1, 0)
}

func TestDeliveryCheckCatchUpSkipsJobsWhenTheStoredAttemptAdvancesDuringTheRunRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		advance     bool
		wantJobs    int
		wantOutcome string
	}{
		{"no_concurrent_store", false, 1, "closed"},
		{"attempt_advanced_during_run_read", true, 0, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newChecksRig(t)
			const run = 50442
			repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
			created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
			rig.putChecksRun(run, 1, created, created.Add(time.Minute), nil)
			rig.storeAsThePoll(run)
			rig.putChecksRun(run, 1, created, created.Add(time.Minute), &done)
			requested := checksStart.Add(-time.Minute)
			rig.request(requested)
			if row.advance {
				rerun, _ := checksRunAnswer(repo, path, run, 2, created, checksStart.Add(-5*time.Minute), nil)
				stored := StoredRun(repo, DeliveryRunKindPRChecks, fetchedOf(t, rerun))
				rig.github.onRunRead(run, func() {
					if _, err := storeRunNotOlder(rig.ctx, rig.pool, stored); err != nil {
						t.Errorf("store attempt 2 before GitHub answers the run read with attempt 1: %v", err)
					}
				})
			}

			rig.github.takeServed()
			rig.catchUp(checksStart)
			jobsRequest := rig.attemptJobs(run, 1)
			jobs := 0
			for _, request := range rig.github.takeServed() {
				requestPath, _, _ := strings.Cut(request, "?")
				if requestPath == jobsRequest {
					jobs++
				}
			}
			if jobs != row.wantJobs {
				t.Errorf("GitHub received %d requests for attempt 1's numbered jobs, want %d", jobs, row.wantJobs)
			}
			if row.advance {
				rig.requireRunning(run, 2)
			} else {
				rig.requireCompleted(run, 1, done)
			}
			rig.requireGap("after the request's pass", requested, run, row.wantOutcome, "", 1)
		})
	}
}

// TestDeliveryCheckCatchUpRecordsTheAttemptWhoseJobsFailedAsUnavailable: the poll stored a PR-checks
// run of its window in progress at attempt 1, and the request's first pass finds it a gap of attempt
// 1; GitHub fails the run's read with 500. GitHub then reruns it: its read by id answers attempt 2
// completed, and attempt 2's numbered jobs listing answers 404, pass after pass. Dispatch holds no
// attempt past 2, so in the fifth pass, the gap's fifth try, the gap ends unavailable with reason
// jobs_not_found, and it names the attempt whose jobs failed, not the attempt the gap was found at:
// its failed_attempt is 2, and so is the ERROR line's.
func TestDeliveryCheckCatchUpRecordsTheAttemptWhoseJobsFailedAsUnavailable(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const rerun = 50451
	repo := rig.settings.DeployRepo
	created := checksStart.Add(-30 * time.Minute)
	rig.putChecksRun(rerun, 1, created, created.Add(time.Minute), nil)
	rig.storeAsThePoll(rerun)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)
	rig.github.answerRunWith(rerun, http.StatusInternalServerError)

	var records logtest.Recorder
	rig.reconcile.log = slog.New(&records)
	requireAsked(t, "the request's pass, whose run read GitHub fails", rig.catchUp(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), requested), rig.runRead(rerun))
	var owed *int
	if err := rig.pool.QueryRow(rig.ctx, `select attempt from delivery_check_catchup_gaps where repo = $1 and requested_at = $2 and run_id = $3`,
		repo, requested, int64(rerun)).Scan(&owed); err != nil || owed == nil || *owed != 1 {
		t.Fatalf("control: the gap of run %d is owed attempt %s (%v), want 1, the attempt the request's pass found", rerun, describeCount(owed), err)
	}

	rig.github.answerRunWith(rerun, 0)
	secondStart, secondDone := checksStart.Add(time.Minute), checksStart.Add(3*time.Minute)
	rig.putChecksRun(rerun, 2, created, secondStart, &secondDone)
	rig.github.answerJobsWith(rerun, "2", http.StatusNotFound)
	at := checksStart
	for try := 2; try <= 5; try++ {
		at = at.Add(5 * time.Minute)
		requireAsked(t, fmt.Sprintf("pass %d", try), rig.catchUp(at), rig.runRead(rerun), rig.attemptJobs(rerun, 2))
		if try < 5 {
			rig.requireEnumerated(fmt.Sprintf("after pass %d", try), requested, checksStart, 1, 1)
		}
	}
	rig.requireEnumerated("after the fifth pass, the gap's last try", requested, checksStart, 1, 0)
	rig.requireOutcomes("after the fifth pass, the gap's last try", requested, 0, 0, 1)
	rig.requireGap("after the fifth pass, the gap's last try", requested, rerun, "unavailable", "jobs_not_found", 5)
	failed := 2
	rig.requireFailedAttempt("after the fifth pass, the gap's last try", requested, rerun, &failed)
	requireUnavailableLines(t, &records, "the five passes", repo, map[int64]unavailableLine{rerun: {"jobs_not_found", "2"}})
}

// TestDeliveryCheckCatchUpReadsByItsIDARunTheSamePassListed: a run created and completed after the
// poll's last pass, whose envelopes all reached an old listener pod, has no row. GitHub's listing
// answers a stale snapshot of it, still in progress, while its read by id answers it completed. The
// catch-up puts no listed facts in place of the run's own read: it reads the run by its id, finds it
// completed, reads that attempt's numbered jobs, stores both with the proof and closes the gap (gaps
// 1, open 0).
func TestDeliveryCheckCatchUpReadsByItsIDARunTheSamePassListed(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const listed = 50071
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(listed, 1, created, created.Add(time.Minute), &done)
	running, _ := checksRunAnswer(rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath, listed, 1, created, created.Add(time.Minute), nil)
	rig.github.listAs(listed, running)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	requireAsked(t, "the request's pass", rig.catchUp(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), requested), rig.runRead(listed), rig.attemptJobs(listed, 1))
	rig.requireCompleted(listed, 1, done)
	rig.requireFinalJobsProof(listed)
	rig.requireEnumerated("after the request's pass", requested, checksStart, 1, 0)
}

// TestDeliveryCheckCatchUpKeepsTheTryOfAPassCancelledDuringItsRead: the poll stored two PR-checks
// runs of its window in progress, A and B, and GitHub still reports both running, so each read
// leaves its gap open. The request's first pass tries both. The next pass ends while GitHub answers
// its read of A, the first of the two by run: the pass recorded A's try before it sent that read, so
// the try is kept, and the pass after reads B first, now the gap least recently tried, and then A.
// After it A holds three tries and B two.
func TestDeliveryCheckCatchUpKeepsTheTryOfAPassCancelledDuringItsRead(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const a, b = 50081, 50082
	for i, id := range []int64{a, b} {
		created := checksStart.Add(-30*time.Minute + time.Duration(i)*time.Minute)
		rig.putChecksRun(id, 1, created, created.Add(time.Minute), nil)
		rig.storeAsThePoll(id)
	}
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)
	requireAsked(t, "the request's first pass", rig.catchUp(checksStart),
		rig.listing(checksStart.Add(-70*time.Minute), requested), rig.runRead(a), rig.runRead(b))
	rig.requireEnumerated("after the first pass", requested, checksStart, 2, 2)

	ctx, cancel := context.WithCancel(rig.ctx)
	defer cancel()
	rig.github.onRunRead(a, cancel)
	rig.github.take()
	cancelled := checksStart.Add(5 * time.Minute)
	rig.clock.Set(cancelled)
	owner, name := rig.ownerAndName()
	rig.reconcile.catchUpChecks(ctx, owner, name, rig.settings, cancelled)
	requireAsked(t, "the pass that ends during its read of A", rig.github.take(), rig.runRead(a))

	requireAsked(t, "the pass after the one that ended", rig.catchUp(checksStart.Add(10*time.Minute)), rig.runRead(b), rig.runRead(a))
	rig.requireEnumerated("after the third pass", requested, checksStart, 2, 2)
	rig.requireGap("after the third pass", requested, a, "", "", 3)
	rig.requireGap("after the third pass", requested, b, "", "", 2)
}

// TestDeliveryCheckCatchUpSpendsItsBudgetOnTheTokenAndEachRedirectHop: as in
// TestDeliveryCheckCatchUpSendsAtMostOneHundredRequestsAPass, 101 PR-checks runs created and
// completed in the poll's window have no row. The pass starts with no installation token: its first
// request looks up the repository's installation and mints a token. GitHub answers each numbered
// jobs listing with a redirect to the same listing, which the client follows. GitHub receives at
// most 100 requests in the pass, counting every request it receives: the lookup, the mint and each
// redirect hop beside the listing pages, run reads and jobs pages. The control that this count sees
// them: the lookup, the mint and redirect hops are among the requests GitHub received, and the pass's
// check catch-up line counts as many requests as GitHub received and says the budget ended the pass.
func TestDeliveryCheckCatchUpSpendsItsBudgetOnTheTokenAndEachRedirectHop(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const first, runs = int64(50101), 101
	for i := int64(0); i < runs; i++ {
		at := checksStart.Add(-50*time.Minute + time.Duration(i)*10*time.Second)
		end := at.Add(5 * time.Minute)
		rig.putChecksRun(first+i, 1, at, at, &end)
	}
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)
	rig.reconcile.github = rig.github.recordingClient()
	rig.github.redirectWhere(func(r *http.Request) bool { return strings.Contains(r.URL.Path, "/attempts/") })
	rig.github.takeServed()

	var records logtest.Recorder
	rig.reconcile.log = slog.New(&records)
	rig.catchUp(checksStart)
	served := rig.github.takeServed()
	lookups, mints, hops := 0, 0, 0
	for _, request := range served {
		switch {
		case request == "GET /repos/"+rig.settings.DeployRepo+"/installation":
			lookups++
		case strings.HasPrefix(request, "POST /app/installations/") && strings.HasSuffix(request, "/access_tokens"):
			mints++
		case strings.Contains(request, redirectedHop+"=1"):
			hops++
		}
	}
	if len(served) > 100 {
		t.Fatalf("GitHub received %d requests in the pass, %d installation lookups, %d token mints and %d redirect hops among them; want at most 100: the pass's budget counts each",
			len(served), lookups, mints, hops)
	}
	if lookups != 1 || mints != 1 || hops == 0 {
		t.Fatalf("control: GitHub received %d installation lookups, %d token mints and %d redirect hops in the pass (%s), want 1, 1 and at least 1",
			lookups, mints, hops, strings.Join(served, ", "))
	}
	requireCatchUpLine(t, &records, "the pass", map[string]string{"requests": strconv.Itoa(len(served)), "capped": "true"})
}

// TestDeliveryCheckCatchUpRefusesARunReadThatAnswersAnotherRun: the poll stored a PR-checks run of
// its window in progress, and the catch-up's listing names it, so it is a gap of attempt 1. GitHub
// answers the read of that run by its id with another run's object: the same workflow and attempt,
// completed, under another id, as a redirect from the run's path to a second run's answers it. An
// answer that names another run is no answer about the gap's run: the pass reads no jobs on it,
// writes no row of the run GitHub named, leaves the gap's own row as the poll stored it, and keeps
// the gap open with its try (gaps 1, open 1).
func TestDeliveryCheckCatchUpRefusesARunReadThatAnswersAnotherRun(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const owed, other = 50501, 50502
	repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(owed, 1, created, created.Add(time.Minute), nil)
	rig.storeAsThePoll(owed)
	running := rig.github.answerOf(owed)
	foreign, foreignJobs := checksRunAnswer(repo, path, other, 1, created, created.Add(time.Minute), &done)
	rig.github.put(owed, foreign, foreignJobs)
	rig.github.listAs(owed, running)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	asked := rig.catchUp(checksStart)
	if stored, found := readStoredRun(t, rig.ctx, rig.pool, repo, other); found {
		t.Fatalf("run %d is stored as %+v after GitHub answered the read of run %d with run %d's object; want no row of it: an answer that names another run is no answer about the gap's run",
			other, stored.run, owed, other)
	}
	rig.requireRunning(owed, 1)
	rig.requireGap("after the request's pass", requested, owed, "", "", 1)
	rig.requireOutcomes("after the request's pass", requested, 1, 0, 0)
	requireAsked(t, "the request's pass", asked,
		rig.listing(checksStart.Add(-70*time.Minute), requested), rig.runRead(owed))
}

// TestDeliveryCheckCatchUpRefusesANumberedJobsAnswerOfAnotherAttempt: the poll stored a PR-checks
// run of its window in progress at attempt 2, and the catch-up's listing names that attempt
// completed, so it is a gap of attempt 2. GitHub answers the read of the run by its id at attempt 2,
// the attempt the gap is owed, and each numbered listing of attempt 2's jobs with a job its own body
// names under another attempt, or under another run, as a redirect from that listing's path to
// another attempt's or another run's answers it. Such a listing proves no attempt, and a job of
// another attempt or run is a change of the listing: the pass lists it again from page 1 once, and
// when that page names the other attempt or run again it writes no job row of the run and no final
// jobs proof, and the gap ends unavailable with reason jobs_listing_changed and failed_attempt 2,
// its one try counted (open 0, closed 0, unavailable 1).
func TestDeliveryCheckCatchUpRefusesANumberedJobsAnswerOfAnotherAttempt(t *testing.T) {
	t.Parallel()
	const mixed, other = 50511, 50512
	for _, row := range []struct {
		name string
		jobs func(repo, path string, created, done time.Time) []map[string]any
	}{
		{"a job of another attempt", func(repo, path string, created, done time.Time) []map[string]any {
			_, jobs := checksRunAnswer(repo, path, mixed, 1, created, created.Add(time.Minute), &done)
			return jobs
		}},
		{"a job of another run", func(repo, path string, created, done time.Time) []map[string]any {
			_, jobs := checksRunAnswer(repo, path, other, 2, created, created.Add(time.Minute), &done)
			for _, job := range jobs {
				job["run_id"] = other
			}
			return jobs
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newChecksRig(t)
			repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
			created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
			rig.putChecksRun(mixed, 2, created, created.Add(time.Minute), nil)
			rig.storeAsThePoll(mixed)
			rig.putChecksRun(mixed, 2, created, created.Add(time.Minute), &done)
			jobs := row.jobs(repo, path, created, done)
			rig.github.answerJobsBy(mixed, func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, map[string]any{"total_count": len(jobs), "jobs": jobs})
			})
			requested := checksStart.Add(-time.Minute)
			rig.request(requested)

			requireAsked(t, "the request's pass", rig.catchUp(checksStart),
				rig.listing(checksStart.Add(-70*time.Minute), requested), rig.runRead(mixed), rig.attemptJobs(mixed, 2), rig.attemptJobs(mixed, 2))
			stored, found := readStoredRun(t, rig.ctx, rig.pool, repo, mixed)
			if !found || stored.proof != nil || len(stored.jobs) != 0 {
				t.Fatalf("run %d holds the final jobs proof of attempt %s and the job rows %+v (found %v) after the numbered listing of its attempt 2 answered %s; want no job row and no proof: a listing whose own body names another run or another attempt proves no attempt",
					mixed, describeCount(stored.proof), stored.jobs, found, row.name)
			}
			rig.requireGap("after the request's pass", requested, mixed, "unavailable", checkGapJobsListingChanged, 1)
			two := 2
			rig.requireFailedAttempt("after the request's pass", requested, mixed, &two)
			rig.requireOutcomes("after the request's pass", requested, 0, 0, 1)
		})
	}
}

// TestDeliveryCheckCatchUpRereadsAProofOlderThanThePollsWatermark: the poll stored two completed
// PR-checks runs with their attempts' final jobs proofs, which its own rule skips: one three hours
// before the pass, the other in its window. The poll's window starts 70 minutes before the pass, so
// a request that starts there reads nothing of the older run, whatever proof the release before
// wrote of it. A post-drain reread request names the oldest suspect run as its bound
// (reread_from_run_id), and the enumeration starts at the earlier of the bound run's creation and
// the poll's window start: bound to the older run, the pass lists from its creation, finds both runs
// as gaps and rereads each by its id and its attempt's numbered jobs (gaps 2, closed 2). Bound to
// the newer run, created inside the poll's window, the pass lists from the poll's window start,
// never later, which the older run predates: it records no gap of the older run and reads nothing
// of it (gaps 1, closed 1).
func TestDeliveryCheckCatchUpRereadsAProofOlderThanThePollsWatermark(t *testing.T) {
	t.Parallel()
	const older, newer = 50521, 50522
	for _, row := range []struct {
		name    string
		bound   int64
		since   time.Duration
		gaps    int
		reread  []int64
		skipped []int64
	}{
		{"bound to the oldest suspect run", older, -3 * time.Hour, 2, []int64{older, newer}, nil},
		{"bound to a run created after it", newer, -70 * time.Minute, 1, []int64{newer}, []int64{older}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newChecksRig(t)
			for _, run := range []struct {
				id      int64
				created time.Time
			}{{older, checksStart.Add(-3 * time.Hour)}, {newer, checksStart.Add(-30 * time.Minute)}} {
				done := run.created.Add(5 * time.Minute)
				rig.putChecksRun(run.id, 1, run.created, run.created.Add(time.Minute), &done)
				rig.storeAsThePoll(run.id)
				rig.requirePollSkips(run.id, "before the reread request")
			}
			requested := checksStart.Add(-time.Minute)
			rig.requestRereadProved(requested, row.bound)

			want := []string{rig.listing(checksStart.Add(row.since), requested)}
			for _, id := range row.reread {
				want = append(want, rig.runRead(id), rig.attemptJobs(id, 1))
			}
			requireAsked(t, "the reread request's pass", rig.catchUp(checksStart), want...)
			rig.requireEnumerated("after the reread request's pass", requested, checksStart, row.gaps, 0)
			rig.requireOutcomes("after the reread request's pass", requested, 0, row.gaps, 0)
			for _, id := range row.skipped {
				if rig.gapKept(requested, id) {
					t.Fatalf("the reread bound to run %d recorded a gap of run %d, created before the poll's window and the bound run; want none",
						row.bound, id)
				}
			}
		})
	}
}

// TestDeliveryCheckCatchUpSettlesNoAbsentRunWhileALaterAttemptIsInserted: a PR-checks run created
// and completed in the poll's window has no row, as every envelope of it reached an old listener
// pod, and GitHub answers the numbered jobs listing of its completed attempt 1 with 404 pass after
// pass, so the gap's fifth try would record it unavailable. The intake's insert of the rerun's
// attempt 2 is in flight, uncommitted, when that pass settles the gap: a row the insert has not
// committed is no row the settlement can lock on its own. The settlement and the insert do not
// interleave into a lost update: the pass waits for the insert, reads the attempt it stored, and
// keeps the gap open for that attempt, with no outcome, no failed_attempt and no ERROR line.
func TestDeliveryCheckCatchUpSettlesNoAbsentRunWhileALaterAttemptIsInserted(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	const absent = 50531
	repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	created, firstDone := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	rig.putChecksRun(absent, 1, created, created.Add(time.Minute), &firstDone)
	rig.github.answerJobsWith(absent, "1", http.StatusNotFound)
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)

	var records logtest.Recorder
	rig.reconcile.log = slog.New(&records)
	at := checksStart
	for try := 1; try <= 4; try++ {
		want := []string{rig.runRead(absent), rig.attemptJobs(absent, 1)}
		if try == 1 {
			want = append([]string{rig.listing(checksStart.Add(-70*time.Minute), requested)}, want...)
		}
		requireAsked(t, fmt.Sprintf("pass %d", try), rig.catchUp(at), want...)
		rig.requireEnumerated(fmt.Sprintf("after pass %d, whose read proved nothing", try), requested, checksStart, 1, 1)
		at = at.Add(5 * time.Minute)
	}
	if stored, found := readStoredRun(t, rig.ctx, rig.pool, repo, absent); found {
		t.Fatalf("control: run %d is stored as %+v before the fifth pass; want no row: every envelope of it reached an old listener pod", absent, stored.run)
	}

	insert, err := rig.pool.Begin(rig.ctx)
	if err != nil {
		t.Fatalf("begin the intake's insert of attempt 2: %v", err)
	}
	defer func() { _ = insert.Rollback(context.Background()) }()
	secondStart := checksStart.Add(time.Minute)
	rerun, _ := checksRunAnswer(repo, path, absent, 2, created, secondStart, nil)
	if _, err := storeRunNotOlder(rig.ctx, insert, StoredRun(repo, DeliveryRunKindPRChecks, fetchedOf(t, rerun))); err != nil {
		t.Fatalf("store attempt 2 of run %d in progress as the intake does, uncommitted: %v", absent, err)
	}

	rig.github.take()
	rig.clock.Set(at)
	owner, name := rig.ownerAndName()
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		rig.reconcile.catchUpChecks(rig.ctx, owner, name, rig.settings, at)
	}()
	queued := testwait.Until(t, "the fifth pass to queue behind the insert of attempt 2, or to end", func() (string, bool) {
		select {
		case <-settled:
			return "ended while the insert of attempt 2 was in flight", true
		default:
		}
		waiters, err := storetest.LockWaiters(rig.ctx, insert)
		if err != nil {
			t.Fatalf("read the backends queued behind the insert of attempt 2: %v", err)
		}
		if waiters > 0 {
			return "queued behind the insert of attempt 2", true
		}
		return "neither queued behind the insert of attempt 2 nor ended", false
	})
	if queued != "queued behind the insert of attempt 2" {
		t.Errorf("the fifth pass %s; want it to queue behind that insert: the settlement of a gap whose run has no row must take the insert's lock, not read past it",
			queued)
	}
	if err := insert.Commit(rig.ctx); err != nil {
		t.Fatalf("commit the intake's insert of attempt 2: %v", err)
	}
	testwait.Receive(t, "the fifth pass to end once the insert of attempt 2 committed", settled)

	requireAsked(t, "the fifth pass", rig.github.take(), rig.runRead(absent), rig.attemptJobs(absent, 1))
	rig.requireRunning(absent, 2)
	rig.requireEnumerated("after the fifth pass", requested, checksStart, 1, 1)
	rig.requireOutcomes("after the fifth pass", requested, 1, 0, 0)
	rig.requireGap("after the fifth pass", requested, absent, "", "", 5)
	rig.requireFailedAttempt("after the fifth pass", requested, absent, nil)
	requireUnavailableLines(t, &records, "the five passes", repo, nil)
}

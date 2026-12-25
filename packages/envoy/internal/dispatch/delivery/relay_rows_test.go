package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var releaseBeforeDeliveries atomic.Int64

func runRowsFingerprint(t *testing.T, ctx context.Context, pool *store.Pool, repo string, id int64) string {
	t.Helper()
	var rows string
	if err := pool.QueryRow(ctx, `select concat_ws(E'\n',
		(select r.xmin::text || ' ' || row_to_json(r)::text from delivery_runs r where r.repo = $1 and r.run_id = $2),
		(select string_agg(a.xmin::text || ' ' || row_to_json(a)::text, E'\n' order by a.attempt) from delivery_run_attempts a where a.repo = $1 and a.run_id = $2),
		(select string_agg(j.xmin::text || ' ' || row_to_json(j)::text, E'\n' order by j.name) from delivery_run_jobs j where j.repo = $1 and j.run_id = $2))`,
		repo, id).Scan(&rows); err != nil {
		t.Fatalf("read the rows of run %d of %s: %v", id, repo, err)
	}
	return rows
}

type checksAttempt struct {
	number     int
	started    time.Time
	done       time.Time
	conclusion DeliveryRunConclusion
}

func relayRowsAttempt(created time.Time, number int) checksAttempt {
	conclusions := map[int]DeliveryRunConclusion{1: DeliveryRunConclusionFailure, 2: DeliveryRunConclusionCancelled, 3: DeliveryRunConclusionSuccess}
	started := created.Add(time.Duration(number-1) * 20 * time.Minute)
	return checksAttempt{number: number, started: started, done: started.Add(10 * time.Minute), conclusion: conclusions[number]}
}

func (r *checksRig) completedAnswer(id int64, created time.Time, attempt checksAttempt) (map[string]any, []map[string]any) {
	run, jobs := checksRunAnswer(r.settings.DeployRepo, r.settings.PRChecksWorkflowPath, id, attempt.number, created, attempt.started, &attempt.done)
	run["conclusion"], jobs[0]["conclusion"] = string(attempt.conclusion), string(attempt.conclusion)
	return run, jobs
}

func (r *checksRig) runningAnswer(id int64, created time.Time, attempt checksAttempt) (map[string]any, []map[string]any) {
	return checksRunAnswer(r.settings.DeployRepo, r.settings.PRChecksWorkflowPath, id, attempt.number, created, attempt.started, nil)
}

func (r *checksRig) releaseBefore() releaseBefore {
	return releaseBefore{pool: r.pool, github: r.github.client, clock: clock.Real(), settings: r.settings}
}

func (r *checksRig) relayIntake(id int64, answer map[string]any, jobs []map[string]any) []string {
	r.t.Helper()
	r.github.put(id, answer, jobs)
	r.github.take()
	return r.relayEnvelope(id, answer["run_attempt"].(int), "completed")
}

func (r *checksRig) newImport(id int64, answer map[string]any, jobs []map[string]any) []string {
	r.t.Helper()
	owner, name := r.ownerAndName()
	return r.listAndWrite(id, answer, jobs, "this release's history import", func(listed FetchedRun, skip map[int64]bool) error {
		return r.reconcile.storeListedCheckRun(r.ctx, owner, name, r.settings.DeployRepo, r.settings.Production(), listed, skip)
	})
}

func (r *checksRig) previousPoll(id int64, answer map[string]any, jobs []map[string]any) []string {
	r.t.Helper()
	return r.listAndWrite(id, answer, jobs, "the previous build's five-minute listing", r.previousBuildPoll)
}

func (r *checksRig) listAndWrite(id int64, answer map[string]any, jobs []map[string]any, writer string, write func(FetchedRun, map[int64]bool) error) []string {
	r.t.Helper()
	r.github.put(id, answer, jobs)
	listed := fetchedOf(r.t, answer)
	skip, err := ListRunIDsSkippingJobs(r.ctx, r.pool, r.settings.DeployRepo, []FetchedRun{listed})
	if err != nil {
		r.t.Fatalf("the skip set of %s for run %d: %v", writer, id, err)
	}
	r.github.take()
	if err := write(listed, skip); err != nil {
		r.t.Fatalf("%s of run %d attempt %v: %v", writer, id, answer["run_attempt"], err)
	}
	return r.github.take()
}

func (r *checksRig) beforeIntake(id int64, answer map[string]any, jobs []map[string]any) []string {
	r.t.Helper()
	r.github.put(id, answer, jobs)
	r.github.take()
	for i, payload := range listenerPayloads(r.t, checksDeliveryBody(r.t, answer, "completed")) {
		delivery := fmt.Sprintf("release-before-%d-%v-%d-%d", id, answer["run_attempt"], i, releaseBeforeDeliveries.Add(1))
		if _, err := r.releaseBefore().storeWorkflowDelivery(withDeliveryID(r.ctx, delivery), payload); err != nil && !errors.Is(err, ErrRunAttemptMoved) {
			r.t.Fatalf("the release before's intake of run %d attempt %v: %v", id, answer["run_attempt"], err)
		}
	}
	return r.github.take()
}

func (r *checksRig) beforePoll(id int64, answer map[string]any, jobs []map[string]any) []string {
	r.t.Helper()
	r.github.put(id, answer, jobs)
	listed := fetchedOf(r.t, answer)
	return r.beforePollSkipping(listed, r.beforeSkipSet(listed))
}

func (r *checksRig) beforeSkipSet(listed FetchedRun) map[int64]bool {
	r.t.Helper()
	skip, err := r.releaseBefore().runIDsSkippingJobs(r.ctx, r.settings.DeployRepo, []FetchedRun{listed})
	if err != nil {
		r.t.Fatalf("the release before's skip set for run %d: %v", listed.RunID, err)
	}
	return skip
}

func (r *checksRig) beforePollSkipping(listed FetchedRun, skip map[int64]bool) []string {
	r.t.Helper()
	r.github.take()
	if err := r.releaseBefore().storeListedCheckRun(r.ctx, listed, skip); err != nil && !errors.Is(err, ErrRunAttemptMoved) {
		r.t.Fatalf("the release before's five-minute listing of run %d attempt %s: %v", listed.RunID, describeCount(listed.RunAttempt), err)
	}
	return r.github.take()
}

func describeConclusion(conclusion *DeliveryRunConclusion) string {
	if conclusion == nil {
		return "null"
	}
	return string(*conclusion)
}

func (r *checksRig) completedMismatch(id int64, attempt checksAttempt) string {
	r.t.Helper()
	stored, found := readStoredRun(r.t, r.ctx, r.pool, r.settings.DeployRepo, id)
	switch {
	case !found:
		return fmt.Sprintf("run %d is not stored, want attempt %d completed at %s", id, attempt.number, describeMoment(&attempt.done))
	case stored.run.RunAttempt == nil || *stored.run.RunAttempt != attempt.number || stored.run.CompletedAt == nil ||
		!stored.run.CompletedAt.Equal(attempt.done) || stored.run.Conclusion == nil || *stored.run.Conclusion != attempt.conclusion:
		return fmt.Sprintf("run %d is stored as attempt %s completed %s (%s), want attempt %d completed at %s (%s)",
			id, describeCount(stored.run.RunAttempt), describeMoment(stored.run.CompletedAt), describeConclusion(stored.run.Conclusion),
			attempt.number, describeMoment(&attempt.done), attempt.conclusion)
	case stored.proof == nil || *stored.proof != attempt.number:
		return fmt.Sprintf("run %d carries the final jobs proof of attempt %s, want attempt %d", id, describeCount(stored.proof), attempt.number)
	case len(stored.jobs) != 1 || stored.jobs[0].CompletedAt == nil || !stored.jobs[0].CompletedAt.Equal(attempt.done):
		return fmt.Sprintf("run %d's stored jobs = %+v, want attempt %d's one job, completed at %s", id, stored.jobs, attempt.number, describeMoment(&attempt.done))
	}
	return ""
}

func (r *checksRig) requireMarked(id int64, when string) {
	r.t.Helper()
	if !runJobsUnfetchable(r.t, r.ctx, r.pool, r.settings.DeployRepo, id) {
		r.t.Fatalf("run %d carries no jobs-unfetchable mark %s, want one: the row decides on that mark", id, when)
	}
}

func (r *checksRig) requireStoredAttempt(id int64, attempt int, when string) {
	r.t.Helper()
	stored, err := StoredRunAttempt(r.ctx, r.pool, r.settings.DeployRepo, id)
	if err != nil || stored == nil || *stored != attempt {
		r.t.Fatalf("run %d is stored at attempt %s %s (%v), want attempt %d", id, describeCount(stored), when, err, attempt)
	}
}

type relayRowsWriter struct {
	name      string
	unguarded bool
	write     func(r *checksRig, id int64, answer map[string]any, jobs []map[string]any) []string
}

var (
	newIntakeWriter    = relayRowsWriter{name: "this release's intake of the completed envelope", write: (*checksRig).relayIntake}
	newImportWriter    = relayRowsWriter{name: "this release's history import", write: (*checksRig).newImport}
	previousPollWriter = relayRowsWriter{name: "the previous build's five-minute listing", write: (*checksRig).previousPoll}
	beforeIntakeWriter = relayRowsWriter{name: "the release before's intake", unguarded: true, write: (*checksRig).beforeIntake}
	beforePollWriter   = relayRowsWriter{name: "the release before's five-minute listing", unguarded: true, write: (*checksRig).beforePoll}
	relayRowsWriters   = []relayRowsWriter{newIntakeWriter, newImportWriter, previousPollWriter, beforeIntakeWriter, beforePollWriter}
)

const staleLowerRun = 9711

type staleLowerRow struct {
	name          string
	before, stale relayRowsWriter
	held          int
}

func staleLowerRows() []staleLowerRow {
	var rows []staleLowerRow
	for _, held := range []int{3, 1} {
		for _, before := range []relayRowsWriter{beforeIntakeWriter, beforePollWriter} {
			for _, stale := range []relayRowsWriter{newIntakeWriter, newImportWriter} {
				name := fmt.Sprintf("%s stores attempt %d, then %s writes attempt 2", before.name, held, stale.name)
				if held < 2 {
					name = "control: " + name
				}
				rows = append(rows, staleLowerRow{name: name, before: before, stale: stale, held: held})
			}
		}
	}
	return rows
}

func (r *checksRig) staleLowerCompletion(row staleLowerRow) string {
	r.t.Helper()
	created := checksStart.Add(-2 * time.Hour)
	held, second := relayRowsAttempt(created, row.held), relayRowsAttempt(created, 2)
	if row.held > 2 {
		running, runningJobs := r.runningAnswer(staleLowerRun, created, held)
		r.github.put(staleLowerRun, running, runningJobs)
		r.github.take()
		if asked := r.relayEnvelope(staleLowerRun, held.number, "in_progress"); len(asked) != 0 {
			r.t.Errorf("attempt %d's in_progress envelope asked GitHub %v, want nothing: the intake stores the run from the envelope's payload", held.number, asked)
		}
		r.requireStoredAttempt(staleLowerRun, held.number, fmt.Sprintf("after attempt %d's in_progress envelope", held.number))
		if status, _ := storedRunOrder(r.t, r.ctx, r.pool, r.settings.DeployRepo, staleLowerRun); status == nil || *status != "in_progress" {
			r.t.Fatalf("run %d holds attempt %d without the order of its in_progress envelope, want run_status in_progress: the intake's write is ordered (upsertCheckRun)", staleLowerRun, held.number)
		}
	}
	answer, jobs := r.completedAnswer(staleLowerRun, created, held)
	row.before.write(r, staleLowerRun, answer, jobs)
	if why := r.completedMismatch(staleLowerRun, held); why != "" {
		r.t.Fatalf("after %s wrote attempt %d: %s", row.before.name, held.number, why)
	}
	stale, staleJobs := r.completedAnswer(staleLowerRun, created, second)
	row.stale.write(r, staleLowerRun, stale, staleJobs)
	if row.held < second.number {
		return r.completedMismatch(staleLowerRun, second)
	}
	return r.completedMismatch(staleLowerRun, held)
}

// TestDeliveryRelayRowsAStaleLowerCompletionLeavesAHigherCompletionOfTheReleaseBefore (T1): attempt
// 3's in_progress envelope reaches this release's intake, which stores attempt 3 running from the
// envelope's payload, ordered (run_status in_progress), and asks GitHub nothing. The release before
// (9d242f6a's statements, copied verbatim: releaseBefore) then stores attempt 3 completed with its
// latest-attempt jobs, through its intake or its five-minute listing: its write completes the
// attempt the row holds running, which delivery_runs_keep_newer_check_run keeps (rule 3). A
// completed snapshot of attempt 2, read or listed before attempt 3 started, then reaches this
// release's intake or its history import: the row stays attempt 3 completed, with attempt 3's
// conclusion, proof and job. The control rows store attempt 1 in place of attempt 3, and the same
// snapshot of attempt 2 is written over it, so the writer of the snapshot can write.
func TestDeliveryRelayRowsAStaleLowerCompletionLeavesAHigherCompletionOfTheReleaseBefore(t *testing.T) {
	t.Parallel()
	for _, row := range staleLowerRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if why := newChecksRig(t).staleLowerCompletion(row); why != "" {
				t.Fatal(why)
			}
		})
	}
}

const unfetchableRun = 9721

type unfetchableRow struct {
	name     string
	control  bool
	race     bool
	reads    int
	lastPass func(r *checksRig) []string
}

func (r *checksRig) unfetchableAnswers() (first map[string]any, firstJobs []map[string]any, second map[string]any, secondJobs []map[string]any) {
	created := checksStart.Add(-2 * time.Hour)
	first, firstJobs = r.completedAnswer(unfetchableRun, created, relayRowsAttempt(created, 1))
	second, secondJobs = r.completedAnswer(unfetchableRun, created, relayRowsAttempt(created, 2))
	return first, firstJobs, second, secondJobs
}

func (r *checksRig) answerJobsOf(status int, attempts ...string) {
	for _, attempt := range attempts {
		r.github.answerJobsWith(unfetchableRun, attempt, status)
	}
}

func unfetchableRows() []unfetchableRow {
	return []unfetchableRow{
		{
			name: "this release's history import finds attempt 1's jobs gone, then lists attempt 2",
			lastPass: func(r *checksRig) []string {
				first, firstJobs, second, secondJobs := r.unfetchableAnswers()
				r.answerJobsOf(http.StatusNotFound, "1", "")
				r.newImport(unfetchableRun, first, firstJobs)
				r.requireMarked(unfetchableRun, "after this release's history import found attempt 1's jobs gone")
				r.answerJobsOf(0, "")
				return r.newImport(unfetchableRun, second, secondJobs)
			},
		},
		{
			name: "control: this release's history import finds attempt 1's jobs gone, then lists attempt 1 again", control: true,
			lastPass: func(r *checksRig) []string {
				first, firstJobs, _, _ := r.unfetchableAnswers()
				r.answerJobsOf(http.StatusNotFound, "1", "")
				r.newImport(unfetchableRun, first, firstJobs)
				r.requireMarked(unfetchableRun, "after this release's history import found attempt 1's jobs gone")
				return r.newImport(unfetchableRun, first, firstJobs)
			},
		},
		{
			name: "this release's intake stores attempt 2 while its history import reads attempt 1's jobs, which are gone", race: true,
			lastPass: func(r *checksRig) []string {
				first, firstJobs, second, secondJobs := r.unfetchableAnswers()
				relayed := fetchedOf(r.t, second)
				r.answerJobsOf(http.StatusNotFound, "1", "")
				r.github.onJobsRead(unfetchableRun, func() {
					if _, err := storeCheckRun(r.ctx, r.pool, StoredRun(r.settings.DeployRepo, DeliveryRunKindPRChecks, relayed), relayed.Status, relayed.UpdatedAt); err != nil {
						r.t.Errorf("store attempt 2 of run %d, as this release's intake does, while the history import reads attempt 1's jobs: %v", unfetchableRun, err)
					}
				})
				r.newImport(unfetchableRun, first, firstJobs)
				r.requireStoredAttempt(unfetchableRun, 2, "after the history import's read of attempt 1's jobs")
				r.answerJobsOf(0, "")
				return r.newImport(unfetchableRun, second, secondJobs)
			},
		},
		{
			name: "the release before marks attempt 1 and advances the row to attempt 2",
			lastPass: func(r *checksRig) []string {
				first, firstJobs, second, secondJobs := r.unfetchableAnswers()
				r.answerJobsOf(http.StatusNotFound, "1", "")
				r.beforePoll(unfetchableRun, first, firstJobs)
				r.requireMarked(unfetchableRun, "after the release before's five-minute listing found attempt 1's jobs gone")
				r.beforePoll(unfetchableRun, second, secondJobs)
				r.requireStoredAttempt(unfetchableRun, 2, "after the release before's five-minute listing listed attempt 2")
				r.requireMarked(unfetchableRun, "after the release before's five-minute listing listed attempt 2")
				r.answerJobsOf(0, "")
				return r.newImport(unfetchableRun, second, secondJobs)
			},
		},
		{
			name: "this release marks attempt 1, then the release before advances the row to attempt 2 and marks it again",
			lastPass: func(r *checksRig) []string {
				first, firstJobs, second, secondJobs := r.unfetchableAnswers()
				r.answerJobsOf(http.StatusNotFound, "1", "")
				listed := fetchedOf(r.t, second)
				skip := r.beforeSkipSet(listed)
				r.newImport(unfetchableRun, first, firstJobs)
				r.requireMarked(unfetchableRun, "after this release's history import found attempt 1's jobs gone")
				r.github.put(unfetchableRun, second, secondJobs)
				r.beforePollSkipping(listed, skip)
				r.requireStoredAttempt(unfetchableRun, 2, "after the release before's five-minute listing listed attempt 2")
				r.requireMarked(unfetchableRun, "after the release before's five-minute listing found the latest attempt's jobs gone")
				r.answerJobsOf(0, "")
				return r.newImport(unfetchableRun, second, secondJobs)
			},
		},
		{
			name: "this release marks attempt 2, then the release before marks the run again",
			lastPass: func(r *checksRig) []string {
				_, _, second, secondJobs := r.unfetchableAnswers()
				r.answerJobsOf(http.StatusNotFound, "2", "")
				listed := fetchedOf(r.t, second)
				skip := r.beforeSkipSet(listed)
				r.newImport(unfetchableRun, second, secondJobs)
				r.requireMarked(unfetchableRun, "after this release's history import found attempt 2's jobs gone")
				r.beforePollSkipping(listed, skip)
				r.requireMarked(unfetchableRun, "after the release before's five-minute listing found the latest attempt's jobs gone")
				r.answerJobsOf(0, "2", "")
				return r.newImport(unfetchableRun, second, secondJobs)
			},
		},
		{
			name: "this release marks attempt 1, the release before clears the mark with an empty jobs answer and marks the run again", reads: 1,
			lastPass: func(r *checksRig) []string {
				first, firstJobs, _, _ := r.unfetchableAnswers()
				r.answerJobsOf(http.StatusNotFound, "1", "")
				r.newImport(unfetchableRun, first, firstJobs)
				r.requireMarked(unfetchableRun, "after this release's history import found attempt 1's jobs gone")
				r.answerJobsOf(0, "")
				r.beforeIntake(unfetchableRun, first, []map[string]any{})
				if runJobsUnfetchable(r.t, r.ctx, r.pool, r.settings.DeployRepo, unfetchableRun) {
					r.t.Fatalf("run %d still carries a jobs-unfetchable mark after the release before's intake wrote an empty jobs answer, want it cleared", unfetchableRun)
				}
				r.answerJobsOf(http.StatusNotFound, "")
				r.beforePoll(unfetchableRun, first, firstJobs)
				r.requireMarked(unfetchableRun, "after the release before's five-minute listing found the latest attempt's jobs gone")
				r.answerJobsOf(0, "1", "")
				return r.newImport(unfetchableRun, first, firstJobs)
			},
		},
		{
			name: "control: this release marks attempt 2, then lists attempt 2 again", control: true,
			lastPass: func(r *checksRig) []string {
				_, _, second, secondJobs := r.unfetchableAnswers()
				r.answerJobsOf(http.StatusNotFound, "2", "")
				r.newImport(unfetchableRun, second, secondJobs)
				r.requireMarked(unfetchableRun, "after this release's history import found attempt 2's jobs gone")
				r.answerJobsOf(0, "2", "")
				return r.newImport(unfetchableRun, second, secondJobs)
			},
		},
	}
}

func (r *checksRig) unfetchableMismatch(row unfetchableRow, asked []string) string {
	r.t.Helper()
	if row.control {
		if len(asked) != 0 {
			return fmt.Sprintf("the last pass asked GitHub %v, want nothing: this release's mark of the attempt the pass lists skips that attempt's jobs", asked)
		}
		return ""
	}
	reads := cmp.Or(row.reads, 2)
	want := fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/%d/jobs", r.settings.DeployRepo, unfetchableRun, reads)
	if !slices.Equal(asked, []string{want}) {
		return fmt.Sprintf("the last pass, which lists attempt %d, asked GitHub %v, want exactly %s: no mark of another attempt, no mark that names no attempt and no mark the release before wrote over skips its jobs", reads, asked, want)
	}
	created := checksStart.Add(-2 * time.Hour)
	return r.completedMismatch(unfetchableRun, relayRowsAttempt(created, reads))
}

// TestDeliveryRelayRowsAJobsMarkSkipsOnlyTheAttemptItNames (T3): a 404 on one attempt's jobs
// listing marks the run's jobs unfetchable for that attempt only (MarkRunJobsUnfetchable,
// ListRunIDsSkippingJobs). Each row ends with this release's history import listing a completed
// attempt (ListRunIDsSkippingJobs, then storeListedCheckRun) whose numbered jobs listing GitHub
// answers: the import reads exactly that listing and stores the attempt with its jobs and proof.
// The rows end on attempt 2: this release's import found attempt 1's jobs gone; this release's
// intake stored attempt 2 while that read was answered, before the mark; the release before
// (9d242f6a's statements, copied verbatim: releaseBefore) marked attempt 1 and moved the row to
// attempt 2, its mark naming no attempt; this release marked attempt 1 and the release before then
// moved the row to attempt 2, a later attempt that delivery_runs_keep_newer_check_run keeps over the
// row this release ordered (rule 3), and marked it again; this release marked attempt 2 and the
// release before then marked the run again. One row ends on attempt 1: this release marked it, the
// release before's intake cleared the mark with an empty jobs answer and its five-minute listing
// marked the run again. Each control row lists the attempt this release marked again and reads
// nothing.
func TestDeliveryRelayRowsAJobsMarkSkipsOnlyTheAttemptItNames(t *testing.T) {
	t.Parallel()
	for _, row := range unfetchableRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newChecksRig(t)
			if why := rig.unfetchableMismatch(row, row.lastPass(rig)); why != "" {
				t.Fatal(why)
			}
		})
	}
}

const relayRowsRun = 9741

type relayRowsRelation struct {
	name          string
	first, second int
	latestJobs    int
}

type relayRowsPair struct {
	name          string
	first, second relayRowsWriter
	relation      relayRowsRelation
}

func relayRowsPairs() []relayRowsPair {
	var pairs []relayRowsPair
	for _, relation := range []relayRowsRelation{
		{name: "a later attempt", first: 1, second: 2},
		{name: "a stale earlier attempt", first: 2, second: 1},
		{name: "a stale earlier attempt, whose latest attempt's jobs listing lists the later attempt", first: 2, second: 1, latestJobs: 2},
		{name: "the same attempt", first: 2, second: 2},
	} {
		for _, first := range relayRowsWriters {
			for _, second := range relayRowsWriters {
				if first.name == second.name || (relation.latestJobs != 0 && !second.unguarded) {
					continue
				}
				pairs = append(pairs, relayRowsPair{
					name:  fmt.Sprintf("%s writes attempt %d, then %s writes %s", first.name, relation.first, second.name, relation.name),
					first: first, second: second, relation: relation,
				})
			}
		}
	}
	return pairs
}

func (pair relayRowsPair) pathKept() bool {
	if pair.relation.second < pair.relation.first {
		return !pair.first.unguarded
	}
	return !pair.first.unguarded || !pair.second.unguarded
}

func (r *checksRig) writePair(pair relayRowsPair) string {
	r.t.Helper()
	created := checksStart.Add(-2 * time.Hour)
	first, second := relayRowsAttempt(created, pair.relation.first), relayRowsAttempt(created, pair.relation.second)
	answer, jobs := r.completedAnswer(relayRowsRun, created, first)
	pair.first.write(r, relayRowsRun, answer, jobs)
	if why := r.completedMismatch(relayRowsRun, first); why != "" {
		r.t.Fatalf("after %s wrote attempt %d: %s", pair.first.name, first.number, why)
	}
	answer, jobs = r.completedAnswer(relayRowsRun, created, second)
	if pair.relation.latestJobs != 0 {
		_, jobs = r.completedAnswer(relayRowsRun, created, relayRowsAttempt(created, pair.relation.latestJobs))
	}
	pair.second.write(r, relayRowsRun, answer, jobs)
	if why := r.completedMismatch(relayRowsRun, relayRowsAttempt(created, max(first.number, second.number))); why != "" {
		return why
	}
	var pathKept bool
	if err := r.pool.QueryRow(r.ctx, `select workflow_path is not null from delivery_runs where repo = $1 and run_id = $2`,
		r.settings.DeployRepo, relayRowsRun).Scan(&pathKept); err != nil {
		r.t.Fatalf("read the workflow path of run %d: %v", relayRowsRun, err)
	}
	if want := pair.pathKept(); pathKept != want {
		return fmt.Sprintf("run %d holds a workflow path %t, want %t", relayRowsRun, pathKept, want)
	}
	return ""
}

// TestDeliveryRelayRowsEachPairOfWritersEndsAsThePrecedenceTableSays (T4): every ordered pair of
// two writers of a PR-checks run's row writes one run, the second writer with a later attempt, a
// stale earlier attempt or the same attempt. The writers are this release's intake of a completed
// envelope (routeWorkflowEnvelope) and its history import (ListRunIDsSkippingJobs, then
// storeListedCheckRun), which order their writes (upsertCheckRun); the previous build's five-minute
// listing (previousBuildPoll), which writes through its not-older guard (runNotOlder); and the
// release before's intake and five-minute listing (9d242f6a's statements, copied verbatim:
// releaseBefore), which have no guard. delivery_runs_keep_newer_check_run orders every write of a
// pr_checks row, so the row ends as the precedence table says: whoever writes second, it holds the
// later attempt, completed, with that attempt's jobs and proof. A later attempt is written by any
// writer, with that writer's jobs and proof; an unordered write of it over a row this release
// ordered is kept and clears the order (rule 3). A stale earlier attempt is refused by every writer:
// by this release's order, by the previous build's guard, and, for the release before, by the
// trigger (rule 1), after which its jobs write finds the later attempt stored and writes no job
// (ErrRunAttemptMoved), also where its latest attempt's jobs listing lists the later attempt's
// jobs. The same attempt keeps its completion, jobs and proof: an unordered write of the same
// snapshot over an ordered row changes no run fact (rule 3), and an ordered write of it over an
// unordered row installs the order (equal completion). The workflow path is kept from the first
// write that names it: every writer but the release before's names it.
func TestDeliveryRelayRowsEachPairOfWritersEndsAsThePrecedenceTableSays(t *testing.T) {
	t.Parallel()
	for _, pair := range relayRowsPairs() {
		t.Run(pair.name, func(t *testing.T) {
			t.Parallel()
			if why := newChecksRig(t).writePair(pair); why != "" {
				t.Fatal(why)
			}
		})
	}
}

// TestDeliveryRelayRowsARollbackAndARollForwardEndAsThePrecedenceTableSays (T6): runs of the
// PR-checks workflow are written by this release, then by the release before after an image
// rollback that leaves this release's columns and its trigger in place (9d242f6a's statements,
// copied verbatim: releaseBefore), then by this release again. This release relays three
// completions, one of them a rerun's, and imports a fourth run from its history. The release before
// stores a rerun of the first relayed run, keeps the second as its five-minute listing lists it,
// moves the imported run to a rerun, stores a new run, and marks a sixth run's jobs unfetchable from
// a 404 on its latest-attempt listing. delivery_runs_keep_newer_check_run skips its write of a stale
// listing of the relayed rerun's first attempt, whose latest-attempt jobs are the rerun's, and of a
// stale read of the imported run's first attempt (rule 1), so neither run moves back to its first
// attempt. This release's history import then skips every run whose stored attempt holds a proof
// and reads the marked run's jobs, as a mark that names no attempt skips none; its intake relays a
// third attempt of the first run and a new run. After each phase every run holds the attempt, jobs
// and proof the precedence table says.
func TestDeliveryRelayRowsARollbackAndARollForwardEndAsThePrecedenceTableSays(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	created := checksStart.Add(-3 * time.Hour)
	const rerun, kept, rewound, inserted, marked, relayedAfter, lowered = 9731, 9732, 9733, 9734, 9735, 9736, 9737
	runCreated := func(id int64) time.Time { return created.Add(time.Duration(id-rerun) * time.Minute) }
	answerOf := func(id int64, attempt int) (map[string]any, []map[string]any) {
		return rig.completedAnswer(id, runCreated(id), relayRowsAttempt(runCreated(id), attempt))
	}
	write := func(writer relayRowsWriter, id int64, attempt int) []string {
		answer, jobs := answerOf(id, attempt)
		return writer.write(rig, id, answer, jobs)
	}
	requireRows := func(phase string, want map[int64]int) {
		t.Helper()
		for id, attempt := range want {
			if why := rig.completedMismatch(id, relayRowsAttempt(runCreated(id), attempt)); why != "" {
				t.Fatalf("%s: %s", phase, why)
			}
		}
	}
	jobsOf := func(id int64, attempt int) string {
		return fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/%d/jobs", rig.settings.DeployRepo, id, attempt)
	}

	write(newIntakeWriter, rerun, 1)
	write(newIntakeWriter, kept, 1)
	write(newIntakeWriter, lowered, 2)
	write(newImportWriter, rewound, 1)
	requireRows("after this release wrote", map[int64]int{rerun: 1, kept: 1, lowered: 2, rewound: 1})

	write(beforeIntakeWriter, rerun, 2)
	write(beforePollWriter, kept, 1)
	stale, _ := answerOf(lowered, 1)
	_, latestJobs := answerOf(lowered, 2)
	beforePollWriter.write(rig, lowered, stale, latestJobs)
	write(beforePollWriter, rewound, 2)
	write(beforeIntakeWriter, rewound, 1)
	write(beforeIntakeWriter, inserted, 1)
	rig.github.answerJobsWith(marked, "", http.StatusNotFound)
	write(beforePollWriter, marked, 1)
	rig.requireMarked(marked, "after the release before's five-minute listing found its latest attempt's jobs gone")
	requireRows("after the release before wrote", map[int64]int{rerun: 2, kept: 1, lowered: 2, rewound: 2, inserted: 1})

	rig.github.answerJobsWith(marked, "", 0)
	for _, listed := range []struct {
		id      int64
		attempt int
		asked   []string
	}{
		{id: rerun, attempt: 2},
		{id: kept, attempt: 1},
		{id: lowered, attempt: 2},
		{id: rewound, attempt: 2},
		{id: inserted, attempt: 1},
		{id: marked, attempt: 1, asked: []string{jobsOf(marked, 1)}},
	} {
		requireAsked(t, fmt.Sprintf("this release's history import of run %d attempt %d after the roll forward", listed.id, listed.attempt), write(newImportWriter, listed.id, listed.attempt), listed.asked...)
	}
	write(newIntakeWriter, rerun, 3)
	write(newIntakeWriter, relayedAfter, 1)
	requireRows("after this release wrote again", map[int64]int{rerun: 3, kept: 1, lowered: 2, rewound: 2, inserted: 1, marked: 1, relayedAfter: 1})
}

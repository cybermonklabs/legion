package cievents

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The repair's tests seed the record straight into its tables (a test seeds them on purpose; the
// intake's handlers are tested on their own), at times relative to t0, so the view's 30-day windows,
// which read the database's clock, hold them.

// t0 is the start of every repair test's timeline: three days before the test runs, whole seconds.
var t0 = time.Now().UTC().Add(-72 * time.Hour).Truncate(time.Second)

// mins is t0 plus n minutes.
func mins(n int) time.Time { return t0.Add(time.Duration(n) * time.Minute) }

// world seeds one test's record and heads.
type world struct {
	t    *testing.T
	pool *store.Pool
	seq  int64
}

func newWorld(t *testing.T) *world {
	t.Helper()
	pool, _ := testPool(t)
	return &world{t: t, pool: pool}
}

func (w *world) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.pool.Exec(w.t.Context(), sql, args...); err != nil {
		w.t.Fatalf("seed: %v\n%s", err, sql)
	}
}

func (w *world) nextSeq() int64 { w.seq++; return w.seq }

// openHead makes sha the current head of open pull request number of repo.
func (w *world) openHead(repo string, number int, sha string) {
	w.t.Helper()
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state) values ($1, $2, $3, 'open')`, repo, number, sha)
}

// mergedHead makes sha the final head of pull request number of repo, merged at mergedAt.
func (w *world) mergedHead(repo string, number int, sha string, mergedAt time.Time) {
	w.t.Helper()
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state, merged_at) values ($1, $2, $3, 'merged', $4)`,
		repo, number, sha, mergedAt)
}

// formerHead makes sha a former head of open pull request number of repo.
func (w *world) formerHead(repo string, number int, sha string) {
	w.t.Helper()
	w.exec(`insert into pull_request_former_heads (repo, number, head_sha) values ($1, $2, $3)`, repo, number, sha)
}

// run seeds a check run row (a stub where r.Stub), its facts as r gives them; FirstStoredAt and
// LastMessageAt default to the first delivery.
func (w *world) run(r runRow) {
	w.t.Helper()
	if r.Repo == "" {
		r.Repo = testRepo
	}
	if !r.Stub {
		if r.Name == "" {
			r.Name = fmt.Sprintf("job %d", r.ID)
		}
		if r.AppID == 0 {
			r.AppID, r.AppSlug = testApp, testAppSlug
		}
		if r.HTMLURL == "" {
			r.HTMLURL = fmt.Sprintf("https://github.com/%s/runs/%d", r.Repo, r.ID)
		}
		if r.RepositoryID == 0 {
			r.RepositoryID = testRepoID
		}
	}
	if r.FirstStoredAt.IsZero() {
		r.FirstStoredAt = *r.FirstDeliveryAt
	}
	if r.LastMessageAt.IsZero() {
		r.LastMessageAt = latest(r.FirstStoredAt, deref0(r.LastDeliveryAt))
	}
	r.StreamSeq, r.StreamEpoch, r.Delivery = w.nextSeq(), testEpoch, fmt.Sprintf("delivery-%d", r.ID)
	if _, err := w.pool.Exec(w.t.Context(), upsertRun, append(r.values(), false)...); err != nil {
		w.t.Fatalf("seed run %d: %v", r.ID, err)
	}
}

// deref0 is *t, the zero time for nil.
func deref0(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// suiteSeed is a ci_check_suites row's facts.
type suiteSeed struct {
	id                       int64
	sha, status, conclusion  string
	app                      int64
	latest                   int
	updatedAt                time.Time
	completedAttempt         *int16
	firstStored              time.Time
	firstDelivery, lastDeliv *time.Time
	lastMessage              time.Time
	readAt                   *time.Time
	readStatus               *int32
	bodyOmitted, gone, stub  bool
}

func (w *world) suite(s suiteSeed) {
	w.t.Helper()
	if s.app == 0 {
		s.app = testApp
	}
	if s.lastMessage.IsZero() {
		s.lastMessage = latest(s.firstStored, latest(deref0(s.lastDeliv), deref0(s.readAt)))
	}
	if s.stub {
		w.exec(`insert into ci_check_suites (check_suite_id, repo, head_sha, stub, gone, first_stored_at, last_message_at,
			read_at, read_status, read_phase, stream_seq, stream_epoch, delivery)
			values ($1, $2, $3, true, $4, $5, $6, $7, $8, 'object', $9, $10, 'suite-stub')`,
			s.id, testRepo, s.sha, s.gone, s.firstStored, s.lastMessage, s.readAt, s.readStatus, w.nextSeq(), testEpoch)
		return
	}
	w.exec(`insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status, conclusion,
		latest_check_runs_count, lists_pull_request, updated_at, completed_attempt, body_omitted, gone, first_stored_at,
		first_delivery_at, last_delivery_at, last_message_at, read_at, read_status, read_phase, stream_seq, stream_epoch, delivery,
		ok_read_at)
		values ($1, $2, $3, $4, $5, 'app', $6, $7, $8, true, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18,
		case when $17::timestamptz is null then null else 'object' end, $19, $20, 'suite',
		case when $18::integer = 200 then $17::timestamptz end)`,
		s.id, testRepoID, testRepo, s.sha, s.app, s.status, s.conclusion, s.latest, s.updatedAt, s.completedAttempt,
		s.bodyOmitted, s.gone, s.firstStored, s.firstDelivery, s.lastDeliv, s.lastMessage, s.readAt, s.readStatus,
		w.nextSeq(), testEpoch)
}

// attemptSeed is a ci_workflow_runs row's facts.
type attemptSeed struct {
	run                      int64
	attempt                  int
	suite                    int64
	sha, status, event       string
	onDefault                bool
	startedAt                *time.Time
	updatedAt                time.Time
	firstStored              time.Time
	firstDelivery, lastDeliv *time.Time
	readAt                   *time.Time
	readStatus               *int32
	stub, gone               bool
}

func (w *world) attempt(a attemptSeed) {
	w.t.Helper()
	if a.event == "" {
		a.event = "pull_request"
	}
	last := latest(a.firstStored, latest(deref0(a.lastDeliv), deref0(a.readAt)))
	if a.stub {
		w.exec(`insert into ci_workflow_runs (run_id, run_attempt, repo, head_sha, stub, gone, first_stored_at, last_message_at,
			read_at, read_status, read_phase, stream_seq, stream_epoch, delivery)
			values ($1, $2, $3, $4, true, $5, $6, $7, $8, $9, 'object', $10, $11, 'attempt-stub')`,
			a.run, a.attempt, testRepo, a.sha, a.gone, a.firstStored, last, a.readAt, a.readStatus, w.nextSeq(), testEpoch)
		return
	}
	w.exec(`insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, on_default_branch,
		status, conclusion, run_started_at, updated_at, first_stored_at, first_delivery_at, last_delivery_at, last_message_at,
		read_at, read_status, stream_seq, stream_epoch, delivery, gone, ok_read_at)
		values ($1, $2, $3, $4, $5, '.github/workflows/ci.yaml', $6, $7, $8, case when $8 = 'completed' then 'success' else '' end,
		$9, $10, $11, $12, $13, $14, $15, $16, $17, $18, 'attempt', $19, case when $16::integer = 200 then $15::timestamptz end)`,
		a.run, a.attempt, a.suite, testRepo, a.sha, a.event, a.onDefault, a.status, a.startedAt, a.updatedAt, a.firstStored,
		a.firstDelivery, a.lastDeliv, last, a.readAt, a.readStatus, w.nextSeq(), testEpoch, a.gone)
}

// job seeds a ci_workflow_jobs row of job id (its check run's id), delivered at at.
func (w *world) job(id, run int64, attempt int, sha, status string, at time.Time) {
	w.t.Helper()
	w.exec(`insert into ci_workflow_jobs (job_id, repo, head_sha, run_id, run_attempt, status, conclusion, first_stored_at,
		first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, $2, $3, $4, $5, $6, case when $6 = 'completed' then 'success' else '' end, $7, $7, $7, $7, $8, $9, 'job')`,
		id, testRepo, sha, run, attempt, status, at, w.nextSeq(), testEpoch)
}

// step is a repair step over the world's record with production's waits and no publisher: what
// its view and its choice read, not what it publishes.
func (w *world) step() *RepairStep { return &RepairStep{Pool: w.pool, Waits: DefaultWaits} }

// due are the reads one pass would make with the cutoff and the clock at cutoff, each as
// "<kind> <id>[/<attempt>][ <name>] need <n>", in the pass's order.
func (w *world) due(cutoff time.Time) []string {
	w.t.Helper()
	reference := frontierSQLDue(w.t, w.step(), cutoff, cutoff)
	needs := frontierSQLProductDue(w.t, w, DefaultWaits, cutoff, cutoff)
	frontierSQLCompare(w.t, "repair needs from frontier", reference, needs)
	var reads []string
	for _, n := range choose(needs) {
		reads = append(reads, n.String())
	}
	return reads
}

// String names the read of n.
func (n owed) String() string {
	name := fmt.Sprintf("%s %d", n.object.Kind, n.object.ID)
	if n.object.Attempt > 0 {
		name += fmt.Sprintf("/%d", n.object.Attempt)
	}
	if n.object.Name != "" {
		name += " " + n.object.Name
	}
	return fmt.Sprintf("%s need %d", name, n.need)
}

// wantDue fails the test where the reads at cutoff are not want, in any order.
func (w *world) wantDue(at time.Time, want ...string) {
	w.t.Helper()
	got := w.due(at)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		w.t.Errorf("at %s the pass reads [%s], want [%s]", at.Sub(t0), strings.Join(got, "; "), strings.Join(want, "; "))
	}
}

// read records a repair answer of status about check run id at readAt, as the intake records one.
func (w *world) readRun(id int64, readAt time.Time, status int32) {
	w.t.Helper()
	w.exec(`update ci_check_runs set read_at = $2, read_status = $3, read_phase = 'object',
		last_message_at = greatest(last_message_at, $2), gone = gone or $3 in (404, 410) where check_run_id = $1`, id, readAt, status)
}

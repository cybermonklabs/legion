package cievents

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

var t0 = time.Now().UTC().Add(-72 * time.Hour).Truncate(time.Second)

func mins(n int) time.Time { return t0.Add(time.Duration(n) * time.Minute) }

type world struct {
	t    *testing.T
	pool *store.Pool
	seq  int64
}

func newWorld(t *testing.T) *world {
	t.Helper()
	pool, _ := testPool(t)
	w := &world{t: t, pool: pool}
	t.Cleanup(w.wantEachGiveUpAsked)
	return w
}

// wantEachGiveUpAsked fails a test that leaves a head where the view gives a need up and a read of the
// head's record would not ask the view.
func (w *world) wantEachGiveUpAsked() {
	ctx := context.Background()
	heads, err := collect(ctx, w.pool, `select distinct lower(repo), head_sha from ci_repair_needs where gave_up_at <= now() order by 1, 2`,
		func(ref *HeadRef) []any { return []any{&ref.Repo, &ref.SHA} })
	if err != nil {
		w.t.Errorf("read the heads with a need given up: %v", err)
		return
	}
	asked := askHeads(heads)
	places, err := collect(ctx, w.pool, headsReadADayOn, func(place *int) []any { return []any{place} }, asked.repos, asked.shas)
	if err != nil || len(places) != len(heads) {
		w.t.Errorf("a read asks the view about the places %v (%v) of the heads with a need given up, want each of %v", places, err, heads)
	}
}

func (w *world) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.pool.Exec(w.t.Context(), sql, args...); err != nil {
		w.t.Fatalf("seed: %v\n%s", err, sql)
	}
}

func (w *world) nextSeq() int64 { w.seq++; return w.seq }

func (w *world) openHead(repo string, number int, sha string) {
	w.t.Helper()
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state) values ($1, $2, $3, 'open')`, repo, number, sha)
}

func (w *world) mergedHead(repo string, number int, sha string, mergedAt time.Time) {
	w.t.Helper()
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state, merged_at) values ($1, $2, $3, 'merged', $4)`,
		repo, number, sha, mergedAt)
}

func (w *world) formerHead(repo string, number int, sha string) {
	w.t.Helper()
	w.exec(`insert into pull_request_former_heads (repo, number, head_sha) values ($1, $2, $3)`, repo, number, sha)
}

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

func deref0(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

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

func (w *world) job(id, run int64, attempt int, sha, status string, at time.Time) {
	w.t.Helper()
	w.exec(`insert into ci_workflow_jobs (job_id, repo, head_sha, run_id, run_attempt, status, conclusion, first_stored_at,
		first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, $2, $3, $4, $5, $6, case when $6 = 'completed' then 'success' else '' end, $7, $7, $7, $7, $8, $9, 'job')`,
		id, testRepo, sha, run, attempt, status, at, w.nextSeq(), testEpoch)
}

func (w *world) step() *RepairStep {
	return NewRepairStep(w.pool, &lanerepair.Publisher{}, DefaultWaits, nil, metrics.New())
}

func (w *world) searched(step *RepairStep, m intakeMoment) *needSearch {
	w.t.Helper()
	w.exec(`delete from ci_repair_looks`)
	search := step.searchNeeds(w.t.Context(), m)
	if !search.compared || !search.wholeRead || len(search.left) != 0 {
		w.t.Fatalf("the search left %d commits; compared %t, read whole %t", len(search.left), search.compared, search.wholeRead)
	}
	return search
}

func (w *world) noteGaveUp(step *RepairStep, now time.Time) error {
	w.t.Helper()
	return step.noteGaveUp(w.t.Context(), w.searched(step, intakeMoment{now: now, cutoff: now, answersThrough: now}), now)
}

func (w *world) due(cutoff time.Time) []string {
	w.t.Helper()
	step, m := w.step(), intakeMoment{now: cutoff, cutoff: cutoff, answersThrough: cutoff, known: true}
	var reads []string
	for _, n := range choose(w.searched(step, m).due(m, step.Waits.W)) {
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

func (w *world) wantDue(at time.Time, want ...string) {
	w.t.Helper()
	got := w.due(at)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		w.t.Errorf("at %s the pass reads [%s], want [%s]", at.Sub(t0), strings.Join(got, "; "), strings.Join(want, "; "))
	}
}

func (w *world) readRun(id int64, readAt time.Time, status int32) {
	w.t.Helper()
	w.exec(`update ci_check_runs set read_at = $2, read_status = $3, read_phase = 'object',
		last_message_at = greatest(last_message_at, $2), gone = gone or $3 in (404, 410) where check_run_id = $1`, id, readAt, status)
}

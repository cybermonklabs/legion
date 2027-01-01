package cievents

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// hostedEpoch is the CI copy stream's epoch in these tests.
const hostedEpoch int64 = 1_797_000_000_000_777

func hostedRunBody(id, attempt int64, status, conclusion string, started, updated time.Time) map[string]any {
	run := map[string]any{"id": id, "run_attempt": attempt, "check_suite_id": id + 1000, "path": ".github/workflows/envoy.yaml",
		"head_branch": "main", "head_sha": fmt.Sprintf("%040x", id), "event": "push", "status": status, "conclusion": nil,
		"run_started_at": started.Format(time.RFC3339), "updated_at": updated.Format(time.RFC3339)}
	if conclusion != "" {
		run["conclusion"] = conclusion
	}
	return run
}

func hostedJobBody(id, runID, attempt int64, status, conclusion string) map[string]any {
	job := map[string]any{"id": id, "run_id": runID, "run_attempt": attempt, "head_sha": fmt.Sprintf("%040x", runID),
		"status": status, "conclusion": nil, "started_at": "2026-12-19T06:01:00Z", "completed_at": nil}
	if conclusion != "" {
		job["conclusion"], job["completed_at"] = conclusion, "2026-12-19T06:04:00Z"
	}
	return job
}

// hostedCopy is the copy the listener stores on the CI copy stream of a delivery of event whose
// object is object, in testRepo, with the input it was built from.
func hostedCopy(t *testing.T, event, delivery string, object map[string]any) (contracts.Envelope, contracts.GithubEnvelopeInput) {
	t.Helper()
	input := contracts.GithubEnvelopeInput{Event: event, Delivery: delivery, EventID: "event-" + delivery, TraceID: "trace-" + delivery,
		Body: map[string]any{"action": "completed", event: object, "repository": map[string]any{"full_name": testRepo, "id": testRepoID}}}
	raw, err := json.Marshal(input.Body)
	if err != nil {
		t.Fatal(err)
	}
	copied, ok := contracts.GithubCICopy(input, raw)
	if !ok {
		t.Fatalf("contracts.GithubCICopy carries no copy of the %s delivery %s", event, delivery)
	}
	if copied.Topic = contracts.GitHubCICopyReferenceStreamSubject(copied.Topic); copied.Topic == "" {
		t.Fatalf("the %s copy %s has no subject on the CI copy stream", event, delivery)
	}
	return copied, input
}

func copiesRaw(t *testing.T, item contracts.Envelope, seq uint64) Raw {
	t.Helper()
	raw := envelopeRaw(t, item, hostedEpoch, seq)
	raw.Stream = cievidence.CopiesStream
	return raw
}

func wholeCopy(t *testing.T, event, delivery string, object map[string]any, seq uint64) Raw {
	t.Helper()
	copied, _ := hostedCopy(t, event, delivery, object)
	return copiesRaw(t, copied, seq)
}

func markerCopy(t *testing.T, event, delivery string, object map[string]any, seq uint64) Raw {
	t.Helper()
	copied, input := hostedCopy(t, event, delivery, object)
	return copiesRaw(t, contracts.GithubCICopyMarker(copied, input, 4<<20, "past the hub's max payload"), seq)
}

func applyAll(t *testing.T, pool *store.Pool, raws ...Raw) {
	t.Helper()
	for i, result := range applyCommitted(t, pool, Default(), raws...) {
		if result.Err != nil || result.Parked != "" || result.Refused != "" {
			t.Fatalf("the copy %d on %s was not applied: %+v", i, raws[i].Subject, result)
		}
	}
}

func attemptHosted(t *testing.T, pool *store.Pool, run, attempt int64) (started, runStarted *time.Time, conflict bool, conclusion string) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `select attempt_started_at, run_started_at, conflict, conclusion from ci_workflow_runs
		where run_id = $1 and run_attempt = $2`, run, attempt).Scan(&started, &runStarted, &conflict, &conclusion); err != nil {
		t.Fatalf("read workflow run %d attempt %d: %v", run, attempt, err)
	}
	return started, runStarted, conflict, conclusion
}

func startIs(a *time.Time, b time.Time) bool { return a != nil && a.Equal(b) }

// An attempt's attempt_started_at is the earliest run_started_at a message gave that is its own
// start: a first attempt's, else one later than the attempt before's start. run_started_at keeps
// the first start any message named, which a rerun's first messages give as the attempt before's.
func TestAnAttemptKeepsItsOwnStartAlone(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	ten := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	steps := []struct {
		name    string
		attempt int64
		started time.Time
		want    *time.Time
	}{
		{name: "the first attempt's start", attempt: 1, started: ten, want: &ten},
		{name: "a rerun's message that names the attempt before's start", attempt: 2, started: ten},
		{name: "a rerun's message that names a later start", attempt: 2, started: ten.Add(20 * time.Minute), want: new(ten.Add(20 * time.Minute))},
		{name: "a rerun's message that names an earlier own start", attempt: 2, started: ten.Add(15 * time.Minute), want: new(ten.Add(15 * time.Minute))},
		{name: "a rerun's message that names a start before the attempt before's", attempt: 2, started: ten.Add(-time.Hour), want: new(ten.Add(15 * time.Minute))},
		{name: "an attempt whose attempt before the record lacks", attempt: 5, started: ten.Add(time.Hour)},
	}
	for i, step := range steps {
		seq := uint64(i + 1)
		applyAll(t, pool, wholeCopy(t, contracts.GithubWorkflowRun, fmt.Sprintf("start-%d", seq),
			hostedRunBody(8100, step.attempt, "in_progress", "", step.started, ten.Add(time.Duration(i+1)*time.Minute)), seq))
		started, runStarted, _, _ := attemptHosted(t, pool, 8100, step.attempt)
		if step.want == nil && started != nil || step.want != nil && !startIs(started, *step.want) {
			t.Fatalf("%s: attempt_started_at is %v, want %v", step.name, started, step.want)
		}
		if step.attempt == 2 && !startIs(runStarted, ten) {
			t.Errorf("%s: run_started_at is %v, want the first start a message named, %s", step.name, runStarted, ten)
		}
	}
}

// Two completed states of an attempt with different conclusions mark its conflict, which stays; a
// repeated completed state with the same conclusion marks none.
func TestTwoCompletedStatesThatDisagreeMarkTheAttemptsConflict(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	ten := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	for i, step := range []struct {
		status, conclusion string
		updated            time.Duration
		conflict           bool
	}{
		{"in_progress", "", time.Minute, false},
		{"completed", "success", 5 * time.Minute, false},
		{"completed", "success", 5 * time.Minute, false},
		{"completed", "failure", 5 * time.Minute, true},
		{"completed", "success", 6 * time.Minute, true},
	} {
		seq := uint64(i + 1)
		applyAll(t, pool, wholeCopy(t, contracts.GithubWorkflowRun, fmt.Sprintf("conflict-%d", seq),
			hostedRunBody(8200, 1, step.status, step.conclusion, ten, ten.Add(step.updated)), seq))
		if _, _, conflict, conclusion := attemptHosted(t, pool, 8200, 1); conflict != step.conflict {
			t.Fatalf("after copy %d (%s %s) the conflict is %v (conclusion %q), want %v", seq, step.status, step.conclusion, conflict, conclusion, step.conflict)
		}
	}
}

// A job's completed states of one attempt with different conclusions mark its conflict; a newer
// attempt that moves the job clears it.
func TestAJobsDisagreeingCompletedStatesMarkItsConflictUntilANewerAttempt(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	for i, step := range []struct {
		attempt            int64
		status, conclusion string
		conflict           bool
	}{
		{1, "completed", "success", false},
		{1, "completed", "success", false},
		{1, "completed", "failure", true},
		{1, "in_progress", "", true},
		{2, "queued", "", false},
	} {
		seq := uint64(i + 1)
		applyAll(t, pool, wholeCopy(t, contracts.GithubWorkflowJob, fmt.Sprintf("job-conflict-%d", seq),
			hostedJobBody(8300, 8301, step.attempt, step.status, step.conclusion), seq))
		var conflict bool
		var status string
		if err := pool.QueryRow(t.Context(), `select conflict, status from ci_workflow_jobs where job_id = 8300`).Scan(&conflict, &status); err != nil {
			t.Fatal(err)
		}
		if conflict != step.conflict {
			t.Fatalf("after copy %d (attempt %d %s %s) the job's conflict is %v (status %s), want %v", seq, step.attempt, step.status, step.conclusion, conflict, status, step.conflict)
		}
	}
}

type omittedRecord struct {
	kind, subject, repository string
	published                 time.Time
}

func readOmitted(t *testing.T, pool *store.Pool, epoch int64, seq uint64) (omittedRecord, bool) {
	t.Helper()
	var r omittedRecord
	err := pool.QueryRow(t.Context(), `select kind, subject, lower((payload::jsonb ->> 'payload')::jsonb ->> 'repository'), published_at
		from ci_event_parked where stream_epoch = $1 and stream_seq = $2 and reason = 'body_omitted'`, epoch, int64(seq)).
		Scan(&r.kind, &r.subject, &r.repository, &r.published)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return r, true
}

func effectClaimed(t *testing.T, pool *store.Pool, delivery, effect string) bool {
	t.Helper()
	var held bool
	if err := pool.QueryRow(t.Context(), `select exists (select from applied_deliveries where delivery_id = $1 and effect = $2)`,
		delivery, effect).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

// A run or job copy whose body the listener left out is applied, so its effect is claimed as
// before, and leaves a body_omitted record that names its repository in the form the hosted CI
// facts read it. A whole copy leaves none.
func TestALeftOutBodyIsClaimedAndRecorded(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	start := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	raws := []Raw{
		markerCopy(t, contracts.GithubWorkflowRun, "left-out-run", hostedRunBody(8400, 1, "completed", "success", start, start), 1),
		markerCopy(t, contracts.GithubWorkflowJob, "left-out-job", hostedJobBody(8401, 8400, 1, "completed", "success"), 2),
		wholeCopy(t, contracts.GithubWorkflowRun, "whole-run", hostedRunBody(8402, 1, "completed", "success", start, start), 3),
	}
	applyAll(t, pool, raws...)
	for _, c := range []struct {
		seq              uint64
		delivery, effect string
		kind             string
		recorded         bool
	}{
		{1, "left-out-run", workflowRunEffect, contracts.GithubWorkflowRun, true},
		{2, "left-out-job", workflowJobEffect, contracts.GithubWorkflowJob, true},
		{3, "whole-run", workflowRunEffect, contracts.GithubWorkflowRun, false},
	} {
		if !effectClaimed(t, pool, c.delivery, c.effect) {
			t.Errorf("%s: no %s claim", c.delivery, c.effect)
		}
		record, ok := readOmitted(t, pool, hostedEpoch, c.seq)
		if ok != c.recorded {
			t.Fatalf("%s: a body_omitted record is %v, want %v", c.delivery, ok, c.recorded)
		}
		if ok && (record.kind != c.kind || record.subject != raws[c.seq-1].Subject || record.repository != testRepo ||
			!record.published.Equal(raws[c.seq-1].PublishedAt)) {
			t.Errorf("%s: the record is %+v, want kind %s, subject %s, repository %s, published %s", c.delivery, record, c.kind,
				raws[c.seq-1].Subject, testRepo, raws[c.seq-1].PublishedAt)
		}
	}
}

// A marker parked no_handler (an older build had no handler for it) and replayed turns its parked
// row into the body_omitted record, which the replay then keeps; a whole copy's replayed row goes.
func TestAReplayedMarkerKeepsItsRecord(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	start := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	marker := markerCopy(t, contracts.GithubWorkflowRun, "replayed-marker", hostedRunBody(8500, 1, "completed", "success", start, start), 11)
	whole := wholeCopy(t, contracts.GithubWorkflowRun, "replayed-whole", hostedRunBody(8501, 1, "completed", "success", start, start), 12)
	for _, raw := range []Raw{marker, whole} {
		if _, err := pool.Exec(ctx, `insert into ci_event_parked (stream_epoch, stream_seq, kind, subject, delivery, reason, payload, published_at, not_before)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, raw.StreamEpoch, int64(raw.StreamSeq), contracts.GithubWorkflowRun, raw.Subject,
			"delivery-"+raw.Subject, ParkedNoHandler, string(raw.Data), raw.PublishedAt, laneActivatedAt); err != nil {
			t.Fatal(err)
		}
	}
	outcome, err := NewReplayer(Default()).Batch(ctx, pool, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Applied[contracts.GithubWorkflowRun] != 2 {
		t.Fatalf("the replay applied %v, want both workflow_run rows", outcome.Applied)
	}
	if record, ok := readOmitted(t, pool, hostedEpoch, 11); !ok || record.repository != testRepo {
		t.Errorf("the replayed marker's record is %+v, %v; want a body_omitted record of %s", record, ok, testRepo)
	}
	var left int
	if err := pool.QueryRow(ctx, `select count(*) from ci_event_parked where stream_epoch = $1 and stream_seq = 12`, hostedEpoch).Scan(&left); err != nil || left != 0 {
		t.Errorf("the replayed whole copy left %d parked rows (%v), want none", left, err)
	}
}

// coverageRow is a position's coverage: its start, whether a coverage_commit_at is stored, and
// whether it is the position's last_commit_at (the coverage holds).
type coverageRow struct {
	since        *time.Time
	marked, held bool
}

func readCoverage(t *testing.T, pool *store.Pool, durable string) coverageRow {
	t.Helper()
	var r coverageRow
	if err := pool.QueryRow(t.Context(), `select coverage_since, coverage_commit_at is not null,
			coalesce(coverage_commit_at = last_commit_at, false) from ci_event_positions where durable = $1 and worker = 0`,
		durable).Scan(&r.since, &r.marked, &r.held); err != nil {
		t.Fatal(err)
	}
	return r
}

// RecordApplied keeps the CI copy lane's coverage: it begins where none is held, holds through each
// batch of the stored stream, begins again after any write of the position by an older release (a
// batch it applied, a move to a new stream at a lower sequence, a batch of a stale stream), and leaves
// every other lane's row without coverage.
func TestRecordAppliedKeepsTheCopyLanesCoverage(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	const other = "another-lane"
	long := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, durable := range []string{bus.DispatchCICopiesPosition, other} {
		if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable, worker, last_applied_seq, last_applied_published_at, last_commit_at,
			fetched_seq, stream_epoch) values ($1, 0, 0, $2, $2, 0, 5)`, durable, long); err != nil {
			t.Fatal(err)
		}
	}
	record := func(durable string, epoch int64, seq uint64) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := RecordApplied(ctx, tx, durable, epoch, seq, long.Add(time.Duration(seq)*time.Second), nil, long.Add(time.Duration(seq)*time.Second)); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, bus.DispatchCICopiesPosition); err != nil {
			t.Fatal(err)
		}
	}
	check := func(step string, wantOld, wantHeld bool) {
		t.Helper()
		got := readCoverage(t, pool, bus.DispatchCICopiesPosition)
		if got.since == nil || got.since.Equal(long) != wantOld || got.held != wantHeld {
			t.Fatalf("%s: the coverage is since %v, held %v; want the old start %v, held %v", step, got.since, got.held, wantOld, wantHeld)
		}
	}
	age := func() {
		exec(`update ci_event_positions set coverage_since = '2000-01-01T00:00:00Z' where durable = $1`)
	}
	record(bus.DispatchCICopiesPosition, 5, 10)
	record(other, 5, 10)
	check("the first batch", false, true)
	if got := readCoverage(t, pool, other); got.since != nil || got.marked {
		t.Errorf("another lane's row has the coverage %+v, want none", got)
	}
	age()
	record(bus.DispatchCICopiesPosition, 5, 12)
	check("the next batch", true, true)
	record(bus.DispatchCICopiesPosition, 5, 11)
	check("a batch redelivered behind the position", true, true)
	record(bus.DispatchCICopiesPosition, 4, 30)
	check("a batch of another epoch", true, false)
	record(bus.DispatchCICopiesPosition, 5, 31)
	check("the next batch of the stored stream", false, true)
	// An older release's writes, which set last_commit_at and never coverage_commit_at.
	age()
	exec(`update ci_event_positions set last_applied_seq = 40, last_commit_at = last_commit_at + interval '1 second' where durable = $1`)
	check("a batch an older release applied", true, false)
	record(bus.DispatchCICopiesPosition, 5, 41)
	check("a batch after an older release applied one", false, true)
	age()
	exec(`update ci_event_positions set stream_epoch = 6, last_applied_seq = 3, last_commit_at = last_commit_at + interval '1 second'
		where durable = $1`)
	record(bus.DispatchCICopiesPosition, 6, 4)
	check("a batch after an older release moved the position to a new stream below the coverage", false, true)
	age()
	exec(`update ci_event_positions set last_commit_at = last_commit_at + interval '1 second' where durable = $1`)
	record(bus.DispatchCICopiesPosition, 6, 5)
	check("a batch after an older release applied a batch of a stale stream", false, true)
	exec(`update ci_event_positions set coverage_since = null, coverage_commit_at = null where durable = $1`)
	record(bus.DispatchCICopiesPosition, 6, 6)
	check("a batch after a release that kept no coverage", false, true)
}

package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The CI intake's apply, end to end through a real hub: each batch one transaction, each message a
// savepoint, each acknowledgement after the commit (D6).

// writingRegistry is a registry with one handler of ciTestKind that stores each message in
// ci_rig_rows, answering answer's error first where answer is set.
func writingRegistry(calls *recordingCI, answer func(context.Context, pgx.Tx, cievents.Message) error) *cievents.Registry {
	return cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_write", calls, func(ctx context.Context, tx pgx.Tx, msg cievents.Message) error {
		if answer != nil {
			if err := answer(ctx, tx, msg); err != nil {
				return err
			}
		}
		return writeRow(ctx, tx, msg)
	}))
}

// A batch whose commit fails is handed back whole and applied once on its redelivery; until its
// commit, the durable's acknowledgement floor and the stored position stay where they were. Mutant:
// the acknowledgement before the commit (the failed batch is never redelivered, nothing is stored;
// fails).
func TestTheIntakeAcknowledgesOnlyAfterTheCommit(t *testing.T) {
	t.Parallel()
	calls := &recordingCI{}
	r := newCIRig(t, writingRegistry(calls, nil), ciRigOptions{})
	r.rowsTable()
	for i := range 3 {
		r.publishDelivery(ciTestKind, fmt.Sprintf("delivery-%d", i), `{}`)
	}
	release, reached := r.blockCommits(errors.New("the injected commit failure"))
	r.start()
	testwait.Until(t, "the first batch to reach its commit", func() (int64, bool) { return reached(), reached() >= 1 })
	if info := r.consumer(); info.AckFloor.Stream != 0 || info.NumAckPending != 3 {
		t.Errorf("before the commit the durable reads floor %d, ack pending %d; want 0 and the batch's 3", info.AckFloor.Stream, info.NumAckPending)
	}
	if p, _ := r.position(); p.lastApplied != 0 {
		t.Errorf("before the commit the position reads %d, want 0", p.lastApplied)
	}
	release()
	r.awaitAckFloor(3)
	r.awaitApplied(3)
	rows := r.rows()
	if len(rows) != 3 {
		t.Fatalf("the batch stored %d rows after its failed commit and its redelivery, want 3 (each once): %+v", len(rows), rows)
	}
	for _, row := range rows {
		if row.txid != rows[0].txid {
			t.Errorf("the rows were stored by transactions %d and %d, want the one commit of the redelivered batch", rows[0].txid, row.txid)
		}
	}
}

// A message redelivered after a newer batch committed leaves the position at the newer: the
// position is written by greatest. Mutant: the position set, not greatest (the older redelivery
// moves it back to 1; fails).
func TestThePositionNeverMovesBack(t *testing.T) {
	t.Parallel()
	var handedBack atomic.Bool
	calls := &recordingCI{}
	r := newCIRig(t, writingRegistry(calls, func(_ context.Context, _ pgx.Tx, msg cievents.Message) error {
		if msg.ID == "delivery-1" && handedBack.CompareAndSwap(false, true) {
			return fmt.Errorf("%w: once", cievents.RetryLater)
		}
		return nil
	}), ciRigOptions{})
	r.rowsTable()
	for i := 1; i <= 3; i++ {
		r.publishDelivery(ciTestKind, fmt.Sprintf("delivery-%d", i), `{}`)
	}
	r.start()
	r.awaitAckFloor(3)
	if p, _ := r.position(); p.lastApplied != 3 {
		t.Errorf("after the redelivery of sequence 1 the position reads %d, want 3", p.lastApplied)
	}
	if got := len(r.rows()); got != 3 {
		t.Errorf("%d rows stored, want 3", got)
	}
}

// A delivery the listener published again beyond the stream's two-minute duplicate window, which
// the stream stores again, finds its claim and changes nothing: its handler is not called. Mutant:
// no claim (the copy is applied a second time; fails).
func TestARepeatedDeliveryBeyondTheDuplicateWindowChangesNothing(t *testing.T) {
	t.Parallel()
	calls := &recordingCI{}
	r := newCIRig(t, writingRegistry(calls, nil), ciRigOptions{duplicates: time.Second})
	r.rowsTable()
	item := ciEnvelope(ciTestKind, "delivery-once", `{}`)
	r.publish(item)
	copySeq := r.republish(item)
	r.start()
	r.awaitAckFloor(copySeq)
	if rows := r.rows(); len(rows) != 1 || calls.count() != 1 {
		t.Errorf("a delivery and its copy beyond the window stored %d rows with %d handler calls, want 1 and 1", len(rows), calls.count())
	}
}

// poisonRows makes ci_rig_keys, whose key a handler writes, and the key a row of the batch then
// collides with.
func poisonKeysTable(t *testing.T, r *ciRig, taken string) {
	t.Helper()
	if _, err := r.pool.Exec(context.Background(), `create table ci_rig_keys (key text primary key)`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(context.Background(), `insert into ci_rig_keys (key) values ($1)`, taken); err != nil {
		t.Fatal(err)
	}
}

// One message of a batch of 100 that no retry can apply is parked poison with its error and the
// other 99 apply in the same commit, all 100 acknowledged: (a) a handler's ErrPoison, (b) a write
// that violates a unique constraint (SQLSTATE 23505). (c) A serialization failure (40001) once hands
// the batch back whole, parks nothing, and the 100 apply on its redelivery. Mutants: no savepoint
// (the batch is handed back for ever; fails on a and b); a transient error parked (fails on c).
func TestAPoisonMessageInABatchIsParkedAndTheOther99Apply(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		answer     func(context.Context, pgx.Tx, cievents.Message) error
		keys       bool
		wantParked bool
		wantError  string
	}{
		{name: "a handler's ErrPoison", wantParked: true, wantError: "the injected poison",
			answer: func(ctx context.Context, tx pgx.Tx, msg cievents.Message) error {
				if msg.ID == "delivery-50" {
					// It writes its row first: only its savepoint's rollback takes the row away.
					if err := writeRow(ctx, tx, msg); err != nil {
						return err
					}
					return fmt.Errorf("%w: the injected poison", cievents.ErrPoison)
				}
				return nil
			}},
		{name: "a unique violation", keys: true, wantParked: true, wantError: "23505",
			answer: func(ctx context.Context, tx pgx.Tx, msg cievents.Message) error {
				_, err := tx.Exec(ctx, `insert into ci_rig_keys (key) values ($1)`, msg.ID)
				return err
			}},
		{name: "a serialization failure once", wantParked: false,
			answer: func() func(context.Context, pgx.Tx, cievents.Message) error {
				var failed atomic.Bool
				return func(ctx context.Context, tx pgx.Tx, msg cievents.Message) error {
					if msg.ID == "delivery-50" && failed.CompareAndSwap(false, true) {
						_, err := tx.Exec(ctx, `do $$ begin raise exception 'the injected serialization failure' using errcode = '40001'; end $$`)
						return err
					}
					return nil
				}
			}()},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			calls := &recordingCI{}
			r := newCIRig(t, writingRegistry(calls, row.answer), ciRigOptions{})
			r.rowsTable()
			if row.keys {
				poisonKeysTable(t, r, "delivery-50")
			}
			var last uint64
			for i := 1; i <= 100; i++ {
				last = r.publishDelivery(ciTestKind, fmt.Sprintf("delivery-%d", i), `{}`)
			}
			r.start()
			r.awaitAckFloor(last)
			rows := r.rows()
			parked, ok := r.parked(r.streamEpoch(), 50)
			switch {
			case row.wantParked && (!ok || parked.reason != cievents.ParkedPoison || !strings.Contains(parked.errText, row.wantError)):
				t.Errorf("message 50's parked row = %+v (held %t), want poison with %q in its error", parked, ok, row.wantError)
			case row.wantParked && len(rows) != 99:
				t.Errorf("%d rows stored, want the other 99", len(rows))
			case !row.wantParked && (r.parkedCount("") != 0 || len(rows) != 100):
				t.Errorf("after a transient failure %d rows are parked and %d stored, want none parked and 100 stored once each", r.parkedCount(""), len(rows))
			}
			for _, stored := range rows {
				if stored.txid != rows[0].txid {
					t.Errorf("rows were stored by transactions %d and %d, want the batch's one commit", rows[0].txid, stored.txid)
					break
				}
			}
		})
	}
}

// A message whose write meets a statement timeout (SQLSTATE 57014) every time hands its batch back
// until the server has delivered it 5 times; then it is applied alone, parked poison with the error
// text and acknowledged, and the others apply. Mutant: no repeat rule (the batch is handed back for
// ever; fails).
func TestAMessageThatFailsFiveTimesIsAppliedAloneAndParkedOnAnyError(t *testing.T) {
	t.Parallel()
	calls := &recordingCI{}
	r := newCIRig(t, writingRegistry(calls, func(ctx context.Context, tx pgx.Tx, msg cievents.Message) error {
		if msg.ID != "delivery-7" {
			return nil
		}
		// The timeout applies from the statement after the one that sets it.
		if _, err := tx.Exec(ctx, `select set_config('statement_timeout', '1', true)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `select pg_sleep(1)`)
		return err
	}), ciRigOptions{})
	r.rowsTable()
	var last uint64
	for i := 1; i <= 100; i++ {
		last = r.publishDelivery(ciTestKind, fmt.Sprintf("delivery-%d", i), `{}`)
	}
	r.start()
	r.awaitAckFloor(last)
	parked, ok := r.parked(r.streamEpoch(), 7)
	if !ok || parked.reason != cievents.ParkedPoison || !strings.Contains(parked.errText, "statement timeout") {
		t.Errorf("the message that times out every time is parked as %+v (held %t), want poison with its error", parked, ok)
	}
	if rows := r.rows(); len(rows) != 99 {
		t.Errorf("%d rows stored, want the other 99", len(rows))
	}
	delivered := 0
	for _, msg := range calls.all() {
		if msg.ID == "delivery-7" {
			delivered++
		}
	}
	if delivered < ciRepeatedDeliveries {
		t.Errorf("the handler saw the failing message %d times, want at least %d before it was parked", delivered, ciRepeatedDeliveries)
	}
}

// A message of a kind this build has no handler for is parked no_handler with its whole envelope,
// under its kind, and acknowledged. Mutant: such a message dropped (no row; fails).
func TestAMessageOfAKindWithNoHandlerIsParkedWithItsPayload(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.NewRegistry(), ciRigOptions{})
	item := ciEnvelope("check_suite", "delivery-suite", `{"action":"completed","check_suite":{"id":7}}`)
	seq := r.publish(item)
	r.start()
	r.awaitAckFloor(seq)
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	parked, ok := r.parked(r.streamEpoch(), seq)
	if !ok || parked.reason != cievents.ParkedNoHandler || parked.kind != "check_suite" || parked.payload != string(data) || parked.delivery != "delivery-suite" {
		t.Errorf("the check_suite message is parked as %+v (held %t), want no_handler under check_suite with its whole envelope %s",
			parked, ok, data)
	}
	if got := r.metricValue("envoy_dispatch_ci_intake_parked_total", `kind="check_suite"`, `reason="no_handler"`); got != "1" {
		t.Errorf("envoy_dispatch_ci_intake_parked_total{kind=check_suite,reason=no_handler} = %q, want 1", got)
	}
}

// suiteRepair is a repair answer of check suite 7, of the kind W2-E2's handler applies.
func suiteRepair(readAt time.Time) contracts.Envelope {
	return contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: "check_suite", Repo: "octo-org/octo-repo", ObjectID: 7, Need: "2", HeadSHA: "abc123", Reason: contracts.RepairOverdue,
		Boundary: 1, BoundaryEpoch: 1, ReadAt: readAt, Status: 200, Phase: contracts.RepairPhaseObject,
		Body: json.RawMessage(`{"id":7,"status":"completed"}`),
	})
}

// A .repair answer of kind check_suite, parked by a build with no check_suite handler, is stored
// under check_suite, never repair, and the next build's check_suite handler replays it at its bind,
// as the repair answer it is. Mutant: parked under repair (no handler replays it; fails).
func TestAParkedRepairIsStoredUnderItsPayloadsKind(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.NewRegistry(), ciRigOptions{})
	seq := r.publish(suiteRepair(time.Now().UTC()))
	_, stop := r.start()
	r.awaitAckFloor(seq)
	parked, ok := r.parked(r.streamEpoch(), seq)
	if !ok || parked.kind != "check_suite" || parked.reason != cievents.ParkedNoHandler {
		t.Fatalf("the check_suite repair is parked as %+v (held %t), want no_handler under check_suite", parked, ok)
	}
	stop()
	calls := &recordingCI{}
	r.registry = cievents.NewRegistry(ciHandler("check_suite", "ci_check_suite", calls, nil))
	r.start()
	testwait.Until(t, "the next build's check_suite handler to replay the parked repair", func() (int, bool) {
		return calls.count(), calls.count() == 1
	})
	msg := calls.all()[0]
	if msg.Kind != "check_suite" || msg.Repair == nil || msg.Repair.ObjectID != 7 {
		t.Errorf("the replayed row reached the handler as %+v, want the check_suite repair answer of suite 7", msg)
	}
	testwait.Until(t, "the replayed row to be deleted", func() (bool, bool) {
		_, held := r.parked(r.streamEpoch(), seq)
		return held, !held
	})
}

// A workflow_job message is applied by the build's workflow_job handler: it leaves no parked row,
// writes its job's row, and its claim (its delivery, effect ci_workflow_job) is written as every
// applied message's is (D6, "Parking"). It runs with the build's registry (cievents.Default).
// Mutants: the handler not registered (the message is parked no_handler; fails); the handler applied
// without its claim (no applied_deliveries row; fails).
func TestAWorkflowJobMessageIsAppliedToItsJobRow(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	seq := r.publishDelivery(contracts.GithubWorkflowJob, "delivery-job", `{"action":"completed","workflow_job":{"id":9,`+
		`"run_id":8,"run_attempt":1,"head_sha":"abc123","status":"completed","conclusion":"success",`+
		`"started_at":"2026-12-19T05:00:00Z","completed_at":"2026-12-19T05:01:00Z"},`+
		`"repository":{"id":1,"full_name":"octo-org/octo-repo"}}`)
	r.start()
	r.awaitAckFloor(seq)
	r.awaitApplied(seq)
	var jobs, claims int
	if err := r.pool.QueryRow(context.Background(), `select
		(select count(*) from ci_workflow_jobs where job_id = 9 and run_id = 8 and status = 'completed'),
		(select count(*) from applied_deliveries where delivery_id = 'delivery-job' and effect = 'ci_workflow_job')`).
		Scan(&jobs, &claims); err != nil {
		t.Fatal(err)
	}
	if parked := r.parkedCount(""); parked != 0 || jobs != 1 || claims != 1 {
		t.Errorf("a workflow_job message left %d parked rows, %d job rows and %d claims of ci_workflow_job, want none, one and one",
			parked, jobs, claims)
	}
}

// checkRunBody is a check_run delivery's body for run id at head abc123 of octo-org/octo-repo,
// completed with conclusion.
func checkRunBody(id int64, conclusion string) string {
	return checkRunBodyAt(id, "abc123", conclusion)
}

// checkRunBodyAt is checkRunBody at head.
func checkRunBodyAt(id int64, head, conclusion string) string {
	return fmt.Sprintf(`{"action":"completed","check_run":{"id":%d,"head_sha":%q,"name":"build","status":"completed",`+
		`"conclusion":%q,"started_at":"2026-12-19T05:00:00Z","completed_at":"2026-12-19T05:01:00Z",`+
		`"html_url":"https://github.com/octo-org/octo-repo/runs/%d","app":{"id":15368,"slug":"github-actions"},`+
		`"check_suite":{"id":77},"output":{"title":"done","summary":"all good"}},`+
		`"repository":{"id":1,"full_name":"octo-org/octo-repo"}}`, id, head, conclusion, id)
}

// runRepair is a repair answer of run id read at readAt, whose body is the run completed with
// conclusion, under the boundary (epoch, boundary).
func runRepair(id int64, conclusion string, readAt time.Time, epoch int64, boundary uint64) contracts.Envelope {
	var body map[string]any
	_ = json.Unmarshal([]byte(checkRunBody(id, conclusion)), &body)
	run, _ := json.Marshal(body["check_run"])
	return contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: contracts.GithubCheckRun, Repo: "octo-org/octo-repo", ObjectID: id, Need: "1", HeadSHA: "abc123",
		Reason: contracts.RepairOverdue, Boundary: boundary, BoundaryEpoch: epoch, ReadAt: readAt, Status: 200,
		Phase: contracts.RepairPhaseObject, Body: run,
	})
}

// storedRun is the record's row of a run, as these tests read it.
type storedRun struct {
	conclusion   string
	unresolved   bool
	unresolvedAt *time.Time
	readAt       *time.Time
	readStatus   *int32
	readBoundary *int64
	streamSeq    int64
	epoch        int64
	delivery     string
}

// readRun reads run id's row of ci_check_runs.
func (r *ciRig) readRun(id int64) storedRun {
	r.t.Helper()
	var run storedRun
	if err := r.pool.QueryRow(context.Background(), `select conclusion, unresolved, unresolved_at, read_at, read_status,
		read_boundary, stream_seq, stream_epoch, delivery from ci_check_runs where check_run_id = $1`, id).
		Scan(&run.conclusion, &run.unresolved, &run.unresolvedAt, &run.readAt, &run.readStatus, &run.readBoundary,
			&run.streamSeq, &run.epoch, &run.delivery); err != nil {
		r.t.Fatalf("read check run %d: %v", id, err)
	}
	return run
}

// A repair answer the stream holds twice, the second copy beyond the duplicate window, is applied
// once: the second copy finds the claim of its message id and writes nothing. Between the two
// copies a newer delivery that differs leaves the run unresolved; the first copy's read began
// before that delivery, so a second apply of it would unsettle the run again and move
// unresolved_at to the copy's publish time. Mutant: no claim (the copy moves unresolved_at; fails).
func TestARepeatedRepairAnswerIsAppliedOnce(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{duplicates: time.Second})
	first := r.publishDelivery(contracts.GithubCheckRun, "delivery-run", checkRunBody(901, "success"))
	answer := runRepair(901, "success", time.Now().UTC(), r.streamEpoch(), first)
	r.publish(answer)
	newer := r.publishDelivery(contracts.GithubCheckRun, "delivery-run-newer", checkRunBody(901, "failure"))
	r.start()
	r.awaitAckFloor(newer)
	before := r.readRun(901)
	if !before.unresolved || before.unresolvedAt == nil {
		t.Fatalf("after a differing delivery newer than the answer the run is unresolved %t at %v, want unresolved", before.unresolved, before.unresolvedAt)
	}
	second := r.republish(answer)
	r.awaitAckFloor(second)
	if after := r.readRun(901); after.unresolvedAt == nil || !after.unresolvedAt.Equal(*before.unresolvedAt) ||
		after.streamSeq != before.streamSeq || after.delivery != before.delivery {
		t.Errorf("the answer's copy beyond the duplicate window moved the run from %+v to %+v; want it unchanged", before, after)
	}
}

// A second read whose answer equals the stored run, under a message id of its own, still records
// its read: read_at moves to its read time and read_status is GitHub's, and its read point (its
// boundary) becomes the run's, since it is the newest read that found the state; nothing else of
// the run changes: not its state, its stream position or its claim. Mutants: an equal answer writes
// no read facts (read_at stays the first read's; fails); an equal answer takes the run as its own
// (the claim moves; fails).
func TestAnEqualRepairAnswerStillRecordsItsRead(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	r.publishDelivery(contracts.GithubCheckRun, "delivery-run", checkRunBody(902, "success"))
	firstRead := time.Now().UTC().Truncate(time.Microsecond)
	secondRead := firstRead.Add(time.Minute)
	r.publish(runRepair(902, "success", firstRead, r.streamEpoch(), 1))
	r.start()
	r.awaitApplied(2)
	before := r.readRun(902)
	last := r.publish(runRepair(902, "success", secondRead, r.streamEpoch(), 2))
	r.awaitAckFloor(last)
	after := r.readRun(902)
	if after.readAt == nil || !after.readAt.Equal(secondRead) || after.readStatus == nil || *after.readStatus != 200 {
		t.Errorf("after the second equal answer the run reads read_at %v, read_status %v; want %s and 200", after.readAt, after.readStatus, secondRead)
	}
	if after.conclusion != before.conclusion || after.unresolved != before.unresolved || after.streamSeq != before.streamSeq ||
		after.epoch != before.epoch || after.delivery != before.delivery {
		t.Errorf("the equal answer changed the run beyond its read from %+v to %+v", before, after)
	}
	if before.delivery != "delivery-run" || before.readBoundary == nil || *before.readBoundary != 1 ||
		after.readBoundary == nil || *after.readBoundary != 2 {
		t.Errorf("the equal answers left the claim %q and the read boundaries %v then %v; want the delivery's claim and 1 then 2",
			before.delivery, before.readBoundary, after.readBoundary)
	}
}

// The CI intake marks owed the check states of the issue that holds an open pull request at a head
// (check_states_owed) in the batch that changed what the record serves of that head, so the settler
// reads the head again: a first check_run delivery of a run at the head marks the issue once; a
// second delivery of the same run with the same content, under a delivery id of its own, changes
// nothing the record serves and marks nothing; a delivery of a run at another head marks nothing
// for the issue. The marks are cleared once the intake has bound, so a mark its bind made is not
// read as the first delivery's.
//
// Mutant: CIIntake.commit does not call cievents.MarkOwed (the first delivery marks nothing; fails).
func TestTheIntakeMarksTheIssueAtAHeadOwedOnlyWhenItsBatchChangedTheHead(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	ctx := t.Context()
	head, other := strings.Repeat("ab", 20), strings.Repeat("cd", 20)
	issue := seedHeadIssue(t, ctx, r.pool, 41)
	readAt := time.Now()
	if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{
		Repo: "octo-org/octo-repo", Number: 41, HeadSHA: head, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: "https://github.com/octo-org/octo-repo/pull/41", EventAt: &readAt, CheckedAt: &readAt,
	}); err != nil {
		t.Fatalf("store octo-org/octo-repo#41 at %s: %v", head, err)
	}
	r.start()
	r.awaitBound()
	// marks clears the marks, publishes a check_run delivery under delivery whose body is body, waits
	// for the intake to acknowledge it, and counts the issue's marks.
	marks := func(delivery, body string) int {
		t.Helper()
		if _, err := r.pool.Exec(ctx, `delete from check_states_owed`); err != nil {
			t.Fatalf("clear the marks: %v", err)
		}
		r.awaitAckFloor(r.publishDelivery(contracts.GithubCheckRun, delivery, body))
		var count int
		if err := r.pool.QueryRow(ctx, `select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&count); err != nil {
			t.Fatalf("count the marks of %s: %v", issue, err)
		}
		return count
	}
	if got := marks("delivery-owed-first", checkRunBodyAt(951, head, "success")); got != 1 {
		t.Errorf("the first delivery of run 951 at %s marked %s %d times, want once", head, issue, got)
	}
	if got := marks("delivery-owed-again", checkRunBodyAt(951, head, "success")); got != 0 {
		t.Errorf("a second delivery of run 951 with the same content marked %s %d times, want none: the record serves the same", issue, got)
	}
	if got := marks("delivery-owed-other", checkRunBodyAt(952, other, "failure")); got != 0 {
		t.Errorf("a delivery of run 952 at another head, %s, marked %s %d times, want none", other, issue, got)
	}
	if parked := r.parkedCount(""); parked != 0 {
		t.Errorf("the deliveries left %d parked rows, want none: each is applied", parked)
	}
}

// The CI intake marks owed the check states of every issue that holds an open pull request when it
// takes the hold, before it reads one message: the build before it writes the record from the CI
// lane with no mark, and holds this durable until this process takes it over, so without the mark
// the settler never reads those heads again (cievents.MarkOpenHeadsOwed, as the delivery intake's take-over
// makes it).
//
// Mutant: tryBind makes no mark (the issue is unmarked once the intake has bound; fails).
func TestTheIntakeTakingTheHoldMarksEveryOpenHeadOwed(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	ctx := t.Context()
	head := strings.Repeat("ef", 20)
	issue := seedHeadIssue(t, ctx, r.pool, 42)
	readAt := time.Now()
	if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{
		Repo: "octo-org/octo-repo", Number: 42, HeadSHA: head, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: "https://github.com/octo-org/octo-repo/pull/42", EventAt: &readAt, CheckedAt: &readAt,
	}); err != nil {
		t.Fatalf("store octo-org/octo-repo#42 at %s: %v", head, err)
	}
	if _, err := r.pool.Exec(ctx, `delete from check_states_owed`); err != nil {
		t.Fatalf("clear the marks the head's own write made: %v", err)
	}
	r.start()
	r.awaitBound()
	var count int
	if err := r.pool.QueryRow(ctx, `select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatalf("count the marks of %s: %v", issue, err)
	}
	if count == 0 {
		t.Errorf("the intake that took the hold left %s unmarked, want its open head marked owed", issue)
	}
}

// A bind that takes the hold and then cannot bind the durable marks nothing: while NATS cannot
// answer for the stream, the intake retries its bind every bindEvery, and a mark at each try would
// write a row and a notification for every issue with an open head each time, and settle each of
// them again, for as long as the outage lasts. The mark comes once the durable is bound.
//
// Mutant: the mark made right after the hold is taken (the issue is marked at each failed try;
// fails).
func TestABindThatCannotBindTheDurableMarksNothing(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{noDurable: true})
	ctx := t.Context()
	head := strings.Repeat("ab", 20)
	issue := seedHeadIssue(t, ctx, r.pool, 43)
	readAt := time.Now()
	if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{
		Repo: "octo-org/octo-repo", Number: 43, HeadSHA: head, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: "https://github.com/octo-org/octo-repo/pull/43", EventAt: &readAt, CheckedAt: &readAt,
	}); err != nil {
		t.Fatalf("store octo-org/octo-repo#43 at %s: %v", head, err)
	}
	if err := r.js.DeleteStream(bus.Stream); err != nil {
		t.Fatalf("delete %s, so no bind can read it: %v", bus.Stream, err)
	}
	if _, err := r.pool.Exec(ctx, `delete from check_states_owed`); err != nil {
		t.Fatalf("clear the marks the head's own write made: %v", err)
	}
	r.start()
	testwait.Until(t, "three binds that took the hold and could not bind the durable", func() (int, bool) {
		tries := strings.Count(r.logs.String(), "dispatch ci intake: bind the durable")
		return tries, tries >= 3
	})
	var count int
	if err := r.pool.QueryRow(ctx, `select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatalf("count the marks of %s: %v", issue, err)
	}
	if count != 0 {
		t.Errorf("binds that could not bind the durable marked %s %d times, want none", issue, count)
	}
}

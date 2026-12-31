package cievents

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func insertRun(t *testing.T, pool *store.Pool, run testRun, seq uint64) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name,
		app_id, app_slug, check_suite_id, status, conclusion, html_url, first_stored_at, first_delivery_at,
		last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, $2, $3, $4, 'build', $5, $6, $7, 'completed', 'success', 'https://github.com/octo-org/octo-repo/runs/1',
		$8, $8, $8, $8, $9, $10, 'delivery')`,
		run.id, testRepoID, run.repo, run.sha, testApp, testAppSlug, run.suite, at(seq), int64(seq), testEpoch); err != nil {
		t.Fatal(err)
	}
}

func recordParked(t *testing.T, pool *store.Pool, answer contracts.CIRepair, publishedAt time.Time) {
	t.Helper()
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	msg := Message{Repair: &answer, PublishedAt: publishedAt, StreamEpoch: testEpoch, StreamSeq: 99, ID: "repair-parked"}
	if err := RecordParkedRead(ctx, tx, msg); err != nil {
		t.Fatalf("RecordParkedRead: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// A repair answer the intake parked still counts as a read of the run it names, so the repair waits
// as it does after any read (plan D6, D7): RecordParkedRead writes the run's read_at with the
// answer's read time, read_status 0 and the answer's phase, and changes nothing else of the run. A
// newer read already recorded stays; a replay reads nothing; a kind whose table this build lacks
// writes nothing; a run the record does not hold gets a stub of that read, at the parked message's
// position. Mutant: no stub for a lacking run (the run is read every pass; fails).
func TestAParkedRepairAnswerIsRecordedAsAReadOfItsRun(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	run := newTestRun(7101)
	insertRun(t, pool, run, 10)
	before := mustStored(t, pool, run.id)
	readTime := at(30)
	answer := contracts.CIRepair{
		Repair: true, Kind: contracts.GithubCheckRun, Repo: run.repo, ObjectID: run.id, Need: "4", HeadSHA: run.sha,
		Reason: contracts.RepairUnresolved, Boundary: 25, BoundaryEpoch: testEpoch, ReadAt: readTime, Status: 200,
		Phase: contracts.RepairPhaseObject,
	}
	recordParked(t, pool, answer, at(31))

	after := mustStored(t, pool, run.id)
	if !sameTime(after.ReadAt, readTime) || after.ReadStatus == nil || *after.ReadStatus != 0 ||
		after.ReadPhase == nil || *after.ReadPhase != contracts.RepairPhaseObject {
		t.Fatalf("after the parked answer the run's read is at %s, status %v, phase %v: want %s, 0, object",
			timeText(after.ReadAt), deref(after.ReadStatus), deref(after.ReadPhase), readTime.Format(time.RFC3339))
	}
	if after.state() != before.state() || after.StreamSeq != before.StreamSeq || after.ReadBoundary != nil ||
		!after.LastMessageAt.Equal(before.LastMessageAt) || !sameTime(after.LastDeliveryAt, *before.LastDeliveryAt) {
		t.Errorf("the parked answer changed the run beyond its read:\nbefore %s seq %d\nafter  %s seq %d boundary %v",
			before.state(), before.StreamSeq, after.state(), after.StreamSeq, deref(after.ReadBoundary))
	}

	older := answer
	older.ReadAt = at(20)
	recordParked(t, pool, older, at(32))
	if got := mustStored(t, pool, run.id); !sameTime(got.ReadAt, readTime) {
		t.Errorf("an older parked read moved the run's read to %s, want %s kept", timeText(got.ReadAt), readTime.Format(time.RFC3339))
	}

	replay := contracts.CIRepair{
		Repair: true, Kind: contracts.GithubCheckRun, Repo: run.repo, Reason: contracts.RepairReplay, Delivery: "delivery-9",
		ReplayOf: &contracts.ReplayOf{PublishedAt: at(9), StreamEpoch: testEpoch, StreamSeq: 9},
	}
	recordParked(t, pool, replay, at(40))
	suite := answer
	suite.Kind, suite.ReadAt = "check_suite", at(41)
	recordParked(t, pool, suite, at(42))
	if got := mustStored(t, pool, run.id); !sameTime(got.ReadAt, readTime) {
		t.Errorf("a replay or another kind's answer moved the run's read to %s", timeText(got.ReadAt))
	}

	lacking := answer
	lacking.ObjectID, lacking.ReadAt = 7199, at(50)
	recordParked(t, pool, lacking, at(51))
	stub, ok := stored(t, pool, 7199)
	if !ok || !stub.Stub || !sameTime(stub.ReadAt, at(50)) || deref(stub.ReadStatus) != int32(0) || stub.Status != "" ||
		stub.StreamSeq != 99 || stub.StreamEpoch != testEpoch || stub.Delivery != "repair-parked" || !stub.FirstStoredAt.Equal(at(51)) {
		t.Errorf("a parked answer of a run the record lacks left %+v (held %t), want a stub read at %s with status 0 at (%d, 99)",
			stub, ok, at(50).Format(time.RFC3339), testEpoch)
	}
	if head := readHead(t, pool, run.repo, run.sha); head.Known != true || len(head.Runs) != 1 {
		t.Errorf("with a stub at the head the record reads %d runs (known %t), want the one held run", len(head.Runs), head.Known)
	}
}

// The reader the routes and the settler are given (StoreReader) answers a head's record as Read does
// over its database, and a head the record holds no row of as not known.
func TestTheStoreReaderAnswersAHeadsRecord(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	run := newTestRun(7201)
	insertRun(t, pool, run, 10)
	var reader Reader = StoreReader{Queryer: pool}
	got, err := reader.Read(ctx, run.repo, run.sha)
	if err != nil || !got.Known || len(got.Runs) != 1 || got.Runs[0].ID != run.id {
		t.Fatalf("the reader answers %+v (%v); want the head known with run %d", got, err, run.id)
	}
	if none, err := reader.Read(ctx, run.repo, newTestRun(7202).sha); err != nil || none.Known {
		t.Errorf("the reader answers %+v (%v) for a head with no row; want it not known", none, err)
	}
}

func TestCapturedHeadRecordsKeepTheirStatementFacts(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	var seq sequence
	sha, unknown := headSHA(7301), headSHA(7302)
	wholeSuite(t, pool, &seq, 7301, 7302, sha, "build")
	insertJob(t, pool, 73010, 7302, 1, sha)
	statusAt(t, pool, sha, "ci/status", 7303, stamp(50), seq.take())
	before := readHead(t, pool, testRepo, sha)
	if !before.Whole() || len(before.Runs) != 1 || len(before.Statuses) != 1 || before.Placed[73010] != 1 {
		t.Fatalf("before capture: %+v; want a whole head with its run, status and placement", before)
	}
	raw := captureHeads(t, pool, []string{testRepo, strings.ToUpper(testRepo), testRepo}, []string{sha, sha, unknown})
	if _, err := pool.Exec(ctx, `update ci_check_runs set conclusion = 'failure', stream_seq = 1,
		stream_epoch = $2 where head_sha = $1`, sha, testEpoch+1); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update ci_workflow_jobs set run_attempt = 2 where job_id = 73010`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update ci_commit_statuses set state = 'failure' where head_sha = $1`, sha); err != nil {
		t.Fatal(err)
	}
	if err := control(t, pool, contracts.LaneSuspend, 2, "capture-suspended", 100); err != nil {
		t.Fatal(err)
	}
	records, err := DecodeHeadRecords(raw)
	if err != nil {
		t.Fatal(err)
	}
	captured, ok := records.Head(strings.ToUpper(testRepo), sha)
	if !ok || !reflect.DeepEqual(captured, before) {
		t.Fatalf("captured head = %+v, present %t; want the pre-mutation head %+v", captured, ok, before)
	}
	fresh := readHead(t, pool, testRepo, sha)
	if fresh.Runs[0].Conclusion != "failure" || fresh.Statuses[0].State != "failure" ||
		fresh.Placed[73010] != 2 || fresh.StreamEpoch != testEpoch+1 || fresh.Generation != 1 ||
		!reflect.DeepEqual(gapsOf(fresh, GapLaneSuspended), []Gap{{Reason: GapLaneSuspended}}) {
		t.Fatalf("fresh head = %+v; want the changed run, status, placement, generation and suspended lane", fresh)
	}
	if head, ok := records.Head(testRepo, unknown); !ok || head.Known || !head.Whole() {
		t.Errorf("requested unknown head = %+v, present %t; want an unknown whole head", head, ok)
	}
	if _, ok := records.Head(testRepo, headSHA(7303)); ok {
		t.Error("an unrequested head is present in the capture")
	}
	if _, err := DecodeHeadRecords([]byte(`{"invalid":true}`)); err == nil {
		t.Error("a malformed capture decoded without an error")
	}
}

func captureHeads(t *testing.T, q store.Queryer, repos, shas []string) []byte {
	t.Helper()
	var raw []byte
	if err := q.QueryRow(t.Context(), `select `+HeadRecordsSQL(`$1::text[]`, `$2::text[]`), repos, shas).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestARecordKeepsTheTransactionsMergeGroupCutoff(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	var seq sequence
	sha := headSHA(7401)
	mergeGroupRun(t, pool, 7401, 7402, sha, time.Now(), seq.take())
	statusAt(t, pool, sha, "ci/status", 7403, stamp(10), seq.take())
	insertLaneGap(t, pool, at(200))
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var began time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update ci_workflow_runs
		set first_stored_at = $2::timestamptz - interval '30 days' + (clock_timestamp() - $2::timestamptz) / 2
		where run_id = $1`, int64(7401), began); err != nil {
		t.Fatal(err)
	}
	records, err := DecodeHeadRecords(captureHeads(t, tx, []string{testRepo}, []string{sha}))
	if err != nil {
		t.Fatal(err)
	}
	head, held := records.Head(testRepo, sha)
	if !held {
		t.Fatal("the capture holds no record of the requested head")
	}
	if gap, held := head.Touched("ci/status"); !held || gap.Reason != GapStatusBeforeLaneGap {
		t.Fatalf("the transaction's merge-group status gap = %+v, held=%t; want its start-time cutoff to keep the gap", gap, held)
	}
	fresh := readHead(t, pool, testRepo, sha)
	if gap, held := fresh.Touched("ci/status"); held && gap.Reason == GapStatusBeforeLaneGap {
		t.Fatalf("a fresh transaction still applies the expired merge-group cutoff: %+v", gap)
	}
}

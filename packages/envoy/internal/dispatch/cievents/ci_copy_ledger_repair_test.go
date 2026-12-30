package cievents

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// proofRepairRun stores a run of the copy lane's fetch record over the copies first..last of epoch,
// as the copy lane's watch stores one (InsertCIGap): measured, reason fetched_not_applied and
// durable_proved, counted. Its gap_from is from, as proofRepairProve's is.
func proofRepairRun(t *testing.T, pool *store.Pool, epoch, first, last int64, from time.Time) {
	t.Helper()
	laneRepairExec(t, pool, `insert into ci_event_gaps
		(stream_epoch,first_seq,last_seq,gap_from,gap_to,closed_at,counted_at,unmeasured,reason,durable_proved)
		values ($1,$2,$3,$4,$5,$5,$5,false,'fetched_not_applied',true)`, epoch, first, last, from, from.Add(time.Minute))
}

// A fetch record proves work inside its own range while the applied position
// is short. Advancing that position lets the ordinary scan finish the range.
func TestARangeARunProvesReadsOnlyItsOwnReceiptsWhileTheCopyPositionIsShort(t *testing.T) {
	t.Parallel()
	rig := newLaneRepairRig(t)
	rig.receive(laneRepairDebt{checkRun: 95, delivery: "early-5", rawSeq: 5},
		laneRepairDebt{checkRun: 92, delivery: "run-12", rawSeq: 12})
	durable := proofRepairAckCopies(rig, 15, 30)
	proofRepairPosition(rig, 29, durable.Created)
	proofRepairRun(t, rig.pool, rig.epoch, 11, 12, rig.from)
	proofRepairWork(rig, 11, 12, 30, time.Now().UTC().Add(-contracts.GitHubCIReceiptTTL-time.Hour))

	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the stage-1 pass: %v", err)
	}
	if got := rig.reads.Load(); got != 1 {
		t.Errorf("the stage-1 pass sent %d GitHub object reads, want the one of the debt at 12", got)
	}
	if got := laneRepairClaimed(t, rig.pool, "run-12"); got == 0 {
		t.Errorf("the stage-1 pass left the debt at 12 unclaimed")
	}
	if got := laneRepairClaimed(t, rig.pool, "early-5"); got != 0 {
		t.Errorf("the stage-1 pass claimed the debt at 5, outside the run, through %d", got)
	}
	if r := rig.row(11, 12); r.phase != "ready" || r.after != (lossPosition{}) {
		t.Errorf("after the stage-1 pass the work row is %+v, want ready with after_* at the start", r)
	}

	proofRepairPosition(rig, 30, durable.Created)
	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the pass once the position reached 30: %v", err)
	}
	if r := rig.row(11, 12); r.phase != "finished" {
		t.Errorf("once the position reached 30 the range was %+v, want finished", r)
	}
	if got := rig.reads.Load(); got != 1 || laneRepairClaimed(t, rig.pool, "early-5") != 0 {
		t.Errorf("once the position reached 30 the repair sent %d object reads in all or claimed copy 5, want one read and no claim at 5", got)
	}
}

// A delivery limit keeps the proved scan on the fetch record's range until the
// durable can deliver without that limit.
func TestARangeARunProvesReadsItsOwnReceiptsUnderADeliveryLimit(t *testing.T) {
	t.Parallel()
	rig := newLaneRepairRig(t)
	rig.receive(laneRepairDebt{checkRun: 95, delivery: "early-5", rawSeq: 5},
		laneRepairDebt{checkRun: 92, delivery: "run-12", rawSeq: 12})
	durable := proofRepairAckCopies(rig, 15, 30)
	proofRepairPosition(rig, 30, durable.Created)
	proofRepairMaxDeliver(rig, 5)
	proofRepairRun(t, rig.pool, rig.epoch, 11, 12, rig.from)
	proofRepairWork(rig, 11, 12, 30, time.Now().UTC().Add(-contracts.GitHubCIReceiptTTL-time.Hour))

	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the pass under a delivery limit: %v", err)
	}
	if got := rig.reads.Load(); got != 1 {
		t.Errorf("under a delivery limit the pass sent %d GitHub object reads, want the one of the debt at 12", got)
	}
	if got := laneRepairClaimed(t, rig.pool, "early-5"); got != 0 {
		t.Errorf("under a delivery limit the pass claimed the debt at 5, outside the run, through %d", got)
	}
	if r := rig.row(11, 12); r.phase != "ready" || r.after != (lossPosition{}) {
		t.Errorf("under a delivery limit the pass left the work row at %+v, want ready with after_* at the start", r)
	}
	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the second pass under a delivery limit: %v", err)
	}
	if r := rig.row(11, 12); r.phase != "ready" {
		t.Errorf("after the second pass under a delivery limit the range was %+v, want ready", r)
	}

	proofRepairMaxDeliver(rig, -1)
	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the pass with the limit lifted: %v", err)
	}
	if r := rig.row(11, 12); r.phase != "finished" {
		t.Errorf("after the delivery limit lifted the range was %+v, want finished", r)
	}
	if got := rig.reads.Load(); got != 1 || laneRepairClaimed(t, rig.pool, "early-5") != 0 {
		t.Errorf("after the delivery limit lifted the repair sent %d object reads in all or claimed copy 5, want one read and no claim at 5", got)
	}
}

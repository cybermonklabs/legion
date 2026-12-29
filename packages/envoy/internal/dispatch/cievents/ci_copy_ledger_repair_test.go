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

// TestARangeARunProvesReadsOnlyItsOwnReceiptsWhileTheCopyPositionIsShort pins R-7a for a run of
// the copy lane's fetch record (design r8 §4.7 and §6.3): a work range a run proves is read as a
// delivery proof's is. As TestAProvedRangeWhoseCopyPositionIsShortReadsOnlyItsOwnReceiptsUntilTheGatePasses,
// with the run 11..12 in place of the delivery proof: the copy durable's floor is 30 with its
// declared configuration and no delivery limit, and the copy position's last_applied_seq is 29, so
// the applied gate fails. Want: the pass reads the debt at 12 once and not the one at 5, and leaves
// the row ready with after_* at the start. Control: once the position reaches 30, the gated scan
// reads the debt at 5.
// Mutant: the proved gate reading delivery proofs alone (reason retention_prefix; the first pass
// reads nothing; fails).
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
	if got := rig.reads.Load(); got != 2 {
		t.Errorf("control: once the position reached 30 the repair sent %d GitHub object reads in all, want 2 (the gated scan reads the debt at 5)", got)
	}
}

// TestARangeARunProvesReadsItsOwnReceiptsUnderADeliveryLimit pins R-7b for a run of the copy
// lane's fetch record (design r8 §4.7 and §6.3), the case the fetch record exists for: the copy
// position's last_applied_seq is 30, but the copy durable's MaxDeliver is 5, so the applied gate
// fails. Want: the pass reads the debt at 12 once, not the one at 5, and leaves the row ready.
// Control: with the limit lifted, the next pass's gated scan reads the debt at 5.
// Mutant: as R-7a's (fails).
func TestARangeARunProvesReadsItsOwnReceiptsUnderADeliveryLimit(t *testing.T) {
	t.Parallel()
	rig := newLaneRepairRig(t)
	rig.receive(laneRepairDebt{checkRun: 95, delivery: "early-5", rawSeq: 5},
		laneRepairDebt{checkRun: 92, delivery: "run-12", rawSeq: 12})
	durable := proofRepairAckCopies(rig, 15, 30)
	proofRepairPosition(rig, 30, durable.Created)
	proofRepairMaxDeliver(rig, 5)
	proofRepairRun(t, rig.pool, rig.epoch, 11, 12, rig.from)
	proofRepairWork(rig, 11, 12, 30, time.Now().UTC().Add(time.Hour))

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

	proofRepairMaxDeliver(rig, -1)
	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the pass with the limit lifted: %v", err)
	}
	if got := rig.reads.Load(); got != 2 {
		t.Errorf("control: with the limit lifted the repair sent %d GitHub object reads in all, want 2", got)
	}
}

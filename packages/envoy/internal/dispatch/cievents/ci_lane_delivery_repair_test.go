//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// proofRepairProve stores a delivery proof of the copies first..last of epoch, as the intake's
// InsertCIGap stores one: measured, reason CIGapRetentionPrefix and durable_proved. Its gap_from is
// from, the work row's own bound in these tests, so the proof is never a newer bound of a work row
// of its extent (ci_loss_bound) and the pass's re-arm leaves that row alone.
func proofRepairProve(t *testing.T, pool *store.Pool, epoch, first, last int64, from time.Time) {
	t.Helper()
	laneRepairExec(t, pool, `insert into ci_event_gaps
		(stream_epoch,first_seq,last_seq,gap_from,gap_to,closed_at,counted_at,unmeasured,reason,durable_proved)
		values ($1,$2,$3,$4,$5,$5,$5,false,$6,true)`, epoch, first, last, from, from.Add(time.Minute), CIGapRetentionPrefix)
}

// proofRepairWork inserts the waiting work row first..last of the rig's copy epoch with the
// watermark retained, from the receipt stream's creation, so the pass's window judgment makes it
// ready, and observed at observed. It returns the row's id.
func proofRepairWork(rig *laneRepairRig, first, last, retained int64, observed time.Time) int64 {
	rig.t.Helper()
	return laneRepairInsert(rig.t, rig.pool, `insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase,request_retained_through,request_earliest_at)
		values ($1,$2,$3,$4,$5,$6,'waiting',$4,$5) returning id`, rig.epoch, first, last, retained, rig.from, observed)
}

// proofRepairProvedAfter reads the stage-1 position (proved_after_*) of the rig's work row
// first..last.
func proofRepairProvedAfter(rig *laneRepairRig, first, last int64) lossPosition {
	rig.t.Helper()
	var p lossPosition
	if err := rig.pool.QueryRow(rig.t.Context(), `select proved_after_raw, proved_after_receipt, proved_after_guid
		from ci_loss_recovery where stream_epoch = $1 and first_seq = $2 and last_seq = $3`, rig.epoch, first, last).
		Scan(&p.raw, &p.receipt, &p.guid); err != nil {
		rig.t.Fatalf("read the stage-1 position of the work row %d..%d: %v", first, last, err)
	}
	return p
}

// proofRepairStore stores the copies first..through of the rig's copy topic after the purge, with
// payloads that name no delivery. It checks that the copy stream then holds 15..through, so no
// copy expired.
func proofRepairStore(rig *laneRepairRig, first, through uint64) {
	t := rig.t
	t.Helper()
	for seq := first; seq <= through; seq++ {
		if ack, err := rig.js.Publish(laneRepairCopyTopic, []byte("copy")); err != nil || ack.Sequence != seq {
			t.Fatalf("store copy %d: %v, %v", seq, ack, err)
		}
	}
	copies, err := rig.client.CIStreamInfo(t.Context(), cievidence.CopiesStream)
	if err != nil || copies.FirstSeq != 15 || copies.LastSeq != through {
		t.Fatalf("the copy stream is at %+v (%v), want copies 15..%d", copies, err, through)
	}
}

// proofRepairAckCopies stores the copies first..through (proofRepairStore) and lets the copy
// durable deliver and acknowledge every one, so its acknowledgement floor is through. It returns
// the durable's state at that floor.
func proofRepairAckCopies(rig *laneRepairRig, first, through uint64) bus.CIConsumerState {
	t := rig.t
	t.Helper()
	ctx := t.Context()
	proofRepairStore(rig, first, through)
	want := int(through - first + 1)
	acked := 0
	testwait.Until(t, "the copy durable to deliver every copy", func() (int, bool) {
		batch, err := rig.client.FetchCIFrom(ctx, cievidence.CopiesStream, bus.DispatchCIDurable, want-acked, time.Second)
		if err != nil {
			t.Fatalf("fetch the copies: %v", err)
		}
		for _, msg := range batch {
			if err := msg.Ack(); err != nil {
				t.Fatalf("acknowledge copy %d: %v", msg.StreamSeq, err)
			}
			acked++
		}
		return acked, acked == want
	})
	return testwait.Until(t, fmt.Sprintf("the copy durable's floor at copy %d", through), func() (bus.CIConsumerState, bool) {
		state, err := rig.client.CIConsumerInfoOn(ctx, cievidence.CopiesStream, bus.DispatchCIDurable)
		return state, err == nil && state.AckFloorStreamSeq == through
	})
}

// proofRepairPosition records the rig's copy position at last_applied_seq applied, under the copy
// durable created at created. It checks that the row the applied gate reads is that one.
func proofRepairPosition(rig *laneRepairRig, applied uint64, created int64) {
	rig.t.Helper()
	rig.exec(`update ci_event_positions set last_applied_seq = $3, consumer_created = $4
		where durable = $1 and worker = 0 and stream_epoch = $2`, bus.DispatchCICopiesPosition, rig.epoch, int64(applied), created)
	if n := rig.count(`select count(*) from ci_event_positions where durable = $1 and worker = 0 and stream_epoch = $2
		and last_applied_seq = $3 and consumer_created = $4`, bus.DispatchCICopiesPosition, rig.epoch, int64(applied), created); n != 1 {
		rig.t.Fatalf("%d copy positions at %d under the durable created at %d, want one", n, applied, created)
	}
}

// proofRepairMaxDeliver sets the copy durable's delivery limit to limit; a limit of -1 is none.
func proofRepairMaxDeliver(rig *laneRepairRig, limit int) {
	t := rig.t
	t.Helper()
	info, err := rig.js.ConsumerInfo(cievidence.CopiesStream, bus.DispatchCIDurable)
	if err != nil {
		t.Fatal(err)
	}
	config := info.Config
	config.MaxDeliver = limit
	if _, err := rig.js.UpdateConsumer(cievidence.CopiesStream, &config); err != nil {
		t.Fatalf("set the copy durable's delivery limit to %d: %v", limit, err)
	}
	state, err := rig.client.CIConsumerInfoOn(t.Context(), cievidence.CopiesStream, bus.DispatchCIDurable)
	if err != nil || (limit > 0 && state.Config.MaxDeliver != limit) || (limit <= 0 && state.Config.MaxDeliver > 0) {
		t.Fatalf("the copy durable's delivery limit is %d (%v), want %d", state.Config.MaxDeliver, err, limit)
	}
}

// proofRepairStageOneRig is a rig whose one work range takes stage 1. The work row is (copy epoch,
// 11, 12, retained through 30), with a delivery proof of 11..12. Its gate fails: the copy durable
// acknowledged no copy, so its floor is below 30. A debt at raw 12 of the delivery lost-12, whose
// copy the rig's purge removed.
func proofRepairStageOneRig(t *testing.T) *laneRepairRig {
	t.Helper()
	rig := newLaneRepairRig(t)
	rig.receive(laneRepairDebt{checkRun: 91, delivery: "lost-12", rawSeq: 12})
	proofRepairProve(t, rig.pool, rig.epoch, 11, 12, rig.from)
	proofRepairWork(rig, 11, 12, 30, time.Now().UTC().Add(time.Hour))
	return rig
}

// proofRepairStageOneHold is a query tracer that stops stage 1's update (scanProvedRange, the
// statement that sets proved_after_raw) once it is armed. Before the statement is sent, it reports
// the backend's PID on reached and waits for send, so the test can hold the work row first. After
// the statement ends, it reports the statement's own error on ended and waits for resume, so the
// test can let the row go before the pass's deferred checked_at update runs.
type proofRepairStageOneHold struct {
	armed                atomic.Bool
	reached              chan uint32
	ended                chan error
	sent, resumed        chan struct{}
	sendOnce, resumeOnce sync.Once
}

// proofRepairStageOneStatement marks the context of the statement proofRepairStageOneHold stopped.
type proofRepairStageOneStatement struct{}

func newProofRepairStageOneHold() *proofRepairStageOneHold {
	return &proofRepairStageOneHold{reached: make(chan uint32, 1), ended: make(chan error, 1),
		sent: make(chan struct{}), resumed: make(chan struct{})}
}

func (h *proofRepairStageOneHold) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "set proved_after_raw=$2") || !h.armed.CompareAndSwap(true, false) {
		return ctx
	}
	h.reached <- conn.PgConn().PID()
	select {
	case <-h.sent:
	case <-ctx.Done():
	}
	return context.WithValue(ctx, proofRepairStageOneStatement{}, true)
}

func (h *proofRepairStageOneHold) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(proofRepairStageOneStatement{}) == nil {
		return
	}
	h.ended <- data.Err
	select {
	case <-h.resumed:
	case <-ctx.Done():
	}
}

func (h *proofRepairStageOneHold) send() { h.sendOnce.Do(func() { close(h.sent) }) }

func (h *proofRepairStageOneHold) resume() { h.resumeOnce.Do(func() { close(h.resumed) }) }

func (h *proofRepairStageOneHold) letGo() {
	h.send()
	h.resume()
}

// TestAWorkRangeIsProvedOnlyWhereTheUnionOfDeliveryProofsContainsIt pins R-7's containment (design
// r8 4.7): pendingLossRanges reads a work range as proved (lossCursor.proved,
// ci_loss_proved) when the union of the delivery proofs of its epoch contains every copy of it.
// The store holds delivery proofs 11..12 and 13..14 of epoch 701, and a measured tail row of copy 15
// that proves nothing (CIGapRetentionTail). Want: the work rows 11..14 (two adjacent proofs) and
// 12..13 (inside them) read proved. The work rows 11..15 (copy 15 unproved), 10..14 (copy 10 in no
// row) and 11..14 of epoch 702 (the proofs are of 701) do not.
// Red on PR-α: lossCursor has no proved field and pendingLossRanges reads no proof, so the test
// does not build.
// Mutants: a range is proved only inside one proof row (11..14 reads unproved; fails); every
// measured row counts as a proof, durable_proved or not (11..15 reads proved; fails).
func TestAWorkRangeIsProvedOnlyWhereTheUnionOfDeliveryProofsContainsIt(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	now := time.Now().UTC().Truncate(time.Microsecond)
	t0 := now.Add(-2 * time.Hour)
	proofRepairProve(t, pool, 701, 11, 12, t0)
	proofRepairProve(t, pool, 701, 13, 14, t0)
	laneRepairExec(t, pool, `insert into ci_event_gaps (stream_epoch,first_seq,last_seq,gap_from,gap_to,closed_at,counted_at,unmeasured,reason)
		values (701,15,15,$1,$2,$2,$2,false,$3)`, t0, now, CIGapRetentionTail)
	want := map[[3]int64]bool{
		{701, 11, 14}: true,
		{701, 12, 13}: true,
		{701, 11, 15}: false,
		{701, 10, 14}: false,
		{702, 11, 14}: false,
	}
	for key := range want {
		laneRepairExec(t, pool, `insert into ci_loss_recovery (stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
			values ($1,$2,$3,$3,$4,$5,'waiting')`, key[0], key[1], key[2], t0, now)
	}

	cursors := laneRepairCursors(t, pool)
	if len(cursors) != len(want) {
		t.Fatalf("the pending work rows are %+v, want the %d rows of the fixture", cursors, len(want))
	}
	for _, c := range cursors {
		proved, ok := want[[3]int64{c.epoch, c.first, c.last}]
		if !ok {
			t.Errorf("a pending work row %d..%d of epoch %d is not in the fixture", c.first, c.last, c.epoch)
			continue
		}
		if c.proved != proved {
			t.Errorf("the work row %d..%d of epoch %d reads proved=%t, want %t", c.first, c.last, c.epoch, c.proved, proved)
		}
	}
}

// TestAnUnprovedRangeWhoseGateFailsGetsNoStageOneRead pins R-7's control (design r8 4.7): only a
// proved range whose applied gate fails takes stage 1. The work row (copy epoch, 11, 12, retained
// through 30) has no delivery proof. The copy stream holds copies 15..30, the copy durable
// acknowledged every one (floor 30) with its declared configuration, and the copy position's
// last_applied_seq is 29, so the gate fails. A debt at raw 12. Want: the pass makes the row ready
// and sends no GitHub object read, and the debt stays unclaimed. Control: once a delivery proof of
// 11..12 is stored, the next pass reads the debt at 12 once, so the fixture's gate failure does
// lead a proved range to stage 1.
// Red on PR-α: the control's pass reads nothing (no stage 1).
// Mutant: stage 1 for every range whose gate fails, proved or not (the first pass reads the debt;
// fails).
func TestAnUnprovedRangeWhoseGateFailsGetsNoStageOneRead(t *testing.T) {
	t.Parallel()
	rig := newLaneRepairRig(t)
	rig.receive(laneRepairDebt{checkRun: 92, delivery: "unproved-12", rawSeq: 12})
	durable := proofRepairAckCopies(rig, 15, 30)
	proofRepairPosition(rig, 29, durable.Created)
	proofRepairWork(rig, 11, 12, 30, time.Now().UTC().Add(time.Hour))
	if cursors := laneRepairCursors(t, rig.pool); len(cursors) != 1 || cursors[0].proved {
		t.Fatalf("the pending work rows are %+v, want the one unproved row 11..12", cursors)
	}

	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the pass: %v", err)
	}
	if got := rig.reads.Load(); got != 0 {
		t.Errorf("the pass sent %d GitHub object reads for an unproved range whose gate fails, want none", got)
	}
	if got := laneRepairClaimed(t, rig.pool, "unproved-12"); got != 0 {
		t.Errorf("the pass claimed the debt at 12 of an unproved range through %d", got)
	}
	if r := rig.row(11, 12); r.phase != "ready" || r.after != (lossPosition{}) {
		t.Errorf("after the pass the work row 11..12 is %+v, want ready at the start: the pass judged its window and stopped at the gate", r)
	}

	proofRepairProve(t, rig.pool, rig.epoch, 11, 12, rig.from)
	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the pass once 11..12 is proved: %v", err)
	}
	if got := rig.reads.Load(); got != 1 {
		t.Errorf("control: once 11..12 is proved the pass sent %d GitHub object reads, want the one of the debt at 12, or the fixture proves nothing", got)
	}
	if got := laneRepairClaimed(t, rig.pool, "unproved-12"); got == 0 {
		t.Errorf("control: once 11..12 is proved the pass left the debt at 12 unclaimed")
	}
}

// A short applied position leaves the proved range open after its own receipt
// is read. Once the position reaches its watermark, the ordinary scan can
// finish the range. The older receipt needs its own work range in both cases.
func TestAProvedRangeWhoseCopyPositionIsShortReadsOnlyItsOwnReceiptsUntilTheGatePasses(t *testing.T) {
	t.Parallel()
	rig := newLaneRepairRig(t)
	rig.receive(laneRepairDebt{checkRun: 95, delivery: "early-5", rawSeq: 5},
		laneRepairDebt{checkRun: 92, delivery: "proved-12", rawSeq: 12})
	durable := proofRepairAckCopies(rig, 15, 30)
	if c := durable.Config; c.FilterSubject != cievidence.CopiesSubjects || len(c.FilterSubjects) != 0 ||
		c.DeliverPolicy != natsgo.DeliverAllPolicy || c.AckPolicy != natsgo.AckExplicitPolicy || c.MaxDeliver > 0 {
		t.Fatalf("the copy durable's configuration is %+v, want the declared one with no delivery limit, or the gate fails for another reason", c)
	}
	proofRepairPosition(rig, 29, durable.Created)
	proofRepairProve(t, rig.pool, rig.epoch, 11, 12, rig.from)
	proofRepairWork(rig, 11, 12, 30, time.Now().UTC().Add(-contracts.GitHubCIReceiptTTL-time.Hour))

	for pass := 1; pass <= 2; pass++ {
		if err := rig.pass(t.Context()); err != nil {
			t.Fatalf("stage-1 pass %d: %v", pass, err)
		}
		if reads, total := rig.reads.Load(), rig.requests.Load(); reads != 1 || total != 3 {
			t.Errorf("after stage-1 pass %d the repair sent %d GitHub object reads and %d total requests, want 1 and 3", pass, reads, total)
		}
		if got := laneRepairClaimed(t, rig.pool, "proved-12"); got == 0 {
			t.Errorf("after stage-1 pass %d the debt at 12 is unclaimed", pass)
		}
		if got := laneRepairClaimed(t, rig.pool, "early-5"); got != 0 {
			t.Errorf("after stage-1 pass %d the debt at 5, outside the proved range, is claimed through %d", pass, got)
		}
		if r := rig.row(11, 12); r.phase != "ready" || r.after != (lossPosition{}) {
			t.Errorf("after stage-1 pass %d the work row is %+v, want ready with after_* at the start: stage 1 never finishes a range or moves after_*", pass, r)
		}
	}

	proofRepairPosition(rig, 30, durable.Created)
	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the pass once the position reached 30: %v", err)
	}
	if got := rig.reads.Load(); got != 1 {
		t.Errorf("after the position reached 30, the repair sent %d object reads in all, want one", got)
	}
	if got := laneRepairClaimed(t, rig.pool, "early-5"); got != 0 {
		t.Errorf("the ordinary scan claimed the receipt at 5 through %d, outside its range", got)
	}
	if r := rig.row(11, 12); r.phase != "finished" {
		t.Errorf("the ordinary scan left the range at %+v, want finished", r)
	}

	proofRepairWork(rig, 5, 5, 5, time.Now().UTC().Add(time.Hour))
	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the pass with a work range for copy 5: %v", err)
	}
	if got := rig.reads.Load(); got != 2 || laneRepairClaimed(t, rig.pool, "early-5") == 0 {
		t.Errorf("after a work range covered copy 5, the repair sent %d object reads in all, want two and a claim at 5", got)
	}
}

func TestAProvedRangeCanReadAtThePositionWhereAnOrdinaryRangeWaits(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLaneRepairRig(t)
	rig.receive(laneRepairDebt{checkRun: 95, delivery: "early-5", rawSeq: 5},
		laneRepairDebt{checkRun: 92, delivery: "proved-12", rawSeq: 12})
	durable := proofRepairAckCopies(rig, 15, 30)
	proofRepairPosition(rig, 29, durable.Created)
	proofRepairWork(rig, 11, 12, 30, time.Now().UTC().Add(-contracts.GitHubCIReceiptTTL-time.Hour))

	if err := rig.pass(ctx); err != nil {
		t.Fatalf("the ordinary pass at the short position: %v", err)
	}
	if got := rig.requests.Load(); got != 0 {
		t.Fatalf("the ordinary pass at the short position sent %d GitHub requests, want none", got)
	}
	proofRepairProve(t, rig.pool, rig.epoch, 11, 12, rig.from)
	if err := rig.pass(ctx); err != nil {
		t.Fatalf("stage one at the same position: %v", err)
	}
	if reads, total := rig.reads.Load(), rig.requests.Load(); reads != 1 || total != 3 {
		t.Errorf("stage one at the same position sent %d object requests and %d total, want 1 and 3", reads, total)
	}
	if own, outside := laneRepairClaimed(t, rig.pool, "proved-12"), laneRepairClaimed(t, rig.pool, "early-5"); own == 0 || outside != 0 {
		t.Errorf("stage one claimed its receipt through %d and the receipt outside its range through %d", own, outside)
	}
}

func TestStageOneWaitsForTheSavedTailWithoutACopyReadAnswer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := proofRepairStageOneRig(t)
	durable := proofRepairAckCopies(rig, 15, 30)
	proofRepairPosition(rig, 29, durable.Created)
	subject := "$JS.API.STREAM.MSG.GET." + cievidence.CopiesStream
	const unavailable = "fixture.copy-read-unavailable"
	testnats.RespondOn(t, rig.client.Connection(), unavailable,
		`{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":403,"description":"permission denied"}}`)
	relay := testnats.StartUnansweredRelayOn(t, rig.client.Connection().ConnectedUrl(), subject)
	rig.step.Publisher.Bus = envoybustest.TestClient(t, relay.URL(),
		envoybustest.Answered(t, envoybustest.WithEnvironment(testnats.SeedOnly("")))...)
	relay.Misdirect(0, 1, unavailable)

	if err := rig.pass(ctx); err != nil {
		t.Fatalf("stage one with an unanswered copy read: %v", err)
	}
	attempts := relay.Sent()
	if attempts == 0 {
		t.Fatal("the stage-one copy read did not reach the broker control")
	}
	if got := rig.requests.Load(); got != 0 {
		t.Errorf("stage one sent %d GitHub requests before the position reached its saved tail, want none", got)
	}
	if n := rig.count(`select count(*) from ci_receipt_debts where delivery_guid='lost-12' and copy_wait_through=30`); n != 1 {
		t.Error("stage one did not save the receipt's copy wait at 30")
	}
	proofRepairPosition(rig, 30, durable.Created)
	if err := rig.pass(ctx); err != nil {
		t.Fatalf("the ordinary pass after reaching the saved tail: %v", err)
	}
	if reads, total := rig.reads.Load(), rig.requests.Load(); reads != 1 || total != 3 || relay.Sent() != attempts {
		t.Errorf("the ordinary pass sent %d object requests, %d total requests and %d more exact broker reads, want 1, 3 and 0",
			reads, total, relay.Sent()-attempts)
	}
}

// A delivery limit keeps an otherwise applied range on the proved scan. The
// proved scan can read the range's receipt but cannot finish the range.
func TestAProvedRangeWhoseCopyDurableHasADeliveryLimitReadsItsOwnReceiptsInStageOne(t *testing.T) {
	t.Parallel()
	rig := newLaneRepairRig(t)
	rig.receive(laneRepairDebt{checkRun: 95, delivery: "early-5", rawSeq: 5},
		laneRepairDebt{checkRun: 92, delivery: "proved-12", rawSeq: 12})
	durable := proofRepairAckCopies(rig, 15, 30)
	proofRepairPosition(rig, 30, durable.Created)
	proofRepairMaxDeliver(rig, 5)
	proofRepairProve(t, rig.pool, rig.epoch, 11, 12, rig.from)
	proofRepairWork(rig, 11, 12, 30, time.Now().UTC().Add(-contracts.GitHubCIReceiptTTL-time.Hour))

	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the pass under a delivery limit: %v", err)
	}
	if got := rig.reads.Load(); got != 1 {
		t.Errorf("under a delivery limit the pass sent %d GitHub object reads, want the one of the debt at 12", got)
	}
	if got := laneRepairClaimed(t, rig.pool, "proved-12"); got == 0 {
		t.Errorf("under a delivery limit the pass left the debt at 12 unclaimed")
	}
	if got := laneRepairClaimed(t, rig.pool, "early-5"); got != 0 {
		t.Errorf("under a delivery limit the pass claimed the debt at 5, outside the proved range, through %d", got)
	}
	if r := rig.row(11, 12); r.phase != "ready" || r.after != (lossPosition{}) {
		t.Errorf("under a delivery limit the pass left the work row at %+v, want ready with after_* at the start", r)
	}
	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the second pass under a delivery limit: %v", err)
	}
	if r := rig.row(11, 12); r.phase != "ready" {
		t.Errorf("the second pass under a delivery limit left the range at %+v, want ready", r)
	}

	proofRepairMaxDeliver(rig, -1)
	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the pass with the limit lifted: %v", err)
	}
	if r := rig.row(11, 12); r.phase != "finished" {
		t.Errorf("control: once the delivery limit lifted, the range was %+v, want finished", r)
	}
	if got := rig.reads.Load(); got != 1 || laneRepairClaimed(t, rig.pool, "early-5") != 0 {
		t.Errorf("after the delivery limit lifted, the repair sent %d object reads in all or claimed copy 5, want one read and no claim at 5", got)
	}
}

// TestDeclinedDebtsEarlyInAProvedRangeDoNotKeepStageOneFromALaterDebt pins POLL ruling D (review
// item D of design r8) for stage 1: the stage-1 position (proved_after_*) persists per range, so
// debts a pass declines early in a proved range do not keep a later debt from its read. The proved
// range 11..14 (retained through 20) fails its gate as in R-7a: the copy durable acknowledged copies
// 15..20 (floor 20), and the copy position is at 19. Debts at raw 11 and 12 have their deliveries'
// copies still retained at 21 and 22, above the floor, so the retained-copy check declines them. A
// debt at raw 13 is eligible. A pass has two reads. Want: the first pass reads nothing and stores
// proved_after_* after the debt at 12. The second pass reads the debt at 13 and, at the range's
// end, returns proved_after_* to the start: (0, 0) with no guid. after_* never move.
// Red on PR-α: no stage 1 and no proved_after_* columns.
// Mutants: stage 1 pages from c.first every pass (the second pass declines the same two debts and
// reads nothing; fails); stage 1 keeps its position in after_* (after_* move; fails).
func TestDeclinedDebtsEarlyInAProvedRangeDoNotKeepStageOneFromALaterDebt(t *testing.T) {
	t.Parallel()
	rig := newLaneRepairRig(t)
	rig.step.ReadsPerPass = 2
	rig.receive(laneRepairDebt{checkRun: 101, delivery: "held-11", rawSeq: 11},
		laneRepairDebt{checkRun: 102, delivery: "held-12", rawSeq: 12},
		laneRepairDebt{checkRun: 91, delivery: "lost-13", rawSeq: 13})
	durable := proofRepairAckCopies(rig, 15, 20)
	proofRepairPosition(rig, 19, durable.Created)
	rig.retainCopy("held-11", 21)
	rig.retainCopy("held-12", 22)
	proofRepairProve(t, rig.pool, rig.epoch, 11, 14, rig.from)
	proofRepairWork(rig, 11, 14, 20, time.Now().UTC().Add(time.Hour))

	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	if got := rig.reads.Load(); got != 0 {
		t.Errorf("the first pass sent %d GitHub object reads, want none: both of its reads went to debts whose copies are retained", got)
	}
	if p := proofRepairProvedAfter(rig, 11, 14); p.raw != 12 || p.guid != "held-12" {
		t.Errorf("after the first pass the stage-1 position is %+v, want it after the debt held-12 at copy 12", p)
	}
	if r := rig.row(11, 14); r.phase != "ready" || r.after != (lossPosition{}) {
		t.Errorf("after the first pass the work row is %+v, want ready with after_* at the start", r)
	}
	if got := laneRepairClaimed(t, rig.pool, "lost-13"); got != 0 {
		t.Errorf("the first pass claimed the debt of lost-13 through %d, want no claim", got)
	}

	if err := rig.pass(t.Context()); err != nil {
		t.Fatalf("the second pass: %v", err)
	}
	if got := rig.reads.Load(); got != 1 {
		t.Errorf("after two passes the repair sent %d GitHub object reads, want the one of lost-13", got)
	}
	if got := laneRepairClaimed(t, rig.pool, "lost-13"); got == 0 {
		t.Errorf("the second pass left the debt of lost-13 unclaimed")
	}
	if p := proofRepairProvedAfter(rig, 11, 14); p != (lossPosition{}) {
		t.Errorf("after the second pass reached the range's end the stage-1 position is %+v, want (0, 0, '')", p)
	}
	if r := rig.row(11, 14); r.phase != "ready" || r.after != (lossPosition{}) {
		t.Errorf("after the second pass the work row is %+v, want ready with after_* at the start", r)
	}
	for _, delivery := range []string{"held-11", "held-12"} {
		if got := laneRepairClaimed(t, rig.pool, delivery); got != 0 {
			t.Errorf("the debt of %s, whose copy the stream retains, is claimed through %d", delivery, got)
		}
	}
}

func TestAStageOneScanDoesNotAdvanceAfterANewerWriterTakesTheCopyLane(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		generation int64
		want       lossPosition
	}{
		{"same_generation", CILaneGeneration, lossPosition{raw: 11, receipt: 1, guid: "lost-11"}},
		{"newer_generation", CILaneGeneration + 1, lossPosition{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newLaneRepairRig(t)
			rig.step.ReadsPerPass = 1
			rig.receive(laneRepairDebt{checkRun: 91, delivery: "lost-11", rawSeq: 11},
				laneRepairDebt{checkRun: 92, delivery: "lost-12", rawSeq: 12})
			proofRepairStore(rig, 15, 20)
			proofRepairProve(t, rig.pool, rig.epoch, 11, 12, rig.from)
			proofRepairWork(rig, 11, 12, 20, time.Now().UTC().Add(time.Hour))

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			reached, resume := make(chan struct{}), make(chan struct{})
			var firstRead sync.Once
			holdRead := func() {
				firstRead.Do(func() {
					close(reached)
					select {
					case <-resume:
					case <-ctx.Done():
					}
				})
			}
			rig.onRead.Store(&holdRead)
			passDone := make(chan error, 1)
			go func() { passDone <- rig.pass(ctx) }()
			testwait.UntilBeforeAnswer(t, "the stage-one object read", "the repair pass", passDone, func() (struct{}, bool) {
				select {
				case <-reached:
					return struct{}{}, true
				default:
					return struct{}{}, false
				}
			})

			writer := CILaneWriter{Writer: CILaneIntake, Generation: tc.generation, HoldName: "stage-one-successor"}
			takeCtx, stopTake := context.WithTimeout(ctx, 5*time.Second)
			defer stopTake()
			if err := pgx.BeginFunc(takeCtx, rig.pool, func(tx pgx.Tx) error {
				if err := tx.QueryRow(takeCtx, `insert into duty_holds (name, holder, expires_at)
					values ($1, gen_random_uuid(), clock_timestamp() + interval '1 hour') returning holder`,
					writer.HoldName).Scan(&writer.Holder); err != nil {
					return err
				}
				prior, err := TakeCILane(takeCtx, tx, writer)
				if err != nil {
					return err
				}
				if prior != CILaneGeneration {
					return fmt.Errorf("successor found prior generation %d, want %d", prior, CILaneGeneration)
				}
				return nil
			}); err != nil {
				t.Fatalf("take the copy lane while the repair is reading the object: %v", err)
			}
			close(resume)
			if err := testwait.Receive(t, "the repair pass to answer", passDone); err != nil {
				t.Fatalf("the resumed repair pass: %v", err)
			}
			if got := proofRepairProvedAfter(rig, 11, 12); got != tc.want {
				t.Errorf("stage-one position after the successor took the lane is %+v, want %+v", got, tc.want)
			}
			var got CILaneWriter
			if err := rig.pool.QueryRow(ctx, `select writer, generation, holder, hold_name from ci_lane_writers where lane = $1`,
				bus.DispatchCICopiesPosition).Scan(&got.Writer, &got.Generation, &got.Holder, &got.HoldName); err != nil {
				t.Fatalf("read the successor's writer record: %v", err)
			}
			if got != writer {
				t.Errorf("lane writer after the repair resumed is %+v, want %+v", got, writer)
			}
		})
	}
}

// TestStageOneReadsAProvedReceiptOnlyWhenNoCopyOfItsDeliveryCanStillBeApplied
// checks that a retained redelivery or an incomplete scan blocks the request.
// A redelivery beyond the boundary cannot block a read at that boundary.
func TestStageOneReadsAProvedReceiptOnlyWhenNoCopyOfItsDeliveryCanStillBeApplied(t *testing.T) {
	t.Parallel()
	stageOne := func(t *testing.T, rig *laneRepairRig) int32 {
		t.Helper()
		if err := rig.pass(t.Context()); err != nil {
			t.Fatalf("the pass: %v", err)
		}
		if r := rig.row(11, 12); r.phase != "ready" || r.after != (lossPosition{}) {
			t.Errorf("after the pass the work row 11..12 is %+v, want ready with after_* at the start: stage 1 ran", r)
		}
		return rig.reads.Load()
	}

	t.Run("no other copy of the delivery is retained: read", func(t *testing.T) {
		t.Parallel()
		rig := proofRepairStageOneRig(t)
		proofRepairStore(rig, 15, 30)
		if got := stageOne(t, rig); got != 1 {
			t.Errorf("the pass sent %d GitHub object reads, want the one of the debt at 12", got)
		}
		if got := laneRepairClaimed(t, rig.pool, "lost-12"); got == 0 {
			t.Errorf("the pass left the debt at 12 unclaimed")
		}
	})

	t.Run("another copy of the delivery within the read's boundary: declined", func(t *testing.T) {
		t.Parallel()
		rig := proofRepairStageOneRig(t)
		rig.retainCopy("lost-12", 15)
		proofRepairStore(rig, 16, 30)
		if got := stageOne(t, rig); got != 0 {
			t.Errorf("the pass sent %d GitHub object reads for a debt whose delivery has a copy the intake can still apply, want none", got)
		}
		if got := rig.requests.Load(); got != 0 {
			t.Errorf("the retained delivery sent %d total GitHub requests, want none", got)
		}
		if got := laneRepairClaimed(t, rig.pool, "lost-12"); got != 0 {
			t.Errorf("the pass claimed the debt at 12, whose delivery has a retained copy, through %d", got)
		}
	})

	t.Run("as many copies of the subject as one read checks: read", func(t *testing.T) {
		t.Parallel()
		rig := proofRepairStageOneRig(t)
		proofRepairStore(rig, 15, 14+retainedCopyScan)
		if got := stageOne(t, rig); got != 1 {
			t.Errorf("control: with %d copies of the subject, none of the delivery, the pass sent %d GitHub object reads, want one, or the next case proves nothing",
				retainedCopyScan, got)
		}
	})

	t.Run("more copies of the subject than one read checks: declined", func(t *testing.T) {
		t.Parallel()
		rig := proofRepairStageOneRig(t)
		proofRepairStore(rig, 15, 15+retainedCopyScan)
		if got := stageOne(t, rig); got != 0 {
			t.Errorf("with %d copies of the subject the check could not finish, and the pass sent %d GitHub object reads, want none",
				retainedCopyScan+1, got)
		}
		if got := laneRepairClaimed(t, rig.pool, "lost-12"); got != 0 {
			t.Errorf("the pass claimed the debt at 12 behind an incomplete check through %d", got)
		}
	})

	t.Run("the other copy past the read's boundary: not retained", func(t *testing.T) {
		t.Parallel()
		rig := proofRepairStageOneRig(t)
		ctx := t.Context()
		page, err := rig.step.receiptPage(ctx, rig.epoch, 11, 12, lossPosition{}, 10)
		if err != nil || len(page) != 1 || page[0].delivery != "lost-12" {
			t.Fatalf("the receipt page of 11..12 is %+v (%v), want the debt at 12", page, err)
		}
		copies, err := rig.client.CIStreamInfo(ctx, cievidence.CopiesStream)
		if err != nil || copies.LastSeq != 14 {
			t.Fatalf("the copy stream is at %+v (%v), want its last sequence at 14", copies, err)
		}
		boundary := copies.LastSeq
		rig.retainCopy("lost-12", boundary+1)
		if retained, err := rig.step.provedCopyRetained(ctx, page[0].receiptDebt, boundary); err != nil || retained {
			t.Errorf("with the other copy past boundary %d, retained=%t, %v; want not retained", boundary, retained, err)
		}
		if retained, err := rig.step.provedCopyRetained(ctx, page[0].receiptDebt, boundary+1); err != nil || !retained {
			t.Errorf("control: with the boundary at the other copy, retained=%t, %v; want retained", retained, err)
		}
	})
}

// A delivery proof can narrow a repair to the proved range after the stream
// passes it. It does not pay for a GitHub request while main would still wait.
func TestAProvedRangeWaitsForTheCopyStreamToPassIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		watermark int64
		proofOnly bool
	}{
		{"end_of_range", 17, false},
		{"short_apply", 18, false},
		{"short_stream", 19, false},
		{"migrated_prefix", 18, false},
		{"proof_only", 18, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newLaneRepairRig(t)
			rig.receive(laneRepairDebt{checkRun: 96, delivery: "proved-16", rawSeq: 16})
			rerequested := cievidence.CopiesSubjectPrefix + "octo-org.octo-repo.check_run.rerequested"
			for _, copy := range []struct {
				seq     uint64
				subject string
			}{{15, laneRepairCopyTopic}, {16, rerequested}, {17, rerequested}, {18, laneRepairCopyTopic}} {
				if ack, err := rig.js.Publish(copy.subject, []byte("copy")); err != nil || ack.Sequence != copy.seq {
					t.Fatalf("store copy %d: %v, %v", copy.seq, ack, err)
				}
			}
			if err := rig.js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Subject: rerequested}); err != nil {
				t.Fatalf("remove copies 16 and 17: %v", err)
			}
			stream, err := rig.client.CIStreamInfo(t.Context(), cievidence.CopiesStream)
			if err != nil || stream.FirstSeq != 15 || stream.LastSeq != 18 {
				t.Fatalf("copy stream = %+v (%v), want first 15 and last 18", stream, err)
			}
			info, err := rig.js.StreamInfo(cievidence.CopiesStream)
			if err != nil || info.State.Msgs != 2 {
				t.Fatalf("copy stream = %+v (%v), want copies 15 and 18 alone", info, err)
			}
			proofRepairProve(t, rig.pool, rig.epoch, 16, 17, rig.from)
			proofRepairWork(rig, 16, 17, tc.watermark, time.Now().UTC().Add(time.Hour))
			if tc.name == "migrated_prefix" {
				rig.exec(`update ci_loss_recovery set request_retained_through=null
					where stream_epoch=$1 and first_seq=16 and last_seq=17`, rig.epoch)
			}
			if tc.proofOnly {
				rig.exec(`update ci_loss_recovery set request_retained_through=null, request_earliest_at=null
					where stream_epoch=$1 and first_seq=16 and last_seq=17`, rig.epoch)
			}
			cursors := laneRepairCursors(t, rig.pool)
			if len(cursors) != 1 || !cursors[0].proved {
				t.Fatalf("work ranges = %+v, want the proved range 16..17", cursors)
			}
			if err := rig.pass(t.Context()); err != nil {
				t.Fatalf("repair while copy 15 is retained: %v", err)
			}
			if got := rig.requests.Load(); got != 0 {
				t.Errorf("repair with copy 15 still retained sent %d GitHub requests, want 0", got)
			}
			t.Logf("while the stream retains copy 15: %d charged HTTP requests, %d total", rig.requests.Load(), rig.requests.Load())
			if got := laneRepairClaimed(t, rig.pool, "proved-16"); got != 0 {
				t.Errorf("repair with copy 15 still retained claimed the debt through %d, want no claim", got)
			}
			if row := rig.row(16, 17); row.phase != "ready" || row.coveredEpoch != rig.receipts || row.covered == nil {
				t.Errorf("proved range while copy 15 is retained = %+v, want recorded receipt coverage", row)
			}
			if tc.name == "migrated_prefix" && laneRepairCursors(t, rig.pool)[0].requestWatermark != 0 {
				t.Fatal("repair filled the request watermark while copy 15 was retained")
			}

			if err := rig.js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 18}); err != nil {
				t.Fatalf("remove copy 15: %v", err)
			}
			if tc.name == "end_of_range" {
				if err := rig.pass(t.Context()); err != nil {
					t.Fatalf("repair while the saved tail is retained: %v", err)
				}
				if requests := rig.requests.Load(); requests != 0 {
					t.Fatalf("ordinary repair before its committed copy position reached the tail sent %d GitHub requests, want none", requests)
				}
				durable, err := rig.client.CIConsumerInfoOn(t.Context(), cievidence.CopiesStream, bus.DispatchCIDurable)
				if err != nil || !durable.Exists {
					t.Fatalf("read copy durable after the wait: %+v, %v", durable, err)
				}
				proofRepairPosition(rig, 18, durable.Created)
			}
			if tc.watermark == 19 {
				if err := rig.pass(t.Context()); err != nil {
					t.Fatalf("repair while the stream is short of the watermark: %v", err)
				}
				if got := rig.requests.Load(); got != 0 {
					t.Errorf("repair with last copy 18 and watermark 19 sent %d GitHub requests, want 0", got)
				}
				if got := laneRepairClaimed(t, rig.pool, "proved-16"); got != 0 {
					t.Errorf("repair before the watermark claimed the debt through %d, want no claim", got)
				}
				if ack, err := rig.js.Publish(laneRepairCopyTopic, []byte("copy")); err != nil || ack.Sequence != 19 {
					t.Fatalf("store copy 19: %v, %v", ack, err)
				}
			}
			if tc.proofOnly {
				durable, err := rig.client.CIConsumerInfoOn(t.Context(), cievidence.CopiesStream, bus.DispatchCIDurable)
				if err != nil {
					t.Fatal(err)
				}
				proofRepairPosition(rig, 18, durable.Created)
				if err := rig.pass(t.Context()); err != nil {
					t.Fatalf("repair after the stream passed a proof-only range: %v", err)
				}
				if got := rig.requests.Load(); got != 0 {
					t.Fatalf("proof-only range sent %d GitHub requests after the stream passed it, want 0", got)
				}
				t.Logf("after the stream passed a proof-only range: %d charged HTTP requests, %d total", rig.requests.Load(), rig.requests.Load())
				if got := laneRepairClaimed(t, rig.pool, "proved-16"); got != 0 {
					t.Fatalf("proof-only range claimed the receipt through %d, want no claim", got)
				}
				rig.exec(`insert into ci_event_gaps (stream_epoch,first_seq,last_seq,gap_from,gap_to,operator_purge,unmeasured)
					values ($1,16,17,$2,$3,true,false)`, rig.epoch, rig.from, time.Now().UTC())
			}
			if err := rig.pass(t.Context()); err != nil {
				t.Fatalf("repair after the stream passed the range: %v", err)
			}
			if got := rig.reads.Load(); got != 1 || laneRepairClaimed(t, rig.pool, "proved-16") == 0 {
				t.Errorf("repair after the stream passed the range sent %d object reads, want one read and a claim", got)
			}
			if got := rig.requests.Load(); got != 3 {
				t.Errorf("authorized repair sent %d physical requests with cold credentials, want three", got)
			}
			if tc.name == "migrated_prefix" && laneRepairCursors(t, rig.pool)[0].requestWatermark != 18 {
				t.Fatal("repair did not save the live watermark of the passed range")
			}
			t.Logf("authorized range after the stream passed: %d object GET, %d total HTTP requests including cold credentials",
				rig.reads.Load(), rig.requests.Load())
		})
	}
}

func TestAPurgeNeedsItsOwnUnbrokenReceiptWindow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                   string
		trim, resume, requestOnly, shortLedger bool
		requests, get                          int32
	}{
		{"trimmed", true, false, false, false, 0, 0},
		{"intact", false, false, false, false, 3, 1},
		{"resumed", true, true, false, false, 4, 2},
		{"request_only", true, false, true, false, 3, 1},
		{"short_proof_ledger", false, false, false, true, 3, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newLaneRepairRig(t)
			trailingDebt := laneRepairDebt{checkRun: 97, delivery: "kept-18", rawSeq: 18}
			if tc.resume {
				trailingDebt = laneRepairDebt{checkRun: 97, delivery: "lost-17", rawSeq: 17}
			}
			rig.receive(laneRepairDebt{checkRun: 96, delivery: "lost-16", rawSeq: 16}, trailingDebt)
			if tc.shortLedger {
				state, err := rig.client.CIStreamInfo(ctx, cievidence.ReceiptsStream)
				if err != nil || state.FirstSeq != 1 {
					t.Fatalf("receipt stream before the request: %+v, %v; want intact retention", state, err)
				}
				rig.exec(`update ci_event_positions set ledger_from=$3 where durable=$1 and worker=0 and stream_epoch=$2`,
					cievidence.ReceiptsDurable, rig.receipts, int64(state.FirstSeq))
			}
			bound := rig.from
			if tc.requestOnly {
				state, err := rig.client.CIStreamInfo(ctx, cievidence.ReceiptsStream)
				if err != nil {
					t.Fatal(err)
				}
				bound = state.Now.Truncate(time.Microsecond)
			}
			gone := cievidence.CopiesSubjectPrefix + "octo-org.octo-repo.check_run.rerequested"
			for index, subject := range []string{laneRepairCopyTopic, gone, gone, laneRepairCopyTopic} {
				want := uint64(15 + index)
				if ack, err := rig.js.Publish(subject, []byte("copy")); err != nil || ack.Sequence != want {
					t.Fatalf("store copy %d: %v, %v", want, ack, err)
				}
			}
			rig.exec(`insert into ci_event_gaps (stream_epoch,first_seq,last_seq,gap_from,gap_to,closed_at,operator_purge,unmeasured)
				values ($1,16,17,$2,now(),now(),true,false)`, rig.epoch, bound)
			if err := rig.js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Subject: gone}); err != nil {
				t.Fatal(err)
			}
			if state, err := rig.client.CIStreamInfo(ctx, cievidence.CopiesStream); err != nil || state.FirstSeq != 15 || state.LastSeq != 18 {
				t.Fatalf("copy stream after interior loss: %+v, %v; want it to span 15..18", state, err)
			}
			proofRepairProve(t, rig.pool, rig.epoch, 16, 17, bound)
			now := time.Now().UTC()
			if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
				_, err := CaptureCILossRange(ctx, tx, CILossObservation{
					Epoch: rig.epoch, First: 16, Last: 17, RetainedThrough: 17, Earliest: bound, Observed: now, Now: now,
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			trimReceipts := func() bus.NotificationStreamState {
				t.Helper()
				if err := rig.js.PurgeStream(cievidence.ReceiptsStream, &natsgo.StreamPurgeRequest{Sequence: 2}); err != nil {
					t.Fatal(err)
				}
				state, err := rig.client.CIStreamInfo(ctx, cievidence.ReceiptsStream)
				if err != nil || state.FirstSeq != 2 || state.FirstTime.IsZero() {
					t.Fatalf("trimmed receipts: %+v, %v; want retained receipt 2", state, err)
				}
				return state
			}
			if tc.requestOnly {
				state := trimReceipts()
				if state.FirstTime.After(bound) || !state.FirstTime.After(bound.Add(-11*time.Minute)) {
					t.Fatalf("first receipt time %s must reach purge bound %s and miss the proof lead", state.FirstTime, bound)
				}
			}
			if err := rig.pass(ctx); err != nil {
				t.Fatal(err)
			}
			before := rig.row(16, 17)
			switch {
			case tc.requestOnly:
				if before.phase != "unknown" || before.reason != CIReceiptWindowIncomplete || rig.requests.Load() != 0 {
					t.Fatalf("before purge authorization: range %+v and %d requests; want incomplete proof and zero requests", before, rig.requests.Load())
				}
			case tc.shortLedger:
				if before.phase != "waiting" || before.covered != nil || rig.requests.Load() != 0 {
					t.Fatalf("before purge authorization: range %+v and %d requests; want proof waiting and zero requests", before, rig.requests.Load())
				}
			default:
				if before.phase != "ready" || before.covered == nil || before.coveredEpoch != rig.receipts || rig.requests.Load() != 0 {
					t.Fatalf("while copy 15 is retained: range %+v, %d HTTP requests; want receipt coverage and zero requests", before, rig.requests.Load())
				}
			}
			removeCopy15 := func() {
				t.Helper()
				if err := rig.js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 18}); err != nil {
					t.Fatal(err)
				}
			}
			delivery := "lost-16"
			if tc.resume {
				removeCopy15()
				rig.step.ReadsPerPass = 1
				if err := rig.pass(ctx); err != nil {
					t.Fatal(err)
				}
				delivery = trailingDebt.delivery
				if rig.requests.Load() != 3 || rig.reads.Load() != 1 ||
					laneRepairClaimed(t, rig.pool, "lost-16") == 0 || laneRepairClaimed(t, rig.pool, delivery) != 0 {
					t.Fatalf("before trimming an authorized window: %d requests and %d object reads; want three requests and only copy 16 claimed",
						rig.requests.Load(), rig.reads.Load())
				}
			}
			if tc.trim && !tc.requestOnly {
				state := trimReceipts()
				if !state.FirstTime.After(bound) || state.FirstTime.After(*before.covered) {
					t.Fatalf("trimmed receipts: %+v, want first receipt 2 between purge bound %s and prior coverage %s",
						state, bound, before.covered)
				}
			}
			if !tc.resume {
				removeCopy15()
			}
			if err := rig.pass(ctx); err != nil {
				t.Fatal(err)
			}
			if got := rig.requests.Load(); got != tc.requests {
				t.Errorf("repair after the stream passed the %s purge sent %d total HTTP requests, want %d", tc.name, got, tc.requests)
			}
			if got, claim := rig.reads.Load(), laneRepairClaimed(t, rig.pool, delivery); got != tc.get || (claim != 0) != (tc.get != 0) {
				t.Errorf("repair sent %d object reads and claimed through %d; want %d reads and a claim only on a read", got, claim, tc.get)
			}
			after := rig.row(16, 17)
			switch {
			case tc.requestOnly, tc.shortLedger:
				if after.phase != before.phase || after.covered != nil {
					t.Errorf("request with incomplete evidence changed its proof coverage: before %+v, after %+v", before, after)
				}
			default:
				if after.phase != "ready" || after.covered == nil ||
					after.covered.Before(*before.covered) || after.coveredEpoch != rig.receipts {
					t.Errorf("receipt coverage after the stream passed the purge = %+v; want the earlier coverage retained", after)
				}
			}
			var phase string
			var covered *time.Time
			var epoch int64
			if err := rig.pool.QueryRow(ctx, `select request_phase, request_receipt_covered_at, request_receipt_covered_epoch
				from ci_loss_recovery where stream_epoch=$1 and first_seq=16 and last_seq=17`, rig.epoch).
				Scan(&phase, &covered, &epoch); err != nil {
				t.Fatal(err)
			}
			if tc.requests == 0 {
				if phase != "unknown" || covered != nil || epoch != 0 {
					t.Errorf("trimmed request window saved phase %q, cutoff %v, epoch %d; want terminal incompleteness without a cutoff", phase, covered, epoch)
				}
			} else if phase != "ready" || covered == nil || epoch != rig.receipts {
				t.Errorf("authorized request saved phase %q, cutoff %v, epoch %d; want a checked cutoff in epoch %d", phase, covered, epoch, rig.receipts)
			}
			t.Logf("%s purge: %d charged, %d total including credentials", tc.name, rig.requests.Load(), rig.requests.Load())
		})
	}
}

// TestAStageOneUpdateBehindAHeldRangeFailsAtTheRoleDefaultAndChangesNothing pins stage 1's lock
// wait: under storetest's 200 ms role default, another connection holds the proved work row 11..14
// for update past it while the pass's stage-1 update (scanProvedRange) waits for it. The update
// fails with 57014, the pass answers that error, and proved_after_* do not change. Once the holder
// lets go, the next pass advances proved_after_*. The range fails its gate as in R-7a. A pass has
// one read, and the debts at raw 11 and 12 are declined, since their copies are retained above the
// floor, so each pass moves the stage-1 position by one debt and reads nothing. The hold is taken
// only when the pass reaches the stage-1 update: the window judgment's cover update
// (dedicatedReceiptsReady) writes the same row earlier in every pass, and a hold taken before it
// would fail the pass there. A query tracer stops the stage-1 statement before it is sent until the
// row is held, records the statement's own error when it ends, and keeps the pass there until the
// row is let go. So the deferred checked_at update runs unheld, and the pass's error is stage 1's.
// Red on PR-α: no stage 1, so the pass never reaches a stage-1 update (the pass answers before the
// tracer is reached; fails).
// Mutants: stage 1 logs its update's error and goes on (the pass answers nil; fails); stage 1's
// update through store.ExecLockWait, which lifts the default for the wait (no plain stage-1
// statement ends at 57014; fails).
//
//nolint:paralleltest // it runs the stage-1 update under the 200 ms role default storetest.SetRoleDefault sets, a wall-clock bound parallel tests' load could push past.
func TestAStageOneUpdateBehindAHeldRangeFailsAtTheRoleDefaultAndChangesNothing(t *testing.T) {
	rig := newLaneRepairRig(t)
	ctx := t.Context()
	rig.step.ReadsPerPass = 1
	rig.receive(laneRepairDebt{checkRun: 101, delivery: "held-11", rawSeq: 11},
		laneRepairDebt{checkRun: 102, delivery: "held-12", rawSeq: 12},
		laneRepairDebt{checkRun: 91, delivery: "lost-13", rawSeq: 13})
	durable := proofRepairAckCopies(rig, 15, 20)
	proofRepairPosition(rig, 19, durable.Created)
	rig.retainCopy("held-11", 21)
	rig.retainCopy("held-12", 22)
	proofRepairProve(t, rig.pool, rig.epoch, 11, 14, rig.from)
	id := proofRepairWork(rig, 11, 14, 20, time.Now().UTC().Add(time.Hour))

	storetest.SetRoleDefault(t, &store.Store{Pool: rig.pool}, storetest.LockWaitRoleDefault)
	hold := newProofRepairStageOneHold()
	traced := storetest.Traced(t, rig.pool, hold, nil)
	t.Cleanup(hold.letGo)
	if d := storetest.StatementTimeoutIn(t, traced, "on the pass's connections"); d != storetest.LockWaitRoleDefault {
		t.Fatalf("the pass's connections start at statement_timeout %s, want the role's default %s, or this test reads nothing", d, storetest.LockWaitRoleDefault)
	}
	rig.step.Pool = traced

	if err := rig.pass(ctx); err != nil {
		t.Fatalf("the first pass, which warms the pass's connections: %v", err)
	}
	if p := proofRepairProvedAfter(rig, 11, 14); p.raw != 11 || p.guid != "held-11" {
		t.Fatalf("after the first pass the stage-1 position is %+v, want it after the debt held-11 at copy 11", p)
	}

	hold.armed.Store(true)
	passDone := make(chan error, 1)
	go func() { passDone <- rig.pass(ctx) }()
	pid := testwait.UntilBeforeAnswer(t, "stage 1's update to start", "the second pass", passDone, func() (uint32, bool) {
		select {
		case pid := <-hold.reached:
			return pid, true
		default:
			return 0, false
		}
	})
	holder, err := rig.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select id from ci_loss_recovery where id = $1 for update`, id); err != nil {
		t.Fatalf("hold the work row 11..14: %v", err)
	}
	hold.send()
	if err := testwait.Receive(t, "stage 1's update to end", hold.ended); !laneRepairTimedOut(err) {
		t.Fatalf("stage 1's update (backend %d) behind the held range ended with %v, want the statement_timeout cancel 57014", pid, err)
	}
	if p := proofRepairProvedAfter(rig, 11, 14); p.raw != 11 || p.guid != "held-11" {
		t.Errorf("the failed stage-1 update moved the stage-1 position to %+v, want it still after held-11", p)
	}
	if r := rig.row(11, 14); r.phase != "ready" || r.after != (lossPosition{}) {
		t.Errorf("the failed stage-1 update left the work row at %+v, want ready with after_* at the start", r)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	hold.resume()
	if err := testwait.Receive(t, "the second pass to answer", passDone); !laneRepairTimedOut(err) {
		t.Errorf("the second pass answered %v, want stage 1's statement_timeout cancel 57014", err)
	}

	if err := rig.pass(ctx); err != nil {
		t.Fatalf("the pass once the holder let go: %v", err)
	}
	if p := proofRepairProvedAfter(rig, 11, 14); p.raw != 12 || p.guid != "held-12" {
		t.Errorf("once the holder let go the stage-1 position is %+v, want it after the debt held-12 at copy 12", p)
	}
	if got := rig.reads.Load(); got != 0 {
		t.Errorf("the repair sent %d GitHub object reads, want none: every read went to a debt whose copy is retained", got)
	}
}

// A quiet, unproved tail cannot start paging while its request watermark
// is short. An older range through its own end can page and save the copy
// wait. That receipt becomes readable when the broker passes the saved tail.
func TestAnUnprovedTailWhoseCopiesAnotherReaderHoldsWaitsAtTheAppliedGate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		retained int64
		pages    bool
	}{
		{"retained through the stream's last sequence 30", 30, false},
		{"control: retained through its own end 12, as the parent wrote it", 12, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newLaneRepairRig(t)
			ctx := t.Context()
			rig.receive(laneRepairDebt{checkRun: 95, delivery: "early-5", rawSeq: 5},
				laneRepairDebt{checkRun: 92, delivery: "tail-12", rawSeq: 12})
			proofRepairStore(rig, 15, 30)
			held := 0
			testwait.Until(t, "another reader to hold every copy unacknowledged", func() (int, bool) {
				batch, err := rig.client.FetchCIFrom(ctx, cievidence.CopiesStream, bus.DispatchCIDurable, 16-held, time.Second)
				if err != nil {
					t.Fatalf("fetch the copies: %v", err)
				}
				held += len(batch)
				return held, held == 16
			})
			if state, err := rig.client.CIConsumerInfoOn(ctx, cievidence.CopiesStream, bus.DispatchCIDurable); err != nil ||
				state.AckFloorStreamSeq >= 30 || state.NumAckPending != 16 {
				t.Fatalf("the copy durable reads %+v (%v), want 16 copies unacknowledged and its floor below 30", state, err)
			}
			proofRepairWork(rig, 11, 12, tc.retained, time.Now().UTC().Add(-contracts.GitHubCIReceiptTTL-time.Hour))
			if err := rig.pass(ctx); err != nil {
				t.Fatalf("the pass: %v", err)
			}
			if requests := rig.requests.Load(); requests != 0 || laneRepairClaimed(t, rig.pool, "early-5") != 0 ||
				laneRepairClaimed(t, rig.pool, "tail-12") != 0 {
				t.Fatalf("the held tail sent %d GitHub requests or claimed a receipt, want none", requests)
			}
			saved := rig.count(`select count(*) from ci_receipt_debts
				where stream_epoch=$1 and delivery_guid='tail-12' and copy_wait_through=30`, rig.epoch) == 1
			if saved != tc.pages {
				t.Errorf("a receipt in the unproved tail saved its copy wait=%t, want %t", saved, tc.pages)
			}
			if !tc.pages {
				if r := rig.row(11, 12); r.phase != "ready" || r.after != (lossPosition{}) {
					t.Errorf("the tail's work row is %+v after the pass, want it ready at the start: the gate stopped it", r)
				}
				return
			}
			if err := rig.js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 31}); err != nil {
				t.Fatalf("clear the saved tail: %v", err)
			}
			if err := rig.pass(ctx); err != nil {
				t.Fatalf("the pass once the broker passed the saved tail: %v", err)
			}
			if reads, requests := rig.reads.Load(), rig.requests.Load(); reads != 1 || requests != 3 ||
				laneRepairClaimed(t, rig.pool, "tail-12") == 0 || laneRepairClaimed(t, rig.pool, "early-5") != 0 {
				t.Errorf("the pass sent %d object reads and %d total requests, want one read and two credential calls for copy 12 and no claim at copy 5", reads, requests)
			}
		})
	}
}

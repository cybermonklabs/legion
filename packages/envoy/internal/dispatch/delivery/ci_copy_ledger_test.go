package delivery

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// startFast runs the copy, receipt and repair lanes as StartDedicatedCIIntake does, on the rig's
// tuning, whose short waits let a copy come round five times in well under a second.
func (c *copyRepairRig) startFast() func() {
	c.t.Helper()
	ctx, cancel := context.WithCancel(c.t.Context())
	connect := func(name string) (*bus.Client, error) { return bus.Connect([]string{c.url}, bus.WithName(name)) }
	stop, err := startDedicatedCIIntake(ctx, connect, c.pool, storetest.RawLeases(c.t, c.pool), nil, CIWindow{},
		func() *ciIntakeTuning { return c.tuning })
	if err != nil {
		cancel()
		c.t.Fatal(err)
	}
	shutdown := func() { cancel(); stop() }
	c.t.Cleanup(shutdown)
	return shutdown
}

// failCommitOf makes the commit of every transaction that claims delivery's apply fail, as a
// serialization failure at commit does: the apply itself succeeds, so the intake parks nothing,
// not even when the copy comes alone after its fifth delivery, and hands the copy back each time.
func (c *copyRepairRig) failCommitOf(delivery string) {
	c.t.Helper()
	for _, statement := range []string{
		`create or replace function ledger_test_refuse_commit() returns trigger language plpgsql as $$
		begin raise exception 'the commit of % is refused', new.delivery_id using errcode = '40001'; end $$`,
		fmt.Sprintf(`create constraint trigger ledger_test_refuse_commit after insert on applied_deliveries
			deferrable initially deferred for each row when (new.delivery_id = '%s')
			execute function ledger_test_refuse_commit()`, delivery),
	} {
		if _, err := c.pool.Exec(c.t.Context(), statement); err != nil {
			c.t.Fatalf("make the commit of %s fail: %v", delivery, err)
		}
	}
}

func (c *copyRepairRig) awaitApplied(delivery string) {
	c.t.Helper()
	testwait.Until(c.t, fmt.Sprintf("the apply of %s to commit", delivery), func() (string, bool) {
		var applied bool
		err := c.pool.QueryRow(c.t.Context(), `select exists (select 1 from applied_deliveries where delivery_id = $1)`,
			delivery).Scan(&applied)
		return fmt.Sprintf("applied %t (%v)", applied, err), err == nil && applied
	})
}

func (c *copyRepairRig) copyConsumer() *natsgo.ConsumerInfo {
	c.t.Helper()
	info, err := c.js.ConsumerInfo(cievidence.CopiesStream, bus.DispatchCIDurable)
	if err != nil {
		c.t.Fatal(err)
	}
	return info
}

// awaitRedelivered waits until the copy durable has delivered seq again at least times times.
func (c *copyRepairRig) awaitRedelivered(seq uint64, times int) {
	c.t.Helper()
	testwait.Until(c.t, fmt.Sprintf("copy %d to come round %d times", seq, times), func() (string, bool) {
		info := c.copyConsumer()
		return fmt.Sprintf("ack floor %d, %d redelivered", info.AckFloor.Stream, info.NumRedelivered),
			info.AckFloor.Stream < seq && info.NumRedelivered > 0 && c.failedCommits() >= times
	})
}

func (c *copyRepairRig) failedCommits() int {
	return strings.Count(c.logs.String(), "the commit of")
}

func (c *copyRepairRig) setCopyMaxAge(age time.Duration) {
	c.t.Helper()
	info, err := c.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		c.t.Fatal(err)
	}
	config := info.Config
	config.MaxAge, config.Duplicates = age, min(age, time.Minute)
	if _, err := c.js.UpdateStream(&config); err != nil {
		c.t.Fatalf("set the copy stream's age limit to %s: %v", age, err)
	}
}

func (c *copyRepairRig) setCopyMaxDeliver(limit int) {
	c.t.Helper()
	config := c.copyConsumer().Config
	config.MaxDeliver = limit
	if _, err := c.js.UpdateConsumer(cievidence.CopiesStream, &config); err != nil {
		c.t.Fatalf("set the copy durable's delivery limit to %d: %v", limit, err)
	}
}

// lostLogged reports whether the intake logged the lost-messages alert line for exactly first..last.
func (c *copyRepairRig) lostLogged(first, last uint64) bool {
	scanner := bufio.NewScanner(strings.NewReader(c.logs.String()))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		var line struct {
			Msg   string `json:"msg"`
			First uint64 `json:"first_seq"`
			Last  uint64 `json:"last_seq"`
		}
		if json.Unmarshal(scanner.Bytes(), &line) == nil && line.Msg == ciGapsLost && line.First == first && line.Last == last {
			return true
		}
	}
	return false
}

// repairReadWait bounds requireOneReadOf's wait for the repair's first read. A run that reads
// nothing then fails with its loss ranges, inside delivery_test's 60 s Bazel timeout, of which
// the TestMain's template can take 25 s; a run that reads does so within 2 s.
const repairReadWait = 15 * time.Second

// requireOneReadOf runs the repair until it reads, then runs it three times more, and requires one
// read in all, of object's check run, and the head whole again once the answer is applied.
func (c *copyRepairRig) requireOneReadOf(object int64, lost uint64) {
	c.t.Helper()
	if !testwait.Holds(repairReadWait, testwait.Poll, func() bool {
		c.clock.set(time.Now().UTC())
		c.step.Run(c.t.Context(), time.Now().Add(5*time.Second))
		return len(c.paths()) > 0
	}) {
		c.t.Fatalf("the repair read nothing for copy %d, fetched and never applied: loss ranges %s\n%s\n%s",
			lost, c.lossRanges(), c.logs.String(), c.stepLogs.String())
	}
	for range 3 {
		c.clock.set(time.Now().UTC())
		c.step.Run(c.t.Context(), time.Now().Add(5*time.Second))
	}
	if got := c.paths(); !slices.Equal(got, []string{runRead(object)}) {
		c.t.Fatalf("the repair read %v, want one %s", got, runRead(object))
	}
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool { return !hasReceiptGap(c.head(c.sha), "") }) {
		c.t.Fatalf("after the repair's answer the head still reads %+v", c.head(c.sha))
	}
	if want := fmt.Sprintf("%d..%d proved=true", lost, lost); !strings.Contains(c.lossRanges(), want) {
		c.t.Fatalf("loss ranges %s, want %s", c.lossRanges(), want)
	}
	if !c.lostLogged(lost, lost) {
		c.t.Fatalf("no %q line names copy %d\n%s", ciGapsLost, lost, c.logs.String())
	}
}

// TestTheRepairReadsAnOlderCopyLeftUnappliedAfterANewerCopyOfItsObjectCommitted pins INFRA-3663's
// red-team case (a): two copies of one check run, the older one's commit failing every time. Once
// both have come round five times each comes alone; the newer one commits, so the position's
// greatest applied sequence passes the older one, which still waits in the durable. Then the older
// copy leaves the stream, as its age limit removes it, and the durable passes it: its deliveries
// show no jump, and no copy after it is lost. The lane proves it lost from its fetch record, which
// the newer copy's commit did not clear, and the repair reads the check run once. Until the older
// copy leaves, no loss is recorded. Mutants: no fetch record (the repair reads nothing; fails); a
// record judged lost while the durable still holds its copy (a loss range before the copy leaves;
// fails).
func TestTheRepairReadsAnOlderCopyLeftUnappliedAfterANewerCopyOfItsObjectCommitted(t *testing.T) {
	t.Parallel()
	c := newCopyRepairRig(t, 125)
	const object = 75001
	c.failCommitOf("the-older-copy")
	olderReceipt, older := c.copy("the-older-copy", object)
	newerReceipt, newer := c.copy("the-newer-copy", object)
	c.publishReceipt(olderReceipt)
	receiptSeq := c.publishReceipt(newerReceipt)
	c.set(runRead(object), http.StatusOK, c.seed(object).json())
	stop := c.startFast()
	defer stop()
	c.awaitApplied("the-newer-copy")
	c.awaitFloor(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, receiptSeq)
	c.awaitRedelivered(older, 7)
	if ranges := c.lossRanges(); ranges != "[]" {
		t.Fatalf("loss ranges %s while the durable still holds copy %d, want none", ranges, older)
	}
	c.remove(older)
	c.awaitFloor(cievidence.CopiesStream, bus.DispatchCIDurable, newer)
	c.requireOneReadOf(object, older)
}

// TestTheRepairReadsACopyADeliveryLimitPassedWhileTheStreamStillHoldsIt pins #13897's reviewer
// finding U2, case (b): a copy whose commit keeps failing waits in the durable while a later copy
// commits. A delivery limit is set on the durable and removed again: the copy exhausts it, so the
// durable drops it from its pending set, and after the limit is gone the durable is the same
// consumer, never to deliver the copy again, though the stream still holds it. The durable reports
// its acknowledgement floor past the dropped copy only at its next acknowledgement (nats-server
// moves the stored floor only on an acknowledgement), so a third copy follows; its consumer
// sequence follows the dropped copy's last delivery, so the durable's deliveries show no jump. The
// lane proves the copy lost from its fetch record, and the repair reads its check run once.
// Mutant: no fetch record (the repair reads nothing; fails).
func TestTheRepairReadsACopyADeliveryLimitPassedWhileTheStreamStillHoldsIt(t *testing.T) {
	t.Parallel()
	c := newCopyRepairRig(t, 126)
	const object, later, last = 76001, 76002, 76003
	c.failCommitOf("the-copy-past-the-limit")
	receipt, held := c.copy("the-copy-past-the-limit", object)
	c.copy("the-later-copy", later)
	receiptSeq := c.publishReceipt(receipt)
	c.set(runRead(object), http.StatusOK, c.seed(object).json())
	stop := c.startFast()
	defer stop()
	c.awaitApplied("the-later-copy")
	c.awaitFloor(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, receiptSeq)
	c.awaitRedelivered(held, 7)
	c.setCopyMaxDeliver(2)
	testwait.Until(t, fmt.Sprintf("the copy durable to drop copy %d at its delivery limit", held), func() (string, bool) {
		info := c.copyConsumer()
		return fmt.Sprintf("%d awaiting acknowledgement, ack floor %d", info.NumAckPending, info.AckFloor.Stream),
			info.NumAckPending == 0
	})
	c.setCopyMaxDeliver(-1)
	_, after := c.copy("the-copy-after-the-limit", last)
	c.awaitFloor(cievidence.CopiesStream, bus.DispatchCIDurable, after)
	if _, err := c.js.GetMsg(cievidence.CopiesStream, held); err != nil {
		t.Fatalf("the copy stream no longer holds copy %d: %v", held, err)
	}
	if info := c.copyConsumer(); info.Config.MaxDeliver != -1 {
		t.Fatalf("the copy durable keeps a delivery limit of %d, want none", info.Config.MaxDeliver)
	}
	c.requireOneReadOf(object, held)
}

// TestTheRepairReadsACopyFetchedAndNeverAppliedThatExpires pins the plain case: the lane fetches a
// copy whose commit fails each time, and the copy reaches the stream's age limit before any apply
// of it commits. No copy follows it, so the durable's acknowledgement floor stops at the lost copy
// itself. The lane proves it lost from its fetch record, and the repair reads its check run once.
// Mutants: no fetch record (the repair reads nothing; fails); the floor read as passing only the
// sequences below it (the copy at the floor is never judged, and the repair reads nothing; fails).
func TestTheRepairReadsACopyFetchedAndNeverAppliedThatExpires(t *testing.T) {
	t.Parallel()
	c := newCopyRepairRig(t, 127)
	const object = 77001
	c.failCommitOf("the-copy-that-expires")
	receipt, lost := c.copy("the-copy-that-expires", object)
	receiptSeq := c.publishReceipt(receipt)
	c.set(runRead(object), http.StatusOK, c.seed(object).json())
	stop := c.startFast()
	defer stop()
	c.awaitFloor(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, receiptSeq)
	c.awaitRedelivered(lost, 3)
	c.setCopyMaxAge(time.Second)
	testwait.Until(t, fmt.Sprintf("copy %d to leave the stream", lost), func() (string, bool) {
		info, err := c.js.StreamInfo(cievidence.CopiesStream)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("first %d, last %d", info.State.FirstSeq, info.State.LastSeq), info.State.FirstSeq > lost
	})
	c.setCopyMaxAge(0)
	c.awaitFloor(cievidence.CopiesStream, bus.DispatchCIDurable, lost)
	if info, err := c.js.StreamInfo(cievidence.CopiesStream); err != nil || info.State.LastSeq != lost {
		t.Fatalf("the copy stream's last sequence is %d (%v), want the lost copy %d", info.State.LastSeq, err, lost)
	}
	c.requireOneReadOf(object, lost)
}

// noFetchRows makes the copy lane's fetch record write nothing, as a build before ci_copy_fetches
// does.
func (r *durableGapRig) noFetchRows() {
	r.t.Helper()
	for _, statement := range []string{
		`create or replace function ledger_test_no_fetch_rows() returns trigger language plpgsql as $$
		begin return null; end $$`,
		`create trigger ledger_test_no_fetch_rows before insert on ci_copy_fetches
			for each row execute function ledger_test_no_fetch_rows()`,
	} {
		if _, err := r.pool.Exec(r.t.Context(), statement); err != nil {
			r.t.Fatalf("make the fetch record write nothing: %v", err)
		}
	}
}

// handBackAndExpire runs the lane until it applies floorID's copy, then publishes firstID's and
// lastID's copies with every commit failing, so the lane fetches both and hands them back, and lets
// the stream drop them with nothing after them. It returns their sequences.
func (r *durableGapRig) handBackAndExpire(floorID, firstID, lastID int64) (first, last uint64) {
	r.t.Helper()
	r.run()
	r.awaitFloor(r.copy(floorID))
	failingCommits(r.ciRig)
	first = r.copy(firstID)
	last = r.copy(lastID)
	testwait.Until(r.t, "the lane to fetch both copies and hand them back", func() (string, bool) {
		info, err := r.js.ConsumerInfo(cievidence.CopiesStream, bus.DispatchCIDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("delivered %d, %d redelivered", info.Delivered.Stream, info.NumRedelivered),
			info.Delivered.Stream >= last && info.NumRedelivered > 0
	})
	r.expire(last)
	return first, last
}

// TestAHandedBackCopyThatExpiresIsOneProvedGapRow pins the fetch record beside the tail that a
// hand-back starts (TestAHandedBackCopyThatExpiresWithNothingAfterItIsAnUnprovedTail): the lane's
// last copies are handed back and expire with nothing after them, so the tail runs from the first
// of them, and their fetch rows prove the same copies lost once the floor passes them. The lane
// holds one gap row and one loss range for them, each the durable's proof. Mutant: no fetch record
// (the span stays unproved; fails).
func TestAHandedBackCopyThatExpiresIsOneProvedGapRow(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, time.Minute)
	first, last := r.handBackAndExpire(91251, 91252, 91253)
	want := []durableGapRange{{int64(first), int64(last)}}
	testwait.Until(t, "the fetch rows to prove the handed-back copies lost", func() (string, bool) {
		gaps, loss := r.proved("ci_event_gaps"), r.proved("ci_loss_recovery")
		return fmt.Sprintf("proved gaps %v, proved loss ranges %v; gaps %v, loss ranges %v", gaps, loss,
			r.ranges("ci_event_gaps"), r.ranges("ci_loss_recovery")), slices.Equal(gaps, want) && slices.Equal(loss, want)
	})
	if gaps := r.ranges("ci_event_gaps"); !slices.Equal(gaps, want) {
		t.Errorf("the lane holds gap rows %v for the handed-back copies, want one row %v", gaps, want)
	}
	if loss := r.ranges("ci_loss_recovery"); !slices.Equal(loss, want) {
		t.Errorf("the lane holds loss ranges %v for the handed-back copies, want one range %v", loss, want)
	}
}

// TestACopyTheStreamDropsWhileTheLaneHoldsItIsAppliedNotLost pins the batch in hand: the lane
// fetches a copy, and the stream drops it before the watch reads the durable's floor, so the floor
// has passed the copy's fetch row when the watch judges it. The lane still applies the copy it
// holds, so no gap row or loss range names the copy, and the commit clears its row. Mutant: the
// watch judges the batch it holds (a proved gap row over the copy; fails).
func TestACopyTheStreamDropsWhileTheLaneHoldsItIsAppliedNotLost(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, time.Minute)
	r.run()
	floor := r.copy(91261)
	r.awaitFloor(floor)
	held := floor + 1
	var dropped, passed atomic.Bool
	r.onceBeforeRead(true, func() {
		if err := r.js.DeleteMsg(cievidence.CopiesStream, held); err != nil {
			return
		}
		dropped.Store(true)
		passed.Store(testwait.Holds(10*time.Second, testwait.Poll, func() bool {
			info, err := r.js.ConsumerInfo(cievidence.CopiesStream, bus.DispatchCIDurable)
			return err == nil && info.AckFloor.Stream >= held
		}))
	})
	if seq := r.copy(91262); seq != held {
		t.Fatalf("the copy took sequence %d, want %d", seq, held)
	}
	r.requireRecorded(91262)
	if !dropped.Load() || !passed.Load() {
		t.Fatalf("control: the stream dropped copy %d %t, the floor passed it before the watch read it %t; want both", held, dropped.Load(), passed.Load())
	}
	testwait.Until(t, "the commit to clear the held copy's fetch row", func() (string, bool) {
		var rows int
		err := r.pool.QueryRow(t.Context(), `select count(*) from ci_copy_fetches`).Scan(&rows)
		return fmt.Sprintf("%d fetch rows (%v)", rows, err), err == nil && rows == 0
	})
	if gaps, loss := r.ranges("ci_event_gaps"), r.ranges("ci_loss_recovery"); len(gaps) != 0 || len(loss) != 0 {
		t.Fatalf("the lane recorded gap rows %v and loss ranges %v for a copy it applied, want none", gaps, loss)
	}
}

// TestAFetchedRunSharesNoCopyWithAnotherGapRow pins a fetched_not_applied run beside the other rows
// of its stream epoch that name copies: the rows stay disjoint, so each copy is named, and counted,
// once. A watch judges the fetch rows before its tail and its jumps, so a handed-back tail or a held
// jump of another extent in the same watch writes only the copies past the run. A tail an earlier
// watch recorded is cut at the run's end, and its part inside the run becomes the proof. A ci-purge
// row the run holds whole becomes the proof; one that reaches past the run keeps its range, and the
// run writes only its other copies.
func TestAFetchedRunSharesNoCopyWithAnotherGapRow(t *testing.T) {
	t.Parallel()
	pool, ctx := storetest.Open(t).Pool, t.Context()
	at := time.Date(2026, 12, 28, 17, 0, 0, 0, time.UTC)
	gap := func(epoch int64, first, last uint64, reason string) ciGap {
		return ciGap{epoch: epoch, firstSeq: first, lastSeq: last, count: last - first + 1, from: at, to: at.Add(time.Minute), reason: reason}
	}
	store := func(gaps ...ciGap) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, _, _, err := storeCIGaps(ctx, tx, ciGapFinding{gaps: gaps}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	purge := func(epoch, first, last int64) {
		t.Helper()
		if _, err := pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, operator_purge, unmeasured)
			values ($1, $2, $3, $4, $4, $4, true, false)`, epoch, first, last, at); err != nil {
			t.Fatal(err)
		}
	}
	for i, tc := range []struct {
		name  string
		write func(epoch int64)
		want  string
	}{
		{"a tail of another extent in the same watch", func(e int64) {
			store(gap(e, 11, 12, ciGapFetchedNotApplied), gap(e, 11, 13, ciGapRetentionTail))
		}, "11..12 proved, 13..13"},
		{"a tail an earlier watch recorded", func(e int64) {
			store(gap(e, 11, 13, ciGapRetentionTail))
			store(gap(e, 11, 12, ciGapFetchedNotApplied))
		}, "11..12 proved, 13..13"},
		{"a held jump of another extent in the same watch", func(e int64) {
			store(gap(e, 11, 11, ciGapFetchedNotApplied), gap(e, 11, 12, ciGapUnattributedJump))
		}, "11..11 proved, 12..12"},
		{"a purge row the run holds whole", func(e int64) {
			purge(e, 11, 11)
			store(gap(e, 11, 12, ciGapFetchedNotApplied))
		}, "11..11 proved purge, 12..12 proved"},
		{"a purge row that reaches past the run", func(e int64) {
			purge(e, 10, 11)
			store(gap(e, 11, 12, ciGapFetchedNotApplied))
		}, "10..11 purge, 12..12 proved"},
	} {
		epoch := 1_797_000_000_100_000 + int64(i)
		tc.write(epoch)
		var got string
		if err := pool.QueryRow(ctx, `select coalesce(string_agg(first_seq || '..' || last_seq
				|| case when durable_proved then ' proved' else '' end || case when operator_purge then ' purge' else '' end,
				', ' order by first_seq, last_seq), '')
			from ci_event_gaps where stream_epoch = $1`, epoch).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("%s: the epoch's gap rows are %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestTheJudgeReportsEachFetchedCopyTheFloorPassedUnappliedOnce pins judgeCopyFetches on one
// stream epoch's rows at the floor 8. Two consecutive copies with no claim of their own kind are
// one loss of two messages, though the first one's delivery has a claim of another effect. A copy
// whose claim stands with no hold pending is applied, and a parked copy is not lost. A copy whose
// claim still waits on a hold is lost, so the repair reads its object once though the hold may yet
// finish. The floor passed the copy at the floor itself. A copy above the floor keeps its row
// unjudged, and a row of an older epoch is deleted unjudged. A copy in the batch the watch judges
// keeps its row, since the lane may still apply it, and is reported once a later judgement no
// longer holds it. A third judgement at the same floor reports nothing. Mutants: a merged run
// counted as one message; a claim of any effect read as the copy's apply; a pending hold read as
// applied; a parked copy reported lost; the copy at the floor left unjudged; the batch in hand
// judged (each fails).
func TestTheJudgeReportsEachFetchedCopyTheFloorPassedUnappliedOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := storetest.Open(t).Pool, t.Context()
	const epoch, older int64 = 1_797_000_000_000_002, 1_797_000_000_000_001
	at := time.Date(2026, 12, 27, 20, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		epoch, seq int64
		guid, kind string
	}{
		{epoch, 1, "in-hand", "check_run"},
		{older, 2, "older-epoch", "check_run"},
		{epoch, 3, "lost-first", "check_run"},
		{epoch, 4, "lost-second", "check_run"},
		{epoch, 5, "applied", "check_run"},
		{epoch, 6, "held", "status"},
		{epoch, 7, "parked", "check_suite"},
		{epoch, 8, "at-the-floor", "workflow_run"},
		{epoch, 9, "above-the-floor", "check_run"},
	} {
		if _, err := pool.Exec(ctx, `insert into ci_copy_fetches (stream_epoch, stream_seq, delivery_guid, kind, published_at)
			values ($1, $2, $3, $4, $5)`, row.epoch, row.seq, row.guid, row.kind, at.Add(time.Duration(row.seq)*time.Minute)); err != nil {
			t.Fatalf("record copy %d: %v", row.seq, err)
		}
	}
	for _, statement := range []string{
		`insert into applied_deliveries (delivery_id, effect) values ('applied', 'ci_check_run'), ('held', 'ci_status'), ('lost-first', 'ci_status')`,
		`insert into ci_event_held (delivery_id, effect) values ('held', 'ci_status')`,
		fmt.Sprintf(`insert into ci_event_parked (stream_epoch, stream_seq, kind, subject, delivery, reason, payload, published_at)
			values (%d, 7, 'check_suite', 'envoy.ci.copies.check_suite', 'parked', 'poison', '{}', now())`, epoch),
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the claims: %v", err)
		}
	}
	judge := func(inHand ...uint64) string {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		gaps, err := judgeCopyFetches(ctx, tx, epoch, 8, inHand)
		if err != nil {
			t.Fatalf("judge the fetched copies: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		lines := make([]string, len(gaps))
		for i, gap := range gaps {
			lines[i] = fmt.Sprintf("%d %d..%d count=%d %s..%s %s", gap.epoch, gap.firstSeq, gap.lastSeq, gap.count,
				gap.from.UTC().Format("15:04"), gap.to.UTC().Format("15:04"), gap.reason)
		}
		return strings.Join(lines, "; ")
	}
	want := fmt.Sprintf("%d 3..4 count=2 20:03..20:04 fetched_not_applied; %d 6..6 count=1 20:06..20:06 fetched_not_applied; "+
		"%d 8..8 count=1 20:08..20:08 fetched_not_applied", epoch, epoch, epoch)
	if got := judge(1); got != want {
		t.Fatalf("the judgement at floor 8 with copy 1 in hand reported %q, want %q", got, want)
	}
	if got, want := judge(), fmt.Sprintf("%d 1..1 count=1 20:01..20:01 fetched_not_applied", epoch); got != want {
		t.Fatalf("the second judgement at floor 8, with copy 1 no longer in hand, reported %q, want %q", got, want)
	}
	if got := judge(); got != "" {
		t.Fatalf("the third judgement at floor 8 reported %q, want nothing", got)
	}
	var kept string
	if err := pool.QueryRow(ctx, `select coalesce(string_agg(stream_epoch || ':' || stream_seq, ','), '') from ci_copy_fetches`).Scan(&kept); err != nil ||
		kept != fmt.Sprintf("%d:9", epoch) {
		t.Fatalf("the rows after the judgement are %q (%v), want only %d:9", kept, err, epoch)
	}
}

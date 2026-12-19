package delivery

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lostOnce waits for the one gap row of exactly seq, then for three more checks, and asserts that
// they wrote no second row and counted the loss once; it logs the durable's acknowledgement floor,
// the control of why the floor cannot see the loss.
func lostOnce(t *testing.T, r *ciRig, seq uint64) {
	t.Helper()
	gaps := r.awaitGaps(1)
	info := r.consumer()
	t.Logf("after the unworked message %d left the stream the durable's ack floor is %d with %d pending acknowledgement",
		seq, info.AckFloor.Stream, info.NumAckPending)
	watched := r.watches.Load()
	testwait.Until(t, "three more checks", func() (int64, bool) { return r.watches.Load(), r.watches.Load() >= watched+3 })
	if rows := r.gapRows(); len(rows) != 1 || r.gapCounter() != 1 || len(r.logged(ciGapsLost)) != 1 {
		t.Errorf("after three more checks the gaps are %+v, counted %d, with %d ERROR lines; want one, counted once", rows,
			r.gapCounter(), len(r.logged(ciGapsLost)))
	}
	if gaps[0].firstSeq != seq || gaps[0].lastSeq != seq {
		t.Errorf("the gap is %+v, want exactly sequence %d", gaps[0], seq)
	}
}

// failingCommits makes every batch's commit fail, as through a Postgres outage.
func failingCommits(r *ciRig) {
	outage := func() error { return errors.New("the injected outage") }
	r.tuning.beforeCommit.Store(&outage)
}

// A message Dispatch never stored whole that leaves the stream is recorded as a gap of exactly its
// sequence, once, though it is at or below the fetched sequence (D6, INFRA-7179's architect's terms):
// (a) a message fetched and left unacknowledged, its batch never committed, leaves while the intake
// is stopped, by MaxAge and in a second run by a purge, and the bind's check records it from the
// stored position; (b) while the intake runs, one in a batch whose commit keeps failing, one its
// holder hands back with NakWithDelay, and one held in memory each leave by MaxAge, and the check
// after a fetch records each; (c) a purge of 1,000 uncovered messages adjacent to a recorded gap
// writes one merged row, and the next checks write none; (d) a message parked no_handler (committed
// whole) that leaves records no gap. Mutants: compare the acknowledgement floor with the first
// sequence (no gap in a; fails); count a parked row as uncovered (a gap in d; fails).
func TestAMessageLeftUnworkedIsRecordedAsAGap(t *testing.T) {
	t.Parallel()
	t.Run("a: fetched, unacknowledged, gone by MaxAge while stopped", func(t *testing.T) {
		t.Parallel()
		r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{maxAge: time.Second})
		_, stop := r.start()
		r.awaitBound()
		failingCommits(r)
		seq := r.publishDelivery(ciTestKind, "delivery-fetched-unacked", `{}`)
		testwait.Until(t, "the message to be fetched", func() (ciRigPosition, bool) {
			p, _ := r.position()
			return p, p.fetched >= int64(seq)
		})
		stop()
		r.awaitStreamFirst(seq + 1)
		r.start()
		lostOnce(t, r, seq)
	})
	t.Run("a: fetched, unacknowledged, gone by a purge while stopped", func(t *testing.T) {
		t.Parallel()
		r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{})
		_, stop := r.start()
		r.awaitBound()
		failingCommits(r)
		seq := r.publishDelivery(ciTestKind, "delivery-fetched-unacked", `{}`)
		testwait.Until(t, "the message to be fetched", func() (ciRigPosition, bool) {
			p, _ := r.position()
			return p, p.fetched >= int64(seq)
		})
		stop()
		r.purge(seq + 1)
		r.start()
		lostOnce(t, r, seq)
	})
	t.Run("b: a batch whose commit keeps failing", func(t *testing.T) {
		t.Parallel()
		r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{maxAge: time.Second})
		r.start()
		r.awaitBound()
		failingCommits(r)
		seq := r.publishDelivery(ciTestKind, "delivery-never-committed", `{}`)
		lostOnce(t, r, seq)
		if p, _ := r.position(); p.lastApplied >= int64(seq) {
			t.Errorf("the position reads %d applied, want below the message that never committed, %d", p.lastApplied, seq)
		}
	})
	t.Run("b: a message its holder hands back", func(t *testing.T) {
		t.Parallel()
		counts := &heldCalls{}
		r := newCIRig(t, holdingRegistry("handed-back-1", counts, func(h cievents.HeldMessage) {
			if err := h.NakWithDelay(time.Minute); err != nil {
				t.Errorf("hand the message back: %v", err)
			}
		}), ciRigOptions{maxAge: time.Second})
		r.rowsTable()
		seq := r.publishDelivery(ciTestKind, "handed-back-1", `{}`)
		r.start()
		lostOnce(t, r, seq)
	})
	t.Run("b: a message held in memory", func(t *testing.T) {
		t.Parallel()
		release := make(chan struct{})
		counts := &heldCalls{}
		r := newCIRig(t, holdingRegistry("held-1", counts, func(h cievents.HeldMessage) {
			<-release
			_ = h.Ack()
		}), ciRigOptions{maxAge: time.Second})
		r.rowsTable()
		seq := r.publishDelivery(ciTestKind, "held-1", `{}`)
		r.start()
		// Registered after the start, so it runs before the intake's stop, which waits for held work.
		t.Cleanup(func() { close(release) })
		lostOnce(t, r, seq)
	})
	t.Run("c: a purge of 1,000 merged with the row beside it", func(t *testing.T) {
		t.Parallel()
		r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{})
		_, stop := r.start()
		r.awaitBound()
		failingCommits(r)
		first := r.publishDelivery(ciTestKind, "delivery-first-loss", `{}`)
		testwait.Until(t, "the message to be fetched", func() (ciRigPosition, bool) {
			p, _ := r.position()
			return p, p.fetched >= int64(first)
		})
		r.purge(first + 1)
		if gaps := r.awaitGaps(1); gaps[0].firstSeq != first || gaps[0].lastSeq != first {
			t.Fatalf("the first loss wrote %+v, want sequence %d", gaps[0], first)
		}
		stop()
		var last uint64
		for i := range 1000 {
			last = r.publishDelivery(ciTestKind, fmt.Sprintf("delivery-purged-%d", i), `{}`)
		}
		r.purge(last + 1)
		r.start()
		testwait.Until(t, "the 1,000 purged messages to be counted", func() (int, bool) { return r.gapCounter(), r.gapCounter() >= 1001 })
		watched := r.watches.Load()
		testwait.Until(t, "three more checks", func() (int64, bool) { return r.watches.Load(), r.watches.Load() >= watched+3 })
		gaps := r.gapRows()
		if len(gaps) != 1 || gaps[0].firstSeq != first || gaps[0].lastSeq != last || r.gapCounter() != 1001 || len(r.logged(ciGapsLost)) != 2 {
			t.Errorf("after the purge and three more checks the gaps are %+v, counted %d, with %d ERROR lines; "+
				"want one row %d-%d, counted 1,001, two lines", gaps, r.gapCounter(), len(r.logged(ciGapsLost)), first, last)
		}
	})
	t.Run("d: a parked message that leaves records no gap", func(t *testing.T) {
		t.Parallel()
		r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{maxAge: time.Second})
		seq := r.publishDelivery("check_suite", "delivery-parked", `{"action":"completed","check_suite":{"id":7}}`)
		r.start()
		testwait.Until(t, "the message to be parked", func() (bool, bool) {
			_, ok := r.parked(r.streamEpoch(), seq)
			return ok, ok
		})
		r.awaitStreamFirst(seq + 1)
		watched := r.watches.Load()
		testwait.Until(t, "five checks after it left", func() (int64, bool) { return r.watches.Load(), r.watches.Load() >= watched+5 })
		if gaps := r.gapRows(); len(gaps) != 0 || r.gapCounter() != 0 {
			t.Errorf("a parked message that left the stream wrote gaps %+v, counted %d; want none", gaps, r.gapCounter())
		}
	})
}

// The gap check runs at each bind and after each fetch, a failed fetch included, after which the
// intake rebinds, never on a timer (INFRA-7179's architect's term 3; plan v11.9): (a) with the
// intake's loop held in a slow commit, so no fetch runs, 20 messages expire, the intake's clock moves
// on an hour and two seconds pass, and no check records anything; once the commit is let go, the
// check after the next fetch records the gap; (b) the stream and its durable created again while the
// intake runs (recreatedWhileRunning). Mutants: a periodic check (a gap recorded while no fetch ran;
// fails on a); no check after a failed fetch, and no epoch read before the first batch after it (the
// new stream's messages are stamped with the old epoch; fails on b).
func TestTheGapCheckRunsAtBindAndAfterEachFetchNotOnATimer(t *testing.T) {
	t.Parallel()
	t.Run("a: no check while no fetch runs", func(t *testing.T) {
		t.Parallel()
		noCheckWithoutAFetch(t)
	})
	t.Run("b: a failed fetch is checked and the intake rebinds", func(t *testing.T) {
		t.Parallel()
		recreatedWhileRunning(t)
	})
}

// noCheckWithoutAFetch is case (a) of TestTheGapCheckRunsAtBindAndAfterEachFetchNotOnATimer.
func noCheckWithoutAFetch(t *testing.T) {
	r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{maxAge: time.Second})
	r.start()
	r.awaitBound()
	release, reached := r.blockCommits(nil)
	t.Cleanup(release)
	r.publishDelivery(ciTestKind, "delivery-held-back", `{}`)
	testwait.Until(t, "the batch to block in its commit", func() (int64, bool) { return reached(), reached() == 1 })
	for i := range 20 {
		r.publishDelivery(ciTestKind, fmt.Sprintf("delivery-expiring-%d", i), `{}`)
	}
	r.awaitStreamFirst(22)
	watched := r.watches.Load()
	r.tuning.offset.Add(int64(time.Hour))
	testwait.Span(t, 2*time.Second, "two seconds with no fetch, the clock an hour on")
	if gaps := r.gapRows(); len(gaps) != 0 || r.watches.Load() != watched {
		t.Fatalf("with no fetch and no bind %d checks ran and wrote gaps %+v; want none", r.watches.Load()-watched, gaps)
	}
	release()
	gaps := r.awaitGaps(1)
	if gaps[0].firstSeq != 2 || gaps[0].lastSeq != 21 || r.gapCounter() != 20 {
		t.Errorf("the check after the next fetch wrote %+v, counted %d; want sequences 2-21, 20", gaps[0], r.gapCounter())
	}
}

package delivery

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A message the intake fetched and never worked that leaves the stream (MaxAge 1 s) is recorded as a
// gap of exactly its sequence, once, though it is at or below the fetched sequence: (a) a batch whose
// commit keeps failing, as through a Postgres outage, so the message is never committed; (b) a
// message a handler still holds; (c) a message handed back with RetryLater, whose redelivery comes
// after it expired, while a later message of its batch committed. The durable's acknowledgement
// floor, which the server moves past a message it removes, is logged as the control of why the
// floor cannot see it. Mutants: only sequences above the fetched one compared (a records nothing;
// fails); the handed-back and held messages left out (b and c record nothing; fail).
func TestAMessageLeftUnworkedIsRecordedAsAGap(t *testing.T) {
	t.Parallel()
	lostOnce := func(t *testing.T, r *ciRig, seq uint64) {
		t.Helper()
		gaps := r.awaitGaps(1)
		info := r.consumer()
		t.Logf("after the unworked message %d left the stream the durable's ack floor is %d with %d pending acknowledgement",
			seq, info.AckFloor.Stream, info.NumAckPending)
		watched := r.watches.Load()
		testwait.Until(t, "three more watches", func() (int64, bool) { return r.watches.Load(), r.watches.Load() >= watched+3 })
		if gaps := r.gapRows(); len(gaps) != 1 || r.gapCounter() != 1 || len(r.logged(ciGapsLost)) != 1 {
			t.Errorf("after three more watches the gaps are %+v, counted %d, with %d ERROR lines; want one, counted once", gaps, r.gapCounter(),
				len(r.logged(ciGapsLost)))
		}
		if gaps[0].firstSeq != seq || gaps[0].lastSeq != seq {
			t.Errorf("the gap is %+v, want exactly sequence %d", gaps[0], seq)
		}
	}
	t.Run("a batch whose commit keeps failing", func(t *testing.T) {
		t.Parallel()
		r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{maxAge: time.Second})
		r.tuning.watchEvery = 200 * time.Millisecond
		r.start()
		r.awaitBound()
		outage := func() error { return errors.New("the injected outage") }
		r.tuning.beforeCommit.Store(&outage)
		seq := r.publishDelivery(ciTestKind, "delivery-never-committed", `{}`)
		lostOnce(t, r, seq)
		if p, _ := r.position(); p.lastApplied >= int64(seq) {
			t.Errorf("the position reads %d applied, want below the message that never committed, %d", p.lastApplied, seq)
		}
	})
	t.Run("a held message", func(t *testing.T) {
		t.Parallel()
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		counts := &heldCalls{}
		r := newCIRig(t, holdingRegistry("held-1", counts, func(h cievents.HeldMessage) {
			<-release
			_ = h.Ack()
		}), ciRigOptions{maxAge: time.Second})
		r.tuning.watchEvery = 200 * time.Millisecond
		r.rowsTable()
		seq := r.publishDelivery(ciTestKind, "held-1", `{}`)
		r.start()
		lostOnce(t, r, seq)
		if counts.started.Load() != 1 {
			t.Errorf("the held work started %d times, want once", counts.started.Load())
		}
	})
	t.Run("a message handed back with RetryLater", func(t *testing.T) {
		t.Parallel()
		calls := &recordingCI{}
		r := newCIRig(t, cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_handed_back_later", calls,
			func(_ context.Context, _ pgx.Tx, msg cievents.Message) error {
				if msg.ID == "retry-1" {
					return fmt.Errorf("%w: not yet", cievents.RetryLater)
				}
				return nil
			})), ciRigOptions{maxAge: time.Second})
		r.tuning.watchEvery, r.tuning.retryLaterDelay = 200*time.Millisecond, time.Minute
		seq := r.publishDelivery(ciTestKind, "retry-1", `{}`)
		after := r.publishDelivery(ciTestKind, "after-1", `{}`)
		r.start()
		r.awaitApplied(after)
		lostOnce(t, r, seq)
	})
}

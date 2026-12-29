package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func writingRegistry(calls *recordingCI, answer func(context.Context, pgx.Tx, cievents.Message) error) *cievents.Registry {
	return cievents.NewRegistry(writingHandler(calls, answer))
}

func writingHandler(calls *recordingCI, answer func(context.Context, pgx.Tx, cievents.Message) error) cievents.Handler {
	return ciHandler(ciTestKind, "ci_rig_write", calls, func(ctx context.Context, tx pgx.Tx, msg cievents.Message) error {
		if answer != nil {
			if err := answer(ctx, tx, msg); err != nil {
				return err
			}
		}
		return writeRow(ctx, tx, msg)
	})
}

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

func poisonKeysTable(t *testing.T, r *ciRig, taken string) {
	t.Helper()
	if _, err := r.pool.Exec(context.Background(), `create table ci_rig_keys (key text primary key)`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(context.Background(), `insert into ci_rig_keys (key) values ($1)`, taken); err != nil {
		t.Fatal(err)
	}
}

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
			last := r.publishDeliveries(ciTestKind, 100)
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

func TestAMessageThatFailsFiveTimesIsAppliedAloneAndParkedOnAnyErrorButALockConflict(t *testing.T) {
	t.Parallel()
	calls := &recordingCI{}
	r := newCIRig(t, writingRegistry(calls, func(ctx context.Context, tx pgx.Tx, msg cievents.Message) error {
		if msg.ID != "delivery-7" {
			return nil
		}
		_, err := tx.Exec(ctx, `do $$ begin raise exception 'the injected failure'; end $$`)
		return err
	}), ciRigOptions{})
	r.rowsTable()
	last := r.publishDeliveries(ciTestKind, 100)
	r.start()
	r.awaitAckFloor(last)
	parked, ok := r.parked(r.streamEpoch(), 7)
	if !ok || parked.reason != cievents.ParkedPoison || !strings.Contains(parked.errText, "the injected failure") {
		t.Errorf("the message that fails every time is parked as %+v (held %t), want poison with its error", parked, ok)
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

// A message whose apply Postgres ends with a lock conflict (a deadlock 40P01, a serialization
// failure 40001, a lock not available 55P03, or a statement timeout 57014) on each of its first six
// deliveries, in a batch on its first four and alone on its fifth and sixth (D6), is handed back each
// time: while its first successful apply waits before its commit, the broker still holds it
// unacknowledged and no parked row names it. It is then applied once, and every other message once.
// The six and the fifth are the test's own, not read from the intake. Mutants: a message applied
// alone is parked for every error of its apply (parked poison on its fifth delivery; fails); a
// message applied alone parks a lock conflict no_handler for the replayer to apply (the broker no
// longer holds it at that apply; fails); every delivery is applied in a batch (deliveries five and
// six fail in a batch; fails); the intake applies a message alone only from its sixth delivery
// (delivery five fails in a batch; fails); a failed batch acknowledges its first message (that
// message stores no row; fails).
func TestAMessageALockConflictEndsPastItsFifthDeliveryIsHandedBackUntilItApplies(t *testing.T) {
	t.Parallel()
	const conflicts, firstAlone = 6, 5
	for _, code := range []string{"40P01", "40001", "55P03", "57014"} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var batchTx int64
			var paths []string
			applying, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			releaseApply := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(releaseApply)
			calls := &recordingCI{}
			handler := writingHandler(calls, func(ctx context.Context, tx pgx.Tx, msg cievents.Message) error {
				if msg.ID != "delivery-7" {
					return nil
				}
				var txid int64
				if err := tx.QueryRow(ctx, `select txid_current()`).Scan(&txid); err != nil {
					return err
				}
				mu.Lock()
				path := "alone"
				if txid == batchTx {
					path = "batch"
				}
				paths = append(paths, path)
				try := len(paths)
				mu.Unlock()
				if try == conflicts+1 {
					close(applying)
					select {
					case <-release:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				if try > conflicts {
					return nil
				}
				_, err := tx.Exec(ctx, fmt.Sprintf(`do $$ begin raise exception 'the injected %s' using errcode = '%s'; end $$`, code, code))
				return err
			})
			handler.Lock = func(ctx context.Context, tx pgx.Tx, msgs []cievents.Message) error {
				for _, msg := range msgs {
					if msg.ID != "delivery-7" {
						continue
					}
					var txid int64
					if err := tx.QueryRow(ctx, `select txid_current()`).Scan(&txid); err != nil {
						return err
					}
					mu.Lock()
					batchTx = txid
					mu.Unlock()
				}
				return nil
			}
			r := newCIRig(t, cievents.NewRegistry(handler), ciRigOptions{})
			r.rowsTable()
			naks := make(chan *natsgo.Msg, 1024)
			sub, err := r.admin.ChanSubscribe("$JS.EVENT.ADVISORY.CONSUMER.MSG_NAKED."+testnatsstream.NotificationsStream+"."+ciRigDurable, naks)
			if err != nil {
				t.Fatalf("subscribe to the durable's hand-back advisories: %v", err)
			}
			t.Cleanup(func() { _ = sub.Unsubscribe() })
			if err := r.admin.Flush(); err != nil {
				t.Fatalf("flush the advisory subscription: %v", err)
			}
			last := r.publishDeliveries(ciTestKind, 10)
			r.start()
			select {
			case <-applying:
			case <-testwait.Context(t).Done():
				t.Fatalf("the message SQLSTATE %s ended %d times never reached an apply after them", code, conflicts)
			}
			if _, err := r.js.GetMsg(testnatsstream.NotificationsStream, 7); err != nil {
				t.Errorf("while its first successful apply waits before its commit, the broker holds no message 7 (%v), want it unacknowledged", err)
			}
			if info := r.consumer(); info.AckFloor.Stream >= 7 {
				t.Errorf("while its first successful apply waits before its commit, the durable's ack floor is %d, want below 7", info.AckFloor.Stream)
			}
			if parked, ok := r.parked(r.streamEpoch(), 7); ok {
				t.Errorf("while its first successful apply waits before its commit, message 7 is parked as %+v, want no parked row", parked)
			}
			if t.Failed() {
				t.FailNow()
			}
			var deliveries []uint64
			testwait.Until(t, "the durable's hand-backs of message 7", func() ([]uint64, bool) {
				for {
					select {
					case msg := <-naks:
						var nak struct {
							StreamSeq  uint64 `json:"stream_seq"`
							Deliveries uint64 `json:"deliveries"`
						}
						if err := json.Unmarshal(msg.Data, &nak); err != nil {
							t.Fatalf("decode a hand-back advisory: %v", err)
						}
						if nak.StreamSeq == 7 {
							deliveries = append(deliveries, nak.Deliveries)
						}
					default:
						return deliveries, len(deliveries) >= conflicts
					}
				}
			})
			mu.Lock()
			failed := append([]string(nil), paths[:conflicts]...)
			mu.Unlock()
			for i, path := range failed {
				delivery := uint64(i + 1)
				if i >= len(deliveries) || deliveries[i] != delivery {
					t.Errorf("the broker handed back message 7 at deliveries %v, want 1 through %d, one per failed apply", deliveries, conflicts)
					break
				}
				want := "batch"
				if delivery >= firstAlone {
					want = "alone"
				}
				if path != want {
					t.Errorf("delivery %d of message 7 failed applied %s, want %s: %v", delivery, path, want, failed)
				}
			}
			if len(deliveries) != conflicts {
				t.Errorf("the broker handed back message 7 at deliveries %v, want %d hand-backs", deliveries, conflicts)
			}
			releaseApply()
			r.awaitAckFloor(last)
			if parked, ok := r.parked(r.streamEpoch(), 7); ok {
				t.Errorf("the message SQLSTATE %s ended %d times is parked as %+v, want it handed back until it applied", code, conflicts, parked)
			}
			rows := r.rows()
			stored := map[string]int{}
			for _, row := range rows {
				stored[row.delivery]++
			}
			for i := range int(last) {
				if id := fmt.Sprintf("delivery-%d", i+1); stored[id] != 1 {
					t.Errorf("%s stored %d rows, want 1: %v", id, stored[id], stored)
				}
			}
			if len(rows) != int(last) {
				t.Errorf("%d rows stored, want one per published message, %d", len(rows), last)
			}
			mu.Lock()
			got := len(paths)
			mu.Unlock()
			if got <= conflicts {
				t.Errorf("the handler saw the message %d times, want more than its %d failed applies", got, conflicts)
			}
		})
	}
}

// A message whose apply a deadlock (40P01) ends on every delivery is handed back unacknowledged,
// alone from its fifth delivery, and parks no row while the intake's clock reads it less than an
// hour after the stream stored it: at the stream's own time, and at 59 minutes. Once the clock reads
// it an hour old, its next apply alone that the deadlock ends parks it lock_conflict, or the one
// after where that apply read the clock before the hour, and the broker no longer holds it; when
// the deadlock stops, the replayer applies it once, and every other message is applied once. The
// hour is the test's own, not read from the intake. The test ends the deadlock once a replay of the
// row has failed on it, and moves the clock on by the replay's pause once the fetch under way then
// has ended, so every replay the deadlock failed has set its next try before the move. Mutants: the
// intake never sets
// ParkLockConflict (message 7 is handed back three times at the hour; fails); the intake sets it
// from a message's fifth delivery whatever its age (message 7 is parked at the stream's own time;
// fails); the intake sets it from 30 deliveries (message 7, delivered about ten times before the
// hour, is handed back three times at the hour; fails); the replayer reads no_handler rows alone
// (the lock_conflict row is never applied; fails); a failed replay tries again only after ten
// times its pause (the row is not applied once the clock has moved on by one pause; fails).
func TestAMessageALockConflictEndsEveryTimeIsParkedForTheReplayerOnceItIsAnHourOld(t *testing.T) {
	t.Parallel()
	t.Run("main", func(t *testing.T) {
		t.Parallel()
		lockConflictParkMainBody(t)
	})
	t.Run("head", func(t *testing.T) {
		t.Parallel()
		lockConflictParkHeadBody(t)
	})
}

func lockConflictParkMainBody(t *testing.T) {
	const parkAge = time.Hour
	var conflicting atomic.Bool
	conflicting.Store(true)
	var mu sync.Mutex
	var offsets []int64
	var r *ciRig
	calls := &recordingCI{}
	r = newCIRig(t, writingRegistry(calls, func(ctx context.Context, tx pgx.Tx, msg cievents.Message) error {
		if msg.ID != "delivery-7" || !conflicting.Load() {
			return nil
		}
		mu.Lock()
		offsets = append(offsets, r.tuning.offset.Load())
		mu.Unlock()
		_, err := tx.Exec(ctx, `do $$ begin raise exception 'the injected 40P01' using errcode = '40P01'; end $$`)
		return err
	}), ciRigOptions{})
	r.rowsTable()
	appliesAt := func(offset time.Duration) int {
		mu.Lock()
		defer mu.Unlock()
		n := 0
		for _, at := range offsets {
			if at == int64(offset) {
				n++
			}
		}
		return n
	}
	last := r.publishDeliveries(ciTestKind, 10)
	epoch := r.streamEpoch()
	r.start()
	for _, step := range []struct {
		name    string
		offset  time.Duration
		applies int
	}{
		{"at the stream's own time, past its fifth delivery", 0, 7},
		{"at 59 minutes", parkAge - time.Minute, 3},
	} {
		r.tuning.offset.Store(int64(step.offset))
		testwait.Until(t, fmt.Sprintf("%d failed applies of message 7 %s", step.applies, step.name), func() (int, bool) {
			if _, ok := r.parked(epoch, 7); ok {
				return 0, true
			}
			n := appliesAt(step.offset)
			return n, n >= step.applies
		})
		if parked, ok := r.parked(epoch, 7); ok {
			t.Fatalf("message 7 a deadlock ends every time is parked %s as %+v, want it handed back", step.name, parked)
		}
		if info := r.consumer(); info.AckFloor.Stream >= 7 {
			t.Fatalf("%s, the durable's ack floor is %d, want below 7: message 7 is still unacknowledged", step.name, info.AckFloor.Stream)
		}
		if _, err := r.js.GetMsg(testnatsstream.NotificationsStream, 7); err != nil {
			t.Fatalf("%s, the broker holds no message 7 (%v), want it unacknowledged", step.name, err)
		}
	}
	r.tuning.offset.Store(int64(parkAge))
	testwait.Until(t, "message 7 to be parked, or handed back three times, an hour after the stream stored it", func() (int, bool) {
		if _, ok := r.parked(epoch, 7); ok {
			return 0, true
		}
		n := appliesAt(parkAge)
		return n, n >= 3
	})
	parked, ok := r.parked(epoch, 7)
	if !ok {
		t.Fatalf("message 7 is not parked after %d applies alone that the deadlock ended an hour after the stream stored it, want it parked by the second: only the first can have read the clock before the hour",
			appliesAt(parkAge))
	}
	if parked.reason != cievents.ParkedLockConflict || !strings.Contains(parked.errText, "the injected 40P01") {
		t.Errorf("message 7 is parked as %+v, want reason %s with the deadlock's text", parked, cievents.ParkedLockConflict)
	}
	r.awaitAckFloor(last)
	conflicting.Store(false)
	// A replay that failed while the conflict lasted tries again no sooner than its pause.
	r.tuning.offset.Add(int64(ciReplayRetryPause))
	testwait.Until(t, "the replayer to apply message 7's lock_conflict row", func() (ciParked, bool) {
		row, ok := r.parked(epoch, 7)
		return row, !ok
	})
	stored := map[string]int{}
	rows := r.rows()
	for _, row := range rows {
		stored[row.delivery]++
	}
	for i := range int(last) {
		if id := fmt.Sprintf("delivery-%d", i+1); stored[id] != 1 {
			t.Errorf("%s stored %d rows, want 1: %v", id, stored[id], stored)
		}
	}
	if len(rows) != int(last) {
		t.Errorf("%d rows stored, want one per published message, %d", len(rows), last)
	}
}

func lockConflictParkHeadBody(t *testing.T) {
	const parkAge = time.Hour
	var conflicting atomic.Bool
	conflicting.Store(true)
	var mu sync.Mutex
	var offsets []int64
	var r *ciRig
	calls := &recordingCI{}
	r = newCIRig(t, writingRegistry(calls, func(ctx context.Context, tx pgx.Tx, msg cievents.Message) error {
		if msg.ID != "delivery-7" || !conflicting.Load() {
			return nil
		}
		mu.Lock()
		offsets = append(offsets, r.tuning.offset.Load())
		mu.Unlock()
		_, err := tx.Exec(ctx, `do $$ begin raise exception 'the injected 40P01' using errcode = '40P01'; end $$`)
		return err
	}), ciRigOptions{})
	r.rowsTable()
	appliesAt := func(offset time.Duration) int {
		mu.Lock()
		defer mu.Unlock()
		n := 0
		for _, at := range offsets {
			if at == int64(offset) {
				n++
			}
		}
		return n
	}
	last := r.publishDeliveries(ciTestKind, 10)
	epoch := r.streamEpoch()
	r.start()
	for _, step := range []struct {
		name    string
		offset  time.Duration
		applies int
	}{
		{"at the stream's own time, past its fifth delivery", 0, 7},
		{"at 59 minutes", parkAge - time.Minute, 3},
	} {
		r.tuning.offset.Store(int64(step.offset))
		testwait.Until(t, fmt.Sprintf("%d failed applies of message 7 %s", step.applies, step.name), func() (int, bool) {
			if _, ok := r.parked(epoch, 7); ok {
				return 0, true
			}
			n := appliesAt(step.offset)
			return n, n >= step.applies
		})
		if parked, ok := r.parked(epoch, 7); ok {
			t.Fatalf("message 7 a deadlock ends every time is parked %s as %+v, want it handed back", step.name, parked)
		}
		if info := r.consumer(); info.AckFloor.Stream >= 7 {
			t.Fatalf("%s, the durable's ack floor is %d, want below 7: message 7 is still unacknowledged", step.name, info.AckFloor.Stream)
		}
		if _, err := r.js.GetMsg(testnatsstream.NotificationsStream, 7); err != nil {
			t.Fatalf("%s, the broker holds no message 7 (%v), want it unacknowledged", step.name, err)
		}
	}
	r.tuning.offset.Store(int64(parkAge))
	testwait.Until(t, "message 7 to be parked, or handed back three times, an hour after the stream stored it", func() (int, bool) {
		if _, ok := r.parked(epoch, 7); ok {
			return 0, true
		}
		n := appliesAt(parkAge)
		return n, n >= 3
	})
	parked, ok := r.parked(epoch, 7)
	if !ok {
		t.Fatalf("message 7 is not parked after %d applies alone that the deadlock ended an hour after the stream stored it, want it parked by the second: only the first can have read the clock before the hour",
			appliesAt(parkAge))
	}
	if parked.reason != cievents.ParkedLockConflict || !strings.Contains(parked.errText, "the injected 40P01") {
		t.Errorf("message 7 is parked as %+v, want reason %s with the deadlock's text", parked, cievents.ParkedLockConflict)
	}
	r.awaitAckFloor(last)
	testwait.Until(t, "a replay of message 7's lock_conflict row that the deadlock fails", func() (int, bool) {
		failed := 0
		for _, line := range r.logged("dispatch ci intake: replay parked rows") {
			if text, _ := line["error"].(string); strings.Contains(text, "the injected 40P01") {
				failed++
			}
		}
		return failed, failed > 0
	})
	conflicting.Store(false)
	// A replay that failed while the conflict lasted tries again no sooner than its pause.
	r.awaitFetches(1)
	r.tuning.offset.Add(int64(ciReplayRetryPause))
	testwait.Until(t, "the replayer to apply message 7's lock_conflict row", func() (ciParked, bool) {
		row, ok := r.parked(epoch, 7)
		return row, !ok
	})
	stored := map[string]int{}
	rows := r.rows()
	for _, row := range rows {
		stored[row.delivery]++
	}
	for i := range int(last) {
		if id := fmt.Sprintf("delivery-%d", i+1); stored[id] != 1 {
			t.Errorf("%s stored %d rows, want 1: %v", id, stored[id], stored)
		}
	}
	if len(rows) != int(last) {
		t.Errorf("%d rows stored, want one per published message, %d", len(rows), last)
	}
}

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

func suiteRepair(readAt time.Time) contracts.Envelope {
	return contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: "check_suite", Repo: "octo-org/octo-repo", ObjectID: 7, Need: "2", HeadSHA: "abc123", Reason: contracts.RepairOverdue,
		Boundary: 1, BoundaryEpoch: 1, ReadAt: readAt, Status: 200, Phase: contracts.RepairPhaseObject,
		Body: json.RawMessage(`{"id":7,"status":"completed"}`),
	})
}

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

func TestAWorkflowJobMessageIsAcknowledgedNotParked(t *testing.T) {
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

func checkRunBody(id int64, conclusion string) string {
	return checkRunBodyAt(id, "abc123", conclusion)
}

func checkRunBodyAt(id int64, head, conclusion string) string {
	return fmt.Sprintf(`{"action":"completed","check_run":{"id":%d,"head_sha":%q,"name":"build","status":"completed",`+
		`"conclusion":%q,"started_at":"2026-12-19T05:00:00Z","completed_at":"2026-12-19T05:01:00Z",`+
		`"html_url":"https://github.com/octo-org/octo-repo/runs/%d","app":{"id":15368,"slug":"github-actions"},`+
		`"check_suite":{"id":77},"output":{"title":"done","summary":"all good"}},`+
		`"repository":{"id":1,"full_name":"octo-org/octo-repo"}}`, id, head, conclusion, id)
}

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
// for the issue. The marks are cleared once the marking of the intake's bind has ended, so its mark
// is not read as the first delivery's.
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
	awaitOpenHeadsMarked(t, func() []map[string]any { return loggedRecords(r.logs) }, ciLines, 1)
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
	if err := r.js.DeleteStream(testnatsstream.NotificationsStream); err != nil {
		t.Fatalf("delete %s, so no bind can read it: %v", testnatsstream.NotificationsStream, err)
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

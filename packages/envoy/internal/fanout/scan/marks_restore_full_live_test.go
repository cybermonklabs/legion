//go:build natslive

package scan_test

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// fullMarksBytes is the test byte limit of envoy_session_marks in the full-bucket cases.
const fullMarksBytes = 64 << 10

// rolesFenceBytes is the most the role service's put takes of the room: with a roles-fence of
// about 62 KB the owner's requests on its pinned connection through testnats.Proxy went unanswered
// for minutes, so the filler keys take the rest.
const rolesFenceBytes = 4 << 10

// fillMarksAfterRestore fills envoy_session_marks once the restore's reconcile-gen put has
// landed: the role service's roles-fence put, of up to rolesFenceBytes, then filler keys until the
// limit refuses one byte more, whose sequences it answers, the kilobyte keys first.
func (w *marksWorld) fillMarksAfterRestore(t *testing.T) []uint64 {
	t.Helper()
	stream := "KV_" + native.MarksBucket
	status, err := w.ops.Leader(stream).StreamStatus(testnats.Context(t), stream, "")
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	if room := min(int(fullMarksBytes)-int(status.Bytes)-1<<10, rolesFenceBytes); room > 0 {
		fanouttest.PutRolesFence(t, w.ops, room)
	}
	return w.fillMarks(t)
}

// raiseMarksLimit raises envoy_session_marks' byte limit, as the operator frees the bucket.
func (w *marksWorld) raiseMarksLimit(t *testing.T) {
	t.Helper()
	stream := "KV_" + native.MarksBucket
	js := w.ops.JetStream(stream)
	s, err := js.Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	config := s.CachedInfo().Config
	config.MaxBytes = 16 * fullMarksBytes
	if _, err := js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatalf("raise %s's byte limit: %v", stream, err)
	}
}

// fenceHeldStore is a marks store whose fanout-fence puts wait, once armed, until the test
// releases its hold. A put the restore's writer hold drops draws no answer and holds its writer
// until its request bound, so the test lifts that hold at once and holds the reconcile's fence put
// instead while it fills the bucket.
type fenceHeldStore struct {
	scan.MarkStore
	armed *atomic.Bool
	hold  *seamHold
}

func (s fenceHeldStore) PutFence(ctx context.Context) (uint64, error) {
	if s.armed.Load() {
		s.hold.wait()
	}
	return s.MarkStore.PutFence(ctx)
}

// withFenceHeld sets cfg's marks store to hold the fence put once armed is set, until fill
// releases it.
func withFenceHeld(t *testing.T, cfg *scan.Config) (armed *atomic.Bool, fill *seamHold) {
	armed, fill = new(atomic.Bool), newSeamHold(t)
	cfg.MarksHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore {
		return fenceHeldStore{MarkStore: s, armed: armed, hold: fill}
	}
	return armed, fill
}

// After a repair of envoy_session_marks, a bucket that the role service's put has filled refuses
// the reconcile's fanout-fence put: the gate stays shut and the partition holds only its mark work.
// A mark is answered refused: full, an end put under the gate is not taken, the marked session's
// copies are still stored and its checkpoint moves, no context of it retires, and the held series
// reads the fence. The fence is put again with a backoff from one second, not once each re-wake
// interval, so once the limit is raised the gate opens within seconds and the held decisions apply:
// the end applies and the owner's retry of the refused mark is applied. Where the fence lands and
// a forward write does not, even once the reconcile's delete has freed a record's bytes, the delete
// comes first, the forward write is put again with a backoff while the gate stays shut, copies go
// on and the series reads reconcile_put, and it lands within seconds of the raise.
func TestAFullBucketHoldsOnlyThePartitionsMarkWork(t *testing.T) {
	t.Parallel()
	t.Run("the fence put refused", fenceRefusedForRoom)
	t.Run("a forward write refused", forwardRefusedForRoom)
}

// probeStreamLeader logs, from the operator's connection every 250 ms until its stop, the cluster
// leader STREAM.INFO of stream answers, or the error, whenever either changes, and every 2 s.
func probeStreamLeader(w *marksWorld, stream string) func() {
	js := w.ops.JetStream(stream)
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		last, lastAt := "", time.Time{}
		for {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			start := time.Now()
			s, err := js.Stream(ctx, stream)
			cancel()
			state := ""
			switch {
			case err != nil:
				state = "error: " + err.Error()
			case s.CachedInfo().Cluster == nil:
				state = "no cluster info"
			default:
				c := s.CachedInfo().Cluster
				state = fmt.Sprintf("leader=%q replicas=%d", c.Leader, len(c.Replicas))
			}
			if state != last || time.Since(lastAt) > 2*time.Second {
				fmt.Fprintf(os.Stderr, "PROBE-LEADER %s %s %s (took %s)\n", start.Format("15:04:05.000"), stream, state, time.Since(start).Round(time.Millisecond))
				last, lastAt = state, time.Now()
			}
			select {
			case <-done:
				return
			case <-time.After(250 * time.Millisecond):
			}
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}

// fenceRefusedForRoom is the row of the refused fanout-fence put.
func fenceRefusedForRoom(t *testing.T) {
	w := startMarksWorld(t, fanouttest.Options{MarksMaxBytes: fullMarksBytes})
	t.Cleanup(probeStreamLeader(w, "KV_"+native.MarksBucket))
	marked, refused := w.sessionIn(t, "ses_full_marked", 0), w.sessionIn(t, "ses_full_refused", 0)
	c := w.owned(t, marked, ctxN(1), 1)
	w.owned(t, refused, ctxN(1), 1)
	w.listedRecord(t, marked)
	mc := marksOn()
	mc.RewakeInterval = 3 * time.Minute
	cfg := w.marksConfig("fanout-a", mc)
	armed, fill := withFenceHeld(t, &cfg)
	a := w.activate(t, 0, cfg, 0)
	awaitGate(t, a.Partition)
	snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)

	armed.Store(true)
	fmt.Fprintf(os.Stderr, "PROBE-TEST %s restore begins\n", time.Now().Format("15:04:05.000"))
	fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{a.proxy}, MarksAlone: true}).Lift()
	fmt.Fprintf(os.Stderr, "PROBE-TEST %s restore lifted\n", time.Now().Format("15:04:05.000"))
	marks := w.streamIdentity(t, "KV_"+native.MarksBucket)
	w.fillMarksAfterRestore(t)
	fill.Release()
	fence := scan.ReconcileHold{Step: "fence"}
	testwait.Until(t, "the held series to read the refused fence put", func() ([]scan.ReconcileHold, bool) {
		held := a.MarkStats().ReconcileHeld
		return held, slices.Contains(held, fence)
	})

	if answer := w.markAnswered(t, refused, 1, 1); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
		t.Fatalf("a mark under the gate over the full bucket is answered %+v, want refused: full", answer)
	}
	w.putOwnerEnd(t, marked, native.MarkEndCaseA, 1, 1)
	mail := w.directMail(t, marked)
	w.awaitMailboxCopies(t, c, 1)
	w.awaitCheckpoint(t, 0, mail)
	w.requireNoEndAnswer(t, "under the gate", marked, ownerEndKey(t, marked), time.Second)
	w.requireStanding(t, "under the gate", marked, 1)
	if requested := w.retirementsOf(t, marked); len(requested) > 0 {
		t.Errorf("under the gate the owner requested the retirement of %v, want none", requested)
	}
	if held := a.MarkStats().ReconcileHeld; !slices.Contains(held, fence) {
		t.Errorf("under the gate the held series reads %+v, want the fence held", held)
	}

	w.raiseMarksLimit(t)
	raised := time.Now()
	testwait.Until(t, "marks-reconciled to name envoy_session_marks' identity "+marks, func() (native.MarksReconciled, bool) {
		m, ok := w.reconciled(t)
		return m, ok && m.MarksStreamID == marks
	})
	if took := time.Since(raised); took > 15*time.Second {
		t.Errorf("the gate opened %s after the limit was raised, want within the reconcile's backoff", took)
	}
	awaitGate(t, a.Partition)
	if answer := w.awaitEndAnswer(t, marked, ownerEndKey(t, marked)); !endedBy(answer, native.MarkEndCaseA, 1) {
		t.Errorf("once the gate opened the end is answered %+v, want ended (a) at N 1", answer)
	}
	if answer := w.markAnswered(t, refused, 1, 1); answer.Applied == nil {
		t.Errorf("once the gate opened the owner's retry is answered %+v, want applied", answer)
	}
	if held := a.MarkStats().ReconcileHeld; slices.Contains(held, fence) {
		t.Errorf("once the gate opened the held series reads %+v, want the fence no longer held", held)
	}
}

// bigRecord is sid's record of N n with 64 project keys of the longest form and a 256-byte title,
// larger than the kilobyte filler key freeing room for the reconcile's small puts.
func bigRecord(notifications string, n, seq uint64) native.MarkRecord {
	rec := standingRecord(notifications, n, seq)
	projects := make([]string, 64)
	for i := range projects {
		projects[i] = fmt.Sprintf("P%09d", i)
	}
	rec.StoredVisibility = &native.Visibility{Known: true, Projects: projects}
	rec.Title = new(strings.Repeat("t", 256))
	return rec
}

// forwardRefusedForRoom is the row of a forward write refused for room beside a record to delete.
func forwardRefusedForRoom(t *testing.T) {
	w := startMarksWorld(t, fanouttest.Options{MarksMaxBytes: fullMarksBytes})
	gone, raised := w.sessionIn(t, "ses_full_gone", 0), w.sessionIn(t, "ses_full_forward", 0)
	c := w.owned(t, raised, ctxN(1), 1)
	w.owned(t, gone, ctxN(1), 1)
	mc := marksOn()
	mc.RewakeInterval = 3 * time.Minute
	cfg := w.marksConfig("fanout-a", mc)
	armed, fill := withFenceHeld(t, &cfg)
	a := w.activate(t, 0, cfg, 0)
	awaitGate(t, a.Partition)
	w.putMarkRecord(t, gone, standingRecord(w.notifications, 1, 1))
	w.listedRecord(t, raised)
	snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
	w.deleteKey(t, native.MarksBucket, native.MarkRecordKeyPrefix+gone)
	big := bigRecord(w.notifications, 2, 2)
	big.Version = 2
	w.putCopy(t, raised, native.MarkCopy{Record: &big})

	armed.Store(true)
	fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{a.proxy}, MarksAlone: true}).Lift()
	marks := w.streamIdentity(t, "KV_"+native.MarksBucket)
	filler := w.fillMarksAfterRestore(t)
	w.freeMarks(t, filler[:1])
	fill.Release()
	forward := scan.ReconcileHold{Step: "reconcile_put"}
	testwait.Until(t, "the delete, and the held series to read the refused forward write", func() ([]scan.ReconcileHold, bool) {
		held := a.MarkStats().ReconcileHeld
		_, _, kept := w.record(t, gone)
		return held, !kept && slices.Contains(held, forward)
	})
	if rec, _, ok := w.record(t, raised); !ok || rec.N != 1 {
		t.Fatalf("while the forward write is refused the record reads %+v (found %t), want the restored N 1", rec, ok)
	}
	if m, ok := w.reconciled(t); ok && m.MarksStreamID == marks {
		t.Fatalf("while the forward write is refused marks-reconciled names the new identity: %+v", m)
	}
	mail := w.directMail(t, raised)
	w.awaitMailboxCopies(t, c, 1)
	w.awaitCheckpoint(t, 0, mail)

	w.raiseMarksLimit(t)
	raisedAt := time.Now()
	w.awaitRecord(t, raised, 2)
	if took := time.Since(raisedAt); took > 15*time.Second {
		t.Errorf("the forward write landed %s after the limit was raised, want within the reconcile's backoff", took)
	}
	w.awaitReconciled(t, a.Partition, marks)
}

// fullAbsenceBound is the absence bound of the full-bucket row of a session marked after the
// backup: long enough for that session's mark to apply first, short enough for the row's span.
const fullAbsenceBound = 5 * time.Second

// A session marked after the backup that a repair of envoy_session_marks came from, its record
// absent from the restored bucket and fan-out's view keeping its mark standing, keeps its contexts
// while the reconcile's fanout-fence put is refused for room, past the absence bound with no
// presence: no absence retirement of it is requested while the gate is shut.
func TestAFullBucketHoldsOnlyThePartitionsMarkWorkOfASessionMarkedAfterTheBackup(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{MarksMaxBytes: fullMarksBytes})
	after := w.sessionIn(t, "ses_full_after", 0)
	mc := marksOn()
	mc.RewakeInterval = 3 * time.Minute
	cfg := w.marksConfig("fanout-a", mc)
	cfg.AbsenceBound = fullAbsenceBound
	armed, fill := withFenceHeld(t, &cfg)
	a := w.activate(t, 0, cfg, 0)
	awaitGate(t, a.Partition)
	snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
	c := w.owned(t, after, ctxN(1), 1)
	w.awaitRegistered(t, c)
	if answer := w.markAnswered(t, after, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark of the session marked after the backup is answered %+v, want applied", answer)
	}

	armed.Store(true)
	fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{a.proxy}, MarksAlone: true}).Lift()
	w.fillMarksAfterRestore(t)
	fill.Release()
	fence := scan.ReconcileHold{Step: "fence"}
	testwait.Until(t, "the held series to read the refused fence put", func() ([]scan.ReconcileHold, bool) {
		held := a.MarkStats().ReconcileHeld
		return held, slices.Contains(held, fence)
	})
	if _, _, ok := w.record(t, after); ok {
		t.Fatalf("after the restore %s's record stands, want it absent: the backup was taken before its mark", after)
	}
	for until := time.Now().Add(3 * fullAbsenceBound); time.Now().Before(until); time.Sleep(200 * time.Millisecond) {
		if requested := w.retirementsOf(t, after); len(requested) > 0 {
			t.Fatalf("while the fence put is refused the owner requested the retirement of %s's contexts %v, want none", after, requested)
		}
	}
	if held := a.MarkStats().ReconcileHeld; !slices.Contains(held, fence) {
		t.Errorf("past the absence bound the held series reads %+v, want the fence still held", held)
	}
}

//go:build natslive

package scan_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// requireNeverApplied fails the test where the owner's lane holds an applied answer to a mark of
// sid.
func (w *marksWorld) requireNeverApplied(t *testing.T, what, sid string) {
	t.Helper()
	for _, m := range w.lane(t) {
		if a := m.msg.MarkAnswer; a != nil && a.Session == sid && a.Applied != nil {
			t.Errorf("%s: the owner's lane holds %+v, want no mark of %s answered applied", what, *a, sid)
		}
	}
}

// A written-back create is ended by its owner's end of its N. The owner's end (a) of the pending N
// stored before the next owner's replay of the crashed create: the record is written ended by it at
// the revision read, 0, and the deposed create is refused. A create refused for room, its copy key
// purged and refused: full answered, whose retry wrote the copy again with its record put in flight
// when the partition was taken over past the batch bound, with its owner's end (a) stored: the
// takeover's reconcile writes the retry's copy back and sets the view pending, the stored end (a)
// decides it, and where the deposed create lands at revision 0 before the new owner's fenced write,
// that write is refused and the leader read that follows writes the deposed record ended by (a) at
// the revision read, the retry answered ended and no mark ever answered applied. And, with no end,
// the deposed owner held before its write-back of a create its record write refused for room, the
// partition taken over, room freed and the owner's retry applied by the new owner: once released,
// the deposed owner's purge of the copy key is refused, and the copy stays the applied record's
// (CR43).
func TestAWrittenBackCreateEndedByItsOwnersEnd(t *testing.T) {
	t.Parallel()

	t.Run("the owner's end (a) stored before the replay", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_ended_create_replay", 0)
		late, _ := w.crashedBelow(t, "fanout-a", w.owned(t, sid, ctxN(1), 1), 1, 1)
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
		_, seam := w.startOwner(t, "fanout-b", 0)
		rec := w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
		if rec.N != 1 || rec.PublicationID != late.PublicationID || rec.Source != late.Source {
			t.Errorf("the ended record is %+v, want the crashed create of N 1 ended by the end (a)", rec)
		}
		if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseA, 1) {
			t.Errorf("the end is answered %+v, want ended (a) at N 1", answer)
		}
		requireCallWithin(t, "the end (a) of the written-back create", seam, scan.PendingCall{Sid: sid, End: true}, 5*time.Second)
		_, revision, _ := w.record(t, sid)
		if err := w.latePut(t, sid, late, 0); err == nil {
			t.Errorf("the deposed create landed over the ended record, want it refused")
		}
		if _, now, ok := w.record(t, sid); !ok || now != revision {
			t.Errorf("after the deposed create the record is at %d (found %t), want the ended record at %d", now, ok, revision)
		}
		w.requireNeverApplied(t, "the end (a) before the replay", sid)
	})

	t.Run("a retried create refused for room whose deposed twin lands before the fenced end", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{MarksMaxBytes: 64 << 10})
		sid := w.sessionIn(t, "ses_ended_create_twin", 0)
		w.owned(t, sid, ctxN(1), 1)
		first, _ := w.startOwner(t, "fanout-a", 0)
		filler := w.fillMarks(t)
		id, p := w.mark(t, sid, 1, 1)
		if answer := w.awaitAnswer(t, sid, id); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
			t.Fatalf("the create over a full bucket is answered %+v, want refused: full", answer)
		}
		if c, ok := w.copyOf(t, sid); ok {
			t.Fatalf("after the refusal the copy is %+v, want the create's copy key purged", c)
		}
		w.freeMarks(t, filler)
		// Past the checkpoint the next owner does not decide the refused create again, which would
		// race the ends step for the written-back view and settle it by its own put.
		w.awaitCheckpoint(t, 0, p)
		first.stop()
		retry := w.plantDeposed(t, sid, 1, 1)
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)

		hooks := fanouttest.NewMarkHooks()
		fenced := hooks.HoldRecordWrite(sid)
		taken, seam := w.startOwnerWith(t, "fanout-b", func(cfg *scan.Config) { cfg.Marks.StoreHooks = hooks.Hooks() })
		testwait.Receive(t, "the fenced write of the record ended by (a) to be held", fenced.Held())
		if wb, ok := taken.MarkPending(sid).(marks.PendingWrittenBack); !ok || wb.Mark.N != 1 || wb.Revision != 0 {
			t.Errorf("while the end's write is held the view is pending on %T %+v (view %T), want the retry's create written back at revision 0", taken.MarkPending(sid), taken.MarkPending(sid), taken.MarkView(sid))
		}
		if err := w.latePut(t, sid, retry, 0); err != nil {
			t.Fatalf("the deposed create, with no record standing: %v", err)
		}
		_, landed, _ := w.record(t, sid)
		fenced.Release()
		rec := w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
		if _, revision, _ := w.record(t, sid); revision <= landed || rec.Version != retry.Version+1 {
			t.Errorf("the ended record is %+v at %d, want the deposed create landed at %d ended by (a) over it", rec, revision, landed)
		}
		if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseA, 1) {
			t.Errorf("the end is answered %+v, want ended (a) at N 1", answer)
		}
		requireCallWithin(t, "the end (a) over the deposed create", seam, scan.PendingCall{Sid: sid, End: true}, 5*time.Second)
		if answer := w.markAnswered(t, sid, 1, 1); answer.Ended == nil || answer.Ended.Case != native.MarkEndCaseA || answer.Ended.N != 1 {
			t.Errorf("the owner's retry is answered %+v, want ended (a) at N 1", answer)
		}
		w.requireNeverApplied(t, "the deposed twin", sid)
	})

	t.Run("the deposed owner's write-back released after the new owner applied the retry", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{MarksMaxBytes: 64 << 10})
		sid := w.sessionIn(t, "ses_ended_create_purge", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		hooks := fanouttest.NewMarkHooks()
		back := hooks.HoldBeforeWriteBack(sid)
		marksCfg := marksOn()
		marksCfg.StoreHooks = hooks.Hooks()
		cfg := w.marksConfig("fanout-a", marksCfg)
		cfg.Clock = clocktest.New(time.Now())
		deposed := w.activate(t, 0, cfg, 0)
		awaitGate(t, deposed.Partition)
		w.awaitRegistered(t, c)
		filler := w.fillMarks(t)
		w.mark(t, sid, 1, 1)
		testwait.Receive(t, "the deposed owner held before its write-back of the refused create", back.Held())

		w.startOwner(t, "fanout-b", 0)
		w.freeMarks(t, filler)
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the owner's retry is answered %+v, want applied by the new owner", answer)
		}
		rec := w.awaitRecord(t, sid, 1)
		testwait.Until(t, "the copy to hold the applied record", func() (native.MarkCopy, bool) {
			got, ok := w.copyOf(t, sid)
			return got, ok && got.Record != nil && sameMark(*got.Record, rec) && got.Pending == nil
		})
		back.Release()
		time.Sleep(time.Second)
		if got, ok := w.copyOf(t, sid); !ok || got.Record == nil || !sameMark(*got.Record, rec) {
			t.Errorf("after the deposed owner's write-back the copy is %+v (found %t), want the applied record's copy left standing", got, ok)
		}
		if got, _, ok := w.record(t, sid); !ok || !sameMark(got, rec) {
			t.Errorf("after the deposed owner's write-back the record is %+v (found %t), want the applied record", got, ok)
		}
	})
}

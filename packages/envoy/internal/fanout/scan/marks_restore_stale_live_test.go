//go:build natslive

package scan_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A deposed owner, still running after a takeover, cannot lower the copy's version or write a
// record over the new owner's. Its copy batch of a session the new owner has not written, sent
// before the takeover and held in transit until the takeover's owner-key write, is refused on the
// owner key it names, and it sends no record put; and where its create's copy landed before the
// takeover and its record put was held, the new owner's replay and then the owner's end (a) of that
// N apply copy first, and the held put, released, is refused, the record ended (a) at its copy's
// version. Neither leaves a live copy with no record, or a record older than its copy (CR2).
func TestAStaleOwnerCannotLowerTheCopysVersion(t *testing.T) {
	t.Parallel()

	t.Run("the deposed copy put of a session the new owner has not written", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_stale_unwritten", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
		awaitGate(t, a.Partition)
		w.awaitRegistered(t, c)
		// The takeover stops the deposed owner, whose store then sends nothing, so the batch is held in
		// transit rather than the owner before its write.
		batch := a.proxy.Withhold("$KV."+native.FanoutBucket+"."+native.MarkCopyKeyPrefix+sid, "Nats-Batch-Commit")
		records := a.proxy.RecordPublishes("$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix + sid)
		id, _ := w.mark(t, sid, 1, 1)
		requireHeldWithin(t, batch, "the deposed owner's copy batch commit of "+sid)

		taking := newSeamHold(t)
		next := w.marksConfig("fanout-b", marksOn())
		next.MarksHooks.BeforeMarkDecision = func(s string) {
			if s == sid {
				taking.wait()
			}
		}
		b := w.activate(t, 0, next, 0)
		batch.Release()
		awaitWithin(t, 10*time.Second, nil, 0, "the deposed owner to stop on its refused copy batch", func() (error, bool) {
			err := a.Err()
			return err, err != nil
		})
		time.Sleep(time.Second)
		if c, ok := w.copyOf(t, sid); ok {
			t.Errorf("after the deposed copy batch the copy is %+v, want none: the batch refused", c)
		}
		if got := records.Publishes(); len(got) > 0 {
			t.Errorf("after its refused copy batch the deposed owner sent the record puts %+v, want none", got)
		}
		if rec, _, ok := w.record(t, sid); ok {
			t.Errorf("after the deposed copy batch the record is %+v, want none", rec)
		}

		awaitGate(t, b.Partition)
		taking.Release()
		if answer := w.awaitAnswer(t, sid, id); answer.Applied == nil {
			t.Errorf("the new owner's replay of the mark is answered %+v, want applied", answer)
		}
		rec := w.awaitRecord(t, sid, 1)
		if c, ok := w.copyOf(t, sid); !ok || c.Record == nil || !sameMark(*c.Record, rec) || c.Pending != nil {
			t.Errorf("after the new owner's replay the copy is %+v (found %t), want the copy of its record %+v", c, ok, rec)
		}
	})

	t.Run("a deposed create's copy landed before the takeover", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_stale_created", 0)
		w.owned(t, sid, ctxN(1), 1)
		a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
		awaitGate(t, a.Partition)
		create := a.proxy.Withhold("$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+sid, "")
		w.mark(t, sid, 1, 1)
		requireHeldWithin(t, create, "the deposed create's record put of "+sid)
		if c, ok := w.copyOf(t, sid); !ok || c.Record == nil || c.Record.N != 1 {
			t.Fatalf("with its record put held the deposed create's copy is %+v (found %t), want the create of N 1", c, ok)
		}

		awaitGate(t, w.activate(t, 0, w.marksConfig("fanout-b", marksOn()), 0).Partition)
		w.awaitRecord(t, sid, 1)
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
		ended := w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
		_, endedAt, _ := w.record(t, sid)
		create.Release()
		time.Sleep(time.Second)
		rec, revision, ok := w.record(t, sid)
		if !ok || revision != endedAt || !sameMark(rec, ended) || rec.Ended == nil || rec.Ended.Case != native.MarkEndCaseA || rec.Ended.N != 1 {
			t.Errorf("after the deposed record put the record is %+v at %d (found %t), want the record ended (a) at N 1 at %d: the put refused", rec, revision, ok, endedAt)
		}
		if c, ok := w.copyOf(t, sid); !ok || c.Record == nil || !sameMark(*c.Record, rec) || c.Record.Version != rec.Version || c.Pending != nil {
			t.Errorf("after the deposed record put the copy is %+v (found %t), want the ended record's copy at its version %d", c, ok, rec.Version)
		}
	})
}

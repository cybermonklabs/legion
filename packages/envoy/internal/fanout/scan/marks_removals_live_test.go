//go:build natslive

// The removals of the ends: an end key goes EndKeyKeep after fan-out's answer to it, a record an
// end (a) or (b) ended at the later of EndKeyKeep after the write that ended it and its end key's
// delete, a record ended by (c) or (m) a stream's age after its end, each leaving a tombstone of its
// own case and N, and a tombstone TombstoneKeep after its record's deletion.

package scan_test

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// removalsKeep is each keep in these tests.
const removalsKeep = 5 * time.Second

// removalsConfig is holder's configuration with each keep removalsKeep.
func (w *marksWorld) removalsConfig(holder string) scan.Config {
	marks := marksOn()
	marks.EndKeyKeep, marks.EndedStreamAge, marks.TombstoneKeep = removalsKeep, removalsKeep, removalsKeep
	return w.marksConfig(holder, marks)
}

// awaitTombstone waits until sid's record is gone and its copy is a tombstone, and returns it.
func (w *marksWorld) awaitTombstone(t *testing.T, sid string) native.MarkTombstone {
	t.Helper()
	return testwait.Until(t, "the tombstone of "+sid, func() (native.MarkTombstone, bool) {
		if _, _, ok := w.record(t, sid); ok {
			return native.MarkTombstone{}, false
		}
		c, ok := w.copyOf(t, sid)
		if !ok || c.Tombstone == nil {
			return native.MarkTombstone{}, false
		}
		return *c.Tombstone, true
	})
}

// An end key put while fan-out is stopped, and so answered late, goes EndKeyKeep after fan-out's
// answer to it, not after its own write. With envoy_fanout restored from before the end's answered
// key, the end key, still standing, is answered again and goes EndKeyKeep after that answer.
func TestTheEndKeyKeepCountsFromTheAnswer(t *testing.T) {
	t.Parallel()
	t.Run("an end key answered late", endKeyAnsweredLate)
	t.Run("envoy_fanout restored without the later answered key", endKeyAnsweredAgainAfterARestore)
}

// endKeyAnsweredLate is the end key put while fan-out is stopped.
func endKeyAnsweredLate(t *testing.T) {
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_keep_answer", 0)
	w.owned(t, sid, ctxN(1), 1)
	a := w.activate(t, 0, w.removalsConfig("fanout-a"), 0)
	awaitGate(t, a.Partition)
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	a.stop()
	seq := w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	time.Sleep(removalsKeep + time.Second)
	w.startMarked(t, w.removalsConfig("fanout-b"))
	w.awaitEndAnswer(t, sid, ownerEndKey(t, sid))
	answered := time.Now()
	time.Sleep(removalsKeep - 2*time.Second)
	if !w.endKeyStands(t, seq) {
		t.Fatalf("the end key is gone %s after its answer, before EndKeyKeep %s counted from the answer", time.Since(answered), removalsKeep)
	}
	w.awaitEndKeyGone(t, "the end key's delete EndKeyKeep after its answer", seq)
}

// endKeyAnsweredAgainAfterARestore is envoy_fanout restored from a backup taken before the end's
// answer, and so without its answered key, while the end key stands. The answer again carries the
// first answer's message id, so within the bus stream's duplicate window the stream keeps the one
// answer: the answer again shows as the end's answered key written anew, its answered_at after the
// restart.
func endKeyAnsweredAgainAfterARestore(t *testing.T) {
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_keep_restored", 0)
	w.owned(t, sid, ctxN(1), 1)
	a := w.activate(t, 0, w.removalsConfig("fanout-a"), 0)
	awaitGate(t, a.Partition)
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	snap := fanouttest.SnapshotBucket(t, w.ops, native.FanoutBucket)
	seq := w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	w.awaitEndAnswer(t, sid, ownerEndKey(t, sid))
	a.crash()
	identity := id.New()
	fanouttest.RestoreBucket(t, w.ops, native.FanoutBucket, snap, 1, identity, "restore-fanout-"+identity)
	akey := answeredKeyOf(ownerEndKey(t, sid))
	if _, ok := w.fanoutKey(t, akey); ok {
		t.Fatalf("the restore brought back %s, want the backup's envoy_fanout without it", akey)
	}

	restarted := time.Now()
	w.startMarked(t, w.removalsConfig("fanout-b"))
	value := testwait.Until(t, "the end key answered again", func() ([]byte, bool) { return w.fanoutKey(t, akey) })
	again, err := native.DecodeEndAnswered(value)
	if err != nil {
		t.Fatalf("decode %s: %v", akey, err)
	}
	if again.AnsweredAt.Before(restarted) || again.EndSeq != seq {
		t.Fatalf("%s reads %+v, want the end at %d answered again after the restart at %s", akey, again, seq, restarted)
	}
	time.Sleep(time.Until(again.AnsweredAt.Add(removalsKeep - 2*time.Second)))
	if !w.endKeyStands(t, seq) {
		t.Fatalf("the end key is gone %s after its answer again, before EndKeyKeep %s counted from that answer", time.Since(again.AnsweredAt), removalsKeep)
	}
	w.awaitEndKeyGone(t, "the end key's delete EndKeyKeep after its answer again", seq)
}

// A record ended by (c) goes a stream's age after its end's write, its copy turned into a tombstone
// of its own case (c) and N first.
func TestACOrMRecordGoesAStreamsAgeAfterItsEnd(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_c_goes", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	w.startMarked(t, w.removalsConfig("fanout-a"))
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	c.Retire()
	w.awaitEndC(t, sid, 1)
	ended := time.Now()
	tomb := w.awaitTombstone(t, sid)
	if took := time.Since(ended); took < removalsKeep-time.Second {
		t.Errorf("the record ended (c) went %s after its end, before the stream's age %s", took, removalsKeep)
	}
	if tomb.Case != native.MarkEndCaseC || tomb.N != 1 || tomb.BindingGeneration != 1 {
		t.Errorf("the tombstone is %+v, want case (c) at N 1 of binding 1, the ended record's own", tomb)
	}
}

// A record an end (a) or (b) ended goes at the later of EndKeyKeep after the write that ended it
// and fan-out's delete of that end's key, never before the key, its copy turned into a tombstone of
// its own case and N; the tombstone goes TombstoneKeep after the record's deletion. Where the end's
// answer comes well after the write, the record waits past its own clock for its key's delete; and
// after a restore of envoy_session_ends that lost an .op key and purged its answered key, the
// record still goes at its own clock; while after a restore of envoy_session_ends that brings back
// the answered end key that ended it, the record waits for that key's delete.
func TestAnEndedRecordGoesAtTheLaterOfItsClockAndItsKey(t *testing.T) {
	t.Parallel()
	t.Run("its clock and its key", endedRecordGoesAtItsClockAndKey)
}

func TestAnEndedRecordGoesAtTheLaterOfItsClockAndItsKeyAnsweredAfterItsClock(t *testing.T) {
	t.Parallel()
	t.Run("its key answered after its clock", endedRecordWaitsForALateAnswer)
}

func TestAnEndedRecordGoesAtTheLaterOfItsClockAndItsKeyOfAnOpKeyARestoreLost(t *testing.T) {
	t.Parallel()
	t.Run("an .op key a restore lost", endedRecordOfALostOpKey)
}

func TestAnEndedRecordGoesAtTheLaterOfItsClockAndItsKeyARestoreBroughtBack(t *testing.T) {
	t.Parallel()
	t.Run("an answered end key a restore brought back", endedRecordWaitsForARestoredKey)
}

// endedRecordGoesAtItsClockAndKey is a record an end (a) ended and answered at once.
func endedRecordGoesAtItsClockAndKey(t *testing.T) {
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_a_goes", 0)
	w.owned(t, sid, ctxN(1), 1)
	w.startMarked(t, w.removalsConfig("fanout-a"))
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	seq := w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
	tomb := testwait.Until(t, "the ended record's delete", func() (native.MarkTombstone, bool) {
		if _, _, ok := w.record(t, sid); ok {
			return native.MarkTombstone{}, false
		}
		if w.endKeyStands(t, seq) {
			t.Fatalf("the ended record went while its end key at %d stands", seq)
		}
		c, ok := w.copyOf(t, sid)
		if !ok || c.Tombstone == nil {
			return native.MarkTombstone{}, false
		}
		return *c.Tombstone, true
	})
	if tomb.Case != native.MarkEndCaseA || tomb.N != 1 {
		t.Errorf("the tombstone is %+v, want case (a) at N 1, the ended record's own", tomb)
	}
	testwait.Until(t, "the tombstone's purge TombstoneKeep after the delete", func() (bool, bool) {
		_, ok := w.copyOf(t, sid)
		return ok, !ok
	})
}

// lateAnswer is how long the end's answer waits for its acknowledgement in
// endedRecordWaitsForALateAnswer.
const lateAnswer = 3 * time.Second

// endedRecordWaitsForALateAnswer has the end's answer acknowledged lateAnswer after it is stored,
// so its answered_at, from which its end key's keep counts, comes well after the write that ended
// the record: the record passes its own clock first and stays until the key's delete.
func endedRecordWaitsForALateAnswer(t *testing.T) {
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_a_late_answer", 0)
	w.owned(t, sid, ctxN(1), 1)
	p, proxy := w.startVia(t, w.removalsConfig("fanout-a"), nil)
	awaitGate(t, p)
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	slow := proxy.SlowAnswers(native.OwnerWakePrefix+nativeaccounts.RigOwner, native.LaneKindEndAnswer, 1, lateAnswer)
	seq := w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
	testwait.Receive(t, "the end's answer acknowledged late", slow.Lost())
	testwait.Until(t, "the ended record's delete after its end key's", func() (bool, bool) {
		if _, _, ok := w.record(t, sid); ok {
			return false, false
		}
		if w.endKeyStands(t, seq) {
			t.Fatalf("the ended record went while its end key at %d stands, whose keep counts from the answer %s after the write", seq, lateAnswer)
		}
		return true, true
	})
}

// endedRecordOfALostOpKey ends the record by an operator's .op end (b), stops fan-out, and restores
// envoy_session_ends from a backup taken before that key was put: at the restart the key reads
// absent, partition 0 purges its answered key, of the earlier identity, and the record still goes
// at its own clock, EndKeyKeep after the write that ended it, neither earlier nor held past it.
func endedRecordOfALostOpKey(t *testing.T) {
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_lost_op", 0)
	w.owned(t, sid, ctxN(1), 1)
	a := w.activate(t, 0, w.removalsConfig("fanout-a"), 0)
	awaitGate(t, a.Partition)
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	snap := fanouttest.SnapshotBucket(t, w.ops, native.EndsBucket)
	w.putOpEnd(t, sid, 1, 2)
	rec := w.awaitEnded(t, sid, native.MarkEndCaseB, 2)
	_, revision, _ := w.record(t, sid)
	written := w.messageTime(t, "KV_"+native.MarksBucket, revision)
	akey := native.AnsweredKeyPrefix + strings.TrimPrefix(opEndKey(t, sid), native.EndKeyPrefix)
	testwait.Until(t, "the .op end's answered key", func() (bool, bool) {
		_, ok := w.fanoutKey(t, akey)
		return ok, ok
	})
	a.stop()
	identity := id.New()
	fanouttest.RestoreBucket(t, w.ops, native.EndsBucket, snap, 1, identity, "restore-ends-"+identity)
	w.startMarked(t, w.removalsConfig("fanout-b"))
	testwait.Until(t, "partition 0's purge of the lost .op key's answered key", func() (bool, bool) {
		_, ok := w.fanoutKey(t, akey)
		return ok, !ok
	})
	testwait.Until(t, "the delete of the lost .op key's record at its own clock", func() (bool, bool) {
		_, _, ok := w.record(t, sid)
		if took := time.Since(written); !ok && took < removalsKeep-500*time.Millisecond {
			t.Fatalf("the record of the lost .op key went %s after the write that ended it, before EndKeyKeep %s", took, removalsKeep)
		}
		return ok, !ok
	})
	if took := time.Since(written); took > removalsKeep+3*time.Second {
		t.Errorf("the record of the lost .op key went %s after the write that ended it, want at EndKeyKeep %s: a key that reads absent holds it no longer", took, removalsKeep)
	}
	if tomb := w.awaitTombstone(t, sid); tomb.Case != native.MarkEndCaseB || tomb.N != rec.N {
		t.Errorf("the tombstone is %+v, want case (b) at N %d, the ended record's own", tomb, rec.N)
	}
}

// endedRecordWaitsForARestoredKey ends the record by the owner's end (a), answered, then stops
// fan-out and restores envoy_session_ends from a backup holding that end key: partition 0 purges its
// answered key, of the earlier identity, fan-out answers the restored key again, and the record,
// past its own clock, goes only after that key's delete.
func endedRecordWaitsForARestoredKey(t *testing.T) {
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_restored_key", 0)
	w.owned(t, sid, ctxN(1), 1)
	a := w.activate(t, 0, w.removalsConfig("fanout-a"), 0)
	awaitGate(t, a.Partition)
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	seq := w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
	w.awaitEndAnswer(t, sid, ownerEndKey(t, sid))
	snap := fanouttest.SnapshotBucket(t, w.ops, native.EndsBucket)
	a.stop()
	first := len(w.endAnswersTo(t, sid, ownerEndKey(t, sid)))
	identity := id.New()
	fanouttest.RestoreBucket(t, w.ops, native.EndsBucket, snap, 1, identity, "restore-ends-"+identity)

	w.startMarked(t, w.removalsConfig("fanout-b"))
	testwait.Until(t, "the restored end key answered again", func() (int, bool) {
		n := len(w.endAnswersTo(t, sid, ownerEndKey(t, sid)))
		return n, n > first
	})
	testwait.Until(t, "the ended record's delete after the restored end key's", func() (bool, bool) {
		if _, _, ok := w.record(t, sid); ok {
			return false, false
		}
		if w.endKeyStands(t, seq) {
			t.Fatalf("the ended record went while the restored end key at %d stands", seq)
		}
		return true, true
	})
}

// An ended record past its keep that a mark retakes, the retake's put timing out, stays while the
// session's view is pending: no delete runs while the put is sent again, though the record's clock
// and its end key's delete have passed, and the retake's record stands once a resend is answered.
func TestAPendingRetakeStopsTheEndedRecordsDelete(t *testing.T) {
	t.Parallel()
	const keep = 2 * time.Second
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_retake_pending", 0)
	w.owned(t, sid, ctxN(1), 1)
	scripts := newPutScripts()
	loop := marksOn()
	loop.EndKeyKeep, loop.EndedStreamAge, loop.TombstoneKeep = keep, keep, keep
	cfg := w.marksConfig("fanout-a", loop)
	cfg.MarksHooks = scripts.hooks()
	p := w.startMarked(t, cfg)
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	seq := w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
	_, revision, _ := w.record(t, sid)
	unknown := store.Unknown{Err: errAnswerLost}
	script := scripts.set(sid, &putScript{write: copyOnly(unknown, nil), every: unknown})
	id, _ := w.mark(t, sid, 1, 2)
	testwait.Until(t, "the retake's view pending on its own put", func() (marks.Pending, bool) {
		pending := p.MarkPending(sid)
		_, own := pending.(marks.PendingOwnPut)
		return pending, own
	})
	w.awaitEndKeyGone(t, "the end key's delete EndKeyKeep after its answer", seq)
	time.Sleep(keep)
	if rec, now, ok := w.record(t, sid); !ok || now != revision || rec.Ended == nil {
		t.Fatalf("while the retake's put is pending the ended record is %+v at %d (found %t), want it kept at %d", rec, now, ok, revision)
	}
	if err := script.land(testnats.Context(t)); err != nil {
		t.Fatalf("land the retake's put: %v", err)
	}
	if answer := w.awaitAnswer(t, sid, id); answer.Applied == nil {
		t.Fatalf("the retake is answered %+v, want applied", answer)
	}
	w.requireStanding(t, "once the retake's resend is answered", sid, 2)
}

// A tombstone goes TombstoneKeep after its record's deletion, purged at the revision the partition
// read; a purge held at BeforeTombstonePurge, after that read, until a new binding's first mark has
// written its live copy over the tombstone is refused once released, the live copy standing beside
// the new record (CR6). A tombstone that still holds a written-back create's pending when its keep
// ends is replaced by the key that holds that pending alone, and the view stays pending (CR9). A
// deposed owner's purge, held there and released after a takeover, is refused (CR6).
func TestATombstoneGoesAfter96Hours(t *testing.T) {
	t.Parallel()
	t.Run("its keep, a purge held until a new binding's copy, and a tombstone that holds pending", tombstonesGoAtTheirKeep)
	t.Run("a deposed owner's purge held until a takeover", deposedTombstonePurge)
}

func tombstonesGoAtTheirKeep(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	gone, kept, pending := w.sessionIn(t, "ses_tomb_gone", 0), w.sessionIn(t, "ses_tomb_kept", 0), w.sessionIn(t, "ses_tomb_pending", 0)
	w.owned(t, gone, ctxN(1), 1)
	w.owned(t, kept, ctxN(2), 1)
	w.owned(t, pending, ctxN(4), 1)
	held := native.MarkTombstone{Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, Case: native.MarkEndCaseA, N: 1, DeletedAt: time.Now(), Version: 2, Term: earlierTerm}
	writtenBackCreate := writtenBack(w.notifications, 1)
	writtenBackCreate.N = 2
	w.putCopy(t, pending, native.MarkCopy{Tombstone: &held, Pending: &writtenBackCreate})
	reached, released := make(chan struct{}), make(chan struct{})
	var once sync.Once
	cfg := w.removalsConfig("fanout-a")
	cfg.MarksHooks.BeforeTombstonePurge = func(sid string) {
		if sid == kept {
			once.Do(func() { close(reached) })
			<-released
		}
	}
	p := w.startMarked(t, cfg)
	t.Cleanup(func() {
		select {
		case <-released:
		default:
			close(released)
		}
	})
	for _, sid := range []string{gone, kept} {
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer)
		}
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	}
	w.awaitTombstone(t, gone)
	deleted := time.Now()
	testwait.Until(t, "the tombstone's purge TombstoneKeep after the delete", func() (bool, bool) {
		_, ok := w.copyOf(t, gone)
		return ok, !ok
	})
	if took := time.Since(deleted); took < removalsKeep-2*time.Second {
		t.Errorf("the tombstone went %s after its record's delete, before TombstoneKeep %s", took, removalsKeep)
	}
	testwait.Receive(t, "the held tombstone's purge", reached)
	w.owned(t, kept, ctxN(3), 2)
	if answer := w.markAnswered(t, kept, 2, 1); answer.Applied == nil {
		t.Fatalf("the new binding's first mark over the tombstone is answered %+v, want applied", answer)
	}
	close(released)
	time.Sleep(time.Second)
	c, ok := w.copyOf(t, kept)
	if !ok || c.Record == nil || c.Record.BindingGeneration != 2 {
		t.Errorf("after the held purge's release the copy is %+v (found %t), want the new binding's live copy", c, ok)
	}
	w.requireStanding(t, "after the held purge's release", kept, 1)

	replaced := testwait.Until(t, "the tombstone holding pending replaced, at its keep, by the key holding pending alone", func() (native.MarkCopy, bool) {
		c, ok := w.copyOf(t, pending)
		return c, ok && c.Tombstone == nil
	})
	if replaced.Record != nil || replaced.Pending == nil || *replaced.Pending != writtenBackCreate || replaced.Version != held.Version {
		t.Errorf("past its keep the tombstone holding pending became %+v, want the key holding that pending alone at the tombstone's version %d", replaced, held.Version)
	}
	if wb, ok := p.MarkPending(pending).(marks.PendingWrittenBack); !ok || wb.Mark != writtenBackCreate {
		t.Errorf("past the keep the view of the written-back create is %+v, want it still pending on that create", p.MarkPending(pending))
	}
}

// deposedTombstonePurge holds owner A's purge of a tombstone past its keep after its read, freezes
// A's connection and deletes its liveness key, as its age would once the frozen owner renews
// nothing, so B takes the partition over, then releases the purge before the connection thaws: the
// purge reaches the stream while A still holds itself the owner, the owner key's condition in A's
// batch refuses it, and the tombstone stands as B keeps it.
func deposedTombstonePurge(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_tomb_deposed", 0)
	w.owned(t, sid, ctxN(1), 1)
	tomb := native.MarkTombstone{Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, Case: native.MarkEndCaseA, N: 1, DeletedAt: time.Now().Add(-time.Minute), Version: 2, Term: earlierTerm}
	w.putCopy(t, sid, native.MarkCopy{Tombstone: &tomb})
	reached, released := make(chan struct{}), make(chan struct{})
	var reachedOnce, releasedOnce sync.Once
	cfg := w.removalsConfig("fanout-a")
	cfg.CheckpointEvery = time.Minute
	cfg.MarksHooks.BeforeTombstonePurge = func(s string) {
		if s == sid {
			reachedOnce.Do(func() { close(reached) })
			<-released
		}
	}
	a := w.activate(t, 0, cfg, 0)
	release := func() { releasedOnce.Do(func() { close(released) }) }
	t.Cleanup(release)
	testwait.Receive(t, "owner A's purge of the tombstone held after its read", reached)
	a.proxy.Freeze()
	t.Cleanup(a.proxy.Restore)
	liveness, err := w.ops.JetStream(fanouttest.LivenessStream).KeyValue(testnats.Context(t), topology.FanoutLivenessBucket)
	if err != nil {
		t.Fatalf("open %s: %v", topology.FanoutLivenessBucket, err)
	}
	if err := liveness.Delete(testnats.Context(t), store.LivenessKey(0)); err != nil {
		t.Fatalf("delete owner A's liveness key: %v", err)
	}
	w.startMarked(t, w.marksConfig("fanout-b", marksOn()))
	release()
	time.Sleep(200 * time.Millisecond)
	a.proxy.Restore()
	time.Sleep(time.Second)
	if c, ok := w.copyOf(t, sid); !ok || c.Tombstone == nil || c.Tombstone.Version != tomb.Version || !c.Tombstone.DeletedAt.Equal(tomb.DeletedAt) {
		t.Errorf("after the deposed owner's held purge the copy is %+v (found %t), want the tombstone standing", c, ok)
	}
}

// A crash after an end key's delete and before its answered key's purge, the purge's answer lost
// with it: the restart's first walk, before any end is answered, finds no message of the end key at
// the answered key's end_seq, purges the answered key, and applies and answers nothing again. The
// same for an answered key envoy_fanout's restore brings back after its end key went. The first walk
// runs before any end is answered, at a plain start and after a new identity of envoy_fanout; and a
// scheduled delete is cancelled where a fresh read finds its answer replaced or a new identity of
// envoy_session_ends. A delete the walk fails is made at the next walk. An owner activated past an
// answered end key's keep, by a restart or a takeover and before any periodic walk, answers nothing
// while its first walk's listing is held, and that walk deletes the end key and purges its answered
// key, with no answer again.
func TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurge(t *testing.T) {
	t.Parallel()
	t.Run("a crash before the answered key's purge", crashBeforeAnsweredPurge)
}

func TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurgeWithEnvoyFanoutRestored(t *testing.T) {
	t.Parallel()
	t.Run("envoy_fanout restored with an answered key whose end key went", answeredKeyRestoredBack)
}

func TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurgeAtAPlainStartsFirstWalk(t *testing.T) {
	t.Parallel()
	t.Run("the first walk before any answer at a plain start", func(t *testing.T) { walkBeforeAnyAnswer(t, false) })
}

func TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurgeAtAFirstWalkUnderANewIdentity(t *testing.T) {
	t.Parallel()
	t.Run("the first walk before any answer after a new identity of envoy_fanout", func(t *testing.T) { walkBeforeAnyAnswer(t, true) })
}

func TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurgeWhoseDeleteAReplacedAnswerCancels(t *testing.T) {
	t.Parallel()
	t.Run("a scheduled delete cancelled by a replaced answer", scheduledDeleteCancelledByAReplacedAnswer)
}

func TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurgeWhoseDeleteANewEndsIdentityCancels(t *testing.T) {
	t.Parallel()
	t.Run("a scheduled delete cancelled by a new identity of envoy_session_ends", scheduledDeleteCancelledByANewEndsIdentity)
}

func TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurgeWhoseFailedDeleteIsMadeAtTheNextWalk(t *testing.T) {
	t.Parallel()
	t.Run("a failed delete made at the next walk", failedDeleteMadeAtTheNextWalk)
}

func TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurgeAtARestartPastTheKeep(t *testing.T) {
	t.Parallel()
	t.Run("a restart past the keep", func(t *testing.T) { activatedPastTheKeep(t, false) })
}

func TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurgeAtATakeoverPastTheKeep(t *testing.T) {
	t.Parallel()
	t.Run("a takeover past the keep", func(t *testing.T) { activatedPastTheKeep(t, true) })
}

// crashBeforeAnsweredPurge is the crash between the end key's delete and its answered key's purge.
func crashBeforeAnsweredPurge(t *testing.T) {
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_crash_purge", 0)
	w.owned(t, sid, ctxN(1), 1)
	a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	awaitGate(t, a.Partition)
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	seq := w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	w.awaitEndAnswer(t, sid, ownerEndKey(t, sid))
	w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
	akey := native.AnsweredKeyPrefix + strings.TrimPrefix(ownerEndKey(t, sid), native.EndKeyPrefix)
	testwait.Until(t, "the end's answered key", func() (bool, bool) {
		_, ok := w.fanoutKey(t, akey)
		return ok, ok
	})
	a.crash()
	s, err := w.ops.JetStream(endsStream).Stream(testnats.Context(t), endsStream)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteMsg(testnats.Context(t), seq); err != nil {
		t.Fatalf("delete the end key at %d as fan-out's delete does: %v", seq, err)
	}
	_, revision, _ := w.record(t, sid)
	answers := len(w.endAnswersTo(t, sid, ownerEndKey(t, sid)))
	w.startMarked(t, w.marksConfig("fanout-b", marksOn()))
	testwait.Until(t, "the restart's purge of the answered key", func() (bool, bool) {
		_, ok := w.fanoutKey(t, akey)
		return ok, !ok
	})
	time.Sleep(2 * time.Second)
	if _, now, _ := w.record(t, sid); now != revision {
		t.Errorf("after the restart the record is at %d, want it unchanged at %d", now, revision)
	}
	if n := len(w.endAnswersTo(t, sid, ownerEndKey(t, sid))); n != answers {
		t.Errorf("after the restart the end is answered %d times, want %d: nothing answered again", n, answers)
	}
}

// answeredKeyRestoredBack is envoy_fanout restored from a backup holding an end's answered key,
// taken before that end key and its record went at their keeps: the restart's walk purges the
// answered key and nothing is answered again.
func answeredKeyRestoredBack(t *testing.T) {
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_answered_restored", 0)
	w.owned(t, sid, ctxN(1), 1)
	a := w.activate(t, 0, w.removalsConfig("fanout-a"), 0)
	awaitGate(t, a.Partition)
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	seq := w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	w.awaitEndAnswer(t, sid, ownerEndKey(t, sid))
	akey := native.AnsweredKeyPrefix + strings.TrimPrefix(ownerEndKey(t, sid), native.EndKeyPrefix)
	testwait.Until(t, "the end's answered key", func() (bool, bool) {
		_, ok := w.fanoutKey(t, akey)
		return ok, ok
	})
	snap := fanouttest.SnapshotBucket(t, w.ops, native.FanoutBucket)
	w.awaitEndKeyGone(t, "the end key's delete at its keep", seq)
	testwait.Until(t, "the answered key's purge", func() (bool, bool) {
		_, ok := w.fanoutKey(t, akey)
		return ok, !ok
	})
	a.crash()
	identity := id.New()
	fanouttest.RestoreBucket(t, w.ops, native.FanoutBucket, snap, 1, identity, "restore-fanout-"+identity)
	if _, ok := w.fanoutKey(t, akey); !ok {
		t.Fatalf("the restore brought back no %s", akey)
	}
	answers := len(w.endAnswersTo(t, sid, ownerEndKey(t, sid)))

	w.startMarked(t, w.removalsConfig("fanout-b"))
	restarted := time.Now()
	for {
		if _, ok := w.fanoutKey(t, akey); !ok {
			break
		}
		if time.Since(restarted) > 15*time.Second {
			t.Fatalf("%s after the restart the restored %s stands, want it purged by the walk", time.Since(restarted), akey)
		}
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(time.Second)
	if n := len(w.endAnswersTo(t, sid, ownerEndKey(t, sid))); n != answers {
		t.Errorf("after the restart the end is answered %d times, want %d: nothing answered again", n, answers)
	}
}

// answeredKeyOf is the answered key of end key key.
func answeredKeyOf(key string) string {
	return native.AnsweredKeyPrefix + strings.TrimPrefix(key, native.EndKeyPrefix)
}

// walkBeforeAnyAnswer crashes an owner between an end key's delete and its answered key's purge,
// with a second marked session's end key put while fan-out is stopped and, where restored,
// envoy_fanout then restored from a backup holding that answered key under a new identity. The next
// owner's first walk, held at BeforeAnsweredWalk, comes before any end is answered; once released
// it purges the answered key, the second end is answered, and the first is not answered again.
func walkBeforeAnyAnswer(t *testing.T, restored bool) {
	w := startMarksWorld(t, fanouttest.Options{})
	sid, other := w.sessionIn(t, "ses_walk_first", 0), w.sessionIn(t, "ses_walk_other", 0)
	w.owned(t, sid, ctxN(1), 1)
	w.owned(t, other, ctxN(2), 1)
	a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	awaitGate(t, a.Partition)
	for _, s := range []string{sid, other} {
		if answer := w.markAnswered(t, s, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark of %s is answered %+v, want applied", s, answer)
		}
	}
	seq := w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	w.awaitEndAnswer(t, sid, ownerEndKey(t, sid))
	akey := answeredKeyOf(ownerEndKey(t, sid))
	testwait.Until(t, "the end's answered key", func() (bool, bool) {
		_, ok := w.fanoutKey(t, akey)
		return ok, ok
	})
	a.crash()
	s, err := w.ops.JetStream(endsStream).Stream(testnats.Context(t), endsStream)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteMsg(testnats.Context(t), seq); err != nil {
		t.Fatalf("delete the end key at %d as fan-out's delete does: %v", seq, err)
	}
	w.putOwnerEnd(t, other, native.MarkEndCaseA, 1, 1)
	if restored {
		snap := fanouttest.SnapshotBucket(t, w.ops, native.FanoutBucket)
		identity := id.New()
		fanouttest.RestoreBucket(t, w.ops, native.FanoutBucket, snap, 1, identity, "restore-fanout-"+identity)
	}
	answers := len(w.endAnswersTo(t, sid, ownerEndKey(t, sid)))

	walked, release := make(chan struct{}), make(chan struct{})
	var once, released sync.Once
	cfg := w.marksConfig("fanout-b", marksOn())
	cfg.MarksHooks.BeforeAnsweredWalk = func(_ uint32, initial bool) {
		if initial {
			once.Do(func() { close(walked) })
			<-release
		}
	}
	w.startPartition(t, 0, cfg, 0)
	t.Cleanup(func() { released.Do(func() { close(release) }) })
	testwait.Receive(t, "the first walk to reach its hold", walked)
	w.requireNoEndAnswer(t, "while the first walk is held", other, ownerEndKey(t, other), 2*time.Second)
	if _, ok := w.fanoutKey(t, akey); !ok {
		t.Fatalf("while the first walk is held %s is gone", akey)
	}
	released.Do(func() { close(release) })
	testwait.Until(t, "the first walk's purge of the answered key", func() (bool, bool) {
		_, ok := w.fanoutKey(t, akey)
		return ok, !ok
	})
	if answer := w.awaitEndAnswer(t, other, ownerEndKey(t, other)); !endedBy(answer, native.MarkEndCaseA, 1) {
		t.Errorf("after the first walk the second end is answered %+v, want ended (a) at N 1", answer)
	}
	if n := len(w.endAnswersTo(t, sid, ownerEndKey(t, sid))); n != answers {
		t.Errorf("after the restart the first end is answered %d times, want %d: nothing answered again", n, answers)
	}
}

// scheduledDeleteCancelledByAReplacedAnswer answers an end, and before its keep the answered key is
// rewritten with a later answered_at, as a later answer of the same end key leaves it: at the keep
// the scheduled delete, reading the answered key afresh, finds its answer replaced and deletes
// nothing, and the end key and the replaced answered key stand.
func scheduledDeleteCancelledByAReplacedAnswer(t *testing.T) {
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_replaced_answer", 0)
	w.owned(t, sid, ctxN(1), 1)
	w.startMarked(t, w.endKeysConfig("fanout-a"))
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	seq := w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	w.awaitEndAnswer(t, sid, ownerEndKey(t, sid))
	akey := answeredKeyOf(ownerEndKey(t, sid))
	value := testwait.Until(t, "the end's answered key", func() ([]byte, bool) { return w.fanoutKey(t, akey) })
	answered, err := native.DecodeEndAnswered(value)
	if err != nil {
		t.Fatal(err)
	}
	later := answered
	later.AnsweredAt = answered.AnsweredAt.Add(time.Hour)
	replaced, err := native.EncodeEndAnswered(later)
	if err != nil {
		t.Fatal(err)
	}
	w.put(t, native.FanoutBucket, akey, replaced)
	time.Sleep(time.Until(answered.AnsweredAt.Add(endKeysKeep + 2*time.Second)))
	if !w.endKeyStands(t, seq) {
		t.Errorf("the end key at %d went at the keep of an answer since replaced", seq)
	}
	if got, ok := w.fanoutKey(t, akey); !ok || !bytes.Equal(got, replaced) {
		t.Errorf("past the replaced answer's keep %s reads %q (found %t), want the replaced answer %q", akey, got, ok, replaced)
	}
}

// scheduledDeleteCancelledByANewEndsIdentity answers an end, and before its keep restores
// envoy_session_ends from a backup taken before that end key was put, under a new identity; the
// owner puts its end again, as at the restore wake, at the sequence the earlier put held. At the
// keep the scheduled delete, of the earlier identity, deletes nothing: the new put stands past it.
func scheduledDeleteCancelledByANewEndsIdentity(t *testing.T) {
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_scheduled_ends", 0)
	w.owned(t, sid, ctxN(1), 1)
	w.startMarked(t, w.endKeysConfig("fanout-a"))
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	snap := fanouttest.SnapshotBucket(t, w.ops, native.EndsBucket)
	seq := w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	w.awaitEndAnswer(t, sid, ownerEndKey(t, sid))
	value := testwait.Until(t, "the end's answered key", func() ([]byte, bool) { return w.fanoutKey(t, answeredKeyOf(ownerEndKey(t, sid))) })
	answered, err := native.DecodeEndAnswered(value)
	if err != nil {
		t.Fatal(err)
	}
	identity := id.New()
	fanouttest.RestoreBucket(t, w.ops, native.EndsBucket, snap, 1, identity, "restore-ends-"+identity)
	if again := w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1); again != seq {
		t.Fatalf("the end put again after the restore is at %d, want %d, the earlier put's sequence", again, seq)
	}
	time.Sleep(time.Until(answered.AnsweredAt.Add(endKeysKeep + 2*time.Second)))
	if !w.endKeyStands(t, seq) {
		t.Errorf("the end put again under the new identity at %d went at the keep of the earlier identity's answer", seq)
	}
}

// deleteFailsOnce is a marks store whose first delete of an end key by its sequence fails.
type deleteFailsOnce struct {
	scan.MarkStore
	tries *atomic.Int32
}

func (s deleteFailsOnce) DeleteEndKeyAt(ctx context.Context, d store.EndKeyDelete) error {
	if s.tries.Add(1) == 1 {
		return fmt.Errorf("the test fails the first delete of %s at %d", d.Key, d.Seq)
	}
	return s.MarkStore.DeleteEndKeyAt(ctx, d)
}

// failedDeleteMadeAtTheNextWalk stops the owner once an end is answered and starts the next past the
// end key's keep: its first walk's delete of the expired end key fails and leaves both keys, and its
// next walk, a re-wake interval on, deletes the end key and purges the answered key.
func failedDeleteMadeAtTheNextWalk(t *testing.T) {
	const rewake = 3 * time.Second
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_walk_retry", 0)
	w.owned(t, sid, ctxN(1), 1)
	a := w.activate(t, 0, w.removalsConfig("fanout-a"), 0)
	awaitGate(t, a.Partition)
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	seq := w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	w.awaitEndAnswer(t, sid, ownerEndKey(t, sid))
	akey := answeredKeyOf(ownerEndKey(t, sid))
	testwait.Until(t, "the end's answered key", func() (bool, bool) {
		_, ok := w.fanoutKey(t, akey)
		return ok, ok
	})
	a.crash()
	time.Sleep(removalsKeep)

	var tries atomic.Int32
	mc := marksOn()
	mc.EndKeyKeep, mc.EndedStreamAge, mc.TombstoneKeep, mc.RewakeInterval = removalsKeep, removalsKeep, removalsKeep, rewake
	cfg := w.marksConfig("fanout-b", mc)
	cfg.MarksHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore {
		return deleteFailsOnce{MarkStore: s, tries: &tries}
	}
	w.startMarked(t, cfg)
	testwait.Until(t, "the first walk's delete of the expired end key", func() (int32, bool) {
		n := tries.Load()
		return n, n >= 1
	})
	failed := time.Now()
	if tries.Load() == 1 {
		if !w.endKeyStands(t, seq) {
			t.Fatalf("the end key at %d is gone though its delete failed", seq)
		}
		if _, ok := w.fanoutKey(t, akey); !ok {
			t.Fatalf("%s is purged though its end key's delete failed", akey)
		}
	}
	w.awaitEndKeyGone(t, "the next walk's delete of the end key", seq)
	testwait.Until(t, "the next walk's purge of the answered key", func() (bool, bool) {
		_, ok := w.fanoutKey(t, akey)
		return ok, !ok
	})
	if took := time.Since(failed); took > rewake+3*time.Second {
		t.Errorf("the failed delete was made again %s after it failed, want at the next walk, %s on", took, rewake)
	}
}

// activatedPastTheKeep answers an end, stops its owner before the end key's keep, by a stop or by
// freezing it while the next owner takes the partition over, puts a second session's end key, and
// activates the next owner past that keep with neither identity changed and the re-wake interval at
// three minutes, so only its first walk can delete the expired key: while that walk's listing is held
// the end reader's path answers nothing, the second end either; once released, the walk deletes the
// expired end key and purges its answered key within a minute, the second end is answered, and the
// first is not answered again.
func activatedPastTheKeep(t *testing.T, takeover bool) {
	w := startMarksWorld(t, fanouttest.Options{})
	sid, other := w.sessionIn(t, "ses_past_keep", 0), w.sessionIn(t, "ses_past_keep_other", 0)
	w.owned(t, sid, ctxN(1), 1)
	w.owned(t, other, ctxN(2), 1)
	config := func(holder string) scan.Config {
		mc := marksOn()
		mc.EndKeyKeep, mc.EndedStreamAge, mc.TombstoneKeep, mc.RewakeInterval = removalsKeep, removalsKeep, removalsKeep, 3*time.Minute
		return w.marksConfig(holder, mc)
	}
	a := w.activate(t, 0, config("fanout-a"), 0)
	awaitGate(t, a.Partition)
	for _, s := range []string{sid, other} {
		if answer := w.markAnswered(t, s, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark of %s is answered %+v, want applied", s, answer)
		}
	}
	seq := w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	w.awaitEndAnswer(t, sid, ownerEndKey(t, sid))
	akey := answeredKeyOf(ownerEndKey(t, sid))
	testwait.Until(t, "the end's answered key", func() (bool, bool) {
		_, ok := w.fanoutKey(t, akey)
		return ok, ok
	})
	if takeover {
		a.proxy.Freeze()
		t.Cleanup(a.proxy.Restore)
		liveness, err := w.ops.JetStream(fanouttest.LivenessStream).KeyValue(testnats.Context(t), topology.FanoutLivenessBucket)
		if err != nil {
			t.Fatalf("open %s: %v", topology.FanoutLivenessBucket, err)
		}
		if err := liveness.Delete(testnats.Context(t), store.LivenessKey(0)); err != nil {
			t.Fatalf("delete owner A's liveness key: %v", err)
		}
	} else {
		a.stop()
	}
	w.putOwnerEnd(t, other, native.MarkEndCaseA, 1, 1)
	answers := len(w.endAnswersTo(t, sid, ownerEndKey(t, sid)))
	time.Sleep(removalsKeep)

	walked, release := make(chan struct{}), make(chan struct{})
	var once, released sync.Once
	cfg := config("fanout-b")
	cfg.MarksHooks.BeforeAnsweredWalk = func(_ uint32, initial bool) {
		if initial {
			once.Do(func() { close(walked) })
			<-release
		}
	}
	w.startPartition(t, 0, cfg, 0)
	t.Cleanup(func() { released.Do(func() { close(release) }) })
	testwait.Receive(t, "the first walk to reach its hold", walked)
	w.requireNoEndAnswer(t, "while the first walk's listing is held", other, ownerEndKey(t, other), 2*time.Second)
	if n := len(w.endAnswersTo(t, sid, ownerEndKey(t, sid))); n != answers {
		t.Fatalf("while the first walk's listing is held the end is answered %d times, want %d", n, answers)
	}
	if !w.endKeyStands(t, seq) {
		t.Fatalf("while the first walk's listing is held the end key at %d is gone", seq)
	}
	released.Do(func() { close(release) })
	walk := time.Now()
	w.awaitEndKeyGone(t, "the first walk's delete of the expired end key", seq)
	testwait.Until(t, "the first walk's purge of the answered key", func() (bool, bool) {
		_, ok := w.fanoutKey(t, akey)
		return ok, !ok
	})
	if took := time.Since(walk); took > time.Minute {
		t.Errorf("the expired end key went %s after the first walk's release, want within a minute", took)
	}
	w.awaitEndAnswer(t, other, ownerEndKey(t, other))
	if n := len(w.endAnswersTo(t, sid, ownerEndKey(t, sid))); n != answers {
		t.Errorf("after the walk the end is answered %d times, want %d: nothing answered again", n, answers)
	}
}

// slowOutage is a marks store that stops answering once lost: each read of a record then fails after a
// second, as a bounded read of a stream that does not answer does, and the ends-identity record does
// not read. reads counts the failed reads of records.
type slowOutage struct {
	scan.MarkStore
	lost  *atomic.Bool
	reads *atomic.Int64
}

func (s slowOutage) Record(ctx context.Context, sid string) (store.Record, error) {
	if !s.lost.Load() {
		return s.MarkStore.Record(ctx, sid)
	}
	s.reads.Add(1)
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
	}
	return store.Record{}, fmt.Errorf("the test loses the record of %s", sid)
}

func (s slowOutage) ReadMarksKey(ctx context.Context, key string) (store.FanoutKey, error) {
	if s.lost.Load() {
		return store.FanoutKey{}, fmt.Errorf("the test loses %s", key)
	}
	return s.MarkStore.ReadMarksKey(ctx, key)
}

// A sweep of many ended records leaves off once the mark store that it reads no longer lets an end
// apply, so the partition counts that hold in its lag on ends within seconds and not after the last
// record's read has failed.
func TestASweepLeavesOffWhenTheStateHoldsTheEnds(t *testing.T) {
	t.Parallel()
	const ended = 40
	w := startMarksWorld(t, fanouttest.Options{})
	for n := range ended {
		rec := standingRecord(w.notifications, 1, 1)
		rec.Ended = &native.MarkEnded{Case: native.MarkEndCaseC, N: 1, Applied: rec.Source, At: time.Now().UTC(), Snapshot: native.MarkPosition{StreamID: "RECORDS1", Seq: 1}}
		sid := w.sessionIn(t, fmt.Sprintf("ses_sweep_%d", n), 0)
		w.putMarkRecord(t, sid, rec)
		w.putCopy(t, sid, native.MarkCopy{Record: &rec})
	}
	var lost atomic.Bool
	var reads atomic.Int64
	cfg := w.marksConfig("fanout-a", marksOn())
	cfg.MarksHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore {
		return slowOutage{MarkStore: s, lost: &lost, reads: &reads}
	}
	walk := newSeamHold(t)
	cfg.MarksHooks.BeforeAnsweredWalk = func(uint32, bool) { walk.wait() }
	p := w.startPartition(t, 0, cfg, 0)
	walk.await(t, "the ends step to reach its first walk, the sweep after it")
	testwait.Until(t, "the activation's own hold to clear", func() (float64, bool) {
		stats := p.MarkStats()
		return stats.EndsLagSeconds, stats.EndsLagExported && stats.EndsLagSeconds == 0
	})
	lost.Store(true)
	walk.Release()
	testwait.Until(t, "the lag on ends to count the lost mark store", func() (float64, bool) {
		stats := p.MarkStats()
		return stats.EndsLagSeconds, stats.EndsLagExported && stats.EndsLagSeconds > 0
	})
	if n := reads.Load(); n >= ended/2 {
		t.Errorf("the lag on ends counted the lost store after %d of the sweep's %d record reads failed, want well short of them all", n, ended)
	}
}

// unreadAnswered is a marks store on which each read of each of keys fails after wait.
type unreadAnswered struct {
	scan.MarkStore
	keys []string
	wait time.Duration
}

func (s unreadAnswered) ReadFanoutKey(ctx context.Context, key string) (store.FanoutKey, error) {
	if !slices.Contains(s.keys, key) {
		return s.MarkStore.ReadFanoutKey(ctx, key)
	}
	select {
	case <-ctx.Done():
	case <-time.After(s.wait):
	}
	return store.FanoutKey{}, fmt.Errorf("the test never reads %s", key)
}

// Two answered keys that never read keep the start's walk from no end: whichever comes first takes
// longer than the walk keeps its reading of the state, so before the other the walk reads the state
// again, finds that ends apply and goes on, and another session's end is answered.
func TestAnAnsweredKeyThatNeverReadsStopsNoOtherEnd(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	marked := w.sessionIn(t, "ses_walk_marked", 0)
	w.owned(t, marked, ctxN(1), 1)
	rec := standingRecord(w.notifications, 1, 1)
	w.putMarkRecord(t, marked, rec)
	w.putCopy(t, marked, native.MarkCopy{Record: &rec})
	answered, err := native.EncodeEndAnswered(native.EndAnswered{AnsweredAt: time.Now().UTC(), EndSeq: 1, EndsStreamID: w.streamIdentity(t, "KV_"+native.EndsBucket)})
	if err != nil {
		t.Fatalf("encode an answered key: %v", err)
	}
	var stuck []string
	for _, prefix := range []string{"ses_walk_stuck_a", "ses_walk_stuck_b"} {
		akey := native.AnsweredKeyPrefix + nativeaccounts.RigOwner + "." + w.sessionIn(t, prefix, 0)
		w.put(t, native.FanoutBucket, akey, answered)
		stuck = append(stuck, akey)
	}
	w.putOwnerEnd(t, marked, native.MarkEndCaseA, 1, 1)
	cfg := w.marksConfig("fanout-a", marksOn())
	cfg.MarksHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore {
		return unreadAnswered{MarkStore: s, keys: stuck, wait: 6 * time.Second}
	}
	w.startPartition(t, 0, cfg, 0)
	if answer := w.awaitEndAnswer(t, marked, ownerEndKey(t, marked)); !endedBy(answer, native.MarkEndCaseA, 1) {
		t.Errorf("beside two answered keys that never read the end (a) of %s is answered %+v, want ended", marked, answer)
	}
}

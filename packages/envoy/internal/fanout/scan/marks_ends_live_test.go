//go:build natslive

package scan_test

import (
	"crypto/rand"
	"errors"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ownerEndKey and opEndKey are the rig owner's end key of sid and the operator's .op key.
func ownerEndKey(t *testing.T, sid string) string {
	t.Helper()
	key, err := native.MarkEndKey(nativeaccounts.RigOwner, sid, false)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func opEndKey(t *testing.T, sid string) string {
	t.Helper()
	key, err := native.MarkEndKey(nativeaccounts.RigOwner, sid, true)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// putOwnerEnd puts the owner's end of kind at n of binding on sid's end key under a fresh 32-hex
// Nats-Msg-Id, as the owner stand-in does, and returns its sequence.
func (w *marksWorld) putOwnerEnd(t *testing.T, sid, kind string, binding, n uint64) uint64 {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return w.putOwnerEndWith(t, sid, natsgo.Header{jetstream.MsgIDHeader: []string{hexOf(b[:])}}, native.MarkEnd{Kind: kind, N: n, Actor: fanouttest.OwnerActor, BindingGeneration: binding})
}

// putOwnerEndWith puts end on sid's owner end key with header, as the owner, and returns its
// sequence.
func (w *marksWorld) putOwnerEndWith(t *testing.T, sid string, header natsgo.Header, end native.MarkEnd) uint64 {
	t.Helper()
	value, err := native.EncodeMarkEnd(end)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := w.owner.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: "$KV." + native.EndsBucket + "." + ownerEndKey(t, sid), Header: header, Data: value})
	if err != nil {
		t.Fatalf("put the owner's end of %s: %v", sid, err)
	}
	return ack.Sequence
}

// putOpEnd puts the operator's end (b) of sid at n of binding through the operator stand-in and
// returns its sequence.
func (w *marksWorld) putOpEnd(t *testing.T, sid string, binding, n uint64) uint64 {
	t.Helper()
	seq, err := fanouttest.NewOperator(t, w.rig, 0, w.ops).End(testnats.Context(t), nativeaccounts.RigOwner, sid, n, fanouttest.OwnerActor, binding)
	if err != nil {
		t.Fatalf("the operator's end of %s at N %d: %v", sid, n, err)
	}
	return seq
}

// endAnswersTo is every end answer on the owner's lane to sid's end key key, oldest first, with
// each message's Nats-Msg-Id.
func (w *marksWorld) endAnswersTo(t *testing.T, sid, key string) []laneMessage {
	t.Helper()
	var out []laneMessage
	for _, m := range w.lane(t) {
		if a := m.msg.EndAnswer; a != nil && a.Session == sid && a.Echo.Key == key {
			out = append(out, m)
		}
	}
	return out
}

// awaitEndAnswer waits for fan-out's answer to sid's end key key.
func (w *marksWorld) awaitEndAnswer(t *testing.T, sid, key string) native.EndAnswer {
	t.Helper()
	return testwait.Until(t, "fan-out's answer to the end key "+key, func() (native.EndAnswer, bool) {
		got := w.endAnswersTo(t, sid, key)
		if len(got) == 0 {
			return native.EndAnswer{}, false
		}
		return *got[len(got)-1].msg.EndAnswer, true
	})
}

// requireNoEndAnswer fails the test where fan-out answers sid's end key key within wait.
func (w *marksWorld) requireNoEndAnswer(t *testing.T, what, sid, key string, wait time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(wait); ; time.Sleep(100 * time.Millisecond) {
		if got := w.endAnswersTo(t, sid, key); len(got) > 0 {
			t.Fatalf("%s: fan-out answered the end key %s with %+v, want no answer", what, key, *got[0].msg.EndAnswer)
		}
		if time.Now().After(deadline) {
			return
		}
	}
}

// awaitEnded waits until sid's record is ended by endCase at n.
func (w *marksWorld) awaitEnded(t *testing.T, sid, endCase string, n uint64) native.MarkRecord {
	t.Helper()
	return testwait.Until(t, "the record of "+sid+" ended ("+endCase+")", func() (native.MarkRecord, bool) {
		rec, _, ok := w.record(t, sid)
		return rec, ok && rec.Ended != nil && rec.Ended.Case == endCase && rec.Ended.N == n
	})
}

// endedBy reports whether a ends its end by endCase at n.
func endedBy(a native.EndAnswer, endCase string, n uint64) bool {
	return a.Ended != nil && a.Ended.Case == endCase && a.Ended.N == n
}

// holdEndReader holds the end reader of a partition of cfg before its every pull until the
// returned release, which a test calls in a cleanup registered after the partition's, so a test of
// the mark step's own reads of an end key has no end applied by the ends step.
func holdEndReader(cfg *scan.MarksLoopConfig) (release func()) {
	held := make(chan struct{})
	cfg.EndReaderHooks.BeforePull = func(uint32) { <-held }
	var once sync.Once
	return func() { once.Do(func() { close(held) }) }
}

// An operator's .op end key put while fan-out is stopped longer than ENVOY_NOTIFICATIONS' age, so
// the mark's own source has left the stream, applies when fan-out starts again and is answered
// ended: the end keys stay until fan-out deletes them, however long it was stopped.
func TestAnEndKeyAppliesAfterAnyStop(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{NotificationsAge: agedOutAge})
	sid := w.sessionIn(t, "ses_after_stop", 0)
	w.owned(t, sid, ctxN(1), 1)
	a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	awaitGate(t, a.Partition)
	id, seq := w.mark(t, sid, 1, 1)
	if answer := w.awaitAnswer(t, sid, id); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	w.awaitCheckpoint(t, 0, seq)
	a.stop()
	w.putOpEnd(t, sid, 1, 2)
	notifications := w.ops.Leader(bus.Stream)
	testwait.Until(t, "the mark's source to leave ENVOY_NOTIFICATIONS by age", func() (bool, bool) {
		_, err := notifications.MessageAt(testnats.Context(t), bus.Stream, seq)
		return errors.Is(err, bus.ErrNoMessage), errors.Is(err, bus.ErrNoMessage)
	})
	if rec, _, _ := w.record(t, sid); rec.Ended != nil {
		t.Fatalf("while fan-out is stopped the record is ended %+v, want it standing", rec.Ended)
	}
	w.startMarked(t, w.marksConfig("fanout-b", marksOn()))
	if answer := w.awaitEndAnswer(t, sid, opEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseB, 2) {
		t.Errorf("the operator's end is answered %+v, want ended (b) at N 2", answer)
	}
	w.awaitEnded(t, sid, native.MarkEndCaseB, 2)
}

// An end (b) ends the record, requests the retirement of each registered context of its binding,
// and deletes no copy: the copy holds the ended record, no tombstone, until the removals delete the
// record.
func TestAnEndBDeletesNoCopy(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_end_b", 0)
	c1, c2 := w.owned(t, sid, ctxN(1), 1), w.owned(t, sid, ctxN(2), 1)
	w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	w.putOwnerEnd(t, sid, native.MarkEndCaseB, 1, 1)
	if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseB, 1) {
		t.Fatalf("the end (b) is answered %+v, want ended (b) at N 1", answer)
	}
	w.awaitEnded(t, sid, native.MarkEndCaseB, 1)
	c, ok := w.copyOf(t, sid)
	if !ok || c.Tombstone != nil || c.Record == nil || c.Record.Ended == nil || c.Record.Ended.Case != native.MarkEndCaseB {
		t.Errorf("after the end (b) the copy is %+v (found %t), want the ended record's copy and no tombstone", c, ok)
	}
	got := testwait.Until(t, "the end (b)'s retirement requests of both contexts", func() (map[string][]uint64, bool) {
		got := w.retirementsOf(t, sid)
		return got, len(got[c1.Ctx]) > 0 && len(got[c2.Ctx]) > 0
	})
	if len(got) != 2 {
		t.Errorf("the end (b) requested %v, want each of the binding's two contexts", got)
	}
}

// A takeover reads the stored end key again while a newer mark of the same owner and binding
// stands: the end is a replay of the record's kept entry, answered ended again under the same
// answer id, which ENVOY_NOTIFICATIONS merges, and the newer mark stands. A probe session's end
// key, put after the takeover and so read after the replayed one, shows the replay was read.
func TestAReplayedEndChangesNothing(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid, probe := w.sessionIn(t, "ses_replayed", 0), w.sessionIn(t, "ses_replay_probe", 0)
	w.owned(t, sid, ctxN(1), 1)
	w.owned(t, probe, ctxN(2), 1)
	a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	awaitGate(t, a.Partition)
	for _, s := range []string{sid, probe} {
		if answer := w.markAnswered(t, s, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark of %s at N 1 is answered %+v, want applied", s, answer)
		}
	}
	w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	w.awaitEndAnswer(t, sid, ownerEndKey(t, sid))
	w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
	if answer := w.markAnswered(t, sid, 1, 2); answer.Applied == nil {
		t.Fatalf("the mark of N 2 is answered %+v, want applied", answer)
	}
	standing := w.awaitRecord(t, sid, 2)
	_, revision, _ := w.record(t, sid)
	a.stop()
	w.startMarked(t, w.marksConfig("fanout-b", marksOn()))
	w.putOwnerEnd(t, probe, native.MarkEndCaseA, 1, 1)
	w.awaitEnded(t, probe, native.MarkEndCaseA, 1)
	got := w.endAnswersTo(t, sid, ownerEndKey(t, sid))
	for _, m := range got {
		if !endedBy(*m.msg.EndAnswer, native.MarkEndCaseA, 1) || m.id != got[0].id {
			t.Errorf("the end (a) of N 1 is answered %+v under %s, want ended (a) at N 1 under %s", *m.msg.EndAnswer, m.id, got[0].id)
		}
	}
	rec, now, ok := w.record(t, sid)
	if !ok || now != revision || rec.Ended != nil || rec.N != 2 || rec.Version != standing.Version {
		t.Errorf("after the replayed end the record is %+v at %d (found %t), want the standing mark of N 2 at %d", rec, now, ok, revision)
	}
}

// An end (b) beside a context of a newer binding, then a context of the ended binding registers,
// then the newer binding's mark takes the record, then a takeover replays the end: the replay
// retires only the contexts of the end's binding within its snapshot, never the late context of its
// binding nor the newer binding's, which the snapshot holds.
func TestAReplayedEndRetiresOnlyItsSnapshot(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid, probe := w.sessionIn(t, "ses_snapshot", 0), w.sessionIn(t, "ses_snapshot_probe", 0)
	early := w.owned(t, sid, ctxN(1), 1)
	newer := w.owned(t, sid, ctxN(3), 2)
	w.owned(t, probe, ctxN(4), 1)
	a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	awaitGate(t, a.Partition)
	for _, s := range []string{sid, probe} {
		if answer := w.markAnswered(t, s, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark of %s at N 1 is answered %+v, want applied", s, answer)
		}
	}
	w.putOwnerEnd(t, sid, native.MarkEndCaseB, 1, 1)
	w.awaitEnded(t, sid, native.MarkEndCaseB, 1)
	testwait.Until(t, "the end (b)'s request of the early context", func() (map[string][]uint64, bool) {
		got := w.retirementsOf(t, sid)
		return got, len(got[early.Ctx]) > 0
	})
	late := w.owned(t, sid, ctxN(2), 1)
	testwait.Until(t, "the newer binding's mark to take the record", func() (native.MarkAnswer, bool) {
		answer := w.markAnswered(t, sid, 2, 1)
		return answer, answer.Applied != nil
	})
	w.awaitRecord(t, sid, 1)
	before := w.retirementsOf(t, sid)
	a.stop()
	w.startMarked(t, w.marksConfig("fanout-b", marksOn()))
	w.putOwnerEnd(t, probe, native.MarkEndCaseA, 1, 1)
	w.awaitEnded(t, probe, native.MarkEndCaseA, 1)
	got := testwait.Until(t, "the replay's request of the early context again", func() (map[string][]uint64, bool) {
		got := w.retirementsOf(t, sid)
		return got, len(got[early.Ctx]) > len(before[early.Ctx])
	})
	if len(got[late.Ctx]) > 0 || len(got[newer.Ctx]) > 0 {
		t.Errorf("the replayed end requested %v, want only the early context %s of its snapshot", got, early.Ctx)
	}
	if rec, _, _ := w.record(t, sid); rec.Ended != nil || rec.BindingGeneration != 2 {
		t.Errorf("after the replay the record is %+v, want the newer binding's standing mark", rec)
	}
}

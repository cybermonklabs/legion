//go:build natslive

// A new owner's read of the presence its predecessor's checkpoint already passed: a mark-capable
// activation reads envoy_presence again from its first message, so a marked session's retained
// live presence counts before the owner decides that it lapsed.

package scan_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// presenceAge is envoy_presence's age in this test, which the owner's clock passes by moving.
const presenceAge = time.Hour

// A takeover reads the retained presence below its predecessor's committed presence position before
// it decides a lapse: two marked sessions' live presence puts, the second session's under two
// instances a second and a half apart, all below owner A's committed presence position; owner B
// takes over, and mail is stored for each session after it while every put is younger than the age.
// No lapse is decided until the lone instance's put expires on B's clock; then one lapse of that
// session carrying the put's revision, while the other session's later instance key still stands
// and gives no lapse.
func TestATakeoverReadsRetainedPresenceBeforeDecidingALapse(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{PresenceAge: presenceAge})
	lone, two := w.sessionIn(t, "ses_lone", 0), w.sessionIn(t, "ses_two", 0)
	contexts := map[string]*fanouttest.HeadContext{lone: w.owned(t, lone, ctxN(1), 1), two: w.owned(t, two, ctxN(1), 1)}
	a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	awaitGate(t, a.Partition)
	for _, sid := range []string{lone, two} {
		w.awaitRegistered(t, contexts[sid])
		id, _ := w.mark(t, sid, 1, 1)
		if answer := w.awaitAnswer(t, sid, id); answer.Applied == nil {
			t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer)
		}
	}
	put := fanouttest.PutPresence(t, w.ops, lone, "instance-a")
	fanouttest.PutPresence(t, w.ops, two, "instance-a")
	time.Sleep(1500 * time.Millisecond)
	later := fanouttest.PutPresence(t, w.ops, two, "instance-b")
	testwait.Until(t, "A's checkpoint to pass the presence puts", func() (uint64, bool) {
		c := w.fullCheckpoint(t, 0)
		if c.PresenceSeq == nil {
			return 0, false
		}
		return *c.PresenceSeq, *c.PresenceSeq >= later
	})
	a.stop()
	putAt := w.messageTime(t, "KV_"+native.PresenceBucket, put)

	fake := clocktest.New(time.Now())
	var wakes wakeLog
	cfg := w.marksConfig("fanout-b", marksOn())
	cfg.Clock, cfg.CheckpointEvery = fake, 100*time.Millisecond
	cfg.MarksHooks.MarkWakeDecided = wakes.take
	w.activate(t, 0, cfg, 0)
	for _, sid := range []string{lone, two} {
		w.directMail(t, sid)
		w.awaitMailboxCopies(t, contexts[sid], 1)
	}
	lapses := func(sid string) []protocol.MarkWake {
		var out []protocol.MarkWake
		for _, w := range wakes.of(sid) {
			if w.WakeKind == protocol.WakeLapse {
				out = append(out, w)
			}
		}
		return out
	}
	fake.Set(putAt.Add(presenceAge - time.Minute))
	for range 5 {
		fake.Advance(time.Second)
		time.Sleep(200 * time.Millisecond)
	}
	for _, sid := range []string{lone, two} {
		if got := lapses(sid); len(got) != 0 {
			t.Errorf("B decided the lapse %+v of %s before its presence put expired", got, sid)
		}
	}
	fake.Set(putAt.Add(presenceAge + 500*time.Millisecond))
	lapse := advanceUntil(t, fake, 10*time.Millisecond, "B to decide the lapse of "+lone, func() ([]protocol.MarkWake, bool) {
		got := lapses(lone)
		return got, len(got) > 0
	})
	time.Sleep(time.Second)
	if got := lapses(lone); len(got) != 1 || lapse[0].PresenceRev != put {
		t.Errorf("B decided the lapses %+v of %s, want one carrying the presence revision %d", got, lone, put)
	}
	if got := lapses(two); len(got) != 0 {
		t.Errorf("B decided the lapse %+v of %s, whose later instance key still stands", got, two)
	}
}

// messageTime is the stored time of stream's message at seq, read at its leader.
func (w *marksWorld) messageTime(t *testing.T, stream string, seq uint64) time.Time {
	t.Helper()
	msg, err := w.ops.Leader(stream).MessageAt(testnats.Context(t), stream, seq)
	if err != nil {
		t.Fatalf("read %s at %d: %v", stream, seq, err)
	}
	return msg.Time
}

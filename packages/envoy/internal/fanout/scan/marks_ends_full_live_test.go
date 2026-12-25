//go:build natslive

package scan_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// An end whose write a full envoy_session_marks refuses waits in the partition's end retry list,
// the mark standing meanwhile and no answer stored, and is written and answered in the background
// once room frees, within a minute, while the partition goes on copying; also where the partition
// is taken over while the bucket is full, the new owner keeping the session standing and retrying
// the end.
func TestARefusedEndWriteIsRetriedInTheBackground(t *testing.T) {
	t.Parallel()
	t.Run("the owner that refused it", func(t *testing.T) { refusedEndIsRetried(t, false) })
	t.Run("a takeover", func(t *testing.T) { refusedEndIsRetried(t, true) })
}

// refusedEndIsRetried is TestARefusedEndWriteIsRetriedInTheBackground's run, with the partition
// taken over while the bucket is full where takeover.
func refusedEndIsRetried(t *testing.T, takeover bool) {
	w := startMarksWorld(t, fanouttest.Options{MarksMaxBytes: 64 << 10})
	sid, other := w.sessionIn(t, "ses_end_refused", 0), w.sessionIn(t, "ses_end_refused_other", 0)
	w.owned(t, sid, ctxN(1), 1)
	o := w.owned(t, other, ctxN(2), 1)
	a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	awaitGate(t, a.Partition)
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	filler := w.fillMarks(t)
	w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	w.requireNoEndAnswer(t, "while envoy_session_marks is full", sid, ownerEndKey(t, sid), 3*time.Second)
	w.requireStanding(t, "while envoy_session_marks is full", sid, 1)
	w.directMail(t, other)
	w.awaitMailboxCopies(t, o, 1)
	if takeover {
		a.stop()
		b := w.startMarked(t, w.marksConfig("fanout-b", marksOn()))
		w.requireNoEndAnswer(t, "after the takeover, while envoy_session_marks is full", sid, ownerEndKey(t, sid), 2*time.Second)
		w.requireStanding(t, "after the takeover, while envoy_session_marks is full", sid, 1)
		if v, ok := b.MarkView(sid).(protocol.Standing); !ok || v.Record.N != 1 {
			t.Errorf("after the takeover, while envoy_session_marks is full, the new owner's view of %s is %+v, want standing at N 1", sid, b.MarkView(sid))
		}
		w.directMail(t, other)
		w.awaitMailboxCopies(t, o, 2)
	}
	w.freeMarks(t, filler)
	freed := time.Now()
	if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseA, 1) {
		t.Errorf("once room frees the end is answered %+v, want ended (a) at N 1", answer)
	}
	w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
	if took := time.Since(freed); took > time.Minute {
		t.Errorf("the refused end applied %s after room freed, want within a minute", took)
	}
}

// With envoy_session_marks full and an end's write refused, no partition stops: a takeover
// finishes within 15 seconds, and other sessions' copies go on before and after it.
func TestAFullMarksBucketStopsNoPartition(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{MarksMaxBytes: 64 << 10})
	sid, other := w.sessionIn(t, "ses_full_end", 0), w.sessionIn(t, "ses_full_end_other", 0)
	w.owned(t, sid, ctxN(1), 1)
	o := w.owned(t, other, ctxN(2), 1)
	a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	awaitGate(t, a.Partition)
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	w.fillMarks(t)
	w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	w.requireNoEndAnswer(t, "while envoy_session_marks is full", sid, ownerEndKey(t, sid), 2*time.Second)
	w.directMail(t, other)
	w.awaitMailboxCopies(t, o, 1)
	a.stop()
	start := time.Now()
	w.startMarked(t, w.marksConfig("fanout-b", marksOn()))
	if took := time.Since(start); took > 15*time.Second {
		t.Errorf("the takeover over a full envoy_session_marks took %s, want at most 15 s", took)
	}
	w.directMail(t, other)
	w.awaitMailboxCopies(t, o, 2)
	w.requireStanding(t, "after the takeover", sid, 1)
}

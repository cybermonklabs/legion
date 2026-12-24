//go:build natslive

package service_test

import (
	"context"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// sourcesIn are the source sequences of the copies in c's mailbox, markers left out.
func (w *marksWorld) sourcesIn(t *testing.T, c *fanouttest.HeadContext) []string {
	t.Helper()
	mailbox, err := native.SessionMailboxSubject(c.SID, c.Ctx)
	if err != nil {
		t.Fatalf("the mailbox of %s/%s: %v", c.SID, c.Ctx, err)
	}
	var out []string
	for _, msg := range w.messagesOn(t, native.MailboxStream, mailbox) {
		h := natsgo.Header(msg.Header)
		if h.Get(native.HeaderMarker) == "" && h.Get(native.HeaderSourceSeq) != "" {
			out = append(out, h.Get(native.HeaderSourceSeq))
		}
	}
	return out
}

// During the reconcile after a new identity of envoy_session_marks, its gate shut, a mark gets no
// answer, or refused: full, while the marked session's copies and another session's are stored and
// the checkpoint passes them; once the reconcile is let go and the gate opens, the owner's retry of
// the same N is answered applied.
func TestAMarkDuringTheGateHoldsNoCopy(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, 1, fanouttest.Options{})
	marked, other := w.sessionIn(t, "ses_gate_marked", 0), w.sessionIn(t, "ses_gate_other", 0)
	c, o := w.owned(t, marked, ctxN(1), 1), w.owned(t, other, ctxN(1), 1)
	fanout := w.streamIdentity(t, "KV_"+native.FanoutBucket)
	w.put(t, native.FanoutBucket, native.MarksIdentityKey, encoded(t, native.MarksIdentityKey)(native.EncodeIdentityRecord(native.IdentityRecord{StreamID: "MARKSold"})))
	w.put(t, native.FanoutBucket, native.MarksReconciledKey, encoded(t, native.MarksReconciledKey)(native.EncodeMarksReconciled(native.MarksReconciled{MarksStreamID: "MARKSold", FanoutStreamID: fanout})))

	release := make(chan struct{})
	caller := newTurnCaller()
	opts := w.marksOptions("replica-a")
	opts.HoldHooks.Turn = caller.turn
	opts.LagReadHooks.BeforeMarkcopyListing = func() { <-release }
	r := w.run(t, 0, opts, nil)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.awaitRegistered(t, c)
	w.awaitRegistered(t, o)
	testwait.Until(t, "the reconcile's gate to hold the marks", func() (scan.GateAnswer, bool) {
		p := caller.current()
		if p == nil {
			return nil, false
		}
		answer := p.MarksGate().MarksOn(context.Background())
		_, held := answer.(scan.Held)
		return answer, held
	})

	id, _ := w.mark(t, marked, 1, 1)
	mine, theirs := w.directMail(t, marked), w.directMail(t, other)
	testwait.Until(t, "both sessions' copies under the gate", func() ([][]string, bool) {
		got := [][]string{w.sourcesIn(t, c), w.sourcesIn(t, o)}
		return got, len(got[0]) == 1 && len(got[1]) == 1
	})
	if got := w.sourcesIn(t, c); got[0] != native.FormatSequence(mine) {
		t.Errorf("the marked session's mailbox holds the copy of %v under the gate, want its mail at %d", got, mine)
	}
	w.awaitCheckpoint(t, 0, max(mine, theirs))
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		for _, a := range w.answersTo(t, marked, id) {
			if a.Refused == nil || a.Refused.Reason != native.MarkRefusalFull {
				t.Fatalf("under the gate the mark of %s is answered %+v, want no answer or refused: full", marked, a)
			}
		}
	}

	close(release)
	w.awaitGate(t, r, caller)
	retry, _ := w.mark(t, marked, 1, 1)
	if a := w.awaitAnswer(t, marked, retry); a.Applied == nil {
		t.Fatalf("the owner's retry of N 1 once the gate opened is answered %+v, want applied", a)
	}
}

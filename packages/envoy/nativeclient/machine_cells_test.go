package nativeclient_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestCell2aUnactivatedRestartKeepsRestoreBoundary(t *testing.T) {
	t.Parallel()
	r := newRig(t, func(cc *nativeclient.ContextConfig) {
		withPosition(0, 0)(cc)
		cc.Position.MailboxStreamID = streamB
	})
	through := uint64(10)
	read := one[nativeclient.SendCatchup](t, r.tailRestored(r.subscribe(), streamB, 12, &through)).Request.RequestID
	r.restoredMarker(read, registrationMarkerHeader(streamB, registrationSeq), 5, 0, false)
	r.restoredSibling(read, 11, 5)
	r.restoredMarker(read, registrationMarkerHeader(streamB, registrationSeq), 12, 11, true)
	r.restoredMarker(read, rebuildMarkerHeader(streamB), 13, 12, true)
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || point != 12 {
		t.Fatalf("activation = %d, %t; want the marker stored again at 12", point, known)
	}
}

func TestCell2bOldIdentityPairMarkerSetsNoNewPosition(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	readA := r.connect(40).Request.RequestID
	effects := r.live(r.catchRegistration(readA, r.mailbox, 40, 3, 40))
	tail := one[nativeclient.SendTail](t, effects).Request.RequestID
	through := uint64(10)
	effects = r.tailRestored(tail, streamB, 12, &through)
	gap := one[nativeclient.ReportGap](t, effects)
	effects = r.host(gap.Ticket, nativeclient.HostApplied)
	for _, w := range all[nativeclient.WritePosition](effects) {
		if w.Position.MailboxStreamID == streamB && (w.Position.ReadSeq >= 40 || w.Position.MailboxSeq >= 40) {
			t.Fatalf("old marker advanced new identity: %+v", w.Position)
		}
	}
	w := one[nativeclient.WritePosition](t, effects)
	effects = r.written(w.Write)
	if v := r.view(); v.ReadSeq >= 40 || v.MailboxSeq >= 40 {
		t.Fatalf("old marker advanced new identity: %+v", v)
	}
	read := one[nativeclient.SendCatchup](t, effects).Request.RequestID
	r.restoredSibling(read, 11, 0)
	effects = r.step(nativeclient.CatchupAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupCatchupAnswer{
		RequestID: read, Result: &listenerwire.CatchupFramesResult{MailboxStreamID: streamB, TailSeq: 12, TailAt: r.now, LastFrameSeq: 11},
	}})
	if writes := all[nativeclient.WritePosition](effects); len(writes) > 0 {
		effects = r.written(writes[0].Write)
	}
	for _, w := range all[nativeclient.WritePosition](effects) {
		if w.Position.ReadSeq >= 40 || w.Position.MailboxSeq >= 40 {
			t.Fatalf("old marker advanced new identity: %+v", w.Position)
		}
	}
	if v := r.view(); v.ReadSeq >= 40 || v.MailboxSeq >= 40 {
		t.Fatalf("old marker advanced new identity: %+v", v)
	}
}

func TestCell8aUnavailableRegistrationDeadlineSurvivesDisconnect(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	reg := one[nativeclient.SendRegistration](t, effects).Request
	wait := uint64(10000)
	r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx, RequestID: reg.RequestID, Refusal: &native.ContextRefusal{Change: reg.Change, Refused: native.ContextRefusalUnavailable, RetryAfterMs: wait}})
	r.now = t0.Add(5 * time.Second)
	r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
	effects = r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	none[nativeclient.SendRegistration](t, effects)
	none[nativeclient.SendRegistration](t, r.fire(nativeclient.TimerRegistration, t0.Add(10*time.Second-time.Nanosecond)))
	retry := one[nativeclient.SendRegistration](t, r.fire(nativeclient.TimerRegistration, t0.Add(10*time.Second))).Request
	if retry.Change != reg.Change {
		t.Fatalf("retry change %s, want %s", retry.Change, reg.Change)
	}
}

func TestCell9WithheldCountDoesNotWaitForNewerFormat(t *testing.T) {
	t.Parallel()
	for _, end := range []bool{false, true} {
		t.Run(map[bool]string{false: "parked", true: "ending"}[end], func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(9))
			read := r.connect(11).Request.RequestID
			effects := r.live(cellWithheld(t, r, read, 10, 9))
			w := one[nativeclient.WritePosition](t, effects)
			r.written(w.Write)
			body := []byte(`{"format":999}`)
			r.live(serviceFrame(t, copyHeader(t, r.mailbox, streamA, 11), r.mailbox, 11, streamA, read, 10, body))
			if end {
				effects = r.step(nativeclient.EndSession{Now: r.now})
			} else {
				effects = r.readDone(read, 11, 11)
			}
			if count := one[nativeclient.WithheldCopies](t, effects); count.Count != 1 {
				t.Fatalf("withheld count %+v, want 1", count)
			}
		})
	}
}

func TestCell9DisconnectedRequestStillOwesWithheldCount(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(9))
	read := r.connect(11).Request.RequestID
	effects := r.live(cellWithheld(t, r, read, 10, 9))
	w := one[nativeclient.WritePosition](t, effects)
	r.written(w.Write)
	effects = r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
	if count := one[nativeclient.WithheldCopies](t, effects); count.Count != 1 {
		t.Fatalf("withheld count %+v, want 1", count)
	}
}

func TestCell10OwnCreationNeedsOnlyTheThreeFacts(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	reg := one[nativeclient.SendRegistration](t, effects).Request
	b := bindingOf(t, r.ctx, native.ContextChallengeUnknown, creationState, r.now)
	effects = r.challengeRegistration(r.ctx, reg, b, time.Time{})
	effects = r.answerQuestion(effects, true, nil)
	acknowledged := one[nativeclient.SendRegistration](t, effects).Request
	b.At = b.At.Add(time.Second)
	effects = r.challengeRegistration(r.ctx, acknowledged, b, time.Time{})
	none[nativeclient.AskContextIsNew](t, effects)
	none[nativeclient.ReportGap](t, effects)
	retry := one[nativeclient.SendRegistration](t, effects).Request
	if retry.Acknowledges == nil || retry.Acknowledges.State != creationState {
		t.Fatalf("registration %+v, want creation acknowledgment", retry)
	}
}

func cellWithheld(t *testing.T, r *rig, request string, seq, last uint64) message {
	t.Helper()
	h, err := native.BuildServiceFrame(native.ServiceFrame{Kind: native.FrameKindCatchup,
		Stored:       native.StoredCopy{Subject: r.mailbox, Sequence: seq, StoredAt: storedAt(seq), Headers: copyHeader(t, r.mailbox, streamA, seq)},
		ReadStreamID: streamA, RequestID: request, LastSequence: last, Withheld: true})
	if err != nil {
		t.Fatal(err)
	}
	return message{header: h.Map()}
}

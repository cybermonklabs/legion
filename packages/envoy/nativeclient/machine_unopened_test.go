package nativeclient_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestGoVUnopenedOwnCopyOrdersDeadLetterBeforeGapPosition(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
	if !d.Copy.StoredAt.Equal(storedAt(4)) {
		t.Fatalf("first deliver %+v, want stored time %s", d.Copy, storedAt(4))
	}
	r.live(r.liveCopy(5, 4))
	again := one[nativeclient.Deliver](t, r.fire(nativeclient.TimerHost, r.armedAt(r.host(d.Ticket, nativeclient.HostWait), nativeclient.TimerHost)))
	if !again.Copy.StoredAt.Equal(storedAt(4)) {
		t.Fatalf("retry deliver %+v, want stored time %s", again.Copy, storedAt(4))
	}
	effects := r.host(again.Ticket, nativeclient.HostUnopened)
	none[nativeclient.WritePosition](t, effects)
	none[nativeclient.Deliver](t, effects)
	dl := one[nativeclient.SendDeadLetter](t, effects)
	namesCopy(t, dl, streamA, 4)
	if dl.Request.Reason != native.UnopenedReason || dl.Request.Detail != "" {
		t.Fatalf("dead letter %+v, want reason %q with no detail", dl.Request, native.UnopenedReason)
	}
	effects = r.deadLettered(dl)
	none[nativeclient.Deliver](t, effects)
	w := one[nativeclient.WritePosition](t, effects)
	if p := w.Position; p.MailboxSeq != 4 || p.ReadSeq != 4 || p.Outcome != native.OutcomeGap || p.SourceStreamID != sourceStream || p.SourceSeq != 3 {
		t.Fatalf("position %+v, want copy 4 gap keeping source %s:%d", p, sourceStream, 3)
	}
	if next := one[nativeclient.Deliver](t, r.written(w.Write)); next.Copy.MailboxSeq != 5 || !next.Copy.StoredAt.Equal(storedAt(5)) {
		t.Fatalf("next deliver %+v, want copy 5 with stored time %s", next.Copy, storedAt(5))
	}
}

func TestGoVUnopenedOwnCopyNotFoundWritesAccountedImmediately(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
	r.live(r.liveCopy(5, 4))
	dl := one[nativeclient.SendDeadLetter](t, r.host(d.Ticket, nativeclient.HostUnopened))
	effects := r.deadLetterRefused(dl, listenerwire.CatchupRefusalCopyNotFound)
	none[nativeclient.SendDeadLetter](t, effects)
	none[nativeclient.Deliver](t, effects)
	w := one[nativeclient.WritePosition](t, effects)
	if p := w.Position; p.MailboxSeq != 4 || p.ReadSeq != 4 || p.Outcome != native.OutcomeAccounted || p.SourceStreamID != sourceStream || p.SourceSeq != 3 {
		t.Fatalf("position %+v, want copy 4 accounted keeping source %s:%d", p, sourceStream, 3)
	}
	if next := one[nativeclient.Deliver](t, r.written(w.Write)); next.Copy.MailboxSeq != 5 {
		t.Fatalf("next deliver %+v, want copy 5 after accounted write", next.Copy)
	}
}

func TestGoVUnopenedPredecessorProgressWaitsForDurableDeadLetter(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(10))
	id, p := inheritedOffer(r).Request.Request, inheritedMailbox(t, r, "predecessor")
	r.live(r.catchCopy(id, p, 20, 0))
	d := one[nativeclient.Deliver](t, inheritedResult(r, id, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 20}}, "predecessor0"))
	if !d.Copy.StoredAt.Equal(storedAt(20)) {
		t.Fatalf("predecessor deliver %+v, want stored time %s", d.Copy, storedAt(20))
	}
	effects := r.host(d.Ticket, nativeclient.HostUnopened)
	none[nativeclient.SendInherited](t, effects)
	none[nativeclient.WritePosition](t, effects)
	dl := one[nativeclient.SendDeadLetter](t, effects)
	if dl.Request.Reason != native.UnopenedReason || dl.Request.Detail != "" {
		t.Fatalf("predecessor dead letter %+v, want reason %q", dl.Request, native.UnopenedReason)
	}
	tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
	if p := inheritedTailProgress(tail.Request); len(p) != 0 {
		t.Fatalf("with the dead letter of copy 20 unanswered the tail check reported progress %+v", p)
	}
	r.tailOK(tail.Request.RequestID, streamA, 10)
	effects = r.deadLettered(dl)
	none[nativeclient.WritePosition](t, effects)
	if next := one[nativeclient.SendInherited](t, effects); !slices.Equal(next.Request.Progress, native.ProgressReport{{Session: "predecessor", LastSeq: 20}}) {
		t.Fatalf("predecessor progress %+v, want 20", next.Request.Progress)
	}
	if v := r.view(); v.MailboxSeq != 10 || v.ReadSeq != 10 || v.SourceSeq != 10 {
		t.Fatalf("own position moved by predecessor unopened: %+v", v)
	}
}

func TestGoVUnopenedRoleCopySendsRefusalReceiptUnderItsPair(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	d := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(11, 10))))
	if !d.Copy.StoredAt.Equal(storedAt(11)) {
		t.Fatalf("role deliver %+v, want stored time %s", d.Copy, storedAt(11))
	}
	effects := r.host(d.Ticket, nativeclient.HostUnopened)
	none[nativeclient.SendDeadLetter](t, effects)
	none[nativeclient.WritePosition](t, effects)
	q := one[nativeclient.SendReceipt](t, effects).Request
	if q.ReceiptSeq != 11 || q.HolderGeneration != 1 || q.HolderEpoch != 7 || q.Refusal == nil || q.Refusal.Reason != native.UnopenedReason || q.Refusal.Detail != "" {
		t.Fatalf("role receipt %+v refusal %+v, want unopened refusal of 11 at (1, 7)", q, q.Refusal)
	}
}

func TestGoVUnopenedReplayHasNoStorageEffects(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(5))
	r.settle()
	before := r.view()
	d := one[nativeclient.Deliver](t, r.live(replayFrame(t, copyHeader(t, r.mailbox, streamA, 4), r.mailbox, 4, 3, "operator-1", envelopeBody(t, 4))))
	if d.Copy.Replay != "operator-1" || !d.Copy.StoredAt.Equal(storedAt(4)) {
		t.Fatalf("replayed copy %+v, want operator identity and original stored time %s", d.Copy, storedAt(4))
	}
	effects := r.host(d.Ticket, nativeclient.HostUnopened)
	none[nativeclient.SendDeadLetter](t, effects)
	none[nativeclient.SendReceipt](t, effects)
	none[nativeclient.SendInherited](t, effects)
	none[nativeclient.WritePosition](t, effects)
	none[nativeclient.Arm](t, effects)
	if after := r.view(); after.MailboxSeq != before.MailboxSeq || after.ReadSeq != before.ReadSeq || after.SourceSeq != before.SourceSeq || after.SourceStreamID != before.SourceStreamID || after.Repeats != before.Repeats {
		t.Fatalf("replay changed position: before %+v; after %+v", before, after)
	}
}

func TestGoVUnopenedGoLaneDoesNotOpenALaterCall(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	first := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
	none[nativeclient.Deliver](t, r.live(r.liveCopy(5, 4)))
	effects := r.host(first.Ticket, nativeclient.HostWait)
	none[nativeclient.SendDeadLetter](t, effects)
	none[nativeclient.WritePosition](t, effects)
	none[nativeclient.Deliver](t, effects)
	again := one[nativeclient.Deliver](t, r.fire(nativeclient.TimerHost, r.armedAt(effects, nativeclient.TimerHost)))
	if again.Copy.MailboxSeq != 4 || !again.Copy.StoredAt.Equal(storedAt(4)) {
		t.Fatalf("retry %+v, want the earlier copy and its stored time", again.Copy)
	}
	dl := one[nativeclient.SendDeadLetter](t, r.host(again.Ticket, nativeclient.HostUnopened))
	w := one[nativeclient.WritePosition](t, r.deadLettered(dl))
	if w.Position.Outcome != native.OutcomeGap {
		t.Fatalf("unopened position %+v, want gap", w.Position)
	}
	if next := one[nativeclient.Deliver](t, r.written(w.Write)); next.Copy.MailboxSeq != 5 {
		t.Fatalf("later copy %+v, want copy 5 only after copy 4's durable completion", next.Copy)
	}
}

func TestGoVUnopenedWaitHasNoAgeLimitInTheMachine(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
	for _, age := range []time.Duration{time.Hour, 72 * time.Hour, 73 * time.Hour} {
		effects := r.host(d.Ticket, nativeclient.HostWait)
		none[nativeclient.SendDeadLetter](t, effects)
		none[nativeclient.WritePosition](t, effects)
		d = one[nativeclient.Deliver](t, r.fire(nativeclient.TimerHost, storedAt(4).Add(age)))
		if !d.Copy.StoredAt.Equal(storedAt(4)) || d.Copy.MailboxSeq != 4 {
			t.Fatalf("at age %s retry %+v lost the original copy time", age, d.Copy)
		}
		if p := r.view(); p.MailboxSeq != 3 || p.ReadSeq != 3 || p.SourceSeq != 3 {
			t.Fatalf("at age %s the library completed a wait: %+v", age, p)
		}
	}
	none[nativeclient.WritePosition](t, r.host(d.Ticket, nativeclient.HostWait))
}

func TestGoVUnopenedRejectedForReportAndOtherReason(t *testing.T) {
	t.Parallel()
	t.Run("report", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(10))
		id, p := inheritedOffer(r).Request.Request, inheritedMailbox(t, r, "predecessor")
		r.live(inheritedGapItem(r, id, p, 20, 0))
		g := one[nativeclient.ReportGap](t, inheritedResult(r, id, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 20}}, ""))
		effects := r.host(g.Ticket, nativeclient.HostUnopened)
		none[nativeclient.SendDeadLetter](t, effects)
		none[nativeclient.SendInherited](t, effects)
		one[nativeclient.ReportGap](t, r.fire(nativeclient.TimerHost, r.armedAt(effects, nativeclient.TimerHost)))
	})
	t.Run("other-reason", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
		effects := r.host(d.Ticket, nativeclient.HostOutcome("expired"))
		none[nativeclient.SendDeadLetter](t, effects)
		none[nativeclient.WritePosition](t, effects)
		one[nativeclient.Deliver](t, r.fire(nativeclient.TimerHost, r.armedAt(effects, nativeclient.TimerHost)))
	})
}

func TestGoVUnopenedDropsLateAnswerWhenStreamReplaced(t *testing.T) {
	t.Parallel()
	t.Run("own", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
		tail := one[nativeclient.SendTail](t, r.live(r.liveCopyOf(streamB, 1, 0)))
		r.tailOK(tail.Request.RequestID, streamB, 1)
		effects := r.host(d.Ticket, nativeclient.HostUnopened)
		none[nativeclient.SendDeadLetter](t, effects)
		none[nativeclient.WritePosition](t, effects)
		g := one[nativeclient.ReportGap](t, effects)
		if g.Gap.Kind != native.GapKindStreamReplaced || g.Gap.MailboxStreamID != streamB {
			t.Fatalf("gap %+v, want stream_replaced for %s", g.Gap, streamB)
		}
		if v := r.view(); v.MailboxStreamID != streamA || v.MailboxSeq != 3 || v.ReadSeq != 3 {
			t.Fatalf("view %+v moved position before stream_replaced", v)
		}
	})
	t.Run("role", func(t *testing.T) {
		t.Parallel()
		r := newRoleRig(t, 10)
		r.connect()
		d := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(11, 10))))
		tail := one[nativeclient.SendTail](t, r.live(r.liveCopyOf(streamB, 1, 0)))
		r.tailOK(tail.Request.RequestID, streamB, 1)
		effects := r.host(d.Ticket, nativeclient.HostUnopened)
		none[nativeclient.SendReceipt](t, effects)
		none[nativeclient.SendDeadLetter](t, effects)
		g := one[nativeclient.ReportGap](t, effects)
		if g.Gap.Kind != native.GapKindStreamReplaced || g.Gap.MailboxSubject != r.subject || g.Gap.MailboxStreamID != streamB {
			t.Fatalf("role gap %+v, want stream_replaced of %s for %s", g.Gap, r.subject, streamB)
		}
		if v := r.roleView(); v.Pending != 0 || len(v.Queued) != 0 || v.Committed != 10 {
			t.Fatalf("role view %+v queued a receipt across stream_replaced", v)
		}
	})
}

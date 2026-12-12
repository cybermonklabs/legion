package nativeclient_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// Rule 4, activation: before read_seq reaches the activation point, a live copy only starts the
// next merged read and is never handled live; the merged read delivers it, and the live frame is
// then a duplicate. The bug it catches is a context that hands the host a live copy before its
// activation point, which skips the merged view's earlier copies of other mailboxes.
func TestALiveCopyBeforeTheActivationPointOnlyStartsAMergedRead(t *testing.T) {
	t.Parallel()
	r := newRig(t, withPosition(3, 3))
	r.settle()

	effects := r.live(r.liveCopy(4, 3))
	none[nativeclient.Deliver](t, effects)
	read := one[nativeclient.SendCatchup](t, effects)
	if read.Request.MailboxStreamID != streamA || read.Request.ReadSeq == nil || *read.Request.ReadSeq != 3 || read.Request.MailboxSeq != nil {
		t.Fatalf("catch-up %+v, want the merged view of %s from read_seq 3", read.Request, streamA)
	}
	if v := r.view(); !slices.Equal(v.Live, []uint64{4}) || !v.Reading || v.Activated {
		t.Fatalf("view %+v, want frame 4 buffered, a read in progress and no activation", v)
	}

	id := read.Request.RequestID
	_, _ = r.handled(r.live(r.catchCopy(id, r.mailbox, 4, 3)))
	effects = r.readDone(id, 4, 4)
	wantCounts(t, effects, nativeclient.CountDuplicate)
	none[nativeclient.Deliver](t, effects)
}

// Rule 4, activation: after the activation point, a frame of the context's own mailbox is taken
// by the predecessor check alone. Its Nats-Last-Sequence at mailbox_seq hands it to the host; at
// or behind mailbox_seq it is a duplicate that raises repeats, written within a second with no
// later mail and no move of the position; above mailbox_seq it is a gap, filled by a catch-up read
// from mailbox_seq before that frame or any later one is handled. The bugs it catches are a
// client that delivers past an unfilled gap, one whose duplicate moves the position, and one
// whose repeats wait for the next message to be written.
func TestAfterActivationAnOwnFrameTakesThePredecessorCheckAlone(t *testing.T) {
	t.Parallel()
	t.Run("its predecessor is mailbox_seq", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		effects := r.live(r.liveCopy(4, 3))
		if d := one[nativeclient.Deliver](t, effects); d.Copy.MailboxSeq != 4 {
			t.Fatalf("delivered %+v, want copy 4", d.Copy)
		}
		none[nativeclient.SendCatchup](t, effects)
	})
	t.Run("a duplicate", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(5))
		r.settle()
		effects := r.live(r.liveCopy(4, 3))
		wantCounts(t, effects, nativeclient.CountDuplicate)
		none[nativeclient.Deliver](t, effects)
		none[nativeclient.WritePosition](t, effects)
		if at := r.armedAt(effects, nativeclient.TimerRepeats); !at.Equal(r.now.Add(time.Second)) {
			t.Fatalf("repeats flush armed at %s, want one second after the duplicate", at)
		}
		if v := r.view(); v.MailboxSeq != 5 || v.ReadSeq != 5 || v.Repeats != 1 {
			t.Fatalf("view %+v, want the position at 5 with repeats 1", v)
		}
		w := one[nativeclient.WritePosition](t, r.fire(nativeclient.TimerRepeats, r.now.Add(time.Second)))
		want := *positionAt(r.ctx, 5, 5)
		want.Repeats = 1
		if w.Position != want {
			t.Fatalf("repeats write %+v, want %+v: the position and its outcome unmoved", w.Position, want)
		}
	})
	t.Run("a predecessor above mailbox_seq", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		effects := r.live(r.liveCopy(5, 4))
		none[nativeclient.Deliver](t, effects)
		read := one[nativeclient.SendCatchup](t, effects)
		if got := read.Request.MailboxSeq; got == nil || *got != 3 {
			t.Fatalf("catch-up %+v, want its own mailbox from mailbox_seq 3", read.Request)
		}
		none[nativeclient.Deliver](t, r.live(r.liveCopy(6, 5)))

		id := read.Request.RequestID
		_, effects = r.handled(r.live(r.catchCopy(id, r.mailbox, 4, 3)))
		none[nativeclient.Deliver](t, effects)
		_, _ = r.handled(r.live(r.catchCopy(id, r.mailbox, 5, 4)))
		effects = r.readDone(id, 5, 5)
		// The read filled the gap: frame 5 is behind the position, and frame 6 follows it.
		wantCounts(t, effects, nativeclient.CountDuplicate)
		if d := one[nativeclient.Deliver](t, effects); d.Copy.MailboxSeq != 6 {
			t.Fatalf("delivered %+v, want copy 6 once the gap before it is filled", d.Copy)
		}
	})
}

// Rule 4, activation: a new registration's activation point is its own registration marker, the
// one whose Envoy-Source-Seq is the registration_seq its answer named; a merged read that passes
// it activates the context, which then takes its own live frames by their predecessor. A
// registration marker of another registration passes without activating, below the tail the
// answer captured or above it, as one lies when fan-out writes an earlier registration's marker
// after that capture. The bugs it catches are a context that takes another registration's marker
// for its activation point, the first own registration marker above the captured tail included,
// and one that never activates and so reads its merged view for ever.
func TestOnlyTheMarkerOfTheRegistrationInForceActivatesTheContext(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	tail := one[nativeclient.SendTail](t, effects).Request.RequestID
	reg := one[nativeclient.SendRegistration](t, effects).Request
	if reg.Scope != "scope-o" || !slices.Equal(reg.Projects, []string{"INFRA"}) || !slices.Equal(reg.Topics, []string{originTopic}) {
		t.Fatalf("registration %+v, want the context's scope, projects and follows", reg)
	}
	none[nativeclient.SendCatchup](t, r.tailOK(tail, streamA, 25))

	effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupRegisterAnswer{
		RequestID: reg.RequestID,
		Result: &listenerwire.CatchupRegisterResult{
			MailboxStreamID: streamA, TailSeq: 20, TailAt: r.now, AccountedSeq: 20, AccountedAt: r.now, RegistrationSeq: 9,
		},
	}})
	read := one[nativeclient.SendCatchup](t, effects)
	if read.Request.ReadSeq == nil || *read.Request.ReadSeq != 0 || read.Request.MailboxStreamID != streamA {
		t.Fatalf("catch-up %+v, want the merged view from read_seq 0", read.Request)
	}
	id := read.Request.RequestID

	// The marker of registration 4, an earlier one, below the captured tail.
	effects = r.live(r.catchRegistration(id, r.mailbox, 15, 0, 4))
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.ReportGap](t, effects)
	if v := r.view(); v.Activated || v.ReadSeq != 15 || v.MailboxSeq != 15 {
		t.Fatalf("view %+v, want registration 4's marker 15 passed and no activation", v)
	}
	w, _ := r.handled(r.live(r.catchCopy(id, r.siblingMailbox, 21, 15)))
	if w.Position.RegistrationSeq != 9 || w.Position.ReadSeq != 21 || w.Position.MailboxSeq != 15 {
		t.Fatalf("position %+v, want registration 9 with read_seq 21", w.Position)
	}
	// The marker of registration 7, another earlier one, which fan-out wrote after the captured tail.
	r.live(r.catchRegistration(id, r.mailbox, 22, 21, 7))
	if v := r.view(); v.Activated || v.ReadSeq != 22 || v.MailboxSeq != 22 {
		t.Fatalf("view %+v, want registration 7's marker 22 passed and no activation", v)
	}
	r.live(r.catchRegistration(id, r.mailbox, 23, 22, 9))
	if v := r.view(); !v.Activated || v.ReadSeq != 23 || v.MailboxSeq != 23 {
		t.Fatalf("view %+v, want the context activated at registration 9's marker 23", v)
	}
	none[nativeclient.SendCatchup](t, r.readDone(id, 25, 23))

	effects = r.live(r.liveCopy(26, 23))
	if d := one[nativeclient.Deliver](t, effects); d.Copy.MailboxSeq != 26 {
		t.Fatalf("delivered %+v, want live copy 26 by its predecessor", d.Copy)
	}
}

// Rule 4, activation: a context restored from its position, whose activation point the machine
// does not know, reads its merged view until it passes the registration marker of the position's
// registration_seq, and activates there; the marker of another registration passes without
// activating. The bugs it catches are a restored context that takes the first registration marker
// its read meets for its activation point, and one that cannot activate without registering again.
func TestARestoredContextActivatesOnTheMarkerOfItsPositionsRegistration(t *testing.T) {
	t.Parallel()
	r := newRig(t, withPosition(3, 3))
	read := r.connect(3)
	if read.Request.ReadSeq == nil || *read.Request.ReadSeq != 3 || read.Request.MailboxStreamID != streamA {
		t.Fatalf("catch-up %+v, want the merged view from read_seq 3", read.Request)
	}
	id := read.Request.RequestID

	// The marker of registration 2, an earlier one.
	effects := r.live(r.catchRegistration(id, r.mailbox, 4, 3, 2))
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.ReportGap](t, effects)
	if v := r.view(); v.Activated || v.ReadSeq != 4 || v.MailboxSeq != 4 {
		t.Fatalf("view %+v, want registration 2's marker 4 passed and no activation", v)
	}
	w, _ := r.handled(r.live(r.catchCopy(id, r.siblingMailbox, 5, 4)))
	if w.Position.RegistrationSeq != registrationSeq || w.Position.ReadSeq != 5 || w.Position.MailboxSeq != 4 {
		t.Fatalf("position %+v, want registration %d with read_seq 5", w.Position, registrationSeq)
	}
	r.live(r.catchRegistration(id, r.mailbox, 6, 5, registrationSeq))
	if v := r.view(); !v.Activated || v.ReadSeq != 6 || v.MailboxSeq != 6 {
		t.Fatalf("view %+v, want the context activated at its registration's marker 6", v)
	}
	none[nativeclient.SendCatchup](t, r.readDone(id, 6, 6))

	effects = r.live(r.liveCopy(7, 6))
	if d := one[nativeclient.Deliver](t, effects); d.Copy.MailboxSeq != 7 {
		t.Fatalf("delivered %+v, want live copy 7 by its predecessor", d.Copy)
	}
}

// Rule 6, host delivery: one copy is with the host at a time, in order; the copy goes with its
// publication digest, its verified origin (the origin subject and project fan-out wrote, with no
// agent input for a copy of another family) and decoded envelope; the position is written only
// after the host applied it, and the next copy waits until that write is confirmed. The bug it
// catches is a client that pipelines copies to the host before the last receipt is durable, so a
// crash loses a receipt the host already acted on.
func TestTheHostGetsOneCopyAtATimeAndTheNextWaitsForTheReceipt(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	id := r.connect(3).Request.RequestID

	frame := r.catchCopy(id, r.mailbox, 4, 3)
	d := one[nativeclient.Deliver](t, r.live(frame))
	c := d.Copy
	if c.MailboxSubject != r.mailbox || c.MailboxSeq != 4 || c.PublicationDigest != frame.header[native.HeaderPublicationDigest][0] ||
		c.Origin != (native.Origin{Subject: originTopic, Project: "INFRA"}) || c.Replay != "" || c.Envelope.EventID != "event-4" {
		t.Fatalf("copy %+v, want copy 4's digest, origin and envelope", c)
	}
	none[nativeclient.Deliver](t, r.live(r.catchCopy(id, r.mailbox, 5, 4)))

	effects := r.host(d.Ticket, nativeclient.HostApplied)
	none[nativeclient.Deliver](t, effects)
	w := one[nativeclient.WritePosition](t, effects)
	p := w.Position
	if p.MailboxSeq != 4 || p.ReadSeq != 4 || p.SourceSeq != 4 || p.Outcome != native.OutcomeHandled || p.MailboxStreamID != streamA {
		t.Fatalf("position %+v, want copy 4 handled", p)
	}
	if next := one[nativeclient.Deliver](t, r.written(w.Write)); next.Copy.MailboxSeq != 5 {
		t.Fatalf("delivered %+v, want copy 5 after copy 4's receipt", next.Copy)
	}
}

// Rule 6, host delivery: a copy the host's record already holds advances the position past it as
// a repeat, with repeats raised, and is no handled receipt. The bug it catches is a client that
// counts it as handled, or that does not advance and gives the host the same copy for ever.
func TestAnAlreadyAppliedCopyAdvancesPastItAsARepeat(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
	w := one[nativeclient.WritePosition](t, r.host(d.Ticket, nativeclient.HostAlreadyApplied))
	if p := w.Position; p.Outcome != native.OutcomeRepeat || p.Repeats != 1 || p.MailboxSeq != 4 || p.ReadSeq != 4 {
		t.Fatalf("position %+v, want copy 4 passed as a repeat with repeats 1", p)
	}
}

// Rule 6, host delivery: a host that answers wait or error moves nothing; the same copy goes to
// the host again after Periods.Retry, under a new ticket, and an answer to the old ticket changes
// nothing. The bug it catches is a client that advances the position past a copy the host could
// not handle, or that drops it.
func TestAHostThatWaitsMovesNothingAndGetsTheSameCopyAgain(t *testing.T) {
	t.Parallel()
	for _, outcome := range []nativeclient.HostOutcome{nativeclient.HostWait, nativeclient.HostError} {
		t.Run(string(outcome), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			r.settle()
			d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
			effects := r.host(d.Ticket, outcome)
			none[nativeclient.WritePosition](t, effects)
			at := r.armedAt(effects, nativeclient.TimerHost)
			if !at.Equal(r.now.Add(nativeclient.DefaultRetry)) {
				t.Fatalf("host retry armed at %s, want Periods.Retry from now", at)
			}
			if v := r.view(); !v.HostWaiting || v.MailboxSeq != 3 {
				t.Fatalf("view %+v, want the host waiting and the position at 3", v)
			}
			again := one[nativeclient.Deliver](t, r.fire(nativeclient.TimerHost, at))
			if again.Copy.MailboxSeq != 4 || again.Ticket == d.Ticket {
				t.Fatalf("redelivered %+v, want copy 4 under a new ticket", again)
			}
			effects = r.host(d.Ticket, nativeclient.HostApplied)
			wantCounts(t, effects, nativeclient.CountStaleAnswer)
			none[nativeclient.WritePosition](t, effects)
			one[nativeclient.WritePosition](t, r.host(again.Ticket, nativeclient.HostApplied))
		})
	}
}

// Rule 6, host delivery: a copy of another mailbox, which the merged view reads, advances read_seq
// and source_seq, never mailbox_seq. The bug it catches is a client that moves its own
// mailbox_seq by a sibling's sequence, which other contexts read as its floor and gap detection
// reads as its own last copy.
func TestACopyOfAnotherMailboxAdvancesReadSeqOnly(t *testing.T) {
	t.Parallel()
	r := newRig(t, withPosition(3, 3))
	id := r.connect(3).Request.RequestID
	w, _ := r.handled(r.live(r.catchCopy(id, r.siblingMailbox, 4, 3)))
	if p := w.Position; p.MailboxSeq != 3 || p.ReadSeq != 4 || p.SourceSeq != 4 || p.Outcome != native.OutcomeHandled {
		t.Fatalf("position %+v, want read_seq and source_seq at 4 and mailbox_seq at 3", p)
	}
}

// Rule 7, markers and gaps: a gap marker is shown to the host as a gap, never as a message, and
// passes with outcome gap once the host holds it; a registration marker passes with no host at
// all. The bug it catches is a client that hands the host a gap as a message, or that moves past
// a gap the host never saw.
func TestAGapMarkerIsReportedAsAGapAndPassesWithOutcomeGap(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	id := r.connect(3).Request.RequestID
	effects := r.live(serviceFrame(t, gapHeader(streamA, native.GapKindRepositoryWithheld), r.mailbox, 4, streamA, id, 3, nil))
	none[nativeclient.Deliver](t, effects)
	g := one[nativeclient.ReportGap](t, effects)
	want := nativeclient.Gap{Kind: native.GapKindRepositoryWithheld, MailboxStreamID: streamA, MailboxSubject: r.mailbox, MailboxSeq: 4}
	if g.Gap != want {
		t.Fatalf("gap %+v, want %+v", g.Gap, want)
	}
	if v := r.view(); v.MailboxSeq != 3 {
		t.Fatalf("view %+v, want the position unmoved until the host holds the gap", v)
	}
	w := one[nativeclient.WritePosition](t, r.host(g.Ticket, nativeclient.HostApplied))
	if p := w.Position; p.Outcome != native.OutcomeGap || p.MailboxSeq != 4 || p.ReadSeq != 4 {
		t.Fatalf("position %+v, want the gap passed at 4 with outcome gap", p)
	}

	effects = r.written(w.Write)
	effects = append(effects, r.live(r.catchRegistration(id, r.mailbox, 5, 4, registrationSeq))...)
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.ReportGap](t, effects)
	if v := r.view(); v.ReadSeq != 5 || v.MailboxSeq != 5 {
		t.Fatalf("view %+v, want the registration marker passed at 5", v)
	}
}

// Rule 7, markers and gaps: after a restore, the context's activation point is the
// rebuild_complete marker fan-out writes into its mailbox. The bug it catches is a context that
// keeps the replaced stream's activation and takes live copies of the rebuilt stream by their
// predecessor before the rebuild passed the restore boundary.
func TestTheRebuildCompleteMarkerIsTheActivationPointAfterARestore(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(7))
	_, effects := r.handled(r.tailOK(r.subscribe(), streamB, 9))
	read := one[nativeclient.SendCatchup](t, effects)
	if v := r.view(); v.Activated || v.MailboxStreamID != streamB {
		t.Fatalf("view %+v, want the view under %s and not activated", v, streamB)
	}
	id := read.Request.RequestID
	r.live(serviceFrame(t, rebuildMarkerHeader(streamB), r.mailbox, 2, streamB, id, 0, nil))
	if v := r.view(); !v.Activated || v.MailboxSeq != 2 {
		t.Fatalf("view %+v, want the context activated at its rebuild_complete marker 2", v)
	}
}

// Rule 7, markers and gaps: a retention gap a read's answer names goes to the host before the
// read's first copy at or above its first_seq, among the copies the host has not yet been given.
// The bug it catches is a client that shows the gap after the copies the service placed it before.
func TestARetentionGapAReadNamesGoesBeforeItsCopiesFromFirstSeq(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	id := r.connect(3).Request.RequestID
	d := one[nativeclient.Deliver](t, r.live(r.catchCopy(id, r.mailbox, 4, 3)))
	r.live(r.catchCopy(id, r.mailbox, 5, 4))
	r.live(r.catchCopy(id, r.mailbox, 6, 5))
	none[nativeclient.ReportGap](t, r.step(nativeclient.CatchupAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupCatchupAnswer{
		RequestID: id,
		Result: &listenerwire.CatchupFramesResult{
			MailboxStreamID: streamA, TailSeq: 6, TailAt: r.now, LastFrameSeq: 6,
			Gap: &native.CatchupGap{Kind: native.GapKindRetention, FirstSeq: 5},
		},
	}}))
	w := one[nativeclient.WritePosition](t, r.host(d.Ticket, nativeclient.HostApplied))
	effects := r.written(w.Write)
	none[nativeclient.Deliver](t, effects)
	g := one[nativeclient.ReportGap](t, effects)
	if g.Gap.Kind != native.GapKindRetention || g.Gap.FirstSeq != 5 {
		t.Fatalf("gap %+v, want the read's retention gap from 5", g.Gap)
	}
	effects = r.host(g.Ticket, nativeclient.HostApplied)
	none[nativeclient.WritePosition](t, effects)
	if next := one[nativeclient.Deliver](t, effects); next.Copy.MailboxSeq != 5 {
		t.Fatalf("delivered %+v, want copy 5 after the gap", next.Copy)
	}
}

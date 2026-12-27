package nativeclient_test

import (
	"reflect"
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
		want := *activatedPosition(r.ctx, 5)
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
// registration marker of another registration starts a tail check, which commits nothing, and
// passes without activating once catch-up answers the registration in force at the position's pair,
// below the tail the answer captured or above it, as one lies when fan-out writes an earlier
// registration's marker after that capture. Each marker, the activation point too, carries nothing
// for the host: it is written with outcome accounted at the marker, and the read's end above the
// marker likewise. The bugs it catches are a context that takes another registration's marker for
// its activation point, the first own registration marker above the captured tail included, one
// that takes a marker's pair without asking catch-up, one that never
// activates and so reads its merged view for ever, and one that writes its activation point as a
// handled copy.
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

	effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx,
		RequestID: reg.RequestID,
		Result: &listenerwire.CatchupRegisterResult{
			Commit: commitOf(reg, 9, 20, r.now), MailboxStreamID: streamA, AccountedSeq: 20, AccountedAt: r.now,
		},
	})
	read := one[nativeclient.SendCatchup](t, r.written(one[nativeclient.WritePosition](t, effects).Write))
	if read.Request.ReadSeq == nil || *read.Request.ReadSeq != 0 || read.Request.MailboxStreamID != streamA {
		t.Fatalf("catch-up %+v, want the merged view from read_seq 0", read.Request)
	}
	id := read.Request.RequestID

	// The marker of registration 4, an earlier one, below the captured tail.
	pair := native.ContextRetirementPair{Seq: 9, Stream: registrationStream}
	effects = r.inForce(r.live(r.catchRegistration(id, r.mailbox, 15, 0, 4)), pair, 20, r.now)
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.ReportGap](t, effects)
	if v := r.view(); v.Activated || v.ReadSeq != 15 || v.MailboxSeq != 0 {
		t.Fatalf("view %+v, want registration 4's marker 15 passed with mailbox_seq 0 and no activation", v)
	}
	w, _ := r.accounted(effects)
	if p := w.Position; p.RegistrationSeq != 9 || p.ReadSeq != 15 || p.MailboxSeq != 0 || p.SourceStreamID != "" || p.SourceSeq != 0 {
		t.Fatalf("marker 15's write %+v, want registration 9 at read_seq 15 with mailbox_seq 0 and the empty source pair", p)
	}
	w, _ = r.handled(r.live(r.catchCopy(id, r.siblingMailbox, 21, 15)))
	if w.Position.RegistrationSeq != 9 || w.Position.ReadSeq != 21 || w.Position.MailboxSeq != 0 {
		t.Fatalf("position %+v, want registration 9 with read_seq 21 and mailbox_seq 0", w.Position)
	}
	// The marker of registration 7, another earlier one, which fan-out wrote after the captured tail.
	effects = r.inForce(r.live(r.catchRegistration(id, r.mailbox, 22, 21, 7)), pair, 20, r.now)
	if v := r.view(); v.Activated || v.ReadSeq != 22 || v.MailboxSeq != 0 {
		t.Fatalf("view %+v, want registration 7's marker 22 passed with mailbox_seq 0 and no activation", v)
	}
	r.accounted(effects)
	effects = r.live(r.catchRegistration(id, r.mailbox, 23, 22, 9))
	if v := r.view(); !v.Activated || v.ReadSeq != 23 || v.MailboxSeq != 23 {
		t.Fatalf("view %+v, want the context activated at registration 9's marker 23", v)
	}
	w, _ = r.accounted(effects)
	if p := w.Position; p.ReadSeq != 23 || p.MailboxSeq != 23 || p.SourceStreamID != sourceStream || p.SourceSeq != 21 {
		t.Fatalf("activation point 23's write %+v, want read_seq and mailbox_seq 23 with copy 21's source pair", p)
	}
	effects = r.readDone(id, 25, 23)
	none[nativeclient.SendCatchup](t, effects)
	if w, _ = r.accounted(effects); w.Position.ReadSeq != 25 || w.Position.MailboxSeq != 23 {
		t.Fatalf("the read's end wrote %+v, want read_seq at its tail 25 and mailbox_seq at the marker 23", w.Position)
	}

	effects = r.live(r.liveCopy(26, 23))
	if d := one[nativeclient.Deliver](t, effects); d.Copy.MailboxSeq != 26 {
		t.Fatalf("delivered %+v, want live copy 26 by its predecessor", d.Copy)
	}
}

// Rule 4, activation: a context restored from its position, whose activation point the machine
// does not know, reads its merged view until it passes the registration marker of the position's
// registration_seq, and activates there; the marker of another registration starts a tail check
// and passes without activating once catch-up answers the position's pair. Each marker is written
// with outcome accounted, the activation point at read_seq and mailbox_seq at the marker with the
// source pair and watermark it had kept. The bugs it catches are a restored context that takes the
// first registration marker its read meets for its activation point, one that cannot activate
// without registering again, and one whose activation point's write drops the source pair or names
// a handled copy.
func TestARestoredContextActivatesOnTheMarkerOfItsPositionsRegistration(t *testing.T) {
	t.Parallel()
	r := newRig(t, withPosition(3, 3))
	read := r.connect(3)
	if read.Request.ReadSeq == nil || *read.Request.ReadSeq != 3 || read.Request.MailboxStreamID != streamA {
		t.Fatalf("catch-up %+v, want the merged view from read_seq 3", read.Request)
	}
	id := read.Request.RequestID

	// The marker of registration 2, an earlier one.
	effects := r.inForce(r.live(r.catchRegistration(id, r.mailbox, 4, 3, 2)), native.ContextRetirementPair{Seq: registrationSeq, Stream: registrationStream}, 3, t0)
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.ReportGap](t, effects)
	if v := r.view(); v.Activated || v.ReadSeq != 4 || v.MailboxSeq != 3 {
		t.Fatalf("view %+v, want registration 2's marker 4 passed with mailbox_seq 3 and no activation", v)
	}
	r.accounted(effects)
	w, _ := r.handled(r.live(r.catchCopy(id, r.siblingMailbox, 5, 4)))
	if w.Position.RegistrationSeq != registrationSeq || w.Position.ReadSeq != 5 || w.Position.MailboxSeq != 3 {
		t.Fatalf("position %+v, want registration %d with read_seq 5 and mailbox_seq 3", w.Position, registrationSeq)
	}
	effects = r.live(r.catchRegistration(id, r.mailbox, 6, 5, registrationSeq))
	if v := r.view(); !v.Activated || v.ReadSeq != 6 || v.MailboxSeq != 6 {
		t.Fatalf("view %+v, want the context activated at its registration's marker 6", v)
	}
	w, _ = r.accounted(effects)
	want := *activatedPosition(r.ctx, 6)
	want.SourceSeq, want.AccountedSeq, want.Outcome = 5, 3, native.OutcomeAccounted
	if w.Position != want {
		t.Fatalf("activation point 6's write %+v, want %+v: read_seq and mailbox_seq at the marker, copy 5's source pair and the watermark kept", w.Position, want)
	}
	effects = r.readDone(id, 6, 6)
	none[nativeclient.SendCatchup](t, effects)
	none[nativeclient.WritePosition](t, effects)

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

func TestAnOwnCopyHandledBeforeActivationMovesTheMailboxAndSourcePositions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		outcome nativeclient.HostOutcome
		want    native.PositionOutcome
		repeats uint64
	}{
		{nativeclient.HostApplied, native.OutcomeHandled, 0},
		{nativeclient.HostAlreadyApplied, native.OutcomeRepeat, 1},
	} {
		t.Run(string(tc.outcome), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, withPosition(3, 3))
			id := r.connect(3).Request.RequestID
			d := one[nativeclient.Deliver](t, r.live(r.catchCopy(id, r.mailbox, 4, 3)))
			if v := r.view(); v.MailboxSeq != 3 || v.ReadSeq != 3 || v.SourceSeq != 3 || v.Activated {
				t.Fatalf("view %+v, want no progress before the host answers", v)
			}
			w := one[nativeclient.WritePosition](t, r.host(d.Ticket, tc.outcome))
			want := *positionAt(r.ctx, 4, 4)
			want.AccountedSeq, want.Outcome, want.Repeats = 3, tc.want, tc.repeats
			if w.Position != want {
				t.Fatalf("host answer wrote %+v, want %+v before activation", w.Position, want)
			}
			r.written(w.Write)
			w, _ = r.accounted(r.live(r.catchRegistration(id, r.mailbox, 5, 4, registrationSeq)))
			want.MailboxSeq, want.ReadSeq, want.Activated, want.Outcome = 5, 5, true, native.OutcomeAccounted
			if w.Position != want {
				t.Fatalf("activation marker wrote %+v, want %+v with the handled copy's source pair", w.Position, want)
			}
		})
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

func TestAGapMarkerIsReportedAsAGapAndPassesWithOutcomeGap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		active     bool
		mailboxSeq uint64
	}{
		{"before activation", false, 4},
		{"after activation", true, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			configure := withPosition(3, 3)
			if tc.active {
				configure = activatedAt(3)
			}
			r := newRig(t, configure)
			id := r.connect(3).Request.RequestID
			effects := r.live(serviceFrame(t, gapHeader(streamA, native.GapKindRepositoryWithheld), r.mailbox, 4, streamA, id, 3, nil))
			none[nativeclient.Deliver](t, effects)
			g := one[nativeclient.ReportGap](t, effects)
			want := nativeclient.Gap{Kind: native.GapKindRepositoryWithheld, MailboxStreamID: streamA, MailboxSubject: r.mailbox, MailboxSeq: 4}
			if !reflect.DeepEqual(g.Gap, want) {
				t.Fatalf("gap %+v, want %+v", g.Gap, want)
			}
			if v := r.view(); v.MailboxSeq != 3 || v.ReadSeq != 3 || v.Activated != tc.active {
				t.Fatalf("view %+v, want the position unmoved until the host holds the gap", v)
			}
			w := one[nativeclient.WritePosition](t, r.host(g.Ticket, nativeclient.HostApplied))
			wantPosition := *positionAt(r.ctx, 4, 4)
			wantPosition.SourceSeq, wantPosition.AccountedSeq, wantPosition.Activated, wantPosition.Outcome = 3, 3, tc.active, native.OutcomeGap
			if w.Position != wantPosition {
				t.Fatalf("recorded gap wrote %+v, want %+v", w.Position, wantPosition)
			}
			effects = r.written(w.Write)
			effects = append(effects, r.live(serviceFrame(t, rebuildMarkerHeader(streamA), r.mailbox, 5, streamA, id, 4, nil))...)
			none[nativeclient.Deliver](t, effects)
			none[nativeclient.ReportGap](t, effects)
			w = one[nativeclient.WritePosition](t, effects)
			wantPosition.MailboxSeq, wantPosition.ReadSeq, wantPosition.Outcome = tc.mailboxSeq, 5, native.OutcomeAccounted
			if w.Position != wantPosition {
				t.Fatalf("no-host marker after the recorded gap wrote %+v, want %+v", w.Position, wantPosition)
			}
			r.written(w.Write)
		})
	}
}

func TestAMarkerIsWrittenWithOutcomeAccountedAndKeepsTheSourcePair(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		active     bool
		sibling    bool
		mailboxSeq uint64
	}{
		{"own before activation", false, false, 3},
		{"own after activation", true, false, 4},
		{"sibling before activation", false, true, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			configure := withPosition(3, 3)
			if tc.active {
				configure = activatedAt(3)
			}
			r := newRig(t, configure)
			id := r.connect(3).Request.RequestID
			mailbox := r.mailbox
			if tc.sibling {
				mailbox = r.siblingMailbox
			}
			effects := r.live(serviceFrame(t, rebuildMarkerHeader(streamA), mailbox, 4, streamA, id, 3, nil))
			none[nativeclient.Deliver](t, effects)
			none[nativeclient.ReportGap](t, effects)
			w := one[nativeclient.WritePosition](t, effects)
			want := *positionAt(r.ctx, tc.mailboxSeq, 4)
			want.SourceSeq, want.AccountedSeq, want.Activated, want.Outcome = 3, 3, tc.active, native.OutcomeAccounted
			if w.Position != want {
				t.Fatalf("marker 4's write %+v, want %+v with the source pair and watermark kept", w.Position, want)
			}
			none[nativeclient.Deliver](t, r.live(r.catchCopy(id, r.mailbox, 5, 4)))
			d := one[nativeclient.Deliver](t, r.written(w.Write))
			if d.Copy.MailboxSeq != 5 {
				t.Fatalf("delivered %+v, want copy 5 once the marker's write is durable", d.Copy)
			}
			w = one[nativeclient.WritePosition](t, r.host(d.Ticket, nativeclient.HostApplied))
			want.MailboxSeq, want.ReadSeq, want.SourceSeq, want.Outcome = 5, 5, 5, native.OutcomeHandled
			if w.Position != want {
				t.Fatalf("copy 5's write %+v, want %+v after host handling", w.Position, want)
			}
			r.written(w.Write)
		})
	}
}

func TestAWithheldCopyMovesTheOwnMailboxOnlyAfterActivation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		active     bool
		mailboxSeq uint64
	}{
		{"before", false, 3},
		{"after", true, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			configure := withPosition(3, 3)
			if tc.active {
				configure = activatedAt(3)
			}
			r := newRig(t, configure)
			id := r.connect(4).Request.RequestID
			effects := r.live(cellWithheld(t, r, id, 4, 3))
			none[nativeclient.Deliver](t, effects)
			none[nativeclient.ReportGap](t, effects)
			w := one[nativeclient.WritePosition](t, effects)
			want := *positionAt(r.ctx, tc.mailboxSeq, 4)
			want.SourceSeq, want.AccountedSeq, want.Activated, want.Outcome = 3, 3, tc.active, native.OutcomeGap
			if w.Position != want {
				t.Fatalf("withheld copy wrote %+v, want %+v without host handling", w.Position, want)
			}
			r.written(w.Write)
			r.now = t0.Add(time.Hour)
			effects = r.readDone(id, 4, 4)
			if got := one[nativeclient.WithheldCopies](t, effects); got.Context != r.ctx || got.Count != 1 {
				t.Fatalf("withheld notice %+v, want one withheld copy for request %s", got, id)
			}
			w, _ = r.accounted(effects)
			want.AccountedSeq, want.AccountedAt, want.Outcome = 4, r.now, native.OutcomeAccounted
			if w.Position != want {
				t.Fatalf("completed read wrote %+v, want %+v with the own mailbox floor kept", w.Position, want)
			}
		})
	}
}

// restoredRig is a rig whose context, activated at position (7, 7) under streamA with
// registration registrationSeq, connects to a mailbox stream a restore replaced (replacedRead). It
// returns the rig and the request id of the merged read from 0 under streamB that follows.
func restoredRig(t *testing.T, through *uint64) (*rig, string) {
	t.Helper()
	r := newRig(t, activatedAt(7))
	return r, r.replacedRead(through)
}

// replacedRead connects the rig's context, whose position is under streamA, to a mailbox stream a
// restore replaced: the tail answer names the new identity streamB with through as its
// restored_through (nil for none), and the host holds the stream_replaced gap. It returns the
// request id of the merged read from 0 under streamB that follows.
func (r *rig) replacedRead(through *uint64) string {
	r.t.Helper()
	_, effects := r.handled(r.tailRestored(r.subscribe(), streamB, 9, through))
	read := one[nativeclient.SendCatchup](r.t, effects).Request
	if read.ReadSeq == nil || *read.ReadSeq != 0 || read.MailboxStreamID != streamB {
		r.t.Fatalf("catch-up %+v, want the merged view from read_seq 0 under %s", read, streamB)
	}
	if v := r.view(); v.Activated || v.MailboxStreamID != streamB {
		r.t.Fatalf("view %+v, want the view under %s and not activated", v, streamB)
	}
	return read.RequestID
}

func (r *rig) restoredMarker(id string, stored map[string][]string, seq, last uint64, activated bool) {
	r.t.Helper()
	before := r.view()
	effects := r.live(serviceFrame(r.t, stored, r.mailbox, seq, streamB, id, last, nil))
	mailboxSeq := before.MailboxSeq
	if activated {
		mailboxSeq = seq
	}
	none[nativeclient.Deliver](r.t, effects)
	wantCounts(r.t, effects)
	if v := r.view(); v.ReadSeq != seq || v.MailboxSeq != mailboxSeq || v.Activated != activated {
		r.t.Fatalf("view %+v after marker %d, want read_seq %d, mailbox_seq %d and activated %t", v, seq, seq, mailboxSeq, activated)
	}
	w, _ := r.accounted(effects)
	if p := w.Position; p.ReadSeq != seq || p.MailboxSeq != mailboxSeq || p.SourceStreamID != before.SourceStreamID || p.SourceSeq != before.SourceSeq {
		r.t.Fatalf("marker %d's write %+v, want read_seq %d, mailbox_seq %d with the source pair %s/%d kept", seq, p, seq, mailboxSeq, before.SourceStreamID, before.SourceSeq)
	}
}

// restoredSibling has the host handle the sibling's copy of source seq, stored at seq under
// streamB, a frame of read id chained to last, and requires the context not activated after it.
// The restored view's watermark is void, so its read shows a retention gap before its first copy,
// which the host records first.
func (r *rig) restoredSibling(id string, seq, last uint64) {
	r.t.Helper()
	effects := r.live(serviceFrame(r.t, copyHeader(r.t, r.siblingMailbox, streamB, seq), r.siblingMailbox, seq, streamB, id, last, envelopeBody(r.t, seq)))
	if gaps := all[nativeclient.ReportGap](effects); len(gaps) == 1 && gaps[0].Gap.Kind == native.GapKindRetention {
		effects = r.host(gaps[0].Ticket, nativeclient.HostApplied)
	}
	r.handled(effects)
	if v := r.view(); v.ReadSeq != seq || v.Activated {
		r.t.Fatalf("view %+v after the sibling's copy %d, want it handled and the context not activated", v, seq)
	}
}

// Rule 7, restore case 1: a context whose registration marker the restore kept, stored at
// restored_through 3, reads its merged view past that marker and past the sibling's copies on both
// sides of it, and activates at the marker that fan-out's rebuild stores again above
// restored_through; the rebuild_complete after it and the sibling's copy after that change nothing.
// The bugs it catches are a context that keeps the replaced stream's activation and takes live
// copies of the rebuilt stream by their predecessor, one that activates at a kept marker, which the
// restore's snapshot holds from before the restore, one that takes a marker at restored_through for
// one above it, and one that activates at the rebuild_complete.
func TestARestoredContextWhoseMarkerTheRestoreKeptActivatesAtTheMarkerStoredAgainAboveIt(t *testing.T) {
	t.Parallel()
	through := uint64(3)
	r, id := restoredRig(t, &through)
	r.restoredSibling(id, 2, 0)
	r.restoredMarker(id, registrationMarkerHeader(streamB, registrationSeq), 3, 2, false)
	r.restoredSibling(id, 4, 3)
	r.restoredMarker(id, registrationMarkerHeader(streamB, registrationSeq), 5, 4, true)
	r.restoredMarker(id, rebuildMarkerHeader(streamB), 6, 5, true)
	effects := r.live(serviceFrame(t, copyHeader(t, r.siblingMailbox, streamB, 7), r.siblingMailbox, 7, streamB, id, 6, envelopeBody(t, 7)))
	none[nativeclient.Deliver](t, effects)
	wantCounts(t, effects, nativeclient.CountNotInView)
	if point, known := r.activation(); !known || point != 5 {
		t.Fatalf("activation = %d, %t; want the marker stored again at 5", point, known)
	}
}

// Rule 7, restore case N: a context whose registration fan-out applied only after the rebuild has
// its registration marker above restored_through, and no stream_replaced or rebuild_complete
// marker in its mailbox: it reads the sibling's copies before its marker and activates at the
// marker. The bug it catches is a context that activates only at a rebuild_complete marker, and so
// reads its merged view for ever.
func TestARestoredContextRegisteredAfterTheRebuildActivatesAtItsMarker(t *testing.T) {
	t.Parallel()
	through := uint64(3)
	r, id := restoredRig(t, &through)
	r.restoredSibling(id, 2, 0)
	r.restoredSibling(id, 4, 2)
	r.restoredMarker(id, registrationMarkerHeader(streamB, registrationSeq), 5, 4, true)
}

// Rule 7, restore case of a re-stored marker: a registration marker the restore lost and the
// rebuild stores again is above restored_through, after the sibling's copies of earlier sources,
// which fan-out writes before it in source order. The context reads those copies, activates at the
// marker in its place in stored order, and takes no sibling copy after it, the rebuild_complete
// marker that follows changing nothing. The bugs it catches are a context that activates before it
// read the copies ahead of its marker, and one that activates only at the rebuild_complete marker,
// so that its view takes the sibling's copy after its activation point.
func TestARegistrationMarkerTheRebuildStoresAgainActivatesInItsPlace(t *testing.T) {
	t.Parallel()
	through := uint64(2)
	r, id := restoredRig(t, &through)
	r.restoredSibling(id, 3, 0)
	r.restoredSibling(id, 4, 3)
	r.restoredMarker(id, registrationMarkerHeader(streamB, registrationSeq), 5, 4, true)
	effects := r.live(serviceFrame(t, copyHeader(t, r.siblingMailbox, streamB, 6), r.siblingMailbox, 6, streamB, id, 5, envelopeBody(t, 6)))
	none[nativeclient.Deliver](t, effects)
	wantCounts(t, effects, nativeclient.CountNotInView)
	r.restoredMarker(id, rebuildMarkerHeader(streamB), 7, 6, true)
}

// Rule 7: a tail answer for a new identity that names no restored_through says no recorded restore
// kept a copy of the stream, so the registration marker in force activates the context and a
// rebuild_complete marker does not. The context restarts from its position under streamA at the
// pair of Q, a registration that committed after the restore under streamB, whose registered
// write kept the position's identity: fan-out stores Q's marker after streamB's rebuild_complete
// marker. The bug it catches is a context that waits for a boundary the answer cannot name, and so
// reads its merged view for ever.
func TestWithNoRestoredThroughTheRegistrationInForceActivatesARestoredContext(t *testing.T) {
	t.Parallel()
	q := native.ContextRetirementPair{Seq: 9, Stream: registrationStream}
	r := newRig(t, func(cc *nativeclient.ContextConfig) {
		withPosition(7, 0)(cc)
		cc.Position.RegistrationSeq = q.Seq
	})
	r.registrations[r.ctx] = tailRegistrationOf(q, streamB, r.now)
	id := r.replacedRead(nil)
	r.restoredMarker(id, rebuildMarkerHeader(streamB), 1, 0, false)
	r.restoredSibling(id, 2, 1)
	r.restoredMarker(id, registrationMarkerHeader(streamB, q.Seq), 3, 2, true)
}

// Rule 7: an unavailable tail answer for a restored stream establishes no identity, writes no
// position and gives the host nothing; only the retry's successful answer starts the
// stream_replaced path, with its boundary. The bug it catches is a client that takes the refusal
// as an answer with no boundary and activates at a marker the restore kept.
func TestAnUnavailableRestoreTailWaitsForASuccessfulAnswer(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(7))
	tail := r.subscribe()
	before := r.view()
	r.live(republished(t, registrationMarkerHeader(streamB, registrationSeq), r.mailbox, 1, 0, nil))
	wait := uint64(1000)
	effects := r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
		RequestID: tail, Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &wait},
	}})
	none[nativeclient.ReportGap](t, effects)
	none[nativeclient.WritePosition](t, effects)
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.SendCatchup](t, effects)
	if v := r.view(); v.Held != "" || v.MailboxStreamID != before.MailboxStreamID || v.MailboxSeq != before.MailboxSeq || v.ReadSeq != before.ReadSeq {
		t.Fatalf("unavailable established an identity or changed position: %+v, before %+v", v, before)
	}
	next := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerTail, r.armedAt(effects, nativeclient.TimerTail)))
	if next.Request.RequestID == tail {
		t.Fatal("tail retry reused the refused attempt's id")
	}
	through := uint64(1)
	gap := one[nativeclient.ReportGap](t, r.tailRestored(next.Request.RequestID, streamB, 4, &through))
	_, effects = r.handled([]nativeclient.Effect{gap})
	read := one[nativeclient.SendCatchup](t, effects).Request.RequestID
	r.restoredMarker(read, registrationMarkerHeader(streamB, registrationSeq), 1, 0, false)
	r.restoredSibling(read, 2, 1)
	r.restoredMarker(read, registrationMarkerHeader(streamB, registrationSeq), 3, 2, true)
}

func TestNoTailCheckGoesWithinTheIntervalOfAnUnavailableAnswer(t *testing.T) {
	t.Parallel()
	wait := uint64(10_000)
	refused := func(t *testing.T, r *rig, id string) time.Time {
		t.Helper()
		effects := r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
			RequestID: id, Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &wait},
		}})
		none[nativeclient.SendTail](t, effects)
		at := r.armedAt(effects, nativeclient.TimerTail)
		if want := r.now.Add(10 * time.Second); !at.Equal(want) {
			t.Fatalf("the tail check goes again at %s, want %s, the interval the answer names", at, want)
		}
		return at
	}
	t.Run("the context's own loss marker", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(4))
		r.settle()
		at := refused(t, r, one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat))).Request.RequestID)
		g := one[nativeclient.ReportGap](t, r.live(republished(t, amendedMarker(native.GapKindContextUnknown, r.ctx), r.mailbox, 5, 4, nil)))
		r.live(r.liveCopy(6, 5))
		effects := r.host(g.Ticket, nativeclient.HostApplied)
		none[nativeclient.SendTail](t, effects)
		effects = r.written(one[nativeclient.WritePosition](t, effects).Write)
		none[nativeclient.SendTail](t, effects)
		none[nativeclient.Deliver](t, effects)
		check := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerTail, at)).Request.RequestID
		read := one[nativeclient.SendCatchup](t, r.tailOK(check, streamA, 6)).Request.RequestID
		if d := one[nativeclient.Deliver](t, r.live(r.catchCopy(read, r.mailbox, 6, 5))); d.Copy.MailboxSeq != 6 {
			t.Fatalf("delivered copy %d after the tail check, want 6", d.Copy.MailboxSeq)
		}
	})
	t.Run("a position found under another identity", func(t *testing.T) {
		t.Parallel()
		r, tail, first := startedWithNoRecord(t)
		at := refused(t, r, tail)
		found := *activatedPosition(r.ctx, 12)
		none[nativeclient.SendTail](t, r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: first.Write, Position: found}))
		one[nativeclient.SendTail](t, r.fire(nativeclient.TimerTail, at))
	})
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

func TestARetentionGapOnAnExcludedSiblingSurvivesActivation(t *testing.T) {
	t.Parallel()
	r := newRig(t, withPosition(3, 3))
	id := r.connect(6).Request.RequestID
	marker := one[nativeclient.WritePosition](t, r.live(r.catchRegistration(id, r.mailbox, 4, 3, registrationSeq)))
	sibling := r.catchCopy(id, r.siblingMailbox, 5, 4)
	sibling.header[native.HeaderGapKind] = []string{native.GapKindRetention}
	sibling.header[native.HeaderGapFirstSeq] = []string{"5"}
	none[nativeclient.ReportGap](t, r.live(sibling))
	none[nativeclient.Deliver](t, r.live(r.catchCopy(id, r.mailbox, 6, 5)))
	r.readDone(id, 6, 6)

	effects := r.written(marker.Write)
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.WritePosition](t, effects)
	gap := one[nativeclient.ReportGap](t, effects)
	want := nativeclient.Gap{Kind: native.GapKindRetention, MailboxStreamID: streamA, FirstSeq: 5}
	if !reflect.DeepEqual(gap.Gap, want) {
		t.Fatalf("gap %+v, want the merged attempt's retention gap %+v", gap.Gap, want)
	}
	if v := r.view(); !v.Activated || v.MailboxSeq != 4 || v.ReadSeq != 4 || v.SourceSeq != 3 {
		t.Fatalf("position changed before the retention report succeeded: %+v", v)
	}
	effects = r.host(gap.Ticket, nativeclient.HostWait)
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.WritePosition](t, effects)
	retry := one[nativeclient.ReportGap](t, r.fire(nativeclient.TimerHost, r.armedAt(effects, nativeclient.TimerHost)))
	if !reflect.DeepEqual(retry.Gap, want) {
		t.Fatalf("retried gap %+v, want %+v", retry.Gap, want)
	}
	effects = r.host(retry.Ticket, nativeclient.HostApplied)
	none[nativeclient.ReportGap](t, effects)
	none[nativeclient.WritePosition](t, effects)
	wantCounts(t, effects, nativeclient.CountNotInView)
	copy := one[nativeclient.Deliver](t, effects)
	if copy.Copy.MailboxSubject != r.mailbox || copy.Copy.MailboxSeq != 6 {
		t.Fatalf("delivered %+v, want own copy 6 and no sibling copy", copy.Copy)
	}
	w, _ := r.handled(effects)
	if p := w.Position; p.MailboxSeq != 6 || p.ReadSeq != 6 || p.SourceSeq != 6 || p.Outcome != native.OutcomeHandled {
		t.Fatalf("position %+v, want only the host-handled own copy's progress", p)
	}
}

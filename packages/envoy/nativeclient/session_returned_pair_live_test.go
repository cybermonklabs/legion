//go:build natslive

package nativeclient_test

import (
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// libs-v-merged-view-go, the restarts after activation (r1 to r3) and the returned pairs (q1 to
// q10), on real NATS with the scripted stand-in of the catch-up service
// (session_standin_script_live_test.go). The stand-in answers the read of an activated context from
// the context's own subject alone, as the catch-up service does, so a sibling's copy that the context
// passed over comes again only once the library starts its view again.

// The messages of these histories: N's own copy and a sibling's, which N handles before its marker;
// the sibling's copy that only the merged view holds; and later copies of N's own subject.
const (
	ownMessage     = 1
	siblingMessage = 2
	lostMessage    = 7
	laterMessage   = 8
	furtherMessage = 9
)

// eventOf is the event id of the session's message n (liveRig.envelope).
func eventOf(n int) string { return fmt.Sprintf("live-event-%d", n) }

// registeredAt is the registration a tail check is answered with: the pair in force and its first
// watermark.
type registeredAt struct {
	pair         native.ContextRetirementPair
	accountedSeq uint64
	accountedAt  time.Time
}

// awaitAnswered is awaitView of session s, which meanwhile answers each tail check of the rig's
// context registered at reg.
func (x *reportRig) awaitAnswered(t *testing.T, s *nativeclient.Session, reg registeredAt, what string, holds func(nativeclient.ContextView) bool) nativeclient.ContextView {
	t.Helper()
	return x.awaitView(s, what, func(v nativeclient.ContextView) bool {
		if failures := x.s.failures.all(); len(failures) != 0 {
			t.Fatalf("the stand-in failed: %v", failures)
		}
		for c := x.s.takeOf(x.ctx, listenerwire.CatchupVerbTail); c != nil; c = x.s.takeOf(x.ctx, listenerwire.CatchupVerbTail) {
			x.s.tailRegistered(t, c, reg.pair, reg.accountedSeq, reg.accountedAt)
		}
		return holds(v)
	})
}

// registrationSource is where a registration's record stands: its ENVOY_NOTIFICATIONS identity and
// its sequence there, which its marker names.
type registrationSource struct {
	identity string
	seq      uint64
}

// activatedRig is a registeredRig whose context N has handled a copy of its own subject and a
// sibling's, both stored before the marker of its pair A, and is activated at that marker.
type activatedRig struct {
	*reportRig
	n    *nativeclient.Session
	runs int
	// a is N's registration; b and c are the ones its pair moves to.
	a, b, c registrationSource
	// force is the registration that N's tail checks are answered with.
	force registeredAt
	// last is the last item stored in N's own mailbox, and views how many reads of its view from 0
	// N owes.
	last  uint64
	views int
}

// newActivatedRig starts N once stored, where it is not nil, has stored what stands after N's marker.
func newActivatedRig(t *testing.T, stored func(*activatedRig)) *activatedRig {
	t.Helper()
	x := &activatedRig{reportRig: registeredRig(t, 35), views: 1}
	x.a = registrationSource{x.writer.NotificationsIdentity(), 35}
	x.b = registrationSource{"restored-notifications-" + id.New(), 40}
	x.c = registrationSource{"third-notifications-" + id.New(), 45}
	// The first read that ends more than an hour after this watermark writes N's own.
	x.storePosition(native.NativePosition{AccountedAt: time.Now().Add(-2 * time.Hour).UTC(), Outcome: native.OutcomeRegistered})
	x.own(ownMessage)
	x.sibling(siblingMessage)
	x.marker = x.mark(t, x.a)
	x.inForce(t, x.a)
	if stored != nil {
		stored(x)
	}
	x.startN(t)
	x.passes(t)
	if point, known := x.activation(x.n); !known || point != x.marker {
		t.Fatalf("precondition: N activated at (%d, %t), want its marker %d", point, known, x.marker)
	}
	x.agentHas(t, ownMessage, siblingMessage)
	return x
}

func (x *activatedRig) own(n int) uint64 {
	x.t.Helper()
	x.last = x.store(n)
	return x.last
}

func (x *activatedRig) sibling(n int) uint64 {
	x.t.Helper()
	return x.writer.SessionCopy(catchuptest.SessionCopy{SessionID: liveSession, ContextID: contextOf(x.t, "DOCS"), SourceSeq: uint64(n), Data: x.envelope(n)})
}

// mark stores the marker of src in N's mailbox, as a new message.
func (x *activatedRig) mark(t *testing.T, src registrationSource) uint64 {
	t.Helper()
	x.last = storeRegistrationMarkerUnder(t, x.liveRig, src.identity, src.seq)
	return x.last
}

// expire removes the item at seq from the mailboxes, as its time limit does.
func (x *activatedRig) expire(t *testing.T, seq uint64) {
	t.Helper()
	mailboxes, err := x.operator.Stream(testwait.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	if err := mailboxes.DeleteMsg(testwait.Context(t), seq); err != nil {
		t.Fatal(err)
	}
}

// inForce has N's tail checks answered registered at src from now on, with a first watermark at A's
// marker and at a moment of its own, which tells a write that took it from every other.
func (x *activatedRig) inForce(t *testing.T, src registrationSource) {
	t.Helper()
	x.force = registeredAt{pairOf(t, src.identity, src.seq), x.marker, time.Now().UTC()}
}

func (x *activatedRig) startN(t *testing.T) {
	t.Helper()
	x.runs++
	x.n = x.start(t, fmt.Sprintf("run-%d", x.runs), nil, heldIssue)
}

// stop closes N's session as it stands and returns the position its key holds then.
func (x *activatedRig) stop(t *testing.T) native.NativePosition {
	t.Helper()
	if err := x.n.Close(); err != nil {
		t.Fatal(err)
	}
	p, _, ok := x.storedPosition(x.ctx)
	if !ok {
		t.Fatal("the stopped session left no position")
	}
	return p
}

// stopsAt lets N read its view until its host answers wait for message n, stops N there and
// returns the position its key holds then. The host answers every message from then on.
func (x *activatedRig) stopsAt(t *testing.T, n int) native.NativePosition {
	t.Helper()
	x.awaitAnswered(t, x.n, x.force, "the host's wait for "+eventOf(n), func(v nativeclient.ContextView) bool { return v.HostWaiting })
	p := x.stop(t)
	x.h.waitFor("")
	return p
}

func (x *activatedRig) positions(t *testing.T) []native.NativePosition {
	t.Helper()
	return positionsWritten(t, x.tap.carried.all(), x.ctx)
}

// passes waits until N has passed the last item of its own mailbox, has ended its reads and has
// stored its position, and fails t unless N has then read its view from 0 as often as it owes.
func (x *activatedRig) passes(t *testing.T) {
	t.Helper()
	x.awaitAnswered(t, x.n, x.force, fmt.Sprintf("N past %d with its reads ended", x.last), func(v nativeclient.ContextView) bool {
		if got := x.s.mergedFromZero(); got > x.views {
			t.Fatalf("N read its view from 0 %d times, want %d: it reads without end", got, x.views)
		}
		return v.MailboxSeq >= x.last && !v.Reading
	})
	x.settled(t, x.n, x.tap)
	if got := x.s.mergedFromZero(); got != x.views {
		t.Fatalf("N read its view from 0 %d times, want %d", got, x.views)
	}
}

// startsAgain fails t unless one of the positions N wrote after its first from starts its view
// again as its last tail check was answered: outcome registered, the answered pair and first
// watermark, read_seq 0, no activated, and mailbox_seq as the record before it held it (kept). The
// positions before that one leave activated as it was, and the ones after it hold activated from the
// marker at point on, and not below it. It returns the index of that write.
func (x *activatedRig) startsAgain(t *testing.T, from int, kept, point uint64) int {
	t.Helper()
	written := x.positions(t)
	at := slices.IndexFunc(written[from:], func(p native.NativePosition) bool { return p.ReadSeq == 0 })
	if at < 0 {
		t.Fatalf("N started its view again in none of its positions %+v", written[from:])
	}
	at += from
	for _, p := range written[from:at] {
		if p.Activated != written[from-1].Activated {
			t.Fatalf("before it started its view again N wrote %+v, want activated as in %+v", p, written[from-1])
		}
	}
	if p := written[at]; p.Outcome != native.OutcomeRegistered || p.RegistrationSeq != x.force.pair.Seq || p.RegistrationStream != x.force.pair.Stream ||
		p.AccountedSeq != x.force.accountedSeq || !p.AccountedAt.Equal(x.force.accountedAt) || p.Activated || p.MailboxSeq != kept {
		t.Fatalf("N started its view again with %+v, want it registered as answered, %+v, with mailbox_seq %d and no activated", p, x.force, kept)
	}
	for i, p := range written[at:] {
		if p.Activated != (p.MailboxSeq >= point) {
			t.Fatalf("position %d after N started its view again is %+v, want activated from the marker at %d on alone", i, p, point)
		}
	}
	x.keepsMailboxSeq(t)
	return at
}

// keepsMailboxSeq fails t where a position N wrote lowers mailbox_seq under one mailbox_stream_id.
func (x *activatedRig) keepsMailboxSeq(t *testing.T) {
	t.Helper()
	written := x.positions(t)
	for i := 1; i < len(written); i++ {
		if a, b := written[i-1], written[i]; a.MailboxStreamID == b.MailboxStreamID && b.MailboxSeq < a.MailboxSeq {
			t.Fatalf("N wrote %+v after %+v, which lowers mailbox_seq", b, a)
		}
	}
}

// agentHas fails t unless the agent was shown each of messages, and no message twice.
func (x *activatedRig) agentHas(t *testing.T, messages ...int) {
	t.Helper()
	got := x.h.agentShown()
	for _, n := range messages {
		if !slices.Contains(got, eventOf(n)) {
			t.Fatalf("the agent was shown %q, want %s among them", got, eventOf(n))
		}
	}
	if once := slices.Compact(slices.Sorted(slices.Values(got))); len(once) != len(got) {
		t.Fatalf("the agent was shown %q, want no message twice", got)
	}
}

// takesLive stores a further copy of N's own subject and fails t unless the agent is shown it from
// its live frame, with no read.
func (x *activatedRig) takesLive(t *testing.T) {
	t.Helper()
	reads := x.s.readsServed()
	x.own(furtherMessage)
	x.passes(t)
	if got := x.s.readsServed(); len(got) != len(reads) {
		t.Fatalf("N sent the reads %+v for a further copy of its own subject, want it taken from its live frame", got[len(reads):])
	}
	x.agentHas(t, furtherMessage)
	x.keepsMailboxSeq(t)
}

// readsServed is each read request the stand-in has served, in order.
func (s *scriptedCatchup) readsServed() []listenerwire.CatchupCatchupRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reads)
}

// returnedPair is a history in which N's pair leaves A and comes back while N is activated: a
// sibling's copy that has no copy on N's own subject is stored meanwhile, and then a second marker
// of A, as a new message.
type returnedPair struct {
	// marked stores the marker of the other pair between the sibling's copy and the second marker,
	// and answers the tail check that it starts once the pair is back at A.
	marked bool
	// away has N stopped from before the pair leaves A until the second marker is stored.
	away bool
	// restarted stops N after its write at the second marker, once N has read its own old copy again
	// and before it reads the sibling's copy, and starts it again.
	restarted bool
	// expired has the sibling's copy leave its mailbox by its time limit before the second marker is
	// stored, with N's own accounted_seq above it.
	expired bool
	// restored has a restore of ENVOY_MAILBOXES before N was activated: each tail answer names a
	// restored_through below both markers of A.
	restored bool
}

func (h returnedPair) run(t *testing.T) {
	var lost uint64
	x := newActivatedRig(t, func(x *activatedRig) {
		if h.restored {
			x.s.restore(x.writer.MailboxIdentity(), 1)
		}
		if h.expired {
			lost = x.sibling(lostMessage)
			x.own(laterMessage)
		}
	})
	from := x.settled(t, x.n, x.tap)
	if h.away {
		x.stop(t)
	}
	if h.expired {
		if p := x.positions(t)[from-1]; p.AccountedSeq <= lost {
			t.Fatalf("precondition: N's position %+v, want its accounted_seq above the sibling's copy %d", p, lost)
		}
		x.expire(t, lost)
	} else {
		x.sibling(lostMessage)
	}
	if h.marked {
		x.mark(t, x.b)
		x.passes(t)
	}
	kept := x.last
	if h.restarted {
		x.h.waitFor(eventOf(siblingMessage))
	}
	x.views++
	if h.away {
		x.mark(t, x.a)
		x.startN(t)
		x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), x.force.pair, x.force.accountedSeq, x.force.accountedAt)
		x.inForce(t, x.a)
	} else {
		x.inForce(t, x.a)
		x.mark(t, x.a)
	}
	again := x.last
	if h.restarted {
		if p := x.stopsAt(t, siblingMessage); p.Activated || p.ReadSeq != 1 || p.MailboxSeq != kept {
			t.Fatalf("N stopped before the sibling's copy at %+v, want it at its old copy 1 with mailbox_seq %d and no activated", p, kept)
		}
		x.startN(t)
	}
	x.passes(t)
	x.startsAgain(t, from, kept, again)
	if h.expired {
		if gaps := x.h.gaps(); !slices.ContainsFunc(gaps, func(g nativeclient.Gap) bool { return g.Kind == native.GapKindRetention && g.FirstSeq == kept }) {
			t.Fatalf("the host was given the gaps %+v, want among them the retention gap of the sibling's copy %d, up to N's own copy %d", gaps, lost, kept)
		}
	} else {
		x.agentHas(t, lostMessage)
	}
	x.takesLive(t)
}

// Returned pair, q1, q2, q3, q7, q8 and q10: nothing but the second marker of its own pair tells N
// that the pair left and came back, also where the other pair's marker stands before it (q1). N sends
// a tail check at that marker, writes its registration with read_seq 0, no activated and the answer's
// first watermark before it handles the marker, and reads its view again from 0: the agent is shown
// the sibling's copy, or the host given its retention gap, and N activates at the second marker.
// Catches: a library that changes nothing at a second marker of its own pair, or acts on it only in a
// live frame (q8); one that starts its view again at the tail answer in place of the marker; one that
// activates at the first marker again, which reads its view without end; one that keeps activated in
// that write, or lowers mailbox_seq when it reads its old copy again (q3, by the stored position);
// one that keeps its own watermark, which hides the gap (q7); and one that takes restored_through
// alone as its bound (q10).
func TestLibsVMergedViewReturnedPairASecondMarkerOfItsPairStartsTheViewAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		returnedPair
	}{
		{"q1 running past the other pair's marker", returnedPair{marked: true}},
		{"q2 running", returnedPair{}},
		{"q3 restarted before the sibling's copy", returnedPair{restarted: true}},
		{"q7 the sibling's copy expired", returnedPair{expired: true}},
		{"q8 away", returnedPair{away: true}},
		{"q10 after a restore of the mailboxes", returnedPair{restored: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

// Returned pair, q4: N stops once it has passed the other pair's marker, its start's tail check is
// answered with a third pair, whose marker is never stored, and the registration then comes back to
// A and its second marker is stored. The first position N writes after its start that changes its
// record names the third pair, with read_seq 0, so the agent is shown the sibling's copy. Catches: a
// library that drops only activated at a start under another pair, and keeps the pair and read_seq
// of its record: it activates at the second marker of A, past the sibling's copy.
func TestLibsVMergedViewReturnedPairQ4AStartUnderAThirdPairStartsTheViewAgain(t *testing.T) {
	t.Parallel()
	x := newActivatedRig(t, nil)
	x.sibling(lostMessage)
	x.mark(t, x.b)
	x.passes(t)
	kept := x.last
	from := x.settled(t, x.n, x.tap)
	record := x.stop(t)
	x.inForce(t, x.c)
	x.views++
	x.startN(t)
	x.awaitAnswered(t, x.n, x.force, "N's reads ended after the start", func(v nativeclient.ContextView) bool {
		return v.Held != "" && !v.Reading && v.ReadSeq >= kept
	})
	at := x.startsAgain(t, from, kept, math.MaxUint64)
	for _, p := range x.positions(t)[from:at] {
		if p != record {
			t.Fatalf("N wrote %+v after its start, want its record %+v or the third pair", p, record)
		}
	}
	from = x.settled(t, x.n, x.tap)
	x.inForce(t, x.a)
	x.views++
	again := x.mark(t, x.a)
	x.passes(t)
	x.startsAgain(t, from, kept, again)
	x.agentHas(t, lostMessage)
	x.takesLive(t)
}

// Returned pair, q5: a marker of an earlier pair is stored after N's activation, and its tail check
// answers N's own pair. No position starts read_seq again or drops activated. Catches: a library
// that starts its view again at a tail answer that names its own pair, which no second marker of
// that pair then activates.
func TestLibsVMergedViewReturnedPairQ5AnEarlierPairsMarkerChangesNothing(t *testing.T) {
	t.Parallel()
	x := newActivatedRig(t, nil)
	from := x.settled(t, x.n, x.tap)
	x.mark(t, registrationSource{x.a.identity, 20})
	x.passes(t)
	for _, p := range x.positions(t)[from:] {
		if p.ReadSeq == 0 || !p.Activated {
			t.Fatalf("N wrote %+v past an earlier pair's marker, want read_seq kept and activated", p)
		}
	}
	x.takesLive(t)
}

// Returned pair, q6: a second marker of N's pair is stored with nothing else changed, and later a
// third. At each N reads its view from 0 once and activates again. Catches: a library that takes a
// marker of its own pair as nothing once it is activated, and one that takes only the first such
// marker or reads its view from 0 more than once for it.
func TestLibsVMergedViewReturnedPairQ6EachMarkerOfItsPairCostsOneReadOfTheView(t *testing.T) {
	t.Parallel()
	x := newActivatedRig(t, nil)
	for range 2 {
		from, kept := x.settled(t, x.n, x.tap), x.last
		x.inForce(t, x.a)
		x.views++
		again := x.mark(t, x.a)
		x.passes(t)
		x.startsAgain(t, from, kept, again)
	}
	x.takesLive(t)
}

// Returned pair, q9: the pair moves and stays there, a sibling's copy is stored and then the new
// pair's marker, whose tail check names the new pair. N reads its view again from 0 and activates at
// that marker. Catches: a library that keeps read_seq when a running tail check names another pair.
func TestLibsVMergedViewReturnedPairQ9AMovedPairStartsTheViewAgain(t *testing.T) {
	t.Parallel()
	x := newActivatedRig(t, nil)
	from, kept := x.settled(t, x.n, x.tap), x.last
	x.sibling(lostMessage)
	x.inForce(t, x.b)
	x.views++
	moved := x.mark(t, x.b)
	x.passes(t)
	x.startsAgain(t, from, kept, moved)
	x.agentHas(t, lostMessage)
	x.takesLive(t)
}

// Restart after activation, r1: N has written its position past its marker, and the marker has left
// by its time limit when N starts again. N takes a further copy from its live frame. Catches: a
// library that ignores the record's activated, which answers each live copy with a merged read.
func TestLibsVMergedViewRestartR1AnActivatedRecordTakesLiveCopies(t *testing.T) {
	t.Parallel()
	x := newActivatedRig(t, nil)
	x.own(laterMessage)
	x.passes(t)
	x.stop(t)
	x.expire(t, x.marker)
	x.startN(t)
	x.awaitAnswered(t, x.n, x.force, "the start's read ended", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	x.takesLive(t)
}

// Restart after activation, r2: ENVOY_MAILBOXES was restored under a new identity while N was
// stopped, and the rebuild stores an owed sibling copy and then N's marker again, above
// restored_through. In a second run N restarts again after its first position under the new
// identity, before it reads that copy. The agent is shown the copy, and N activates at the marker
// stored again. Catches: a library that takes activated from a record of another mailbox stream, and
// one that keeps it in the first position under the new one.
func TestLibsVMergedViewRestartR2AnActivationEndsWithItsMailboxStream(t *testing.T) {
	t.Parallel()
	for _, twice := range []bool{false, true} {
		name := "one restart"
		if twice {
			name = "a second restart"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newActivatedRig(t, nil)
			x.stop(t)
			identity := "restored-mailboxes-" + id.New()
			x.s.restore(identity, x.last)
			x.writer.SetMailboxIdentity(identity)
			x.sibling(lostMessage)
			again := x.mark(t, x.a)
			if twice {
				x.h.waitFor(eventOf(ownMessage))
			}
			x.views++
			x.startN(t)
			if twice {
				if p := x.stopsAt(t, ownMessage); p.MailboxStreamID != identity || p.ReadSeq != 0 || p.Activated {
					t.Fatalf("N stopped before its first copy at %+v, want its first position under %s, with no activated", p, identity)
				}
				x.views++
				x.startN(t)
			}
			x.passes(t)
			for _, p := range x.positions(t) {
				if p.MailboxStreamID == identity && p.Activated != (p.MailboxSeq >= again) {
					t.Fatalf("under the new identity N wrote %+v, want activated from the marker stored again at %d on alone", p, again)
				}
			}
			x.agentHas(t, lostMessage)
			x.takesLive(t)
		})
	}
}

// Restart after activation, r3: N registered again at a new pair and wrote its position for it, but
// restarts before it reads the sibling's copy that stands before the new pair's marker, or that
// marker: N's host answers wait for the sibling's first copy, which stands before both. The agent is shown the copy, and N activates at the new marker. Catches: a library that
// keeps activated in the position of a new pair, and one that sets it before the activation point,
// each by the positions written: with activated, the new marker is one of N's own pair, which starts
// its view again.
func TestLibsVMergedViewRestartR3AnActivationEndsWithItsPair(t *testing.T) {
	t.Parallel()
	x := newActivatedRig(t, nil)
	from, kept := x.settled(t, x.n, x.tap), x.last
	x.h.waitFor(eventOf(siblingMessage))
	x.clock.Advance(sessionPeriods.Heartbeat)
	lost := liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeUnknown, stateOf("a head that carries lost"), native.ContextRetirementPair{}, time.Now())
	x.s.tailChallenge(t, x.s.next(t, listenerwire.CatchupVerbTail), lost, time.Time{})
	registration := x.s.next(t, listenerwire.CatchupVerbRegister)
	x.inForce(t, x.b)
	x.views++
	x.s.registered(t, registration, registration.register(t).Change, x.force.pair, x.force.accountedSeq, x.force.accountedAt)
	x.awaitAnswered(t, x.n, x.force, "the host's wait for the sibling's old copy", func(v nativeclient.ContextView) bool {
		if v.Activated && v.RegistrationSeq == x.b.seq {
			t.Fatalf("N is activated under its new pair at %+v, before a marker of that pair is stored", v)
		}
		return v.HostWaiting
	})
	if p := x.stopsAt(t, siblingMessage); p.RegistrationSeq != x.b.seq || p.ReadSeq != 1 || p.MailboxSeq != kept || p.Activated {
		t.Fatalf("N stopped before the sibling's old copy at %+v, want it past its own copy 1 under its new pair, with mailbox_seq %d and no activated", p, kept)
	}
	x.sibling(lostMessage)
	moved := x.mark(t, x.b)
	x.startN(t)
	x.passes(t)
	x.startsAgain(t, from, kept, moved)
	x.agentHas(t, lostMessage)
	x.takesLive(t)
}

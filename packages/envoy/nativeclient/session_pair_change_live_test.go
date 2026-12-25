//go:build natslive

package nativeclient_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// go-v-pair-change on real NATS, after the delivery check delivery-v-pair-change: the
// scripted stand-in of the catch-up service (session_standin_script_live_test.go) answers the tail
// checks and registrations by each case's script and serves the reads from ENVOY_MAILBOXES, where
// the test stores fan-out's registration markers, built on the contracts, and the session's copies.

// pairOf is the registration pair of the record at seq under the ENVOY_NOTIFICATIONS identity
// identity.
func pairOf(t *testing.T, identity string, seq uint64) native.ContextRetirementPair {
	t.Helper()
	stream, err := native.RegistrationStream(identity)
	if err != nil {
		t.Fatal(err)
	}
	return native.ContextRetirementPair{Seq: seq, Stream: stream}
}

// pairRig is a reportRig whose context's position is at the registration at old under the current
// ENVOY_NOTIFICATIONS identity, at mailbox_seq and read_seq at, activated there.
func pairRig(t *testing.T, old uint64) *reportRig {
	t.Helper()
	x := newReportRig(t, false, contextOf(t, "DOCS"))
	x.registration = old
	x.positionAt()
	x.pair = native.ContextRetirementPair{Seq: old, Stream: x.writer.RegistrationStream()}
	return x
}

// registeredWrites is each position with outcome registered the session wrote on tap's wire after
// its first write, which confirms at its start the position pairRig planted (confirmPosition).
func registeredWrites(t *testing.T, tap *wireTap, ctx string) []native.NativePosition {
	t.Helper()
	written := positionsWritten(t, tap.carried.all(), ctx)
	if len(written) == 0 {
		return nil
	}
	var out []native.NativePosition
	for _, p := range written[1:] {
		if p.Outcome == native.OutcomeRegistered {
			out = append(out, p)
		}
	}
	return out
}

// settled waits until session s owes the rig's context's position nothing: its read has ended, and
// the store holds the position the session holds, which tap's wire carried last; and returns how
// many positions of that context the wire carried by then.
func (x *reportRig) settled(t *testing.T, s *nativeclient.Session, tap *wireTap) int {
	t.Helper()
	n := 0
	x.awaitView(s, "the session's position written and stored", func(v nativeclient.ContextView) bool {
		stored, _, ok := x.storedPosition(x.ctx)
		written := positionsWritten(t, tap.carried.all(), x.ctx)
		n = len(written)
		return ok && n > 0 && !v.Reading && positionOfView(stored, v) && positionOfView(written[n-1], v)
	})
	return n
}

// positionOfView says p is the position view v shows.
func positionOfView(p native.NativePosition, v nativeclient.ContextView) bool {
	return p.MailboxStreamID == v.MailboxStreamID && p.MailboxSeq == v.MailboxSeq && p.ReadSeq == v.ReadSeq &&
		p.RegistrationSeq == v.RegistrationSeq && p.RegistrationStream == v.RegistrationStream &&
		p.SourceStreamID == v.SourceStreamID && p.SourceSeq == v.SourceSeq &&
		p.AccountedSeq == v.AccountedSeq && p.AccountedAt.Equal(v.AccountedAt) && p.Repeats == v.Repeats
}

// registeredAfter waits until tap's wire carries, after the session's first from writes of context
// ctx's position, a write of outcome registered at pair, and returns it with the number of writes up
// to it.
func registeredAfter(t *testing.T, tap *wireTap, ctx string, pair native.ContextRetirementPair, from int) (native.NativePosition, int) {
	t.Helper()
	type found struct {
		p native.NativePosition
		n int
	}
	f := awaitRecorded(t, fmt.Sprintf("a registered write at %d after write %d", pair.Seq, from), tap.carried, func(all []carried) (found, bool) {
		written := positionsWritten(t, all, ctx)
		for i := from; i < len(written); i++ {
			if p := written[i]; p.Outcome == native.OutcomeRegistered && p.RegistrationSeq == pair.Seq && p.RegistrationStream == pair.Stream {
				return found{p, i + 1}, true
			}
		}
		return found{}, false
	})
	return f.p, f.n
}

// mergedFromZero is how many merged-view reads from read_seq 0 the stand-in served.
func (s *scriptedCatchup) mergedFromZero() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.reads {
		if r.ReadSeq != nil && *r.ReadSeq == 0 {
			n++
		}
	}
	return n
}

// go-v-pair-change, case 1: the library is active under its registration at old35, its read_seq at
// the tail its connect read reached, and its watermark at a sibling copy that retention has since
// removed; after a restore of ENVOY_NOTIFICATIONS a registration marker of the pair new40 arrives in
// its own mailbox, catch-up's tail check answers registered with new40, its captured triple and its
// first watermark just below the removed copy, and a sibling context's copy after it waits in the
// merged view. The library sends the tail check, writes registered with new40, that watermark and
// read_seq 0 before it handles the marker, keeps mailbox_seq, reads its merged view again from 0,
// whose read the stand-in answers with a retention gap at the waiting copy since the position's
// watermark is below the removed one, gives the host that gap and then the sibling's copy, and
// activates at the marker of new40. Catches: a library that keeps its old pair, which never reads the
// sibling's copy; one that keeps its old watermark or computes one of its own, under which no read
// reports the removed copy; one that keeps read_seq; one that places the gap elsewhere; and one that
// takes the new pair from the marker alone.
func TestGoVPairChangeCase1ANewPairIsTakenFromCatchupAndTheViewIsReadAgain(t *testing.T) {
	t.Parallel()
	x := pairRig(t, 35)
	sibling := contextOf(t, "DOCS")
	gone := x.writer.SessionCopy(catchuptest.SessionCopy{SessionID: liveSession, ContextID: sibling, SourceSeq: 36, Data: x.envelope(36)})
	mailboxes, err := x.operator.Stream(testwait.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	if err := mailboxes.DeleteMsg(testwait.Context(t), gone); err != nil {
		t.Fatal(err)
	}
	waiting := x.writer.SessionCopy(catchuptest.SessionCopy{SessionID: liveSession, ContextID: sibling, SourceSeq: 37, Data: x.envelope(37)})
	revision := x.writer.Position(liveSession, x.ctx, native.NativePosition{
		MailboxStreamID: x.writer.MailboxIdentity(), RegistrationSeq: x.registration, RegistrationStream: x.writer.RegistrationStream(),
		SourceStreamID: "source-stream", SourceSeq: 1, AccountedSeq: gone, AccountedAt: time.Now().UTC(), Outcome: native.OutcomeRegistered,
	})
	x.cluster.AwaitStreamStored(t, testnats.CatchupStoreAccount, positionsStream, 3, revision)
	restored := "restored-notifications-" + id.New()
	newPair := pairOf(t, restored, 40)
	s := x.start(t, "s", nil, heldIssue)
	x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), x.pair, 0, time.Time{})
	x.awaitView(s, "the connect read up to the waiting copy", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading && v.ReadSeq >= waiting })
	marker := storeRegistrationMarkerUnder(t, x.liveRig, restored, newPair.Seq)
	accountedAt := time.Now().Add(-time.Minute).UTC()
	x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), newPair, gone-1, accountedAt)
	// A library that keeps its old pair passes the marker under it, which ends the wait too.
	v := x.awaitView(s, "the activation at the new pair's marker, or the marker passed", func(v nativeclient.ContextView) bool {
		return !v.Reading && (v.MailboxSeq >= marker || v.RegistrationSeq == newPair.Seq && v.Activated)
	})
	if point, known := nativeclient.SessionActivationPoint(s, x.ctx); !known || point != marker {
		t.Fatalf("activation (%d, %t), want the new pair's marker %d", point, known, marker)
	}
	if v.RegistrationSeq != newPair.Seq || v.RegistrationStream != newPair.Stream {
		t.Fatalf("view %+v, want the pair %+v catch-up answered", v, newPair)
	}
	writes := x.awaitRegisteredWrites(t, x.tap)
	if len(writes) != 1 || writes[0].RegistrationSeq != newPair.Seq || writes[0].RegistrationStream != newPair.Stream || writes[0].ReadSeq != 0 ||
		writes[0].AccountedSeq != gone-1 || !writes[0].AccountedAt.Equal(accountedAt) || writes[0].MailboxSeq != 0 {
		t.Fatalf("the session wrote registered positions %+v, want one of the new pair at read_seq 0 with the answer's first watermark and mailbox_seq kept", writes)
	}
	if x.s.mergedFromZero() == 0 {
		t.Fatal("the session read no merged view from read_seq 0 after the pair changed")
	}
	calls := x.h.calls.all()
	retention := slices.DeleteFunc(slices.Clone(calls), func(c hostCall) bool { return c.gap == nil || c.gap.Kind != native.GapKindRetention })
	gapAt := slices.IndexFunc(calls, func(c hostCall) bool { return c.gap != nil && c.gap.Kind == native.GapKindRetention })
	copyAt := slices.IndexFunc(calls, func(c hostCall) bool { return c.copy != nil && c.copy.MailboxSeq == waiting })
	if len(retention) != 1 || retention[0].gap.FirstSeq != waiting || copyAt < gapAt {
		t.Fatalf("the host was shown %q with retention gaps %+v, want one retention gap at the sibling's copy %d and then that copy", shown(calls), retention, waiting)
	}
}

// go-v-pair-change, case 2: an earlier registration R1 left its marker M1 in the context's mailbox,
// and R2 is in force at the position's pair; the library reads M1, sends the tail check, which
// answers R2's pair, and changes no position. Catches: a library that takes a marker's pair without
// asking catch-up, which writes R1's pair.
func TestGoVPairChangeCase2AnEarlierRegistrationsMarkerChangesNoPosition(t *testing.T) {
	t.Parallel()
	x := pairRig(t, 35)
	storeRegistrationMarkerUnder(t, x.liveRig, x.writer.NotificationsIdentity(), 20)
	tap := newWireTap()
	s := x.start(t, "s", tap.on, heldIssue)
	x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), x.pair, 0, time.Time{})
	// M1 comes in the connect read: the session holds it for the tail check that decides its pair,
	// and only passing it moves mailbox_seq above 0.
	v := x.awaitView(s, "M1 held for its tail check, or passed", func(v nativeclient.ContextView) bool {
		return x.s.untaken(listenerwire.CatchupVerbTail) > 0 || v.MailboxSeq > 0
	})
	if v.RegistrationSeq != x.pair.Seq || v.RegistrationStream != x.pair.Stream || v.MailboxSeq != 0 {
		t.Fatalf("view %+v when the session read M1, want R2's pair %+v kept and M1 held for its tail check", v, x.pair)
	}
	x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), x.pair, 0, time.Time{})
	v = x.awaitView(s, "the marker passed", func(v nativeclient.ContextView) bool { return v.MailboxSeq > 0 && !v.Reading })
	if v.RegistrationSeq != x.pair.Seq || v.RegistrationStream != x.pair.Stream {
		t.Fatalf("view %+v, want R2's pair %+v kept", v, x.pair)
	}
	if writes := registeredWrites(t, tap, x.ctx); len(writes) != 0 {
		t.Fatalf("the session wrote registered positions %+v, want none", writes)
	}
}

// go-v-pair-change, case 3: the pair goes from old35 to new40 and back to old35 under a later
// identity, so a new marker at old35 follows the first one; the library starts read_seq again at 0
// at each move of the pair and activates at the new old35 marker, not the first, also after a
// restart; a rebuilt marker of the pair it holds changes nothing. Catches: a library that activates
// at the first old35 marker, which skips the merged view's copies after it, one that keeps read_seq
// across the pair's moves, and one that takes a rebuilt marker of the same pair as a change.
func TestGoVPairChangeCase3APairThatComesBackActivatesAtItsNewMarker(t *testing.T) {
	t.Parallel()
	x := pairRig(t, 35)
	identity := x.writer.NotificationsIdentity()
	first := storeRegistrationMarkerUnder(t, x.liveRig, identity, 35)
	restored := "restored-notifications-" + id.New()
	storeRegistrationMarkerUnder(t, x.liveRig, restored, 40)
	sibling := x.writer.SessionCopy(catchuptest.SessionCopy{SessionID: liveSession, ContextID: contextOf(t, "DOCS"), SourceSeq: 41, Data: x.envelope(41)})
	again := storeRegistrationMarkerUnder(t, x.liveRig, identity, 35)
	tap := newWireTap()
	s := x.start(t, "first", tap.on, heldIssue)
	x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), x.pair, 0, time.Time{})
	// The new40 marker: the pair moved, and read_seq starts again at 0; then each marker of the
	// pair the session does not hold starts a check, which answers old35 once the pair came back,
	// and read_seq starts at 0 again.
	newPair := pairOf(t, restored, 40)
	x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), newPair, 0, time.Time{})
	moved, n := registeredAfter(t, tap, x.ctx, newPair, 0)
	x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), x.pair, 0, time.Time{})
	back, _ := registeredAfter(t, tap, x.ctx, x.pair, n)
	if moved.ReadSeq != 0 || back.ReadSeq != 0 {
		t.Fatalf("the pair's moves wrote %s and then %s, want each at read_seq 0", writeLine(moved), writeLine(back))
	}
	x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), x.pair, 0, time.Time{})
	x.awaitView(s, "the activation under old35 past the sibling's copy", func(v nativeclient.ContextView) bool { return v.Activated && v.ReadSeq >= sibling })
	if point, known := nativeclient.SessionActivationPoint(s, x.ctx); !known || point != again {
		t.Fatalf("the session activated at (%d, %t), want the new old35 marker %d, not the first %d", point, known, again, first)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// The position the pair's return wrote, before the session passed any marker again.
	revision := x.writer.Position(liveSession, x.ctx, native.NativePosition{
		MailboxStreamID: x.writer.MailboxIdentity(), MailboxSeq: first, RegistrationSeq: x.pair.Seq, RegistrationStream: x.pair.Stream,
		SourceStreamID: "source-stream", SourceSeq: 1, Outcome: native.OutcomeRegistered,
	})
	x.cluster.AwaitStreamStored(t, testnats.CatchupStoreAccount, positionsStream, 3, revision)
	second := x.start(t, "second", func(cfg *nativeclient.SessionConfig) {
		cfg.Activated = false
		tap.on(cfg)
	}, heldIssue)
	x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), x.pair, 0, time.Time{})
	x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), x.pair, 0, time.Time{})
	x.awaitView(second, "the activation after the restart", func(v nativeclient.ContextView) bool { return v.Activated })
	if point, known := nativeclient.SessionActivationPoint(second, x.ctx); !known || point != again {
		t.Fatalf("after the restart the session activated at (%d, %t), want the new old35 marker %d", point, known, again)
	}
	written := x.settled(t, second, tap)
	before := len(registeredWrites(t, tap, x.ctx))
	rebuilt := storeRegistrationMarkerUnder(t, x.liveRig, identity, 35)
	// The session owed its position nothing when the marker was stored, so the first position it
	// writes after it is the one the marker causes.
	caused := awaitRecorded(t, "the position the rebuilt marker caused", tap.carried, func(all []carried) (native.NativePosition, bool) {
		if w := positionsWritten(t, all, x.ctx); len(w) > written {
			return w[written], true
		}
		return native.NativePosition{}, false
	})
	if caused.Outcome == native.OutcomeRegistered || caused.RegistrationSeq != x.pair.Seq || caused.RegistrationStream != x.pair.Stream || caused.MailboxSeq != rebuilt {
		t.Fatalf("the rebuilt marker of the pair held was written as %+v, want it passed at %d under that pair, not registered", caused, rebuilt)
	}
	x.awaitView(second, "the rebuilt marker passed", func(v nativeclient.ContextView) bool { return v.MailboxSeq >= rebuilt })
	if after := len(registeredWrites(t, tap, x.ctx)); after != before || x.s.untaken(listenerwire.CatchupVerbTail) != 0 {
		t.Fatalf("the rebuilt marker of the pair held wrote %d registered positions and sent %d tail checks, want none", after-before, x.s.untaken(listenerwire.CatchupVerbTail))
	}
}

// go-v-pair-change, case 4: the library reads a marker that names another pair while the
// registration in force resolves unknown, and in a variant it restarted before it read the marker:
// the tail check answers an unknown challenge, the host reports context_unknown with no position and
// answers wait first, and until it answers applied the session's wire carries no registration
// acknowledging a binding; only then does the library send its registration acknowledging the
// binding under a new change id, whose pair and watermark it takes. Catches: a library that
// registers before the host's report succeeds, one that names a position on the report, and one
// that registers under the change id of the registration in force.
func TestGoVPairChangeCase4AMarkerOverAnUnknownRegistrationReportsFirst(t *testing.T) {
	t.Parallel()
	for _, restart := range []bool{false, true} {
		name := "running"
		if restart {
			name = "restarted"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := pairRig(t, 35)
			if restart {
				s := x.start(t, "before", nil, heldIssue)
				x.connect(t, s)
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
			}
			x.h.outcomes = []string{string(nativeclient.HostWait)}
			restored := "restored-notifications-" + id.New()
			storeRegistrationMarkerUnder(t, x.liveRig, restored, 40)
			s := x.start(t, "s", nil, heldIssue)
			x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), x.pair, 0, time.Time{})
			b := liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeUnknown, stateOf("a registration that resolves unknown"), native.ContextRetirementPair{}, time.Now())
			x.s.tailChallenge(t, x.s.next(t, listenerwire.CatchupVerbTail), b, time.Time{})
			x.unregisteredWhileTheHostWaits(t, s)
			reg := x.s.next(t, listenerwire.CatchupVerbRegister)
			req := reg.register(t)
			acknowledgesLive(t, req, b)
			acknowledgedAnew(t, x.tap, x.ctx)
			unpositioned(t, x.reportedOnce(t, b, nativeclient.GapContextUnknown, heldIssueHints, req.Change))
			accountedAt := time.Now().Add(-time.Minute).UTC()
			newPair := pairOf(t, restored, 40)
			x.s.registered(t, reg, req.Change, newPair, 3, accountedAt)
			v := x.awaitView(s, "the registration's pair", func(v nativeclient.ContextView) bool { return v.Registered && v.RegistrationSeq == newPair.Seq })
			if v.RegistrationStream != newPair.Stream || v.AccountedSeq != 3 || !v.AccountedAt.Equal(accountedAt) {
				t.Fatalf("view %+v, want the registration's pair %+v and its watermark (3, %s)", v, newPair, accountedAt)
			}
		})
	}
}

// go-v-pair-change, case 5: a retry of a committed registration whose resolved pair changed between
// its attempts: the first attempt's answer is lost, and the retry is answered with another pair; the
// library starts read_seq again at 0. Catches: a library that keeps read_seq across a changed pair.
func TestGoVPairChangeCase5ARetryUnderAChangedPairStartsReadSeqAtZero(t *testing.T) {
	t.Parallel()
	x := pairRig(t, 35)
	stored := x.store(1)
	tap := newWireTap()
	s := x.start(t, "s", tap.on, heldIssue)
	x.connect(t, s)
	x.awaitView(s, "the copy handled", func(v nativeclient.ContextView) bool { return v.ReadSeq >= stored })
	x.clock.Advance(sessionPeriods.Heartbeat)
	b := liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeUnknown, stateOf("a head that carries lost"), native.ContextRetirementPair{}, time.Now())
	x.s.tailChallenge(t, x.s.next(t, listenerwire.CatchupVerbTail), b, time.Time{})
	first := x.s.next(t, listenerwire.CatchupVerbRegister)
	req := first.register(t)
	first.lose()
	x.clock.Advance(sessionPeriods.CatchupAnswer)
	retry := x.s.next(t, listenerwire.CatchupVerbRegister)
	if retry.register(t).Change != req.Change {
		t.Fatalf("the retry went under change %s, want %s", retry.register(t).Change, req.Change)
	}
	changed := pairOf(t, "restored-notifications-"+id.New(), 41)
	x.s.registered(t, retry, req.Change, changed, 0, time.Time{})
	x.awaitView(s, "the changed pair", func(v nativeclient.ContextView) bool { return v.RegistrationSeq == changed.Seq })
	writes := x.awaitRegisteredWrites(t, tap)
	if len(writes) != 1 || writes[0].ReadSeq != 0 || writes[0].RegistrationStream != changed.Stream {
		t.Fatalf("the session wrote registered positions %+v, want one at the changed pair with read_seq 0", writes)
	}
}

// awaitRegisteredWrites waits until the session has written a position with outcome registered
// after its first write, and returns each such write. The view takes a registration's pair before
// the session's write of it reaches the wire, so a read of the writes right after the view's
// change can find none.
func (x *reportRig) awaitRegisteredWrites(t *testing.T, tap *wireTap) []native.NativePosition {
	t.Helper()
	var writes []native.NativePosition
	x.until("the session's registered position write", func() bool {
		writes = registeredWrites(t, tap, x.ctx)
		return len(writes) > 0
	})
	return writes
}

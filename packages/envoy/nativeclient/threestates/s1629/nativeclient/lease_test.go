package nativeclient

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

var leaseStart = time.Unix(1000, 0).UTC()

var (
	leaseB    = leaseHolder{session: "B", process: "b"}
	leaseMine = leaseHolder{session: "me", process: "now"}
	leasePast = leaseHolder{session: "me", process: "before"}
)

func heldAnswer(epoch uint64) leaseAnswer { return leaseAnswer{result: "held", epoch: epoch} }

func refusalBy(h leaseHolder) leaseAnswer {
	return leaseAnswer{result: "refused", reason: "held_by_other", holder: h}
}

func leaseOf(h leaseHolder, epoch uint64) leaseAnswer {
	return leaseAnswer{result: "lease", epoch: epoch, holder: h}
}

type leaseHand struct {
	t *testing.T
	lease
}

func newLeaseHand(t *testing.T) *leaseHand {
	h := &leaseHand{t, newLease("me", "now", "", leaseDefaults())}
	h.connects(scriptTime(0))
	return h
}

func newHeldLease(t *testing.T, epoch uint64) *leaseHand {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), heldAnswer(epoch), scriptTime(0.1))
	if h.epoch() != epoch {
		t.Fatalf("the lease has epoch %d, not %d", h.epoch(), epoch)
	}
	return h
}

func (h *leaseHand) dueAt(seconds float64) leaseDue { return h.next(scriptTime(seconds), leaseMail{}) }

func (h *leaseHand) callAt(seconds float64, verb string) leaseCall {
	h.t.Helper()
	due := h.dueAt(seconds)
	if due.call.verb != verb {
		h.t.Fatalf("at %v a %q goes, not a %q; asked again at %v", seconds, due.call.verb, verb, due.at.Sub(leaseStart))
	}
	return due.call
}

func (h *leaseHand) goesAt(seconds float64, verb string) uint64 {
	h.t.Helper()
	return h.sent(h.callAt(seconds, verb), 0, scriptTime(seconds))
}

func (h *leaseHand) heardLast(kind leaseHeard, holder leaseHolder) {
	h.t.Helper()
	if h.heard.kind != kind || h.heard.holder != holder {
		h.t.Fatalf("the host has heard %+v last", h.heard)
	}
}

func TestLeaseK6ALateWordForAnOlderEpochChangesNothing(t *testing.T) {
	h := newHeldLease(t, 6)
	out := h.mailEnds(leaseMailEnd{epoch: 5, rights: h.changes, result: "superseded"}, scriptTime(1))
	if out.mail != leaseNoStep || len(out.words) != 0 || h.epoch() != 6 {
		t.Fatalf("epoch %d after %+v", h.epoch(), out)
	}
}

func TestLeaseK8EachClaimNamesTheSessionBeforeUntilTheRoleIsHeld(t *testing.T) {
	h := &leaseHand{t, newLease("me", "now", "old", leaseDefaults())}
	h.connects(scriptTime(0))
	h.claim(false, scriptTime(0))
	for i, at := range []float64{0, 5} {
		if call := h.callAt(at, "claim"); call.previous != "old" {
			t.Fatalf("claim %d names %q", i, call.previous)
		}
		h.goesAt(at, "claim")
	}
	h.answered(h.latest("claim").number, heldAnswer(1), scriptTime(5.1))
	h.claim(false, scriptTime(20))
	if call := h.callAt(20, "claim"); call.previous != "" {
		t.Fatalf("a claim after the hold names %q", call.previous)
	}
}

func TestLeaseK13ARefusalBehindAReadThatFoundNobodyIsNoLoss(t *testing.T) {
	h := newLeaseHand(t)
	h.known, h.ends = leaseKnown{epoch: 7, who: leaseOther, holder: leaseB}, []leaseEnd{{epoch: 7}}
	h.claimed = moment{order: 1, at: scriptTime(0)}
	h.claim(false, scriptTime(80))
	claim := h.goesAt(80, "claim")
	h.beats(scriptTime(85))
	read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(85))
	h.answered(read, leaseOf(leaseHolder{}, 7), scriptTime(85.1))
	out := h.answered(claim, refusalBy(leaseB), scriptTime(85.2))
	if len(out.words) != 0 || !h.isWishOpen() {
		t.Fatalf("the refusal ends the wish: %+v", out)
	}
	if call := h.callAt(85.2, "claim"); call.mode != native.RoleClaimModeSoft {
		t.Fatalf("%+v goes", call)
	}
}

func TestLeaseTheRenewalGoesBesideTheReadBeforeForce(t *testing.T) {
	h := newHeldLease(t, 1)
	h.changesRights(scriptTime(10))
	h.connects(scriptTime(10))
	h.answered(h.goesAt(10, "claim"), heldAnswer(1), scriptTime(10.1))
	h.claim(true, scriptTime(95))
	h.sent(h.callAt(95, "read"), leaseWhole, scriptTime(95))
	h.beats(scriptTime(97))
	if due := h.dueAt(97); due.call.verb != "" || !due.at.Equal(scriptTime(100)) {
		t.Fatalf("beside the read %+v goes", due)
	}
	call := h.callAt(100, "claim")
	if call.mode != native.RoleClaimModeSoft {
		t.Fatalf("the renewal is %+v", call)
	}
	h.answered(h.goesAt(100, "claim"), heldAnswer(1), scriptTime(100.1))
	if !h.isWishOpen() {
		t.Fatal("the renewal's answer ends the wish of the host")
	}
	h.callAt(101.25, "read")
}

func TestLeaseADoubtAboutTheOwnEpochAsksAtOnce(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	first := h.goesAt(0, "claim")
	h.answered(h.goesAt(5, "claim"), refusalBy(leasePast), scriptTime(5.1))
	h.heardLast(heardPending, leasePast)
	h.answered(first, heldAnswer(1), scriptTime(5.2))
	h.heardLast(heardHeld, leaseHolder{})
	h.answered(h.goesAt(5.2, "read"), leaseOf(leasePast, 2), scriptTime(5.3))
	h.heardLast(heardPending, leasePast)
}

func TestLeaseABusyRoleLosesNoClaimByForce(t *testing.T) {
	events := []string{"read", "beat", "page", "receipt"}
	for order := range 24 {
		left, turn := slices.Clone(events), order
		h := newHeldLease(t, 1)
		h.claim(true, scriptTime(80))
		read := h.goesAt(80, "read")
		var played []string
		for n := len(left); n > 0; n-- {
			i := turn % n
			turn /= n
			what := left[i]
			left = slices.Delete(left, i, i+1)
			played = append(played, what)
			switch what {
			case "read":
				h.answered(read, leaseAnswer{result: "no_lease"}, scriptTime(80.1))
			case "beat":
				h.beats(scriptTime(80.1))
			case "page":
				h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "claim_again", isPage: true}, scriptTime(80.1))
			case "receipt":
				h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "claim_again"}, scriptTime(80.1))
			}
		}
		if due := h.dueAt(80.1); due.call.mode != native.RoleClaimModeHard || due.call.seen != 0 {
			t.Errorf("after %q the next call is %+v", played, due)
		}
	}
}

func TestLeaseOnlyAPageUnderReplacedRightsEndsItsEpoch(t *testing.T) {
	for _, isPage := range []bool{false, true} {
		h := newHeldLease(t, 1)
		before := h.changes
		h.changesRights(scriptTime(1))
		out := h.mailEnds(leaseMailEnd{epoch: 1, rights: before, result: "superseded", isPage: isPage}, scriptTime(1.1))
		if hasEnded := h.epoch() == 0; hasEnded != isPage || (out.mail == leaseLeave) != isPage {
			t.Errorf("page %t: epoch %d, mail step %d", isPage, h.epoch(), out.mail)
		}
	}
}

func TestLeaseAnAnswerUnderReplacedRightsCountsForNothing(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(1))
	claim, before := h.goesAt(1, "claim"), h.changes
	h.changesRights(scriptTime(2))
	h.answered(claim, refusalBy(leaseB), scriptTime(2.1))
	out := h.isNotAllowed(before, scriptTime(2.2))
	if h.epoch() != 1 || !h.isWishOpen() || len(out.words) != 0 {
		t.Fatalf("epoch %d, wish open %t, %+v", h.epoch(), h.isWishOpen(), out)
	}
}

func TestLeaseP4ANamedWaitIsNeverShortened(t *testing.T) {
	for _, wait := range []time.Duration{24 * time.Hour, 30 * 24 * time.Hour} {
		h := newLeaseHand(t)
		h.claim(false, scriptTime(0))
		claim := h.sent(h.callAt(0, "claim"), leaseWhole, scriptTime(0))
		h.answered(claim, leaseAnswer{result: "unavailable", wait: wait}, scriptTime(1))
		h.disconnects(scriptTime(10))
		h.connects(scriptTime(11))
		h.claim(false, scriptTime(12))
		h.changesRights(scriptTime(13))
		h.connects(scriptTime(14))
		h.claimed, h.beat = moment{}, moment{}
		if due := h.dueAt(86400); due.call.verb != "" || !due.at.Equal(scriptTime(86401)) {
			t.Errorf("a wait of %v ends at %v (%q)", wait, due.at.Sub(leaseStart), due.call.verb)
		}
		h.callAt(86401, "claim")
	}
}

func TestLeaseAWaitUnderASecondIsASecond(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), leaseAnswer{result: "unavailable", wait: time.Millisecond}, scriptTime(1))
	if due := h.dueAt(1); due.call.verb != "" || !due.at.Equal(scriptTime(2)) {
		t.Fatalf("%+v", due)
	}
}

func TestLeaseP5ACallWithoutAnAnswerGoesAgainWithGrowingPauses(t *testing.T) {
	for part, want := range map[uint32][]float64{0: {5, 15, 35, 59, 83}, leaseWhole: {6.25, 18.75, 43.75, 73.75, 103.75}} {
		h := newLeaseHand(t)
		h.claim(false, scriptTime(0))
		h.sent(h.callAt(0, "claim"), part, scriptTime(0))
		for _, at := range want {
			if due := h.dueAt(at - 0.01); due.call.verb != "" || !due.at.Equal(scriptTime(at)) {
				t.Fatalf("with a random part of %d the next call goes at %v, not at %v", part, due.at.Sub(leaseStart), at)
			}
			h.sent(h.callAt(at, "claim"), part, scriptTime(at))
		}
	}
}

func TestLeaseAnUnsentReleaseHoldsNoClaim(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(1))
	h.unsent(h.callAt(1, "release"), 0, scriptTime(1))
	h.claim(false, scriptTime(8))
	h.callAt(8, "claim")
}

func TestLeaseE3TheReceiptsGoBeforeTheReleaseOnANewConnection(t *testing.T) {
	h := newHeldLease(t, 1)
	h.disconnects(scriptTime(1))
	h.letsGo(false, scriptTime(2))
	h.connects(scriptTime(20))
	owed := leaseMail{owed: true, by: scriptTime(25)}
	read := h.sent(h.next(scriptTime(20), owed).call, 0, scriptTime(20))
	h.answered(read, leaseOf(leaseMine, 1), scriptTime(20.1))
	if due := h.next(scriptTime(20), owed); due.call.verb != "" || !due.at.Equal(scriptTime(25)) {
		t.Fatalf("while receipts are owed %+v", due)
	}
	h.callAt(21, "release")
	if due := h.next(scriptTime(25), owed); due.call.verb != "release" {
		t.Fatalf("at its bound %+v", due)
	}
}

func TestLeaseRule15AReadSettlesTheOnlyClaimThatCanHaveWonItsEpoch(t *testing.T) {
	type try struct {
		at     float64
		answer *leaseAnswer
		by     float64
	}
	refused := refusalBy(leaseB)
	noLease, mine := leaseAnswer{result: "no_lease"}, leaseOf(leaseMine, 9)
	for name, run := range map[string]struct {
		claims, reads []try
		can           bool
	}{
		"the only claim":                            {[]try{{0, nil, 0}}, []try{{1, &mine, 1.1}}, false},
		"beside one that was refused":               {[]try{{0, &refused, 1}, {2, nil, 0}}, []try{{3, &mine, 3.1}}, false},
		"beside one that is refused later":          {[]try{{0, &refused, 5}, {2, nil, 0}}, []try{{3, &mine, 3.1}}, false},
		"beside one without an answer":              {[]try{{0, nil, 0}, {6, nil, 0}}, []try{{7, &mine, 7.1}}, true},
		"a claim went out meanwhile":                {[]try{{0, nil, 0}, {2, nil, 0}}, []try{{1, &mine, 3.1}}, true},
		"and that one was refused":                  {[]try{{0, nil, 0}, {2, &refused, 2.5}}, []try{{1, &mine, 3.1}}, true},
		"one of long ago may have won it":           {[]try{{0, nil, 0}, {1800, nil, 0}}, []try{{1801, &mine, 1801.1}}, true},
		"a read ten seconds later":                  {[]try{{0, nil, 0}}, []try{{10, &noLease, 10.1}}, false},
		"a read nine seconds later":                 {[]try{{0, nil, 0}}, []try{{9, &noLease, 9.1}}, true},
		"E5h, an overtaken read settles it by age":  {[]try{{0, nil, 0}, {6, nil, 0}}, []try{{11.04, &noLease, 12.09}, {12.04, &mine, 12.14}}, true},
		"E5i, one read names the epoch and is late": {[]try{{0, nil, 0}, {6, nil, 0}}, []try{{11.04, &mine, 11.14}}, true},
		"E5j, an earlier read after five seconds":   {[]try{{0, nil, 0}, {6, nil, 0}}, []try{{5.05, &noLease, 5.1}, {10.5, &mine, 10.6}}, true},
	} {
		h := newLeaseHand(t)
		h.claim(false, scriptTime(0))
		var events []scriptEvent
		plays := func(verb string, all []try) {
			for _, x := range all {
				var number uint64
				events = append(events, scriptEvent{scriptTime(x.at), func() { number = h.sent(leaseCall{verb: verb, word: 1}, 0, scriptTime(x.at)) }})
				if x.answer != nil {
					events = append(events, scriptEvent{scriptTime(x.by), func() { h.answered(number, *x.answer, scriptTime(x.by)) }})
				}
			}
		}
		plays("claim", run.claims)
		plays("read", run.reads)
		slices.SortStableFunc(events, func(a, b scriptEvent) int { return a.at.Compare(b.at) })
		for _, e := range events {
			e.do()
		}
		if can := h.canStillWin(); can != run.can {
			t.Errorf("%s: a claim can still win: %t", name, can)
		}
	}
}

func TestLeaseTheStepsForTheMail(t *testing.T) {
	ends := func(result string) func(*leaseHand) leaseOut {
		return func(h *leaseHand) leaseOut {
			return h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: result}, scriptTime(1))
		}
	}
	reads := func(a leaseAnswer) func(*leaseHand) leaseOut {
		return func(h *leaseHand) leaseOut {
			h.beats(scriptTime(90))
			return h.answered(h.goesAt(90, "read"), a, scriptTime(90.1))
		}
	}
	for name, run := range map[string]struct {
		does  func(*leaseHand) leaseOut
		step  leaseStep
		epoch uint64
	}{
		"superseded":             {ends("superseded"), leaseLeave, 0},
		"claim again":            {ends("claim_again"), leaseSuspend, 0},
		"no lease":               {reads(leaseAnswer{result: "no_lease"}), leaseSuspend, 0},
		"another session has it": {reads(leaseOf(leaseB, 2)), leaseDrop, 0},
		"another process has it": {reads(leaseOf(leasePast, 2)), leaseDrop, 0},
		"another session has it, after superseded": {func(h *leaseHand) leaseOut {
			ends("superseded")(h)
			return h.answered(h.goesAt(1, "read"), leaseOf(leaseB, 2), scriptTime(1.1))
		}, leaseDrop, 0},
		"the same epoch":                      {reads(leaseOf(leaseMine, 1)), leaseNoStep, 1},
		"a newer epoch":                       {reads(leaseOf(leaseMine, 2)), leaseHold, 2},
		"not allowed":                         {func(h *leaseHand) leaseOut { return h.isNotAllowed(h.changes, scriptTime(1)) }, leaseLeave, 1},
		"the connection is lost":              {func(h *leaseHand) leaseOut { return h.disconnects(scriptTime(1)) }, leaseSuspend, 1},
		"a new connection":                    {func(h *leaseHand) leaseOut { h.disconnects(scriptTime(1)); return h.connects(scriptTime(2)) }, leaseHold, 1},
		"a connection in place of another":    {func(h *leaseHand) leaseOut { return h.connects(scriptTime(2)) }, leaseHold, 1},
		"the program ends":                    {func(h *leaseHand) leaseOut { return h.finishes(time.Minute, scriptTime(2)) }, leaseSuspend, 1},
		"the host releases":                   {func(h *leaseHand) leaseOut { return h.letsGo(false, scriptTime(1)) }, leaseLeave, 1},
		"and claims again before it has gone": {func(h *leaseHand) leaseOut { h.letsGo(false, scriptTime(1)); return h.claim(false, scriptTime(1)) }, leaseHold, 1},
		"the release is done": {func(h *leaseHand) leaseOut {
			h.letsGo(false, scriptTime(1))
			return h.answered(h.goesAt(1, "release"), leaseAnswer{result: "done"}, scriptTime(1.1))
		}, leaseDrop, 0},
		"a claim renews the epoch": {func(h *leaseHand) leaseOut {
			h.claim(false, scriptTime(1))
			return h.answered(h.goesAt(1, "claim"), heldAnswer(1), scriptTime(1.1))
		}, leaseNoStep, 1},
		"an epoch that nobody wants": {func(h *leaseHand) leaseOut {
			h.letsGo(false, scriptTime(1))
			h.answered(h.goesAt(1, "release"), leaseAnswer{result: "done"}, scriptTime(1.1))
			h.claimed = moment{order: 1, at: scriptTime(1)}
			h.beats(scriptTime(90))
			return h.answered(h.goesAt(90, "read"), leaseOf(leaseMine, 2), scriptTime(90.1))
		}, leaseLeave, 2},
	} {
		h := newHeldLease(t, 1)
		if out := run.does(h); out.mail != run.step || out.epoch != run.epoch {
			t.Errorf("%s: step %d with epoch %d, not %d with %d", name, out.mail, out.epoch, run.step, run.epoch)
		}
	}
}

func TestLeaseRule13SinceWhenTheRoleStandsStill(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.goesAt(0, "claim")
	for at := 50.0; at < 200; at += 50 {
		h.disconnects(scriptTime(at))
		h.connects(scriptTime(at + 1))
		h.goesAt(at+1, "claim")
	}
	if verb, since, isNamed := h.stillSince(scriptTime(160), leaseMail{}); verb != "claim" || !since.Equal(scriptTime(0)) || isNamed {
		t.Fatalf("%q since %v, named %t", verb, since.Sub(leaseStart), isNamed)
	}
	h.answered(h.latest("claim").number, leaseAnswer{result: "unavailable", wait: time.Hour}, scriptTime(170))
	if verb, since, isNamed := h.stillSince(scriptTime(180), leaseMail{}); verb != "claim" || !since.Equal(scriptTime(170)) || !isNamed {
		t.Fatalf("%q since %v, named %t", verb, since.Sub(leaseStart), isNamed)
	}
	h.letsGo(false, scriptTime(190))
	h.answered(h.goesAt(190, "read"), leaseAnswer{result: "no_lease"}, scriptTime(190.1))
	if verb, since, _ := h.stillSince(scriptTime(191), leaseMail{}); verb != "" {
		t.Fatalf("a role that the host has released waits for %q since %v", verb, since.Sub(leaseStart))
	}
}

func TestLeaseARestoredEpochThatIsReleasedIsNoLoss(t *testing.T) {
	h := newHeldLease(t, 1)
	h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "claim_again"}, scriptTime(10))
	h.answered(h.goesAt(10, "claim"), heldAnswer(1), scriptTime(10.1))
	h.answered(h.goesAt(10.1, "release"), leaseAnswer{result: "done"}, scriptTime(10.2))
	read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(11))
	if out := h.answered(read, leaseOf(leaseHolder{}, 1), scriptTime(11.1)); len(out.words) != 0 {
		t.Fatalf("while the next claim waits the host hears %+v", out.words)
	}
	h.answered(h.goesAt(15.2, "claim"), heldAnswer(2), scriptTime(15.3))
	if h.epoch() != 2 {
		t.Fatalf("the lease has epoch %d", h.epoch())
	}
}

func (h *leaseHand) knows(who leaseWho, epoch uint64) {
	h.t.Helper()
	if h.known.who != who || h.known.epoch != epoch {
		h.t.Fatalf("the library knows %+v", h.known)
	}
}

func TestLeaseAnOrdinaryReleaseSaysNothingAgainstAHigherEpoch(t *testing.T) {
	h := newHeldLease(t, 1)
	h.beats(scriptTime(90))
	read := h.goesAt(90, "read")
	h.letsGo(false, scriptTime(95))
	release := h.goesAt(95, "release")
	h.answered(read, leaseOf(leaseB, 2), scriptTime(95.1))
	h.answered(release, leaseAnswer{result: "done"}, scriptTime(95.2))
	h.knows(leaseOther, 2)
}

func newRestoredLease(t *testing.T) (h *leaseHand, release uint64) {
	h = newHeldLease(t, 1)
	h.beats(scriptTime(90))
	h.answered(h.goesAt(90, "read"), leaseOf(leaseB, 2), scriptTime(90.1))
	h.beats(scriptTime(180))
	h.answered(h.goesAt(180, "read"), leaseOf(leaseMine, 1), scriptTime(180.1))
	return h, h.goesAt(180.1, "release")
}

func TestLeaseTheReleaseOfAnEpochThatWasOverLeavesNobody(t *testing.T) {
	h, release := newRestoredLease(t)
	h.answered(release, leaseAnswer{result: "done"}, scriptTime(180.2))
	h.knows(leaseNobody, 2)
}

func TestLeaseASessionThatTookTheRoleBehindThatReleaseKeepsIt(t *testing.T) {
	h, release := newRestoredLease(t)
	read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(180.2))
	h.answered(read, leaseOf(leaseHolder{session: "C"}, 3), scriptTime(180.3))
	h.answered(release, leaseAnswer{result: "done"}, scriptTime(180.4))
	h.knows(leaseOther, 3)
}

func TestLeaseAnOldReadStillEndsTheOwnEpoch(t *testing.T) {
	for name, answer := range map[string]leaseAnswer{"released": leaseOf(leaseHolder{}, 1), "no lease": {result: "no_lease"}} {
		h := newHeldLease(t, 1)
		read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(10))
		h.claim(false, scriptTime(15))
		h.answered(h.goesAt(15, "claim"), heldAnswer(1), scriptTime(15.1))
		h.answered(read, answer, scriptTime(15.2))
		if h.epoch() != 0 {
			t.Errorf("%s: the library still holds epoch %d", name, h.epoch())
		}
	}
}

func TestLeaseK2APendingRoleIsClaimedAgainBehindAReadThatFoundNobody(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), refusalBy(leasePast), scriptTime(0.1))
	read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(1))
	claim := h.goesAt(6, "claim")
	h.answered(read, leaseOf(leaseHolder{}, 1), scriptTime(6.2))
	h.answered(claim, refusalBy(leasePast), scriptTime(6.3))
	h.heardLast(heardPending, leasePast)
	if due := h.dueAt(6.3); due.call.verb != "" || !due.at.Equal(scriptTime(11.3)) {
		t.Fatalf("the next claim is due at %v (%q)", due.at.Sub(leaseStart), due.call.verb)
	}
	h.callAt(11.3, "claim")
}

func TestLeaseEachClaimsRefusalCanNameANewHolder(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), refusalBy(leasePast), scriptTime(0.1))
	h.claim(false, scriptTime(20))
	claim := h.goesAt(20, "claim")
	read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(21))
	h.answered(read, leaseAnswer{result: "no_lease"}, scriptTime(21.1))
	h.answered(claim, refusalBy(leaseB), scriptTime(21.2))
	h.heardLast(heardLost, leaseB)
}

func TestLeaseTheAnswerToAnOlderReleaseEndsNoNewerEpoch(t *testing.T) {
	h := newHeldLease(t, 1)
	h.beats(scriptTime(90))
	read := h.goesAt(90, "read")
	h.letsGo(false, scriptTime(95))
	release := h.goesAt(95, "release")
	h.answered(read, leaseOf(leaseMine, 2), scriptTime(95.1))
	h.answered(release, leaseAnswer{result: "superseded"}, scriptTime(95.2))
	h.knows(leaseOurs, 2)
}

func TestLeaseARestoredReleaseThatIsSupersededChangesNothing(t *testing.T) {
	h := newHeldLease(t, 1)
	h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "claim_again"}, scriptTime(10))
	h.answered(h.goesAt(10, "claim"), heldAnswer(1), scriptTime(10.1))
	h.answered(h.goesAt(10.1, "release"), leaseAnswer{result: "superseded"}, scriptTime(10.2))
	h.knows(leaseAgain, 1)
	h.callAt(15.2, "claim")
}

func TestLeaseARefusalCountsAgainstAReadThatWasAskedBefore(t *testing.T) {
	h := newHeldLease(t, 1)
	h.beats(scriptTime(90))
	h.answered(h.goesAt(90, "read"), leaseOf(leaseB, 2), scriptTime(90.1))
	read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(99))
	h.claim(false, scriptTime(100))
	claim := h.goesAt(104, "claim")
	h.answered(read, leaseAnswer{result: "no_lease"}, scriptTime(104.1))
	out := h.answered(claim, refusalBy(leaseB), scriptTime(104.2))
	if len(out.words) != 1 || out.words[0].holder != leaseB {
		t.Fatalf("the host hears %+v", out.words)
	}
}

func TestLeaseOnlyTheNewestReadFindsNobodyForAClaimByForce(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(10))
	first := h.goesAt(10, "read")
	second := h.goesAt(15, "read")
	h.answered(first, leaseAnswer{result: "no_lease"}, scriptTime(16))
	if due := h.dueAt(16); due.call.verb != "" {
		t.Fatalf("after an answer of 6 seconds ago %+v goes", due.call)
	}
	h.answered(second, leaseAnswer{result: "no_lease"}, scriptTime(16.1))
	if call := h.callAt(16.1, "claim"); call.mode != native.RoleClaimModeHard {
		t.Fatalf("%+v goes", call)
	}
}

func TestLeaseAnAnswerCountsHoweverLateItIs(t *testing.T) {
	h := newHeldLease(t, 1)
	h.beats(scriptTime(90))
	first := h.goesAt(90, "read")
	for _, at := range []float64{95, 105, 125} {
		h.goesAt(at, "read")
	}
	h.answered(first, leaseOf(leaseB, 2), scriptTime(135))
	h.heardLast(heardLost, leaseB)
}

func TestLeaseAClaimAfterTheReleaseOfARestoredEpochCounts(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(2))
	h.goesAt(2, "claim")
	h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "superseded"}, scriptTime(4))
	h.answered(h.goesAt(4, "read"), leaseOf(leaseMine, 1), scriptTime(4.1))
	h.answered(h.goesAt(7, "release"), leaseAnswer{result: "done"}, scriptTime(7.1))
	h.answered(h.goesAt(7.1, "claim"), refusalBy(leaseMine), scriptTime(7.2))
	if due := h.dueAt(7.2); due.call.verb != "" || !due.at.Equal(scriptTime(12.2)) {
		t.Fatalf("after the refusal %+v", due)
	}
}

func TestLeaseTheReleaseThatIsOutServesForEachAnswerThatShowsItsEpoch(t *testing.T) {
	h := newHeldLease(t, 1)
	h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "claim_again"}, scriptTime(10))
	first := h.goesAt(10, "claim")
	h.answered(h.goesAt(15, "claim"), heldAnswer(1), scriptTime(15.1))
	release := h.goesAt(15.1, "release")
	h.answered(first, heldAnswer(1), scriptTime(15.2))
	h.answered(release, leaseAnswer{result: "done"}, scriptTime(15.3))
	h.callAt(20.3, "claim")
}

func TestLeaseOneDoneOutweighsTheOtherTriesOfItsRelease(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(2))
	h.goesAt(2, "claim")
	h.goesAt(7, "claim")
	h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "superseded"}, scriptTime(8))
	h.answered(h.goesAt(8, "read"), leaseOf(leaseMine, 1), scriptTime(8.1))
	first := h.goesAt(8.1, "release")
	h.answered(h.goesAt(13.1, "release"), leaseAnswer{result: "done"}, scriptTime(13.2))
	h.answered(first, leaseAnswer{result: "superseded"}, scriptTime(13.2))
	h.callAt(13.2, "claim")
}

func TestLeaseAQuestionThatWaitsHoldsNoClaimOfTheHost(t *testing.T) {
	h := newHeldLease(t, 1)
	h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "superseded"}, scriptTime(2.3))
	h.answered(h.goesAt(2.3, "read"), leaseAnswer{result: "unavailable", wait: 2 * time.Minute}, scriptTime(2.4))
	h.waited(scriptTime(7.3))
	h.heardLast(heardLost, leaseHolder{})
	h.claim(false, scriptTime(22.6))
	h.answered(h.goesAt(22.6, "claim"), heldAnswer(1), scriptTime(24))
	h.answered(h.goesAt(24, "release"), leaseAnswer{result: "superseded"}, scriptTime(24.1))
	h.answered(h.goesAt(24.1, "claim"), refusalBy(leaseMine), scriptTime(24.2))
	if due := h.dueAt(24.2); due.call.verb != "" || !due.at.Equal(scriptTime(29.2)) {
		t.Fatalf("after the refusal %+v", due)
	}
}

func TestLeaseAnOldLossHoldsNoClaimOfTheHost(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(true, scriptTime(2))
	h.answered(h.goesAt(2, "release"), leaseAnswer{result: "superseded"}, scriptTime(2.1))
	h.beats(scriptTime(90))
	h.goesAt(90, "read")
	h.goesAt(95, "read")
	h.claim(false, scriptTime(101))
	h.answered(h.goesAt(101, "claim"), heldAnswer(1), scriptTime(101.1))
	h.answered(h.goesAt(101.1, "release"), leaseAnswer{result: "claim_again"}, scriptTime(101.2))
	h.callAt(101.2, "claim")
}

func TestLeaseReleasedCountsAgainstAHolderThatAReadHasShown(t *testing.T) {
	for name, run := range map[string]struct {
		answers func(h *leaseHand, first, second uint64)
		who     leaseWho
	}{
		"the older look says released, and comes last": {func(h *leaseHand, first, second uint64) {
			h.answered(second, leaseOf(leaseB, 5), scriptTime(101))
			h.answered(first, leaseOf(leaseHolder{}, 5), scriptTime(102))
		}, leaseNobody},
		"a look from after the release was known names the holder": {func(h *leaseHand, first, second uint64) {
			h.answered(first, leaseOf(leaseHolder{}, 5), scriptTime(101))
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(102)), leaseOf(leaseB, 5), scriptTime(103))
		}, leaseOther},
		"the older look names the holder": {func(h *leaseHand, first, second uint64) {
			h.answered(first, leaseOf(leaseB, 5), scriptTime(101))
			h.answered(second, leaseOf(leaseHolder{}, 5), scriptTime(102))
		}, leaseNobody},
		"a holder with a higher epoch": {func(h *leaseHand, first, second uint64) {
			h.answered(second, leaseOf(leaseB, 6), scriptTime(101))
			h.answered(first, leaseOf(leaseHolder{}, 5), scriptTime(102))
		}, leaseOther},
	} {
		h := newHeldLease(t, 1)
		h.letsGo(false, scriptTime(2))
		h.answered(h.goesAt(2, "release"), leaseAnswer{result: "done"}, scriptTime(2.1))
		h.beats(scriptTime(90))
		first := h.goesAt(90, "read")
		run.answers(h, first, h.goesAt(95, "read"))
		if h.known.who != run.who {
			t.Errorf("%s: the library knows %+v", name, h.known)
		}
	}
}

func TestLeaseReleasedCountsAgainstARefusalOnlyIfItWasAskedAfter(t *testing.T) {
	c := leaseHolder{session: "C", process: "c"}
	for name, run := range map[string]struct {
		answers func(h *leaseHand, claim, read uint64)
		who     leaseWho
	}{
		"the refusal comes first": {func(h *leaseHand, claim, read uint64) {
			h.answered(claim, refusalBy(c), scriptTime(100.2))
			h.answered(read, leaseOf(leaseHolder{}, 5), scriptTime(100.3))
		}, leaseOther},
		"the look comes first": {func(h *leaseHand, claim, read uint64) {
			h.answered(read, leaseOf(leaseHolder{}, 5), scriptTime(100.2))
			h.answered(claim, refusalBy(c), scriptTime(100.3))
		}, leaseOther},
		"the look is asked after the refusal": {func(h *leaseHand, claim, read uint64) {
			h.answered(claim, refusalBy(c), scriptTime(100.2))
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(105)), leaseOf(leaseHolder{}, 5), scriptTime(105.1))
		}, leaseNobody},
	} {
		h := newHeldLease(t, 1)
		h.beats(scriptTime(90))
		h.answered(h.goesAt(90, "read"), leaseOf(leaseB, 5), scriptTime(90.1))
		h.claim(false, scriptTime(100))
		claim := h.goesAt(100, "claim")
		run.answers(h, claim, h.sent(leaseCall{verb: "read"}, 0, scriptTime(100.1)))
		if h.known.who != run.who {
			t.Errorf("%s: the library knows %+v", name, h.known)
		}
	}
}

func TestLeaseRule13AForceStandsStillWhileItsLookWaits(t *testing.T) {
	h := newHeldLease(t, 1)
	h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "superseded"}, scriptTime(2.3))
	h.answered(h.goesAt(2.3, "read"), leaseAnswer{result: "unavailable", wait: 30 * time.Minute}, scriptTime(2.4))
	h.waited(scriptTime(7.3))
	h.heardLast(heardLost, leaseHolder{})
	h.claim(true, scriptTime(22.6))
	if due := h.dueAt(143); due.call.verb != "" || !due.at.Equal(scriptTime(1802.4)) {
		t.Fatalf("beside the named wait %+v", due)
	}
	if verb, since, isNamed := h.stillSince(scriptTime(143), leaseMail{}); verb != "read" || !since.Equal(scriptTime(2.4)) || !isNamed {
		t.Fatalf("%q since %v, named %t", verb, since.Sub(leaseStart), isNamed)
	}
}

func TestLeaseAClaimAfterNoLeaseCounts(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(10))
	h.answered(h.goesAt(10, "read"), leaseAnswer{result: "no_lease"}, scriptTime(10.1))
	h.goesAt(10.1, "claim")
	h.answered(h.goesAt(15.1, "read"), leaseAnswer{result: "no_lease"}, scriptTime(15.2))
	h.answered(h.goesAt(15.2, "claim"), refusalBy(leaseMine), scriptTime(15.3))
	if due := h.dueAt(15.3); due.call.verb != "" || !due.at.Equal(scriptTime(20.3)) {
		t.Fatalf("after the refusal %+v", due)
	}
}

func TestLeaseANewConnectionShortensNoPauseThatCounts(t *testing.T) {
	h := newHeldLease(t, 1)
	h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "claim_again"}, scriptTime(10))
	h.answered(h.goesAt(10, "claim"), heldAnswer(1), scriptTime(10.1))
	h.answered(h.goesAt(10.1, "release"), leaseAnswer{result: "done"}, scriptTime(10.2))
	h.answered(h.goesAt(15.2, "claim"), refusalBy(leaseMine), scriptTime(15.3))
	h.disconnects(scriptTime(16))
	h.connects(scriptTime(17))
	if due := h.dueAt(17); due.call.verb != "" || !due.at.Equal(scriptTime(25.3)) {
		t.Fatalf("on the new connection %+v", due)
	}
}

func (h *leaseHand) endsAt(seconds float64, result string) {
	h.t.Helper()
	h.mailEnds(leaseMailEnd{epoch: h.epoch(), rights: h.changes, result: result, isPage: true}, scriptTime(seconds))
	if h.epoch() != 0 {
		h.t.Fatalf("epoch %d goes on after %q", h.epoch(), result)
	}
}

func (h *leaseHand) nextClaimAt(from, at float64) {
	h.t.Helper()
	if due := h.dueAt(from); due.call.verb != "" || !due.at.Equal(scriptTime(at)) {
		h.t.Fatalf("at %v a %q goes, and the next at %v, not a claim at %v", from, due.call.verb, due.at.Sub(leaseStart), at)
	}
	h.callAt(at, "claim")
}

func TestLeaseAPauseRunsFromTheFirstAnswerSinceTheClaim(t *testing.T) {
	h := newHeldLease(t, 1)
	h.endsAt(10, "claim_again")
	h.answered(h.goesAt(10, "claim"), heldAnswer(2), scriptTime(10.1))
	h.endsAt(10.2, "claim_again")
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(12)), leaseOf(leaseMine, 1), scriptTime(12.1))
	h.answered(h.goesAt(12.1, "release"), leaseAnswer{result: "claim_again"}, scriptTime(14))
	h.nextClaimAt(14, 15.2)
}

func TestLeaseAPendingRolesPauseRunsFromTheFirstAnswerToo(t *testing.T) {
	h := newHeldLease(t, 1)
	h.endsAt(10, "claim_again")
	for _, at := range []float64{10, 15.1} {
		h.answered(h.goesAt(at, "claim"), refusalBy(leaseMine), scriptTime(at+0.1))
	}
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(15.3)), leaseOf(leasePast, 2), scriptTime(15.4))
	h.heardLast(heardPending, leasePast)
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(16)), leaseOf(leaseMine, 1), scriptTime(16.1))
	h.answered(h.goesAt(16.1, "release"), leaseAnswer{result: "superseded"}, scriptTime(18))
	h.nextClaimAt(18, 25.2)
}

func TestLeaseAClaimAfterASupersededReleaseCounts(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(10))
	h.goesAt(10, "claim")
	h.changesRights(scriptTime(10.1))
	h.connects(scriptTime(10.1))
	h.endsAt(10.1, "superseded")
	h.answered(h.goesAt(10.1, "read"), leaseOf(leaseMine, 1), scriptTime(10.2))
	h.answered(h.goesAt(10.2, "release"), leaseAnswer{result: "superseded"}, scriptTime(10.3))
	h.answered(h.goesAt(10.3, "claim"), heldAnswer(4), scriptTime(10.4))
	h.endsAt(10.5, "claim_again")
	h.nextClaimAt(10.5, 15.5)
}

func TestLeaseTheClaimsOfALookBeforeForceCount(t *testing.T) {
	h := newHeldLease(t, 5)
	h.claim(true, scriptTime(10))
	for i, at := range []float64{10, 15.2, 25.4, 45.6} {
		h.answered(h.goesAt(at, "read"), leaseOf(leasePast, 2), scriptTime(at+0.1))
		h.answered(h.goesAt(at+0.1, "claim"), refusalBy(leaseMine), scriptTime(at+0.2))
		if pause := h.paced().Sub(h.gone.at); pause != []time.Duration{5, 10, 20, 40}[i]*time.Second {
			t.Fatalf("after claim %d the pause is %v", i, pause)
		}
		if i < 3 {
			h.forceLookWaits(at)
		}
	}
	h.beats(scriptTime(50))
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(50.5)), leaseOf(leasePast, 2), scriptTime(50.6))
	if due := h.dueAt(50.6); due.call.verb == "claim" {
		t.Fatal("the heartbeat's look cuts the pause of 40 seconds short")
	}
}

func (h *leaseHand) forceLookWaits(at float64) {
	h.t.Helper()
	if due := h.dueAt(at + 0.2); due.call.verb != "" {
		h.t.Fatalf("a %s goes at once after the look of %v", due.call.verb, at)
	}
}

func TestLeaseAWordOfTheHostKeepsTheCount(t *testing.T) {
	h := newHeldLease(t, 1)
	h.changesRights(scriptTime(5))
	h.connects(scriptTime(5))
	h.answered(h.goesAt(5, "claim"), refusalBy(leaseMine), scriptTime(5.1))
	h.disconnects(scriptTime(6))
	h.connects(scriptTime(6))
	h.answered(h.goesAt(6, "claim"), refusalBy(leaseMine), scriptTime(6.1))
	h.claim(false, scriptTime(7))
	h.answered(h.goesAt(7, "claim"), heldAnswer(2), scriptTime(7.1))
	h.endsAt(7.2, "claim_again")
	h.nextClaimAt(7.2, 12.2)
}

func TestLeaseASecondLookFromBeforeTheClaimBringsNoOther(t *testing.T) {
	h := newHeldLease(t, 2)
	h.beats(scriptTime(90))
	first := h.goesAt(90, "read")
	h.answered(h.goesAt(95, "read"), leaseOf(leaseMine, 1), scriptTime(95.1))
	h.answered(h.goesAt(95.1, "claim"), heldAnswer(2), scriptTime(95.2))
	h.answered(first, leaseOf(leaseMine, 1), scriptTime(96))
	if due := h.dueAt(96); due.call.verb == "claim" {
		t.Fatal("the older look asks what the claim has answered")
	}
}

func TestLeaseTheMailRunsAgainOnceTheReleaseHasToWait(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(1))
	release := h.goesAt(1, "release")
	h.claim(false, scriptTime(1.05))
	out := h.answered(release, leaseAnswer{result: "unavailable", wait: time.Minute}, scriptTime(1.1))
	if h.heardLast(heardHeld, leaseHolder{}); out.mail != leaseHold || out.epoch != 1 {
		t.Fatalf("the host has heard held, and the mail hears %+v", out)
	}
}

func TestLeaseANoLeaseThatSaysNothingNewHurriesNoClaim(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(2))
	read := h.goesAt(2, "read")
	h.claim(false, scriptTime(10))
	h.goesAt(10, "claim")
	h.goesAt(15, "claim")
	h.answered(read, leaseAnswer{result: "no_lease"}, scriptTime(18))
	h.nextClaimAt(18, 25)
}

func TestLeaseANewHoldSettlesWhatCameBefore(t *testing.T) {
	h := newHeldLease(t, 1)
	h.connects(scriptTime(20))
	claim := h.goesAt(20, "claim")
	h.endsAt(20.1, "claim_again")
	h.answered(claim, heldAnswer(2), scriptTime(20.1))
	h.connects(scriptTime(120))
	h.answered(h.goesAt(120, "claim"), refusalBy(leaseMine), scriptTime(120.1))
	h.endsAt(120.1, "claim_again")
	h.callAt(120.1, "claim")
}

func TestLeaseANameThatComesAfterTheWishIsNotTold(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(1))
	second := h.goesAt(1, "claim")
	h.claim(false, scriptTime(3))
	h.answered(second, refusalBy(leaseHolder{}), scriptTime(3.5))
	h.heardLast(heardLost, leaseHolder{})
	h.answered(h.goesAt(3.5, "claim"), refusalBy(leaseHolder{}), scriptTime(3.75))
	h.beats(scriptTime(90))
	if out := h.answered(h.goesAt(90, "read"), leaseOf(leaseB, 2), scriptTime(90.1)); len(out.words) != 0 {
		t.Fatalf("the host hears %+v", out.words)
	}
}

func TestLeaseTheFirstClaimOfAWordLengthensNoWait(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	h.answered(h.goesAt(0, "read"), leaseOf(leasePast, 5), scriptTime(1))
	h.answered(h.goesAt(1, "claim"), refusalBy(leasePast), scriptTime(2))
	h.heardLast(heardPending, leasePast)
	h.nextClaimAt(2, 7)
	h.answered(h.goesAt(7, "claim"), refusalBy(leasePast), scriptTime(8))
	h.nextClaimAt(8, 18)
}

func TestLeaseACallThatCouldNotBeSentHoldsNoOther(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(10))
	h.unsent(h.callAt(10, "release"), 0, scriptTime(10))
	h.claim(false, scriptTime(11))
	h.unsent(h.callAt(11, "claim"), 0, scriptTime(11))
	h.claim(true, scriptTime(12))
	h.unsent(h.callAt(12, "read"), 0, scriptTime(12))
	h.letsGo(false, scriptTime(13))
	h.callAt(15, "release")
	h.claim(false, scriptTime(13))
	h.callAt(13, "claim")
}

func TestLeaseK5AReleaseOfAnOldEpochHoldsTheClaimForFiveSeconds(t *testing.T) {
	h := newHeldLease(t, 1)
	h.endsAt(10, "claim_again")
	h.answered(h.goesAt(10, "claim"), heldAnswer(1), scriptTime(10.1))
	h.goesAt(10.1, "release")
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(11)), leaseOf(leaseB, 2), scriptTime(11.1))
	h.heardLast(heardLost, leaseB)
	h.claim(false, scriptTime(12))
	h.nextClaimAt(12, 15.1)
	h.answered(h.goesAt(15.1, "claim"), heldAnswer(1), scriptTime(15.2))
	if h.heardLast(heardLost, leaseB); !h.isWishOpen() {
		t.Fatal("held 1 answers the wish")
	}
	h.answered(h.goesAt(15.2, "release"), leaseAnswer{result: "done"}, scriptTime(15.3))
	h.nextClaimAt(15.3, 20.2)
	h.answered(h.goesAt(20.2, "claim"), heldAnswer(3), scriptTime(20.3))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseK5AReleaseOfThePresentHoldHoldsTheClaimUntilItsAnswer(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(10))
	h.goesAt(10, "release")
	h.claim(false, scriptTime(11))
	h.goesAt(15, "release")
	last := h.goesAt(25, "release")
	for _, at := range []float64{30.5, 44} {
		if due := h.dueAt(at); due.call.verb != "" {
			t.Fatalf("at %v a %s goes beside the release", at, due.call.verb)
		}
	}
	h.answered(last, leaseAnswer{result: "done"}, scriptTime(44))
	h.callAt(44, "claim")
}

func TestLeaseAnOldEpochsReleaseIsOverOnceALaterReadNamesNobody(t *testing.T) {
	for name, answer := range map[string]leaseAnswer{"nobody": leaseOf(leaseHolder{}, 1), "no lease": {result: "no_lease"}, "another": leaseOf(leaseB, 1)} {
		h := newHeldLease(t, 1)
		h.endsAt(10, "claim_again")
		h.answered(h.goesAt(10, "claim"), heldAnswer(1), scriptTime(10))
		h.answered(h.goesAt(10, "release"), leaseAnswer{result: "unavailable", wait: 30 * time.Minute}, scriptTime(11))
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(12)), answer, scriptTime(13))
		h.letsGo(false, scriptTime(14))
		if due := h.dueAt(3600); due.call.verb == "release" {
			t.Errorf("%s: epoch 1 is released once more", name)
		}
	}
}

func TestLeaseALateHoldThatIsLostHurriesTheClaim(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(1))
	first := h.goesAt(1, "claim")
	h.goesAt(6, "claim")
	h.answered(first, heldAnswer(2), scriptTime(7))
	h.endsAt(7.5, "claim_again")
	h.callAt(7.5, "claim")
}

func TestLeaseTheLookForAWordByForceHasPausesOfItsOwn(t *testing.T) {
	h := newHeldLease(t, 1)
	h.endsAt(1, "superseded")
	h.goesAt(1, "read")
	h.waited(scriptTime(6))
	h.claim(true, scriptTime(14))
	h.goesAt(14, "read")
	h.callAt(19, "read")
}

func TestLeaseAClaimWithoutAnEpochGoesBehindNoOtherCall(t *testing.T) {
	h := newHeldLease(t, 1)
	h.endsAt(10, "superseded")
	older := h.goesAt(10, "read")
	h.waited(scriptTime(15))
	h.claim(true, scriptTime(16))
	h.answered(h.goesAt(16, "read"), leaseAnswer{result: "no_lease"}, scriptTime(17))
	h.answered(older, leaseOf(leaseMine, 1), scriptTime(17))
	h.answered(h.goesAt(17, "release"), leaseAnswer{result: "claim_again"}, scriptTime(17.5))
	h.callAt(17.5, "read")
}

func TestLeaseAnUnsentClaimHidesNoRefusal(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(10))
	claim := h.goesAt(10, "claim")
	h.unsent(h.callAt(15, "claim"), 0, scriptTime(15))
	h.answered(claim, refusalBy(leaseMine), scriptTime(16))
	h.callAt(16, "claim")
}

func TestLeaseAClaimAfterALookAtAnOldEpochCounts(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(2))
	h.answered(h.goesAt(2, "release"), leaseAnswer{result: "unavailable", wait: 2 * time.Minute}, scriptTime(2.5))
	h.claim(false, scriptTime(3))
	h.answered(h.goesAt(3, "claim"), heldAnswer(1), scriptTime(3.5))
	h.endsAt(10, "claim_again")
	h.goesAt(10, "claim")
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(11)), leaseOf(leaseMine, 1), scriptTime(12))
	h.answered(h.goesAt(15, "claim"), refusalBy(leaseMine), scriptTime(15.5))
	h.nextClaimAt(15.5, 25.5)
}

func TestLeaseARefusalOfAnOlderWordsClaimLengthensNoWait(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), refusalBy(leasePast), scriptTime(0))
	older := h.goesAt(5, "claim")
	h.claim(false, scriptTime(6))
	h.answered(older, refusalBy(leasePast), scriptTime(6.5))
	h.answered(h.goesAt(6.5, "claim"), refusalBy(leasePast), scriptTime(7))
	h.nextClaimAt(7, 12)
}

func TestLeaseAReleaseThatCouldNotBeSentServesNoLaterAnswer(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(true, scriptTime(1))
	first := h.goesAt(1, "release")
	h.unsent(h.callAt(6, "release"), 0, scriptTime(6))
	h.claim(false, scriptTime(7))
	h.answered(first, leaseAnswer{result: "done"}, scriptTime(7.5))
	h.answered(h.goesAt(7.5, "claim"), heldAnswer(1), scriptTime(8))
	h.callAt(8, "release")
}

func TestLeaseAHeldForAnEpochThatWasOverAnswersNoWish(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(1))
	earlier := h.goesAt(1, "claim")
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(2)), leaseOf(leaseB, 5), scriptTime(3))
	h.claim(false, scriptTime(4))
	claim := h.goesAt(6, "claim")
	h.answered(earlier, heldAnswer(7), scriptTime(7))
	h.answered(claim, heldAnswer(1), scriptTime(8))
	if !h.isWishOpen() || h.epoch() != 7 {
		t.Fatalf("held 1 ends the wish, or the hold: epoch %d", h.epoch())
	}
	h.callAt(8, "claim")
}

func TestLeaseAHeartbeatShortensNoPauseOfTheLookBeforeForce(t *testing.T) {
	h := newHeldLease(t, 1)
	h.endsAt(10, "claim_again")
	h.claim(true, scriptTime(10))
	looks := func(at float64) {
		h.answered(h.goesAt(at, "read"), leaseOf(leaseMine, 1), scriptTime(at))
		h.answered(h.goesAt(at, "release"), leaseAnswer{result: "claim_again"}, scriptTime(at))
	}
	looks(10)
	looks(15)
	looks(25)
	h.beats(scriptTime(30))
	looks(30)
	if due := h.dueAt(36); due.call.verb != "" || due.at.Before(scriptTime(50)) {
		t.Fatalf("after the heartbeat's look %+v", due)
	}
}

func TestLeaseALowerEpochCountsAgainstARefusalOnlyIfItWasAskedAfter(t *testing.T) {
	c := leaseHolder{session: "C", process: "c"}
	for name, run := range map[string]struct {
		first       leaseHolder
		answer      leaseAnswer
		isAskedLate bool
		want        leaseHolder
	}{
		"another session, and C later":           {leaseB, leaseOf(c, 1), false, leaseB},
		"another session, and nobody later":      {leaseB, leaseOf(leaseHolder{}, 1), false, leaseB},
		"another process, and C later":           {leasePast, leaseOf(c, 1), false, leasePast},
		"another session, asked after the claim": {leaseB, leaseOf(c, 1), true, c},
		"another process, asked after the claim": {leasePast, leaseOf(c, 1), true, c},
	} {
		h := newLeaseHand(t)
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(1)), leaseOf(run.first, 2), scriptTime(2))
		h.claim(false, scriptTime(3))
		claim := h.goesAt(3, "claim")
		read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(4))
		h.answered(claim, refusalBy(run.first), scriptTime(5))
		if run.isAskedLate {
			read = h.sent(leaseCall{verb: "read"}, 0, scriptTime(9))
		}
		h.answered(read, run.answer, scriptTime(10))
		if h.known.holder != run.want || h.known.epoch != 2 {
			t.Errorf("%s: the library knows %+v", name, h.known)
		}
	}
}

func TestLeaseAReleaseAsksNobodyWhoHasTheRole(t *testing.T) {
	h := newHeldLease(t, 2)
	read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(1))
	h.letsGo(false, scriptTime(2))
	h.answered(h.goesAt(6, "release"), leaseAnswer{result: "done"}, scriptTime(6.5))
	h.answered(read, leaseOf(leaseB, 1), scriptTime(7))
	h.knows(leaseOther, 2)
}

func TestLeaseALateHeldForAnOldEpochWaitsForNoOlderRelease(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(2))
	for _, at := range []float64{2, 7, 17, 37, 61} {
		h.goesAt(at, "release")
	}
	first := h.tries[slices.IndexFunc(h.tries, func(t leaseTry) bool { return t.call.verb == "release" })].number
	h.answered(first, leaseAnswer{result: "superseded"}, scriptTime(62))
	h.claim(false, scriptTime(66))
	h.goesAt(66, "read")
	h.answered(h.goesAt(71, "claim"), heldAnswer(1), scriptTime(72))
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(72)), leaseOf(leaseB, 2), scriptTime(72.5))
	h.callAt(72.5, "claim")
}

func TestLeaseAPendingRoleWaitsUpToAMinuteFromTheLastWord(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	at := 0.0
	h.answered(h.goesAt(at, "claim"), refusalBy(leasePast), scriptTime(at))
	for _, pause := range []float64{5, 10, 20, 40, 60, 60, 60} {
		h.nextClaimAt(at, at+pause)
		at += pause
		h.answered(h.goesAt(at, "claim"), refusalBy(leasePast), scriptTime(at))
	}
	h.claim(false, scriptTime(at+1))
	h.answered(h.goesAt(at+1, "claim"), refusalBy(leasePast), scriptTime(at+1))
	h.nextClaimAt(at+1, at+6)
}

func TestLeaseAnOldEpochGoesRoundWithPauses(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(2))
	h.answered(h.goesAt(2, "release"), leaseAnswer{result: "unavailable", wait: 10 * time.Minute}, scriptTime(2))
	h.claim(false, scriptTime(3))
	h.answered(h.goesAt(3, "claim"), heldAnswer(1), scriptTime(3))
	h.endsAt(10, "claim_again")
	for i, at := range []float64{10, 15, 25, 45} {
		if i != 0 {
			h.nextClaimAt(at-1, at)
		}
		h.answered(h.goesAt(at, "claim"), heldAnswer(1), scriptTime(at))
	}
	h.nextClaimAt(45, 85)
}

func TestLeaseAReleaseThatHadToWaitDoesNotGoOnceTheRoleIsWanted(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(1))
	h.answered(h.goesAt(1, "release"), leaseAnswer{result: "unavailable", wait: time.Minute}, scriptTime(1.1))
	h.claim(false, scriptTime(2))
	h.answered(h.goesAt(2, "claim"), heldAnswer(1), scriptTime(2.1))
	for _, at := range []float64{2.1, 61.5, 80} {
		if due := h.dueAt(at); due.call.verb != "" || !due.at.IsZero() {
			t.Fatalf("at %v %+v", at, due)
		}
	}
	if want := (leaseStance{step: leaseHold, epoch: 1, link: 1}); h.mail() != want {
		t.Fatalf("the mail is told %+v", h.mail())
	}
}

func TestLeaseANameAfterALossWithoutOneComesOnlyWithTheAnswerToAWish(t *testing.T) {
	for _, asks := range []bool{true, false} {
		h := newHeldLease(t, 1)
		h.endsAt(10, "superseded")
		read := h.goesAt(10, "read")
		if asks {
			h.claim(false, scriptTime(12))
		}
		h.waited(scriptTime(15))
		h.heardLast(heardLost, leaseHolder{})
		if !asks {
			if out := h.answered(read, leaseOf(leaseB, 2), scriptTime(16)); len(out.words) != 0 {
				t.Fatalf("without a wish the host hears %+v", out.words)
			}
			continue
		}
		h.answered(h.goesAt(15, "claim"), refusalBy(leaseB), scriptTime(15.1))
		h.heardLast(heardLost, leaseB)
		if h.isWanted() {
			t.Fatal("the role is still wanted")
		}
	}
}

func TestLeaseNoMailRunsUnderRightsThatAreRefused(t *testing.T) {
	h := newHeldLease(t, 1)
	h.changesRights(scriptTime(1))
	h.connects(scriptTime(1))
	h.answered(h.goesAt(1, "claim"), leaseAnswer{result: "refused", reason: "not_allowed"}, scriptTime(1.1))
	h.answered(h.goesAt(1.1, "release"), leaseAnswer{result: "unavailable", wait: time.Minute}, scriptTime(1.2))
	h.disconnects(scriptTime(2))
	if out := h.connects(scriptTime(2.1)); out.mail == leaseHold {
		t.Fatal("a new connection starts the mail")
	}
}

func TestLeaseNewRightsBringNoLostRoleBack(t *testing.T) {
	h := newHeldLease(t, 1)
	h.beats(scriptTime(90))
	h.answered(h.goesAt(90, "read"), leaseOf(leaseHolder{}, 2), scriptTime(90.1))
	h.heardLast(heardLost, leaseHolder{})
	h.changesRights(scriptTime(100))
	h.connects(scriptTime(100))
	h.answered(h.goesAt(100, "read"), leaseAnswer{result: "not_allowed"}, scriptTime(100.1))
	h.changesRights(scriptTime(110))
	h.connects(scriptTime(110))
	if due := h.dueAt(110); due.call.verb == "claim" {
		t.Fatal("the library claims a role that the host has heard is lost")
	}
}

func TestLeaseNewRightsTellNoLossTwice(t *testing.T) {
	h := newHeldLease(t, 1)
	h.beats(scriptTime(90))
	h.answered(h.goesAt(90, "read"), leaseOf(leaseB, 2), scriptTime(90.1))
	h.changesRights(scriptTime(100))
	h.connects(scriptTime(100))
	h.answered(h.goesAt(100, "read"), leaseAnswer{result: "not_allowed"}, scriptTime(100.1))
	words := h.changesRights(scriptTime(110)).words
	if words = append(words, h.connects(scriptTime(110)).words...); len(words) != 0 {
		t.Fatalf("the host hears %+v", words)
	}
	if out := h.answered(h.goesAt(110, "read"), leaseOf(leaseB, 2), scriptTime(110.1)); len(out.words) != 0 {
		t.Fatalf("the host hears %+v", out.words)
	}
}

func TestLeaseNewRightsTellNoLossFromBeforeTheWord(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), refusalBy(leaseB), scriptTime(0.1))
	h.changesRights(scriptTime(1))
	h.connects(scriptTime(1))
	h.claim(true, scriptTime(2))
	h.answered(h.goesAt(2, "read"), leaseAnswer{result: "not_allowed"}, scriptTime(2.1))
	words := h.changesRights(scriptTime(4)).words
	if words = append(words, h.connects(scriptTime(4)).words...); len(words) != 0 {
		t.Fatalf("the host hears %+v", words)
	}
	if call := h.callAt(4, "claim"); call.mode != native.RoleClaimModeSoft {
		t.Fatalf("%+v goes", call)
	}
}

func TestLeaseAnOutdatedNoLeaseSendsNoClaimByForce(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	first := h.goesAt(0, "read")
	h.claim(true, scriptTime(1))
	second := h.goesAt(5, "read")
	h.answered(first, leaseOf(leaseHolder{}, 1), scriptTime(5.4))
	h.answered(second, leaseAnswer{result: "no_lease"}, scriptTime(5.5))
	h.answered(h.goesAt(5.5, "read"), leaseOf(leaseHolder{}, 1), scriptTime(5.6))
	if call := h.callAt(5.6, "claim"); call.seen != 1 {
		t.Fatalf("the claim by force names epoch %d", call.seen)
	}
}

func TestLeaseARestoredEpochCountsOnlyWhileItIsTheHighest(t *testing.T) {
	h := newHeldLease(t, 1)
	h.endsAt(10, "claim_again")
	h.answered(h.goesAt(10, "claim"), heldAnswer(1), scriptTime(10.1))
	h.answered(h.goesAt(10.1, "release"), leaseAnswer{result: "unavailable", wait: 30 * time.Minute}, scriptTime(10.2))
	h.beats(scriptTime(90))
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(90)), leaseOf(leaseB, 2), scriptTime(90.1))
	if h.isRestoredHeld() {
		t.Fatal("epoch 1 is to be released, though B holds 2")
	}

	h = newHeldLease(t, 1)
	h.endsAt(10, "claim_again")
	second := h.goesAt(10, "claim")
	h.answered(h.goesAt(15, "claim"), heldAnswer(1), scriptTime(15.1))
	h.goesAt(15.1, "release")
	h.answered(second, heldAnswer(2), scriptTime(16.1))
	h.endsAt(50, "claim_again")
	if due := h.dueAt(50); due.call.verb == "release" {
		t.Fatalf("%+v goes after epoch 2", due.call)
	}
}

func TestLeaseAnUnsentClaimIsNotTheLast(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(1))
	earlier := h.goesAt(1, "claim")
	h.answered(h.goesAt(6, "claim"), heldAnswer(1), scriptTime(6.1))
	h.claim(false, scriptTime(6.2))
	h.unsent(h.callAt(6.2, "claim"), 0, scriptTime(6.2))
	if out := h.answered(earlier, refusalBy(leaseB), scriptTime(6.5)); len(out.words) != 0 {
		t.Fatalf("the refusal of an earlier claim tells the host %+v", out.words)
	}
	h.knows(leaseUnknown, 1)
}

func TestLeaseTheClaimGoesOnceTheRightsAreBack(t *testing.T) {
	h := newHeldLease(t, 1)
	h.changesRights(scriptTime(88))
	h.connects(scriptTime(88))
	h.goesAt(88, "claim")
	h.endsAt(88.05, "claim_again")
	h.answered(h.goesAt(93, "claim"), leaseAnswer{result: "refused", reason: "not_allowed"}, scriptTime(93.1))
	h.answered(h.goesAt(93.1, "read"), leaseAnswer{result: "not_allowed"}, scriptTime(93.2))
	h.changesRights(scriptTime(177))
	h.connects(scriptTime(177))
	h.callAt(177, "claim")
}

func TestLeaseALookAtARestoredEpochHurriesNoOpenClaim(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(2))
	h.answered(h.goesAt(2, "release"), leaseAnswer{result: "unavailable", wait: 2 * time.Minute}, scriptTime(2.1))
	h.claim(false, scriptTime(3))
	h.endsAt(3, "claim_again")
	for _, at := range []float64{3, 8, 18, 38} {
		h.goesAt(at, "claim")
	}
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(39)), leaseOf(leaseMine, 1), scriptTime(39.1))
	h.nextClaimAt(39.1, 62)
}

func TestLeaseK13TheRefusalBesideARelease(t *testing.T) {
	for _, isClaimLater := range []bool{false, true} {
		h := newLeaseHand(t)
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(1)), leaseOf(leaseB, 7), scriptTime(1.5))
		slow := h.sent(leaseCall{verb: "read"}, 0, scriptTime(90))
		h.claim(false, scriptTime(95))
		var claim, read uint64
		if isClaimLater {
			read = h.sent(leaseCall{verb: "read"}, 0, scriptTime(95))
			claim = h.goesAt(95, "claim")
		} else {
			claim = h.goesAt(95, "claim")
			read = h.sent(leaseCall{verb: "read"}, 0, scriptTime(95.5))
		}
		h.answered(read, leaseOf(leaseHolder{}, 7), scriptTime(96))
		h.answered(slow, leaseOf(leaseB, 7), scriptTime(96.5))
		h.knows(leaseNobody, 7)
		h.answered(claim, refusalBy(leaseB), scriptTime(97))
		if isClaimLater {
			h.heardLast(heardLost, leaseB)
			continue
		}
		h.answered(h.goesAt(97, "claim"), heldAnswer(8), scriptTime(97.5))
		h.heardLast(heardHeld, leaseHolder{})
	}
}

func TestLeaseAReadFromBeforeTheReleaseWasKnownNamesNobody(t *testing.T) {
	read := leaseCall{verb: "read"}
	for name, run := range map[string]struct {
		answers func(h *leaseHand, first uint64)
		who     leaseWho
	}{
		"it went out beside the one that says released": {func(h *leaseHand, first uint64) {
			second := h.sent(read, 0, scriptTime(95))
			h.answered(first, leaseOf(leaseHolder{}, 7), scriptTime(96))
			h.answered(second, leaseOf(leaseB, 7), scriptTime(97))
		}, leaseNobody},
		"the older one says released, and a holder was known": {func(h *leaseHand, first uint64) {
			h.answered(h.sent(read, 0, scriptTime(95)), leaseOf(leaseB, 7), scriptTime(95.5))
			third := h.sent(read, 0, scriptTime(96))
			h.answered(first, leaseOf(leaseHolder{}, 7), scriptTime(97))
			h.answered(third, leaseOf(leaseB, 7), scriptTime(98))
		}, leaseNobody},
		"no_lease was known before": {func(h *leaseHand, first uint64) {
			h.answered(first, leaseAnswer{result: "no_lease"}, scriptTime(91))
			second := h.sent(read, 0, scriptTime(95))
			third := h.sent(read, 0, scriptTime(96))
			h.answered(second, leaseOf(leaseHolder{}, 7), scriptTime(97))
			h.answered(third, leaseOf(leaseB, 7), scriptTime(98))
		}, leaseNobody},
		"a lower epoch": {func(h *leaseHand, first uint64) {
			second := h.sent(read, 0, scriptTime(95))
			h.answered(first, leaseOf(leaseHolder{}, 5), scriptTime(96))
			h.answered(second, leaseOf(leaseB, 5), scriptTime(97))
		}, leaseNobody},
		"it went out after that": {func(h *leaseHand, first uint64) {
			h.answered(first, leaseOf(leaseHolder{}, 7), scriptTime(96))
			h.answered(h.sent(read, 0, scriptTime(97)), leaseOf(leaseB, 7), scriptTime(98))
		}, leaseOther},
		"only no_lease was known": {func(h *leaseHand, first uint64) {
			second := h.sent(read, 0, scriptTime(95))
			h.answered(first, leaseAnswer{result: "no_lease"}, scriptTime(96))
			h.answered(second, leaseOf(leaseB, 7), scriptTime(97))
		}, leaseOther},
	} {
		h := newLeaseHand(t)
		h.answered(h.sent(read, 0, scriptTime(1)), leaseOf(leaseB, 7), scriptTime(1.5))
		run.answers(h, h.sent(read, 0, scriptTime(90)))
		if h.known.who != run.who {
			t.Errorf("%s: the library knows %+v", name, h.known)
		}
	}
}

func TestLeaseReleasedSaysNothingOfAHolderUnderAnotherEpoch(t *testing.T) {
	h := newLeaseHand(t)
	first := h.sent(leaseCall{verb: "read"}, 0, scriptTime(1))
	second := h.sent(leaseCall{verb: "read"}, 0, scriptTime(2))
	h.answered(first, leaseOf(leasePast, 2), scriptTime(3))
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(4)), leaseOf(leaseB, 1), scriptTime(5))
	h.answered(second, leaseOf(leaseHolder{}, 2), scriptTime(6))
	h.knows(leaseOther, 2)
}

func TestLeaseReleasedSaysNothingOfAHolderThatARefusalNamesOnceMore(t *testing.T) {
	for who, holder := range map[leaseWho]leaseHolder{leaseOther: leaseB, leaseTwin: leasePast} {
		h := newLeaseHand(t)
		first := h.sent(leaseCall{verb: "read"}, 0, scriptTime(1))
		second := h.sent(leaseCall{verb: "read"}, 0, scriptTime(2))
		h.answered(first, leaseOf(holder, 1), scriptTime(3))
		h.claim(false, scriptTime(4))
		claim := h.sent(leaseCall{verb: "claim", mode: "soft", word: 1}, 0, scriptTime(4))
		h.answered(claim, refusalBy(holder), scriptTime(5))
		h.answered(second, leaseOf(leaseHolder{}, 1), scriptTime(6))
		h.knows(who, 1)
	}
}

func TestLeaseRule10TheClaimsOfARoleThatIsLostEachTime(t *testing.T) {
	h := newHeldLease(t, 1)
	h.endsAt(1, "claim_again")
	for i, at := range []float64{1, 6, 16, 36, 76, 136, 196} {
		if i != 0 {
			h.nextClaimAt(at-1, at)
		}
		h.answered(h.goesAt(at, "claim"), heldAnswer(uint64(i+2)), scriptTime(at))
		h.endsAt(at, "claim_again")
	}
	h.endsLaterAt(196, 300)
}

func (h *leaseHand) endsLaterAt(from, at float64) {
	h.t.Helper()
	h.answered(h.goesAt(from+60, "claim"), heldAnswer(99), scriptTime(from+60))
	h.endsAt(at+60, "claim_again")
	h.callAt(at+60, "claim")
}

func TestLeaseRule10AClaimIsAsOldAsItsTryAfterANamedWait(t *testing.T) {
	h := newHeldLease(t, 1)
	h.endsAt(10, "claim_again")
	h.answered(h.goesAt(10, "claim"), refusalBy(leaseMine), scriptTime(10.1))
	h.answered(h.goesAt(15.1, "claim"), leaseAnswer{result: "unavailable", wait: 2 * time.Minute}, scriptTime(15.2))
	h.answered(h.goesAt(135.5, "claim"), heldAnswer(2), scriptTime(135.75))
	h.endsAt(136, "claim_again")
	h.nextClaimAt(136, 146)
}

func TestLeaseAPauseOfAMinuteDoesNotEndTheCount(t *testing.T) {
	h := newHeldLease(t, 1)
	h.endsAt(10, "claim_again")
	epoch := uint64(2)
	for _, at := range []float64{10, 15.5, 26, 46.5, 87, 147.5} {
		h.answered(h.goesAt(at, "claim"), heldAnswer(epoch), scriptTime(at+0.25))
		h.endsAt(at+0.5, "claim_again")
		epoch++
	}
	h.nextClaimAt(148, 208)
}

func TestLeaseBesideAHoldTheOwnNameAsksForNoClaim(t *testing.T) {
	h := newHeldLease(t, 1)
	h.disconnects(scriptTime(10))
	h.connects(scriptTime(11))
	h.answered(h.goesAt(11, "claim"), refusalBy(leaseMine), scriptTime(11.1))
	for _, at := range []float64{11.1, 20, 75} {
		if due := h.dueAt(at); due.call.verb != "" || !due.at.IsZero() {
			t.Fatalf("at %v without a wish %+v", at, due)
		}
	}
	h.connects(scriptTime(80))
	h.callAt(80, "claim")
}

func TestLeaseBesideAHoldTheHostsClaimGoesAgainAfterTheOwnName(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(10))
	h.answered(h.goesAt(10, "claim"), refusalBy(leaseMine), scriptTime(10.1))
	for _, at := range []float64{10.1, 15.2, 25.3, 45.4} {
		h.answered(h.goesAt(at, "claim"), refusalBy(leaseMine), scriptTime(at+0.1))
		if due := h.dueAt(at + 0.1); due.call.verb != "" || !h.isWishOpen() || h.epoch() != 1 {
			t.Fatalf("after the refusal of %v %+v", at, due)
		}
	}
	h.nextClaimAt(45.5, 85.5)
}

func TestLeaseTheOwnNameAndClaimAgainHaveOneCount(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), refusalBy(leaseMine), scriptTime(0.1))
	h.answered(h.goesAt(0.1, "claim"), heldAnswer(1), scriptTime(0.2))
	h.endsAt(0.3, "claim_again")
	h.nextClaimAt(0.3, 5.3)
}

func TestLeaseARefusalOfTheKnownHolderHasNoRightOfWay(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), refusalBy(leaseB), scriptTime(0.1))
	h.claim(false, scriptTime(1))
	claim := h.goesAt(1, "claim")
	read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(2))
	h.answered(claim, refusalBy(leaseB), scriptTime(3))
	h.answered(read, leaseAnswer{result: "no_lease"}, scriptTime(3.1))
	h.knows(leaseNobody, 0)
}

func TestLeaseDoneSpeaksOnlyOfItsOwnEpoch(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(1))
	claim := h.goesAt(1, "claim")
	h.letsGo(false, scriptTime(2))
	release := h.goesAt(6, "release")
	h.answered(claim, refusalBy(leaseB), scriptTime(6.1))
	h.answered(release, leaseAnswer{result: "done"}, scriptTime(6.2))
	h.knows(leaseOther, 1)

	h = newHeldLease(t, 1)
	h.letsGo(false, scriptTime(2))
	release = h.goesAt(2, "release")
	h.endsAt(2.1, "superseded")
	h.answered(release, leaseAnswer{result: "done"}, scriptTime(2.2))
	h.knows(leaseUnknown, 1)
}

func TestLeaseTheSameHolderHandedBackIsNoOther(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), refusalBy(leaseB), scriptTime(0.1))
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(1)), leaseOf(leaseB, 4), scriptTime(1.1))
	h.beats(scriptTime(90))
	news := h.news
	back := leaseOf(leaseB, 4)
	back.handedBack = true
	if out := h.answered(h.goesAt(90, "read"), back, scriptTime(90.1)); len(out.words) != 0 || h.news != news {
		t.Fatalf("the host hears %+v, news at %+v", out.words, h.news)
	}
}

func TestLeaseSupersededAndTheOwnLeaseAsHandedBackIsALoss(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(true, scriptTime(2))
	h.answered(h.goesAt(2, "release"), leaseAnswer{result: "done"}, scriptTime(2.1))
	h.claim(false, scriptTime(3))
	h.answered(h.goesAt(3, "claim"), heldAnswer(2), scriptTime(3.1))
	h.mailEnds(leaseMailEnd{epoch: 2, rights: h.changes, result: "superseded"}, scriptTime(4))
	back := leaseOf(leaseMine, 1)
	back.handedBack = true
	h.answered(h.goesAt(4, "read"), back, scriptTime(4.1))
	h.heardLast(heardLost, leaseHolder{})
	if due := h.dueAt(10); due.call.verb == "claim" {
		t.Fatalf("%+v goes after the loss", due)
	}
}

func TestLeaseANoLeaseFromBeforeANewHoldEndsNothing(t *testing.T) {
	h := newHeldLease(t, 1)
	h.beats(scriptTime(90))
	read := h.goesAt(90, "read")
	h.claim(false, scriptTime(91))
	h.answered(h.goesAt(95, "claim"), heldAnswer(9), scriptTime(95.1))
	h.answered(read, leaseAnswer{result: "no_lease"}, scriptTime(95.2))
	h.knows(leaseOurs, 9)
}

func TestLeaseABusyPlaceAsksOnceMoreBeforeForce(t *testing.T) {
	h := newHeldLease(t, 1)
	h.changesRights(scriptTime(10))
	h.connects(scriptTime(10))
	h.goesAt(10, "claim")
	h.claim(true, scriptTime(10.2))
	h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "superseded"}, scriptTime(10.3))
	h.answered(h.goesAt(10.3, "read"), leaseAnswer{result: "no_lease"}, scriptTime(10.4))
	h.callAt(15, "read")
}

func TestLeaseAfterASupersededReleaseTheClaimGoesOnAndCounts(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(2))
	h.goesAt(2, "claim")
	h.goesAt(7, "claim")
	h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "superseded"}, scriptTime(8))
	h.answered(h.goesAt(8, "read"), leaseOf(leaseMine, 1), scriptTime(8.1))
	h.answered(h.goesAt(8.1, "release"), leaseAnswer{result: "superseded"}, scriptTime(8.2))
	h.goesAt(8.2, "claim")
	h.answered(h.latest("claim").number, heldAnswer(2), scriptTime(8.3))
	h.endsAt(8.4, "claim_again")
	h.nextClaimAt(8.4, 13.4)
}

func TestLeaseRule13AClaimByForceStandsStillWhileItWaits(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(2))
	h.answered(h.goesAt(2, "release"), leaseAnswer{result: "done"}, scriptTime(2.1))
	h.claim(true, scriptTime(5))
	h.answered(h.goesAt(5, "read"), leaseOf(leaseHolder{}, 1), scriptTime(5.1))
	h.answered(h.goesAt(5.1, "claim"), leaseAnswer{result: "unavailable", wait: 30 * time.Minute}, scriptTime(5.2))
	h.beats(scriptTime(90))
	h.answered(h.goesAt(90, "read"), leaseOf(leaseB, 2), scriptTime(90.1))
	if verb, since, isNamed := h.stillSince(scriptTime(130), leaseMail{}); verb != "claim" || !since.Equal(scriptTime(5.2)) || !isNamed {
		t.Fatalf("%q since %v, named %t", verb, since.Sub(leaseStart), isNamed)
	}
}

func TestLeaseAnEarlierRefusalLeavesALaterClaimItsAnswer(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(10))
	h.answered(h.goesAt(10, "read"), leaseAnswer{result: "no_lease"}, scriptTime(10.1))
	first := h.goesAt(10.1, "claim")
	h.answered(h.goesAt(15.1, "read"), leaseAnswer{result: "no_lease"}, scriptTime(15.2))
	claim := h.goesAt(15.2, "claim")
	h.answered(first, refusalBy(leaseB), scriptTime(16))
	h.heardLast(heardNothing, leaseHolder{})
	h.answered(claim, heldAnswer(2), scriptTime(16.1))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseNoClaimGoesWhileTheLibraryStillAsksWhoHasTheRole(t *testing.T) {
	h := newHeldLease(t, 1)
	h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "superseded"}, scriptTime(10))
	read := h.goesAt(10, "read")
	h.claim(false, scriptTime(10.1))
	claim := h.sent(leaseCall{verb: "claim", mode: "soft", word: 2}, 0, scriptTime(10.2))
	h.answered(claim, heldAnswer(1), scriptTime(10.3))
	h.answered(read, leaseOf(leaseMine, 1), scriptTime(10.4))
	h.answered(h.goesAt(10.4, "release"), leaseAnswer{result: "superseded"}, scriptTime(10.5))
	if due := h.dueAt(10.5); due.call.verb != "" || !due.at.Equal(scriptTime(15)) {
		t.Fatalf("before the 5 seconds are over %+v", due)
	}
	h.waited(scriptTime(15))
	h.heardLast(heardLost, leaseHolder{})
	h.callAt(15, "claim")
}

func TestLeaseABrokenConnectionAsksOnceMoreBeforeForce(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(10))
	h.answered(h.goesAt(10, "read"), leaseAnswer{result: "no_lease"}, scriptTime(10.1))
	h.disconnects(scriptTime(10.1))
	h.connects(scriptTime(10.2))
	h.callAt(10.2, "read")
}

func TestLeaseANewQuestionStartsItsPausesAnew(t *testing.T) {
	for name, run := range map[string]func(*leaseHand){
		"a word of the host": func(h *leaseHand) { h.claim(true, scriptTime(16)) },
		"an epoch that is over": func(h *leaseHand) {
			h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "superseded"}, scriptTime(16))
		},
	} {
		h := newHeldLease(t, 1)
		h.claim(true, scriptTime(10))
		h.goesAt(10, "read")
		h.goesAt(15, "read")
		run(h)
		h.goesAt(16, "read")
		if due := h.dueAt(16); due.call.verb != "" || !due.at.Equal(scriptTime(21)) {
			t.Errorf("after %s the next read is due at %v (%q)", name, due.at.Sub(leaseStart), due.call.verb)
		}
	}
}

func TestLeaseThePlaceOfACallCountsFromItsFirstTry(t *testing.T) {
	h := newHeldLease(t, 1)
	h.beats(scriptTime(90))
	h.goesAt(90, "read")
	h.goesAt(95, "read")
	h.claim(false, scriptTime(96))
	h.callAt(96, "claim")
}

func TestLeaseEachEpochsReleaseHasItsOwnPauses(t *testing.T) {
	h := newHeldLease(t, 1)
	h.beats(scriptTime(90))
	read := h.goesAt(90, "read")
	h.letsGo(false, scriptTime(95))
	h.goesAt(95, "release")
	h.goesAt(100, "release")
	h.answered(read, leaseOf(leaseMine, 2), scriptTime(101))
	h.goesAt(105, "release")
	if due := h.dueAt(105); due.call.verb != "" || !due.at.Equal(scriptTime(110)) {
		t.Fatalf("the release of epoch 2 goes again at %v (%q)", due.at.Sub(leaseStart), due.call.verb)
	}
}

func TestLeaseAPendingClaimOnANewConnectionHasItsPauseToo(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), refusalBy(leasePast), scriptTime(0.1))
	h.disconnects(scriptTime(1))
	h.connects(scriptTime(2))
	read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(2))
	claim := h.sent(leaseCall{verb: "claim", mode: "soft"}, 0, scriptTime(2))
	h.answered(read, leaseOf(leaseHolder{}, 1), scriptTime(2.1))
	h.answered(claim, refusalBy(leasePast), scriptTime(2.2))
	if due := h.dueAt(2.2); due.call.verb != "" || !due.at.Equal(scriptTime(7.2)) {
		t.Fatalf("the next claim is due at %v (%q)", due.at.Sub(leaseStart), due.call.verb)
	}
}

func TestLeaseANamedWaitBesideNobodyAsksOnceMoreBeforeForce(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	old := h.goesAt(0, "claim")
	h.claim(true, scriptTime(4))
	read := h.goesAt(5, "read")
	h.answered(read, leaseAnswer{result: "no_lease"}, scriptTime(5.1))
	h.answered(old, leaseAnswer{result: "unavailable", wait: 2 * time.Minute}, scriptTime(5.1))
	if due := h.dueAt(5.1); due.call.verb != "" || !due.at.Equal(scriptTime(125.1)) {
		t.Fatalf("beside the named wait %+v", due)
	}
	h.callAt(125.1, "read")
}

func TestLeaseNewsShortensNoPauseOfAReadWithoutAnAnswer(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(5))
	claim := h.goesAt(5, "claim")
	h.claim(true, scriptTime(9.9))
	h.goesAt(10, "read")
	h.answered(claim, refusalBy(leaseB), scriptTime(12))
	h.heardLast(heardLost, leaseB)
	for _, at := range []float64{15, 25, 45} {
		if due := h.dueAt(at - 0.1); due.call.verb != "" || !due.at.Equal(scriptTime(at)) {
			t.Fatalf("the read goes again at %v (%q), not at %v", due.at.Sub(leaseStart), due.call.verb, at)
		}
		h.goesAt(at, "read")
	}
}

func TestLeaseK3TheDoneOfAnEpochThatWasOverIsNoNews(t *testing.T) {
	h := newHeldLease(t, 1)
	h.beats(scriptTime(90))
	h.answered(h.goesAt(90, "read"), leaseOf(leaseB, 5), scriptTime(90.1))
	h.claim(true, scriptTime(100))
	h.answered(h.goesAt(100, "read"), leaseOf(leaseMine, 1), scriptTime(100.1))
	h.answered(h.goesAt(100.1, "release"), leaseAnswer{result: "done"}, scriptTime(100.2))
	if due := h.dueAt(100.2); due.call.verb != "" || !due.at.Equal(scriptTime(105)) {
		t.Fatalf("behind the done %+v", due)
	}
	h.answered(h.goesAt(105, "read"), leaseAnswer{result: "no_lease"}, scriptTime(105.1))
	h.answered(h.goesAt(105.1, "claim"), heldAnswer(6), scriptTime(105.2))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseNewsStartsTheLooksPausesAnew(t *testing.T) {
	h := newHeldLease(t, 1)
	h.endsAt(10, "claim_again")
	claim := h.goesAt(10, "claim")
	h.claim(true, scriptTime(11))
	h.answered(h.goesAt(15, "read"), leaseOf(leaseMine, 1), scriptTime(15.1))
	h.answered(h.goesAt(15.1, "release"), leaseAnswer{result: "unavailable", wait: time.Hour}, scriptTime(15.2))
	h.answered(claim, refusalBy(leaseB), scriptTime(16))
	h.answered(h.goesAt(16, "read"), leaseOf(leaseMine, 1), scriptTime(16.1))
	if due := h.dueAt(16.1); due.call.verb != "" || !due.at.Equal(scriptTime(21)) {
		t.Fatalf("after the news %+v", due)
	}
}

func TestLeaseRule10ThePauseRunsFromTheDoubt(t *testing.T) {
	for name, ends := range map[string]func(h *leaseHand){
		"claim_again": func(h *leaseHand) { h.endsAt(14, "claim_again") },
		"nobody": func(h *leaseHand) {
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(13.5)), leaseOf(leaseHolder{}, 3), scriptTime(14))
		},
	} {
		h := newHeldLease(t, 2)
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(10)), leaseOf(leaseMine, 1), scriptTime(10))
		h.answered(h.goesAt(10, "claim"), heldAnswer(3), scriptTime(10.5))
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(11)), leaseOf(leaseMine, 1), scriptTime(11))
		h.nextClaimAt(11, 16)
		if ends(h); h.epoch() != 0 {
			t.Fatalf("%s: the hold stands under %d", name, h.epoch())
		}
		h.nextClaimAt(14, 16)
	}
}

func TestLeaseK2NobodyBetweenTwoRefusalsEndsNoWait(t *testing.T) {
	for _, isHeld := range []bool{false, true} {
		h := newHeldLease(t, 2)
		h.endsAt(10, "superseded")
		h.answered(h.goesAt(10, "read"), leaseOf(leasePast, 9), scriptTime(10))
		for _, at := range []float64{15, 25, 45, 85} {
			h.answered(h.goesAt(at, "claim"), refusalBy(leasePast), scriptTime(at))
		}
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(85.5)), leaseOf(leaseHolder{}, 9), scriptTime(85.5))
		h.nextClaimAt(86, 145)
		if isHeld {
			h.answered(h.goesAt(145, "claim"), heldAnswer(10), scriptTime(145))
			h.endsAt(146, "superseded")
			h.answered(h.goesAt(146, "read"), leaseOf(leasePast, 11), scriptTime(146))
			h.nextClaimAt(146, 206)
			continue
		}
		h.answered(h.goesAt(145, "claim"), refusalBy(leasePast), scriptTime(145))
		h.nextClaimAt(145, 205)
	}
}

func TestLeaseALowerEpochThatWasAskedBeforeSaysNothing(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(90))
	claim := h.goesAt(90, "claim")
	h.goesAt(95, "claim")
	h.beats(scriptTime(96))
	read := h.goesAt(96, "read")
	h.answered(claim, heldAnswer(5), scriptTime(97))
	h.mailEnds(leaseMailEnd{epoch: 5, rights: h.changes, result: "superseded"}, scriptTime(98))
	h.answered(read, leaseOf(leaseB, 1), scriptTime(98.1))
	h.knows(leaseUnknown, 5)
}

func TestLeaseAnAnswerAfterTheFiveSecondsSavesNoWish(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(5))
	first := h.goesAt(5, "claim")
	h.goesAt(10, "claim")
	h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "superseded"}, scriptTime(16))
	read := h.goesAt(16, "read")
	h.answered(first, heldAnswer(1), scriptTime(17))
	h.answered(read, leaseOf(leaseHolder{}, 2), scriptTime(22))
	h.heardLast(heardLost, leaseHolder{})
	if due := h.dueAt(22); due.call.verb == "claim" {
		t.Fatalf("%+v goes for a wish that is over", due)
	}
}

func TestLeaseAnOvertakenHeldWaitsForTheLookThatWasToldToWait(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(5))
	first := h.goesAt(5, "claim")
	h.goesAt(10, "claim")
	h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "superseded"}, scriptTime(16))
	h.answered(h.goesAt(16, "read"), leaseAnswer{result: "unavailable", wait: time.Minute}, scriptTime(16.1))
	h.answered(first, heldAnswer(1), scriptTime(17))
	if due := h.dueAt(20); due.call.verb != "" || !due.at.Equal(scriptTime(21)) {
		t.Fatalf("before the 5 seconds are over %+v", due)
	}
	h.waited(scriptTime(21))
	h.heardLast(heardLost, leaseHolder{})
	if h.isWishOpen() {
		t.Fatal("the wish is still open")
	}
}

func TestLeaseARefusalCountsBehindALowerEpoch(t *testing.T) {
	h := newHeldLease(t, 1)
	h.beats(scriptTime(90))
	h.answered(h.goesAt(90, "read"), leaseOf(leaseB, 5), scriptTime(90.1))
	h.claim(false, scriptTime(100))
	claim := h.goesAt(100, "claim")
	read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(100))
	h.answered(read, leaseOf(leaseHolder{}, 1), scriptTime(100.1))
	h.knows(leaseNobody, 5)
	c := leaseHolder{session: "C", process: "c"}
	h.answered(claim, refusalBy(c), scriptTime(100.2))
	h.heardLast(heardLost, c)
	if h.isWishOpen() {
		t.Fatal("the wish is still open")
	}
}

func TestLeaseARefusalCountsAgainstALowerEpochThatWasAskedBefore(t *testing.T) {
	h := newHeldLease(t, 1)
	h.beats(scriptTime(90))
	h.answered(h.goesAt(90, "read"), leaseOf(leaseB, 5), scriptTime(90.1))
	h.claim(false, scriptTime(100))
	claim := h.goesAt(100, "claim")
	read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(100))
	c := leaseHolder{session: "C", process: "c"}
	h.answered(claim, refusalBy(c), scriptTime(100.1))
	h.answered(read, leaseOf(leaseHolder{}, 1), scriptTime(100.2))
	h.knows(leaseOther, 5)
}

func TestLeaseARefusalInTheNameThatTheLookFoundKeepsTheForce(t *testing.T) {
	h := newHeldLease(t, 1)
	h.changesRights(scriptTime(10))
	h.connects(scriptTime(10.1))
	renewal := h.goesAt(10.1, "claim")
	h.claim(true, scriptTime(10.2))
	h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "superseded"}, scriptTime(10.3))
	h.answered(h.goesAt(10.3, "read"), leaseOf(leaseB, 2), scriptTime(10.4))
	h.answered(renewal, refusalBy(leaseB), scriptTime(10.5))
	h.callAt(10.5, "claim")
}

func TestLeaseARenewalThatIsAnsweredGoesNoMore(t *testing.T) {
	h := newHeldLease(t, 1)
	h.disconnects(scriptTime(10))
	h.connects(scriptTime(20))
	first := h.goesAt(20, "claim")
	h.goesAt(25, "claim")
	h.answered(first, heldAnswer(1), scriptTime(26))
	if due := h.dueAt(60); due.call.verb != "" {
		t.Fatalf("a %s goes for a renewal that is answered", due.call.verb)
	}
}

func TestLeaseAReleaseThatIsToldToClaimAgainIsNoLoss(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(10))
	release := h.goesAt(10, "release")
	h.claim(false, scriptTime(13))
	h.answered(release, leaseAnswer{result: "claim_again"}, scriptTime(14))
	h.callAt(14, "claim")
}

func TestLeaseALowerEpochFromBeforeTheHoldAsksForNoClaim(t *testing.T) {
	h := newHeldLease(t, 1)
	h.beats(scriptTime(90))
	read := h.goesAt(90, "read")
	h.claim(false, scriptTime(91))
	h.answered(h.goesAt(95, "claim"), heldAnswer(5), scriptTime(95.1))
	h.answered(read, leaseOf(leaseHolder{}, 1), scriptTime(95.2))
	if due := h.dueAt(95.2); due.call.verb != "" {
		t.Fatalf("a %s goes for an answer from before the hold", due.call.verb)
	}
}

func TestLeaseAClaimThatWaitedCountsBehindClaimAgain(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(1))
	h.answered(h.goesAt(1, "claim"), leaseAnswer{result: "unavailable", wait: time.Second}, scriptTime(1.1))
	h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "claim_again"}, scriptTime(2))
	h.answered(h.goesAt(2.2, "claim"), refusalBy(leaseMine), scriptTime(2.3))
	if due := h.dueAt(2.3); due.call.verb != "" || !due.at.Equal(scriptTime(7.3)) {
		t.Fatalf("after the refusal %+v", due)
	}
}

func TestLeaseALookBesideAnOpenReleaseKeepsTheForce(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(10))
	release := h.goesAt(10, "release")
	h.claim(true, scriptTime(11))
	h.beats(scriptTime(90))
	h.goesAt(90, "release")
	h.answered(h.goesAt(90, "read"), leaseOf(leaseMine, 1), scriptTime(90.1))
	h.answered(release, leaseAnswer{result: "done"}, scriptTime(91))
	h.answered(h.goesAt(91, "read"), leaseOf(leaseHolder{}, 1), scriptTime(91.1))
	if call := h.callAt(91.1, "claim"); call.mode != native.RoleClaimModeHard {
		t.Fatalf("%+v goes for a claim by force", call)
	}
}

func TestLeaseTheSoftClaimBehindTheForceIsACallOfItsOwn(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(10))
	h.answered(h.goesAt(10, "read"), leaseAnswer{result: "no_lease"}, scriptTime(10.1))
	h.goesAt(10.1, "claim")
	h.answered(h.goesAt(15.1, "read"), leaseAnswer{result: "no_lease"}, scriptTime(15.2))
	h.goesAt(15.2, "claim")
	if due := h.dueAt(16); due.call.verb != "" || !due.at.Equal(scriptTime(20.2)) {
		t.Fatalf("beside the soft claim %+v", due)
	}
	h.callAt(20.2, "claim")
}

func TestLeaseADoubtWaitsForTheReadThatHasNoAnswer(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(10))
	first := h.goesAt(10, "claim")
	h.answered(h.goesAt(15, "claim"), refusalBy(leaseB), scriptTime(15.1))
	h.claim(true, scriptTime(20))
	h.goesAt(20, "read")
	h.goesAt(25, "read")
	h.answered(first, heldAnswer(2), scriptTime(31))
	if due := h.dueAt(31); due.call.verb != "" || !due.at.Equal(scriptTime(35)) {
		t.Fatalf("beside the open read %+v", due)
	}
}

func TestLeaseALookEndsTheWishBehindTheForce(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(10))
	h.answered(h.goesAt(10, "read"), leaseAnswer{result: "no_lease"}, scriptTime(10.1))
	h.goesAt(10.1, "claim")
	h.answered(h.goesAt(15.1, "read"), leaseAnswer{result: "no_lease"}, scriptTime(15.2))
	h.goesAt(15.2, "claim")
	h.beats(scriptTime(20.3))
	claim := h.goesAt(20.3, "claim")
	h.answered(h.goesAt(20.3, "read"), leaseOf(leaseB, 1), scriptTime(20.35))
	h.heardLast(heardLost, leaseB)
	h.answered(claim, heldAnswer(2), scriptTime(20.4))
	h.heardLast(heardLost, leaseB)
	h.callAt(20.4, "release")
}

func TestLeaseNoLeaseEndsTheReleaseOfAnOldEpochAndTheForceGoes(t *testing.T) {
	h := newHeldLease(t, 1)
	h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "claim_again"}, scriptTime(10))
	h.answered(h.goesAt(10, "claim"), heldAnswer(1), scriptTime(10.1))
	h.goesAt(10.1, "release")
	h.claim(true, scriptTime(12))
	read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(15.2))
	h.answered(read, leaseAnswer{result: "no_lease"}, scriptTime(15.3))
	if call := h.callAt(15.3, "claim"); call.mode != native.RoleClaimModeHard || call.seen != 0 {
		t.Fatalf("%+v goes", call)
	}
}

func TestLeaseTheForceGoesOnTheNewestReadBesideAnOlderOne(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(true, scriptTime(1))
	h.goesAt(1, "read")
	h.endsAt(1.1, "superseded")
	h.answered(h.goesAt(1.1, "read"), leaseAnswer{result: "no_lease"}, scriptTime(1.5))
	if call := h.callAt(1.5, "claim"); call.mode != native.RoleClaimModeHard || call.seen != 0 {
		t.Fatalf("%+v goes", call)
	}
}

func TestLeaseTheClaimForAHoldThatAReadShowsHasItsOwnPlace(t *testing.T) {
	h := newHeldLease(t, 1)
	h.endsAt(1, "claim_again")
	h.goesAt(1, "claim")
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(8)), leaseOf(leaseMine, 2), scriptTime(9))
	h.goesAt(9, "claim")
	h.claim(false, scriptTime(9.5))
	h.nextClaimAt(9.5, 14)
}

func TestLeaseAnOlderQuestionsLookLendsTheForceNoPause(t *testing.T) {
	h := newHeldLease(t, 1)
	h.endsAt(10, "superseded")
	h.answered(h.goesAt(10, "read"), leaseOf(leaseMine, 1), scriptTime(11))
	h.goesAt(11, "release")
	h.claim(true, scriptTime(12))
	release := h.goesAt(16, "release")
	read := h.goesAt(16, "read")
	h.asked = []leaseAsked{{went: 3}, {went: 4}, {went: 5}, h.asked[len(h.asked)-1]}
	h.answered(read, leaseOf(leaseMine, 1), scriptTime(17))
	h.answered(release, leaseAnswer{result: "claim_again"}, scriptTime(18))
	if due := h.dueAt(18); due.call.verb != "" || !due.at.Equal(scriptTime(21)) {
		t.Fatalf("the look for the word goes %+v", due)
	}
}

func TestLeaseTheLookForTwoQuestionsHasOneCount(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(1))
	h.goesAt(1, "claim")
	h.letsGo(false, scriptTime(2))
	for _, at := range []float64{6, 11, 21, 41} {
		h.goesAt(at, "read")
	}
	if due := h.dueAt(41); !due.at.Equal(scriptTime(65)) {
		t.Fatalf("the fifth look goes %+v", due)
	}
}

func (h *leaseHand) claimsFrom(seconds float64, n int, answers map[string]leaseAnswer, held func(seconds float64)) (went []float64) {
	epoch := uint64(1000)
	for calls := 0; len(went) < n; {
		if calls++; calls > 400 {
			h.t.Fatalf("the calls go round; claims at %v", went)
		}
		due := h.next(scriptTime(seconds), leaseMail{})
		if due.call.verb == "" {
			seconds = due.at.Sub(leaseStart).Seconds()
			h.waited(scriptTime(seconds))
			continue
		}
		number, answer := h.sent(due.call, 0, scriptTime(seconds)), answers[due.call.verb]
		if due.call.verb == "claim" {
			epoch++
			went, answer = append(went, seconds), heldAnswer(epoch)
		}
		h.answered(number, answer, scriptTime(seconds))
		if due.call.verb == "claim" && held != nil {
			held(seconds)
		}
	}
	return went
}

func TestLeaseK10AHoldInDoubtIsClaimedWithTheSamePauses(t *testing.T) {
	for name, says := range map[string]leaseAnswer{"this process": leaseOf(leaseMine, 1), "nobody": leaseOf(leaseHolder{}, 1)} {
		h := newHeldLease(t, 2)
		h.claim(true, scriptTime(10))
		went := h.claimsFrom(10, 7, map[string]leaseAnswer{"read": says, "release": {result: "superseded"}}, nil)
		if want := []float64{10, 15, 25, 45, 85, 145, 205}; !slices.Equal(went, want) {
			t.Errorf("%s: the claims go at %v, not at %v", name, went, want)
		}
	}
}

func TestLeaseK2TheWaitsGoOnIfTheRoleIsPendingAgain(t *testing.T) {
	h := newHeldLease(t, 2)
	h.endsAt(10, "superseded")
	went := h.claimsFrom(10, 6, map[string]leaseAnswer{"read": leaseOf(leasePast, 9)}, func(seconds float64) { h.endsAt(seconds, "superseded") })
	if want := []float64{15, 25, 45, 85, 145, 205}; !slices.Equal(went, want) {
		t.Errorf("the claims go at %v, not at %v", went, want)
	}
}

func TestLeaseK2AnOpenWishWaitsForAPendingRoleToo(t *testing.T) {
	h := newHeldLease(t, 2)
	h.claim(false, scriptTime(10))
	claim := h.goesAt(10, "claim")
	h.endsAt(10.25, "superseded")
	read := h.goesAt(10.25, "read")
	h.answered(claim, refusalBy(leaseMine), scriptTime(10.5))
	h.answered(read, leaseOf(leasePast, 3), scriptTime(10.75))
	h.heardLast(heardPending, leasePast)
	h.nextClaimAt(10.75, 15.75)
}

func TestLeaseRule10AReadThatShowsTheHeldEpochAsReleasedCounts(t *testing.T) {
	h, at := newHeldLease(t, 2), 10.0
	for i, pause := range []float64{0, 5, 10, 20, 40} {
		epoch := uint64(2 + i)
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(at)), leaseOf(leaseHolder{}, epoch), scriptTime(at))
		if pause != 0 {
			h.nextClaimAt(at, at+pause)
		}
		at += pause
		h.answered(h.goesAt(at, "claim"), heldAnswer(epoch+1), scriptTime(at))
		h.knows(leaseOurs, epoch+1)
		at++
	}
}

func TestLeaseK2AnEarlierTrysHoldLengthensTheWaitToo(t *testing.T) {
	h := newHeldLease(t, 2)
	h.endsAt(10, "superseded")
	h.answered(h.goesAt(10, "read"), leaseOf(leasePast, 9), scriptTime(10))
	first := h.goesAt(15, "claim")
	h.goesAt(20, "claim")
	h.answered(first, heldAnswer(1001), scriptTime(25))
	h.endsAt(25, "superseded")
	h.answered(h.goesAt(25, "read"), leaseOf(leasePast, 9), scriptTime(25))
	h.nextClaimAt(25, 35)
}

func TestLeaseK2AfterAQuietMinuteTheWaitsBeginAnew(t *testing.T) {
	h := newHeldLease(t, 2)
	twin := map[string]leaseAnswer{"read": leaseOf(leasePast, 9)}
	h.endsAt(10, "superseded")
	h.claimsFrom(10, 2, twin, func(seconds float64) {
		if seconds < 20 {
			h.endsAt(seconds, "superseded")
		}
	})
	h.endsAt(100, "superseded")
	went := h.claimsFrom(100, 2, twin, func(seconds float64) { h.endsAt(seconds, "superseded") })
	if want := []float64{105, 115}; !slices.Equal(went, want) {
		t.Errorf("the claims go at %v, not at %v", went, want)
	}
}

func TestLeaseAnOldReleasesAnswerBesideANewHoldGivesNoReason(t *testing.T) {
	h := newHeldLease(t, 2)
	h.endsAt(10, "claim_again")
	h.answered(h.goesAt(10, "claim"), heldAnswer(1), scriptTime(10.25))
	release := h.goesAt(10.25, "release")
	h.goesAt(15.25, "release")
	h.answered(h.goesAt(15.25, "claim"), heldAnswer(3), scriptTime(15.5))
	h.answered(release, leaseAnswer{result: "superseded"}, scriptTime(16))
	h.endsAt(100, "claim_again")
	h.answered(h.goesAt(100, "claim"), heldAnswer(4), scriptTime(100.25))
	h.endsAt(100.5, "claim_again")
	h.nextClaimAt(100.5, 105.5)
}

func TestLeaseOneAnswerClosesEachTryOfAReleaseThatWentBefore(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(1))
	release := h.goesAt(1, "release")
	h.goesAt(6, "release")
	h.answered(release, leaseAnswer{result: "done"}, scriptTime(6.25))
	h.claim(false, scriptTime(6.5))
	h.answered(h.goesAt(6.5, "claim"), heldAnswer(1), scriptTime(7))
	h.goesAt(7, "release")
	if due := h.dueAt(7); !due.at.Equal(scriptTime(12)) {
		t.Fatalf("behind the new release %+v", due)
	}
}

func TestLeaseAnOlderReadThatNamesAnotherEndsTheOwnEpoch(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	older := h.sent(leaseCall{verb: "read"}, 0, scriptTime(0))
	h.answered(h.goesAt(5, "claim"), heldAnswer(5), scriptTime(5.25))
	h.answered(older, leaseOf(leaseB, 5), scriptTime(6))
	h.knows(leaseOther, 5)
}

func TestLeaseAHeartbeatRightAfterAnAnswerAsksNothing(t *testing.T) {
	h := newHeldLease(t, 1)
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(87)), leaseOf(leaseMine, 1), scriptTime(88))
	h.beats(scriptTime(90))
	if due := h.dueAt(90); due.call.verb != "" {
		t.Fatalf("two seconds after an answer %+v goes", due)
	}
}

func TestLeaseK5TheAnswerToAnOldEpochsReleaseIsAReason(t *testing.T) {
	h := newHeldLease(t, 2)
	h.endsAt(10, "claim_again")
	h.answered(h.goesAt(10, "claim"), heldAnswer(1), scriptTime(10.25))
	release := h.goesAt(10.25, "release")
	h.goesAt(15.25, "release")
	h.goesAt(15.25, "claim")
	h.goesAt(20.25, "claim")
	h.goesAt(25.25, "release")
	h.goesAt(30.25, "claim")
	h.answered(release, leaseAnswer{result: "done"}, scriptTime(31))
	h.nextClaimAt(31, 41)
}

func TestLeaseNoClaimWithoutAnEpochOnceAnotherTryHasGone(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(1))
	release := h.callAt(1, "release")
	h.goesAt(1, "release")
	h.claim(true, scriptTime(2))
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(8)), leaseAnswer{result: "no_lease"}, scriptTime(8.25))
	h.sent(release, 0, scriptTime(8.5))
	h.callAt(8.5, "read")
}

func TestLeaseK10TheAnswerToEachFirstTryComesAfterAMinute(t *testing.T) {
	h, at := newHeldLease(t, 2), 10.0
	h.endsAt(at, "claim_again")
	for _, pause := range []float64{5, 10, 20, 40, 60, 60} {
		claim := h.goesAt(at, "claim")
		for _, again := range []float64{5, 15, 35, 59} {
			h.goesAt(at+again, "claim")
		}
		h.answered(claim, heldAnswer(1), scriptTime(at+61))
		h.answered(h.goesAt(at+61, "release"), leaseAnswer{result: "done"}, scriptTime(at+61.25))
		h.nextClaimAt(at+61.25, at+61+pause)
		at += 61 + pause
	}
}

func TestLeaseALateAnswerToAnOlderReadShortensNoPause(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	first := h.goesAt(0, "claim")
	h.answered(h.goesAt(5, "claim"), refusalBy(leasePast), scriptTime(5.25))
	h.answered(h.goesAt(10.25, "claim"), leaseAnswer{result: "unavailable", wait: time.Hour}, scriptTime(10.5))
	h.beats(scriptTime(90))
	var older uint64
	for _, at := range []float64{90, 95, 105, 125, 149, 173} {
		if read := h.goesAt(at, "read"); at == 125 {
			older = read
		}
	}
	h.answered(first, heldAnswer(7), scriptTime(180))
	h.answered(older, leaseOf(leasePast, 1), scriptTime(181))
	if due := h.dueAt(184); due.call.verb != "" || !due.at.Equal(scriptTime(197)) {
		t.Fatalf("beside two reads without an answer %+v", due)
	}
}

func TestLeaseTheOwnNameAsksAtOnceThoughNobodyKnowsTheHolder(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(1))
	release := h.goesAt(1, "release")
	h.endsAt(2, "superseded")
	h.claim(false, scriptTime(3))
	h.answered(h.goesAt(3, "read"), leaseOf(leaseMine, 1), scriptTime(3.25))
	h.answered(release, leaseAnswer{result: "done"}, scriptTime(3.5))
	h.answered(h.goesAt(3.5, "claim"), refusalBy(leaseMine), scriptTime(4))
	h.callAt(4, "claim")
}

func TestLeaseK2ARefusalInAnotherNameLengthensTheWaitToo(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), refusalBy(leasePast), scriptTime(0.25))
	claim := h.goesAt(5.25, "claim")
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(6)), leaseOf(leasePast, 3), scriptTime(6.25))
	h.answered(claim, refusalBy(leaseB), scriptTime(6.5))
	h.nextClaimAt(6.5, 16.5)
}

func TestLeaseAnOlderReadTakesNoDoubtBack(t *testing.T) {
	h := newHeldLease(t, 2)
	older := h.sent(leaseCall{verb: "read"}, 0, scriptTime(10))
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(16)), leaseOf(leaseB, 1), scriptTime(16.25))
	h.unsent(h.callAt(16.25, "claim"), 0, scriptTime(16.25))
	h.answered(older, leaseOf(leaseB, 1), scriptTime(16.5))
	h.callAt(22, "claim")
}

func TestLeaseADoubtAboutAnOlderHoldAsksForNoClaim(t *testing.T) {
	h := newHeldLease(t, 2)
	h.connects(scriptTime(10))
	claim := h.goesAt(10, "claim")
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(12)), leaseOf(leaseB, 1), scriptTime(12.25))
	h.answered(claim, heldAnswer(3), scriptTime(12.5))
	if due := h.dueAt(20); due.call.verb != "" {
		t.Fatalf("%+v goes for the hold before", due)
	}
}

func TestLeaseAHeartbeatsLookBesideAnAskingForceHasTheForcesPause(t *testing.T) {
	h := newHeldLease(t, 1)
	h.endsAt(1, "superseded")
	h.answered(h.goesAt(1, "read"), leaseOf(leaseMine, 1), scriptTime(1.25))
	h.answered(h.goesAt(1.25, "release"), leaseAnswer{result: "superseded"}, scriptTime(1.5))
	h.claim(true, scriptTime(2))
	for _, at := range []float64{2, 7, 17, 37} {
		h.goesAt(at, "read")
	}
	h.answered(h.goesAt(61, "read"), leaseOf(leaseMine, 1), scriptTime(61.25))
	h.answered(h.goesAt(61.25, "release"), leaseAnswer{result: "superseded"}, scriptTime(61.5))
	h.beats(scriptTime(70))
	h.goesAt(70, "read")
	if due := h.dueAt(70); due.call.verb != "" || !due.at.Equal(scriptTime(94)) {
		t.Fatalf("after the heartbeat's look %+v", due)
	}
}

func TestLeaseADoubtHasItsClaimBehindAForceThatFoundNobody(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	soft := h.goesAt(0, "claim")
	h.claim(true, scriptTime(1))
	h.answered(h.goesAt(5, "read"), leaseAnswer{result: "no_lease"}, scriptTime(5.25))
	force := h.goesAt(5.25, "claim")
	h.answered(soft, heldAnswer(2), scriptTime(5.5))
	h.answered(force, refusalBy(leaseMine), scriptTime(6))
	h.answered(h.goesAt(10.25, "read"), leaseOf(leaseMine, 1), scriptTime(10.5))
	h.knows(leaseOurs, 2)
	if call := h.callAt(10.5, "claim"); call.mode != native.RoleClaimModeSoft || call.word != 0 {
		t.Fatalf("%+v goes for the doubt", call)
	}
}

func TestLeaseADoubtIsOverOnceALaterReadNamesTheHold(t *testing.T) {
	h := newHeldLease(t, 2)
	h.beats(scriptTime(90))
	h.answered(h.goesAt(90, "read"), leaseOf(leaseB, 1), scriptTime(90.25))
	h.unsent(h.callAt(90.25, "claim"), 0, scriptTime(90.25))
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(92)), leaseOf(leaseMine, 2), scriptTime(92.25))
	if due := h.dueAt(96); due.call.verb != "" {
		t.Fatalf("%+v goes, though the hold is confirmed", due)
	}
}

func TestLeaseTheLookForANewWordHasItsOwnPlace(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.goesAt(0, "claim")
	h.letsGo(false, scriptTime(2))
	h.goesAt(5, "read")
	h.letsGo(true, scriptTime(8))
	h.goesAt(10, "read")
	h.claim(false, scriptTime(11))
	h.nextClaimAt(11, 15)
}

func TestLeaseABusyPlaceStaysBusyForTheForceOnceItIsFree(t *testing.T) {
	h := newHeldLease(t, 1)
	h.changesRights(scriptTime(10))
	h.connects(scriptTime(10))
	claim := h.goesAt(10, "claim")
	h.claim(true, scriptTime(10.25))
	h.endsAt(10.5, "superseded")
	h.answered(h.goesAt(10.5, "read"), leaseAnswer{result: "no_lease"}, scriptTime(10.75))
	h.answered(claim, refusalBy(leaseMine), scriptTime(11))
	h.callAt(11, "read")
}

func TestLeaseRule10TheClaimsThatWinARestoredLeaseCount(t *testing.T) {
	h, at := newHeldLease(t, 2), 10.0
	h.endsAt(at, "claim_again")
	for _, pause := range []float64{5, 10, 20, 40} {
		h.answered(h.goesAt(at, "claim"), heldAnswer(1), scriptTime(at+0.25))
		h.answered(h.goesAt(at+0.25, "release"), leaseAnswer{result: "done"}, scriptTime(at+0.5))
		h.nextClaimAt(at+0.5, at+0.25+pause)
		at += 0.25 + pause
	}
}

func TestLeaseK10AClaimThatIsOutEndsNoCount(t *testing.T) {
	h, at, epoch := newHeldLease(t, 1), 10.0, uint64(1)
	wins := func(number uint64, seconds float64) {
		epoch++
		h.answered(number, heldAnswer(epoch), scriptTime(seconds))
		h.knows(leaseOurs, epoch)
	}
	for _, pause := range []float64{0, 5, 10, 20} {
		h.connects(scriptTime(at))
		out := h.goesAt(at, "claim")
		h.endsAt(at+0.25, "claim_again")
		wins(out, at+0.5)
		h.endsAt(at+1, "claim_again")
		if pause != 0 {
			h.nextClaimAt(at+1, at+1+pause)
		}
		at += 1 + pause
		wins(h.goesAt(at, "claim"), at+0.5)
		at++
	}
}

func TestLeaseK10TheRepeatOfAClaimEndsNoCount(t *testing.T) {
	h, at, epoch := newHeldLease(t, 1), 10.0, uint64(1)
	wins := func(number uint64, seconds float64) {
		epoch++
		h.answered(number, heldAnswer(epoch), scriptTime(seconds))
		h.knows(leaseOurs, epoch)
	}
	h.endsAt(at, "claim_again")
	for _, pause := range []float64{5, 10, 20} {
		first := h.goesAt(at, "claim")
		again := h.goesAt(at+5, "claim")
		wins(first, at+5.25)
		h.endsAt(at+5.5, "claim_again")
		wins(again, at+5.75)
		h.endsAt(at+6, "claim_again")
		h.nextClaimAt(at+6, at+6+pause)
		at += 6 + pause
	}
}

func TestLeaseAHeartbeatsLookLendsTheForceNoShortPause(t *testing.T) {
	h := newHeldLease(t, 1)
	h.endsAt(1, "superseded")
	h.answered(h.goesAt(1, "read"), leaseOf(leaseMine, 1), scriptTime(1.1))
	h.answered(h.goesAt(1.1, "release"), leaseAnswer{result: "superseded"}, scriptTime(1.2))
	h.claim(true, scriptTime(2))
	for _, at := range []float64{2, 7, 17, 37} {
		h.goesAt(at, "read")
	}
	h.answered(h.goesAt(61, "read"), leaseOf(leaseMine, 1), scriptTime(61.1))
	h.goesAt(61.1, "release")
	release := h.goesAt(66.2, "release")
	h.beats(scriptTime(72))
	h.goesAt(72, "read")
	h.answered(release, leaseAnswer{result: "superseded"}, scriptTime(72.1))
	if due := h.dueAt(72.1); due.call.verb != "" || due.at.Before(scriptTime(85)) {
		t.Fatalf("the look for the word goes %+v", due)
	}
}

func TestLeaseRule12AHeartbeatFromBeforeTheHoldAsksForNoClaim(t *testing.T) {
	h := newHeldLease(t, 1)
	h.changesRights(scriptTime(10))
	h.connects(scriptTime(10))
	claim := h.goesAt(10, "claim")
	h.endsAt(11, "superseded")
	h.answered(h.goesAt(11, "read"), leaseOf(leaseB, 2), scriptTime(11.1))
	h.beats(scriptTime(90))
	h.answered(h.goesAt(90, "read"), leaseOf(leaseB, 2), scriptTime(90.1))
	h.claim(true, scriptTime(94))
	look := h.goesAt(94, "read")
	h.answered(claim, heldAnswer(3), scriptTime(95))
	h.answered(look, leaseOf(leaseMine, 3), scriptTime(95.1))
	if due := h.dueAt(95.1); due.call.verb == "claim" || h.isWishOpen() {
		t.Fatalf("%+v goes beside the hold", due)
	}
	h.beats(scriptTime(180))
	h.callAt(180, "claim")
}

func TestLeaseAnAnswerThatSaysNothingChangesNothing(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(10))
	claim := h.goesAt(10, "claim")
	for name, answer := range map[string]struct {
		number uint64
		answer leaseAnswer
	}{
		"without a result":           {claim, leaseAnswer{}},
		"to a call that never went":  {claim + 7, refusalBy(leaseB)},
		"a second one to a call":     {1, refusalBy(leaseB)},
		"unavailable without a wait": {claim + 7, leaseAnswer{result: "unavailable"}},
	} {
		out := h.answered(answer.number, answer.answer, scriptTime(11))
		due := h.dueAt(11)
		if out.mail != leaseNoStep || len(out.words) != 0 || h.epoch() != 1 || !h.isWishOpen() || !due.at.Equal(scriptTime(15)) {
			t.Errorf("an answer %s: %+v, and the next call is due at %v", name, out, due.at.Sub(leaseStart))
		}
	}
}

func TestLeaseASecondOldLookHurriesNoRelease(t *testing.T) {
	h, _ := newRestoredLease(t)
	h.goesAt(185.1, "release")
	read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(186))
	h.answered(read, leaseOf(leaseMine, 1), scriptTime(186.1))
	if due := h.dueAt(186.1); due.call.verb != "" || !due.at.Equal(scriptTime(195.1)) {
		t.Fatalf("beside the open release %+v", due)
	}
}

func TestLeaseWhatTheContractAnswers(t *testing.T) {
	holder := &native.RoleLeaseHolder{Session: "B", ClientInstanceID: "b", HandedBack: true}
	back := leaseHolder{session: "B", process: "b"}
	for name, run := range map[string]struct{ got, want leaseAnswer }{
		"held":            {claimAnswerOf(native.RoleClaimAnswer{Result: "held", HolderEpoch: 3}), leaseAnswer{result: "held", epoch: 3}},
		"refused":         {claimAnswerOf(native.RoleClaimAnswer{Result: "refused", Reason: "held_by_other", Holder: holder}), leaseAnswer{result: "refused", reason: "held_by_other", holder: back}},
		"without a name":  {claimAnswerOf(native.RoleClaimAnswer{Result: "refused", Reason: "held_by_other"}), leaseAnswer{result: "refused", reason: "held_by_other"}},
		"a claim waits":   {claimAnswerOf(native.RoleClaimAnswer{Result: "unavailable", RetryAfterMs: 1500}), leaseAnswer{result: "unavailable", wait: 1500 * time.Millisecond}},
		"a lease":         {readAnswerOf(native.RoleLeaseRead{Result: "lease", HolderEpoch: 4, Holder: holder}), leaseAnswer{result: "lease", epoch: 4, holder: back, handedBack: true}},
		"nobody":          {readAnswerOf(native.RoleLeaseRead{Result: "lease", HolderEpoch: 4}), leaseAnswer{result: "lease", epoch: 4}},
		"a read waits":    {readAnswerOf(native.RoleLeaseRead{Result: "unavailable", RetryAfterMs: 1 << 53}), leaseAnswer{result: "unavailable", wait: 24 * time.Hour}},
		"done":            {endAnswerOf(native.RoleEndAnswer{Result: "done"}), leaseAnswer{result: "done"}},
		"a release waits": {endAnswerOf(native.RoleEndAnswer{Result: "unavailable", RetryAfterMs: 1}), leaseAnswer{result: "unavailable", wait: time.Millisecond}},
	} {
		if run.got != run.want {
			t.Errorf("%s: %+v, not %+v", name, run.got, run.want)
		}
	}
}

func TestLeaseItsValueStaysSmallAndACopyStandsApart(t *testing.T) {
	p := newLeasePlay(t, 0)
	p.rules = []scriptRule{{verb: "claim", what: []string{"lost"}, to: 1e9}, {verb: "read", what: []string{"lost"}, to: 1e9}}
	p.connects(90 * time.Second)
	p.does("host claim", 0)
	p.runs(scriptTime(2 * 3600))
	if tries := len(p.lease.tries); tries > 70 || p.count["claim"] < 250 {
		t.Errorf("%d tries are kept of %d claims", tries, p.count["claim"])
	}
	before := p.lease.clone()
	if !reflect.DeepEqual(before, p.lease) {
		t.Fatal("a copy differs")
	}
	p.lease.answered(p.lease.latest("claim").number, heldAnswer(1), p.now)
	if before.epoch() != 0 || before.latest("claim").answer.result != "" {
		t.Fatal("a change of the value changes its copy")
	}
}

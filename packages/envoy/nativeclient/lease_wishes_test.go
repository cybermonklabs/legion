package nativeclient

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

var leaseC, leaseLast = leaseHolder{session: "C", process: "c"}, leaseHolder{session: "last", process: "now"}

func (h *leaseHand) nextClaim(seconds float64) (number uint64, at float64) {
	h.t.Helper()
	due := h.dueAt(seconds)
	for due.call.verb != "claim" {
		if due.call.verb != "" || due.at.IsZero() || due.at.After(scriptTime(seconds+90)) {
			h.t.Fatalf("at %v a claim should be next, and not %+v", seconds, due)
		}
		seconds = due.at.Sub(leaseStart).Seconds()
		h.waited(due.at)
		due = h.dueAt(seconds)
	}
	return h.goesAt(seconds, "claim"), seconds
}

func TestLeaseK4SeventhAnotherSessionHasANewerEpochWhileTheForceWaits(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	h.answered(h.goesAt(0, "read"), leaseOf(leaseB, 1001), scriptTime(0.25))
	h.answered(h.goesAt(0.25, "claim"), waitsFor(120*time.Second), scriptTime(0.5))
	h.beats(scriptTime(90))
	h.answered(h.goesAt(90, "read"), leaseOf(leaseC, 1002), scriptTime(90.25))
	h.heardLast(heardLost, leaseC)
	h.noClaimFrom(90.25)
}

func TestLeaseK14FifthTheSoftClaimBehindAForceDoesNotGoAgainAfterLost(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	h.answered(h.goesAt(0, "read"), leaseOf(leaseMine, 1), scriptTime(0.25))
	h.heardLast(heardHeld, leaseHolder{})
	h.goesAt(0.25, "claim")
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(2)), leaseOf(leaseB, 2), scriptTime(2.25))
	h.heardLast(heardLost, leaseB)
	h.noClaimFrom(2.25)
}

func TestLeaseK20SixthTheClaimWaitsForTheLookBehindASupersededFiveSecondsAtMost(t *testing.T) {
	h := newHeldLease(t, 1)
	h.isNotAllowed(h.changes, scriptTime(10))
	went := h.goesAll(10)
	h.answered(went["release"], leaseAnswer{result: "superseded"}, scriptTime(10.25))
	h.newRightsAt(12)
	h.goesAt(12, "read")
	h.answered(h.goesAt(17, "claim"), leaseHeldAnswer(2), scriptTime(17.25))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseK20EighthAndNinthAnOvertakenAnswerBehindTheNewRightsBringsOneMoreClaim(t *testing.T) {
	for name, answer := range map[string]leaseAnswer{"eighth": leaseHeldAnswer(1), "ninth": refusalBy(leaseB)} {
		h := newLeaseHand(t)
		h.claim(false, scriptTime(0))
		h.answered(h.goesAt(0, "claim"), barredClaim, scriptTime(0.25))
		h.newRightsAt(100)
		claim := h.goesAt(100, "claim")
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(105)), leaseOf(leaseHolder{}, 2), scriptTime(105.25))
		h.answered(claim, answer, scriptTime(106))
		h.heardLast(heardNotAllowed, leaseHolder{})
		again, at := h.nextClaim(106)
		h.answered(again, leaseHeldAnswer(3), scriptTime(at+0.25))
		h.heardLast(heardHeld, leaseHolder{})
		if at > 112.5 {
			t.Errorf("%s: the claim goes at %v", name, at)
		}
	}
}

func TestLeaseK21EighthALookFromBeforeTheLastWordEndsNoForce(t *testing.T) {
	h := newHeldLease(t, 1)
	old := h.sent(leaseCall{verb: "read"}, 0, scriptTime(10))
	h.claim(false, scriptTime(10.25))
	h.letsGo(false, scriptTime(10.5))
	h.claim(true, scriptTime(10.75))
	h.answered(old, leaseOf(leaseMine, 1), scriptTime(11))
	if !h.isWishOpen() {
		t.Fatal("a look from before the word ends the wish")
	}
	h.answered(h.goesAt(11, "read"), leaseOf(leaseB, 2), scriptTime(11.25))
	claim := h.goesAt(11.25, "claim")
	if call := h.tried(claim).call; call.mode != "hard" || call.seen != 2 {
		t.Errorf("the claim goes as %+v", call)
	}
	out := h.answered(claim, leaseHeldAnswer(3), scriptTime(11.5))
	if len(out.words) != 1 || out.words[0].kind != heardHeld || out.epoch != 3 {
		t.Errorf("the claim takes the role from B, and out comes %+v", out)
	}
}

func TestLeaseK21NinthTheRoleWasAwayForASecond(t *testing.T) {
	free, waits := leaseOf(leaseHolder{}, 2), waitsFor(1800*time.Second)
	for name, run := range map[string]struct {
		plays  func(h *leaseHand)
		isLost bool
	}{
		"softly, at once": {func(h *leaseHand) {
			h.claim(false, scriptTime(102))
			claim := h.goesAt(102, "claim")
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(103)), free, scriptTime(103.25))
			h.heardLast(heardHeld, leaseHolder{})
			h.answered(claim, leaseHeldAnswer(3), scriptTime(103.5))
		}, false},
		"softly, told to wait before the look": {func(h *leaseHand) {
			h.claim(false, scriptTime(102))
			h.answered(h.goesAt(102, "claim"), waits, scriptTime(102.25))
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(103)), free, scriptTime(103.25))
		}, true},
		"softly, told to wait after the look": {func(h *leaseHand) {
			h.claim(false, scriptTime(102))
			claim := h.goesAt(102, "claim")
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(103)), free, scriptTime(103.25))
			h.answered(claim, waits, scriptTime(103.5))
		}, true},
		"by force, at once": {func(h *leaseHand) {
			h.claim(true, scriptTime(102))
			h.answered(h.goesAt(102, "read"), free, scriptTime(102.25))
			h.heardLast(heardHeld, leaseHolder{})
			h.answered(h.goesAt(102.25, "claim"), leaseHeldAnswer(3), scriptTime(102.5))
		}, false},
		"by force, told to wait before the look": {func(h *leaseHand) {
			h.claim(false, scriptTime(101))
			h.answered(h.goesAt(101, "claim"), waits, scriptTime(101.25))
			h.claim(true, scriptTime(102))
			h.answered(h.goesAt(102, "read"), free, scriptTime(102.25))
		}, true},
		"by force, told to wait after the look": {func(h *leaseHand) {
			h.claim(true, scriptTime(102))
			h.answered(h.goesAt(102, "read"), free, scriptTime(102.25))
			h.answered(h.goesAt(102.25, "claim"), waits, scriptTime(102.5))
		}, true},
	} {
		h := newHeldLease(t, 1)
		if run.plays(h); !run.isLost {
			h.heardLast(heardHeld, leaseHolder{})
			h.knows(leaseOurs, 3)
			continue
		}
		if h.lease.heard.kind != heardLost || h.lease.heard.holder.session != "" {
			t.Errorf("%s: the host has heard %+v", name, h.lease.heard)
		}
		at := h.waitUntil("claim").Sub(leaseStart).Seconds()
		h.answered(h.goesAt(at, "claim"), leaseHeldAnswer(3), scriptTime(at+0.25))
		h.heardLast(heardHeld, leaseHolder{})
	}
}

func TestLeaseA1TheRightsAreBackAndTheHostClaimsInThatMoment(t *testing.T) {
	h := newHeldLease(t, 1)
	h.isNotAllowed(h.changes, scriptTime(10))
	h.newRightsAt(11.15)
	h.claim(false, scriptTime(11.15))
	h.heardLast(heardNotAllowed, leaseHolder{})
	if h.mail().step == leaseHold {
		t.Error("the mail is read before an answer under the new rights")
	}
	number, at := h.nextClaim(11.15)
	h.answered(number, refusalBy(leaseB), scriptTime(at+0.25))
	h.heardLast(heardLost, leaseB)
}

func TestLeaseA1AnotherProcessFromBeforeTheWordIsNotPending(t *testing.T) {
	twin := leaseHolder{session: "me", process: "before"}
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), refusalBy(twin), scriptTime(0.25))
	h.heardLast(heardPending, twin)
	h.isNotAllowed(h.changes, scriptTime(4))
	h.newRightsAt(64)
	h.heardLast(heardNotAllowed, leaseHolder{})
	h.answered(h.goesAt(64, "claim"), refusalBy(twin), scriptTime(64.25))
	h.heardLast(heardPending, twin)
}

func TestLeaseE5EleventhAClaimThatWinsBehindALossIsReleased(t *testing.T) {
	for _, bound := range []time.Duration{5 * time.Second, time.Minute} {
		for _, hasHeard := range []bool{false, true} {
			h := newLeaseHand(t)
			if hasHeard {
				h = newHeldLease(t, 1)
			}
			h.claim(false, scriptTime(10))
			first, second := h.goesAt(10, "claim"), h.goesAt(15, "claim")
			if hasHeard {
				h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(16)), leaseOf(leaseB, 2), scriptTime(16.25))
				h.heardLast(heardLost, leaseB)
			}
			h.finishes(bound, scriptTime(20))
			h.answered(second, refusalBy(leaseC), scriptTime(20.5))
			if h.lease.heard.kind != heardLost {
				t.Errorf("the host has heard %+v", h.lease.heard)
			}
			h.answered(first, leaseHeldAnswer(5), scriptTime(21.5))
			if went := h.goesAll(21.5); went["release"] == 0 || h.tried(went["release"]).call.epoch != 5 || h.lease.heard.kind != heardLost {
				t.Errorf("within %v, lost before %t: %v go, and the host has heard %+v", bound, hasHeard, went, h.lease.heard)
			}
		}
	}
}

func TestLeaseK22FifthASoftClaimGoesBesideALookThatHasToWait(t *testing.T) {
	for _, byForce := range []bool{false, true} {
		h := newHeldLease(t, 1)
		h.superseeds(10)
		h.answered(h.goesAt(10, "read"), waitsFor(60*time.Second), scriptTime(10.25))
		h.claim(byForce, scriptTime(11))
		if !byForce {
			h.goesAt(11, "claim")
			continue
		}
		for due := h.dueAt(11); due.at.Before(scriptTime(70.25)); due = h.next(due.at, leaseMail{}) {
			if due.call.verb != "" {
				t.Fatalf("a %q goes before the look's wait is over", due.call.verb)
			}
			h.waited(due.at)
		}
		h.answered(h.goesAt(70.25, "read"), leaseOf(leaseB, 2), scriptTime(70.5))
		if call := h.tried(h.goesAt(70.5, "claim")).call; call.mode != "hard" || call.seen != 2 {
			t.Errorf("the claim goes as %+v", call)
		}
	}
}

func TestLeaseNobodyIsKnownBehindANotAllowed(t *testing.T) {
	for name, plays := range map[string]func(h *leaseHand){
		"a read is not allowed": func(h *leaseHand) {
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(1)), leaseOf(leasePast, 1), scriptTime(1.25))
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(2)), barredAnswer, scriptTime(2.25))
		},
		"a claim is not allowed": func(h *leaseHand) {
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(1)), leaseOf(leasePast, 1), scriptTime(1.25))
			h.answered(h.goesAt(2, "claim"), barredClaim, scriptTime(2.25))
		},
		"the holder comes behind it": func(h *leaseHand) {
			read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(1))
			h.answered(h.goesAt(6, "claim"), barredClaim, scriptTime(6.25))
			h.answered(read, leaseOf(leasePast, 1), scriptTime(6.5))
		},
	} {
		h := newLeaseHand(t)
		h.claim(false, scriptTime(0))
		if plays(h); h.isNow() || h.lease.heard.kind != heardNotAllowed {
			t.Errorf("%s: the library knows %+v, and the host has heard %+v", name, h.known, h.lease.heard)
		}
	}
}

func TestLeaseK4FourthAHolderThatIsAwayLetsASoftClaimWin(t *testing.T) {
	for name, isAway := range map[string]bool{"gone": true, "handed back": false} {
		h := newLeaseHand(t)
		h.claim(true, scriptTime(0))
		h.answered(h.goesAt(0, "read"), leaseAnswer{result: "no_lease"}, scriptTime(0.25))
		h.answered(h.goesAt(0.25, "claim"), waitsFor(1800*time.Second), scriptTime(0.5))
		h.beats(scriptTime(90))
		h.answered(h.goesAt(90, "read"), awayOf(leaseB, 2, isAway), scriptTime(90.25))
		if !h.isWishOpen() || h.lease.heard.kind != heardNothing {
			t.Fatalf("%s: the host has heard %+v", name, h.lease.heard)
		}
		claim := h.goesAt(1800.5, "claim")
		if call := h.tried(claim).call; call.mode != "soft" || call.word != h.word.number {
			t.Errorf("%s: the claim goes as %+v", name, call)
		}
		h.answered(claim, leaseHeldAnswer(3), scriptTime(1801))
		h.heardLast(heardHeld, leaseHolder{})
	}
}

func TestLeaseAHolderThatIsAwayEndsNoWishBehindAnOvertakenAnswer(t *testing.T) {
	for name, run := range map[string]struct {
		read leaseAnswer
		word leaseHeard
	}{
		"it is live":  {leaseOf(leaseC, 1004), heardLost},
		"it has gone": {awayOf(leaseC, 1004, true), heardNothing},
	} {
		h := newLeaseHand(t)
		h.claim(false, scriptTime(0))
		claim := h.goesAt(0, "claim")
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(5)), run.read, scriptTime(5.25))
		h.answered(claim, leaseHeldAnswer(1003), scriptTime(5.5))
		if h.lease.heard.kind != run.word {
			t.Errorf("%s: the host has heard %+v", name, h.lease.heard)
		}
		if run.word == heardLost {
			h.noClaimFrom(5.5)
			continue
		}
		again, at := h.nextClaim(5.5)
		h.answered(again, leaseHeldAnswer(1005), scriptTime(at+0.25))
		h.heardLast(heardHeld, leaseHolder{})
	}
}

func TestLeaseTheHostHearsOfAnAwayHolderForTheHoldThatItHad(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(10))
	h.answered(h.goesAt(10, "claim"), waitsFor(1800*time.Second), scriptTime(10.25))
	h.beats(scriptTime(90))
	h.answered(h.goesAt(90, "read"), awayOf(leaseB, 2, true), scriptTime(90.25))
	h.heardLast(heardLost, leaseB)
	h.answered(h.goesAt(1810.25, "claim"), leaseHeldAnswer(3), scriptTime(1810.5))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseAHolderThatIsBackAgainEndsTheWish(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), waitsFor(1800*time.Second), scriptTime(0.25))
	for i, read := range []leaseAnswer{awayOf(leaseB, 2, true), leaseOf(leaseB, 2)} {
		at := 90 * float64(i+1)
		h.beats(scriptTime(at))
		h.answered(h.goesAt(at, "read"), read, scriptTime(at+0.25))
	}
	h.heardLast(heardLost, leaseB)
	h.noClaimFrom(180.25)
}

func TestLeaseAnOwnClaimsAnswerEndsNoWishByForce(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(true, scriptTime(10))
	h.goesAt(10, "read")
	own := h.sent(leaseCall{verb: "claim", mode: "soft"}, 0, scriptTime(12))
	h.answered(own, leaseHeldAnswer(1), scriptTime(12.25))
	if !h.isWishOpen() {
		t.Error("the answer to a claim of the library's own ends the wish")
	}
	h.answered(h.goesAt(15, "read"), leaseOf(leaseB, 2), scriptTime(15.25))
	claim, _ := h.nextClaim(15.25)
	if call := h.tried(claim).call; call.mode != "hard" || call.seen != 2 {
		t.Errorf("the claim goes as %+v", call)
	}
}

func TestLeaseRule8ARefusalAnswersNoLookBehindASuperseded(t *testing.T) {
	h := newHeldLease(t, 1)
	h.superseeds(1)
	h.goesAt(1, "read")
	h.waited(scriptTime(6))
	h.heardLast(heardLost, leaseHolder{})
	h.claim(false, scriptTime(6))
	h.answered(h.goesAt(6, "claim"), refusalBy(leaseB), scriptTime(6.25))
	h.heardLast(heardLost, leaseB)
	h.answered(h.goesAt(6.25, "read"), leaseOf(leaseB, 2), scriptTime(6.5))
	if due := h.dueAt(6.5); due.call.verb != "" || !due.at.IsZero() {
		t.Errorf("behind the answer %+v is due", due)
	}
}

func TestLeaseRule8NoLeaseBehindASupersededIsALossAlsoBesideAWish(t *testing.T) {
	for _, byForce := range []bool{false, true} {
		h := newHeldLease(t, 1)
		h.superseeds(1)
		read := h.goesAt(1, "read")
		h.claim(byForce, scriptTime(1.25))
		h.answered(read, leaseAnswer{result: "no_lease"}, scriptTime(1.5))
		h.heardLast(heardLost, leaseHolder{})
		if !h.isWishOpen() {
			t.Errorf("by force %t: the loss of the old hold ends the wish", byForce)
		}
	}
}

func TestLeaseAForceRefusedByOneWhoIsAwayGoesOnSoftlyOnce(t *testing.T) {
	for name, run := range map[string]struct {
		answer leaseAnswer
		word   leaseHeard
	}{
		"live":        {refusalBy(leaseB), heardLost},
		"gone":        {refusalAway(leaseB, true), heardNothing},
		"handed back": {refusalAway(leaseB, false), heardNothing},
		"the last":    {refusalBy(leaseLast), heardNothing},
		"no name":     {refusalBy(leaseHolder{}), heardNothing},
		"our own":     {refusalBy(leaseHolder{session: "me", process: "before"}), heardPending},
	} {
		h := newLeaseHand(t)
		h.previous = leaseLast.session
		h.claim(true, scriptTime(0))
		h.answered(h.goesAt(0, "read"), leaseOf(leaseB, 1), scriptTime(0.25))
		h.answered(h.goesAt(0.25, "claim"), run.answer, scriptTime(0.5))
		if h.lease.heard.kind != run.word {
			t.Errorf("%s: the host has heard %+v", name, h.lease.heard)
		}
		if run.word == heardLost {
			h.noClaimFrom(0.5)
			continue
		}
		if run.word == heardPending {
			h.nextClaimAt(0.5, 5.5)
			continue
		}
		claim, at := h.nextClaim(0.5)
		if call := h.tried(claim).call; call.mode != "soft" || call.word != h.word.number {
			t.Errorf("%s: the claim goes as %+v", name, call)
		}
		h.answered(claim, refusalAway(leaseB, true), scriptTime(at+0.25))
		h.heardLast(heardLost, leaseB)
		h.noClaimFrom(at + 0.25)
	}
}

func TestLeaseARoleThatIsBeingGivenUpIsPending(t *testing.T) {
	for name, run := range map[string]struct {
		read, claim leaseAnswer
		word        leaseHeard
	}{
		"it becomes free":            {awayOf(leaseB, 1, false), leaseHeldAnswer(2), heardHeld},
		"the holder goes":            {awayOf(leaseB, 1, true), leaseHeldAnswer(2), heardHeld},
		"nobody has it any more":     {leaseOf(leaseHolder{}, 1), leaseHeldAnswer(2), heardHeld},
		"a claim finds it taken":     {awayOf(leaseB, 1, false), refusalBy(leaseB), heardLost},
		"a read finds it taken back": {leaseOf(leaseB, 1), leaseAnswer{}, heardLost},
	} {
		h := newLeaseHand(t)
		h.claim(false, scriptTime(0))
		h.answered(h.goesAt(0, "claim"), refusalAway(leaseB, false), scriptTime(0.25))
		h.heardLast(heardPending, leaseB)
		for _, pause := range [][2]float64{{0.25, 5.25}, {5.5, 15.5}, {15.75, 35.75}, {36, 76}} {
			if due := h.dueAt(pause[0]); due.call.verb != "" || !due.at.Equal(scriptTime(pause[1])) {
				t.Fatalf("%s: behind %v is due %+v", name, pause[0], due)
			}
			h.answered(h.goesAt(pause[1], "claim"), refusalAway(leaseB, false), scriptTime(pause[1]+0.25))
		}
		h.beats(scriptTime(90))
		h.answered(h.goesAt(90, "read"), run.read, scriptTime(90.25))
		if run.claim.result == "" {
			h.heardLast(heardLost, leaseB)
			h.noClaimFrom(90.25)
			continue
		}
		h.heardLast(heardPending, leaseB)
		claim, at := h.nextClaim(90.25)
		h.answered(claim, run.claim, scriptTime(at+0.25))
		if h.lease.heard.kind != run.word {
			t.Errorf("%s: the host has heard %+v", name, h.lease.heard)
		}
	}
}

func TestLeaseThePlayersServiceDecidesAsTheRealOne(t *testing.T) {
	const soft, hard = "soft", "hard"
	b := leaseHolder{session: "B", process: "b"}
	last := leaseHolder{session: "last", process: "now"}
	for name, run := range map[string]struct {
		held  *scriptLease
		claim leaseCall
		wins  bool
	}{
		"2 nobody, softly":                         {nil, leaseCall{mode: soft}, true},
		"2 nobody, by force with an epoch":         {nil, leaseCall{mode: hard, seen: 1}, true},
		"2 handed back long ago, softly":           {&scriptLease{leaseHolder: b, epoch: 2, handedBack: true}, leaseCall{mode: soft}, true},
		"2 handed back long ago, by force":         {&scriptLease{leaseHolder: b, epoch: 2, handedBack: true}, leaseCall{mode: hard, seen: 1}, true},
		"4 the epoch is the one named":             {&scriptLease{leaseHolder: b, epoch: 2}, leaseCall{mode: hard, seen: 2}, true},
		"4 by force without an epoch":              {&scriptLease{leaseHolder: b, epoch: 2}, leaseCall{mode: hard}, true},
		"5 the epoch is over":                      {&scriptLease{leaseHolder: b, epoch: 2}, leaseCall{mode: hard, seen: 1}, false},
		"5 the epoch is over, and the holder gone": {&scriptLease{leaseHolder: b, epoch: 2, isAway: true}, leaseCall{mode: hard, seen: 1}, false},
		"7 live":                                  {&scriptLease{leaseHolder: b, epoch: 2}, leaseCall{mode: soft}, false},
		"7 live, and handed back a moment ago":    {&scriptLease{leaseHolder: b, epoch: 2, handedBack: true, backAt: leaseStart}, leaseCall{mode: soft}, false},
		"7 the last session from another process": {&scriptLease{leaseHolder: leaseHolder{session: "last", process: "old"}, epoch: 2}, leaseCall{mode: soft, previous: "last"}, false},
		"8 gone":                       {&scriptLease{leaseHolder: b, epoch: 2, isAway: true}, leaseCall{mode: soft}, true},
		"8 the program's last session": {&scriptLease{leaseHolder: last, epoch: 2}, leaseCall{mode: soft, previous: "last"}, true},
		"8 the last session, which this claim hides": {&scriptLease{leaseHolder: last, epoch: 2}, leaseCall{mode: soft}, false},
	} {
		p := newLeasePlay(t, 0)
		p.held, p.epochs, run.claim.verb = run.held, 2, "claim"
		if a := p.serves(run.claim, false); (a.result == "held") != run.wins {
			t.Errorf("%s: %+v", name, a)
		}
	}
}

func TestLeaseK22SixthALaterTryWithoutAnAnswerKeepsNoWishOpen(t *testing.T) {
	twin := leaseHolder{session: "me", process: "before"}
	for name, run := range map[string]struct {
		byForce bool
		holder  leaseHolder
		word    leaseHeard
	}{
		"softly, and another session has it": {false, leaseB, heardLost},
		"softly, and another process has it": {false, twin, heardPending},
		"by force, with an epoch":            {true, leaseB, heardLost},
	} {
		h := newLeaseHand(t)
		h.claim(run.byForce, scriptTime(0))
		at := 0.0
		if run.byForce {
			at = 0.25
			h.answered(h.goesAt(0, "read"), leaseOf(leaseC, 1), scriptTime(at))
		}
		first := h.goesAt(at, "claim")
		h.goesAt(at+5, "claim")
		h.answered(first, waitsFor(1800*time.Second), scriptTime(8.25))
		h.beats(scriptTime(90))
		h.answered(h.goesAt(90, "read"), leaseOf(run.holder, 2), scriptTime(90.25))
		if h.lease.heard.kind != run.word || h.lease.heard.holder != run.holder {
			t.Errorf("%s: the host has heard %+v", name, h.lease.heard)
		}
	}
}

func TestLeaseRule8ALowerEpochBesideADoneIsGivenBack(t *testing.T) {
	h := newHeldLease(t, 2)
	h.letsGo(false, scriptTime(1000))
	release := h.goesAt(1000, "release")
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(1001)), leaseOf(leaseMine, 1), scriptTime(1001.25))
	h.answered(release, leaseAnswer{result: "done"}, scriptTime(1002))
	for beat := 1080.0; beat < 1422; beat += 90 {
		h.beats(scriptTime(beat))
		h.servesUntil(beat, beat+1, map[string]leaseAnswer{"read": leaseOf(leaseMine, 1), "release": {result: "done"}})
	}
	if release := h.latest("release"); release.call.epoch != 1 {
		t.Errorf("seven minutes later the last release names %d", release.call.epoch)
	}
}

func TestLeaseAHandBackIsPendingOnlyForAWish(t *testing.T) {
	h := newHeldLease(t, 1)
	h.endsAt(10, "claim_again")
	h.answered(h.goesAt(10, "claim"), refusalAway(leaseB, false), scriptTime(10.25))
	h.heardLast(heardLost, leaseB)
	h.noClaimFrom(10.25)
}

func TestLeaseAnEarlierTrysRefusalMakesNothingPending(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	first := h.goesAt(0, "claim")
	second := h.goesAt(5, "claim")
	h.answered(first, refusalAway(leaseB, false), scriptTime(6))
	if !h.isWishOpen() || h.lease.heard.kind != heardNothing {
		t.Errorf("the host has heard %+v", h.lease.heard)
	}
	h.answered(second, leaseHeldAnswer(2), scriptTime(7))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseARefusalByOneWhoHasHandedBackEndsTheOwnEpoch(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(10))
	out := h.answered(h.goesAt(10, "claim"), refusalAway(leaseC, false), scriptTime(10.25))
	if w := out.words; len(w) != 2 || w[0].kind != heardLost || w[0].holder != leaseC || w[1].kind != heardPending || w[1].holder != leaseC {
		t.Errorf("the host hears %+v", w)
	}
	h.heardLast(heardPending, leaseC)
	if h.epoch() != 0 || h.mail().step == leaseHold {
		t.Errorf("epoch %d goes on, and the mail is told %+v", h.epoch(), h.mail())
	}
}

var leaseAwayCases = []leaseScript{
	{"K2 fifth, the role becomes free", "none", 90, "", "0 B takes, 10 handed back, 70 host claim", 400, "pending@70.2, held@358", "me", "", ""},
	{"K2 fifth, B claims the role again", "none", 90, "", "0 B takes, 10 handed back, 70 host claim, 190 holder is back", 400, "pending@70.2, lost B@223", "B", "", ""},
	{"K13 23rd, C has handed the role back", "none", 90, "claim@88 answers 99, claim@92 lost", "88 host claim, 89 C takes, 89.5 handed back", 500, "pending@105, held@419", "me", "", ""},
	{"K13 23rd, C no longer counts as live", "none", 90, "claim@88 answers 99, claim@92 lost", "88 host claim, 89 C takes, 89.5 holder gone", 200, "held@105", "me", "", ""},
	{"K22 ninth, by force against one that has gone", "none", 90, "claim@10 arrives 12", "0 B takes, 10 host force, 11 C takes, 11.5 holder gone", 60, "held@13", "me", "1", ""},
	{"K22 tenth, a hold that is over, and the claim waits", "held", 90, "claim@10 waits 1800", "10 host claim, 50 B takes, 60 holder gone", 2300, "held@1, lost B@90.2, held@2036", "me", "", "claim 3"},
}

func TestLeaseAHolderWhoIsAway(t *testing.T) { playLeaseScripts(t, leaseAwayCases) }

func TestLeaseK4FifthAWordByForceWaitsSoftlyForOneWhoIsAway(t *testing.T) {
	for _, isAway := range []bool{true, false} {
		h := newLeaseHand(t)
		h.claim(false, scriptTime(0))
		h.answered(h.goesAt(0, "claim"), waitsFor(120*time.Second), scriptTime(0.25))
		h.claim(true, scriptTime(1))
		h.answered(h.goesAt(1, "read"), leaseAnswer{result: "no_lease"}, scriptTime(1.25))
		h.beats(scriptTime(90))
		h.answered(h.goesAt(90, "read"), awayOf(leaseB, 2, isAway), scriptTime(90.25))
		if !h.isWishOpen() || h.lease.heard.kind != heardNothing {
			t.Fatalf("the host has heard %+v", h.lease.heard)
		}
		if call := h.tried(h.goesAt(120.25, "claim")).call; call.mode != "soft" {
			t.Errorf("the claim goes as %+v", call)
		}
	}
}

func TestLeaseALookMakesNoNewWordPending(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), refusalAway(leaseB, false), scriptTime(0.25))
	h.heardLast(heardPending, leaseB)
	h.claim(false, scriptTime(3))
	h.answered(h.goesAt(3, "claim"), waitsFor(1800*time.Second), scriptTime(3.25))
	h.beats(scriptTime(90))
	h.answered(h.goesAt(90, "read"), awayOf(leaseB, 1, false), scriptTime(90.25))
	if !h.isWishOpen() || h.lease.heard.word == h.word.number {
		t.Errorf("a look tells the new word %+v", h.lease.heard)
	}
}

func TestLeaseTheLastAnswerSaysWhetherTheRoleIsStillPending(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), refusalBy(leasePast), scriptTime(0.25))
	if !h.isStillPending() {
		t.Error("the refusal names the other process")
	}
	h.answered(h.goesAt(5.25, "claim"), refusalBy(leaseMine), scriptTime(5.5))
	if h.isStillPending() {
		t.Error("a refusal in the own name says nothing of the other process")
	}
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(6)), leaseOf(leasePast, 1), scriptTime(6.25))
	if !h.isStillPending() {
		t.Error("the look names the other process again")
	}
}

func TestLeaseAnotherProcessIsPendingWithoutALoss(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(10))
	out := h.answered(h.goesAt(10, "claim"), refusalBy(leasePast), scriptTime(10.25))
	if len(out.words) != 1 || out.words[0].kind != heardPending || out.words[0].holder != leasePast {
		t.Errorf("the host hears %+v", out.words)
	}
}

func TestLeasePendingEndsNoWish(t *testing.T) {
	twin := leaseHolder{session: "me", process: "before"}
	for name, run := range map[string]struct{ refusal, look leaseAnswer }{
		"another session has handed it back": {refusalAway(leaseB, false), awayOf(leaseB, 2, false)},
		"another process has it":             {refusalBy(twin), awayOf(leaseB, 2, true)},
	} {
		h := newLeaseHand(t)
		h.claim(false, scriptTime(1))
		slow := h.goesAt(1, "claim")
		h.answered(h.goesAt(6, "claim"), run.refusal, scriptTime(6.25))
		h.claim(false, scriptTime(13))
		h.answered(h.goesAt(13, "claim"), run.refusal, scriptTime(13.25))
		if h.lease.heard.kind != heardPending || !h.isWishOpen() {
			t.Errorf("%s: the host has heard %+v, and its wish is open: %t", name, h.lease.heard, h.isWishOpen())
		}
		later := run.refusal
		later.result, later.reason, later.epoch = "lease", "", 1
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(13.5)), later, scriptTime(13.75))
		if h.lease.heard.kind != heardPending || !h.isWishOpen() {
			t.Errorf("%s: a later read says so too: the host has heard %+v, and its wish is open: %t", name, h.lease.heard, h.isWishOpen())
		}
		h.answered(slow, leaseHeldAnswer(2), scriptTime(14))
		h.heardLast(heardHeld, leaseHolder{})
		h.superseeds(14.25)
		h.answered(h.goesAt(14.25, "read"), run.look, scriptTime(14.5))
		h.heardLast(heardLost, leaseB)
		if !h.isWishOpen() {
			t.Fatalf("%s: the loss of the old hold ends the newer wish", name)
		}
		claim, at := h.nextClaim(14.5)
		h.answered(claim, leaseHeldAnswer(3), scriptTime(at+0.25))
		h.heardLast(heardHeld, leaseHolder{})
	}
}

func TestLeaseAnOlderHoldEndsNoWordThatHadItsAnswer(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(1))
	slow := h.goesAt(1, "claim")
	h.claim(false, scriptTime(2))
	h.answered(h.goesAt(6, "claim"), refusalAway(leaseB, false), scriptTime(6.25))
	h.answered(slow, leaseHeldAnswer(1), scriptTime(7))
	h.heardLast(heardHeld, leaseHolder{})
	if !h.isWishOpen() {
		t.Error("the answer to an older word's claim ends the wish")
	}
	h.answered(h.goesAt(7, "claim"), leaseHeldAnswer(1), scriptTime(7.25))
	if h.isWishOpen() {
		t.Error("the wish goes on behind its own answer")
	}
}

func TestLeaseRule8AHoldThatALookEndsIsNotTheOneThatASupersededEnded(t *testing.T) {
	h := newHeldLease(t, 1)
	h.superseeds(10)
	h.answered(h.goesAt(10, "read"), leaseOf(leaseMine, 2), scriptTime(10.25))
	h.answered(h.goesAt(10.25, "claim"), leaseHeldAnswer(2), scriptTime(10.5))
	h.claim(false, scriptTime(11))
	claim := h.goesAt(11, "claim")
	if out := h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(12)), leaseOf(leaseHolder{}, 3), scriptTime(12.25)); len(out.words) != 0 {
		t.Fatalf("the host hears %+v, and its claim is on its way", out.words)
	}
	if out := h.answered(claim, leaseHeldAnswer(4), scriptTime(12.5)); len(out.words) != 1 || out.words[0].kind != heardHeld {
		t.Errorf("the host hears %+v of its new hold", out.words)
	}
}

func TestLeaseTheHostHearsHeldAfterEachWordAndOnlyWithItsAnswer(t *testing.T) {
	for _, byForce := range []bool{false, true} {
		h := newHeldLease(t, 1)
		if out := h.claim(byForce, scriptTime(10)); len(out.words) != 0 {
			t.Fatalf("the host hears %+v before its word has an answer", out.words)
		}
		number, answer := h.sent(h.dueAt(10).call, 0, scriptTime(10)), leaseHeldAnswer(1)
		if byForce {
			answer = leaseOf(leaseMine, 1)
		}
		if out := h.answered(number, answer, scriptTime(10.25)); len(out.words) != 1 || out.words[0].kind != heardHeld {
			t.Fatalf("by force %t: the host hears %+v after its word is answered", byForce, out.words)
		}
		for i := range 3 {
			at := 90 * float64(i+1)
			h.beats(scriptTime(at))
			if out := h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(at)), leaseOf(leaseMine, 1), scriptTime(at+0.25)); len(out.words) != 0 {
				t.Fatalf("the host hears %+v without a new word", out.words)
			}
		}
	}
}

func TestLeaseRule8AHoldBehindAnotherHolderIsToldThoughAnOlderClaimWinsIt(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	first, second := h.goesAt(0, "claim"), h.goesAt(5, "claim")
	h.claim(true, scriptTime(6))
	read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(6))
	h.answered(first, leaseHeldAnswer(1), scriptTime(6.25))
	h.heardLast(heardHeld, leaseHolder{})
	if out := h.answered(read, leaseOf(leaseHolder{}, 2), scriptTime(6.5)); len(out.words) != 0 {
		t.Fatalf("the host hears %+v, and its claim follows", out.words)
	}
	if out := h.answered(second, leaseHeldAnswer(3), scriptTime(6.75)); len(out.words) != 1 || out.words[0].kind != heardHeld {
		t.Fatalf("the host hears %+v of a hold that follows another holder's", out.words)
	}
	if out := h.answered(h.goesAt(6.75, "claim"), leaseHeldAnswer(3), scriptTime(7)); len(out.words) != 0 || h.isWishOpen() {
		t.Errorf("the host hears %+v once more, and its wish is open: %t", out.words, h.isWishOpen())
	}
}

func TestLeaseTheRefusalOfAnEarlierTryTellsTheHostNothing(t *testing.T) {
	for name, holder := range map[string]leaseHolder{"in another session's name": leaseB, "without a name": {}} {
		h := newHeldLease(t, 1)
		h.endsAt(10, "claim_again")
		first, second := h.goesAt(10, "claim"), h.goesAt(15, "claim")
		if out := h.answered(first, refusalBy(holder), scriptTime(16)); len(out.words) != 0 {
			t.Errorf("%s: the host hears %+v of an earlier try", name, out.words)
		}
		if out := h.answered(second, leaseHeldAnswer(3), scriptTime(16.25)); len(out.words) != 0 || h.epoch() != 3 {
			t.Errorf("%s: the host hears %+v, and the session holds epoch %d", name, out.words, h.epoch())
		}
	}
}

func TestLeaseAnOlderLookEndsNoWishThatItsClaimLeftPending(t *testing.T) {
	for name, pends := range map[string]leaseAnswer{
		"another session is giving the role up": refusalAway(leaseB, false),
		"another process of the session has it": refusalBy(leasePast),
	} {
		h := newHeldLease(t, 1)
		old := h.sent(leaseCall{verb: "read"}, 0, scriptTime(9))
		h.claim(false, scriptTime(10))
		h.answered(h.sent(leaseCall{verb: "claim", mode: "soft", word: h.word.number}, 0, scriptTime(10)), pends, scriptTime(10.25))
		if h.heard.kind != heardPending || !h.isWishOpen() {
			t.Fatalf("%s: the host has heard %+v, and its wish is open: %t", name, h.heard, h.isWishOpen())
		}
		h.answered(old, leaseOf(leaseB, 2), scriptTime(10.5))
		if due := h.dueAt(10.5); !h.isWishOpen() || h.heard.kind != heardPending || due.call.verb == "" && due.at.IsZero() {
			t.Errorf("%s: after a look from before the word the host has heard %+v, its wish is open: %t, and the next call is %+v", name, h.heard, h.isWishOpen(), due)
		}
	}
}

func TestLeaseRule5ALookBehindAnAnsweredOneBeginsItsPausesAnew(t *testing.T) {
	h := newHeldLease(t, 1)
	h.beats(scriptTime(90))
	first := h.goesAt(90, "read")
	h.goesAt(95, "read")
	h.goesAt(105, "read")
	h.answered(first, leaseOf(leaseMine, 1), scriptTime(106))
	h.beats(scriptTime(180))
	h.goesAt(180, "read")
	if due := h.dueAt(180); due.call.verb != "" || !due.at.Equal(scriptTime(185)) {
		t.Errorf("the repeat of a heartbeat's look is due at %v (%q)", due.at.Sub(leaseStart), due.call.verb)
	}
}

func TestLeaseRule10NobodyUnderAnEpochThatIsOverIsNoNews(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(1))
	first, second := h.goesAt(1, "release"), h.goesAt(6, "release")
	h.answered(second, waitsFor(20*time.Minute), scriptTime(6.25))
	h.beats(scriptTime(96))
	older, newer := h.goesAt(96, "read"), h.goesAt(101, "read")
	h.claim(true, scriptTime(101.5))
	h.answered(first, leaseAnswer{result: "superseded"}, scriptTime(101.75))
	look := h.goesAt(101.75, "read")
	h.answered(older, leaseOf(leaseHolder{}, 1), scriptTime(102))
	h.answered(newer, leaseOf(leaseMine, 1), scriptTime(102))
	h.answered(look, leaseOf(leaseMine, 1), scriptTime(102.25))
	if due := h.dueAt(102.25); due.call.verb != "" || !due.next.Equal(scriptTime(106.75)) {
		t.Errorf("half a second after the last look a %q goes, and the next call is due at %v", due.call.verb, due.next.Sub(leaseStart))
	}
}

func TestLeaseRule8TheFiveSecondsEndWithALookThatNamesTheOldEpoch(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(10))
	claim := h.goesAt(10, "claim")
	h.superseeds(10.25)
	h.answered(h.goesAt(10.25, "read"), leaseOf(leaseMine, 1), scriptTime(10.5))
	h.answered(claim, leaseHeldAnswer(1), scriptTime(11))
	h.answered(h.goesAt(11, "release"), leaseAnswer{result: "superseded"}, scriptTime(11.25))
	again, at := h.nextClaim(11.25)
	if at > 17.5 || !h.isWishOpen() {
		t.Fatalf("the claim goes at %v, and the wish is open: %t", at, h.isWishOpen())
	}
	h.answered(again, refusalBy(leaseB), scriptTime(at+0.25))
	h.heardLast(heardLost, leaseB)
}

func TestLeaseK13ThirteenthALateHeldForTheOldEpochHoldsNoLookBack(t *testing.T) {
	for name, isAnswered := range map[string]bool{"the look names the holder": true, "the look has no answer": false} {
		h := newHeldLease(t, 1)
		h.claim(false, scriptTime(10))
		claim := h.goesAt(10, "claim")
		h.superseeds(10.25)
		look := h.goesAt(10.25, "read")
		h.answered(claim, leaseHeldAnswer(1), scriptTime(10.5))
		if due := h.dueAt(10.5); due.call.verb != "" || !slices.Contains(due.await, look) {
			t.Fatalf("%s: after the late held a %q goes, and the answers that count are %v", name, due.call.verb, due.await)
		}
		if !isAnswered {
			h.waited(scriptTime(15.25))
			h.heardLast(heardLost, leaseHolder{})
			h.goesAt(15.25, "read")
			continue
		}
		h.answered(look, leaseOf(leaseB, 2), scriptTime(11))
		h.heardLast(heardLost, leaseB)
	}
}

func TestLeaseRule5ALookGoesAgainOnceTheClaimInItsPlaceHasToWait(t *testing.T) {
	h := newHeldLease(t, 1)
	h.newRightsAt(7)
	now, beat := scriptTime(7), scriptTime(97)
	var look, claim uint64
	for step := 0; step < 60 && (look == 0 || h.tried(claim).order < h.tried(look).order); step++ {
		switch due := h.next(now, leaseMail{}); {
		case due.call.verb == "read":
			look = h.sent(due.call, 0, now)
		case due.call.verb == "claim":
			claim = h.sent(due.call, 0, now)
		case due.call.verb != "":
			t.Fatalf("a %q goes", due.call.verb)
		case !due.at.IsZero() && due.at.Before(beat):
			now = due.at
			h.waited(now)
		default:
			now, beat = beat, beat.Add(90*time.Second)
			h.beats(now)
		}
	}
	if look == 0 || h.tried(claim).order < h.tried(look).order {
		t.Fatalf("no claim goes after a look: look %d, claim %d", look, claim)
	}
	at := now.Add(100 * time.Millisecond)
	h.answered(claim, waitsFor(30*time.Minute), at)
	if due := h.next(at, leaseMail{}); due.call.verb != "read" && !(due.next.After(at) && due.next.Before(beat)) {
		t.Errorf("the claim has to wait and the look has no answer: a %q goes at %v, the next call is due at %v, and the next heartbeat comes at %v", due.call.verb, at.Sub(leaseStart), due.next.Sub(leaseStart), beat.Sub(leaseStart))
	}
}

func TestLeaseRule8TheHostHearsOfItsLossWhileItsClaimWaits(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(10))
	h.answered(h.goesAt(10, "claim"), waitsFor(30*time.Minute), scriptTime(10.25))
	h.superseeds(10.5)
	h.answered(h.goesAt(10.5, "read"), leaseOf(leaseMine, 1), scriptTime(10.75))
	h.answered(h.goesAt(10.75, "release"), leaseAnswer{result: "superseded"}, scriptTime(11))
	if due := h.dueAt(11); !due.at.Equal(scriptTime(15.5)) {
		t.Errorf("the host's word is due at %v", due.at.Sub(leaseStart))
	}
	h.waited(scriptTime(15.5))
	h.heardLast(heardLost, leaseHolder{})
	if !h.isWishOpen() {
		t.Error("the loss of the old hold ends the wish")
	}
}

func TestLeaseK22EleventhTheLookGoesBesideAHandBackWithoutAnAnswer(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(true, scriptTime(10))
	h.goesAt(10, "release")
	h.superseeds(10.5)
	h.goesAt(10.5, "read")
}

var leaseRestoreCases = []leaseScript{
	{"R11 the same epoch comes back while its release is on its way", "held", 90, "release@716 answers 721.3", "10 save, 716 host release, 717 restored", 3000, "held@1", "", "", ""},
	{"R11 control, the release is answered at once", "held", 90, "", "10 save, 716 host release, 717 restored", 3000, "held@1", "", "", ""},
	{"R11 control, nothing comes back", "held", 90, "release@716 answers 721.3", "716 host release", 3000, "held@1", "", "", ""},
	{"E6 a holder comes back with a lower epoch than ours", "none", 90, "claim@5 waits 30", "0 B takes, 0.3 save, 1 free, 2 host claim, 3 host release, 4 restored, 5 host claim, 6 host force, 10 free", 400, "held@2.2, held@43", "me", "1", ""},
	{"E6 control, no claim waits", "none", 90, "", "0 B takes, 0.3 save, 1 free, 2 host claim, 3 host release, 4 restored, 6 host force", 400, "held@2.2, held@6.4", "me", "1", ""},
	{"E6 control, nothing comes back", "none", 90, "claim@5 waits 30", "2 host claim, 3 host release, 4 B takes, 5 host claim, 6 host force, 10 free", 400, "held@2.2, held@43", "me", "2", ""},
}

func TestLeaseARestoreBeforeTheLastLook(t *testing.T) { playLeaseScripts(t, leaseRestoreCases) }

func TestLeaseA1ARefusedEpochIsReleasedThoughAReceiptIsOwed(t *testing.T) {
	h, owes := newHeldLease(t, 1), leaseMail{owed: true}
	h.isNotAllowed(h.changes, scriptTime(10))
	if due := h.next(scriptTime(10), owes); due.call.verb != "release" || due.call.epoch != 1 {
		t.Fatalf("with a receipt owed %+v", due)
	}
}

func TestLeaseA1TheClaimUnderNewRightsWaitsForNoLook(t *testing.T) {
	h := newHeldLease(t, 1)
	h.isNotAllowed(h.changes, scriptTime(10))
	went := h.goesAll(10)
	h.answered(went["read"], barredAnswer, scriptTime(10.25))
	if went["release"] == 0 {
		went = h.goesAll(10.25)
	}
	h.answered(went["release"], leaseAnswer{result: "superseded"}, scriptTime(10.5))
	h.newRightsAt(12)
	h.callAt(12, "claim")
}

func TestLeaseA1ATwinFromBeforeTheRefusalHoldsNoClaimBack(t *testing.T) {
	h := newHeldLease(t, 1)
	h.isNotAllowed(h.changes, scriptTime(10))
	h.answered(h.goesAll(10)["read"], leaseOf(leasePast, 2), scriptTime(10.25))
	h.claim(false, scriptTime(15))
	h.newRightsAt(16)
	h.answered(h.goesAt(16, "claim"), refusalBy(leaseMine), scriptTime(16.25))
	h.callAt(16.25, "claim")
}

func TestLeaseK2ThePauseStaysWhereTheClaimIsRefusedInTheOwnName(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), refusalBy(leasePast), scriptTime(0.25))
	h.heardLast(heardPending, leasePast)
	h.claim(false, scriptTime(2))
	h.answered(h.goesAt(2, "claim"), refusalBy(leaseMine), scriptTime(2.25))
	h.nextClaimAt(2.25, 7.25)
}

func TestLeaseTheOwnNameWaitsForNoLookOnANewConnection(t *testing.T) {
	h := newHeldLease(t, 1)
	h.endsAt(1, "superseded")
	h.goesAt(1, "read")
	h.claim(false, scriptTime(2.5))
	h.disconnects(scriptTime(2.75))
	h.connects(scriptTime(3))
	h.answered(h.goesAt(3, "claim"), refusalBy(leaseMine), scriptTime(3.25))
	h.callAt(3.25, "claim")
}

func TestLeaseAForceThatNamesAnEpochHasItsOwnAnswer(t *testing.T) {
	for _, isOlder := range []bool{true, false} {
		h := newLeaseHand(t)
		h.claim(true, scriptTime(1))
		look := h.goesAt(1, "read")
		h.answered(h.goesAt(6, "read"), leaseOf(leaseB, 5), scriptTime(6.25))
		claim := h.goesAt(6.25, "claim")
		if !isOlder {
			look = h.sent(leaseCall{verb: "read"}, 0, scriptTime(6.4))
		}
		if out := h.answered(look, leaseOf(leaseB, 7), scriptTime(6.5)); len(out.words) != 0 || !h.isWishOpen() {
			t.Fatalf("an older read %v: while the claim is on its way the host hears %+v", isOlder, out.words)
		}
		h.answered(claim, leaseHeldAnswer(8), scriptTime(6.75))
		h.heardLast(heardHeld, leaseHolder{})
	}
}

func TestLeaseE6AnOlderLookNamesTheHolderWhileTheForceWaits(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	older := h.goesAt(0, "read")
	h.answered(h.goesAt(5, "read"), leaseAnswer{result: "no_lease"}, scriptTime(5.25))
	h.answered(h.goesAt(5.25, "claim"), waitsFor(1800*time.Second), scriptTime(5.5))
	h.answered(older, leaseOf(leaseB, 5), scriptTime(6))
	if h.lease.heard.kind != heardNothing || !h.isWishOpen() {
		t.Fatalf("the claim may have won, and the host has heard %+v", h.lease.heard)
	}
	h.beats(scriptTime(90))
	h.answered(h.goesAt(90, "read"), leaseOf(leaseB, 5), scriptTime(90.25))
	h.heardLast(heardLost, leaseB)
	h.noClaimFrom(1806)
}

func TestLeaseRule10ARefusalByOneWhoGivesTheRoleUpHasAPause(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	h.answered(h.goesAt(0, "read"), leaseOf(leaseHolder{}, 1), scriptTime(0.25))
	h.answered(h.goesAt(0.25, "claim"), refusalAway(leaseB, false), scriptTime(0.5))
	claim := h.goesAt(0.5, "claim")
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(0.5)), awayOf(leaseB, 2, false), scriptTime(0.75))
	h.answered(claim, refusalBy(leaseB), scriptTime(1))
	h.nextClaimAt(1, 6)
}

func TestLeaseK2ALookAtARoleThatIsGivenUpKeepsItPending(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), refusalAway(leaseB, false), scriptTime(0.25))
	h.heardLast(heardPending, leaseB)
	claim := h.goesAt(5.25, "claim")
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(5.25)), awayOf(leaseB, 1, false), scriptTime(5.5))
	h.answered(claim, refusalBy(leaseB), scriptTime(5.75))
	h.nextClaimAt(5.75, 15.75)
}

func TestLeaseK2ARepeatFromBeforeTheHostHeardPendingLengthensNoWait(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	first := h.goesAt(0, "claim")
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(5)), leaseOf(leasePast, 3), scriptTime(5.25))
	repeat := h.goesAt(5.25, "claim")
	h.answered(first, leaseHeldAnswer(2), scriptTime(5.5))
	h.heardLast(heardPending, leasePast)
	h.answered(repeat, refusalBy(leasePast), scriptTime(5.75))
	h.nextClaimAt(5.75, 10.75)
}

func TestLeaseE5APendingRoleGoesOnBehindAThirdSession(t *testing.T) {
	for name, run := range map[string]struct {
		answer leaseAnswer
		word   leaseHeard
	}{
		"the third session has let it go": {leaseHeldAnswer(4), heardHeld},
		"the third session has it":        {refusalBy(leaseC), heardLost},
	} {
		for _, isAsked := range []bool{false, true} {
			h := newLeaseHand(t)
			var look uint64
			if !isAsked {
				look = h.sent(leaseCall{verb: "read"}, 0, scriptTime(0))
			}
			h.claim(false, scriptTime(6))
			h.answered(h.goesAt(6, "claim"), refusalBy(leasePast), scriptTime(6.25))
			h.heardLast(heardPending, leasePast)
			claim := h.goesAt(11.25, "claim")
			if isAsked {
				look = h.sent(leaseCall{verb: "read"}, 0, scriptTime(11.25))
			}
			h.answered(look, leaseOf(leaseC, 3), scriptTime(11.5))
			if out := h.answered(claim, refusalBy(leasePast), scriptTime(11.75)); len(out.words) != 0 || !h.isWishOpen() {
				t.Errorf("%s, asked since the word %t: nobody can say which came later, and the host hears %+v", name, isAsked, out.words)
				continue
			}
			next, at := h.nextClaim(11.75)
			h.answered(next, run.answer, scriptTime(at+0.25))
			if h.lease.heard.kind != run.word || h.isWishOpen() {
				t.Errorf("%s, asked since the word %t: the host has heard %+v", name, isAsked, h.lease.heard)
			}
		}
	}
}

func TestLeaseE5AHandBackThatIsOvertakenBringsAClaim(t *testing.T) {
	for name, asks := range map[string]func(h *leaseHand) (older, claim uint64, at float64){
		"the look went out first": func(h *leaseHand) (older, claim uint64, at float64) {
			older = h.sent(leaseCall{verb: "read"}, 0, scriptTime(0))
			h.claim(false, scriptTime(1))
			return older, h.goesAt(5, "claim"), 5
		},
		"the claim went out first": func(h *leaseHand) (older, claim uint64, at float64) {
			h.claim(false, scriptTime(0))
			claim = h.goesAt(0, "claim")
			return h.sent(leaseCall{verb: "read"}, 0, scriptTime(4)), claim, 4
		},
		"behind a superseded": func(h *leaseHand) (older, claim uint64, at float64) {
			h.claim(false, scriptTime(0))
			h.answered(h.goesAt(0, "claim"), leaseHeldAnswer(1), scriptTime(0.25))
			h.letsGo(true, scriptTime(1))
			h.answered(h.goesAt(1, "release"), leaseAnswer{result: "superseded"}, scriptTime(1.25))
			older = h.goesAt(1.25, "read")
			h.claim(false, scriptTime(1.5))
			h.waited(scriptTime(6.25))
			return older, h.goesAt(6.25, "claim"), 6.25
		},
	} {
		for _, isBack := range []bool{true, false} {
			h := newLeaseHand(t)
			older, claim, at := asks(h)
			h.answered(older, leaseOf(leaseB, 3), scriptTime(at+0.25))
			if out := h.answered(claim, refusalAway(leaseB, false), scriptTime(at+0.5)); len(out.words) != 0 || !h.isWishOpen() {
				t.Errorf("%s: nobody can say which came later, and the host hears %+v", name, out.words)
				continue
			}
			next := h.goesAt(at+0.5, "claim")
			if !isBack {
				h.answered(next, refusalBy(leaseB), scriptTime(at+0.75))
				h.heardLast(heardLost, leaseB)
				h.noClaimFrom(at + 0.75)
				continue
			}
			h.answered(next, refusalAway(leaseB, false), scriptTime(at+0.75))
			h.heardLast(heardPending, leaseB)
			h.nextClaimAt(at+0.75, at+5.75)
		}
	}
}

func TestLeaseAnOvertakenHandBackLeavesTheLaterLookItsAnswer(t *testing.T) {
	h := newLeaseHand(t)
	first := h.sent(leaseCall{verb: "read"}, 0, scriptTime(0))
	second := h.sent(leaseCall{verb: "read"}, 0, scriptTime(0.25))
	h.claim(false, scriptTime(5))
	claim := h.goesAt(5.25, "claim")
	h.answered(first, leaseOf(leaseB, 1), scriptTime(5.5))
	h.answered(claim, refusalAway(leaseB, false), scriptTime(5.75))
	next := h.goesAt(5.75, "claim")
	h.answered(second, leaseOf(leaseC, 1), scriptTime(6))
	if h.knows(leaseOther, 1); h.known.holder != leaseC {
		t.Fatalf("the library knows %+v", h.known.holder)
	}
	h.answered(next, refusalBy(leaseC), scriptTime(6.25))
	h.heardLast(heardLost, leaseC)
	h.noClaimFrom(6.25)
}

func TestLeaseAForceRefusedBehindAnOlderLookGoesOnSoftly(t *testing.T) {
	for _, isAway := range []bool{false, true} {
		h := newLeaseHand(t)
		older := h.sent(leaseCall{verb: "read"}, 0, scriptTime(0))
		h.claim(true, scriptTime(1))
		h.answered(h.goesAt(5, "read"), leaseOf(leaseB, 2), scriptTime(5.25))
		claim := h.goesAt(5.25, "claim")
		h.answered(older, leaseOf(leaseB, 3), scriptTime(5.5))
		if out := h.answered(claim, refusalAway(leaseB, isAway), scriptTime(5.75)); len(out.words) != 0 || !h.isWishOpen() {
			t.Errorf("away %t: the host hears %+v", isAway, out.words)
			continue
		}
		if call := h.callAt(5.75, "claim"); call.mode != native.RoleClaimModeSoft {
			t.Errorf("away %t: %+v goes", isAway, call)
		}
	}
}

func TestLeaseE3AWishWaitsForTheAnswerToItsLastClaim(t *testing.T) {
	pendingWithAClaimOut := func() (h *leaseHand, older, last uint64) {
		h = newLeaseHand(t)
		h.claim(false, scriptTime(0))
		older = h.goesAt(0, "claim")
		h.claim(false, scriptTime(5))
		h.answered(h.goesAt(5, "claim"), refusalBy(leasePast), scriptTime(5.25))
		h.heardLast(heardPending, leasePast)
		return h, older, h.goesAt(10.25, "claim")
	}
	for name, wait := range map[string]time.Duration{"it is on its way": 0, "it is told to wait": 2 * time.Minute} {
		h, older, last := pendingWithAClaimOut()
		if wait != 0 {
			h.answered(last, waitsFor(wait), scriptTime(10.375))
		}
		h.answered(older, leaseHeldAnswer(3), scriptTime(10.5))
		h.heardLast(heardHeld, leaseHolder{})
		h.endsAt(10.75, "superseded")
		h.goesAt(10.75, "read")
		h.waited(scriptTime(15.75))
		if h.heardLast(heardLost, leaseHolder{}); !h.isWishOpen() {
			t.Errorf("%s: a word without a name ends the wish", name)
			continue
		}
		if wait == 0 {
			h.answered(last, leaseHeldAnswer(4), scriptTime(16))
			h.heardLast(heardHeld, leaseHolder{})
		} else {
			h.callAt(10.375+wait.Seconds(), "claim")
		}
	}
	for _, at := range []float64{10.5, 20.5} {
		h, _, last := pendingWithAClaimOut()
		if out := h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(at)), leaseOf(leaseB, 4), scriptTime(at+0.25)); len(out.words) != 0 || !h.isWishOpen() {
			t.Fatalf("a look at %v ends the wish while its claim is out: %+v", at, out.words)
		}
		h.answered(last, refusalBy(leaseB), scriptTime(at+0.5))
		h.heardLast(heardLost, leaseB)
		h.noClaimFrom(at + 0.5)
	}
}

func TestLeaseRule15AClaimOfLongAgoCanStillWinBehindARefusal(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.goesAt(0, "claim")
	last := h.sent(leaseCall{verb: "claim", mode: "soft", word: h.word.number}, 0, scriptTime(1800))
	h.answered(last, refusalBy(leaseB), scriptTime(1800.25))
	h.heardLast(heardLost, leaseB)
	h.letsGo(false, scriptTime(1801))
	h.callAt(1801, "read")
}

func TestLeaseRule2ARefusalBesideAHoldThatCameSinceEndsNothing(t *testing.T) {
	refusals := map[string]leaseAnswer{"by one who hands it back": refusalAway(leaseB, false), "by another process": refusalBy(leasePast), "by one who keeps it": refusalBy(leaseB), "without a name": refusalBy(leaseHolder{})}
	for name, by := range refusals {
		for ended, isEnded := range map[string]bool{"never": false, "after the refusal": true, "before it": true} {
			for finds, run := range map[string]struct {
				answer leaseAnswer
				word   leaseHeard
				isOver bool
			}{
				"the hold stands":        {leaseHeldAnswer(1), heardHeld, true},
				"nobody had it":          {leaseHeldAnswer(4), heardHeld, true},
				"B hands it back":        {refusalAway(leaseB, false), heardPending, false},
				"B keeps it":             {refusalBy(leaseB), heardLost, true},
				"another process has it": {refusalBy(leasePast), heardPending, false},
			} {
				if isEnded && run.answer.epoch == 1 {
					continue
				}
				h := newLeaseHand(t)
				h.claim(false, scriptTime(0))
				older := h.goesAt(0, "claim")
				h.claim(false, scriptTime(5))
				claim := h.goesAt(5, "claim")
				h.answered(older, leaseHeldAnswer(1), scriptTime(5.25))
				h.heardLast(heardHeld, leaseHolder{})
				if ended == "before it" {
					h.endsAt(5.5, "superseded")
				}
				h.answered(claim, by, scriptTime(5.5))
				if ended == "after the refusal" {
					h.endsAt(5.5, "superseded")
				}
				if !h.isWishOpen() {
					t.Errorf("%s, %s, the hold ended %s: the refusal ends the wish", name, finds, ended)
					continue
				}
				if isEnded {
					h.goesAt(5.5, "read")
				}
				next, at := h.nextClaim(5.5)
				if at > 10.5 {
					t.Errorf("%s, %s, the hold ended %s: the claim goes at %v", name, finds, ended, at)
				}
				h.answered(next, run.answer, scriptTime(at+0.25))
				if h.lease.heard.kind != run.word || h.isWishOpen() == run.isOver {
					t.Errorf("%s, %s, the hold ended %s: the wish is open %t, and the host has heard %+v", name, finds, ended, h.isWishOpen(), h.lease.heard)
				}
			}
		}
	}
}

func TestLeaseK13ThirdAnOvertakenRefusalOfAnEarlierTryBringsNoRead(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	older := h.goesAt(0, "claim")
	h.claim(false, scriptTime(5))
	first := h.goesAt(5, "claim")
	last := h.goesAt(10, "claim")
	h.answered(older, leaseHeldAnswer(1), scriptTime(10.25))
	if out := h.answered(first, refusalBy(leaseB), scriptTime(10.5)); len(out.words) != 0 || !h.isWishOpen() {
		t.Fatalf("the host hears %+v", out.words)
	}
	if due := h.dueAt(10.5); due.call.verb != "" {
		t.Fatalf("while the last try is out a %q goes", due.call.verb)
	}
	h.answered(last, leaseHeldAnswer(1), scriptTime(10.75))
	if h.isWishOpen() || h.epoch() != 1 {
		t.Fatal("the last try is held, and the wish is open")
	}
}

func TestLeaseK2APendingRolePassesToOneWhoGivesItUp(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), refusalBy(leasePast), scriptTime(0.25))
	h.heardLast(heardPending, leasePast)
	h.answered(h.goesAt(5.25, "claim"), refusalAway(leaseB, false), scriptTime(5.5))
	if !h.isWishOpen() {
		t.Fatal("pending ends the wish")
	}
	next, at := h.nextClaim(5.5)
	h.answered(next, refusalAway(leaseB, false), scriptTime(at+0.25))
	h.heardLast(heardPending, leaseB)
	next, at = h.nextClaim(at + 0.25)
	h.answered(next, leaseHeldAnswer(4), scriptTime(at+0.25))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseARefusalWithoutANameEndsTheWish(t *testing.T) {
	for name, before := range map[string]func(h *leaseHand){
		"nobody is known":     func(h *leaseHand) {},
		"the role is pending": func(h *leaseHand) { h.answered(h.goesAt(5, "claim"), refusalBy(leasePast), scriptTime(5.25)) },
	} {
		h := newLeaseHand(t)
		h.claim(false, scriptTime(5))
		before(h)
		next, at := h.nextClaim(5.25)
		h.answered(next, refusalBy(leaseHolder{}), scriptTime(at+0.25))
		if h.isWishOpen() || h.lease.heard.kind != heardLost {
			t.Errorf("%s: the wish is open, and the host has heard %+v", name, h.lease.heard)
		}
		h.noClaimFrom(at + 0.25)
	}
}

func TestLeaseK2ARefusalBesideAnOldHoldIsPendingAlsoIfALookNamesTheHolder(t *testing.T) {
	for name, look := range map[string]leaseAnswer{"as one who keeps it": leaseOf(leaseB, 2), "as one who hands it back": awayOf(leaseB, 2, false)} {
		h := newLeaseHand(t)
		h.claim(false, scriptTime(0))
		older := h.goesAt(0, "claim")
		h.claim(false, scriptTime(5))
		claim := h.goesAt(5, "claim")
		h.answered(older, leaseHeldAnswer(1), scriptTime(5.25))
		h.answered(claim, refusalAway(leaseB, false), scriptTime(5.5))
		next := h.goesAt(5.5, "claim")
		h.endsAt(5.75, "superseded")
		h.answered(h.goesAt(5.75, "read"), look, scriptTime(6))
		if h.heardLast(heardLost, leaseB); !h.isWishOpen() {
			t.Errorf("%s: the word for the old hold ends the wish", name)
			continue
		}
		h.answered(next, refusalAway(leaseB, false), scriptTime(6.25))
		next, at := h.nextClaim(6.25)
		h.answered(next, refusalAway(leaseB, false), scriptTime(at+0.25))
		h.heardLast(heardPending, leaseB)
		next, at = h.nextClaim(at + 0.25)
		h.answered(next, leaseHeldAnswer(3), scriptTime(at+0.25))
		h.heardLast(heardHeld, leaseHolder{})
	}
}

func TestLeaseK4ALookAnswersOnlyTheNewestClaimOfAForce(t *testing.T) {
	for _, later := range []float64{1, 6} {
		playLookBehindAForce(t, later)
	}
}

func playLookBehindAForce(t *testing.T, later float64) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	h.blindAt(0, 0.25)
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(5.25)), leaseAnswer{result: "no_lease"}, scriptTime(5.5))
	soft, at := h.nextClaim(5.5)
	if call := h.tried(soft).call; call.mode != native.RoleClaimModeSoft {
		t.Fatalf("behind the look %+v goes", call)
	}
	if out := h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(at+later)), leaseOf(leaseB, 5), scriptTime(at+later+0.25)); len(out.words) != 0 || !h.isWishOpen() {
		t.Fatalf("while the soft claim is out the host hears %+v", out.words)
	}
	h.answered(soft, refusalBy(leaseB), scriptTime(at+later+0.5))
	h.heardLast(heardLost, leaseB)
	h.noClaimFrom(at + later + 0.5)
}

func TestLeaseAWaitOfAnEarlierTryLeavesTheWishToTheLastOne(t *testing.T) {
	playLeaseScripts(t, []leaseScript{
		{"the earlier try has to wait, and the last one wins", "held", 90, "claim@10 lost, claim@14-18 waits 120 answers 30, claim@20-29 arrives 29.5 answers 30.2", "9.9 B takes, 10 host claim, 10.1 push, 29.2 free", 200, "held@1, lost B@10.4, held@30.4", "me", "", "release 0"},
		{"S66 the earlier try has to wait, and a read goes out less than two seconds after the last one", "none", 90, "claim@82-84 waits 120 answers 89.6, claim@87-89.5 lost", "83 host claim, 85 B takes, 400 free", 900, "lost B@97", "", "", "claim 2"},
		{"S66b the same, and the other session lets go before the next read", "none", 90, "claim@82-84 waits 120 answers 89.6, claim@87-89.5 lost", "83 host claim, 85 B takes, 120 free", 900, "lost B@97", "", "", ""},
		{"S67 the same, and the last try was held behind the wait", "none", 90, "claim@82-84 waits 120 answers 89.6, claim@87-89.5 answers 95", "83 host claim, 89.55 B takes, 400 free", 900, "lost B@95.3", "", "", "claim 2"},
		{"S68 the same, and the read goes out seven seconds after the last try", "none", 90, "claim@77-79 waits 120 answers 84.6, claim@82-84.4 lost", "78 host claim, 80 B takes", 900, "lost B@180.3", "B", "", "claim 2"},
	})
	for name, run := range map[string]struct {
		answer leaseAnswer
		word   leaseHeard
		holder leaseHolder
	}{
		"another process has it": {refusalBy(leasePast), heardPending, leasePast},
		"it wins":                {leaseHeldAnswer(3), heardHeld, leaseHolder{}},
		"B has it":               {refusalBy(leaseB), heardLost, leaseB},
	} {
		h := newHeldLease(t, 1)
		h.claim(false, scriptTime(10))
		h.goesAt(10, "claim")
		h.endsAt(10.25, "superseded")
		h.answered(h.goesAt(10.25, "read"), leaseOf(leaseB, 2), scriptTime(10.5))
		h.heardLast(heardLost, leaseB)
		earlier, at := h.nextClaim(10.5)
		last, at := h.nextClaim(at)
		waits := at + 1 + 120
		h.answered(earlier, waitsFor(120*time.Second), scriptTime(at+1))
		if !h.isWishOpen() {
			t.Errorf("%s: the wait of an earlier try ends the wish", name)
			continue
		}
		h.answered(last, run.answer, scriptTime(at+2))
		h.heardLast(run.word, run.holder)
		for at += 2; at < waits; at++ {
			if due := h.dueAt(at); due.call.verb == "claim" {
				t.Errorf("%s: at %v a claim goes, and the service has said %v", name, at, waits)
			}
		}
		if due := h.dueAt(waits); (due.call.verb == "claim") != (run.word == heardPending) {
			t.Errorf("%s: after the wait %+v is due", name, due)
		}
	}
}

func TestLeaseAWaitOfTheLastTryLeavesTheWishToAnEarlierOne(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(10))
	h.goesAt(10, "claim")
	h.endsAt(10.25, "superseded")
	h.answered(h.goesAt(10.25, "read"), leaseOf(leaseB, 2), scriptTime(10.5))
	earlier, at := h.nextClaim(10.5)
	last, at := h.nextClaim(at)
	h.answered(last, waitsFor(1800*time.Second), scriptTime(at+1))
	if !h.isWishOpen() {
		t.Fatal("an earlier try can still win, and the wish is over")
	}
	h.answered(earlier, leaseHeldAnswer(3), scriptTime(at+2))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseAReadSettlesTheTriesOfAClaimThatHasToWait(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(10))
	h.goesAt(10, "claim")
	h.endsAt(10.25, "superseded")
	h.answered(h.goesAt(10.25, "read"), leaseOf(leaseB, 2), scriptTime(10.5))
	_, at := h.nextClaim(10.5)
	last, at := h.nextClaim(at)
	h.answered(last, waitsFor(1800*time.Second), scriptTime(at+1))
	h.beats(scriptTime(90))
	h.answered(h.goesAt(90, "read"), leaseOf(leaseB, 2), scriptTime(90.25))
	if h.isWishOpen() {
		t.Fatal("each try is settled, B keeps the role, and the wish is open")
	}
	h.heardLast(heardLost, leaseB)
	h.noClaimFrom(90.25)
}

func TestLeaseAWaitLeavesTheWishToATryThatNoReadHasSettled(t *testing.T) {
	for name, waitsFirst := range map[string]bool{"the wait comes first": true, "the read comes first": false} {
		h := newLeaseHand(t)
		h.tellsLost, h.wrong = true, func(what string) { t.Errorf("%s: %s", name, what) }
		h.claim(false, scriptTime(0))
		first := h.goesAt(0, "claim")
		second := h.goesAt(5, "claim")
		if waitsFirst {
			h.answered(first, waitsFor(120*time.Second), scriptTime(6))
		}
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(6.4)), leaseOf(leaseB, 2), scriptTime(6.6))
		if !waitsFirst {
			h.answered(first, waitsFor(120*time.Second), scriptTime(6.8))
		}
		if !h.isWishOpen() {
			t.Errorf("%s: the second try can still win, and the wish is over", name)
			continue
		}
		h.answered(second, leaseHeldAnswer(3), scriptTime(8))
		h.heardLast(heardHeld, leaseHolder{})
	}
}

func TestLeaseTheSlowLookFindsWhatALookBesideTheReleaseMissed(t *testing.T) {
	playLeaseScripts(t, []leaseScript{
		{"X1 a restore between the release and the last look", "held", 90, "release@714-715 lost, release@719-722 answers +1.2, read@720 answers +3", "3 save, 714.9 host release, 719.97 restored", 1500, "held@1", "", "", "release 3"},
		{"X2 the same with a hand-back", "held", 90, "release@714-715 lost, release@719-722 answers +1.2, read@720 answers +3", "3 save, 714.9 host back, 719.97 restored", 1500, "held@1", "me", "", "release 3"},
		{"X3 the lease is gone, and the restore brings it back", "held", 90, "release@714-715 lost, release@719-722 answers +1.2, read@720 answers +3", "3 save, 710 gone, 714.9 host release, 719.97 restored", 1500, "held@1", "", "", "release 3"},
		{"X4 the look was served before the release", "held", 90, "release@714-715 lost, release@719-722 arrives +0.5 answers +1.2, read@720 answers +3", "714.9 host release", 1500, "held@1", "", "", "exactly release 2"},
		{"X5 hours after the last claim", "held", 90, "release@7194-7195 lost, release@7199-7202 answers +1.2, read@7200 answers +3", "3 save, 7194.9 host release, 7199.97 restored", 8000, "held@1", "", "", "release 3"},
	})
	for _, word := range []string{"release", "back"} {
		for _, let := range []float64{714.6, 714.9} {
			for restored := 718.9; restored < 721.5; restored += 0.25 {
				for _, late := range []string{"", ", release@719-722 answers +1.2", ", release@719-722 answers +3.5"} {
					for _, look := range []string{"read@720 answers +0.4", "read@720 answers +2", "read@720 answers +4"} {
						s := leaseScript{starts: "held", beats: 90, calls: "release@713-716 lost, " + look + late, steps: fmt.Sprintf("3 save, %g host %s, %g restored", let, word, restored), until: restored + 420}
						p := playLeaseScript(t, s, 0)
						if p.isMine() && !p.held.handedBack {
							t.Fatalf("the role stays held for seven minutes: %+v\n%s", s, strings.Join(p.trace, "\n"))
						}
						if mode := map[string]string{"release": "release", "back": "hand_back"}[word]; slices.ContainsFunc(p.modes, func(m string) bool { return m != mode }) {
							t.Fatalf("the role is given up by %v, not by %s: %+v", p.modes, mode, s)
						}
						if !slices.Equal(p.heard, []string{"held"}) {
							t.Fatalf("the host has let the role go, and it hears %q: %+v", p.heard, s)
						}
					}
				}
			}
		}
	}
}

func TestLeaseOnlyARightReadEndsTheSecondWishBehindAnOlderClaim(t *testing.T) {
	for _, isRead := range []bool{true, false} {
		h := newLeaseHand(t)
		h.wrong = func(what string) { t.Errorf("a read has named the hold %v: %s", isRead, what) }
		h.claim(true, scriptTime(0))
		h.answered(h.goesAt(0, "read"), leaseOf(leaseHolder{}, 1), scriptTime(0.25))
		older := h.goesAt(0.25, "claim")
		h.claim(true, scriptTime(0.5))
		h.answered(older, leaseHeldAnswer(2), scriptTime(0.75))
		if isRead {
			h.answered(h.goesAt(0.75, "read"), leaseOf(leaseMine, 2), scriptTime(1))
		}
		h.mailEnds(leaseMailEnd{epoch: 2, rights: h.changes, result: "superseded", isPage: true}, scriptTime(1.25))
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(1.25)), awayOf(leaseB, 3, false), scriptTime(1.5))
		h.heardLast(heardLost, leaseB)
		if h.isWishOpen() == isRead {
			t.Errorf("a read has named the hold %v, and the wish is open %v", isRead, h.isWishOpen())
		}
		h.dueAt(1.5)
		if isRead {
			h.noClaimFrom(1.5)
			continue
		}
		h.goesAt(1.5, "claim")
	}
}

func TestLeaseASoftClaimGoesWithTheSlowReadThatStandsInForAForce(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	h.answered(h.blindAt(0, 0.25), refusalBy(leaseMine), scriptTime(0.5))
	look := h.goesAt(5.5, "read")
	for _, at := range []float64{10.5, 20.5, 40.5, 64.5, 88.5} {
		h.goesAt(at, "read")
	}
	h.answered(look, leaseAnswer{result: "no_lease"}, scriptTime(100))
	if call := h.callAt(100, "claim"); call.mode != native.RoleClaimModeSoft {
		t.Errorf("behind the read %+v goes", call)
	}
}

func TestLeaseAWaitLeavesTheWishToTheNextHeartbeat(t *testing.T) {
	for _, isOut := range []bool{false, true} {
		for _, isBack := range []bool{false, true} {
			h := newHeldLease(t, 1)
			h.tellsLost, h.wrong = true, func(what string) { t.Errorf("another try is out %v: %s", isOut, what) }
			h.claim(false, scriptTime(10))
			claim := h.goesAt(10, "claim")
			h.endsAt(10.25, "superseded")
			h.answered(h.goesAt(10.25, "read"), leaseOf(leaseB, 2), scriptTime(10.5))
			h.heardLast(heardLost, leaseB)
			at := 10.5
			if isOut {
				_, at = h.nextClaim(at)
			}
			h.answered(claim, waitsFor(2*time.Minute), scriptTime(at+0.25))
			if !h.isWishOpen() {
				t.Errorf("another try is out %v, and a wait ends the wish", isOut)
			}
			h.beats(scriptTime(90))
			look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(90))
			if !isBack {
				h.answered(look, leaseOf(leaseB, 2), scriptTime(90.25))
				h.noClaimFrom(90.25)
				continue
			}
			h.answered(look, awayOf(leaseB, 2, false), scriptTime(90.25))
			h.nextClaim(90.25)
		}
	}
}

func TestLeaseTheClaimBehindAnOvertakenHandBackDecides(t *testing.T) {
	for _, isBack := range []bool{true, false} {
		h := newLeaseHand(t)
		h.tellsLost, h.wrong = true, func(what string) { t.Errorf("B has handed it back since %v: %s", isBack, what) }
		h.claim(false, scriptTime(0))
		first := h.goesAt(0, "claim")
		look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(1))
		last, at := h.nextClaim(1)
		h.answered(look, leaseOf(leaseB, 1), scriptTime(at+0.25))
		h.answered(last, refusalAway(leaseB, false), scriptTime(at+0.5))
		h.answered(first, waitsFor(20*time.Second), scriptTime(at+0.75))
		if len(h.seen.answers) != 0 && h.known.who != leaseOther || h.known.epoch != 1 {
			t.Errorf("the refusal changes who has the role: %+v", h.known)
		}
		next, at := h.nextClaim(at + 0.75)
		if at < 25 {
			t.Errorf("the claim goes at %v, and it has to wait 20 seconds", at)
		}
		if isBack {
			h.answered(next, leaseHeldAnswer(2), scriptTime(at+0.25))
			h.heardLast(heardHeld, leaseHolder{})
			continue
		}
		h.answered(next, refusalBy(leaseB), scriptTime(at+0.25))
		h.heardLast(heardLost, leaseB)
		h.noClaimFrom(at + 0.25)
	}
}

func TestLeaseALateHandBackOpensNoWishAgain(t *testing.T) {
	h := newLeaseHand(t)
	h.tellsLost, h.wrong = true, func(what string) { t.Error(what) }
	h.claim(false, scriptTime(0))
	first := h.goesAt(0, "claim")
	h.answered(h.goesAt(5, "claim"), refusalBy(leaseB), scriptTime(5.25))
	h.heardLast(heardLost, leaseB)
	if out := h.answered(first, refusalAway(leaseB, false), scriptTime(9)); len(out.words) != 0 || h.isWishOpen() {
		t.Errorf("the slow refusal opens the wish again: %+v", out.words)
	}
	h.noClaimFrom(9)
}

func TestLeaseAHandBackCountsAgainstAReadWithoutIt(t *testing.T) {
	for name, run := range map[string]struct {
		look leaseAnswer
		word leaseHeard
		goes bool
	}{
		"B has handed it back":            {awayOf(leaseB, 1, false), heardPending, true},
		"nobody has it":                   {leaseOf(leaseHolder{}, 1), heardPending, true},
		"B has claimed it again since":    {leaseOf(leaseB, 2), heardLost, false},
		"B had it back before that claim": {leaseOf(leaseB, 1), heardLost, false},
	} {
		h := newLeaseHand(t)
		h.tellsLost, h.wrong = true, func(what string) { t.Errorf("%s: %s", name, what) }
		h.claim(false, scriptTime(0))
		first := h.goesAt(0, "claim")
		h.answered(h.goesAt(5, "claim"), refusalAway(leaseB, false), scriptTime(5.25))
		h.heardLast(heardPending, leaseB)
		look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(6))
		last, at := h.nextClaim(6)
		h.answered(look, leaseOf(leaseB, 1), scriptTime(at+5))
		h.answered(last, refusalAway(leaseB, false), scriptTime(at+5.25))
		h.answered(first, waitsFor(200*time.Second), scriptTime(at+5.5))
		if !h.isWishOpen() {
			t.Errorf("%s: a wait ends the wish, though B has handed the role back", name)
			continue
		}
		h.beats(scriptTime(90))
		h.answered(h.goesAt(90, "read"), run.look, scriptTime(90.25))
		if h.lease.heard.kind != run.word || h.isWishOpen() != run.goes {
			t.Errorf("%s: the host has heard %+v, and the wish is open %v", name, h.lease.heard, h.isWishOpen())
		}
		if !run.goes {
			h.noClaimFrom(90.25)
			continue
		}
		if due := h.dueAt(at + 5.5 + 199); due.call.verb == "claim" {
			t.Errorf("%s: a claim goes before its wait is over", name)
		}
		h.goesAt(at+5.5+200, "claim")
	}
}

func TestLeaseALaterReadThatSaysNobodyLeavesTheClaimsOut(t *testing.T) {
	for _, isLater := range []bool{true, false} {
		h := newLeaseHand(t)
		h.tellsLost, h.wrong = true, func(what string) { t.Errorf("a later read says nobody %v: %s", isLater, what) }
		h.claim(false, scriptTime(0))
		first := h.goesAt(0, "claim")
		second := h.goesAt(5, "claim")
		older := h.sent(leaseCall{verb: "read"}, 0, scriptTime(5))
		later := h.sent(leaseCall{verb: "read"}, 0, scriptTime(16))
		h.answered(first, waitsFor(1800*time.Second), scriptTime(16.1))
		if isLater {
			h.answered(later, leaseOf(leaseHolder{}, 1), scriptTime(16.2))
		}
		h.answered(older, leaseOf(leaseB, 2), scriptTime(16.4))
		if !h.isWishOpen() {
			t.Errorf("a later read says nobody %v, and the older one ends the wish", isLater)
		}
		h.answered(second, leaseHeldAnswer(3), scriptTime(17))
		h.heardLast(heardHeld, leaseHolder{})
	}
}

func TestLeaseNobodyAloneEndsNoWish(t *testing.T) {
	for name, wasHeld := range map[string]bool{"the session held nothing": false, "the hold is over": true} {
		h := newLeaseHand(t)
		if wasHeld {
			h = newHeldLease(t, 1)
		}
		h.tellsLost, h.wrong = true, func(what string) { t.Errorf("%s: %s", name, what) }
		h.claim(false, scriptTime(10))
		h.goesAt(10, "claim")
		if wasHeld {
			h.endsAt(10.25, "superseded")
		}
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(20.5)), leaseOf(leaseHolder{}, 2), scriptTime(20.75))
		if !h.isWishOpen() {
			t.Errorf("%s: a read says that nobody has the role, and the wish is over", name)
		}
		h.dueAt(20.75)
		claim, at := h.nextClaim(20.75)
		h.answered(claim, leaseHeldAnswer(3), scriptTime(at+0.25))
		h.heardLast(heardHeld, leaseHolder{})
	}
}

func TestLeaseALookGoesBehindADenialToo(t *testing.T) {
	const before = "3 save, 5 B takes, 6 push, 8 free, 9 host claim, "
	playLeaseScripts(t, []leaseScript{
		{"X6 the role is not allowed, and a restore comes before its release", "held", 90, "release@1200-1201 arrives 1203", before + "1200 page not_allowed, 1202 restored", 1750, "held@1, lost B@6.3, held@9.2, not_allowed@1200", "", "", "release 2"},
		{"X7 a look behind the slow release names the older epoch", "held", 90, "release@1250-1251 arrives 1251 answers +12, release@1254-1257 lost", before + "1250 page not_allowed, 1258 restored", 1750, "held@1, lost B@6.3, held@9.2, not_allowed@1250", "", "", "release 3"},
	})
}

func TestLeaseADeniedHostHearsNothingOfTheLossBehindIt(t *testing.T) {
	const before = "3 save, 5 B takes, 6 push, 8 free, 9 host claim, 1200 page not_allowed, "
	const heard = "held@1, lost B@6.3, held@9.2, not_allowed@1200"
	playLeaseScripts(t, []leaseScript{
		{"X8 the read behind the superseded has no answer for a minute", "held", 90, "release@1200-1201 arrives 1203, read@1203-1260 lost", before + "1202 restored", 1600, heard, "", "", "release 2"},
		{"X9 the read names another session", "held", 90, "release@1200-1201 arrives 1203", before + "1202 C takes", 1600, heard, "C", "", "release 1"},
		{"X10 the read says that the lease is gone", "held", 90, "release@1200-1201 arrives 1203", before + "1202 gone", 1600, heard, "", "", "release 1"},
	})
}

func TestLeaseAHeartbeatFindsAnOlderLeaseBehindAClaimAgain(t *testing.T) {
	const before = "3 save, 5 B takes, 6 push, 8 free, 9 host claim, 250 gone, "
	const calls = "release@250-251 answers +61, release@254-312 lost"
	const heard = "held@1, lost B@6.3, held@9.2"
	playLeaseScripts(t, []leaseScript{
		{"X11 a look names the older epoch before the release is answered", "held", 90, calls, before + "250.01 host release, 260 restored", 600, heard, "", "", ""},
		{"X12 the look behind a denial has ended the hold, and the heartbeat's releases at once", "held", 90, calls, before + "250.01 page not_allowed, 260 restored", 600, heard + ", not_allowed@250.1", "", "", ""},
	})
}

func TestLeaseALookBehindTheLastRefusalLeavesTheWishToAnOpenClaim(t *testing.T) {
	back := refusalAway(leaseB, false)
	for _, c := range []struct {
		name  string
		plays func(h *leaseHand) (open uint64)
	}{
		{"the look went out before the refusal that shows the role as handed back", func(h *leaseHand) uint64 {
			open := h.goesAt(10, "claim")
			look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(10.25))
			h.answered(h.goesAt(15.25, "claim"), back, scriptTime(15.5))
			h.answered(look, leaseOf(leaseB, 2), scriptTime(16))
			return open
		}},
		{"no claim waits any more, and only the refusal keeps the wish open", func(h *leaseHand) uint64 {
			first := h.goesAt(10, "claim")
			h.answered(first, leaseAnswer{result: "unavailable"}, scriptTime(10.2))
			look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(10.25))
			claim, at := h.nextClaim(10.25)
			h.answered(claim, back, scriptTime(at+0.25))
			h.answered(look, leaseOf(leaseB, 2), scriptTime(at+0.5))
			return claim
		}},
		{"the look went out after it, less than a second behind the open claim", func(h *leaseHand) uint64 {
			open := h.goesAt(10, "claim")
			h.disconnects(scriptTime(10.25))
			h.connects(scriptTime(10.5))
			h.answered(h.goesAt(10.5, "claim"), back, scriptTime(10.75))
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(10.75)), leaseOf(leaseB, 2), scriptTime(11))
			return open
		}},
		{"a third claim that has to wait has gone behind the refusal", func(h *leaseHand) uint64 {
			h.answered(h.goesAt(10, "claim"), leaseAnswer{result: "unavailable"}, scriptTime(10.2))
			look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(10.25))
			second, at := h.nextClaim(10.25)
			h.answered(second, back, scriptTime(at+0.25))
			third, at := h.nextClaim(at + 0.25)
			h.answered(third, waitsFor(time.Minute), scriptTime(at+0.25))
			h.answered(look, leaseOf(leaseB, 2), scriptTime(at+1))
			return second
		}},
		{"the refusal is that of an earlier try, and the last one has to wait", func(h *leaseHand) uint64 {
			h.answered(h.goesAt(10, "claim"), leaseAnswer{result: "unavailable"}, scriptTime(10.2))
			look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(10.25))
			second, at := h.nextClaim(10.25)
			third, at := h.nextClaim(at)
			h.answered(second, back, scriptTime(at+0.25))
			h.answered(third, waitsFor(time.Minute), scriptTime(at+0.5))
			h.answered(look, leaseOf(leaseB, 2), scriptTime(at+1))
			return second
		}},
		{"the look names a session that had the role before the one that handed it back", func(h *leaseHand) uint64 {
			h.answered(h.goesAt(10, "claim"), leaseAnswer{result: "unavailable"}, scriptTime(10.2))
			look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(10.25))
			second, at := h.nextClaim(10.25)
			h.answered(second, back, scriptTime(at+0.25))
			h.answered(look, leaseOf(leaseC, 1), scriptTime(at+1))
			return second
		}},
		{"the look went out between the claim and its refusal", func(h *leaseHand) uint64 {
			first := h.goesAt(10, "claim")
			second, at := h.nextClaim(10)
			look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(at))
			h.answered(second, waitsFor(time.Minute), scriptTime(at+0.25))
			h.answered(first, back, scriptTime(at+0.5))
			h.answered(look, leaseOf(leaseB, 2), scriptTime(at+0.75))
			return first
		}},
		{"the refusal names another process of the session", func(h *leaseHand) uint64 {
			h.answered(h.goesAt(10, "claim"), leaseAnswer{result: "unavailable"}, scriptTime(10.2))
			look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(10.25))
			second, at := h.nextClaim(10.25)
			h.answered(second, refusalBy(leasePast), scriptTime(at+0.25))
			h.answered(look, leaseOf(leaseC, 1), scriptTime(at+1))
			return second
		}},
		{"the last refusal is overtaken by a higher epoch", func(h *leaseHand) uint64 {
			open := h.goesAt(10, "claim")
			h.disconnects(scriptTime(10.25))
			h.connects(scriptTime(10.5))
			last := h.goesAt(10.5, "claim")
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(10.6)), leaseOf(leaseC, 2), scriptTime(10.7))
			h.answered(last, refusalBy(leaseB), scriptTime(10.8))
			return open
		}},
		{"nobody can say who has the role", func(h *leaseHand) uint64 {
			old := h.goesAt(10, "claim")
			h.claim(false, scriptTime(10.5))
			open, at := h.nextClaim(10.5)
			last, at := h.nextClaim(at)
			h.answered(last, refusalBy(leasePast), scriptTime(at+0.25))
			h.answered(old, leaseHeldAnswer(1), scriptTime(at+0.5))
			h.endsAt(at+0.75, "superseded")
			h.waited(scriptTime(at + 5.75))
			return open
		}},
	} {
		h := newLeaseHand(t)
		h.tellsLost, h.wrong = true, func(what string) { t.Errorf("%s: %s", c.name, what) }
		h.claim(false, scriptTime(10))
		if open := c.plays(h); !h.isWishOpen() {
			t.Errorf("%s: claim %d can still win, and the wish is over", c.name, open)
		}
		claimed := h.claimed
		if h.servesUntil(40, 400, nil); h.claimed == claimed {
			t.Errorf("%s: no claim goes again", c.name)
		}
	}
}

func TestLeaseARepeatThatWinsBehindAGrantedWishIsReleased(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(10))
	first, second := h.goesAt(10, "claim"), h.goesAt(15, "claim")
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(15.25)), leaseOf(leaseB, 2), scriptTime(15.5))
	if !h.isWishOpen() {
		t.Fatal("the read ends the wish, and both tries can still win")
	}
	h.answered(first, leaseHeldAnswer(1), scriptTime(16))
	h.heardLast(heardLost, leaseB)
	if h.isWishOpen() {
		t.Fatal("the late held has answered the wish, and it is still open")
	}
	h.answered(second, leaseHeldAnswer(3), scriptTime(40))
	if went := h.goesAll(40); went["release"] == 0 || h.tried(went["release"]).call.epoch != 3 {
		t.Fatalf("the epoch that the repeat has won is not released: %v", went)
	}
	h.heardLast(heardLost, leaseB)
	h.noClaimFrom(40)
}

func TestLeaseAHandBackOutweighsALookFromBeforeIt(t *testing.T) {
	playLeaseScripts(t, []leaseScript{
		{"S76 the look behind a superseded is slow, and its answer comes behind the refusal that shows the hand-back", "held", 90, "claim@13.3-13.6 lost, read@13.5-14 answers 19.05, read@18-40 lost", "13.3 B takes, 13.4 host claim, 13.6 push, 14.5 handed back", 420, "held@1, lost@18.8, pending@19.3, held@375", "me", "", ""},
	})
}

func TestLeaseALookThatCrossesAHandBackKeepsThePauses(t *testing.T) {
	plays := func(crosses bool) (at []float64) {
		h := newLeaseHand(t)
		h.claim(false, scriptTime(10))
		claim, now := h.nextClaim(10)
		for range 9 {
			at = append(at, now)
			look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(now))
			h.answered(claim, refusalAway(leaseB, false), scriptTime(now+0.25))
			if crosses {
				h.answered(look, leaseOf(leaseB, 2), scriptTime(now+0.5))
			}
			if !h.isWishOpen() {
				t.Fatalf("after %v the wish is over", at)
			}
			next := h.dueAt(now + 0.5)
			for next.call.verb == "read" {
				h.sent(next.call, 0, scriptTime(now+0.5))
				next = h.dueAt(now + 0.5)
			}
			if next.call.verb != "" {
				t.Fatalf("after %v a %s goes at once", at, next.call.verb)
			}
			claim, now = h.nextClaim(now + 0.5)
		}
		return at
	}
	for _, crosses := range []bool{false, true} {
		at := plays(crosses)
		for i, least := range []float64{5, 10, 20, 40, 60, 60, 60, 60} {
			if got := at[i+1] - at[i]; got < least || got > least*1.25+1 {
				t.Errorf("a look crosses %v: the claims go at %v, and pause %d is %v and not %v", crosses, at, i+1, got, least)
			}
		}
	}
}

func TestLeaseALookBehindTheHandBackEndsAWishWhoseClaimHasToWait(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(10))
	look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(10.25))
	first, at := h.nextClaim(10.25)
	h.answered(first, refusalAway(leaseB, false), scriptTime(at+0.25))
	second, at := h.nextClaim(at + 0.25)
	h.answered(second, waitsFor(30*time.Minute), scriptTime(at+0.25))
	h.answered(look, leaseOf(leaseB, 2), scriptTime(at+1))
	if !h.isWishOpen() {
		t.Fatal("the look from before the refusal ends the wish")
	}
	h.heardLast(heardPending, leaseB)
	h.beats(scriptTime(100))
	h.answered(h.goesAt(100, "read"), leaseOf(leaseB, 2), scriptTime(100.25))
	h.heardLast(heardLost, leaseB)
	if h.isWishOpen() {
		t.Fatal("the look from behind the refusal does not end the wish")
	}
}

func TestLeaseALeaseThatGoesBackToAnOlderValue(t *testing.T) {
	const two = "3 save older, 5 B takes, 6 push, 8 free, 9 host claim, 12 save, 15 C takes, 16 push, 18 free, 19 host claim, 95 restored, 95.1 push, 95.2 host claim, 97 goes older"
	const heard = "held@1, lost B@6.3, held@9.2, lost C@16.3, held@19.2"
	playLeaseScripts(t, []leaseScript{
		{"A the done of a release comes late beside the last look", "held", 90, "release@714-715 answers +5.5, release@719-731 lost, read@720 answers +0.4", "3 save, 714.5 host release, 717 restored", 1300, "held@1", "", "", ""},
		{"B it goes back twice, and the first release is lost", "held", 90, "release@95-97 lost", two, 400, heard + ", lost@101, held@400", "me", "", ""},
		{"B it goes back twice, and the answers to the releases are lost", "held", 90, "release@95-106 unheard", two, 400, heard + ", lost@101, held@400", "me", "", ""},
	})
}

func TestLeaseALookTellsThatALostRoleIsPending(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	older := h.goesAt(0, "claim")
	h.claim(false, scriptTime(1))
	claim := h.goesAt(5, "claim")
	h.answered(older, leaseHeldAnswer(1), scriptTime(5.25))
	h.answered(claim, refusalBy(leasePast), scriptTime(5.5))
	h.endsAt(5.75, "superseded")
	h.goesAt(5.75, "read")
	h.waited(scriptTime(10.75))
	h.heardLast(heardLost, leaseHolder{})
	if !h.isWishOpen() {
		t.Fatal("the loss of the old hold ends the wish")
	}
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(90)), leaseOf(leasePast, 2), scriptTime(90.25))
	h.heardLast(heardPending, leasePast)
}

func TestLeaseAnOvertakenForceRefusedWithoutANameGoesOnSoftly(t *testing.T) {
	for _, isNamed := range []bool{false, true} {
		h := newLeaseHand(t)
		h.claim(true, scriptTime(0))
		first := h.goesAt(0, "read")
		h.claim(true, scriptTime(1))
		h.answered(h.goesAt(5, "read"), leaseOf(leaseC, 1), scriptTime(5.25))
		force := h.goesAt(5.25, "claim")
		h.answered(first, leaseOf(leaseB, 2), scriptTime(6.25))
		if isNamed {
			h.answered(force, refusalBy(leaseB), scriptTime(6.5))
			h.heardLast(heardLost, leaseB)
			h.noClaimFrom(6.5)
			continue
		}
		h.answered(force, refusalBy(leaseHolder{}), scriptTime(6.5))
		if call := h.callAt(6.5, "claim"); call.mode != "soft" || call.word != h.word.number {
			t.Fatalf("behind the refusal %+v goes", call)
		}
	}
}

func TestLeaseTheLastSessionIsPendingOnceTheRoleWasHeld(t *testing.T) {
	h := newHeldLease(t, 1)
	h.previous = leaseLast.session
	h.endsAt(10, "superseded")
	h.answered(h.goesAt(10, "read"), leaseOf(leaseLast, 2), scriptTime(10.25))
	h.heardLast(heardLost, leaseLast)
	h.claim(false, scriptTime(20))
	h.answered(h.goesAt(20, "claim"), refusalAway(leaseLast, false), scriptTime(20.25))
	h.heardLast(heardPending, leaseLast)
	h.nextClaimAt(20.25, 25.25)
}

func TestLeaseARoleThatNobodyWantsIsLookedAtEachFiveMinutes(t *testing.T) {
	for _, c := range []struct {
		name, calls, steps, heard string
		at                        []float64
	}{
		{"let go", "", "5 host release", "held", []float64{1080, 1440, 1800}},
		{"handed back", "", "5 host back", "held", []float64{1080, 1440, 1800}},
		{"lost, and the holder changes", "", "5 B takes, 5 push, 1000 C takes, 1300 D takes", "held lost B", []float64{1080, 1440, 1800}},
		{"denied", "", "5 page not_allowed, 1000 C takes", "held not_allowed", []float64{1080, 1440, 1800}},
		{"the look says that the role is denied", "", "5 host release, 6 B takes, 800 hides", "held", []float64{1080, 1440, 1800}},
		{"a look has no answer", "read@1080-1180 lost", "5 host release", "held", []float64{1080, 1170, 1260, 1620}},
		{"a look has to wait", "read@1080 waits 100", "5 host release", "held", []float64{1080, 1180.1, 1530, 1890}},
		{"the host asks again", "", "5 host release, 900 host claim, 1300 host release", "held held", nil},
	} {
		p := playLeaseScript(t, leaseScript{starts: "held", beats: 90, calls: c.calls, steps: c.steps, until: 1900}, 0)
		if got := strings.Join(p.heard, " "); got != c.heard {
			t.Errorf("%s: the host hears %q", c.name, got)
		}
		var at []float64
		for _, went := range p.sentAt["read"] {
			if seconds := went.Sub(leaseStart).Seconds(); seconds > 721 {
				at = append(at, seconds)
			}
		}
		if c.at != nil && !slices.Equal(at, c.at) {
			t.Errorf("%s: the looks go at %v, not at %v", c.name, at, c.at)
		}
	}
	h := newLeaseHand(t)
	h.beats(scriptTime(5000))
	if due := h.dueAt(5000); due.call.verb != "" {
		t.Errorf("a role that was never claimed is looked at: %+v", due.call)
	}
}

func TestLeaseAnOlderLeaseIsGivenBackWheneverItComes(t *testing.T) {
	for name, how := range map[string]string{
		"let go": "%g host release", "handed back": "%g host back", "denied": "%g page not_allowed", "lost": "%g C takes, %[1]g push",
	} {
		for _, before := range []string{"3 save, ", "3 save, 5 B takes, 6 push, 8 free, 9 host claim, "} {
			for _, at := range []float64{100, 1200} {
				for _, after := range []float64{0.5, 3, 30, 100, 780, 3600, 10800} {
					for _, faults := range []string{"", "release@%g-%g answers +6", "release@%g-%g lost", "read@%g-%g lost"} {
						s := leaseScript{starts: "held", beats: 90, until: at + after + 420}
						s.steps = before + fmt.Sprintf(how, at) + fmt.Sprintf(", %g restored", at+after)
						if faults != "" {
							s.calls = fmt.Sprintf(faults, at-1, at+20)
						}
						p := playLeaseScript(t, s, 0)
						if p.isMine() && !p.held.handedBack {
							t.Fatalf("%s: the older lease is held seven minutes after it came back: %+v\n%s", name, s, strings.Join(p.trace, "\n"))
						}
					}
				}
			}
		}
	}
}

func TestLeaseALookGoesBehindADenialInItsPlace(t *testing.T) {
	h := newHeldLease(t, 1)
	h.isNotAllowed(h.changes, scriptTime(10))
	went := h.goesAll(10)
	h.answered(went["read"], leaseOf(leaseMine, 1), scriptTime(10.25))
	if went["release"] == 0 {
		went = h.goesAll(10.25)
	}
	h.answered(went["release"], leaseAnswer{result: "superseded"}, scriptTime(10.5))
	at := scriptTime(10.5)
	if due := h.next(at, leaseMail{}); due.call.verb == "" && !due.at.IsZero() {
		at = due.at
	}
	if due := h.next(at, leaseMail{}); due.call.verb != "read" || at.After(scriptTime(16)) {
		t.Errorf("the epoch is superseded, and at %v %+v goes to ask who has the role", at.Sub(leaseStart), due.call)
	}
}

func TestLeaseALostRoleIsPendingWithTheReadThatNamesTheProcess(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(10))
	h.goesAt(10, "claim")
	h.endsAt(11, "superseded")
	h.goesAt(11, "read")
	h.waited(scriptTime(16))
	h.heardLast(heardLost, leaseHolder{})
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(17)), leaseOf(leasePast, 2), scriptTime(17.25))
	h.heardLast(heardPending, leasePast)
	if !h.isWishOpen() {
		t.Error("another process of the session ends the wish")
	}
}

var (
	leaseNone    = leaseAnswer{result: "no_lease"}
	leaseUnnamed = refusalBy(leaseHolder{})
)

func (h *leaseHand) unnamedAt(asked, answered float64) {
	h.t.Helper()
	h.answered(h.goesAt(asked, "read"), leaseNone, scriptTime(answered))
	h.answered(h.goesAt(answered, "claim"), leaseUnnamed, scriptTime(answered))
}

func (h *leaseHand) blindAt(asked, answered float64) uint64 {
	h.t.Helper()
	h.unnamedAt(asked, answered)
	number := h.goesAt(answered, "claim")
	if call := h.tried(number).call; call.mode != "hard" || call.seen != 0 {
		h.t.Fatalf("after the refusal without a name %+v goes", call)
	}
	return number
}

func TestLeaseK4AWordByForceThatFindsNobodyClaimsSoftlyFirst(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	h.answered(h.goesAt(0, "read"), leaseNone, scriptTime(0.25))
	claim := h.goesAt(0.25, "claim")
	if call := h.tried(claim).call; call.mode != "soft" || call.word != h.word.number {
		t.Fatalf("after no_lease %+v goes", call)
	}
	h.answered(claim, refusalBy(leaseB), scriptTime(0.5))
	h.heardLast(heardLost, leaseB)
	h.noClaimFrom(0.5)
}

func TestLeaseK4EleventhAHolderWithoutANameGivesWayToOneClaimByForce(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	force := h.blindAt(0, 0.25)
	h.heardLast(heardNothing, leaseHolder{})
	h.answered(force, leaseHeldAnswer(7), scriptTime(0.5))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseK4EleventhAnEpochWithoutAnAnswerLetsNoSecondForceFollowALostOne(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	h.blindAt(0, 0.25)
	h.answered(h.goesAt(5.25, "read"), leaseAnswer{result: "unavailable", wait: 5 * time.Second, epoch: 7}, scriptTime(5.5))
	claim, _ := h.nextClaim(5.5)
	if call := h.tried(claim).call; call.mode != "soft" {
		t.Errorf("after a claim by force whose answer was lost %+v goes for the holder of 7", call)
	}
}

func TestLeaseK4EleventhAForceThatCannotGoAtOnceLooksAgain(t *testing.T) {
	for name, run := range map[string]struct {
		look leaseAnswer
		word leaseHeard
		goes string
	}{
		"and finds nobody":                      {leaseNone, heardNothing, "soft"},
		"and finds the session that has it":     {leaseOf(leaseB, 5), heardLost, ""},
		"and finds one that has gone":           {awayOf(leaseB, 5, true), heardNothing, "soft"},
		"and finds one that hands it back":      {awayOf(leaseB, 5, false), heardNothing, "soft"},
		"and finds another process":             {leaseOf(leasePast, 5), heardPending, "soft"},
		"and finds a role that was let go":      {leaseOf(leaseHolder{}, 5), heardNothing, "hard"},
		"and nobody can say if the holder runs": {leaseAnswer{result: "unavailable", wait: 2 * time.Minute, epoch: 5}, heardNothing, "hard"},
	} {
		h := newLeaseHand(t)
		h.claim(true, scriptTime(0))
		h.unnamedAt(0, 0.25)
		h.disconnects(scriptTime(0.5))
		h.connects(scriptTime(1))
		h.answered(h.goesAt(1, "read"), run.look, scriptTime(7))
		if h.lease.heard.kind != run.word {
			t.Errorf("a look goes again %s: the host has heard %+v", name, h.lease.heard)
		}
		if run.goes == "" {
			h.noClaimFrom(7)
			continue
		}
		claim, _ := h.nextClaim(7)
		if call := h.tried(claim).call; call.mode != run.goes || call.mode == "hard" && call.seen != 5 {
			t.Errorf("a look goes again %s: then %+v goes", name, call)
		}
	}
}

func TestLeaseK4ASoftClaimThatNamesAHolderLetsNoForceFollow(t *testing.T) {
	for name, refusal := range map[string]leaseAnswer{
		"another process of the session": refusalBy(leasePast),
		"a session that hands it back":   refusalAway(leaseB, false),
	} {
		h := newLeaseHand(t)
		h.claim(true, scriptTime(0))
		h.answered(h.goesAt(0, "read"), leaseNone, scriptTime(0.25))
		h.answered(h.goesAt(0.25, "claim"), refusal, scriptTime(3))
		h.heardLast(heardPending, refusal.holder)
		claim, at := h.nextClaim(3)
		h.answered(claim, leaseUnnamed, scriptTime(at+0.25))
		if h.heard.kind != heardLost || h.heard.holder != (leaseHolder{}) {
			t.Errorf("%s had the role, and then one without a name: the host has heard %+v", name, h.heard)
		}
		if due := h.dueAt(at + 0.25); due.call.verb == "claim" {
			t.Errorf("%s had the role, and then one without a name: %+v goes", name, due.call)
		}
	}
}

func TestLeaseK4EleventhAForceThatAPauseHoldsLooksAgain(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	now, claims := 0.0, 0
	for claims < 3 {
		due := h.dueAt(now)
		if due.call.verb == "" {
			now = due.at.Sub(leaseStart).Seconds()
			h.waited(due.at)
			continue
		}
		number := h.sent(due.call, 0, scriptTime(now))
		switch {
		case due.call.verb == "read":
			h.answered(number, leaseNone, scriptTime(now))
		case due.call.mode == "soft":
			if claims++; claims == 3 {
				h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(now+0.5)), leaseNone, scriptTime(now+1))
				now += 2
			}
			h.answered(number, leaseUnnamed, scriptTime(now))
		}
	}
	h.answered(h.goesAt(now, "read"), leaseOf(leaseB, 5), scriptTime(now+0.25))
	h.heardLast(heardLost, leaseB)
	h.noClaimFrom(now + 0.25)
}

func TestLeaseK4EleventhTheRoundsOfALostForceKeepTheirPauses(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	var rounds []float64
	isRefused := false
	for now := 0.0; now < 600; {
		due := h.dueAt(now)
		if due.call.verb == "" {
			now = due.at.Sub(leaseStart).Seconds()
			h.waited(due.at)
			continue
		}
		number := h.sent(due.call, 0, scriptTime(now))
		switch {
		case due.call.verb == "read":
			h.answered(number, leaseNone, scriptTime(now))
		case due.call.mode == "soft":
			h.answered(number, leaseUnnamed, scriptTime(now))
			rounds, isRefused = append(rounds, now), true
		case !isRefused || due.call.seen != 0:
			t.Fatalf("at %v %+v goes, and no claim has just been refused without a name", now, due.call)
		default:
			isRefused = false
		}
	}
	if want := []float64{0, 5, 15, 30, 55, 100, 165, 230, 295, 360, 425, 490, 555}; !slices.Equal(rounds, want) {
		t.Errorf("the rounds begin at %v, not at %v", rounds, want)
	}
}

func TestLeaseK25AnEpochWithoutAnAnswerLetsTheForceGoAtOnce(t *testing.T) {
	named, unnamed := leaseAnswer{result: "unavailable", wait: 2 * time.Minute, epoch: 7}, waitsFor(2*time.Minute)
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	h.answered(h.goesAt(0, "read"), named, scriptTime(0.25))
	h.heardLast(heardNothing, leaseHolder{})
	claim := h.goesAt(0.25, "claim")
	if call := h.tried(claim).call; call.mode != "hard" || call.seen != 7 {
		t.Fatalf("%+v goes for the holder of 7", call)
	}
	h.answered(claim, refusalBy(leaseC), scriptTime(0.5))
	h.heardLast(heardLost, leaseC)
	h.noClaimFrom(0.5)

	h = newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), waitsFor(3*time.Minute), scriptTime(0.25))
	h.beats(scriptTime(90))
	h.answered(h.goesAt(90, "read"), named, scriptTime(90.25))
	h.heardLast(heardNothing, leaseHolder{})
	if call := h.tried(h.goesAt(180.25, "claim")).call; call.mode != "soft" {
		t.Errorf("%+v goes for a soft wish", call)
	}

	h = newLeaseHand(t)
	h.claim(true, scriptTime(0))
	h.answered(h.goesAt(0, "read"), unnamed, scriptTime(0.25))
	if due := h.dueAt(0.25); due.call.verb != "" || !due.at.Equal(scriptTime(120.25)) {
		t.Errorf("without an epoch %+v goes", due)
	}
	h.answered(h.goesAt(120.25, "read"), leaseOf(leaseB, 7), scriptTime(120.5))
	if call := h.callAt(120.5, "claim"); call.mode != "hard" || call.seen != 7 {
		t.Errorf("%+v goes once a look names the holder", call)
	}
}

func TestLeaseK25TheEpochOfAnOlderQuestionLetsNoForceGo(t *testing.T) {
	for name, plays := range map[string]func(h *leaseHand) (read uint64){
		"from before the word": func(h *leaseHand) uint64 {
			read := h.goesAt(0, "read")
			h.claim(true, scriptTime(1))
			return read
		},
		"from before a higher epoch was known": func(h *leaseHand) uint64 {
			read := h.goesAt(0, "read")
			h.answered(h.sent(leaseCall{verb: "claim", mode: "soft"}, 0, scriptTime(1)), leaseHeldAnswer(9), scriptTime(1.25))
			h.endsAt(1.5, "superseded")
			return read
		},
		"from before the claim that named no epoch": func(h *leaseHand) uint64 {
			read := h.goesAt(0, "read")
			h.answered(h.goesAt(5, "read"), leaseNone, scriptTime(5.25))
			h.answered(h.goesAt(5.25, "claim"), leaseUnnamed, scriptTime(5.5))
			h.goesAt(5.5, "claim")
			return read
		},
	} {
		h := newLeaseHand(t)
		h.claim(true, scriptTime(0))
		h.answered(plays(h), leaseAnswer{result: "unavailable", wait: time.Second, epoch: 7}, scriptTime(6))
		if f := h.found(); f.epoch != 0 {
			t.Errorf("%s: the claim by force names %d", name, f.epoch)
		}
	}
}

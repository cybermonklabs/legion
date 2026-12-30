package nativeclient

import (
	"testing"
	"time"
)

var (
	barredAnswer = leaseAnswer{result: "not_allowed"}
	barredClaim  = leaseAnswer{result: "refused", reason: "not_allowed"}
)

func (h *leaseHand) goesAll(seconds float64) map[string]uint64 {
	h.t.Helper()
	went := map[string]uint64{}
	for range 10 {
		due := h.dueAt(seconds)
		if due.call.verb == "" {
			return went
		}
		went[due.call.verb] = h.sent(due.call, 0, scriptTime(seconds))
	}
	h.t.Fatalf("the calls go round at %v: %v", seconds, went)
	return nil
}

func (h *leaseHand) superseeds(seconds float64) {
	h.mailEnds(leaseMailEnd{epoch: h.epoch(), rights: h.changes, result: "superseded"}, scriptTime(seconds))
}

func (h *leaseHand) newRightsAt(seconds float64) {
	h.changesRights(scriptTime(seconds))
	h.connects(scriptTime(seconds))
}

func TestLeaseK20TheRightsComeBackAfterALossWithoutAName(t *testing.T) {
	h := newHeldLease(t, 1)
	h.superseeds(1)
	h.goesAt(1, "read")
	h.disconnects(scriptTime(2))
	h.claim(true, scriptTime(3))
	h.waited(scriptTime(6))
	h.heardLast(heardLost, leaseHolder{})
	h.newRightsAt(7)
	h.answered(h.goesAt(7, "read"), barredAnswer, scriptTime(7.25))
	h.heardLast(heardNotAllowed, leaseHolder{})
	h.newRightsAt(3607)
	h.answered(h.goesAt(3607, "read"), leaseOf(leaseHolder{}, 2), scriptTime(3607.25))
	if call := h.callAt(3607.25, "claim"); call.mode != "soft" {
		t.Fatalf("the claim goes %s", call.mode)
	}
	h.answered(h.goesAt(3607.25, "claim"), heldAnswer(3), scriptTime(3607.5))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseA1ABarredRoleIsLookedAtOnlyByTheHeartbeats(t *testing.T) {
	for name, bars := range map[string]func(h *leaseHand) float64{
		"a claim": func(h *leaseHand) float64 {
			h.newRightsAt(82)
			h.answered(h.goesAt(82, "claim"), barredClaim, scriptTime(82.25))
			h.answered(h.goesAt(82.25, "release"), leaseAnswer{result: "superseded"}, scriptTime(82.5))
			h.answered(h.goesAt(82.5, "read"), barredAnswer, scriptTime(82.75))
			return 82.75
		},
		"a heartbeat's read": func(h *leaseHand) float64 {
			h.beats(scriptTime(90))
			h.answered(h.goesAt(90, "read"), barredAnswer, scriptTime(90.25))
			h.answered(h.goesAt(90.25, "release"), leaseAnswer{result: "superseded"}, scriptTime(90.5))
			return 90.5
		},
	} {
		h := newHeldLease(t, 1)
		from := bars(h)
		read := h.numbers
		if h.servesUntil(from, 179, map[string]leaseAnswer{"read": barredAnswer}); h.numbers != read {
			t.Errorf("%s: %d calls go before the heartbeat", name, h.numbers-read)
		}
		h.beats(scriptTime(180))
		h.goesAt(180, "read")
	}
}

func TestLeaseRule10AHeartbeatLooksWhileTheReleaseOfAnOldEpochWaits(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(1))
	h.answered(h.goesAt(1, "release"), leaseAnswer{result: "done"}, scriptTime(1.25))
	h.beats(scriptTime(730))
	h.answered(h.goesAt(730, "read"), leaseOf(leaseHolder{}, 1), scriptTime(730.25))
	h.claim(true, scriptTime(800))
	h.answered(h.goesAt(800, "read"), leaseOf(leaseMine, 1), scriptTime(800.25))
	h.goesAt(800.25, "release")
	h.answered(h.goesAt(805.25, "release"), leaseAnswer{result: "unavailable", wait: 30 * time.Minute}, scriptTime(805.5))
	h.beats(scriptTime(820))
	h.answered(h.goesAt(820, "read"), leaseOf(leaseHolder{}, 1), scriptTime(820.25))
	if call := h.callAt(820.25, "claim"); call.mode != "hard" || call.seen != 1 {
		t.Fatalf("the claim is %+v", call)
	}
	h.answered(h.goesAt(820.25, "claim"), heldAnswer(2), scriptTime(820.5))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseAnOlderReadEndsNoNewerWish(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.goesAt(0, "claim")
	h.letsGo(false, scriptTime(1))
	read := h.goesAt(5, "read")
	h.claim(true, scriptTime(6))
	h.answered(read, leaseOf(leaseMine, 1), scriptTime(7))
	h.heardLast(heardHeld, leaseHolder{})
	h.answered(h.goesAt(7, "read"), leaseOf(leaseB, 2), scriptTime(7.25))
	h.heardLast(heardLost, leaseB)
	if call := h.callAt(7.25, "claim"); call.mode != "hard" || call.seen != 2 {
		t.Fatalf("the claim is %+v", call)
	}
}

func TestLeaseE3ASecondReleaseWaitsForTheOpenMessage(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(1))
	h.answered(h.goesAt(1, "release"), leaseAnswer{result: "unavailable", wait: 2 * time.Second}, scriptTime(1.25))
	h.claim(false, scriptTime(1.5))
	h.answered(h.goesAt(1.5, "claim"), heldAnswer(1), scriptTime(1.75))
	h.letsGo(false, scriptTime(5))
	mail := leaseMail{open: true, by: scriptTime(15)}
	if due := h.next(scriptTime(5), mail); due.call.verb != "" || !due.at.Equal(scriptTime(15)) {
		t.Fatalf("beside the open message %+v", due)
	}
	if due := h.next(scriptTime(6), leaseMail{}); due.call.verb != "release" {
		t.Fatalf("once it is handled %+v", due)
	}
}

func TestLeaseP4ANamedDayIsADayWithEachRandomPart(t *testing.T) {
	for part := uint32(0); part <= leaseWhole; part += leaseWhole / 100 {
		h := newLeaseHand(t)
		h.claim(false, scriptTime(0))
		number := h.sent(h.callAt(0, "claim"), part, scriptTime(0))
		h.answered(number, leaseAnswer{result: "unavailable", wait: 24 * time.Hour}, scriptTime(1))
		if due := h.dueAt(1); !due.at.Equal(scriptTime(86401)) {
			t.Fatalf("with a part of %d the claim goes at %v", part, due.at.Sub(leaseStart))
		}
	}
	if got := longer(24*time.Hour, leaseWhole); got != 30*time.Hour {
		t.Fatalf("a day grows to %v", got)
	}
}

func TestLeaseAnEndWithoutTimeAsksOnce(t *testing.T) {
	for _, isSent := range []bool{true, false} {
		h := newLeaseHand(t)
		h.claim(false, scriptTime(0))
		h.goesAt(0, "claim")
		h.letsGo(false, scriptTime(1))
		h.finishes(0, scriptTime(1))
		read := h.callAt(1, "read")
		if isSent {
			h.sent(read, 0, scriptTime(1))
		} else {
			h.unsent(read, 0, scriptTime(1))
		}
		if due := h.dueAt(1); due.call.verb != "" {
			t.Fatalf("sent %t: %+v goes again at once", isSent, due.call)
		}
	}
}

func TestLeaseRule11AHeartbeatLooksWhereNoClaimCanGo(t *testing.T) {
	h := newHeldLease(t, 1)
	h.newRightsAt(10)
	h.answered(h.goesAt(10, "claim"), barredClaim, scriptTime(10.25))
	h.goesAll(10.25)
	h.newRightsAt(12)
	h.servesUntil(12, 31, nil)
	h.beats(scriptTime(32))
	if h.goesAll(32)["read"] == 0 {
		t.Fatal("no read goes at the heartbeat, and no claim")
	}
}

func TestLeaseP5AWaitSetsTheLooksPauseBack(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	h.goesAt(0, "read")
	h.goesAt(5, "read")
	h.answered(h.goesAt(15, "read"), leaseAnswer{result: "unavailable", wait: time.Second}, scriptTime(15.25))
	h.goesAt(16.25, "read")
	h.goesAt(21.25, "read")
	if due := h.dueAt(21.25); !due.at.Equal(scriptTime(31.25)) {
		t.Fatalf("after the second one %+v", due)
	}
}

func TestLeaseE5SixthNothingEndsAWishOnceTheEndHasBegun(t *testing.T) {
	for name, loses := range map[string]func(h *leaseHand, read uint64){
		"a read says nobody": func(h *leaseHand, read uint64) {
			h.answered(read, leaseOf(leaseHolder{}, 2), scriptTime(20.5))
		},
		"the five seconds are over": func(h *leaseHand, read uint64) { h.waited(scriptTime(26)) },
	} {
		h := newHeldLease(t, 1)
		h.disconnects(scriptTime(20))
		h.connects(scriptTime(20))
		claim := h.goesAt(20, "claim")
		h.superseeds(20.125)
		read := h.goesAt(20.125, "read")
		h.finishes(20*time.Second, scriptTime(20.25))
		loses(h, read)
		h.answered(claim, heldAnswer(3), scriptTime(26))
		h.knows(leaseOurs, 3)
		if went := h.goesAll(26); went["release"] != 0 || !h.isWanted() {
			t.Errorf("%s: %v go, and the role is wanted: %t", name, went, h.isWanted())
		}
	}
}

func TestLeaseRule11TheLookAfterNotAllowedGoesBesideTheRelease(t *testing.T) {
	h := newHeldLease(t, 1)
	h.newRightsAt(10)
	h.answered(h.goesAt(10, "claim"), barredClaim, scriptTime(10.25))
	h.goesAt(10.25, "release")
	h.goesAt(10.25, "read")
}

func TestLeaseRule11TheLookAfterNotAllowedKeepsItsOwnNamedWait(t *testing.T) {
	h := newHeldLease(t, 1)
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(9)), leaseAnswer{result: "unavailable", wait: time.Minute}, scriptTime(9.5))
	h.newRightsAt(10)
	h.answered(h.goesAt(10, "claim"), barredClaim, scriptTime(10.25))
	h.answered(h.goesAt(10.25, "release"), leaseAnswer{result: "unavailable", wait: time.Hour}, scriptTime(10.5))
	if due := h.dueAt(10.5); due.call.verb != "" || !due.at.Equal(scriptTime(69.5)) {
		t.Fatalf("behind its own wait %+v", due)
	}
}

func TestLeaseAReleaseThatNobodyAskedForHasItsTime(t *testing.T) {
	h := newHeldLease(t, 1)
	h.disconnects(scriptTime(10))
	h.connects(scriptTime(10))
	h.goesAt(10, "claim")
	h.superseeds(11)
	h.goesAt(11, "read")
	h.waited(scriptTime(16))
	h.heardLast(heardLost, leaseHolder{})
	h.servesUntil(16, 89, nil)
	h.beats(scriptTime(90))
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(90)), leaseOf(leaseMine, 2), scriptTime(90.25))
	h.knows(leaseOurs, 2)
	for _, run := range []struct{ by, at float64 }{{0, 100.25}, {95, 95}, {120, 100.25}} {
		mail := leaseMail{owed: true}
		if run.by != 0 {
			mail.by = scriptTime(run.by)
		}
		if due := h.next(scriptTime(90.25), mail); due.call.verb != "" || !due.at.Equal(scriptTime(run.at)) {
			t.Errorf("with %v from the mail %+v", run.by, due)
		}
		if due := h.next(scriptTime(run.at), mail); due.call.verb != "release" || due.call.epoch != 2 {
			t.Errorf("at %v %+v", run.at, due)
		}
	}
	h.disconnects(scriptTime(98))
	h.connects(scriptTime(98))
	if due := h.next(scriptTime(98), leaseMail{owed: true}); due.call.verb == "release" || !due.at.Equal(scriptTime(103)) {
		t.Errorf("on a new connection %+v", due)
	}
}

func TestLeaseARefusalOutweighsALowerEpochFromBeforeIt(t *testing.T) {
	h := newHeldLease(t, 1)
	h.superseeds(10)
	h.answered(h.goesAt(10, "read"), leaseOf(leaseB, 3), scriptTime(10.25))
	h.claim(false, scriptTime(82))
	claim := h.goesAt(82, "claim")
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(83)), leaseOf(leaseHolder{session: "C", process: "c"}, 2), scriptTime(83.25))
	h.answered(claim, refusalBy(leaseB), scriptTime(84))
	h.heardLast(heardLost, leaseB)
}

func TestLeaseEachReleasedEpochStaysReleased(t *testing.T) {
	read := leaseCall{verb: "read"}
	h := newLeaseHand(t)
	h.answered(h.sent(read, 0, scriptTime(1)), leaseOf(leaseHolder{session: "D", process: "d"}, 3), scriptTime(1.5))
	first, second, third := h.sent(read, 0, scriptTime(180)), h.sent(read, 0, scriptTime(185)), h.sent(read, 0, scriptTime(195))
	h.answered(first, leaseOf(leaseHolder{}, 2), scriptTime(195.25))
	h.answered(second, leaseOf(leaseHolder{}, 1), scriptTime(195.5))
	h.answered(third, leaseOf(leaseB, 2), scriptTime(196))
	h.knows(leaseNobody, 3)
}

func TestLeaseK20TheHostHearsWhoHasTheRoleBehindARefusal(t *testing.T) {
	for _, isClaimed := range []bool{false, true} {
		h := newHeldLease(t, 1)
		h.superseeds(1.25)
		h.goesAt(1.25, "read")
		h.claim(true, scriptTime(2.25))
		h.waited(scriptTime(6.25))
		h.heardLast(heardLost, leaseHolder{})
		h.newRightsAt(11.25)
		h.answered(h.goesAt(11.25, "read"), barredAnswer, scriptTime(11.5))
		h.heardLast(heardNotAllowed, leaseHolder{})
		h.newRightsAt(43.5)
		read := h.goesAt(43.5, "read")
		if !isClaimed {
			h.answered(read, leaseOf(leaseB, 2), scriptTime(43.75))
			h.heardLast(heardLost, leaseB)
			continue
		}
		h.answered(read, leaseAnswer{result: "no_lease"}, scriptTime(43.75))
		h.answered(h.goesAt(43.75, "claim"), refusalBy(leaseB), scriptTime(44))
		h.heardLast(heardLost, leaseB)
	}
}

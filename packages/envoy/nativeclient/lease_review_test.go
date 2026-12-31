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
	if call := h.callAt(3607, "claim"); call.mode != "soft" {
		t.Fatalf("the claim goes %s", call.mode)
	}
	h.answered(h.goesAt(3607, "claim"), leaseHeldAnswer(3), scriptTime(3607.25))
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
	h.answered(h.goesAt(820.25, "claim"), leaseHeldAnswer(2), scriptTime(820.5))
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
	h.answered(h.goesAt(1.5, "claim"), leaseHeldAnswer(1), scriptTime(1.75))
	h.letsGo(false, scriptTime(5))
	mail := leaseMail{open: true, by: scriptTime(15), of: 1}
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
		h.heardLast(heardHeld, leaseHolder{})
		h.answered(claim, leaseHeldAnswer(3), scriptTime(26))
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
	for _, run := range []struct{ by, at float64 }{{0, 100.25}, {95, 95}, {120, 120}} {
		mail := leaseMail{owed: true}
		if run.by != 0 {
			mail.by, mail.of = scriptTime(run.by), 2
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
		claim := h.goesAt(43.5, "claim")
		if !isClaimed {
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(48.5)), leaseOf(leaseB, 2), scriptTime(48.75))
			h.heardLast(heardNotAllowed, leaseHolder{})
		}
		h.answered(claim, refusalBy(leaseB), scriptTime(49))
		h.heardLast(heardLost, leaseB)
	}
}

func (h *leaseHand) goesNow(verb string, epoch uint64) uint64 {
	call := leaseCall{verb: verb, epoch: epoch}
	if verb == "claim" {
		call.mode, call.word = "soft", h.word.number
	}
	return h.sent(call, 0, scriptTime(200))
}

func TestLeaseWhoHasTheRoleAfterARestore(t *testing.T) {
	c, now, done := leaseHolder{session: "C", process: "c"}, scriptTime(200), leaseAnswer{result: "done"}
	knows := func(h *leaseHand) {
		h.answered(h.goesNow("read", 0), leaseOf(leaseB, 2), now)
	}
	for name, run := range map[string]struct {
		plays func(h *leaseHand)
		who   leaseWho
	}{
		"a release that was heard during a hold, and claim_again": {func(h *leaseHand) {
			h.answered(h.goesNow("claim", 0), leaseHeldAnswer(2), now)
			older, newer := h.goesNow("read", 0), h.goesNow("read", 0)
			h.answered(newer, leaseOf(leaseHolder{}, 1), now)
			h.endsAt(200, "claim_again")
			h.answered(older, leaseOf(leaseB, 1), now)
		}, leaseAgain},
		"a release that was heard during a hold, and superseded": {func(h *leaseHand) {
			h.answered(h.goesNow("claim", 0), leaseHeldAnswer(2), now)
			older, newer := h.goesNow("read", 0), h.goesNow("read", 0)
			h.answered(newer, leaseOf(leaseHolder{}, 1), now)
			h.endsAt(200, "superseded")
			h.answered(older, leaseOf(leaseB, 1), now)
		}, leaseUnknown},
		"done behind a refusal that names a new holder": {func(h *leaseHand) {
			h.answered(h.goesNow("claim", 0), leaseHeldAnswer(2), now)
			second, third := h.goesNow("claim", 0), h.goesNow("claim", 0)
			h.answered(second, leaseHeldAnswer(1), now)
			release := h.goesNow("release", 1)
			h.answered(third, refusalBy(leaseB), now)
			h.answered(release, done, now)
		}, leaseNobody},
		"done before an older claim's refusal": {func(h *leaseHand) {
			knows(h)
			second, third := h.goesNow("claim", 0), h.goesNow("claim", 0)
			h.answered(second, leaseHeldAnswer(1), now)
			h.answered(h.goesNow("release", 1), done, now)
			h.answered(third, refusalBy(leaseB), now)
		}, leaseNobody},
		"done before an older read's answer": {func(h *leaseHand) {
			first, second := h.goesNow("read", 0), h.goesNow("read", 0)
			h.answered(first, leaseOf(leaseB, 2), now)
			h.answered(h.goesNow("claim", 0), leaseHeldAnswer(1), now)
			h.answered(h.goesNow("release", 1), done, now)
			h.answered(second, leaseOf(leaseB, 2), now)
		}, leaseNobody},
		"a refusal that wasn't the later question, and a lower epoch": {func(h *leaseHand) {
			knows(h)
			claim, read := h.goesNow("claim", 0), h.goesNow("read", 0)
			h.answered(read, leaseOf(leaseB, 2), now)
			lower := h.goesNow("read", 0)
			h.answered(claim, refusalBy(leaseB), now)
			h.answered(lower, leaseOf(c, 1), now)
			if h.known.holder != leaseB {
				t.Errorf("the holder is %+v", h.known.holder)
			}
		}, leaseOther},
		"a refusal, a release and then a lower epoch": {func(h *leaseHand) {
			knows(h)
			claim, first, second := h.goesNow("claim", 0), h.goesNow("read", 0), h.goesNow("read", 0)
			h.answered(claim, refusalBy(leaseB), now)
			h.answered(first, leaseOf(leaseHolder{}, 2), now)
			h.answered(second, leaseOf(c, 1), now)
		}, leaseNobody},
	} {
		h := newLeaseHand(t)
		h.claim(false, scriptTime(199))
		if run.plays(h); h.known.who != run.who {
			t.Errorf("%s: the library knows %+v", name, h.known)
		}
	}
}

func TestLeaseK2NoLeaseWhileTheRoleIsPending(t *testing.T) {
	h := newHeldLease(t, 2)
	h.endsAt(10, "superseded")
	h.answered(h.goesAt(10, "read"), leaseOf(leasePast, 9), scriptTime(10))
	for _, at := range []float64{15, 25, 45, 85} {
		h.answered(h.goesAt(at, "claim"), refusalBy(leasePast), scriptTime(at))
	}
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(100)), leaseAnswer{result: "no_lease"}, scriptTime(100))
	h.nextClaimAt(100, 145)
}

func TestLeaseRule11NoMailUnderRightsThatWereJustRefused(t *testing.T) {
	h := newHeldLease(t, 1)
	h.newRightsAt(1)
	h.answered(h.goesAt(1, "claim"), barredClaim, scriptTime(1.25))
	went := h.goesAll(1.25)
	h.answered(went["release"], leaseAnswer{result: "unavailable", wait: time.Minute}, scriptTime(1.5))
	h.answered(went["read"], leaseOf(leaseMine, 1), scriptTime(1.5))
	if out := h.claim(false, scriptTime(2)); len(out.words) != 0 || h.mail().step == leaseHold {
		t.Fatalf("the host hears %+v, and the mail is at step %d", out.words, h.mail().step)
	}
	claim := h.goesAt(2, "claim")
	refused := h.clone()
	if out := refused.answered(claim, barredClaim, scriptTime(2.25)); len(out.words) != 1 || out.words[0].kind != heardNotAllowed {
		t.Fatalf("the host hears %+v", out.words)
	}
	h.answered(claim, leaseHeldAnswer(1), scriptTime(2.25))
	if h.heardLast(heardHeld, leaseHolder{}); h.mail().step != leaseHold {
		t.Fatalf("the mail is at step %d", h.mail().step)
	}
}

func TestLeaseK2NobodyTakesNoStepOutOfTheWaits(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(79))
	h.answered(h.goesAt(79, "claim"), refusalBy(leasePast), scriptTime(79.5))
	h.answered(h.goesAt(84.5, "claim"), refusalBy(leasePast), scriptTime(84.5))
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(90)), leaseOf(leaseHolder{}, 1), scriptTime(90))
	h.answered(h.goesAt(94.5, "claim"), refusalBy(leasePast), scriptTime(94.5))
	h.nextClaimAt(94.5, 114.5)
}

func TestLeaseTheReleasesOfAHeldRoleAreForgotten(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(1))
	for i := range 900 {
		at := 1 + 1.25*float64(i)
		h.answered(h.goesAt(at, "release"), leaseAnswer{result: "unavailable", wait: time.Second}, scriptTime(at+0.25))
	}
	if len(h.tries) > 10 {
		t.Fatalf("%d calls are kept", len(h.tries))
	}
}

func TestLeaseRule12ARenewalThatCannotGoLeavesTheLook(t *testing.T) {
	waits := leaseAnswer{result: "unavailable", wait: 30 * time.Minute}
	for name, holdsBack := range map[string]func(h *leaseHand){
		"the rights shrink and come back": func(h *leaseHand) {
			h.newRightsAt(23.5)
			h.answered(h.goesAt(23.5, "claim"), barredClaim, scriptTime(23.75))
			h.goesAll(23.75)
			h.newRightsAt(24.5)
			h.answered(h.goesAll(24.5)["release"], waits, scriptTime(24.75))
		},
		"the renewal is told to wait": func(h *leaseHand) {
			h.newRightsAt(10)
			h.answered(h.goesAt(10, "claim"), waits, scriptTime(10.25))
		},
		"the host releases and claims again": func(h *leaseHand) {
			h.newRightsAt(10)
			h.answered(h.goesAt(10, "claim"), leaseHeldAnswer(1), scriptTime(10.25))
			h.letsGo(false, scriptTime(20))
			h.goesAt(20, "release")
			h.answered(h.goesAt(25, "release"), waits, scriptTime(25.25))
			h.claim(false, scriptTime(26))
		},
	} {
		h := newHeldLease(t, 1)
		holdsBack(h)
		h.servesUntil(27, 114, nil)
		h.beats(scriptTime(115))
		went := h.goesAll(115)
		if went["claim"] != 0 || went["read"] == 0 {
			t.Fatalf("%s: %v go at the heartbeat", name, went)
		}
		if name == "the renewal is told to wait" {
			h.answered(went["read"], leaseOf(leaseB, 2), scriptTime(115.25))
			h.heardLast(heardLost, leaseB)
			continue
		}
		h.answered(went["read"], leaseOf(leaseHolder{}, 1), scriptTime(115.25))
		h.servesUntil(115.25, 190, map[string]leaseAnswer{"claim": leaseHeldAnswer(2)})
		h.knows(leaseOurs, 2)
		h.heardLast(heardHeld, leaseHolder{})
	}
}

func TestLeaseRunK20FifthALossThatEndedTheWishStays(t *testing.T) {
	h := newHeldLease(t, 1)
	h.superseeds(10)
	h.answered(h.goesAt(10, "read"), leaseOf(leaseB, 2), scriptTime(10.25))
	h.heardLast(heardLost, leaseB)
	h.newRightsAt(20)
	if went := h.goesAll(20); went["read"] != 0 {
		h.answered(went["read"], barredAnswer, scriptTime(20.25))
	}
	h.newRightsAt(60)
	h.servesUntil(60, 89, map[string]leaseAnswer{"read": leaseOf(leaseHolder{}, 2)})
	h.beats(scriptTime(90))
	h.answered(h.goesAt(90, "read"), leaseOf(leaseHolder{}, 2), scriptTime(90.25))
	h.noClaimFrom(90.25)
}

func TestLeaseRunK22ThirdTheClaimWaitsForAnOpenLookFiveSecondsAtMost(t *testing.T) {
	for _, isAnswered := range []bool{false, true} {
		h := newHeldLease(t, 1)
		h.letsGo(false, scriptTime(1))
		h.answered(h.goesAt(1, "release"), leaseAnswer{result: "done"}, scriptTime(1.25))
		h.beats(scriptTime(90))
		read := h.goesAt(90, "read")
		h.claim(false, scriptTime(92))
		h.nextClaimAt(92, 95)
		if isAnswered {
			h.answered(read, leaseOf(leaseHolder{}, 1), scriptTime(93))
			h.callAt(93, "claim")
			continue
		}
		h.callAt(95, "claim")
	}
}

func TestLeaseTheNextCallHasATimeOfItsOwn(t *testing.T) {
	h := newHeldLease(t, 1)
	h.superseeds(10)
	if due := h.dueAt(10); due.call.verb != "read" || !due.next.Equal(scriptTime(10)) {
		t.Fatalf("a call goes now, and the next one at %v", due.next)
	}
	h.answered(h.goesAt(10, "read"), leaseAnswer{result: "unavailable", wait: time.Minute}, scriptTime(10.25))
	if due := h.dueAt(10.25); !due.at.Equal(scriptTime(15)) || !due.next.Equal(scriptTime(15)) {
		t.Fatalf("it wakes at %v, and the next call goes at %v", due.at, due.next)
	}
	h.disconnects(scriptTime(11))
	if due := h.dueAt(11); !due.next.IsZero() {
		t.Fatalf("without a connection the next call goes at %v", due.next)
	}
}

func TestLeaseTheLeastPauseIsTheSessions(t *testing.T) {
	times := DefaultTimes()
	times.PauseLeast = 3 * time.Second
	h := &leaseHand{t: t, leaseChecked: leaseChecked{lease: newLease("me", "now", "", times)}}
	h.connects(scriptTime(0))
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), leaseAnswer{result: "unavailable", wait: time.Second}, scriptTime(1))
	h.nextClaimAt(1, 4)
}

func TestLeaseK5AHandBackKeepsItsWordBehindAClaim(t *testing.T) {
	for name, run := range map[string]struct {
		says func(h *leaseHand)
		mode string
	}{
		"a claim":     {func(h *leaseHand) { h.claim(false, scriptTime(6)) }, "hand_back"},
		"a release":   {func(h *leaseHand) { h.letsGo(false, scriptTime(6)) }, "release"},
		"not allowed": {func(h *leaseHand) { h.claim(false, scriptTime(6)); h.isNotAllowed(h.changes, scriptTime(7)) }, "release"},
		"both words":  {func(h *leaseHand) { h.letsGo(false, scriptTime(6)); h.claim(false, scriptTime(7)) }, "release"},
		"all three": {func(h *leaseHand) {
			h.letsGo(false, scriptTime(6))
			h.letsGo(true, scriptTime(7))
			h.claim(false, scriptTime(8))
			h.claim(false, scriptTime(9))
		}, "hand_back"},
	} {
		h := newHeldLease(t, 1)
		h.letsGo(true, scriptTime(5))
		h.goesAt(5, "release")
		run.says(h)
		if call := h.callAt(10, "release"); call.mode != run.mode || call.epoch != 1 {
			t.Errorf("behind %s the repeat is %+v", name, call)
		}
	}
}

func TestLeaseRule11OneDenialBringsOneLook(t *testing.T) {
	for _, isPageFirst := range []bool{false, true} {
		h := newHeldLease(t, 1)
		h.newRightsAt(10)
		claim := h.goesAt(10, "claim")
		page := func() { h.isNotAllowed(h.changes, scriptTime(10.25)) }
		if isPageFirst {
			page()
		} else {
			h.answered(claim, barredClaim, scriptTime(10.25))
		}
		read := h.goesAll(10.25)["read"]
		if isPageFirst {
			h.answered(claim, barredClaim, scriptTime(10.25))
		} else {
			page()
		}
		if went := h.goesAll(10.25); read == 0 || went["read"] != 0 {
			t.Errorf("the page first %t: read %d goes, and then %v", isPageFirst, read, went)
		}
		h.answered(read, barredAnswer, scriptTime(10.5))
		if page(); h.goesAll(10.5)["read"] != 0 {
			t.Errorf("the page first %t: another read goes behind the answer", isPageFirst)
		}
	}
}

func TestLeaseRule8ADoneFromBeforeTheEpochCameBackCountsForNoLaterRelease(t *testing.T) {
	h := newHeldLease(t, 1)
	h.beats(scriptTime(730))
	h.answered(h.goesAt(730, "read"), leaseOf(leaseMine, 1), scriptTime(730.25))
	h.letsGo(false, scriptTime(900))
	first := h.goesAt(900, "release")
	h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "claim_again"}, scriptTime(901))
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(902)), leaseOf(leaseMine, 1), scriptTime(902.25))
	second := h.goesAt(905, "release")
	h.answered(first, leaseAnswer{result: "done"}, scriptTime(906))
	h.servesUntil(906, 940, map[string]leaseAnswer{"release": {result: "done"}})
	if last := h.latest("release"); last.number == second || last.answer.result != "done" {
		t.Fatalf("no release goes after the first one's done, and the last is %+v", last)
	}
	if h.isRestoredHeld() {
		t.Fatal("the epoch is still taken for held")
	}
}

func TestLeaseAnOwnClaimsRefusalThatCrossesAReleaseBringsTheNextClaim(t *testing.T) {
	h := newLeaseHand(t)
	h.newRightsAt(1)
	h.claim(false, scriptTime(2))
	h.answered(h.goesAt(2, "claim"), barredClaim, scriptTime(2.25))
	h.answered(h.goesAt(2.25, "read"), barredAnswer, scriptTime(2.5))
	h.newRightsAt(50)
	claim := h.goesAt(50, "claim")
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(51)), leaseOf(leaseHolder{}, 1), scriptTime(51.25))
	h.answered(claim, refusalBy(leaseB), scriptTime(52))
	h.knows(leaseNobody, 1)
	h.answered(h.goesAt(52, "claim"), leaseHeldAnswer(2), scriptTime(52.25))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseASecondLossDuringTheEndKeepsTheFirst(t *testing.T) {
	h := newHeldLease(t, 1)
	h.disconnects(scriptTime(5))
	h.connects(scriptTime(5))
	claim := h.goesAt(5, "claim")
	h.superseeds(6)
	h.answered(h.goesAt(6, "read"), leaseOf(leaseB, 2), scriptTime(6.25))
	h.heardLast(heardLost, leaseB)
	h.finishes(20*time.Second, scriptTime(7))
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(8)), leaseOf(leaseHolder{session: "C", process: "c"}, 3), scriptTime(8.25))
	out := h.answered(claim, leaseHeldAnswer(4), scriptTime(9))
	if went := h.goesAll(9); went["release"] == 0 || len(out.words) != 0 {
		t.Fatalf("%v go, and the host hears %+v", went, out.words)
	}
}

func TestLeaseARefusalAfterARestoreBringsNoReleasedHolderBack(t *testing.T) {
	c, read := leaseHolder{session: "C", process: "c"}, leaseCall{verb: "read"}
	h := newLeaseHand(t)
	h.answered(h.sent(read, 0, scriptTime(1)), leaseOf(leaseB, 3), scriptTime(1.25))
	h.answered(h.sent(read, 0, scriptTime(2)), leaseOf(c, 2), scriptTime(2.25))
	h.claim(false, scriptTime(10))
	claim := h.goesAt(10, "claim")
	h.answered(h.sent(read, 0, scriptTime(11)), leaseOf(leaseHolder{}, 2), scriptTime(11.25))
	h.answered(claim, refusalBy(c), scriptTime(12))
	h.knows(leaseNobody, 3)
	h.answered(h.goesAt(12, "claim"), leaseHeldAnswer(4), scriptTime(12.25))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseAReadThatNamesThisProcessEndsASoftClaimToo(t *testing.T) {
	for _, isHeld := range []bool{false, true} {
		h := newLeaseHand(t)
		if isHeld {
			h = newHeldLease(t, 1)
		}
		older := h.sent(leaseCall{verb: "read"}, 0, scriptTime(9))
		h.claim(false, scriptTime(10))
		h.answered(h.sent(h.callAt(14, "claim"), 0, scriptTime(14)), leaseAnswer{result: "unavailable", wait: time.Hour}, scriptTime(14.25))
		h.answered(older, leaseOf(leaseMine, 1), scriptTime(14.5))
		if !h.isWishOpen() {
			t.Fatalf("held %t: a read from before the word ends the wish", isHeld)
		}
		h.beats(scriptTime(90))
		h.answered(h.goesAt(90, "read"), leaseOf(leaseMine, 1), scriptTime(90.25))
		if h.heardLast(heardHeld, leaseHolder{}); h.isWishOpen() {
			t.Fatalf("held %t: the wish is still open", isHeld)
		}
		h.superseeds(100)
		h.answered(h.goesAt(100, "read"), leaseOf(leaseB, 2), scriptTime(100.25))
		h.heardLast(heardLost, leaseB)
		h.beats(scriptTime(180))
		if went := h.goesAll(180); went["read"] != 0 {
			h.answered(went["read"], leaseOf(leaseHolder{}, 2), scriptTime(180.25))
		}
		h.noClaimFrom(3700)
	}
}

func TestLeaseALookGoesAtEachHeartbeatWhileAClaimWaits(t *testing.T) {
	h := newHeldLease(t, 1)
	h.beats(scriptTime(90))
	h.answered(h.goesAt(90, "read"), leaseAnswer{result: "no_lease"}, scriptTime(90.25))
	h.answered(h.goesAt(90.25, "claim"), leaseAnswer{result: "unavailable", wait: 30 * time.Minute}, scriptTime(90.5))
	for at := 180.0; at < 1800; at += 90 {
		h.beats(scriptTime(at))
		h.answered(h.goesAt(at, "read"), leaseAnswer{result: "no_lease"}, scriptTime(at+0.25))
	}
	h.beats(scriptTime(1800))
	h.answered(h.goesAt(1800, "read"), leaseOf(leaseB, 2), scriptTime(1800.25))
	h.heardLast(heardLost, leaseB)
}

func TestLeaseALossWithoutANameEndsAWishBehindOneWithAName(t *testing.T) {
	h := newHeldLease(t, 1)
	h.superseeds(10)
	h.claim(true, scriptTime(10.25))
	h.answered(h.goesAt(10.25, "read"), leaseOf(leaseB, 2), scriptTime(10.5))
	h.heardLast(heardLost, leaseB)
	h.answered(h.goesAt(10.5, "claim"), refusalBy(leaseHolder{}), scriptTime(11))
	h.heardLast(heardLost, leaseB)
	h.answered(h.goesAt(11, "claim"), refusalBy(leaseHolder{}), scriptTime(11.25))
	h.heardLast(heardLost, leaseHolder{})
}

func TestLeaseALookGoesOnEachConnectionWhileAnOldReleaseWaits(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(1))
	h.answered(h.goesAt(1, "release"), leaseAnswer{result: "done"}, scriptTime(1.25))
	h.beats(scriptTime(730))
	h.answered(h.goesAt(730, "read"), leaseOf(leaseHolder{}, 1), scriptTime(730.25))
	h.claim(true, scriptTime(800))
	h.answered(h.goesAt(800, "read"), leaseOf(leaseMine, 1), scriptTime(800.25))
	h.goesAt(800.25, "release")
	h.answered(h.goesAt(805.25, "release"), leaseAnswer{result: "unavailable", wait: 30 * time.Minute}, scriptTime(805.5))
	h.disconnects(scriptTime(830))
	h.connects(scriptTime(840))
	if h.goesAll(840)["read"] == 0 {
		t.Fatal("no read goes on the new connection")
	}
}

func TestLeaseE3AReleaseAtItsLatestTimeWaitsForAnOpenLook(t *testing.T) {
	for _, isOwed := range []bool{false, true} {
		h := newHeldLease(t, 1)
		h.disconnects(scriptTime(10))
		h.connects(scriptTime(10))
		claim := h.goesAt(10, "claim")
		h.superseeds(11)
		h.answered(h.goesAt(11, "read"), leaseOf(leaseB, 2), scriptTime(11.25))
		h.answered(claim, leaseHeldAnswer(3), scriptTime(30))
		h.sent(leaseCall{verb: "read"}, 0, scriptTime(38))
		if due := h.next(scriptTime(40), leaseMail{owed: isOwed}); due.call.verb != "" || !due.next.Equal(scriptTime(43)) {
			t.Errorf("owed %t: while the look keeps its place %+v", isOwed, due)
		}
		if due := h.next(scriptTime(43), leaseMail{owed: isOwed}); due.call.verb != "release" || due.call.epoch != 3 {
			t.Errorf("owed %t: at the time %+v", isOwed, due)
		}
	}
}

func TestLeaseK5AReleaseTurnsIntoAHandBackBehindAClaim(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(20))
	h.goesAt(20, "release")
	h.letsGo(true, scriptTime(21))
	h.claim(false, scriptTime(22))
	if call := h.callAt(25, "release"); call.mode != "hand_back" {
		t.Errorf("the repeat is %+v", call)
	}
}

var leaseReviewScripts = []leaseScript{
	{"A3 a late done and a second restore", "held", 90, "release@630 answers 738, release@631-750 lost", "0.5 save, 1 host release, 629 restored, 719 restored", 1500, "held@1", "", "", ""},
	{"A4 by force after a denial, and a read names this process", "held", 90, "release@1 waits 10", "1 page not_allowed, 2 host force", 700, "held@1, not_allowed@1.1, held@2.3", "me", "1", ""},
	{"A5 the same epoch is released a second time", "none", 90, "read@270 arrives 276, claim@275 answers 277", "0 B takes, 0.1 save, 1 host claim, 2 free, 100 restored, 271 host claim, 275.5 free", 900, "lost B@1.2, held@290", "me", "", ""},
	{"A9 a restore below an epoch whose release waits", "held", 90, "release@20 waits 1800", "0.5 save, 2 B takes, 3 free, 4 host claim, 20 host release, 30 restored", 2400, "held@1, held@4.2", "", "", ""},
}

func TestLeaseTheReviewersOrders(t *testing.T) { playLeaseScripts(t, leaseReviewScripts) }

func TestLeaseK2AfterANewWordOnlyItsFirstClaimIsNotCounted(t *testing.T) {
	p := playLeaseScript(t, leaseScript{name: "A7", starts: "none", beats: 90, steps: "80 twin takes, 81 host claim, 84 host claim, 89 free, 90.2 twin takes", until: 130}, leaseWhole)
	var went []float64
	for _, at := range p.sentAt["claim"] {
		went = append(went, at.Sub(leaseStart).Seconds())
	}
	if len(went) < 4 || went[3]-went[2] < 12.5 {
		t.Errorf("the claims go at %v", went)
	}
}

func TestLeaseReleasedSaysNothingOfAHolderWithoutAKnownEpoch(t *testing.T) {
	for name, knows := range map[string]func(h *leaseHand) leaseHolder{
		"the epoch was this process's": func(h *leaseHand) leaseHolder {
			h.answered(h.sent(leaseCall{verb: "claim", mode: "soft"}, 0, scriptTime(1)), leaseHeldAnswer(1), scriptTime(1.25))
			return leaseB
		},
		"and nobody names the holder": func(h *leaseHand) leaseHolder {
			h.answered(h.sent(leaseCall{verb: "claim", mode: "soft"}, 0, scriptTime(1)), leaseHeldAnswer(1), scriptTime(1.25))
			return leaseHolder{}
		},
		"the epoch was B's": func(h *leaseHand) leaseHolder {
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(1)), leaseOf(leaseB, 1), scriptTime(1.25))
			return leaseHolder{session: "C", process: "c"}
		},
	} {
		h := newLeaseHand(t)
		holder := knows(h)
		h.answered(h.sent(leaseCall{verb: "claim", mode: "soft"}, 0, scriptTime(2)), refusalBy(holder), scriptTime(2.25))
		read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(10))
		claim := h.sent(leaseCall{verb: "claim", mode: "soft"}, 0, scriptTime(15))
		h.answered(read, leaseOf(leaseHolder{}, 1), scriptTime(16))
		if h.answered(claim, refusalBy(holder), scriptTime(17)); !h.known.who.isTaken() || h.known.holder != holder {
			t.Errorf("%s: the library knows %+v", name, h.known)
		}
	}
}

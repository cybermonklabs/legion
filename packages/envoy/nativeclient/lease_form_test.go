package nativeclient

import (
	"testing"
	"time"
)

func TestLeaseForm(t *testing.T) {
	for _, s := range []leaseScript{
		{"A1 a forgotten release leaves the mail off", "held", 90, "release@1 lost, release@5 waits 1800", "1 host release, 7 host claim", 2400, "", "me", "", ""},
		{"A2 an overtaken held after the rights are back", "none", 90, "claim@10-92 lost, claim@93 answers 102", "0 rights unseen, 1 host claim, 10 rights seen, 96 B takes, 97 free", 900, "", "me", "", ""},
		{"P1 a read from before the word ends a claim by force", "none", 90, "read@0 arrives 12 answers 14.5, claim@5 waits 36", "0 host force, 3 host force, 6.6 B takes, 27 gone", 400, "", "me", "", ""},
		{"P3 the leases are gone, and an older read names B", "none", 90, "read@1 answers 14.5, claim@6 waits 36", "0 B takes, 1 host force, 3 host force, 5 gone", 400, "", "me", "", ""},
		{"K13 22nd a refusal from before the word, and the claim by force can't be sent", "none", 90, "claim@1 answers 14.5, claim@6-14.4 unsent", "0 B takes, 1 host claim, 2 free, 2.5 gone, 3 host force", 400, "", "me", "", ""},
		{"A8 the rights are back and nobody has the role", "none", 90, "claim@1 lost", "0 B takes, 1 host claim, 1.2 rights unseen, 60 free, 100 rights seen", 400, "", "me", "", ""},
	} {
		for _, part := range []uint32{0, leaseWhole / 2} {
			t.Run(s.name, func(t *testing.T) {
				p := playLeaseScript(t, s, part)
				if last := p.heard[len(p.heard)-1]; p.holder().process != "now" || last != "held" || p.running == 0 {
					t.Errorf("in the end %+v has the role, the host has heard %q, and the mail runs under %d", p.holder(), last, p.running)
				}
			})
		}
	}
}

func TestLeaseE3AnEpochThatIsLearnedLateHasItsOwnTenSeconds(t *testing.T) {
	h := newHeldLease(t, 1)
	h.newRightsAt(3)
	h.sent(leaseCall{verb: "claim", mode: "soft"}, 0, scriptTime(3))
	h.letsGo(false, scriptTime(5))
	h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "superseded"}, scriptTime(6))
	read := h.goesAt(8, "read")
	h.answered(read, leaseOf(leaseMine, 2), scriptTime(20))
	mail := leaseMail{owed: true, by: scriptTime(15), of: 1}
	if due := h.next(scriptTime(20), mail); due.call.verb != "" || !due.at.Equal(scriptTime(30)) {
		t.Errorf("with a receipt owed at 20 %+v is due", due)
	}
	if due := h.next(scriptTime(30), mail); due.call.verb != "release" || due.call.epoch != 2 {
		t.Errorf("with a receipt owed at 30 %+v is due", due)
	}
}

func TestLeaseK20OnlyAnAnswerUnderTheNewRightsSaysWhoHasTheRole(t *testing.T) {
	for name, run := range map[string]struct {
		answer leaseAnswer
		word   leaseHeard
		holder leaseHolder
	}{
		"nobody any more": {leaseHeldAnswer(4), heardHeld, leaseHolder{}},
		"the same holder": {refusalBy(leaseB), heardLost, leaseB},
	} {
		h := newLeaseHand(t)
		h.claim(false, scriptTime(0))
		h.answered(h.goesAt(0, "claim"), barredClaim, scriptTime(0.25))
		h.answered(h.goesAt(0.25, "read"), leaseOf(leaseB, 3), scriptTime(0.5))
		words := h.changesRights(scriptTime(3600)).words
		if words = append(words, h.connects(scriptTime(3600)).words...); len(words) != 0 {
			t.Errorf("%s: with the rights the host hears %+v", name, words)
			continue
		}
		h.answered(h.goesAt(3600, "claim"), run.answer, scriptTime(3600.25))
		h.heardLast(run.word, run.holder)
	}
}

func TestLeaseK20ASoftClaimGoesFirstAlsoAfterSuperseded(t *testing.T) {
	h := newHeldLease(t, 1)
	h.isNotAllowed(h.changes, scriptTime(10))
	went := h.goesAll(10)
	h.answered(went["read"], barredAnswer, scriptTime(10.25))
	h.answered(went["release"], leaseAnswer{result: "superseded"}, scriptTime(10.25))
	h.newRightsAt(1800)
	h.answered(h.goesAt(1800, "claim"), refusalBy(leaseB), scriptTime(1800.25))
	h.heardLast(heardLost, leaseB)
}

func TestLeaseRule1AHoldThatWasNotAllowedNeedsAnAnswerUnderTheNewRights(t *testing.T) {
	for name, run := range map[string]struct {
		verb   string
		answer leaseAnswer
		word   leaseHeard
		mail   leaseStep
	}{
		"held":       {"claim", leaseHeldAnswer(1), heardHeld, leaseHold},
		"taken":      {"claim", refusalBy(leaseB), heardLost, leaseDrop},
		"by a read":  {"read", leaseOf(leaseMine, 1), heardHeld, leaseHold},
		"told no":    {"claim", barredClaim, heardNotAllowed, leaseNoStep},
		"told again": {"read", barredAnswer, heardNotAllowed, leaseLeave},
	} {
		h := newHeldLease(t, 1)
		h.sent(leaseCall{verb: "claim", mode: "soft"}, 0, scriptTime(5))
		h.isNotAllowed(h.changes, scriptTime(10))
		for _, out := range []leaseOut{h.changesRights(scriptTime(11)), h.connects(scriptTime(11))} {
			if len(out.words) != 0 || out.mail == leaseHold {
				t.Errorf("%s: with the rights comes %+v", name, out)
			}
		}
		number := h.goesAt(11, "claim")
		if run.verb == "read" {
			number = h.sent(leaseCall{verb: "read"}, 0, scriptTime(16))
		}
		out := h.answered(number, run.answer, scriptTime(17))
		if h.lease.heard.kind != run.word || out.mail != run.mail {
			t.Errorf("%s: the host has heard %+v, and the mail goes on with %d", name, h.lease.heard, out.mail)
		}
		if h.changesRights(scriptTime(20)); run.word == heardHeld && h.connects(scriptTime(20)).mail != leaseHold {
			t.Errorf("%s: the next rights stop the mail", name)
		}
	}
}

func waitsFor(wait time.Duration) leaseAnswer { return leaseAnswer{result: "unavailable", wait: wait} }

func TestLeaseK22SixthAReadEndsAWishWhoseClaimHasToWait(t *testing.T) {
	twin := leaseHolder{session: "me", process: "before"}
	for name, run := range map[string]struct {
		byForce bool
		read    leaseAnswer
		word    leaseHeard
		holder  leaseHolder
		goes    string
	}{
		"softly, and another session has it":         {false, leaseOf(leaseB, 2), heardLost, leaseB, ""},
		"softly, and another process has it":         {false, leaseOf(twin, 2), heardPending, twin, "soft"},
		"by force, and it is still the same epoch":   {true, leaseOf(leaseB, 1), heardNothing, leaseHolder{}, "hard"},
		"by force, and the holder has a newer one":   {true, leaseOf(leaseB, 2), heardLost, leaseB, ""},
		"by force, and the other process has it now": {true, leaseOf(twin, 2), heardPending, twin, "soft"},
		"by force, and nobody has it any more":       {true, leaseOf(leaseHolder{}, 2), heardNothing, leaseHolder{}, "hard"},
		"softly, and B has gone":                     {false, awayOf(leaseB, 2, true), heardNothing, leaseHolder{}, "soft"},
		"softly, and B has handed it back":           {false, awayOf(leaseB, 2, false), heardNothing, leaseHolder{}, "soft"},
		"softly, and it is the last session":         {false, leaseOf(leaseLast, 2), heardNothing, leaseHolder{}, "soft"},
		"by force, and a later holder has gone":      {true, awayOf(leaseB, 2, true), heardNothing, leaseHolder{}, "soft"},
		"by force, and it is handed back since":      {true, awayOf(leaseB, 2, false), heardNothing, leaseHolder{}, "soft"},
		"by force, and the last session has it now":  {true, leaseOf(leaseLast, 2), heardNothing, leaseHolder{}, "soft"},
		"by force, and the holder of 1 has gone":     {true, awayOf(leaseB, 1, true), heardNothing, leaseHolder{}, "hard"},
	} {
		h := newLeaseHand(t)
		h.previous = leaseLast.session
		h.claim(run.byForce, scriptTime(0))
		if run.byForce {
			h.answered(h.goesAt(0, "read"), leaseOf(leaseB, 1), scriptTime(0.25))
		}
		h.answered(h.goesAt(0.25, "claim"), waitsFor(1800*time.Second), scriptTime(0.5))
		h.beats(scriptTime(90))
		h.answered(h.goesAt(90, "read"), run.read, scriptTime(90.25))
		if h.lease.heard.kind != run.word || h.lease.heard.holder != run.holder {
			t.Errorf("%s: the host has heard %+v", name, h.lease.heard)
		}
		if due := h.dueAt(2300); due.call.verb == "claim" && due.call.mode != run.goes || due.call.verb != "claim" && run.goes != "" {
			t.Errorf("%s: after the wait %+v is due", name, due)
		}
	}
}

func TestLeaseK4TheSameHolderIsNamedAgainAfterTheWord(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), waitsFor(36*time.Second), scriptTime(0.25))
	old := h.sent(leaseCall{verb: "read"}, 0, scriptTime(1))
	h.claim(true, scriptTime(3))
	h.answered(h.goesAt(6, "read"), leaseAnswer{result: "no_lease"}, scriptTime(6.25))
	h.answered(old, leaseOf(leaseB, 1), scriptTime(14))
	if !h.isWishOpen() || h.lease.heard.kind != heardNothing {
		t.Fatalf("a read from before the word ends the wish: %+v", h.lease.heard)
	}
	claim := h.goesAt(36.25, "claim")
	if call := h.tried(claim).call; call.mode != "soft" {
		t.Errorf("behind the wait %+v goes", call)
	}
	h.answered(claim, refusalBy(leaseB), scriptTime(36.5))
	h.heardLast(heardLost, leaseB)
	h.noClaimFrom(36.5)
}

func TestLeaseRule11AReadThatIsNotAllowedEndsTheEpoch(t *testing.T) {
	h := newHeldLease(t, 1)
	h.isNotAllowed(h.changes, scriptTime(10))
	went := h.goesAll(10)
	h.answered(went["read"], barredAnswer, scriptTime(10.25))
	h.knows(leaseUnknown, 1)
	if call := h.callAt(15, "release"); call.epoch != 1 || call.mode != "release" {
		t.Errorf("the release is repeated as %+v", call)
	}
	h.newRightsAt(11.4)
	h.claim(false, scriptTime(11.4))
	if h.lease.heard.kind != heardNotAllowed {
		t.Errorf("with the rights the host hears %+v", h.lease.heard)
	}
	h.answered(h.goesAt(11.4, "release"), leaseAnswer{result: "done"}, scriptTime(11.5))
	h.answered(h.goesAt(11.5, "claim"), leaseHeldAnswer(2), scriptTime(11.75))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseY1TheHostHearsWhoHasTheRoleWhileItsClaimWaits(t *testing.T) {
	for _, part := range []uint32{0, leaseWhole / 2} {
		p := playLeaseScript(t, leaseScript{name: "Y1", starts: "none", beats: 90, calls: "claim@110 waits 1800", steps: "0 B takes, 1 host claim, 95 rights unseen, 100 host claim, 110 rights seen", until: 800}, part)
		if last := p.heard[len(p.heard)-1]; last != "lost B" {
			t.Errorf("the host hears %q", p.heard)
		}
	}
}

func TestLeaseRule8NobodyIsNoLossWhileAClaimIsOpen(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(true, scriptTime(10))
	h.answered(h.goesAt(10, "read"), leaseOf(leaseHolder{}, 2), scriptTime(10.25))
	h.heardLast(heardHeld, leaseHolder{})
	h.answered(h.goesAt(10.25, "claim"), leaseHeldAnswer(3), scriptTime(10.5))
	h.heardLast(heardHeld, leaseHolder{})
	h.knows(leaseOurs, 3)
}

func TestLeaseE5ARefusalThatCannotBePlacedBringsAClaim(t *testing.T) {
	for name, run := range map[string]struct {
		answer leaseAnswer
		word   leaseHeard
	}{
		"the other process has it": {refusalBy(leasePast), heardPending},
		"the session has it":       {refusalBy(leaseB), heardLost},
		"nobody has it":            {leaseHeldAnswer(3), heardHeld},
		"no answer":                {leaseAnswer{}, heardNothing},
	} {
		for _, overtaken := range []leaseAnswer{refusalBy(leasePast), refusalAway(leaseC, true)} {
			h := newLeaseHand(t)
			h.claim(false, scriptTime(0))
			claim := h.goesAt(0, "claim")
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(5)), leaseOf(leaseB, 2), scriptTime(5.25))
			h.answered(claim, overtaken, scriptTime(5.5))
			if !h.isWishOpen() {
				t.Errorf("%s: the refusal ends the wish", name)
				continue
			}
			next := h.goesAt(5.5, "claim")
			if run.answer.result != "" {
				h.answered(next, run.answer, scriptTime(5.75))
			} else {
				h.nextClaimAt(5.5, 10.5)
			}
			if h.lease.heard.kind != run.word {
				t.Errorf("%s: the host hears %+v", name, h.lease.heard)
			}
		}
	}
}

func TestLeaseK2TheFirstWaitBeginsWhenTheHostHearsPending(t *testing.T) {
	twin := leaseHolder{session: "me", process: "before"}
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.goesAt(0, "claim")
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(5)), leaseOf(twin, 1), scriptTime(5.25))
	claim := h.sent(leaseCall{verb: "claim", mode: "soft", word: h.word.number}, 0, scriptTime(6))
	h.answered(claim, refusalBy(twin), scriptTime(6.25))
	h.heardLast(heardPending, twin)
	h.nextClaimAt(6.25, 11.25)
}

func TestLeaseA1ARefusedEpochIsReleasedBesideAClaimThatWaits(t *testing.T) {
	h := newHeldLease(t, 1)
	h.answered(h.sent(leaseCall{verb: "claim", mode: "soft"}, 0, scriptTime(9)), waitsFor(24*time.Hour), scriptTime(9.25))
	h.isNotAllowed(h.changes, scriptTime(10))
	h.claim(false, scriptTime(10))
	if went := h.goesAll(10); went["release"] == 0 {
		t.Errorf("only %v go", went)
	}
}

func TestLeaseRule8NobodyIsLostOnceTheClaimHasToWait(t *testing.T) {
	for name, isLater := range map[string]bool{"the wait comes first": false, "the wait comes last": true} {
		h := newHeldLease(t, 1)
		h.claim(false, scriptTime(10))
		claim, read := h.goesAt(10, "claim"), h.sent(leaseCall{verb: "read"}, 0, scriptTime(15))
		waits := func() { h.answered(claim, waitsFor(1800*time.Second), scriptTime(15.25)) }
		if !isLater {
			waits()
			h.heardLast(heardHeld, leaseHolder{})
		}
		h.answered(read, leaseOf(leaseHolder{}, 2), scriptTime(15.25))
		if isLater {
			h.heardLast(heardHeld, leaseHolder{})
			waits()
		}
		if h.heardLast(heardLost, leaseHolder{}); !h.isWishOpen() {
			t.Errorf("%s: the wish is over", name)
		}
		h.answered(h.goesAt(1815.25, "claim"), leaseHeldAnswer(3), scriptTime(1815.5))
		h.heardLast(heardHeld, leaseHolder{})
	}
}

func TestLeaseK5SixthARestoredEpochIsFoundBehindASuperseded(t *testing.T) {
	for name, run := range map[string]struct{ isNamed, byReceipt bool }{
		"each look names it, and the release hears it": {true, false},
		"each look names it, and a receipt hears it":   {true, true},
		"no look named it, and the release hears it":   {false, false},
		"no look named it, and a receipt hears it":     {false, true},
	} {
		h := newHeldLease(t, 2)
		h.letsGo(false, scriptTime(10))
		h.answered(h.goesAt(10, "release"), waitsFor(1800*time.Second), scriptTime(10.25))
		h.beats(scriptTime(90))
		look := leaseOf(leaseMine, 2)
		if run.isNamed {
			look = leaseOf(leaseMine, 1)
		}
		h.answered(h.goesAt(90, "read"), look, scriptTime(90.25))
		at := 100.0
		if run.byReceipt {
			h.mailEnds(leaseMailEnd{epoch: 2, rights: h.changes, result: "superseded"}, scriptTime(at))
		} else {
			at = 1810.5
			h.answered(h.goesAt(1810.25, "release"), leaseAnswer{result: "superseded"}, scriptTime(at))
		}
		h.answered(h.goesAt(at, "read"), leaseOf(leaseMine, 1), scriptTime(at+0.25))
		release := h.goesAt(max(at+0.25, 1810.25), "release")
		if call := h.tried(release).call; call.epoch != 1 {
			t.Errorf("%s: the release names %d", name, call.epoch)
		}
		h.answered(release, leaseAnswer{result: "done"}, scriptTime(1811))
		if due := h.dueAt(1811); due.call.verb != "" {
			t.Errorf("%s: a %q goes behind the release", name, due.call.verb)
		}
	}
}

func TestLeaseRule8TheLookBehindASupersededGoesAgainUntilItIsAnswered(t *testing.T) {
	h := newHeldLease(t, 2)
	h.letsGo(false, scriptTime(3600))
	h.answered(h.goesAt(3600, "release"), leaseAnswer{result: "superseded"}, scriptTime(3600.25))
	for _, at := range []float64{3600.25, 3605.25, 3615.25, 3635.25} {
		h.goesAt(at, "read")
	}
	h.answered(h.goesAt(3659.25, "read"), leaseAnswer{result: "no_lease"}, scriptTime(3659.5))
	if due := h.dueAt(3700); due.call.verb != "" {
		t.Errorf("a %q goes behind the answer", due.call.verb)
	}
}

func TestLeaseK5SeventhTheLooksGoOnWhileTheReleaseWaits(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(10))
	h.goesAt(10, "release")
	h.answered(h.goesAt(15, "release"), waitsFor(1800*time.Second), scriptTime(15.25))
	h.claim(false, scriptTime(17))
	for at := 90.0; at < 1800; at += 90 {
		h.beats(scriptTime(at))
		h.answered(h.goesAt(at, "read"), leaseOf(leaseMine, 1), scriptTime(at+0.25))
		if !h.isWishOpen() || h.lease.heard.kind != heardNothing {
			t.Fatalf("at %v the host has heard %+v", at, h.lease.heard)
		}
	}
	h.answered(h.goesAt(1815.25, "release"), leaseAnswer{result: "done"}, scriptTime(1815.5))
	h.answered(h.goesAt(1815.5, "claim"), leaseHeldAnswer(2), scriptTime(1815.75))
	h.heardLast(heardHeld, leaseHolder{})
	if h.mail().step != leaseHold {
		t.Errorf("the mail is told %+v", h.mail())
	}
}

func TestLeaseK5EighthALookBesideAnOpenReleaseEndsNoWish(t *testing.T) {
	for _, byForce := range []bool{false, true} {
		h := newHeldLease(t, 1)
		h.letsGo(false, scriptTime(10))
		first := h.goesAt(10, "release")
		h.answered(h.goesAt(15, "release"), waitsFor(60*time.Second), scriptTime(15.25))
		h.claim(byForce, scriptTime(16))
		h.beats(scriptTime(20))
		h.answered(h.goesAt(20, "read"), leaseOf(leaseMine, 1), scriptTime(20.25))
		if !h.isWishOpen() || h.lease.heard.kind != heardNothing {
			t.Fatalf("by force %t: the host has heard %+v", byForce, h.lease.heard)
		}
		h.answered(first, leaseAnswer{result: "done"}, scriptTime(35))
		h.servesUntil(35, 41, map[string]leaseAnswer{"read": leaseOf(leaseHolder{}, 1), "claim": leaseHeldAnswer(2)})
		h.heardLast(heardHeld, leaseHolder{})
		h.knows(leaseOurs, 2)
	}
}

func TestLeaseK13TwentiethAnotherProcessTakesTheRoleBehindTheHolderOfALook(t *testing.T) {
	twin, other := leaseHolder{session: "me", process: "before"}, leaseHolder{session: "C", process: "c"}
	for _, isHeld := range []bool{false, true} {
		for _, asked := range []float64{10.25, 12, 14.75, 15} {
			h := newLeaseHand(t)
			if isHeld {
				h = newHeldLease(t, 1)
			}
			h.claim(false, scriptTime(10))
			claim := h.goesAt(10, "claim")
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(asked)), leaseOf(other, 2), scriptTime(15.25))
			if isHeld {
				h.heardLast(heardLost, other)
			}
			if !h.isWishOpen() && asked < 15 {
				t.Fatalf("held before %t: a read from %v ends the wish, and the claim of 10 can still win", isHeld, asked)
			}
			h.answered(claim, refusalBy(twin), scriptTime(16))
			h.answered(h.goesAt(16, "claim"), refusalBy(twin), scriptTime(16.25))
			h.heardLast(heardPending, twin)
			h.nextClaimAt(16.25, 21.25)
		}
	}
}

func TestLeaseK13TwentyFirstALookFromBeforeTheWordEndsNoWishByForce(t *testing.T) {
	h := newLeaseHand(t)
	old := h.sent(leaseCall{verb: "read"}, 0, scriptTime(1))
	h.claim(true, scriptTime(6))
	h.answered(h.goesAt(6, "read"), leaseAnswer{result: "no_lease"}, scriptTime(6.25))
	h.answered(h.goesAt(6.25, "claim"), waitsFor(30*time.Second), scriptTime(6.5))
	h.answered(old, leaseOf(leaseB, 1), scriptTime(14))
	if !h.isWishOpen() || h.lease.heard.kind != heardNothing {
		t.Fatalf("the look ends the wish: %+v", h.lease.heard)
	}
	h.answered(h.goesAt(36.5, "claim"), leaseHeldAnswer(2), scriptTime(36.75))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseK22SeventhTheLooksGoOnWhileTheClaimBehindNewRightsWaits(t *testing.T) {
	h := newHeldLease(t, 1)
	h.newRightsAt(10)
	h.answered(h.goesAt(10, "claim"), waitsFor(1800*time.Second), scriptTime(10.25))
	h.beats(scriptTime(90))
	h.answered(h.goesAt(90, "read"), leaseOf(leaseB, 2), scriptTime(90.25))
	h.heardLast(heardLost, leaseB)
	h.noClaimFrom(90.25)
}

func TestLeaseK22EighthALeaseThatWasHandedBackEndsNoWish(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(true, scriptTime(10))
	h.answered(h.goesAt(10, "release"), leaseAnswer{result: "done"}, scriptTime(10.25))
	h.claim(false, scriptTime(11))
	h.answered(h.goesAt(11, "claim"), waitsFor(1800*time.Second), scriptTime(11.25))
	h.beats(scriptTime(90))
	back := leaseOf(leaseMine, 1)
	back.handedBack = true
	h.answered(h.goesAt(90, "read"), back, scriptTime(90.25))
	if !h.isWishOpen() || h.lease.heard.kind != heardNothing {
		t.Fatalf("the look ends the wish: %+v", h.lease.heard)
	}
	h.answered(h.goesAt(1811.25, "claim"), leaseHeldAnswer(2), scriptTime(1811.5))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseA1ASoftWishStandsBehindANotAllowed(t *testing.T) {
	for name, starts := range map[string]func(h *leaseHand){
		"a hold": func(h *leaseHand) {},
		"a wish": func(h *leaseHand) { h.claim(true, scriptTime(9)) },
	} {
		h := newHeldLease(t, 1)
		starts(h)
		h.isNotAllowed(h.changes, scriptTime(10))
		h.newRightsAt(100)
		claim := h.goesAt(100, "claim")
		if call := h.tried(claim).call; call.mode != "soft" {
			t.Errorf("%s: a %s claim goes", name, call.mode)
		}
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(105)), leaseOf(leaseB, 2), scriptTime(105.25))
		if h.lease.heard.kind != heardNotAllowed {
			t.Errorf("%s: a look ends the wish while its claim is open: %+v", name, h.lease.heard)
		}
		h.answered(claim, leaseHeldAnswer(3), scriptTime(106))
		h.heardLast(heardHeld, leaseHolder{})
		if h.mail().step != leaseHold {
			t.Errorf("%s: the mail is told %+v", name, h.mail())
		}
	}
}

func TestLeaseA1NothingCountsThatWasKnownBeforeANotAllowed(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	claim := h.goesAt(0, "claim")
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(5)), leaseOf(leaseB, 1), scriptTime(5.25))
	h.answered(claim, barredClaim, scriptTime(6))
	h.newRightsAt(100)
	h.answered(h.goesAt(100, "claim"), waitsFor(1800*time.Second), scriptTime(100.25))
	h.heardLast(heardNotAllowed, leaseHolder{})
	if !h.isWishOpen() {
		t.Error("the holder from before the denial ends the wish")
	}
	h.beats(scriptTime(180))
	h.answered(h.goesAt(180, "read"), leaseOf(leaseB, 1), scriptTime(180.25))
	h.heardLast(heardLost, leaseB)
}

func TestLeaseK10SecondALookThatNamesTheEpochAgainBringsOneRelease(t *testing.T) {
	h := newHeldLease(t, 2)
	h.endsAt(10, "superseded")
	names := func(at float64) {
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(at-0.25)), leaseOf(leaseMine, 1), scriptTime(at))
	}
	names(10.25)
	first := h.goesAt(10.25, "release")
	names(12)
	if due := h.dueAt(12); due.call.verb == "release" {
		t.Error("a look shortens the pause of a release without an answer")
	}
	h.goesAt(15.25, "release")
	h.answered(first, leaseAnswer{result: "claim_again"}, scriptTime(16))
	for _, at := range []float64{20, 21, 22} {
		names(at)
		h.answered(h.goesAt(at, "release"), leaseAnswer{result: "claim_again"}, scriptTime(at+0.25))
		if due := h.dueAt(at + 0.25); due.call.verb == "release" {
			t.Errorf("a second release goes for the look at %v", at)
		}
	}
}

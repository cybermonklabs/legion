package nativeclient

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type refusedPlay struct {
	isForce, wasHeld bool
	answer           leaseAnswer
	isCrossed        bool
	isSilent         bool
	named            leaseAnswer
}

type refusedAnswer struct {
	at     time.Time
	number uint64
	answer leaseAnswer
}

func (p refusedPlay) plays(t *testing.T) (words []leaseNotice, claims []leaseCall, at []float64) {
	h := newLeaseHand(t)
	h.previous = leaseLast.session
	if p.wasHeld {
		h.claim(false, scriptTime(0))
		h.answered(h.goesAt(0, "claim"), leaseHeldAnswer(1), scriptTime(0.1))
		h.endsAt(5, "superseded")
		h.answered(h.goesAt(5, "read"), leaseOf(leaseB, 2), scriptTime(5.1))
	}
	h.claim(p.isForce, scriptTime(10))
	now, beat, last, epoch := scriptTime(10), scriptTime(90), h.lease.heard, uint64(2)
	var open []refusedAnswer
	for now.Before(scriptTime(610)) && len(claims) < 200 {
		next := beat
		due := h.next(now, leaseMail{})
		for ; due.call.verb != "" && len(claims) < 200; due = h.next(now, leaseMail{}) {
			var crossing uint64
			if due.call.verb == native.RoleCallVerbClaim && p.isCrossed {
				epoch++
				crossing = h.sent(leaseCall{verb: "read"}, 0, now)
			}
			number := h.sent(due.call, 0, now)
			if due.call.verb == native.RoleCallVerbRead {
				look := leaseOf(p.answer.holder, epoch)
				look.handedBack, look.isAway = p.answer.handedBack, p.answer.isAway
				if p.named.result != "" {
					look = p.named
				}
				open = append(open, refusedAnswer{now.Add(100 * time.Millisecond), number, look})
				continue
			}
			if crossing != 0 {
				open = append(open, refusedAnswer{now.Add(100 * time.Millisecond), crossing, leaseOf(leaseC, epoch)})
			}
			claims, at = append(claims, due.call), append(at, now.Sub(scriptTime(10)).Seconds())
			if !p.isSilent || len(claims)%2 != 0 {
				open = append(open, refusedAnswer{now.Add(200 * time.Millisecond), number, p.answer})
			}
		}
		if !due.at.IsZero() && due.at.Before(next) {
			next = due.at
		}
		slices.SortStableFunc(open, func(a, b refusedAnswer) int { return a.at.Compare(b.at) })
		switch {
		case len(open) != 0 && !open[0].at.After(next):
			a := open[0]
			open, now = open[1:], a.at
			h.answered(a.number, a.answer, now)
		case next.Equal(beat):
			now, beat = beat, beat.Add(90*time.Second)
			h.beats(now)
		default:
			now = next
			h.waited(now)
		}
		if h.lease.heard != last {
			last = h.lease.heard
			words = append(words, last)
		}
	}
	return words, claims, at
}

func TestLeaseTheSameRefusalForTenMinutes(t *testing.T) {
	with := func(h leaseHolder, isBack, isAway bool) leaseAnswer {
		a := refusalBy(h)
		a.handedBack, a.isAway = isBack, isAway
		return a
	}
	for name, run := range map[string]struct {
		answer leaseAnswer
		word   leaseHeard
	}{
		"B":                               {with(leaseB, false, false), heardLost},
		"B, gone":                         {with(leaseB, false, true), heardLost},
		"B, who has handed it back":       {with(leaseB, true, false), heardPending},
		"B, gone, who has handed it back": {with(leaseB, true, true), heardPending},
		"another process":                 {with(leasePast, false, false), heardPending},
		"another process, gone":           {with(leasePast, false, true), heardPending},
		"another process, handed back":    {with(leasePast, true, false), heardPending},
		"the last session":                {with(leaseLast, false, false), heardLost},
		"the last session, gone":          {with(leaseLast, false, true), heardLost},
		"the last session, handed back":   {with(leaseLast, true, false), heardPending},
		"nobody":                          {with(leaseHolder{}, false, false), heardLost},
		"this process":                    {with(leaseMine, false, false), heardHeld},
	} {
		for i := range 8 {
			p := refusedPlay{isForce: i&1 != 0, wasHeld: i&2 != 0, isSilent: i&4 != 0, answer: run.answer}
			if p.wasHeld && run.word == heardHeld {
				continue
			}
			words, claims, _ := p.plays(t)
			by := 6 * time.Second
			if run.word == heardHeld {
				by = 171 * time.Second
			}
			if len(words) == 0 || words[0].at.After(scriptTime(10).Add(by)) || words[0].kind != run.word || words[0].holder != run.answer.holder && run.word != heardHeld {
				t.Errorf("%s, %+v: the host hears %+v, and it should hear %d within %v", name, p, words, run.word, by)
			}
			if len(claims) > 40 {
				t.Errorf("%s, %+v: %d claims in ten minutes", name, p, len(claims))
			}
			if n := len(slices.DeleteFunc(claims, func(c leaseCall) bool { return c.mode != native.RoleClaimModeHard })); n > 1 {
				t.Errorf("%s, %+v: %d claims by force", name, p, n)
			}
		}
	}
}

func TestLeaseTheClaimsBehindARefusalKeepTheirPauses(t *testing.T) {
	back, gone := refusalAway(leaseB, false), refusalAway(leaseB, true)
	both := back
	both.isAway = true
	pending, atOnce := []float64{0, 5, 10, 20, 40, 60, 60, 60}, []float64{0, 0, 5, 10, 20, 40, 60, 60, 60}
	for name, run := range map[string]struct {
		play   refusedPlay
		pauses []float64
	}{
		"B hands it back":                      {refusedPlay{answer: back}, pending},
		"B has gone and handed it back":        {refusedPlay{answer: both}, pending},
		"the same by force":                    {refusedPlay{answer: both, isForce: true}, atOnce},
		"each refusal is overtaken":            {refusedPlay{answer: back, isCrossed: true}, atOnce},
		"the same, and B has gone":             {refusedPlay{answer: gone, isCrossed: true}, atOnce},
		"overtaken by force, and B has gone":   {refusedPlay{answer: gone, isCrossed: true, isForce: true}, atOnce},
		"another process, and it is overtaken": {refusedPlay{answer: refusalBy(leasePast), isCrossed: true}, atOnce},
	} {
		_, claims, at := run.play.plays(t)
		if len(claims) < len(run.pauses) || len(claims) > 20 {
			t.Errorf("%s: %d claims go, at %.80v", name, len(claims), at)
			continue
		}
		for i, least := range run.pauses[1:] {
			if got := at[i+1] - at[i]; got < least || got > least*1.25+1 {
				t.Errorf("%s: the claims go at %v, and pause %d is %v and not %v", name, at, i+1, got, least)
				break
			}
		}
	}
}

func TestLeaseARefusalWithoutTheMarkEndsTheWishBesideAnOpenClaim(t *testing.T) {
	for _, isForce := range []bool{false, true} {
		h, from := newLeaseHand(t), 10.0
		h.claim(isForce, scriptTime(10))
		if isForce {
			from = 10.2
			h.answered(h.goesAt(10, "read"), leaseOf(leaseB, 1), scriptTime(10.1))
			h.answered(h.goesAt(10.1, "claim"), refusalAway(leaseB, true), scriptTime(10.2))
			if h.lease.heard.kind != heardNothing || h.isForcing() {
				t.Errorf("the refusal of the claim by force: the host has heard %+v", h.lease.heard)
			}
		}
		open, at := h.nextClaim(from)
		last, at := h.nextClaim(at)
		h.answered(last, refusalAway(leaseB, true), scriptTime(at+0.25))
		h.heardLast(heardLost, leaseB)
		if h.isWishOpen() {
			t.Errorf("by force %v: the wish is open", isForce)
		}
		h.answered(open, leaseHeldAnswer(3), scriptTime(at+1))
		h.heardLast(heardLost, leaseB)
		if due := h.dueAt(at + 1); due.call.verb != "release" || due.call.epoch != 3 {
			t.Errorf("by force %v: the claim wins behind the end, and %+v is due", isForce, due)
		}
	}
}

func TestLeaseAnOutageLeavesTheWishToTheNextLook(t *testing.T) {
	for name, plays := range map[string]func(h *leaseHand){
		"the first claim has no answer, and the second has to wait": func(h *leaseHand) {
			second, at := h.nextClaim(10.5)
			h.answered(second, waitsFor(40*time.Minute), scriptTime(at+0.25))
		},
		"the newest open claim gets its answer behind the twelve minutes of an older one": func(h *leaseHand) {
			second, at := h.nextClaim(10.5)
			third, at := h.nextClaim(at)
			h.answered(third, waitsFor(40*time.Minute), scriptTime(at+0.25))
			h.servesUntil(at+0.25, 731, nil)
			h.answered(second, waitsFor(40*time.Minute), scriptTime(731))
		},
	} {
		for _, run := range []struct {
			look leaseAnswer
			word leaseHeard
		}{
			{leaseOf(leaseMine, 3), heardHeld}, {leaseOf(leaseB, 2), heardLost},
		} {
			h := newLeaseHand(t)
			h.tellsLost, h.wrong = true, func(what string) { t.Errorf("%s: %s", name, what) }
			h.claim(false, scriptTime(10))
			h.goesAt(10, "claim")
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(10.25)), leaseOf(leaseB, 2), scriptTime(10.5))
			plays(h)
			for at := h.seen.at.Sub(leaseStart).Seconds(); at < 1800; at += 90 {
				h.servesUntil(at, at+89, nil)
				h.beats(scriptTime(at + 89.5))
			}
			if !h.isWishOpen() || h.lease.heard.kind != heardNothing {
				t.Errorf("%s: nothing is answered for half an hour, and the host has heard %+v", name, h.lease.heard)
			}
			look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(1900))
			h.answered(look, run.look, scriptTime(1900.25))
			if h.lease.heard.kind != run.word || h.isWishOpen() {
				t.Errorf("%s: a read names %+v, and the host has heard %+v", name, run.look.holder, h.lease.heard)
			}
		}
	}
}

func TestLeaseALookBehindABlindForceSettlesItAfterAnOutage(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(10))
	h.answered(h.goesAt(10, "read"), leaseAnswer{result: "no_lease"}, scriptTime(10.1))
	h.goesAt(10.1, "claim")
	look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(12))
	h.servesUntil(12, 731, nil)
	if !h.isWishOpen() {
		t.Fatal("the wish is over, and nothing has been answered")
	}
	h.answered(look, leaseOf(leaseB, 2), scriptTime(731))
	h.heardLast(heardLost, leaseB)
}

func TestLeaseAForceThatNamesAnEpochEndsWithAnyNewerHolder(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(10))
	h.answered(h.goesAt(10, "read"), leaseOf(leaseB, 1), scriptTime(10.1))
	h.goesAt(10.1, "claim")
	h.disconnects(scriptTime(10.5))
	h.connects(scriptTime(11))
	h.answered(h.goesAt(11, "claim"), waitsFor(time.Minute), scriptTime(11.2))
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(12)), leaseOf(leaseC, 2), scriptTime(12.1))
	h.heardLast(heardLost, leaseC)
	if h.isWishOpen() {
		t.Fatal("the claim that is still out keeps the wish open, and it can win nothing any more")
	}
	h.noClaimFrom(12.1)
}

func TestLeaseAnOvertakenRefusalTakesBackAnEarlierAnswer(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), refusalBy(leasePast), scriptTime(0.25))
	h.heardLast(heardPending, leasePast)
	claim, at := h.nextClaim(0.25)
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(at+0.1)), leaseOf(leaseC, 3), scriptTime(at+0.2))
	h.answered(claim, refusalAway(leaseB, true), scriptTime(at+0.3))
	if !h.isWishOpen() {
		t.Fatal("the overtaken refusal of one who has gone ends the wish")
	}
	h.heardLast(heardPending, leasePast)
	next, at := h.nextClaim(at + 0.3)
	h.answered(next, refusalBy(leaseC), scriptTime(at+0.25))
	h.heardLast(heardLost, leaseC)
}

func TestLeaseALookFromBeforeTheWordEndsNoWishThatWaitsForItsPause(t *testing.T) {
	h := newLeaseHand(t)
	forced := func(at float64) {
		h.claim(true, scriptTime(at))
		h.answered(h.goesAt(at, "read"), leaseOf(leaseB, 1), scriptTime(at+0.1))
		h.answered(h.goesAt(at+0.1, "claim"), refusalAway(leaseB, true), scriptTime(at+0.2))
	}
	forced(0)
	h.answered(h.goesAt(0.2, "claim"), refusalAway(leaseB, true), scriptTime(0.3))
	h.heardLast(heardLost, leaseB)
	look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(14))
	forced(21)
	h.answered(look, leaseOf(leaseC, 2), scriptTime(22))
	if !h.isWishOpen() {
		t.Fatal("a read from before the host's word ends its wish")
	}
	claim, at := h.nextClaim(22)
	h.answered(claim, leaseHeldAnswer(3), scriptTime(at+0.25))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseAnEarlierRefusalBringsNoClaimBesideTheLast(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(10))
	first := h.goesAt(10, "claim")
	second := h.goesAt(15, "claim")
	h.answered(first, refusalBy(leaseB), scriptTime(17))
	h.answered(h.goesAt(17, "read"), leaseOf(leaseB, 2), scriptTime(17.1))
	if due := h.dueAt(17.1); due.call.verb == "claim" {
		t.Fatalf("beside a claim of two seconds ago %+v goes", due.call)
	}
	h.answered(second, refusalBy(leaseB), scriptTime(17.5))
	h.heardLast(heardLost, leaseB)
}

func TestLeaseAnOvertakenHandBackWaitsForItsPause(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	older := h.goesAt(0, "claim")
	h.claim(false, scriptTime(5))
	second := h.goesAt(5, "claim")
	h.answered(older, leaseHeldAnswer(1), scriptTime(5.25))
	h.answered(second, refusalAway(leaseB, false), scriptTime(5.5))
	claim := h.goesAt(5.5, "claim")
	h.endsAt(5.75, "superseded")
	h.answered(h.goesAt(5.75, "read"), leaseOf(leaseB, 2), scriptTime(6))
	h.answered(claim, refusalAway(leaseB, false), scriptTime(6.25))
	if _, at := h.nextClaim(6.25); at < 11 {
		t.Fatalf("the claim behind a second hand-back goes at %v", at)
	}
}

func TestLeaseAForceThatHasToWaitGivesWayWhateverAnEarlierTryHasHeard(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(10))
	h.answered(h.goesAt(10, "read"), leaseOf(leaseB, 1), scriptTime(10.25))
	first := h.goesAt(10.25, "claim")
	h.answered(h.goesAt(15.25, "claim"), waitsFor(30*time.Minute), scriptTime(15.5))
	look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(15.6))
	h.answered(first, refusalAway(leaseB, false), scriptTime(15.7))
	h.answered(look, awayOf(leaseB, 2, false), scriptTime(15.8))
	if call := h.callAt(15.5+30*60, "claim"); call.mode != native.RoleClaimModeSoft {
		t.Fatalf("behind the wait %+v goes, and B has had the role anew since", call)
	}
}

func TestLeaseAnotherProcessIsToldBesideAnOpenClaim(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(10))
	first := h.goesAt(10, "claim")
	open := h.goesAt(15, "claim")
	h.answered(first, waitsFor(time.Minute), scriptTime(15.1))
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(15.2)), leaseOf(leasePast, 2), scriptTime(15.3))
	h.heardLast(heardPending, leasePast)
	if !h.isWishOpen() {
		t.Fatal("pending ends the wish")
	}
	h.answered(open, leaseHeldAnswer(3), scriptTime(15.5))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseAClaimThatIsToldToWaitMayHaveWon(t *testing.T) {
	for name, wait := range map[string]time.Duration{"for no time": 0, "for five seconds": 5 * time.Second, "for a minute": time.Minute} {
		h := newLeaseHand(t)
		h.tellsLost, h.wrong = true, func(what string) { t.Errorf("%s: %s", name, what) }
		h.claim(false, scriptTime(10))
		claim := h.goesAt(10, "claim")
		look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(10.05))
		h.answered(claim, waitsFor(wait), scriptTime(10.1))
		h.answered(look, leaseOf(leaseB, 2), scriptTime(10.5))
		h.dueAt(10.5)
		if h.lease.heard.kind != heardNothing || !h.isWishOpen() {
			t.Errorf("%s: a read from beside the claim names B, and the host has heard %+v", name, h.lease.heard)
			continue
		}
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(16)), leaseOf(leaseMine, 3), scriptTime(16.1))
		h.heardLast(heardHeld, leaseHolder{})
	}
	for _, wait := range []time.Duration{time.Second, 5 * time.Second, time.Minute} {
		h := newLeaseHand(t)
		h.tellsLost, h.wrong = true, func(what string) { t.Errorf("a wait of %v: %s", wait, what) }
		h.claim(false, scriptTime(10))
		h.answered(h.goesAt(10, "claim"), waitsFor(wait), scriptTime(10.1))
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(10.2)), leaseOf(leaseB, 2), scriptTime(10.3))
		h.heardLast(heardLost, leaseB)
		h.noClaimFrom(10.3)
	}
	for _, wait := range []time.Duration{time.Second, 5 * time.Second, time.Minute} {
		words, claims, _ := refusedPlay{answer: waitsFor(wait), named: leaseOf(leaseB, 2)}.plays(t)
		if len(words) != 1 || words[0].kind != heardLost || words[0].holder != leaseB || words[0].at.After(scriptTime(181)) {
			t.Errorf("each claim is told to wait %v: the host hears %+v, and %d claims go", wait, words, len(claims))
		}
	}
}

func TestLeaseAForgottenForceIsSettledByAnyLookBehindIt(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(10))
	h.answered(h.goesAt(10, "read"), leaseAnswer{result: "no_lease"}, scriptTime(10.1))
	h.goesAt(10.1, "claim")
	h.isNotAllowed(h.changes, scriptTime(10.3))
	h.changesRights(scriptTime(10.5))
	h.connects(scriptTime(10.5))
	h.answered(h.goesAt(10.5, "claim"), waitsFor(40*time.Minute), scriptTime(10.7))
	look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(12))
	h.servesUntil(12, 730.5, nil)
	h.waited(scriptTime(730.5))
	if !h.isWishOpen() {
		t.Fatalf("the wish is over, and nothing has been answered: %+v", h.lease.heard)
	}
	h.answered(look, leaseOf(leaseB, 2), scriptTime(731))
	h.heardLast(heardLost, leaseB)
}

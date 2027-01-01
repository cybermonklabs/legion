package nativeclient

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type refusedPlay struct {
	isForce, wasHeld bool
	answer           leaseAnswer
	isCrossed        bool
	isSilent         bool
	named            leaseAnswer
	isUnread         bool
	readTakes        time.Duration
	isLookedAt       bool
	answersEach      int
}

type refusedAnswer struct {
	at     time.Time
	number uint64
	answer leaseAnswer
}

func (p refusedPlay) plays(t *testing.T) (words []leaseNotice, claims []leaseCall, at, looks []float64) {
	words, claims, at, looks, _ = p.playsWith(newLeaseHand(t))
	return words, claims, at, looks
}

func (p refusedPlay) playsWith(h *leaseHand) (words []leaseNotice, claims []leaseCall, at, looks []float64, isOpen bool) {
	const most = 700
	readTakes := max(p.readTakes, 100*time.Millisecond)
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
	for now.Before(scriptTime(610)) && len(claims) < most {
		next := beat
		due := h.next(now, leaseMail{})
		for ; due.call.verb != "" && len(claims) < most; due = h.next(now, leaseMail{}) {
			var crossing uint64
			if due.call.verb == native.RoleCallVerbClaim && p.isCrossed {
				epoch++
				crossing = h.sent(leaseCall{verb: "read"}, 0, now)
			}
			if due.call.verb == native.RoleCallVerbClaim && p.isUnread && len(claims) == 0 {
				open = append(open, refusedAnswer{now.Add(300 * time.Millisecond), h.sent(leaseCall{verb: "read"}, 0, now), p.named})
			}
			number := h.sent(due.call, 0, now)
			if due.call.verb == native.RoleCallVerbClaim && p.isLookedAt {
				crossing = h.sent(leaseCall{verb: "read"}, 0, now)
				open = append(open, refusedAnswer{now.Add(100 * time.Millisecond), crossing, p.named})
				crossing = 0
			}
			if due.call.verb == native.RoleCallVerbRead {
				look := leaseOf(p.answer.holder, epoch)
				look.handedBack, look.isAway = p.answer.handedBack, p.answer.isAway
				if p.named.result != "" {
					look = p.named
				}
				if looks = append(looks, now.Sub(scriptTime(10)).Seconds()); !p.isUnread {
					open = append(open, refusedAnswer{now.Add(readTakes), number, look})
				}
				continue
			}
			if crossing != 0 {
				open = append(open, refusedAnswer{now.Add(100 * time.Millisecond), crossing, leaseOf(leaseC, epoch)})
			}
			claims, at = append(claims, due.call), append(at, now.Sub(scriptTime(10)).Seconds())
			if (!p.isSilent || len(claims)%2 != 0) && (p.answersEach == 0 || len(claims)%p.answersEach == 1) {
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
	return words, claims, at, looks, h.isWishOpen()
}

func looksWithin(d time.Duration) int {
	n, pause := 1, 5*time.Second
	for d -= pause; d >= 0; d -= pause {
		n, pause = n+1, min(2*pause, 24*time.Second)
	}
	return n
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
			words, claims, _, looks := p.plays(t)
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
			if most := looksWithin(10 * time.Minute); len(looks) > most {
				t.Errorf("%s, %+v: %d reads in ten minutes, and rule 5 allows %d", name, p, len(looks), most)
			}
			if n := len(slices.DeleteFunc(claims, func(c leaseCall) bool { return c.mode != native.RoleClaimModeHard })); n > 1 {
				t.Errorf("%s, %+v: %d claims by force", name, p, n)
			}
		}
	}
}

func TestLeaseTheReadsBesideClaimsThatWaitKeepTheirPauses(t *testing.T) {
	const span, beats, slow = 10 * time.Minute, 6, 6 * time.Second
	for _, wait := range []time.Duration{0, 3 * time.Second, 30 * time.Second, 2 * time.Minute} {
		for i := range 4 {
			p := refusedPlay{isForce: i&1 != 0, wasHeld: i&2 != 0, answer: waitsFor(wait), named: leaseOf(leaseB, 2)}
			p.isUnread = true
			most := looksWithin(span)
			if _, _, _, looks := p.plays(t); len(looks) > most {
				t.Errorf("each claim is told to wait %v, and only the read beside the first one is answered: %d reads in ten minutes, and rule 5 allows %d: %+v", wait, len(looks), most, p)
			}
			p.isUnread, p.readTakes, most = false, slow, most+beats*looksWithin(slow)
			if _, _, _, looks := p.plays(t); len(looks) > most {
				t.Errorf("each claim is told to wait %v, and each read takes six seconds: %d reads in ten minutes, and rule 5 allows %d: %+v", wait, len(looks), most, p)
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
		_, claims, at, _ := run.play.plays(t)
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
		"a read behind the wait of the second names B two seconds after the first": func(h *leaseHand) {
			h.disconnects(scriptTime(10.6))
			h.connects(scriptTime(10.7))
			h.answered(h.goesAt(10.7, "claim"), waitsFor(40*time.Minute), scriptTime(10.9))
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(12)), leaseOf(leaseB, 2), scriptTime(12.1))
		},
	} {
		for _, run := range []struct {
			look    leaseAnswer
			word    leaseHeard
			isTwice bool
		}{
			{leaseOf(leaseMine, 3), heardHeld, false}, {leaseOf(leaseB, 2), heardLost, false},
			{leaseOf(leaseMine, 3), heardHeld, true}, {leaseOf(leaseB, 2), heardLost, true},
		} {
			h := newLeaseHand(t)
			h.tellsLost, h.wrong = true, func(what string) { t.Errorf("%s: %s", name, what) }
			h.claim(false, scriptTime(10))
			h.goesAt(10, "claim")
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(10.25)), leaseOf(leaseB, 2), scriptTime(10.5))
			plays(h)
			for at := h.seen.at.Sub(leaseStart).Seconds(); at < 1800; at += 90 {
				h.servesUntil(at, at+89, nil)
				if h.beats(scriptTime(at + 89.5)); run.isTwice && at > 900 && at < 990 {
					h.claim(false, scriptTime(at+89.75))
				}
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
	h.beats(scriptTime(16))
	h.answered(h.goesAt(20, "read"), leaseOf(leasePast, 2), scriptTime(20.1))
	h.heardLast(heardPending, leasePast)
	if !h.isWishOpen() {
		t.Fatal("pending ends the wish")
	}
	h.answered(open, leaseHeldAnswer(3), scriptTime(20.5))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseAnotherProcessIsToldBesideAYoungClaim(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(10))
	first := h.sent(h.callAt(10, "claim"), leaseWhole, scriptTime(10))
	h.beats(scriptTime(14))
	look := h.goesAt(15, "read")
	h.goesAt(20, "claim")
	h.answered(first, waitsFor(time.Minute), scriptTime(20.5))
	h.answered(look, leaseOf(leasePast, 2), scriptTime(21))
	h.heardLast(heardPending, leasePast)
}

func TestLeaseALookBehindEachClaimLeavesThePauses(t *testing.T) {
	marked := func(h leaseHolder, isBack, isAway bool) leaseAnswer {
		a := refusalBy(h)
		a.handedBack, a.isAway = isBack, isAway
		return a
	}
	looks := map[string]leaseAnswer{
		"B": leaseOf(leaseB, 2), "B, gone": awayOf(leaseB, 2, true), "B, back": awayOf(leaseB, 2, false), "C": leaseOf(leaseC, 2),
		"nobody": leaseOf(leaseHolder{}, 2), "no lease": {result: "no_lease"}, "another process": leaseOf(leasePast, 2),
	}
	refusals := map[string]leaseAnswer{
		"B": refusalBy(leaseB), "B, gone": marked(leaseB, false, true), "B, back": marked(leaseB, true, false),
		"B, gone and back": marked(leaseB, true, true), "another process": refusalBy(leasePast),
	}
	for seen, look := range looks {
		for said, refusal := range refusals {
			for _, p := range []refusedPlay{{}, {isForce: true}, {wasHeld: true}} {
				for _, p.answersEach = range []int{0, 2, 3} {
					p.isLookedAt, p.named, p.answer = true, look, refusal
					_, claims, at, _, isOpen := p.playsWith(newLeaseHand(t))
					what := fmt.Sprintf("a read names %s, a claim is refused by %s, by force %v, held %v, one answer in %d", seen, said, p.isForce, p.wasHeld, max(p.answersEach, 1))
					if len(claims) > 40 {
						t.Errorf("%s: %d claims in ten minutes", what, len(claims))
					}
					for i, last := range append(at, 600)[1:] {
						if last-at[i] > 90 && (i+1 < len(at) || isOpen) {
							t.Errorf("%s: no claim goes for %.0f seconds after %.0f, and the wish is open", what, last-at[i], at[i])
						}
					}
				}
			}
		}
	}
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
		words, claims, _, _ := refusedPlay{answer: waitsFor(wait), named: leaseOf(leaseB, 2)}.plays(t)
		if len(words) != 1 || words[0].kind != heardLost || words[0].holder != leaseB || words[0].at.After(scriptTime(181)) {
			t.Errorf("each claim is told to wait %v: the host hears %+v, and %d claims go", wait, words, len(claims))
		}
	}
}

func TestLeaseEachClaimThatIsOutCanStillWin(t *testing.T) {
	for name, plays := range map[string]func(h *leaseHand) (at float64){
		"a new connection between the claims": func(h *leaseHand) float64 {
			h.claim(false, scriptTime(10))
			h.goesAt(10, "claim")
			h.claim(false, scriptTime(10.5))
			h.disconnects(scriptTime(10.8))
			h.connects(scriptTime(11))
			second, at := h.nextClaim(11)
			h.answered(second, waitsFor(2*time.Minute), scriptTime(at+0.1))
			return at + 0.2
		},
		"a new connection, and one word": func(h *leaseHand) float64 {
			h.claim(false, scriptTime(10))
			h.goesAt(10, "claim")
			h.disconnects(scriptTime(10.8))
			h.connects(scriptTime(11))
			second, at := h.nextClaim(11)
			h.answered(second, waitsFor(2*time.Minute), scriptTime(at+0.1))
			return at + 0.2
		},
		"new rights, and one word": func(h *leaseHand) float64 {
			h.claim(false, scriptTime(10))
			h.goesAt(10, "claim")
			h.changesRights(scriptTime(10.8))
			h.connects(scriptTime(11))
			second, at := h.nextClaim(11)
			h.answered(second, waitsFor(2*time.Minute), scriptTime(at+0.1))
			return at + 0.2
		},
		"by force with an epoch, and then softly": func(h *leaseHand) float64 {
			h.claim(true, scriptTime(9))
			h.answered(h.goesAt(9, "read"), leaseOf(leaseB, 1), scriptTime(9.5))
			h.goesAt(10, "claim")
			h.claim(false, scriptTime(10.5))
			h.disconnects(scriptTime(10.8))
			h.connects(scriptTime(11))
			second, at := h.nextClaim(11)
			h.answered(second, waitsFor(2*time.Minute), scriptTime(at+0.1))
			return at + 0.2
		},
		"by force with an epoch": func(h *leaseHand) float64 {
			h.claim(true, scriptTime(9))
			h.answered(h.goesAt(9, "read"), leaseOf(leaseB, 1), scriptTime(9.5))
			h.goesAt(10, "claim")
			h.disconnects(scriptTime(10.8))
			h.connects(scriptTime(11))
			second, at := h.nextClaim(11)
			h.answered(second, waitsFor(2*time.Minute), scriptTime(at+0.1))
			return at + 0.2
		},
		"an older try has been told to wait": func(h *leaseHand) float64 {
			h.claim(false, scriptTime(5))
			older := h.goesAt(5, "claim")
			_, at := h.nextClaim(5)
			h.answered(older, waitsFor(2*time.Minute), scriptTime(at+0.5))
			h.claim(false, scriptTime(at+1))
			return at + 1.5
		},
	} {
		for _, isStored := range []bool{true, false} {
			h := newLeaseHand(t)
			h.tellsLost, h.wrong = true, func(what string) { t.Errorf("%s: %s", name, what) }
			at := plays(h)
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(at)), leaseOf(leaseB, 2), scriptTime(at+0.1))
			h.dueAt(at + 0.1)
			if h.lease.heard.kind != heardNothing || !h.isWishOpen() {
				t.Errorf("%s: a claim of a second ago can still win, and the host has heard %+v", name, h.lease.heard)
				continue
			}
			look, word := leaseOf(leaseB, 2), heardLost
			if isStored {
				look, word = leaseOf(leaseMine, 3), heardHeld
			}
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(90)), look, scriptTime(90.1))
			if h.lease.heard.kind != word || h.isWishOpen() {
				t.Errorf("%s: the next heartbeat's read names %+v, and the host has heard %+v", name, look.holder, h.lease.heard)
			}
		}
	}
}

func TestLeaseARefusalOfAnOlderWordShowsAHandBackToo(t *testing.T) {
	for _, isTwice := range []bool{true, false} {
		for name, refusal := range map[string]leaseAnswer{"B hands it back": refusalAway(leaseB, false), "another process": refusalBy(leasePast)} {
			h := newLeaseHand(t)
			h.tellsLost, h.wrong = true, func(what string) { t.Errorf("%s: %s", name, what) }
			h.claim(false, scriptTime(5))
			first := h.goesAt(5, "claim")
			second, at := h.nextClaim(5)
			h.answered(first, waitsFor(2*time.Minute), scriptTime(at+0.5))
			if isTwice {
				h.claim(false, scriptTime(at+1))
			}
			look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(at+1.25))
			h.answered(second, refusal, scriptTime(at+1.5))
			h.heardLast(heardPending, refusal.holder)
			h.answered(look, leaseOf(leaseB, 2), scriptTime(at+1.75))
			h.dueAt(at + 1.75)
			if h.lease.heard.kind == heardLost || !h.isWishOpen() {
				t.Errorf("%s, two words %v: the wish has heard it, and the host has heard %+v", name, isTwice, h.lease.heard)
				continue
			}
			if call := h.callAt(at+0.5+120, "claim"); call.mode != native.RoleClaimModeSoft {
				t.Errorf("%s: %+v goes", name, call)
			}
		}
	}
}

func TestLeaseTheLastRefusalOfAnOlderWordTellsThatTheRoleIsPending(t *testing.T) {
	both := refusalAway(leaseB, false)
	both.isAway = true
	for name, refusal := range map[string]leaseAnswer{"B hands it back": refusalAway(leaseB, false), "B has gone and handed it back": both, "another process": refusalBy(leasePast)} {
		h := newLeaseHand(t)
		h.claim(false, scriptTime(10))
		claim := h.goesAt(10, "claim")
		h.claim(false, scriptTime(11))
		h.answered(claim, refusal, scriptTime(12))
		if h.lease.heard.kind != heardPending || h.lease.heard.holder != refusal.holder || !h.isWishOpen() {
			t.Errorf("%s: the host has heard %+v", name, h.lease.heard)
		}
		if _, at := h.nextClaim(12); at > 18 {
			t.Errorf("%s: the claim for the new word goes at %v", name, at)
		}
	}
}

func TestLeaseAYoungClaimOutlivesTheNextOnesRefusal(t *testing.T) {
	for _, isStored := range []bool{false, true} {
		h := newLeaseHand(t)
		h.tellsLost, h.wrong = true, func(what string) { t.Errorf("stored %v: %s", isStored, what) }
		h.claim(false, scriptTime(10))
		h.goesAt(10, "claim")
		h.disconnects(scriptTime(10.8))
		h.connects(scriptTime(11))
		h.answered(h.goesAt(11, "claim"), refusalBy(leaseB), scriptTime(11.1))
		h.dueAt(11.1)
		h.servesUntil(11.1, 14.9, map[string]leaseAnswer{"claim": refusalBy(leaseB), "read": leaseOf(leaseB, 2)})
		if h.lease.heard.kind != heardNothing || !h.isWishOpen() {
			t.Fatalf("stored %v: the claim of 10 is out, and the host has heard %+v", isStored, h.lease.heard)
		}
		answers, word := map[string]leaseAnswer{"claim": refusalBy(leaseB), "read": leaseOf(leaseB, 2)}, heardLost
		if isStored {
			answers, word = map[string]leaseAnswer{"claim": leaseHeldAnswer(3), "read": leaseOf(leaseMine, 3)}, heardHeld
		}
		h.servesUntil(14.9, 18, answers)
		if h.lease.heard.kind != word || h.isWishOpen() {
			t.Errorf("stored %v: the five seconds are over, and the host has heard %+v", isStored, h.lease.heard)
		}
	}
}

func TestLeaseAYoungClaimByForceOutlivesALookBehindIt(t *testing.T) {
	for _, isStored := range []bool{false, true} {
		h := newLeaseHand(t)
		h.tellsLost, h.wrong = true, func(what string) { t.Errorf("stored %v: %s", isStored, what) }
		h.claim(true, scriptTime(10))
		h.answered(h.goesAt(10, "read"), leaseAnswer{result: "no_lease"}, scriptTime(10.1))
		h.goesAt(10.1, "claim")
		h.disconnects(scriptTime(10.8))
		h.connects(scriptTime(10.9))
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(10.9)), leaseOf(leaseB, 2), scriptTime(11))
		h.dueAt(11)
		if h.lease.heard.kind != heardNothing || !h.isWishOpen() {
			t.Fatalf("a claim by force of a second ago is out, and the host has heard %+v", h.lease.heard)
		}
		look, word, claimed := leaseOf(leaseB, 2), heardLost, h.claimed.order
		if isStored {
			look, word = leaseOf(leaseMine, 3), heardHeld
		}
		due := h.dueAt(11)
		if due.call.verb != "" || due.at.Before(scriptTime(15.1)) || due.at.After(scriptTime(18)) {
			t.Fatalf("%+v is due before the five seconds are over", due)
		}
		at := due.at.Sub(leaseStart).Seconds()
		h.answered(h.goesAt(at, "read"), look, scriptTime(at+0.1))
		h.dueAt(at + 0.1)
		if h.lease.heard.kind != word || !isStored && h.claimed.order != claimed {
			t.Errorf("stored %v: the host has heard %+v", isStored, h.lease.heard)
		}
	}
}

func TestLeaseARefusalCountsFromWhenItsClaimWent(t *testing.T) {
	h := newLeaseHand(t)
	h.tellsLost, h.wrong = true, func(what string) { t.Error(what) }
	h.claim(false, scriptTime(10))
	h.goesAt(10, "claim")
	h.disconnects(scriptTime(10.8))
	h.connects(scriptTime(11))
	h.answered(h.goesAt(11, "claim"), refusalBy(leaseB), scriptTime(15.5))
	h.dueAt(15.5)
	if h.lease.heard.kind != heardNothing || !h.isWishOpen() {
		t.Fatalf("the refused claim went a second after the one that is out, and the host has heard %+v", h.lease.heard)
	}
	h.servesUntil(15.5, 22, map[string]leaseAnswer{"claim": refusalBy(leaseB), "read": leaseOf(leaseB, 2)})
	h.heardLast(heardLost, leaseB)
}

func TestLeaseOneLookDecidesWhenTheFiveSecondsAreOver(t *testing.T) {
	h := newLeaseHand(t)
	h.tellsLost, h.wrong = true, func(what string) { t.Error(what) }
	h.claim(false, scriptTime(10))
	h.goesAt(10, "claim")
	h.disconnects(scriptTime(10.8))
	h.connects(scriptTime(11))
	h.answered(h.goesAt(11, "claim"), waitsFor(2*time.Minute), scriptTime(11.1))
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(11.2)), leaseOf(leaseB, 2), scriptTime(11.3))
	due := h.dueAt(11.3)
	if due.call.verb != "" || due.at.Before(scriptTime(15)) || due.at.After(scriptTime(16.5)) {
		t.Fatalf("%+v is due, and one read should go when the claim of 10 is five seconds old", due)
	}
	at := due.at.Sub(leaseStart).Seconds()
	first := h.goesAt(at, "read")
	if due = h.dueAt(at + 1); due.call.verb != "" || due.at.Before(scriptTime(at+5)) {
		t.Fatalf("beside the read %+v is due", due)
	}
	h.answered(first, leaseOf(leaseB, 2), scriptTime(at+1))
	h.heardLast(heardLost, leaseB)
	h.noClaimFrom(at + 1)
}

func TestLeaseTheCallThatNamesTheHolderDecides(t *testing.T) {
	for _, isStored := range []bool{true, false} {
		h := newLeaseHand(t)
		h.tellsLost, h.wrong = true, func(what string) { t.Errorf("stored %v: %s", isStored, what) }
		h.claim(false, scriptTime(10))
		h.goesAt(10, "claim")
		look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(11))
		second, at := h.nextClaim(11)
		h.answered(second, waitsFor(2*time.Minute), scriptTime(at+0.1))
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(at+1)), leaseAnswer{result: "no_lease"}, scriptTime(at+1.1))
		h.answered(look, leaseOf(leaseB, 5), scriptTime(at+2))
		h.dueAt(at + 2)
		if h.lease.heard.kind != heardNothing || !h.isWishOpen() {
			t.Fatalf("the read that names B went a second after the claim that is out, and the host has heard %+v", h.lease.heard)
		}
		answer, word := leaseOf(leaseB, 5), heardLost
		if isStored {
			answer, word = leaseOf(leaseMine, 6), heardHeld
		}
		h.servesUntil(at+2, at+14, map[string]leaseAnswer{"read": answer})
		if h.lease.heard.kind != word || h.isWishOpen() {
			t.Errorf("stored %v: one read decides, and the host has heard %+v", isStored, h.lease.heard)
		}
	}
}

func TestLeaseTheLastMissingAnswerEndsTheWish(t *testing.T) {
	h := newLeaseHand(t)
	h.tellsLost, h.wrong = true, func(what string) { t.Error(what) }
	h.claim(false, scriptTime(0))
	h.goesAt(0, "claim")
	second := h.goesAt(5, "claim")
	h.claim(false, scriptTime(5.25))
	h.answered(h.goesAt(5.25, "claim"), refusalBy(leaseB), scriptTime(5.5))
	if h.lease.heard.kind != heardNothing || !h.isWishOpen() {
		t.Fatalf("a claim of a moment before is out, and the host has heard %+v", h.lease.heard)
	}
	h.answered(second, refusalBy(leaseB), scriptTime(6))
	h.heardLast(heardLost, leaseB)
	h.noClaimFrom(6)
}

func TestLeaseNoClaimGoesWhileAYoungOneCanStillWin(t *testing.T) {
	for _, isForce := range []bool{false, true} {
		for _, isRead := range []bool{true, false} {
			h := newLeaseHand(t)
			h.tellsLost, h.wrong = true, func(what string) { t.Errorf("by force %v: %s", isForce, what) }
			h.claim(isForce, scriptTime(10))
			from := 10.0
			if isForce {
				from = 10.1
				h.answered(h.goesAt(10, "read"), leaseOf(leaseB, 1), scriptTime(10.1))
			}
			h.goesAt(from, "claim")
			h.disconnects(scriptTime(10.2))
			h.connects(scriptTime(13))
			h.answered(h.goesAt(13, "claim"), refusalBy(leaseC), scriptTime(13.1))
			due := h.dueAt(13.1)
			if due.call.verb != "" || !due.at.Equal(scriptTime(from+5)) {
				t.Fatalf("by force %v: the claim of %v can still win, and %+v is due", isForce, from, due)
			}
			look := h.goesAt(from+5, "read")
			if due = h.dueAt(from + 5); due.call.verb != "" {
				t.Fatalf("by force %v: beside the read %+v is due", isForce, due)
			}
			if isRead {
				h.answered(look, leaseOf(leaseC, 3), scriptTime(from+5.1))
				h.heardLast(heardLost, leaseC)
				h.noClaimFrom(from + 5.1)
				continue
			}
			h.goesAt(from+10, "read")
			number, at := h.nextClaim(from + 10)
			if at > from+11 {
				t.Errorf("by force %v: the read has no answer for five seconds, and a claim goes at %v only", isForce, at)
			}
			h.answered(number, refusalBy(leaseC), scriptTime(at+0.1))
			h.heardLast(heardLost, leaseC)
		}
	}
}

func TestLeaseTheLooksGoOnWhileAForceWaits(t *testing.T) {
	playLeaseScripts(t, []leaseScript{
		{"S95 a claim by force has to wait for half an hour, and the read behind it is lost", "none", 90, "claim@0-0.5 lost, claim@4.9-9 waits 1800 answers 13.4, read@9-12.9 lost", "0 host claim, 1 host force, 400 B takes", 1000, "lost B@451", "B", "none", ""},
		{"the same, and that read says nobody: the soft claim wins", "none", 90, "claim@0-0.5 lost, claim@4.9-9 waits 1800 answers 13.4", "0 host claim, 1 host force, 400 B takes", 1000, "held@12, lost B@451", "B", "none", ""},
	})
}

func TestLeaseE6AnOlderLookNamesTheHolderAndNoOtherOneIsAnswered(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	older := h.goesAt(0, "read")
	h.answered(h.goesAt(5, "read"), leaseAnswer{result: "no_lease"}, scriptTime(5.25))
	h.answered(h.goesAt(5.25, "claim"), waitsFor(30*time.Minute), scriptTime(5.5))
	h.answered(older, leaseOf(leaseB, 5), scriptTime(6))
	h.servesUntil(6, 1805.25, nil)
	claimed := h.claimed.order
	if h.servesUntil(1805.5, 1812, nil); h.claimed.order == claimed || h.latest("claim").call.mode != "soft" {
		t.Errorf("the wait is over, and the last claim is %+v from %v", h.latest("claim").call, h.claimed.at.Sub(leaseStart))
	}
}

func TestLeaseRule10ARefusalByOneWhoGivesTheRoleUpHasAPauseBehindALoss(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	first := h.goesAt(0, "claim")
	h.claim(false, scriptTime(5))
	second := h.goesAt(5, "claim")
	h.answered(first, leaseHeldAnswer(1), scriptTime(5.25))
	h.answered(second, refusalAway(leaseB, false), scriptTime(5.5))
	third := h.goesAt(5.5, "claim")
	h.endsAt(5.75, "superseded")
	h.answered(h.goesAt(5.75, "read"), awayOf(leaseB, 2, false), scriptTime(6))
	h.answered(third, refusalAway(leaseB, false), scriptTime(6.25))
	h.nextClaimAt(6.25, 11.25)
}

func TestLeaseTheLookThatDecidesWaitsForTheOneThatIsOut(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.answered(h.goesAt(0, "claim"), waitsFor(0), scriptTime(0.1))
	h.beats(scriptTime(0.1))
	first := h.sent(leaseCall{verb: "read"}, 0, scriptTime(0.1))
	h.answered(h.sent(leaseCall{verb: "claim", mode: "soft", word: h.word.number}, 0, scriptTime(5.1)), waitsFor(0), scriptTime(5.2))
	h.sent(leaseCall{verb: "read"}, 0, scriptTime(5.2))
	h.answered(h.sent(leaseCall{verb: "claim", mode: "soft", word: h.word.number}, 0, scriptTime(6.2)), waitsFor(0), scriptTime(6.3))
	h.answered(first, leaseOf(leaseB, 1), scriptTime(7.1))
	if due := h.dueAt(7.1); due.call.verb == "read" || due.at.Before(scriptTime(7.2)) {
		t.Errorf("a read is out since 5.2, and %+v is due", due)
	}
}

func TestLeaseRefusalsBesideAYoungClaimHaveTheirPauses(t *testing.T) {
	h, at := newLeaseHand(t), 10.0
	h.claim(false, scriptTime(at))
	var pauses []float64
	for range 4 {
		h.goesAt(at, "claim")
		h.disconnects(scriptTime(at + 0.2))
		h.connects(scriptTime(at + 0.4))
		h.answered(h.goesAt(at+0.4, "claim"), refusalBy(leaseB), scriptTime(at+0.5))
		if !h.isWishOpen() {
			t.Fatalf("a claim of a moment before is out, and the wish is over at %v", at)
		}
		claimed := h.claimed
		for now := at + 0.5; h.claimed == claimed; now += 0.1 {
			due := h.next(scriptTime(now), leaseMail{})
			if due.call.verb == "claim" {
				pauses, at = append(pauses, now-at), now
				break
			}
			if due.call.verb != "" {
				h.sent(due.call, 0, scriptTime(now))
			}
			h.waited(scriptTime(now))
		}
	}
	if pauses[3] < 19 {
		t.Errorf("each claim is refused beside a young one, and the pauses are %.4v", pauses)
	}
}

func TestLeaseA1NothingFromBeforeADenialEndsAWishThatWaits(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	h.answered(h.goesAt(0, "read"), leaseOf(leaseB, 1), scriptTime(0.25))
	claim := h.goesAt(0.25, "claim")
	h.isNotAllowed(h.changes, scriptTime(0.5))
	look := h.goesAt(0.5, "read")
	h.answered(claim, refusalBy(leasePast), scriptTime(0.75))
	h.answered(look, leaseOf(leaseB, 1), scriptTime(1))
	h.changesRights(scriptTime(1.25))
	h.connects(scriptTime(1.25))
	if out := h.answered(h.goesAt(1.25, "claim"), waitsFor(30*time.Minute), scriptTime(1.5)); len(out.words) != 0 || !h.isWishOpen() {
		t.Errorf("all that is known of the holder is from before the denial, and the host hears %+v", out.words)
	}
}

func TestLeaseAForceThatNamesAnEpochOutlivesALookThatNamesANewerHolder(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	h.answered(h.goesAt(0, "read"), leaseOf(leaseB, 1), scriptTime(0.25))
	claim := h.goesAt(0.25, "claim")
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(6)), leaseOf(leaseC, 2), scriptTime(6.1))
	if h.lease.heard.kind != heardNothing || !h.isWishOpen() {
		t.Fatalf("the claim has no answer, and the host has heard %+v", h.lease.heard)
	}
	h.answered(claim, refusalBy(leaseC), scriptTime(6.2))
	h.heardLast(heardLost, leaseC)
}

func TestLeaseAYoungClaimByForceIsNotFollowedWhileItCanWin(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	h.answered(h.goesAt(0, "read"), leaseAnswer{result: "no_lease"}, scriptTime(0.25))
	h.goesAt(0.25, "claim")
	h.changesRights(scriptTime(0.5))
	h.connects(scriptTime(0.5))
	h.answered(h.goesAt(0.5, "read"), leaseAnswer{result: "no_lease"}, scriptTime(0.75))
	if due := h.dueAt(0.75); due.call.verb != "" || due.at.Before(scriptTime(5.25)) {
		t.Errorf("the claim by force is half a second old, and %+v is due", due)
	}
}

func TestLeaseARefusalThatIsOvertakenLeavesTheEndToTheNextRead(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(90))
	h.answered(h.goesAt(90, "claim"), waitsFor(time.Second), scriptTime(90.1))
	look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(90.2))
	h.answered(h.sent(leaseCall{verb: "claim", mode: "soft", word: h.word.number}, 0, scriptTime(95.1)), waitsFor(time.Second), scriptTime(95.2))
	last := h.sent(leaseCall{verb: "claim", mode: "soft", word: h.word.number}, 0, scriptTime(96.3))
	h.answered(look, leaseOf(leaseB, 1), scriptTime(97.1))
	h.answered(last, refusalBy(leaseB), scriptTime(98.3))
	if h.lease.heard.kind != heardNothing || !h.isWishOpen() {
		t.Fatalf("the refusal is overtaken by the read, and the host has heard %+v", h.lease.heard)
	}
	h.servesUntil(98.3, 110, map[string]leaseAnswer{"read": leaseOf(leaseB, 1)})
	h.heardLast(heardLost, leaseB)
}

func TestLeaseAnEarlierHandBackKeepsTheWishBesideAWait(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(10))
	first := h.goesAt(10, "claim")
	second := h.goesAt(15, "claim")
	look := h.sent(leaseCall{verb: "read"}, 0, scriptTime(15))
	h.answered(second, waitsFor(time.Minute), scriptTime(15.25))
	h.answered(first, refusalAway(leaseB, false), scriptTime(15.5))
	h.answered(look, leaseOf(leaseB, 2), scriptTime(15.75))
	h.servesUntil(15.75, 70, map[string]leaseAnswer{"read": leaseOf(leaseB, 2)})
	if h.lease.heard.kind == heardLost || !h.isWishOpen() {
		t.Fatalf("B has handed the role back since the read went out, and the host has heard %+v", h.lease.heard)
	}
	if number, at := h.nextClaim(70); at < 75.25 || h.tried(number).call.mode != "soft" {
		t.Errorf("the claim goes at %v", at)
	}
}

func TestLeaseTheLastRefusalEndsAWishBehindAnEarlierHandBack(t *testing.T) {
	for _, isGone := range []bool{false, true} {
		h := newLeaseHand(t)
		h.claim(false, scriptTime(0))
		h.goesAt(0, "claim")
		second := h.goesAt(5, "claim")
		third := h.goesAt(15, "claim")
		h.answered(second, refusalAway(leaseB, false), scriptTime(16))
		if h.lease.heard.kind == heardLost || !h.isWishOpen() {
			t.Fatalf("B gives the role up, and the host has heard %+v", h.lease.heard)
		}
		last := refusalBy(leaseB)
		last.isAway = isGone
		h.answered(third, last, scriptTime(17))
		h.heardLast(heardLost, leaseB)
		if h.isWishOpen() {
			t.Errorf("B has gone %v and keeps the role, each other claim is ten seconds older, and the wish is open", isGone)
		}
		h.noClaimFrom(17)
	}
}

package nativeclient

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLeaseK24AProcessLooksAtEachRoleThatItHasLetGo(t *testing.T) {
	const back = 3605.0
	for name, run := range map[string]struct {
		calls, steps, heard, mode string
		isMarked                  bool
	}{
		"let go":                          {"", "3 save, 5 host release, 3605 restored", "held", "release", false},
		"handed back":                     {"", "3 save, 5 host back, 3605 restored", "held", "hand_back", false},
		"handed back, and it is marked":   {"", "5 host back, 10 save, 3605 restored", "held", "", true},
		"lost":                            {"", "3 save, 5 B takes, 5 push, 20 free, 3605 restored", "held lost B", "release", false},
		"the rights no longer reach it":   {"", "3 save, 5 page not_allowed, 3605 restored", "held not_allowed", "release", false},
		"B has it by then":                {"", "3 save, 5 host release, 3605 B takes", "held", "", false},
		"no read is answered for an hour": {"read@725-4400 lost", "3 save, 5 host release, 3605 B takes", "held", "", false},
		"it comes back while no read is answered": {"read@725-3900 lost", "3 save, 5 host release, 3605 restored", "held", "release", false},
	} {
		p := playLeaseScript(t, leaseScript{starts: "held", beats: 90, calls: run.calls, steps: run.steps, until: back + 420}, 0)
		fails := func(format string, args ...any) {
			t.Helper()
			t.Errorf(name+": "+format+"\n%s", append(args, strings.Join(p.trace, "\n"))...)
		}
		if got := strings.Join(p.heard, " "); got != run.heard {
			fails("the host hears %q", got)
		}
		var late []string
		for i, went := range p.sentAt["release"] {
			if went.After(scriptTime(back)) {
				late = append(late, p.modes[i])
			}
		}
		if want := strings.Fields(run.mode); !slices.Equal(late, want) {
			fails("the role is given up by %v, not by %v", late, want)
		}
		if p.isMine() && p.held.handedBack != (run.isMarked || run.mode == "hand_back") {
			fails("seven minutes after it came back the lease is %+v", *p.held)
		}
		looks := p.sentAt["read"]
		for i, went := range looks {
			if i != 0 && went.After(scriptTime(730)) && went.Sub(looks[i-1]) < 90*time.Second {
				fails("a look goes %v after the one before", went.Sub(looks[i-1]))
			}
		}
	}
}

func TestLeaseK24TheSlowLookGoesOnWhereEachConnectionIsShort(t *testing.T) {
	const back = 3605.0
	for _, stands := range []float64{20, 80, 200} {
		for _, calls := range []string{"", "read@1000-3900 lost"} {
			steps := "3 save, 5 host release, 3605 restored"
			for at := stands; at < back+420; at += stands {
				steps += fmt.Sprintf(", %g break", at)
			}
			p := playLeaseScript(t, leaseScript{starts: "held", beats: 90, calls: calls, steps: steps, until: back + 420}, 0)
			fails := func(format string, args ...any) {
				t.Helper()
				t.Errorf("each connection stands for %g seconds, and the calls are %q: "+format+"\n%s", append([]any{stands, calls}, append(args, strings.Join(p.trace, "\n"))...)...)
			}
			if p.isMine() {
				fails("seven minutes after it came back the lease is %+v", *p.held)
			}
			if !slices.Equal(p.heard, []string{"held"}) {
				fails("the host hears %q", p.heard)
			}
			looks := p.sentAt["read"]
			for i, went := range looks {
				at := went.Sub(leaseStart).Seconds()
				isUnheard := calls != "" && at > 1000 && at < 4205
				switch {
				case i == 0 || !looks[i-1].After(scriptTime(720)):
				case math.Mod(math.Mod(at, stands), 90) > 0.01:
					fails("a look goes at %.2f, between two heartbeats", at)
				case !isUnheard && went.Sub(looks[i-1]) < 5*time.Minute:
					fails("a look goes at %.2f, %v after the one before", at, went.Sub(looks[i-1]))
				}
			}
		}
	}
}

func TestLeaseTheSlowLookGivesUpARoleThatAReadHasDenied(t *testing.T) {
	playLeaseScripts(t, []leaseScript{
		{"S75 its release is superseded behind a restore", "held", 90, "release@1199-1933 lost", "5 save, 10 B takes, 10 push, 12 host force, 1200 rights unseen, 1910 B takes, 1910.5 free, 1932 restored", 2352, "held@1, lost B@10.3, held@12.3, not_allowed@1200.2", "", "2", "claim 3"},
	})
}

func TestLeaseTheLastSessionIsPendingOnceAnOldLeaseIsBack(t *testing.T) {
	p := newLeasePlay(t, 0)
	p.lease.previous = leaseLast.session
	p.grants(leaseLast)
	p.plays(leaseScript{starts: "none", beats: 90, steps: "1 save, 2 host claim, 100 restored, 100 handed back, 100 push, 110 host claim", until: 480})
	if want := []string{"held", "lost last", "pending", "held"}; !slices.Equal(p.heard, want) || !p.isMine() {
		t.Errorf("the host hears %q, not %q, and the lease is %+v\n%s", p.heard, want, p.held, strings.Join(p.trace, "\n"))
	}
}

func TestLeaseRule8AHeldForAnEpochThatWasOverBeforeItsClaimWentEndsNoWish(t *testing.T) {
	for name, look := range map[string]leaseAnswer{
		"another session has the role": leaseOf(leaseB, 2), "nobody has it": leaseOf(leaseHolder{}, 2), "there is no lease": {result: "no_lease"},
	} {
		h := newHeldLease(t, 1)
		h.endsAt(10, "superseded")
		h.answered(h.goesAt(10, "read"), look, scriptTime(10.25))
		h.claim(false, scriptTime(20))
		first := h.goesAt(20, "claim")
		heard := h.lease.heard
		h.answered(h.goesAt(25, "claim"), leaseHeldAnswer(1), scriptTime(25.25))
		if !h.isWishOpen() || h.lease.heard != heard {
			t.Errorf("%s: the claim of 20 can still win, the wish is open %t, and the host has heard %+v", name, h.isWishOpen(), h.lease.heard)
		}
		release := h.goesAt(25.25, "release")
		h.answered(release, leaseAnswer{result: "done"}, scriptTime(25.5))
		if released := h.latest("release"); released.call.epoch != 1 {
			t.Errorf("%s: epoch %d is released, not 1", name, released.call.epoch)
		}
		h.answered(first, leaseHeldAnswer(3), scriptTime(26))
		h.heardLast(heardHeld, leaseHolder{})
		h.knows(leaseOurs, 3)
	}
}

func TestLeaseK23SeventhALateReadEndsNoWishWhoseClaimsWait(t *testing.T) {
	const starts, late = 60.0, 150.0
	for name, isLate := range map[string]bool{"a read names B a minute late": true, "each read is answered at once": false} {
		s := leaseScript{starts: "none", beats: 90, calls: "claim@0-1000 waits 1", steps: "0 B takes, 60 host claim", until: 179}
		if isLate {
			s.calls += ", read@90-179 answers +60"
		}
		p := playLeaseScript(t, s, 0)
		before := 0
		for _, went := range p.sentAt["claim"] {
			if went.After(scriptTime(90)) && went.Before(scriptTime(late)) {
				before++
			}
		}
		switch {
		case isLate && (before < 40 || len(p.heard) != 0 || !p.lease.isWishOpen()):
			t.Errorf("%s, behind %d claims: the host hears %q, and its wish is open %t\n%s", name, before, p.heard, p.lease.isWishOpen(), strings.Join(p.trace, "\n"))
		case !isLate && (!slices.Equal(p.heard, []string{"lost B"}) || p.lease.isWishOpen()):
			t.Errorf("%s: the host hears %q at the heartbeat\n%s", name, p.heard, strings.Join(p.trace, "\n"))
		}
		p.runs(scriptTime(900))
		if !slices.Equal(p.heard, []string{"lost B"}) {
			t.Errorf("%s: the host hears %q\n%s", name, p.heard, strings.Join(p.trace, "\n"))
			continue
		}
		if at := p.heardAt[0]; at > starts+215 {
			t.Errorf("%s: the host hears of B at %.2f, behind the second heartbeat", name, at)
		}
		for _, went := range p.sentAt["claim"] {
			if went.After(scriptTime(p.heardAt[0])) {
				t.Errorf("%s: a claim goes at %v, and the host has heard lost at %.2f", name, went.Sub(leaseStart), p.heardAt[0])
			}
		}
	}
}

func TestLeaseK23TwelfthTheHostHearsOfBWithinTenSecondsAndARead(t *testing.T) {
	for _, isForce := range []bool{false, true} {
		h, from := newLeaseHand(t), 10.0
		h.claim(isForce, scriptTime(10))
		if isForce {
			from = 10.1
			h.answered(h.goesAt(10, "read"), leaseOf(leaseB, 1), scriptTime(10.1))
		}
		h.goesAt(from, "claim")
		h.disconnects(scriptTime(10.2))
		h.connects(scriptTime(10.3))
		h.answered(h.goesAt(10.3, "claim"), refusalBy(leaseB), scriptTime(10.4))
		if h.lease.heard.kind != heardNothing {
			t.Errorf("by force %v: the claim of %v can still win, and the host has heard %+v", isForce, from, h.lease.heard)
		}
		h.servesUntil(10.4, from+10.1, map[string]leaseAnswer{"read": leaseOf(leaseB, 2), "claim": refusalBy(leaseB)})
		h.heardLast(heardLost, leaseB)
	}
}

func TestLeaseK23ThirteenthTheNextReadDecidesAfterALeaseHasGoneBack(t *testing.T) {
	type asked struct {
		verb   string
		answer leaseAnswer
	}
	nobody, refused, byB := asked{"read", leaseOf(leaseHolder{}, 1)}, asked{"claim", refusalBy(leaseC)}, asked{"read", leaseOf(leaseB, 1)}
	for _, run := range []struct {
		answers []asked
		order   []int
	}{
		{[]asked{nobody, nobody, refused, byB}, []int{0, 2, 3, 1}},
		{[]asked{nobody, refused, nobody, byB}, []int{0, 1, 3, 2}},
		{[]asked{refused, nobody, nobody, byB}, []int{1, 0, 3, 2}},
		{[]asked{nobody, refused, byB, nobody}, []int{0, 1, 2, 3}},
		{[]asked{nobody, refused, byB, nobody}, []int{0, 1, 3, 2}},
		{[]asked{nobody, refused, byB, nobody}, []int{1, 0, 2, 3}},
		{[]asked{nobody, refused, byB, nobody}, []int{2, 1, 0, 3}},
		{[]asked{nobody, refused, byB, nobody}, []int{3, 2, 1, 0}},
		{[]asked{nobody, refused, byB, nobody}, []int{1, 2, 3, 0}},
		{[]asked{nobody, refused, byB, nobody}, []int{2, 3, 0, 1}},
	} {
		answers, order := run.answers, run.order
		for _, next := range []leaseHolder{leaseB, leaseC, {}} {
			h := newHeldLease(t, 1)
			h.endsAt(5, "superseded")
			h.claim(false, scriptTime(6))
			var numbers []uint64
			for i, a := range answers {
				numbers = append(numbers, h.sent(leaseCall{verb: a.verb, mode: map[string]string{"claim": "soft"}[a.verb], word: map[string]uint64{"claim": h.word.number}[a.verb]}, 0, scriptTime(6+float64(i)/10)))
			}
			for i, n := range order {
				h.answered(numbers[n], answers[n].answer, scriptTime(7+float64(i)/10))
			}
			h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(20)), leaseOf(next, 1), scriptTime(20.1))
			if h.known.holder != next {
				t.Errorf("%+v are answered in the order %v, and then a read names %+v: %+v counts", answers, order, next, h.known.holder)
			}
			if next != (leaseHolder{}) && !h.isWishOpen() && (h.lease.heard.kind != heardLost || h.lease.heard.holder != next) {
				t.Errorf("%+v are answered in the order %v, and then a read names %+v: the host has heard %+v last", answers, order, next, h.lease.heard)
			}
		}
	}
}

func TestLeaseK3SeventhTheReadBeforeAForceGoesAgainOnceAnOldLeaseIsBack(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(true, scriptTime(0))
	h.answered(h.goesAt(0, "read"), leaseOf(leaseHolder{}, 3), scriptTime(0.25))
	h.answered(h.goesAt(0.25, "claim"), leaseHeldAnswer(1), scriptTime(0.5))
	h.servesUntil(0.5, 12, map[string]leaseAnswer{"read": leaseOf(leaseB, 4), "release": {result: "done"}})
	if claim := h.latest("claim"); claim.call.mode != "hard" || claim.call.seen != 4 {
		t.Errorf("a read says that B has epoch 4, and the last claim is %+v", claim.call)
	}
}

func TestLeaseK23ARoleThatIsFreeBehindARefusalIsClaimedOnce(t *testing.T) {
	for name, holder := range map[string]leaseHolder{"without a name": {}, "in another session's name": leaseB} {
		h := newLeaseHand(t)
		h.claim(false, scriptTime(0))
		h.goesAt(0, "claim")
		h.disconnects(scriptTime(0.05))
		h.connects(scriptTime(0.1))
		second := h.sent(h.callAt(0.1, "claim"), leaseWhole, scriptTime(0.1))
		h.beats(scriptTime(5))
		look := h.goesAt(5.1, "read")
		h.answered(second, refusalBy(holder), scriptTime(5.2))
		h.answered(look, leaseAnswer{result: "no_lease"}, scriptTime(5.3))
		if h.lease.heard.kind != heardNothing || !h.isWishOpen() {
			t.Errorf("the claim is refused %s, and the role is free: the host has heard %+v, and its wish is open %t", name, h.lease.heard, h.isWishOpen())
			continue
		}
		h.servesUntil(5.3, 30, map[string]leaseAnswer{"read": {result: "no_lease"}, "claim": leaseHeldAnswer(1)})
		h.heardLast(heardHeld, leaseHolder{})
		behind := 0
		for _, try := range h.lease.tries {
			if try.call.verb == "claim" && !try.at.Before(scriptTime(5.3)) && try.call.mode == "soft" {
				behind++
			}
		}
		if behind != 1 {
			t.Errorf("the claim is refused %s, and behind it %d soft claims go, want one", name, behind)
		}
	}
}

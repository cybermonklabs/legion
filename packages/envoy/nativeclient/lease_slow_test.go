package nativeclient

import (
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
	answers := []struct {
		verb   string
		answer leaseAnswer
	}{
		{"read", leaseOf(leaseHolder{}, 1)}, {"claim", refusalBy(leaseC)}, {"read", leaseOf(leaseB, 1)}, {"read", leaseOf(leaseHolder{}, 1)},
	}
	for _, order := range [][]int{{0, 1, 2, 3}, {0, 1, 3, 2}, {1, 0, 2, 3}, {2, 1, 0, 3}, {3, 2, 1, 0}, {1, 2, 3, 0}, {2, 3, 0, 1}} {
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
				t.Errorf("answers in the order %v, and then a read names %+v: %+v counts", order, next, h.known.holder)
			}
			if next != (leaseHolder{}) && !h.isWishOpen() && (h.lease.heard.kind != heardLost || h.lease.heard.holder != next) {
				t.Errorf("answers in the order %v, and then a read names %+v: the host has heard %+v last", order, next, h.lease.heard)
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

package nativeclient

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

type leaseBelief struct {
	name   string
	starts func(h *leaseHand)
	calls  string
}

func (h *leaseHand) superseded(seconds float64) {
	h.t.Helper()
	h.endsAt(seconds, "superseded")
}

func (h *leaseHand) restoredAt(seconds float64) {
	h.t.Helper()
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(seconds)), leaseOf(leaseMine, 1), scriptTime(seconds+0.5))
}

var leaseBeliefs = []leaseBelief{
	{"nobody has been asked", func(h *leaseHand) {
		h.lease = newLeaseHand(h.t).lease
	}, "claim@20 | read@20 | none | none"},
	{"this process holds it", func(h *leaseHand) {}, "claim@20 | read@20 | release@20 release | release@20 hand_back"},
	{"it holds it, and a claim is out", func(h *leaseHand) {
		h.claim(false, scriptTime(18))
		h.goesAt(18, "claim")
	}, "claim@23 | read@23 | release@23 release | release@23 hand_back"},
	{"it holds it, and a look is out", func(h *leaseHand) {
		h.beats(scriptTime(18))
		h.goesAt(18, "read")
	}, "claim@23 | read@23 | release@23 release | release@23 hand_back"},
	{"it holds it, and a release is out", func(h *leaseHand) {
		h.letsGo(false, scriptTime(18))
		h.goesAt(18, "release")
	}, "release@23 release | release@23 release | release@23 release | release@23 hand_back"},
	{"it holds it, and the release has to wait", func(h *leaseHand) {
		h.letsGo(false, scriptTime(18))
		h.answered(h.goesAt(18, "release"), leaseAnswer{result: "unavailable", wait: time.Minute}, scriptTime(18.5))
	}, "claim@20 | read@20 | release@78.5 release | release@78.5 hand_back"},
	{"it holds it, and a claim has to wait", func(h *leaseHand) {
		h.claim(false, scriptTime(18))
		h.answered(h.goesAt(18, "claim"), leaseAnswer{result: "unavailable", wait: time.Minute}, scriptTime(18.5))
	}, "claim@78.5 | read@20 | release@20 release | release@20 hand_back"},
	{"it has released it", func(h *leaseHand) {
		h.letsGo(false, scriptTime(18))
		h.answered(h.goesAt(18, "release"), leaseAnswer{result: "done"}, scriptTime(18.5))
	}, "claim@20 | read@20 | none | none"},
	{"another process has it", func(h *leaseHand) {
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(18)), leaseOf(leasePast, 2), scriptTime(18.5))
	}, "claim@20 | read@20 | none | none"},
	{"another session has it", func(h *leaseHand) {
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(18)), leaseOf(leaseB, 2), scriptTime(18.5))
	}, "claim@20 | read@20 | none | none"},
	{"somebody without a name has it", func(h *leaseHand) {
		h.claim(false, scriptTime(18))
		h.answered(h.goesAt(18, "claim"), refusalBy(leaseHolder{}), scriptTime(18.5))
	}, "claim@20 | read@20 | none | none"},
	{"nobody has it, by a higher epoch", func(h *leaseHand) {
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(18)), leaseOf(leaseHolder{}, 2), scriptTime(18.5))
	}, "claim@20 | read@20 | none | none"},
	{"it is lost, and the claim has gone", func(h *leaseHand) {
		h.endsAt(18, "claim_again")
		h.answered(h.goesAt(18, "claim"), refusalBy(leaseMine), scriptTime(18.5))
	}, "claim@20 | read@20 | none | none"},
	{"nobody knows, and the look is out", func(h *leaseHand) {
		h.superseded(18)
		h.goesAt(18, "read")
	}, "claim@23 | read@23 | read@23 | read@23"},
	{"nobody knows, and the look has to wait", func(h *leaseHand) {
		h.superseded(12)
		h.answered(h.goesAt(12, "read"), leaseAnswer{result: "unavailable", wait: time.Minute}, scriptTime(12.5))
		h.waited(scriptTime(17))
	}, "claim@20 | read@72.5 | read@72.5 | read@72.5"},
	{"its old epoch is back, and the release is out", func(h *leaseHand) {
		h.superseded(17)
		h.restoredAt(17)
		h.goesAt(18, "release")
	}, "release@23 release | release@23 release | release@23 release | release@23 hand_back"},
	{"its old epoch is back, and the release has to wait", func(h *leaseHand) {
		h.superseded(17)
		h.restoredAt(17)
		h.answered(h.goesAt(18, "release"), leaseAnswer{result: "unavailable", wait: time.Minute}, scriptTime(18.5))
	}, "claim@20 | read@20 | release@78.5 release | release@78.5 hand_back"},
	{"its old epoch is back, and an earlier release has to wait", func(h *leaseHand) {
		h.letsGo(false, scriptTime(2))
		h.answered(h.goesAt(2, "release"), leaseAnswer{result: "unavailable", wait: time.Minute}, scriptTime(2.5))
		h.claim(false, scriptTime(3))
		h.answered(h.goesAt(3, "claim"), leaseHeldAnswer(1), scriptTime(3.5))
		h.superseded(17)
		h.restoredAt(17)
	}, "claim@20 | read@20 | release@62.5 release | release@62.5 hand_back"},
	{"its old epoch was back, and is released", func(h *leaseHand) {
		h.superseded(17)
		h.restoredAt(17)
		h.answered(h.goesAt(18, "release"), leaseAnswer{result: "done"}, scriptTime(18.5))
	}, "claim@20 | read@20 | none | none"},
	{"the role is not allowed", func(h *leaseHand) {
		h.isNotAllowed(h.changes, scriptTime(18))
		h.answered(h.goesAt(18, "release"), leaseAnswer{result: "done"}, scriptTime(18.5))
	}, "claim@20 | read@20 | read@20 | read@20"},
}

func (h *leaseHand) firstCall(seconds float64) string {
	due := h.dueAt(seconds)
	for range 20 {
		if due.call.verb != "" {
			call := fmt.Sprintf("%s@%g", due.call.verb, seconds)
			if due.call.mode == "release" || due.call.mode == "hand_back" {
				call += " " + due.call.mode
			}
			return call
		}
		if due.at.IsZero() {
			return "none"
		}
		seconds = due.at.Sub(leaseStart).Seconds()
		h.waited(due.at)
		due = h.next(due.at, leaseMail{})
	}
	return "turns round"
}

func TestLeaseEachWordAgainstEachBelief(t *testing.T) {
	for _, b := range leaseBeliefs {
		says := map[string]func(h *leaseHand){
			"claim":     func(h *leaseHand) { h.claim(false, scriptTime(20)) },
			"force":     func(h *leaseHand) { h.claim(true, scriptTime(20)) },
			"release":   func(h *leaseHand) { h.letsGo(false, scriptTime(20)) },
			"hand back": func(h *leaseHand) { h.letsGo(true, scriptTime(20)) },
		}
		var row []string
		for _, word := range []string{"claim", "force", "release", "hand back"} {
			h := newHeldLease(t, 1)
			b.starts(h)
			says[word](h)
			row = append(row, h.firstCall(20))
		}
		if calls := strings.Join(row, " | "); calls != b.calls {
			t.Errorf("%s: claim, force, release and hand back bring %s, not %s", b.name, calls, b.calls)
		}
	}
}

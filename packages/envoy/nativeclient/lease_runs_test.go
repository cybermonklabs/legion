package nativeclient

import (
	"slices"
	"testing"
	"time"
)

func (h *leaseHand) servesUntil(from, to float64, answers map[string]leaseAnswer) {
	h.t.Helper()
	now := scriptTime(from)
	for range 200 {
		due := h.next(now, leaseMail{})
		if verb := due.call.verb; verb != "" {
			number := h.sent(due.call, 0, now)
			if answer, isAnswered := answers[verb]; isAnswered {
				h.answered(number, answer, now)
			}
			continue
		}
		if due.at.IsZero() || due.at.After(scriptTime(to)) {
			return
		}
		now = due.at
		h.waited(now)
	}
	h.t.Fatalf("the calls go round at %v", now.Sub(leaseStart))
}

func (h *leaseHand) noClaimFrom(from float64) {
	h.t.Helper()
	claimed := h.claimed
	if h.servesUntil(from, from+80, nil); h.claimed != claimed {
		h.t.Fatalf("a claim goes at %v", h.claimed.at.Sub(leaseStart))
	}
}

func TestLeaseRunK3TenthAHeldBelowTheHighestEpoch(t *testing.T) {
	h := newLeaseHand(t)
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(1)), leaseOf(leaseB, 10), scriptTime(1.5))
	h.claim(false, scriptTime(2))
	h.answered(h.goesAt(2, "claim"), leaseHeldAnswer(2), scriptTime(2.5))
	if release := h.callAt(2.5, "release"); h.epoch() != 0 || release.epoch != 2 {
		t.Fatalf("the hold is %d, and the release goes under %d", h.epoch(), release.epoch)
	}
	h.answered(h.goesAt(2.5, "release"), leaseAnswer{result: "done"}, scriptTime(3))
	h.answered(h.goesAt(3, "claim"), leaseHeldAnswer(11), scriptTime(3.5))
	h.knows(leaseOurs, 11)
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseRunK3TwelfthTheReleaseHasToWaitAndIsCarriedOut(t *testing.T) {
	for _, isTaken := range []bool{false, true} {
		h := newHeldLease(t, 1)
		h.beats(scriptTime(90))
		h.answered(h.goesAt(90, "read"), leaseAnswer{result: "no_lease"}, scriptTime(90.25))
		h.answered(h.goesAt(90.25, "claim"), leaseHeldAnswer(1), scriptTime(90.5))
		h.answered(h.goesAt(90.5, "release"), leaseAnswer{result: "unavailable", wait: 30 * time.Minute}, scriptTime(90.75))
		h.servesUntil(90.75, 179, map[string]leaseAnswer{"claim": leaseHeldAnswer(1)})
		h.heardLast(heardHeld, leaseHolder{})
		h.beats(scriptTime(180))
		if isTaken {
			h.answered(h.goesAt(180, "read"), leaseOf(leaseB, 2), scriptTime(180.25))
			h.heardLast(heardLost, leaseB)
			h.noClaimFrom(180.25)
			continue
		}
		h.answered(h.goesAt(180, "read"), leaseOf(leaseHolder{}, 1), scriptTime(180.25))
		h.servesUntil(180.25, 241, map[string]leaseAnswer{"claim": leaseHeldAnswer(2)})
		h.knows(leaseOurs, 2)
		h.heardLast(heardHeld, leaseHolder{})
	}
}

func TestLeaseRunK5FifthTheReleaseOfAnOldEpochHasNoAnswerForAMinute(t *testing.T) {
	for name, claims := range map[string]func(h *leaseHand){
		"B has the role": func(h *leaseHand) {
			h.answered(h.goesAt(30, "claim"), refusalBy(leaseB), scriptTime(30.5))
		},
		"B has let the role go": func(h *leaseHand) {
			h.answered(h.goesAt(30, "claim"), leaseHeldAnswer(3), scriptTime(30.5))
		},
		"the claim is answered held 1": func(h *leaseHand) {
			h.answered(h.goesAt(30, "claim"), leaseHeldAnswer(1), scriptTime(30.5))
			if h.epoch() != 0 {
				t.Fatalf("the role is held under %d", h.epoch())
			}
			h.servesUntil(30.5, 60, map[string]leaseAnswer{"claim": leaseHeldAnswer(3)})
		},
	} {
		h := newHeldLease(t, 1)
		h.letsGo(false, scriptTime(2))
		h.servesUntil(2, 25, nil)
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(26)), leaseOf(leaseB, 2), scriptTime(26.5))
		h.claim(false, scriptTime(30))
		claims(h)
		h.answered(h.latest("release").number, leaseAnswer{result: "done"}, scriptTime(62))
		if name == "B has the role" {
			h.heardLast(heardLost, leaseB)
			continue
		}
		h.knows(leaseOurs, 3)
		h.heardLast(heardHeld, leaseHolder{})
	}
}

func TestLeaseRunK13SixteenthAnOlderReadSaysNobody(t *testing.T) {
	h := newLeaseHand(t)
	h.claim(false, scriptTime(0))
	h.goesAt(0, "claim")
	older := h.sent(leaseCall{verb: "read"}, 0, scriptTime(1))
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(2)), leaseOf(leaseB, 1), scriptTime(2.5))
	h.answered(older, leaseOf(leaseHolder{}, 1), scriptTime(3))
	h.knows(leaseNobody, 1)
	h.answered(h.goesAt(5, "claim"), leaseHeldAnswer(2), scriptTime(5.5))
	h.heardLast(heardHeld, leaseHolder{})
}

func TestLeaseRunK13SeventeenthAReadWithALowerEpochBehindARefusal(t *testing.T) {
	c := leaseHolder{session: "C", process: "c"}
	h := newLeaseHand(t)
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(1)), leaseOf(leaseB, 2), scriptTime(1.5))
	h.claim(false, scriptTime(5))
	claim := h.goesAt(5, "claim")
	read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(5.5))
	h.answered(claim, refusalBy(c), scriptTime(6))
	h.heardLast(heardLost, c)
	h.answered(read, leaseOf(leaseB, 1), scriptTime(6.5))
	h.heardLast(heardLost, c)
	if h.known.holder != c {
		t.Fatalf("the library knows %+v", h.known)
	}
}

func TestLeaseRunK13EighteenthAnOlderNoLeaseBehindASuperseded(t *testing.T) {
	h := newHeldLease(t, 1)
	read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(90))
	h.claim(false, scriptTime(90.25))
	h.answered(h.goesAt(95, "claim"), leaseHeldAnswer(1), scriptTime(95.5))
	h.mailEnds(leaseMailEnd{epoch: 1, rights: h.changes, result: "superseded"}, scriptTime(96))
	h.answered(read, leaseAnswer{result: "no_lease"}, scriptTime(96.25))
	h.servesUntil(96.25, 105, map[string]leaseAnswer{"read": {result: "no_lease"}})
	h.heardLast(heardLost, leaseHolder{})
	h.noClaimFrom(105)
}

func TestLeaseRunK14FourthTheRepeatOfAClaimForAHoldIsRefused(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(88))
	h.goesAt(88, "claim")
	h.beats(scriptTime(90))
	h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(90)), leaseOf(leaseMine, 1), scriptTime(90.25))
	claimed := h.claimed
	if h.servesUntil(90.25, 179, nil); h.claimed != claimed {
		t.Fatalf("the claim goes again at %v, behind the read that confirms the hold", h.claimed.at.Sub(leaseStart))
	}
	h.beats(scriptTime(180))
	h.answered(h.goesAt(180, "read"), leaseOf(leaseB, 2), scriptTime(180.25))
	h.heardLast(heardLost, leaseB)
	h.noClaimFrom(180.25)
}

func TestLeaseRunK14SixthTheRefusalAfterALossWithoutAName(t *testing.T) {
	h := newHeldLease(t, 1)
	h.claim(false, scriptTime(10))
	claim := h.goesAt(10, "claim")
	h.endsAt(11, "superseded")
	h.goesAt(11, "read")
	h.waited(scriptTime(16))
	h.heardLast(heardLost, leaseHolder{})
	h.answered(claim, refusalBy(leaseB), scriptTime(16.5))
	h.heardLast(heardLost, leaseB)
	h.noClaimFrom(16.5)
}

func TestLeaseTwoWordsBeforeAClaimCanGoShareIt(t *testing.T) {
	h := newHeldLease(t, 1)
	h.letsGo(false, scriptTime(2))
	release := h.goesAt(2, "release")
	h.claim(false, scriptTime(3))
	h.claim(false, scriptTime(4))
	h.answered(release, leaseAnswer{result: "done"}, scriptTime(5))
	call := h.callAt(5, "claim")
	if call.word != h.word.number {
		t.Fatalf("the claim goes for word %d, and the last is %d", call.word, h.word.number)
	}
	h.answered(h.goesAt(5, "claim"), leaseHeldAnswer(2), scriptTime(5.5))
	h.heardLast(heardHeld, leaseHolder{})
	h.noClaimFrom(5.5)
}

func TestLeaseOnlyASoftClaimGoesBesideAReadThatHasToWait(t *testing.T) {
	for _, byForce := range []bool{false, true} {
		h := newHeldLease(t, 1)
		h.endsAt(10, "superseded")
		h.answered(h.goesAt(10, "read"), leaseAnswer{result: "unavailable", wait: time.Minute}, scriptTime(10.5))
		h.claim(byForce, scriptTime(11))
		if byForce {
			h.noClaimFrom(11)
			h.answered(h.latest("read").number, leaseOf(leaseB, 2), scriptTime(91.5))
			if call := h.callAt(91.5, "claim"); call.seen != 2 {
				t.Fatalf("the claim by force names %d", call.seen)
			}
			continue
		}
		h.answered(h.goesAt(11, "claim"), leaseHeldAnswer(2), scriptTime(11.5))
		h.knows(leaseOurs, 2)
	}
}

func (h *leaseHand) looksAt(from, to float64, want ...float64) {
	h.t.Helper()
	var went []float64
	for now := scriptTime(from); ; {
		due := h.next(now, leaseMail{})
		if due.call.verb == "read" && len(went) < 20 {
			went = append(went, now.Sub(leaseStart).Seconds())
			h.answered(h.sent(due.call, 0, now), leaseAnswer{result: "no_lease"}, now)
			continue
		}
		if due.call.verb != "" || due.at.IsZero() || due.at.After(scriptTime(to)) {
			break
		}
		now = due.at
	}
	if !slices.Equal(went, want) {
		h.t.Fatalf("the reads go at %v, not at %v", went, want)
	}
}

func TestLeaseRule16TheReadsOfAShortEnd(t *testing.T) {
	for name, plays := range map[string]func(h *leaseHand){
		"a bound of two seconds": func(h *leaseHand) {
			h.finishes(2*time.Second, scriptTime(1))
			h.looksAt(1, 2.75, 1, 1.5, 2, 2.5)
		},
		"a bound of ten seconds": func(h *leaseHand) {
			h.finishes(10*time.Second, scriptTime(1))
			h.looksAt(1, 3.75, 1, 2, 3)
		},
		"a shorter end after the first": func(h *leaseHand) {
			h.finishes(10*time.Second, scriptTime(1))
			h.looksAt(1, 2.125, 1, 2)
			h.finishes(2*time.Second, scriptTime(2.125))
			h.looksAt(2.125, 3.25, 2.5, 3)
		},
		"a longer end after the first": func(h *leaseHand) {
			h.finishes(2*time.Second, scriptTime(1))
			h.looksAt(1, 1.625, 1, 1.5)
			h.finishes(10*time.Second, scriptTime(1.625))
			h.looksAt(1.625, 2.75, 2, 2.5)
		},
		"a call that can't be sent": func(h *leaseHand) {
			h.finishes(2*time.Second, scriptTime(1))
			h.unsent(h.callAt(1, "read"), 0, scriptTime(1))
			h.looksAt(1, 2.25, 1.5, 2)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newLeaseHand(t)
			h.claim(false, scriptTime(0))
			h.goesAt(0, "claim")
			h.letsGo(false, scriptTime(1))
			plays(h)
		})
	}
}

func TestLeaseRule10ThePauseRunsFromAHeldForAnEpochThatIsOver(t *testing.T) {
	for _, isAnswered := range []bool{false, true} {
		h := newHeldLease(t, 1)
		h.endsAt(10, "claim_again")
		first := h.goesAt(10, "claim")
		h.answered(h.goesAt(15, "claim"), leaseHeldAnswer(2), scriptTime(16))
		if isAnswered {
			h.answered(first, leaseHeldAnswer(1), scriptTime(20))
		}
		h.knows(leaseOurs, 2)
		h.answered(h.sent(leaseCall{verb: "read"}, 0, scriptTime(40)), leaseAnswer{result: "no_lease"}, scriptTime(40))
		if isAnswered {
			h.callAt(40, "claim")
			continue
		}
		h.nextClaimAt(40, 45)
	}
}

func TestLeaseRunK14FourthTheReadWentOutBeforeTheWord(t *testing.T) {
	h := newHeldLease(t, 1)
	read := h.sent(leaseCall{verb: "read"}, 0, scriptTime(87))
	h.claim(false, scriptTime(88))
	h.goesAt(92, "claim")
	h.answered(read, leaseOf(leaseMine, 1), scriptTime(92.25))
	h.answered(h.goesAt(97, "claim"), refusalBy(leaseB), scriptTime(97.25))
	h.heardLast(heardLost, leaseB)
	h.noClaimFrom(97.25)
}

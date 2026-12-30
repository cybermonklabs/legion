package nativeclient

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"
	"time"
)

type steadyAnswer struct {
	name   string
	answer leaseAnswer
	isNone bool
}

const steadyNewEpoch = 1 << 40

var steadyWaits = []steadyAnswer{
	{name: "none", isNone: true}, {name: "unreadable"},
	{name: "unavailable", answer: leaseAnswer{result: "unavailable"}}, {name: "waits 30 s", answer: leaseAnswer{result: "unavailable", wait: 30 * time.Second}},
}

var steadyAnswers = map[string][]steadyAnswer{
	"claim": append([]steadyAnswer{
		{name: "held over", answer: heldAnswer(1)}, {name: "held new", answer: heldAnswer(steadyNewEpoch)}, {name: "refused own", answer: refusalBy(leaseMine)},
		{name: "refused twin", answer: refusalBy(leasePast)}, {name: "refused B", answer: refusalBy(leaseB)}, {name: "refused", answer: refusalBy(leaseHolder{})},
		{name: "not allowed", answer: leaseAnswer{result: "refused", reason: "not_allowed"}},
	}, steadyWaits...),
	"read": append([]steadyAnswer{
		{name: "me over", answer: leaseOf(leaseMine, 1)}, {name: "nobody", answer: leaseOf(leaseHolder{}, 1)}, {name: "no lease", answer: leaseAnswer{result: "no_lease"}},
		{name: "twin", answer: leaseOf(leasePast, 9)}, {name: "B", answer: leaseOf(leaseB, 9)}, {name: "not allowed", answer: leaseAnswer{result: "not_allowed"}},
	}, steadyWaits...),
	"release": append([]steadyAnswer{
		{name: "done", answer: leaseAnswer{result: "done"}}, {name: "superseded", answer: leaseAnswer{result: "superseded"}}, {name: "claim again", answer: leaseAnswer{result: "claim_again"}},
	}, steadyWaits...),
	"page": {{name: "none", isNone: true}, {name: "claim again", answer: leaseAnswer{result: "claim_again"}}, {name: "superseded", answer: leaseAnswer{result: "superseded"}}, {name: "not allowed", answer: leaseAnswer{result: "not_allowed"}}},
}

var steadyStarts = map[string]func(h *leaseHand){
	"held":            func(h *leaseHand) {},
	"claims":          func(h *leaseHand) { h.claim(false, scriptTime(10)) },
	"claims by force": func(h *leaseHand) { h.claim(true, scriptTime(10)) },
	"lets go":         func(h *leaseHand) { h.letsGo(false, scriptTime(10)) },
	"new rights":      func(h *leaseHand) { h.changesRights(scriptTime(10)); h.connects(scriptTime(10)) },
	"claim again":     func(h *leaseHand) { h.endsAt(10, "claim_again") },
	"superseded":      func(h *leaseHand) { h.endsAt(10, "superseded") },
	"lost, and claims by force": func(h *leaseHand) {
		h.endsAt(10, "superseded")
		h.answered(h.goesAt(10, "read"), leaseOf(leaseB, 9), scriptTime(10.25))
		h.claim(true, scriptTime(10.5))
	},
}

type steadyEvent struct {
	at time.Time
	do func()
}

func playSteady(t *testing.T, start string, faults map[string]steadyAnswer, delays map[string]float64) (went map[string]int, waits map[string]int) {
	h := newHeldLease(t, 2)
	steadyStarts[start](h)
	now, beat, ends := scriptTime(11), scriptTime(90), scriptTime(11+600)
	went, waits = map[string]int{}, map[string]int{}
	var events []steadyEvent
	epoch, running := uint64(steadyNewEpoch), uint64(0)
	reads := func() {
		live := h.epoch()
		if h.mail().step != leaseHold {
			live = 0
		}
		if live == running {
			return
		}
		if running = live; live == 0 || faults["page"].isNone {
			return
		}
		rights, result := h.changes, faults["page"].answer.result
		events = append(events, steadyEvent{now.Add(time.Duration(delays["page"] * float64(time.Second))), func() {
			went["page"]++
			if running == live {
				running = 0
			}
			if result == "not_allowed" {
				h.isNotAllowed(rights, now)
				return
			}
			h.mailEnds(leaseMailEnd{epoch: live, rights: rights, result: result, isPage: true}, now)
		}})
	}
	reads()
	for now.Before(ends) {
		next := beat
		for due := h.next(now, leaseMail{}); ; due = h.next(now, leaseMail{}) {
			verb := due.call.verb
			if verb == "" {
				if !due.at.IsZero() && due.at.Before(next) {
					next = due.at
				}
				break
			}
			number, fault := h.sent(due.call, 0, now), faults[verb]
			if went[verb]++; went[verb] > 5000 {
				t.Fatalf("%s: a %s goes round with %+v", start, verb, faults)
			}
			if fault.isNone {
				continue
			}
			answer := fault.answer
			if answer.epoch == steadyNewEpoch {
				epoch++
				answer.epoch = epoch
			}
			events = append(events, steadyEvent{now.Add(time.Duration(delays[verb] * float64(time.Second))), func() {
				if answer.result == "unavailable" {
					waits[verb]++
				}
				h.answered(number, answer, now)
			}})
		}
		slices.SortStableFunc(events, func(a, b steadyEvent) int { return a.at.Compare(b.at) })
		switch {
		case len(events) != 0 && !events[0].at.After(next):
			e := events[0]
			events, now = events[1:], e.at
			e.do()
		case next.Equal(beat):
			now, beat = beat, beat.Add(90*time.Second)
			h.beats(now)
		default:
			now = next
			h.waited(now)
		}
		reads()
	}
	return went, waits
}

var steadyBounds = map[string]int{"claim": 40, "read": 50, "release": 50, "page": 60}

var steadyRounds = map[string]struct {
	start  string
	named  map[string]string
	delays map[string]float64
	is     func(faults map[string]steadyAnswer) bool
}{
	"waits for a sentence: a hold in doubt, and each claim for it wins a new epoch": {
		start: "claims by force", named: map[string]string{"claim": "held new", "read": "me over", "release": "superseded", "page": "none"},
		delays: map[string]float64{"claim": 0.1, "read": 0.1, "release": 0.1, "page": 0.1},
		is: func(f map[string]steadyAnswer) bool {
			return f["claim"].name == "held new" && (f["read"].name == "me over" || f["read"].name == "nobody")
		},
	},
	"waits for a sentence: a role that is pending anew after each hold": {
		start: "claim again", named: map[string]string{"claim": "held new", "read": "twin", "release": "waits 30 s", "page": "superseded"},
		delays: map[string]float64{"claim": 0.1, "read": 0.1, "release": 61, "page": 0.1},
		is: func(f map[string]steadyAnswer) bool {
			return f["claim"].name == "held new" && f["read"].name == "twin" && f["page"].name == "superseded"
		},
	},
}

func TestLeaseNoSteadyFaultMakesItsCallsGoRound(t *testing.T) {
	verbs, every := []string{"claim", "read", "release", "page"}, 251
	if os.Getenv("LATE") != "" {
		every = 1
	}
	type worst struct {
		n    int
		text string
	}
	most, plays, i := map[string]worst{}, 0, 0
	for _, start := range slices.Sorted(maps.Keys(steadyStarts)) {
		for _, claim := range steadyAnswers["claim"] {
			for _, read := range steadyAnswers["read"] {
				for _, release := range steadyAnswers["release"] {
					for _, page := range steadyAnswers["page"] {
						for late := range 16 {
							i++
							faults := map[string]steadyAnswer{"claim": claim, "read": read, "release": release, "page": page}
							isRound := false
							for _, round := range steadyRounds {
								isRound = isRound || round.is(faults)
							}
							if isRound || i%every != 0 {
								continue
							}
							delays := map[string]float64{}
							for k, verb := range verbs {
								delays[verb] = []float64{0.1, 61}[late>>k&1]
							}
							went, waits := playSteady(t, start, faults, delays)
							plays++
							for _, verb := range verbs {
								if n := went[verb] - waits[verb]; n > most[verb].n {
									most[verb] = worst{n, fmt.Sprintf("%s: claim %s, read %s, release %s, page %s, after %v: %d in ten minutes, and %d waits", start, claim.name, read.name, release.name, page.name, delays, went[verb], waits[verb])}
								}
							}
						}
					}
				}
			}
		}
	}
	t.Logf("%d faults", plays)
	for _, verb := range verbs {
		if t.Logf("%-7s %3d | %s", verb, most[verb].n, most[verb].text); most[verb].n > steadyBounds[verb] {
			t.Errorf("more than %d of a %s: %s", steadyBounds[verb], verb, most[verb].text)
		}
	}
	for name, round := range steadyRounds {
		faults := map[string]steadyAnswer{}
		for verb, kind := range round.named {
			faults[verb] = steadyAnswers[verb][slices.IndexFunc(steadyAnswers[verb], func(a steadyAnswer) bool { return a.name == kind })]
		}
		went, _ := playSteady(t, round.start, faults, round.delays)
		if t.Logf("%s: %d claims in ten minutes", name, went["claim"]); went["claim"] <= steadyBounds["claim"] {
			t.Errorf("%s: only %d claims, so it is no exception any more", name, went["claim"])
		}
	}
}

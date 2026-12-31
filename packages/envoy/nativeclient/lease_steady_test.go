package nativeclient

import (
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

type leaseSteadyAnswer struct {
	name   string
	answer leaseAnswer
	isNone bool
}

const steadyNewEpoch = 1 << 40

var steadyWaits = []leaseSteadyAnswer{
	{name: "none", isNone: true}, {name: "unreadable"},
	{name: "unavailable", answer: leaseAnswer{result: "unavailable"}}, {name: "waits 30 s", answer: leaseAnswer{result: "unavailable", wait: 30 * time.Second}},
}

var leaseSteadyAnswers = map[string][]leaseSteadyAnswer{
	"claim": append([]leaseSteadyAnswer{
		{name: "held over", answer: leaseHeldAnswer(1)}, {name: "held new", answer: leaseHeldAnswer(steadyNewEpoch)}, {name: "refused own", answer: refusalBy(leaseMine)},
		{name: "refused twin", answer: refusalBy(leasePast)}, {name: "refused B", answer: refusalBy(leaseB)}, {name: "refused B, back", answer: refusalAway(leaseB, false)}, {name: "refused B, gone", answer: refusalAway(leaseB, true)},
		{name: "refused B, gone and back", answer: leaseAnswer{result: "refused", reason: "held_by_other", holder: leaseB, handedBack: true, isAway: true}}, {name: "refused", answer: refusalBy(leaseHolder{})},
		{name: "not allowed", answer: leaseAnswer{result: "refused", reason: "not_allowed"}},
	}, steadyWaits...),
	"read": append([]leaseSteadyAnswer{
		{name: "me over", answer: leaseOf(leaseMine, 1)}, {name: "nobody", answer: leaseOf(leaseHolder{}, 1)}, {name: "no lease", answer: leaseAnswer{result: "no_lease"}},
		{name: "twin", answer: leaseOf(leasePast, 9)}, {name: "B", answer: leaseOf(leaseB, 9)}, {name: "not allowed", answer: leaseAnswer{result: "not_allowed"}},
		{name: "B gone", answer: awayOf(leaseB, 9, true)}, {name: "B, back", answer: awayOf(leaseB, 9, false)},
	}, steadyWaits...),
	"release": append([]leaseSteadyAnswer{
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

type steadyPlay struct {
	start       string
	faults      map[string]leaseSteadyAnswer
	delays      map[string]float64
	part        func() uint32
	beat, every float64
	minutes     int
	inTurn      map[string]leaseSteadyAnswer
}

func (p steadyPlay) fault(verb string, n int) leaseSteadyAnswer {
	if other, is := p.inTurn[verb]; is && n%2 == 1 {
		return other
	}
	return p.faults[verb]
}

func steadyParts() []func() uint32 {
	drawn := rand.New(rand.NewPCG(9024, 2))
	return []func() uint32{func() uint32 { return 0 }, func() uint32 { return math.MaxUint32 }, drawn.Uint32}
}

type steadyEvent struct {
	at time.Time
	do func()
}

func (p steadyPlay) plays(t *testing.T, search *Search) (went map[string][]float64, waits map[string]int) {
	h := newHeldLease(t, 2)
	play := func() string {
		return fmt.Sprintf("%s, with %+v and %+v in turn, after %v, beats %v", p.start, p.faults, p.inTurn, p.delays, p.every)
	}
	search.hears(t, h, play)
	h.tellsLost = true
	steadyStarts[p.start](h)
	now, beat, ends := scriptTime(11), scriptTime(p.beat), scriptTime(11+60*float64(p.minutes))
	delays := p.delays
	went, waits = map[string][]float64{}, map[string]int{}
	var events []steadyEvent
	epoch, running, released, named := uint64(steadyNewEpoch), uint64(0), uint64(0), 0.0
	reads := func() {
		live := h.epoch()
		if h.mail().step != leaseHold {
			live = 0
		}
		if live == running {
			return
		}
		page := p.fault("page", len(went["page"]))
		if running = live; live == 0 || page.isNone {
			return
		}
		rights, result := h.changes, page.answer.result
		events = append(events, steadyEvent{now.Add(time.Duration(delays["page"] * float64(time.Second))), func() {
			went["page"] = append(went["page"], now.Sub(leaseStart).Seconds())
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
			number, fault := h.sent(due.call, p.part(), now), p.fault(verb, len(went[verb]))
			if at := went[verb]; verb == "release" && due.call.epoch == released && len(at) != 0 && at[len(at)-1] > named && now.Sub(leaseStart).Seconds()-at[len(at)-1] < 4.99 {
				search.Stops(t, fmt.Sprintf("a release goes %.1f s after %.1f, and nothing has answered it or named its epoch since", now.Sub(leaseStart).Seconds()-at[len(at)-1], at[len(at)-1]), play())
				return went, waits
			}
			if verb == "release" {
				released = due.call.epoch
			}
			if went[verb] = append(went[verb], now.Sub(leaseStart).Seconds()); len(went[verb]) > 5000 {
				search.Stops(t, fmt.Sprintf("a %s goes round", verb), play())
				return went, waits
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
				if answer.epoch != 0 || verb == "release" && answer.result != "" {
					named = now.Sub(leaseStart).Seconds()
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
			now, beat = beat, beat.Add(time.Duration(p.every*float64(time.Second)))
			h.beats(now)
		default:
			now = next
			h.waited(now)
		}
		reads()
	}
	return went, waits
}

var steadyBounds = map[string]int{"claim": 40, "read": 100, "release": 75, "page": 60}

func TestLeaseNoSteadyFaultMakesItsCallsGoRound(t *testing.T) {
	t.Parallel()
	verbs, every := []string{"claim", "read", "release", "page"}, 251
	if *EverySearch {
		every = 17
	}
	type worst struct {
		n    int
		text string
	}
	search := NewSearch(t, "one answer held for each call, one in %d of the combinations", every)
	ends := search.Part()
	most, i, parts := map[string]worst{}, 0, steadyParts()
	for _, start := range slices.Sorted(maps.Keys(steadyStarts)) {
		for _, claim := range leaseSteadyAnswers["claim"] {
			for _, read := range leaseSteadyAnswers["read"] {
				for _, release := range leaseSteadyAnswers["release"] {
					for _, page := range leaseSteadyAnswers["page"] {
						for late := range 16 {
							i++
							faults := map[string]leaseSteadyAnswer{"claim": claim, "read": read, "release": release, "page": page}
							if i%every != 0 {
								continue
							}
							delays := map[string]float64{}
							for k, verb := range verbs {
								delays[verb] = []float64{0.1, 61}[late>>k&1]
							}
							went, waits := steadyPlay{start, faults, delays, parts[i/every%len(parts)], 75 + float64(i/every%90), 90, 10, nil}.plays(t, search)
							search.Plays.Add(1)
							for _, verb := range verbs {
								if n := len(went[verb]) - waits[verb]; n > most[verb].n {
									most[verb] = worst{n, fmt.Sprintf("%s: claim %s, read %s, release %s, page %s, after %v: %d in ten minutes, and %d waits", start, claim.name, read.name, release.name, page.name, delays, len(went[verb]), waits[verb])}
								}
							}
						}
					}
				}
			}
		}
	}
	for _, verb := range verbs {
		if t.Logf("%-7s %3d | %s", verb, most[verb].n, most[verb].text); most[verb].n > steadyBounds[verb] {
			t.Errorf("more than %d of a %s: %s", steadyBounds[verb], verb, most[verb].text)
		}
	}
	ends()
}

func TestLeaseK10ALateLookEndsNoPause(t *testing.T) {
	t.Parallel()
	phases := []float64{90, 95, 100}
	if *EverySearch {
		phases = nil
		for at := range 90 {
			phases = append(phases, 75+float64(at))
		}
	}
	search := NewSearch(t, "a page that is answered late, with the first heartbeat at %d moments", len(phases))
	ends := search.Part()
	least, text := 999.0, ""
	for _, start := range []string{"held", "claims", "claims by force", "claim again", "superseded"} {
		for _, claim := range leaseSteadyAnswers["claim"][:4] {
			for _, read := range leaseSteadyAnswers["read"][:5] {
				for _, page := range leaseSteadyAnswers["page"][:3] {
					for _, late := range []float64{0.1, 61} {
						for _, beat := range phases {
							for _, part := range steadyParts() {
								faults := map[string]leaseSteadyAnswer{"claim": claim, "read": read, "release": leaseSteadyAnswers["release"][0], "page": page}
								delays := map[string]float64{"claim": 0.1, "read": 0.1, "release": 0.1, "page": late}
								went, _ := steadyPlay{start, faults, delays, part, beat, 90, 20, nil}.plays(t, search)
								search.Plays.Add(1)
								inPairs := late > 60 || claim.name == "refused twin" && read.name == "me over"
								at := went["claim"]
								for i := 2; i < len(at); i++ {
									pause := at[i] - at[i-1]
									if inPairs {
										pause = max(pause, at[i-1]-at[i-2])
									}
									if at[i-1] > 420 && pause < least {
										least = pause
										text = fmt.Sprintf("%s: claim %s, read %s, page %s after %v, heartbeats from %v: claims at %.1f", start, claim.name, read.name, page.name, late, beat, at)
									}
								}
							}
						}
					}
				}
			}
		}
	}
	if t.Logf("the shortest pause after seven minutes is %.1f s | %s", least, text); least < 59.999 {
		t.Errorf("a claim goes %.1f s after the one before it", least)
	}
	ends()
}

func TestLeaseK10AHeartbeatEachSecond(t *testing.T) {
	for _, read := range leaseSteadyAnswers["read"][:2] {
		faults := map[string]leaseSteadyAnswer{"claim": leaseSteadyAnswers["claim"][1], "read": read, "release": leaseSteadyAnswers["release"][0], "page": leaseSteadyAnswers["page"][0]}
		delays := map[string]float64{"claim": 0.1, "read": 0.1, "release": 0.1}
		for i, longer := range []float64{1, 1.25} {
			went, _ := steadyPlay{"held", faults, delays, steadyParts()[i], 11, 1, 10, nil}.plays(t, nil)
			at, pauses := went["claim"], []float64{5, 10, 20, 40, 60, 60, 60}
			if len(at) < 1+len(pauses) || at[0] > 12 {
				t.Fatalf("%s: the claims go at %.1f", read.name, at)
			}
			for k, pause := range pauses {
				look := slices.IndexFunc(went["read"], func(look float64) bool { return look > at[k] })
				if got := at[k+1] - went["read"][look] - 0.1; math.Abs(got-pause*longer) > 0.01 {
					t.Errorf("%s: the claims go at %.1f, and pause %d is %.1f s, not %.1f", read.name, at, k+1, got, pause*longer)
				}
			}
		}
	}
}

func TestLeaseTwoAnswersInTurnMakeNoCallGoRound(t *testing.T) {
	t.Parallel()
	verbs, every := []string{"claim", "read", "release", "page"}, 1009
	if *EverySearch {
		every = 53
	}
	type worst struct {
		n    int
		text string
	}
	search := NewSearch(t, "two answers in turn to one call, one in %d of the combinations", every)
	ends := search.Part()
	most, i, parts := map[string]worst{}, 0, steadyParts()
	for _, start := range slices.Sorted(maps.Keys(steadyStarts)) {
		for _, verb := range verbs {
			for first, a := range leaseSteadyAnswers[verb] {
				for _, b := range leaseSteadyAnswers[verb][first+1:] {
					for _, claim := range leaseSteadyAnswers["claim"] {
						for _, read := range leaseSteadyAnswers["read"] {
							for _, release := range leaseSteadyAnswers["release"][:4] {
								for _, page := range leaseSteadyAnswers["page"][:3] {
									if i++; i%every != 0 {
										continue
									}
									faults := map[string]leaseSteadyAnswer{"claim": claim, "read": read, "release": release, "page": page}
									faults[verb] = a
									delays := map[string]float64{"claim": 0.1, "read": 0.1, "release": 0.1, "page": 0.1}
									if i/every%4 == 0 {
										delays[verbs[i/every/4%4]] = 61
									}
									went, waits := steadyPlay{start, faults, delays, parts[i/every%len(parts)], 75 + float64(i/every%90), 90, 10, map[string]leaseSteadyAnswer{verb: b}}.plays(t, search)
									search.Plays.Add(1)
									after := 0
									for _, n := range waits {
										after += 2 * n
									}
									for _, v := range verbs {
										if n := len(went[v]) - after; n > most[v].n {
											most[v] = worst{n, fmt.Sprintf("%s: %s %s and %s in turn; claim %s, read %s, release %s, page %s, after %v: %d in ten minutes, and %d waits", start, verb, a.name, b.name, claim.name, read.name, release.name, page.name, delays, len(went[v]), waits[v])}
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}
	for _, v := range verbs {
		if t.Logf("%-7s %3d | %s", v, most[v].n, most[v].text); most[v].n > steadyBounds[v] {
			t.Errorf("more than %d of a %s: %s", steadyBounds[v], v, most[v].text)
		}
	}
	ends()
}

func TestLeaseNoAnswerAndAWaitOfASecondInTurn(t *testing.T) {
	const reason = "the service names the second itself, and a call without an answer waits its 5 seconds in between"
	for verb, start := range map[string]string{"claim": "claim again", "read": "claims by force"} {
		faults := map[string]leaseSteadyAnswer{"claim": steadyWaits[0], "read": steadyWaits[0], "release": leaseSteadyAnswers["release"][0], "page": leaseSteadyAnswers["page"][0]}
		delays := map[string]float64{"claim": 0.1, "read": 0.1, "release": 0.1}
		went, _ := steadyPlay{start, faults, delays, steadyParts()[0], 90, 90, 10, map[string]leaseSteadyAnswer{verb: steadyWaits[2]}}.plays(t, nil)
		at := went[verb]
		if len(at) < 150 {
			t.Errorf("only %d calls of a %s in ten minutes; %s", len(at), verb, reason)
		}
		for i := 11; i < len(at); i++ {
			if at[i]-at[i-11] < 30 {
				t.Errorf("at %.1f more than eleven calls of a %s in 30 seconds; %s", at[i], verb, reason)
			}
		}
	}
}

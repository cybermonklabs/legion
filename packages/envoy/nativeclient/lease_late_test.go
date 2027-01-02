package nativeclient

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

type latePlan struct {
	byForce bool
	delays  map[string][]float64
	answers map[string]leaseAnswer
}

type lateAnswer struct {
	at     time.Time
	number uint64
	answer leaseAnswer
}

const lateMinutes = 20

var lateDelays = []float64{0.1, 5.1, 15.1, 35.1, 60.1, 65.1, 110.1, -1}

func (p latePlan) plays(t *testing.T, search *Search) map[string][]float64 {
	h := newHeldLease(t, 2)
	search.hears(t, h, func() string { return fmt.Sprintf("%+v", p) })
	h.tellsLost = true
	h.endsAt(10, "claim_again")
	if p.byForce {
		h.claim(true, scriptTime(10))
	}
	now, beat, ends := scriptTime(10), scriptTime(90), scriptTime(10+60*lateMinutes)
	went, out := map[string][]float64{}, []lateAnswer(nil)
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
			number, delays := h.sent(due.call, 0, now), p.delays[verb]
			if d := delays[len(went[verb])%len(delays)]; d >= 0 {
				out = append(out, lateAnswer{now.Add(time.Duration(d * float64(time.Second))), number, p.answers[verb]})
			}
			if went[verb] = append(went[verb], now.Sub(leaseStart).Seconds()); len(went[verb]) > 1000 {
				search.Stops(t, fmt.Sprintf("a %s goes round", verb), fmt.Sprintf("%+v", p))
				return went
			}
		}
		slices.SortStableFunc(out, func(a, b lateAnswer) int { return a.at.Compare(b.at) })
		switch {
		case len(out) != 0 && !out[0].at.After(next):
			a := out[0]
			out, now = out[1:], a.at
			h.answered(a.number, a.answer, now)
		case next.Equal(beat):
			now, beat = beat, beat.Add(90*time.Second)
			h.beats(now)
		default:
			now = next
			h.waited(now)
		}
	}
	return went
}

func lateMost(went []float64, from, window float64) (most int) {
	for i, first := range went {
		if first < from || first+window > 10+60*lateMinutes {
			continue
		}
		n := 0
		for _, at := range went[i:] {
			if at < first+window {
				n++
			}
		}
		most = max(most, n)
	}
	return most
}

func lateEach(went []float64) (each [lateMinutes]int) {
	for _, at := range went {
		each[min(int((at-10)/60), lateMinutes-1)]++
	}
	return each
}

type lateWorst struct {
	n    int
	plan latePlan
}

var lateBounds = map[string]map[string]int{
	"claim":   {"in a minute": 9, "in a minute after ten": 6, "in five minutes after ten": 20},
	"read":    {"in a minute": 8, "in a minute after ten": 6, "in five minutes after ten": 20},
	"release": {"in a minute": 12, "in a minute after ten": 12, "in five minutes after ten": 50},
}

func TestLeaseNoPatternOfLateAnswersMakesItsCallsGoRound(t *testing.T) {
	t.Parallel()
	starts, rounds := 6, 25
	if *EverySearch {
		starts, rounds = 48, 63
	}
	reads := []leaseAnswer{leaseOf(leaseMine, 1), leaseOf(leaseHolder{}, 1), {result: "no_lease"}}
	releases := []leaseAnswer{{result: "done"}, {result: "superseded"}}
	verbs := slices.Sorted(maps.Keys(lateBounds))
	draw := rand.New(rand.NewPCG(9024, 1))
	draws := func() []float64 {
		delays := make([]float64, 1+draw.IntN(12))
		for i := range delays {
			delays[i] = lateDelays[draw.IntN(len(lateDelays))]
		}
		return delays
	}
	search := NewSearch(t, "drawn patterns of late answers, %d for each call and kind of claim, each changed %d times", starts, rounds)
	ends := search.Part()
	worst := map[string]map[string]lateWorst{"claim": {}, "read": {}, "release": {}}
	keeps := func(p latePlan, verb string) int {
		went := p.plays(t, search)
		search.Plays.Add(1)
		for _, v := range verbs {
			for span, n := range map[string]int{
				"in a minute": lateMost(went[v], 0, 60), "in a minute after ten": lateMost(went[v], 610, 60), "in five minutes after ten": lateMost(went[v], 610, 300),
			} {
				if n > worst[v][span].n {
					worst[v][span] = lateWorst{n, p}
				}
			}
		}
		return lateMost(went[verb], 610, 300)
	}
	for _, verb := range verbs {
		for _, byForce := range []bool{false, true} {
			for range starts {
				p := latePlan{byForce: byForce, delays: map[string][]float64{"claim": draws(), "read": draws(), "release": draws()}, answers: map[string]leaseAnswer{
					"claim": leaseHeldAnswer(1), "read": reads[draw.IntN(len(reads))], "release": releases[draw.IntN(len(releases))],
				}}
				score := keeps(p, verb)
				for range rounds {
					next := latePlan{byForce: p.byForce, delays: maps.Clone(p.delays), answers: p.answers}
					v := verbs[draw.IntN(len(verbs))]
					next.delays[v] = slices.Clone(p.delays[v])
					next.delays[v][draw.IntN(len(next.delays[v]))] = lateDelays[draw.IntN(len(lateDelays))]
					if n := keeps(next, verb); n >= score {
						p, score = next, n
					}
				}
			}
		}
	}
	for _, verb := range verbs {
		for _, span := range slices.Sorted(maps.Keys(lateBounds[verb])) {
			w := worst[verb][span]
			text := fmt.Sprintf("%-7s %-25s %2d | in each minute %v | %+v", verb, span, w.n, lateEach(w.plan.plays(t, nil)[verb]), w.plan)
			if t.Log(text); w.n > lateBounds[verb][span] {
				t.Errorf("more than %d: %s", lateBounds[verb][span], text)
			}
		}
	}
	ends()
}

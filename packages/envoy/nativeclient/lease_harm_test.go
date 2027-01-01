package nativeclient

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

type harmListener struct {
	testing.TB
	search *Search
	play   string
}

func (l harmListener) Errorf(string, ...any) {}

func (l harmListener) Fatalf(format string, values ...any) {
	l.search.Stops(l.TB, fmt.Sprintf(format, values...), l.play)
}

func harmScript(r *rand.Rand) leaseScript {
	one := func(of ...string) string { return of[r.IntN(len(of))] }
	after := func(from, length float64) float64 { return from + float64(r.IntN(int(length*4)))/4 }
	begins, starts := float64(9+80*r.IntN(2)), one("held", "held", "none")
	word := begins + 1
	var calls, steps []string
	if starts == "none" {
		steps = append(steps, "0.25 B takes")
	}
	if r.IntN(2) == 0 {
		ends, wait := after(word+1, 15), one("waits 0", "waits 1", "waits 5")
		stored := after(word, ends-word)
		calls = append(calls, fmt.Sprintf("claim@%.2f-%.2f %s", word-0.5, stored, wait), fmt.Sprintf("claim@%.2f-%.2f stored %s", stored, ends, wait))
		calls = append(calls, fmt.Sprintf("read@%.2f-%.2f %s", word-1.5, ends, one("answers +0.6", "answers +2", "answers +7", "answers +12", "lost")))
	}
	for range 1 + r.IntN(4) {
		calls = append(calls, "claim@0 "+one("quick", "lost", "unheard", "answers +0.6", "answers +2", "answers +7", "waits 0", "waits 60", "stored waits 0", "stored waits 5", "stored waits 60", "stored waits 1800"))
	}
	for range 1 + r.IntN(3) {
		calls = append(calls, "read@0 "+one("quick", "quick", "lost", "answers +0.6", "answers +2", "answers +7", "answers +30"))
	}
	steps = append(steps, fmt.Sprintf("%.2f ", word)+one("host claim", "host claim", "host claim", "host force"))
	for range r.IntN(5) {
		steps = append(steps, fmt.Sprintf("%.2f ", after(word-2, 20))+one("B takes", "B takes", "C takes", "twin takes", "other lets go", "other lets go", "other lets go", "other hands back", "other is gone", "push", "push", "break"))
	}
	if r.IntN(4) == 0 {
		steps = append(steps, fmt.Sprintf("%.2f ", after(word, 25))+one("host claim", "host claim", "host force", "host release"))
	}
	slices.SortStableFunc(steps, func(a, b string) int {
		return int(4 * (scriptSeconds(strings.Fields(a)[0]) - scriptSeconds(strings.Fields(b)[0])))
	})
	return leaseScript{starts: starts, calls: strings.Join(calls, ", "), steps: strings.Join(steps, ", "), until: word + 400}
}

func TestLeaseNoOrderGivesBackARoleThatItsHostWants(t *testing.T) {
	t.Parallel()
	plays := 4_000
	if *EverySearch {
		plays = 400_000
	}
	search := NewSearch(t, "%d random orders against a service that can store a claim and tell it to wait, judged by what the host loses", plays)
	ends := search.Part()
	for n := range plays {
		s := harmScript(rand.New(rand.NewPCG(uint64(n), 1)))
		play := fmt.Sprintf("order %d, starts %s, calls %q, steps %q", n, s.starts, s.calls, s.steps)
		p := newLeasePlay(harmListener{t, search, play}, uint32(n%2)*500_000)
		p.lease.wrong, p.lease.odd = nil, nil
		p.plays(s)
		if p.isWanted && p.isMine() && !p.held.handedBack && p.hasHeardLost() && p.won[p.held.epoch] == len(p.saidAt) {
			p.harms = append(p.harms, "the role is this process's in the end, and the host has heard that it is lost")
		}
		search.Plays.Add(1)
		for _, harm := range p.harms {
			if search.Complains(t, 1, harm, play+"\n"+strings.Join(p.trace, "\n")); t.Failed() {
				return
			}
		}
	}
	ends()
}

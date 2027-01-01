package nativeclient

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

type orderPlay struct {
	*leaseHand
	now   time.Time
	epoch uint64
	trace []string
}

func (p *orderPlay) calls() {
	for due := p.next(p.now, leaseMail{}); due.call.verb != ""; due = p.next(p.now, leaseMail{}) {
		p.sent(due.call, 0, p.now)
	}
}

func (p *orderPlay) goesOn(length time.Duration) {
	beat, ends := p.now.Add(90*time.Second), p.now.Add(length)
	p.epoch++
	for p.now.Before(ends) {
		p.calls()
		if p.answers("read", true, leaseOf(leaseHolder{}, p.epoch)) {
			continue
		}
		if due := p.next(p.now, leaseMail{}); !due.at.IsZero() && due.at.Before(beat) {
			p.now = due.at
			p.waited(p.now)
			continue
		}
		p.now, beat = beat, beat.Add(90*time.Second)
		p.beats(p.now)
	}
	p.calls()
}

func (p *orderPlay) says(word func()) bool {
	if p.seen.isEnding {
		return false
	}
	word()
	return true
}

func (p *orderPlay) open(verb string, isLast bool) (number uint64) {
	for i := range p.tries {
		if t := &p.tries[i]; t.call.verb == verb && t.isOpen() && p.isPresent(t) && (number == 0 || isLast) {
			number = t.number
		}
	}
	return number
}

func (p *orderPlay) answers(verb string, isLast bool, a leaseAnswer) bool {
	number := p.open(verb, isLast)
	if number == 0 {
		return false
	}
	p.answered(number, a, p.now)
	return true
}

var orderSteps = []struct {
	name string
	does func(p *orderPlay) bool
}{
	{"claims", func(p *orderPlay) bool { return p.says(func() { p.claim(false, p.now) }) }},
	{"claims by force", func(p *orderPlay) bool { return p.says(func() { p.claim(true, p.now) }) }},
	{"the oldest claim wins", func(p *orderPlay) bool { p.epoch++; return p.answers("claim", false, leaseHeldAnswer(p.epoch)) }},
	{"the last claim is refused by B", func(p *orderPlay) bool { return p.answers("claim", true, refusalBy(leaseB)) }},
	{"the last claim is refused by B, who has handed back", func(p *orderPlay) bool { return p.answers("claim", true, refusalAway(leaseB, false)) }},
	{"the last claim has to wait", func(p *orderPlay) bool { return p.answers("claim", true, waitsFor(30*time.Minute)) }},
	{"the look names B, who has handed back", func(p *orderPlay) bool { p.epoch++; return p.answers("read", true, awayOf(leaseB, p.epoch, false)) }},
	{"the look finds nobody", func(p *orderPlay) bool { p.epoch++; return p.answers("read", true, leaseOf(leaseHolder{}, p.epoch)) }},
	{"a page says superseded", func(p *orderPlay) bool {
		live := p.leaseHand.epoch()
		if live != 0 {
			p.mailEnds(leaseMailEnd{epoch: live, rights: p.changes, result: "superseded", isPage: true}, p.now)
		}
		return live != 0
	}},
	{"time passes", func(p *orderPlay) bool {
		due := p.next(p.now, leaseMail{})
		if due.at.IsZero() || due.at.After(p.now.Add(time.Minute)) {
			return false
		}
		p.now = due.at
		p.waited(p.now)
		return true
	}},
	{"lets the role go", func(p *orderPlay) bool { return p.says(func() { p.letsGo(false, p.now) }) }},
	{"the program ends", func(p *orderPlay) bool { return p.says(func() { p.finishes(20*time.Second, p.now) }) }},
	{"the release is done", func(p *orderPlay) bool { return p.answers("release", true, leaseAnswer{result: "done"}) }},
	{"a heartbeat", func(p *orderPlay) bool { p.now = p.now.Add(10 * time.Second); p.beats(p.now); return true }},
	{"the look names this process with its last epoch", func(p *orderPlay) bool {
		return p.seen.ownEpoch != 0 && p.answers("read", true, leaseOf(leaseMine, p.seen.ownEpoch))
	}},
	{"the oldest look names B", func(p *orderPlay) bool { p.epoch++; return p.answers("read", false, leaseOf(leaseB, p.epoch)) }},
	{"the last claim is refused by another process", func(p *orderPlay) bool { return p.answers("claim", true, refusalBy(leasePast)) }},
}

var orderStarts = map[string]string{
	"nothing":                            "",
	"a claim is out twice":               "0 9",
	"pending beside an older claim":      "0 9 4 0 4",
	"a claim by force is out":            "1 7",
	"a hold, and a claim beside it":      "0 2 0",
	"a claim has to wait beside another": "0 9 5",
	"an old look, and a claim beside it": "0 2 13 0",
	"an older word's claim is out":       "0 0 9",
}

func TestLeaseEveryOrderOfAFewEvents(t *testing.T) {
	t.Parallel()
	depth := 4
	if *EverySearch {
		depth = 5
	}
	search := NewSearch(t, "orders of up to %d events from each start", depth)
	for start, before := range orderStarts {
		t.Run(start, func(t *testing.T) {
			ends := search.Part()
			var plays func(steps []int)
			run := func(steps []int) bool {
				p := &orderPlay{leaseHand: newLeaseHand(t), now: scriptTime(0)}
				tells := func(what string) {
					if t.Failed() || !strings.HasPrefix(what, os.Getenv("CHECK")) {
						return
					}
					search.Complains(t, 1, what, start+": "+strings.Join(p.trace, ", "))
				}
				p.wrong, p.odd, p.tellsLost = tells, tells, true
				var first []int
				for _, f := range strings.Fields(before) {
					var n int
					fmt.Sscan(f, &n)
					first = append(first, n)
				}
				for _, n := range append(first, steps...) {
					p.trace = append(p.trace, orderSteps[n].name)
					if !orderSteps[n].does(p) {
						return false
					}
					p.calls()
					p.now = p.now.Add(250 * time.Millisecond)
				}
				if p.lost.isOpen && p.lost.isTold && !p.seen.isEnding {
					p.goesOn(5 * time.Minute)
				}
				return true
			}
			plays = func(steps []int) {
				if search.Plays.Add(1); t.Failed() || !run(steps) || len(steps) == depth {
					return
				}
				for n := range orderSteps {
					plays(append(steps[:len(steps):len(steps)], n))
				}
			}
			if plays(nil); !t.Failed() {
				ends()
			}
		})
	}
}

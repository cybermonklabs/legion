package sessionmailruns

import (
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
)

// Beside plays run and puts one to four further steps right beside moments of its log: a call, an answer, a save, a
// word. ok is false where the runs' own service cannot play it.
func (r *Runs) Beside(run Run, seed uint64, play func(Run) (Outcome, bool)) (_ Run, ok bool) {
	d := &draws{Rand: rand.New(rand.NewPCG(seed, 77))}
	run.Script.Name = fmt.Sprintf("beside %d", seed)
	out, ok := play(run)
	if !ok {
		return run, false
	}
	moments := momentsOf(out.Log)
	for k, most := 0, 1+d.IntN(4); k < 40 && most > 0 && len(moments) > 0; k++ {
		beside := func() seconds {
			x := one(d, moments...) + one[seconds](d, -0.03, -0.01, 0.01, 0.02, 0.04, 0.07, 0.12, 0.4)
			return seconds(math.Round(float64(max(x, 0.01))*100) / 100)
		}
		at := beside()
		steps := slices.Clone(run.Script.Steps)
		for _, s := range r.furtherSteps(d, run.Script.Steps, at, seed*41+uint64(k)+1<<32) {
			s.At = at
			steps, at = append(steps, s), max(at, beside())
		}
		slices.SortStableFunc(steps, func(a, b Step) int { return cmp.Compare(a.At, b.At) })
		if len(steps) > len(run.Script.Steps) && fits(steps) {
			most--
			run.Script.Steps = steps
		}
	}
	return run, true
}

// furtherSteps is one step of another drawn run, or one of those that no run draws: a wait below one second, a list that
// goes back to an earlier one unnoticed, a message that is lost and found again, records that go back to a moment shortly
// before, a mailbox that goes back to an earlier moment and comes again.
func (r *Runs) furtherSteps(d *draws, steps []Step, at seconds, other uint64) []Step {
	if d.IntN(5) == 0 {
		switch d.IntN(5) {
		case 0:
			return []Step{{Do: "later", Within: one[seconds](d, 0.01, 0.05, 0.3, 0.9), For: one[seconds](d, 5, 20, 60)}}
		case 1, 3:
			var names []string
			for _, s := range steps {
				if s.Do == "moment" && s.At < at {
					names = append(names, s.Name)
				}
			}
			now := Step{Do: "moment", Name: fmt.Sprintf("b%d", d.IntN(1000))}
			if len(names) == 0 {
				return []Step{now}
			}
			if d.IntN(2) == 0 {
				return []Step{now, {Do: "restore", Store: "mailboxes", To: one(d, names...), Identity: "new"},
					{Do: "restore", Store: "mailboxes", To: now.Name, Identity: "same"}}
			}
			return []Step{{Do: "restore", Store: "lists", To: one(d, names...), Identity: "unnoticed"}}
		case 2:
			name := fmt.Sprintf("b%d", d.IntN(1000))
			return []Step{{Do: "moment", Name: name}, {Do: "restore", Store: "records", To: name, Identity: "same"}}
		default:
			there := storedBy(steps, at)
			if len(there) == 0 {
				return nil
			}
			m := one(d, there...)
			return []Step{{Do: "lose", Message: m}, {Do: "find", Message: m}}
		}
	}
	from := r.RandomMore(other).Script.Steps
	if s := one(d, from...); s.Do != "start" && s.At > 0 {
		return []Step{s}
	}
	return nil
}

func momentsOf(log []string) (moments []seconds) {
	for _, line := range log {
		var x float64
		if n, _ := fmt.Sscan(line, &x); n == 1 && x > 0 && !strings.Contains(line, "it is saved") && (len(moments) == 0 || seconds(x) != moments[len(moments)-1]) {
			moments = append(moments, seconds(x))
		}
	}
	return moments
}

// fits says whether each step has what it names, and changes the rights where it says so.
func fits(steps []Step) bool {
	known, rights := map[string]bool{"none": true}, "full"
	for _, s := range steps {
		switch {
		case s.Message != "" && !slices.Contains(storedBy(steps, s.At), s.Message), s.Do == "restore" && !known[s.To], s.Do == "rights" && s.Rights == rights:
			return false
		case s.Do == "moment":
			known[s.Name] = true
		case s.Do == "rights":
			rights = s.Rights
		}
	}
	return true
}

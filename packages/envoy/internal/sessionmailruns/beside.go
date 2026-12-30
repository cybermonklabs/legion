package sessionmailruns

import (
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
)

// Beside plays run and puts one to four further steps right beside moments of its log: a call, an answer, a save, a
// word. An even seed takes any moment for each step. With an odd one the steps stand in a row: each comes beside one of
// the next moments after the step before it, in a play that has that step already, and a call that follows can get a
// fault. ok is false where the runs' own service cannot play it.
func (r *Runs) Beside(run Run, seed uint64, play func(Run) (Outcome, bool)) (_ Run, ok bool) {
	d := &draws{Rand: rand.New(rand.NewPCG(seed, 77))}
	inARow := seed%2 == 1
	run.Script.Name = fmt.Sprintf("beside %d", seed)
	out, ok := play(run)
	if !ok {
		return run, false
	}
	last := seconds(-1)
	for k, most := 0, 1+d.IntN(4); k < 40 && most > 0; k++ {
		moments := momentsOf(out.Log)
		if len(moments) == 0 {
			break
		}
		if next := slices.IndexFunc(moments, func(m seconds) bool { return m > last }); inARow && last >= 0 && next >= 0 && d.IntN(4) > 0 {
			moments = moments[next:min(next+4, len(moments))]
		}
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
		if len(steps) == len(run.Script.Steps) || !fits(steps) {
			continue
		}
		most--
		last, run.Script.Steps = at, steps
		if !inARow {
			continue
		}
		if out, ok = play(run); !ok {
			return run, false
		}
		if d.IntN(3) == 0 {
			if f, found := r.faultAfter(d, out.Log, last); found {
				run.Faults = append(slices.Clone(run.Faults), f)
			}
		}
	}
	return run, true
}

// furtherSteps is one step of another drawn run, or one of those that no run draws: a wait below one second, a list that
// goes back to an earlier one unnoticed, a message that is lost and found again.
func (r *Runs) furtherSteps(d *draws, steps []Step, at seconds, other uint64) []Step {
	if d.IntN(5) == 0 {
		switch d.IntN(3) {
		case 0:
			return []Step{{Do: "later", Within: one[seconds](d, 0.01, 0.05, 0.3, 0.9), For: one[seconds](d, 5, 20, 60)}}
		case 1:
			var names []string
			for _, s := range steps {
				if s.Do == "moment" && s.At < at {
					names = append(names, s.Name)
				}
			}
			if len(names) == 0 {
				return []Step{{Do: "moment", Name: fmt.Sprintf("b%d", d.IntN(1000))}}
			}
			return []Step{{Do: "restore", Store: "lists", To: one(d, names...), Identity: "unnoticed"}}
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

var callLines = []struct {
	call string
	line *regexp.Regexp
}{
	{"list", regexp.MustCompile(`^list (on|ends)`)}, {"mail", regexp.MustCompile(`^mail (after|from)`)},
	{"receipt", regexp.MustCompile(`^receipt \d+ handled`)}, {"refuse", regexp.MustCompile(`^refuse \d+ `)},
	{"heartbeat", regexp.MustCompile(`^heartbeat (at|ends)`)}, {"save", regexp.MustCompile(`^save `)},
	{"give", regexp.MustCompile(`^host gets`)}, {"whole", regexp.MustCompile(`^the host is asked`)},
}

// faultAfter is a fault for one of the first three calls that go out after at.
func (r *Runs) faultAfter(d *draws, log []string, at seconds) (At, bool) {
	count, next := map[string]int{}, []string{}
	for _, line := range log {
		var x float64
		if n, _ := fmt.Sscan(line, &x); n != 1 {
			continue
		}
		_, what, _ := strings.Cut(strings.TrimSpace(line), " ")
		for _, c := range callLines {
			if c.line.MatchString(strings.TrimSpace(what)) {
				if count[c.call]++; seconds(x) > at && len(next) < 3 {
					next = append(next, fmt.Sprintf("%s %d", c.call, count[c.call]))
				}
			}
		}
	}
	if len(next) == 0 {
		return At{}, false
	}
	call := one(d, next...)
	of := slices.DeleteFunc(slices.Clone(r.Faults), func(f Fault) bool { return !slices.Contains(f.On, kindOf(call)) })
	if len(of) == 0 {
		return At{}, false
	}
	return At{Call: call, Fault: one(d, of...)}, true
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

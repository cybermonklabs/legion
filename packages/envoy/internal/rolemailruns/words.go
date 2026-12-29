package rolemailruns

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Words is the play of the host's words for one role: every sequence of so many words, with so many
// events among them, from each start.
type Words struct {
	Role   string      `json:"role"`
	Starts []Script    `json:"starts"`
	Says   []Step      `json:"says"`
	Events []Step      `json:"events"`
	Faults []string    `json:"faults"`
	Plays  []WordsPlay `json:"plays"`
	Every  []WordsPlay `json:"every"`
}

// WordsPlay is the sequences of Words words and Events events, each step Apart seconds after the one
// before it: once without a fault, and once with each fault at each of the first Calls calls on who holds
// the role.
type WordsPlay struct {
	Words  int       `json:"words"`
	Events int       `json:"events"`
	Apart  []seconds `json:"apart"`
	Calls  int       `json:"calls"`
}

func (r Runs) readWords() error {
	w := r.Words
	if _, ok := r.World.Roles[w.Role]; !ok || len(w.Starts) == 0 {
		return fmt.Errorf("the words are for %q, from %d starts", w.Role, len(w.Starts))
	}
	for _, s := range slices.Concat(w.Says, w.Events) {
		if !slices.Contains(stepNames, s.Do) || !slices.Contains(rightsNames, s.Rights) {
			return fmt.Errorf("the words have the step %+v, and a name in it means nothing", s)
		}
	}
	for _, name := range w.Faults {
		if !slices.ContainsFunc(r.Faults, func(f Fault) bool { return f.Name == name }) {
			return fmt.Errorf("the words have the fault %q, which the file does not know", name)
		}
	}
	return nil
}

func (w Words) sequences(words, events int) (all [][]Step) {
	var grow func(sequence []Step, words, events int)
	grow = func(sequence []Step, words, events int) {
		if words == 0 && events == 0 {
			all = append(all, slices.Clone(sequence))
		}
		if words > 0 {
			for _, s := range w.Says {
				grow(append(sequence, s), words-1, events)
			}
		}
		if events > 0 {
			for _, s := range w.Events {
				grow(append(sequence, s), words, events-1)
			}
		}
	}
	grow(nil, words, events)
	return all
}

func (w Words) script(start Script, sequence []Step, apart seconds) (Script, time.Duration) {
	begins := start.Steps[len(start.Steps)-1].At + 3
	s := Script{Steps: slices.Clone(start.Steps)}
	rights, said := "full", make([]string, len(sequence))
	for i, step := range sequence {
		step.At, step.Role = begins+seconds(i)*apart, w.Role
		said[i] = strings.TrimPrefix(step.Do, "host_")
		switch {
		case step.ByForce:
			said[i] += " by force"
		case step.Do == "rights":
			if step.Role = ""; step.Rights == rights {
				step.Rights = "full"
			}
			rights = step.Rights
			said[i] = "rights " + rights
		case step.Do == "break":
			step.Role = ""
		}
		s.Steps = append(s.Steps, step)
	}
	s.Name = fmt.Sprintf("%s: %s, %vs apart", start.Name, strings.Join(said, ", "), float64(apart))
	return s, begins.d()
}

func (w Words) firstCalls(went []Went, from time.Duration, most int) (calls []string) {
	for _, one := range went {
		verb, role, _ := strings.Cut(kindOf(one.Call), " ")
		if len(calls) < most && one.At >= from && role == w.Role && asksWho(verb) {
			calls = append(calls, one.Call)
		}
	}
	return calls
}

// WordsRuns is the play of the host's words as a list of runs. Base plays a script without a fault, and
// says which calls go out in it.
func (r Runs) WordsRuns(plays []WordsPlay, base func(Script) Outcome) (all []Run) {
	add := func(s Script, begins time.Duration, calls int) {
		all = append(all, Run{Script: s})
		for _, call := range r.Words.firstCalls(base(s).Calls, begins, calls) {
			for _, f := range r.faultsAt(call) {
				if slices.Contains(r.Words.Faults, f.Name) {
					all = append(all, Run{Script: s, Faults: []At{{call, f}}})
				}
			}
		}
	}
	for _, p := range plays {
		for _, sequence := range r.Words.sequences(p.Words, p.Events) {
			for _, start := range r.Words.Starts {
				for _, apart := range p.Apart {
					script, begins := r.Words.script(start, sequence, apart)
					add(script, begins, p.Calls)
				}
			}
		}
	}
	return all
}

package goingjudge

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/agentloop"
)

const noMatch = "no-match"

type question struct {
	instruction string
	options     map[string]string
}

func yesNo(instruction string) question { return question{instruction: instruction} }

func choose(instruction string, options map[string]string) question {
	return question{instruction: instruction, options: options}
}

func choices(key, description string) map[string]string {
	options := map[string]string{noMatch: "None of the eligible options fits the request"}
	if key != "" {
		options[key] = description
	}
	return options
}

func (p planningRun) decide(state planningState, questions map[string]question) (decisions, error) {
	raw, err := json.Marshal(state)
	if err != nil {
		return decisions{}, err
	}
	wire := make(map[string]agentloop.Question, len(questions))
	for name, q := range questions {
		w := agentloop.Question{Type: "noul", Instructions: q.instruction}
		if q.options != nil {
			if len(q.options) > 255 {
				return decisions{}, askAbout("Narrow the request so there are fewer choices to compare.")
			}
			w.Type = "choice"
			w.Criteria, err = json.Marshal(q.options)
			if err != nil {
				return decisions{}, err
			}
		}
		wire[name] = w
	}
	if err := p.ctx.Err(); err != nil {
		return decisions{}, err
	}
	result, err := p.ports.Decide(p.ctx, agentloop.DecideRequest{State: raw, Questions: wire})
	if err != nil {
		return decisions{}, fmt.Errorf("typed decision: %w", err)
	}
	if result.Fault != "" && result.Fault != agentloop.FaultMalformed {
		return decisions{}, fmt.Errorf("typed decision: %s", result.Fault)
	}
	if result.Fault == agentloop.FaultMalformed {
		result.Answers = nil
	}
	return decisions{questions: questions, answers: result.Answers, threshold: p.threshold}, nil
}

func probability(p float64) bool { return p >= 0 && p <= 1 }

type verdict uint8

const (
	uncertain verdict = iota
	no
	yes
)

type decisions struct {
	questions map[string]question
	answers   map[string]agentloop.Decision
	threshold float64
}

func (d decisions) noul(name string) verdict {
	a := d.answers[name]
	if q, asked := d.questions[name]; !asked || q.options != nil || a.Type != "noul" || a.Noul == nil || !probability(*a.Noul) {
		return uncertain
	}
	p := *a.Noul
	switch {
	case p > .5 && p >= d.threshold:
		return yes
	case p < .5 && 1-p >= d.threshold:
		return no
	default:
		return uncertain
	}
}

func (d decisions) yes(name string) bool { return d.noul(name) == yes }

func (d decisions) choice(name string) string {
	a := d.answers[name]
	options := d.questions[name].options
	if _, offered := options[a.Choice]; !offered || a.Type != "choice" || len(options) != len(a.Probabilities) {
		return ""
	}
	p, present := a.Probabilities[a.Choice]
	if !present || !probability(p) || p < d.threshold {
		return ""
	}
	for key, other := range a.Probabilities {
		if _, offered := options[key]; !offered || !probability(other) || key != a.Choice && other >= p {
			return ""
		}
	}
	return a.Choice
}

func (d decisions) clarify(name, prompt string) error {
	ordered := slices.Sorted(maps.Keys(d.questions[name].options))
	ordered = slices.DeleteFunc(ordered, func(key string) bool { return key == noMatch })
	if a := d.answers[name]; a.Type == "choice" {
		rank := func(key string) float64 {
			if p, ok := a.Probabilities[key]; ok && probability(p) {
				return p
			}
			return -1
		}
		slices.SortStableFunc(ordered, func(a, b string) int { return cmp.Compare(rank(b), rank(a)) })
	}
	return askAbout(prompt, ordered...)
}

type askError struct{ clarification Clarification }

func (a *askError) Error() string { return a.clarification.Question }

func askAbout(prompt string, options ...string) error {
	return &askError{Clarification{Question: prompt, Choices: options}}
}

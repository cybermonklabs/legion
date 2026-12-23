package verdict

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

var (
	// Each phase of `quint verify --inductive-invariant` prints its line before it starts: [1/N]
	// the initial states, [2/N] the step, and, where --invariants lists properties, [3/3] the
	// implication (quint/src/verify.ts:269-331 at v0.35.0).
	inductivePhase = regexp.MustCompile(`(?m)^> \[([1-9])/[1-9]\] Checking whether `)
	inductiveOK    = regexp.MustCompile(`(?m)^\[ok\] No violation found\b`)
)

// Inductive reads one `quint verify --inductive-invariant invariant --invariants holds...`, and
// gives a verdict for each of holds. A violation names the phase it broke: the initial states and
// the step fail every hold, and the implication fails each hold it names, which leaves the others
// undecided.
func Inductive(out checker.Output, invariant string, holds []string) map[string]Verdict {
	results := make(map[string]Verdict, len(holds))
	all := func(v Verdict) map[string]Verdict {
		for _, hold := range holds {
			results[hold] = v
		}
		return results
	}
	if v := quintProblem(out); v.Status != "" {
		return all(v)
	}
	text := manifest.NormalizeLines(out.Text)
	violation := simViolation.FindStringIndex(text)
	if violation == nil {
		if out.Code == 0 && inductiveOK.MatchString(text) {
			return all(Verdict{Status: Pass, Detail: "proved: " + invariant + " holds initially, every step keeps it, and it implies the property"})
		}
		return all(Unavailable(out, fmt.Sprintf("no inductive check result (exit %d)", out.Code)))
	}
	phase := ""
	for _, m := range inductivePhase.FindAllStringSubmatchIndex(text[:violation[0]], -1) {
		phase = text[m[2]:m[3]]
	}
	failed := func(detail string) Verdict {
		return Verdict{Status: Fail, Detail: detail, Trace: out.Text, Counterexample: true}
	}
	switch phase {
	case "1":
		return all(failed(invariant + " fails in an initial state"))
	case "2":
		return all(failed(invariant + " is not inductive: a step from a state where it holds breaks it, so a clause is missing or the protocol broke; the simulate and TLC rows show whether a reachable state breaks a property"))
	case "3":
		var named []string
		for line := range strings.Lines(text[violation[0]:]) {
			if m := simNames.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
				named = append(named, m[1])
			}
		}
		undecided := Verdict{Status: NoResult, Detail: "undecided: the implication check stopped at " + strings.Join(named, ", ")}
		for _, hold := range holds {
			results[hold] = undecided
			if slices.Contains(named, hold) {
				results[hold] = failed(invariant + " does not imply " + hold)
			}
		}
		return results
	}
	return all(Unavailable(out, "a violation outside the inductive check's phases"))
}

// InductivePart decides one obligation, not the property proved by all parts together.
func InductivePart(out checker.Output) Verdict {
	if v := quintProblem(out); v.Status != "" {
		return v
	}
	text := manifest.NormalizeLines(out.Text)
	if out.Code != 0 && simViolation.MatchString(text) && strings.Contains(text, "error: found a counterexample") {
		return Verdict{Status: Fail, Detail: "proof obligation has a counterexample", Trace: out.Text, Counterexample: true}
	}
	if out.Code == 0 && inductiveOK.MatchString(text) && !simViolation.MatchString(text) {
		return Verdict{Status: Pass, Detail: "proved this obligation"}
	}
	return Unavailable(out, fmt.Sprintf("no proof obligation result (exit %d)", out.Code))
}

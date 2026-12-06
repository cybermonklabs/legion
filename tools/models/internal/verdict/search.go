package verdict

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

var (
	tlcComplete    = regexp.MustCompile(`(?m)^Model checking completed\. No error has been found\.`)
	tlcEmptyQueue  = regexp.MustCompile(`(?:^|[^0-9,])[1-9][0-9]*(?:,[0-9]{3})* distinct states found, 0 states left on queue\b`)
	tlcInvariant   = regexp.MustCompile(`(?m)^Error: Invariant (` + manifest.Ident + `) is violated\b`)
	tlcTemporal    = regexp.MustCompile(`(?m)^Error: Temporal (?:property (` + manifest.Ident + `) was|properties were) violated\b`)
	simComplete    = regexp.MustCompile(`(?m)^\[(?:ok\] No violation found\b|warning\] No violation found, but no trace reached )`)
	simViolation   = regexp.MustCompile(`(?m)^\[violation\] Found an issue\b`)
	simNames       = regexp.MustCompile(`^❌\s+(` + manifest.Ident + `)$`)
	observed       = regexp.MustCompile(`(?m)^\[observed\] Observed (` + manifest.Ident + `)(?:, which stopped the run)?(?:\s|$)`)
	notObserved    = regexp.MustCompile(`(?m)^\[not observed\] (?:No trace reached|No reachable state satisfies) (` + manifest.Ident + `)(?:\s|$)`)
	simNotObserved = regexp.MustCompile(`(?m)^\[not observed\] No trace reached `)
	witnessCount   = regexp.MustCompile(`(?m)^(` + manifest.Ident + `) was observed in [1-9][0-9]* trace\(s\) out of [0-9]+ explored\b`)
)

type searchOutput struct {
	checker.Output
	text        string
	exploration Exploration
	tlc         bool
	// alone marks a TLC run whose config checks one property and no invariant, with TLC's
	// deadlock check off (-deadlock), so every violation it reports is that property's.
	alone               bool
	problem             Verdict
	complete, violation bool
	invariant           string
	temporal            []string
	names               map[string]bool
}

func classifySearch(out checker.Output, tlc bool, samples ...json.Number) searchOutput {
	text := manifest.NormalizeLines(out.Text)
	result := searchOutput{Output: out, text: text, tlc: tlc, problem: quintProblem(out)}
	var bound json.Number
	if len(samples) > 0 {
		bound = samples[0]
	}
	result.exploration = QuintExplored(out, tlc, bound)
	if result.problem.Status != "" {
		return result
	}
	if tlc {
		result.complete = tlcComplete.MatchString(text) && tlcEmptyQueue.MatchString(text)
		if m := tlcInvariant.FindStringSubmatch(text); m != nil {
			result.invariant = m[1]
		}
		result.temporal = tlcTemporal.FindStringSubmatch(text)
	} else {
		result.complete = simComplete.MatchString(text)
		result.violation = simViolation.MatchString(text)
		if result.violation {
			result.names = map[string]bool{}
			for line := range strings.Lines(text) {
				if m := simNames.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
					result.names[m[1]] = true
				}
			}
		}
	}
	return result
}

// QuintSearch returns an empty verdict if a completed sample cannot decide the check. A TLC
// output here may come from a run that checks other properties or invariants too, so a temporal
// violation decides prop only where TLC names prop itself, q_temporalProps or <module>_S_<prop>.
func QuintSearch(out checker.Output, prop manifest.Property, module string, tlc, deferAbsence bool, samples ...json.Number) Verdict {
	return classifySearch(out, tlc, samples...).property(prop, module, deferAbsence)
}

// TLCAlone reads a TLC run whose config names prop's one operator and no other property or
// invariant, and which checks no deadlock (-deadlock), as the runner's wrapper for each check
// does. Every violation such a run reports is prop's own. A temporal property's []P conjuncts are
// the case that needs it: TLC checks each as an implied invariant and names it by the definition
// it unfolds to, so for `neverThree = always(noThree)` it reports `Invariant noThree is violated`.
func TLCAlone(out checker.Output, prop manifest.Property, module string) Verdict {
	r := classifySearch(out, true)
	r.alone = true
	return r.property(prop, module, false)
}

func (r searchOutput) property(prop manifest.Property, module string, deferAbsence bool) (v Verdict) {
	defer func() { v.Exploration = r.exploration }()
	deferAbsence = deferAbsence && prop.Stage != "simulate"
	if r.problem.Status != "" {
		return r.problem
	}
	name := prop.Name
	if prop.Kind == "witness" {
		// One TLC run checks one negated observation, so its violation is the observation.
		// A simulation says so in its own words, because it searches every witness at once.
		reached := namesProperty(observed, r.text, name)
		absent := namesProperty(notObserved, r.text, name)
		if r.tlc {
			reached, absent = r.invariant == "q_noObservation0", r.complete
		}
		if reached {
			return Verdict{Status: Pass, Detail: "observed " + name}
		}
		if absent {
			if deferAbsence {
				return Verdict{}
			}
			return Verdict{Status: Fail, Detail: "no trace reached " + name, Trace: r.Text, Counterexample: r.tlc}
		}
	} else {
		violated := r.names[name]
		if r.tlc {
			if prop.Temporal {
				violated = r.alone && (r.temporal != nil || r.invariant != "") ||
					r.temporal != nil && (r.temporal[1] == "" || r.temporal[1] == "q_temporalProps" || r.temporal[1] == name) ||
					r.invariant == name || r.invariant == "q_temporalProps" || module != "" && r.invariant == module+"_S_"+name
			} else {
				violated = r.invariant == "q_inv" || r.invariant == name
			}
		}
		if violated {
			status := Fail
			if prop.Kind == "violate" {
				status = Pass
			}
			return Verdict{Status: status, Detail: name + " was violated", Trace: r.Text, Counterexample: true}
		}
		if r.complete {
			if deferAbsence {
				return Verdict{}
			}
			status := Pass
			if prop.Kind == "violate" {
				status = Fail
			}
			return Verdict{Status: status, Detail: "no violation of " + name + " found"}
		}
	}
	return Unavailable(r.Output, fmt.Sprintf("no checker result for %s (exit %d)", name, r.Code))
}

func namesProperty(pattern *regexp.Regexp, text, name string) bool {
	for _, match := range pattern.FindAllStringSubmatch(text, -1) {
		if match[1] == name {
			return true
		}
	}
	return false
}

// QuintHolds omits properties that need a separate check after a grouped violation.
func QuintHolds(out checker.Output, props []manifest.Property, tlc bool, samples ...json.Number) map[string]Verdict {
	r := classifySearch(out, tlc, samples...)
	if tlc && len(props) > 1 && r.invariant == "q_inv" {
		return nil
	}
	results := make(map[string]Verdict, len(props))
	knownViolation := false
	for _, p := range props {
		v := r.property(p, "", false)
		results[p.Name] = v
		knownViolation = knownViolation || v.Counterexample
	}
	if !tlc && knownViolation {
		for name, v := range results {
			if !v.Counterexample {
				delete(results, name)
			}
		}
	}
	return results
}

// QuintWitnesses omits unstaged witnesses that a completed simulation did not reach.
func QuintWitnesses(out checker.Output, props []manifest.Property, samples ...json.Number) map[string]Verdict {
	r := classifySearch(out, false, samples...)
	text, problem := r.text, r.problem
	if problem.Status == "" && !simComplete.MatchString(text) && !simNotObserved.MatchString(text) {
		problem = Unavailable(out, fmt.Sprintf("no checker result for witnesses (exit %d)", out.Code))
		problem.Exploration = r.exploration
	}
	results := make(map[string]Verdict, len(props))
	if problem.Status != "" {
		for _, p := range props {
			problem.Exploration = r.exploration
			results[p.Name] = problem
		}
		return results
	}
	reached := make(map[string]bool)
	for _, m := range witnessCount.FindAllStringSubmatch(text, -1) {
		reached[m[1]] = true
	}
	for _, p := range props {
		if reached[p.Name] {
			results[p.Name] = Verdict{Status: Pass, Detail: "observed " + p.Name, Exploration: r.exploration}
		} else if p.Stage == "simulate" {
			results[p.Name] = Verdict{Status: Fail, Detail: "no trace reached " + p.Name, Exploration: r.exploration}
		}
	}
	return results
}

// FamilyHolds classifies one combined TLC run without attributing an anonymous
// violation to a specific property or rerunning the family.
func FamilyHolds(out checker.Output, props []manifest.Property) (v Verdict) {
	r := classifySearch(out, true)
	defer func() { v.Exploration = r.exploration }()
	if r.problem.Status != "" {
		return r.problem
	}
	for _, p := range props {
		v := r.property(p, "", false)
		if v.Status == Fail {
			if r.invariant == "q_inv" {
				v.Detail = "a hold invariant was violated"
			}
			return v
		}
	}
	if r.complete {
		return Verdict{Status: Pass, Detail: "no violation of the hold invariants found"}
	}
	return Unavailable(out, fmt.Sprintf("no checker result for hold invariants (exit %d)", out.Code))
}

func Fault(v Verdict) Verdict {
	if v.Counterexample {
		return Verdict{Status: Pass, Detail: "caught: " + v.Detail, Trace: v.Trace, Exploration: v.Exploration}
	}
	if v.Status == Pass || v.Status == Fail {
		return Verdict{Status: Fail, Detail: "fault escaped: " + v.Detail, Trace: v.Trace, Exploration: v.Exploration}
	}
	return v
}

// Observation reads a check of a planted fault's additional observation on the patched tree.
// Without a reason the property must still hold there, so its own verdict stands and a
// counterexample fails it. With one, the fault may violate it: the property's own counterexample
// and a completed clean result both pass, each saying which it was. A check that decided nothing,
// such as a deadlock, a timeout or an incomplete sample, stays undecided either way.
func Observation(v Verdict, reason string) Verdict {
	switch {
	case v.Status != Pass && v.Status != Fail:
		return v
	case reason == "" && v.Counterexample:
		v.Detail = "unlisted violation: " + v.Detail
	case reason == "":
		v.Detail = "holds under the fault: " + v.Detail
	case v.Counterexample:
		v.Status, v.Detail = Pass, "co-violation observed: "+reason+": "+v.Detail
	case v.Status == Pass:
		v.Detail = "co-violation not observed: " + v.Detail + " (permitted: " + reason + ")"
	}
	return v
}

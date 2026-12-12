package manifest

import (
	"fmt"
	"slices"
	"strings"
)

// QuintStages are a Quint model's stages, in the order a run reports them.
var QuintStages = []string{"typecheck", "test", "simulate", "exhaustive", "go-tests"}

// quintStagesAt returns the stages a Quint model runs at a depth: typecheck always, test where it
// has Quint tests, its own or an input the depth reads (InputAt), a search stage where the depth
// has its bounds and a property it checks, as the depth routes it, and go-tests where a property it
// checks names a Go test.
func quintStagesAt(m object, facts modelFacts, name string, d object) []string {
	stages := []string{"typecheck"}
	inputs, _ := m.get("inputs").([]any)
	if len(texts(facts.config, "tests")) != 0 || slices.ContainsFunc(inputs, func(in any) bool {
		return in.(object).text("use") == "quint-test" && InputAt(in.(object).text("depth"), name)
	}) {
		stages = append(stages, "test")
	}
	for _, stage := range searchStages {
		if d.has(stage) && slices.ContainsFunc(facts.props, func(p property) bool { return p.at(d).ChecksAt(name) && p.at(d).ChecksStage(stage) }) {
			stages = append(stages, stage)
		}
	}
	if slices.ContainsFunc(facts.props, func(p property) bool { return p.goTest && p.routing().ChecksAt(name) }) {
		stages = append(stages, "go-tests")
	}
	return stages
}

// legs checks each depth's legs: CI runs each leg as a job of its own, side by side, so the legs
// must split the depth's checks without dropping one or running one twice. Every stage the depth
// runs is in exactly one leg, except typecheck, which a leg may repeat; a leg names only stages
// the depth runs; and of the stages the depth runs, those that decide one property, as the depth
// routes it (Property.DecidingStages, Depth.Routed), are in one leg. An unstaged non-temporal
// property is decided by simulate and exhaustive together where the depth runs both: a witness
// the samples miss waits for TLC, and a run selects the property into each leg that runs either
// stage. An unstaged temporal property is decided by exhaustive alone, and a property with a stage
// or a Go test by one stage, so neither ties two legs. A planted fault is checked against its
// property's results, so it goes with them, except at a depth with faults legs (faultsLeg).
func (v validator) legs(m object, facts modelFacts) error {
	depths := m.obj("depths")
	for _, name := range []string{"ci", "deep"} {
		d := depths.obj(name)
		if !d.has("legs") {
			if err := v.routedFaults(d, facts, name, false); err != nil {
				return err
			}
			continue
		}
		field := "depths." + name + ".legs"
		if facts.kind != "quint" {
			return v.error(field, "only a Quint model's depth runs in legs; every Lean stage needs the model's one build")
		}
		items, err := v.array(d, "legs", field)
		if err != nil {
			return err
		}
		if len(items) < 2 {
			return v.error(field, "expected two or more legs; a depth without legs runs in one")
		}
		runs := quintStagesAt(m, facts, name, d)
		names := make(set)
		in := map[string]int{}
		typechecked := false
		var faultsLegs []legFaults
		for i, item := range items {
			legField := fmt.Sprintf("%s[%d]", field, i)
			leg, err := v.fields(item, legField, "name stages", "faults workers")
			if err != nil {
				return err
			}
			if err := v.unique(leg.get("name"), names, legField+".name", modelIDPattern); err != nil {
				return err
			}
			faults, kind := leg.has("faults"), ""
			if faults {
				if kind, err = v.faultsKind(leg.get("faults"), field, legField, faultsLegs); err != nil {
					return err
				}
				faultsLegs = append(faultsLegs, legFaults{i, kind})
			}
			if leg.has("workers") {
				if !faults || kind == "go" {
					return v.error(legField+".workers", "only a faults leg that runs Quint faults takes workers, the TLC workers of its searches of them")
				}
				if !positive(leg.get("workers")) {
					return v.error(legField+".workers", "expected a positive integer")
				}
			}
			stages, err := v.array(leg, "stages", legField+".stages")
			if err != nil {
				return err
			}
			if len(stages) == 0 {
				return v.error(legField+".stages", "expected a non-empty array")
			}
			seen := make(set)
			for j, value := range stages {
				stageField := fmt.Sprintf("%s.stages[%d]", legField, j)
				stage, ok := value.(string)
				if !ok || !slices.Contains(QuintStages, stage) {
					return v.error(stageField, "expected a Quint stage: "+strings.Join(QuintStages, ", "))
				}
				if seen[stage] {
					return v.error(stageField, "the leg names "+stage+" twice")
				}
				seen[stage] = true
				if faults && !slices.Contains(faultsLegKinds[kind].stages, stage) {
					return v.error(stageField, faultsLegKinds[kind].reason)
				}
				if !slices.Contains(runs, stage) {
					return v.error(stageField, "depths."+name+" runs no "+stage+" for this model")
				}
				if stage == "typecheck" {
					typechecked = true
					continue
				}
				if faults {
					continue // It runs only the Go tests its Go faults need, so another leg runs go-tests too.
				}
				if other, ok := in[stage]; ok {
					return v.error(stageField, fmt.Sprintf("%s also runs in %s[%d]; each stage but typecheck runs in one leg", stage, field, other))
				}
				in[stage] = i
			}
			if kind == "go" && !seen["go-tests"] {
				return v.error(legField+".stages", "a faults leg of Go faults names go-tests, where it runs each Go fault after its plain Go test")
			}
		}
		if !typechecked {
			return v.error(field, "no leg runs typecheck, which checks the model")
		}
		for _, stage := range runs {
			if _, ok := in[stage]; ok || stage == "typecheck" {
				continue
			}
			decides := "the model's Quint tests"
			for i, p := range facts.props {
				if p.at(d).ChecksAt(name) && slices.Contains(p.at(d).DecidingStages(), stage) {
					decides = fmt.Sprintf("properties[%d] (%s)", i, p.name)
					break
				}
			}
			return v.error(field, fmt.Sprintf("no leg runs %s, which depths.%s runs, so no leg decides %s", stage, name, decides))
		}
		for i, p := range facts.props {
			if !p.at(d).ChecksAt(name) {
				continue
			}
			deciding := slices.DeleteFunc(slices.Clone(runs), func(stage string) bool { return !slices.Contains(p.at(d).DecidingStages(), stage) })
			for _, stage := range deciding[min(1, len(deciding)):] {
				if in[stage] != in[deciding[0]] {
					return v.error(field, fmt.Sprintf("%s[%d] runs %s and %s[%d] runs %s, which together decide properties[%d] (%s); put the stages that decide a property in one leg",
						field, in[deciding[0]], deciding[0], field, in[stage], stage, i, p.name))
				}
			}
		}
		if len(faultsLegs) != 0 {
			if err := v.faultsLeg(d, facts, name, faultsLegs); err != nil {
				return err
			}
		}
		if err := v.routedFaults(d, facts, name, len(faultsLegs) != 0); err != nil {
			return err
		}
	}
	return nil
}

// legFaults is a faults leg of a depth: its index among the depth's legs, and its kind, the key of
// faultsLegKinds.
type legFaults struct {
	index int
	kind  string
}

// faultsLegKinds are the kinds of faults leg, by their faults value, "" for true: the planted
// faults each runs, and the stages it may name, for the reason given.
var faultsLegKinds = map[string]struct {
	faults, reason string
	stages         []string
}{
	"": {"every planted fault of the depth", "a faults leg names only typecheck and go-tests: it searches each Quint fault with TLC itself and runs only the Go tests its Go faults need",
		[]string{"typecheck", "go-tests"}},
	"quint": {"the depth's Quint faults", "a faults leg of Quint faults names only typecheck: it searches each Quint fault with TLC itself and runs no Go test",
		[]string{"typecheck"}},
	"go": {"the depth's Go faults", "a faults leg of Go faults names only typecheck and go-tests: it runs each Go fault after its plain Go test and searches no Quint fault",
		[]string{"typecheck", "go-tests"}},
}

// faultsKind reads a leg's faults: true for a leg of every planted fault of the depth, given as "",
// or "quint" or "go" for a leg of one kind of them. A depth's faults legs are one leg of every
// planted fault, or at most one leg of each kind, so it refuses a leg that joins another of the
// depth's faults legs before it otherwise.
func (v validator) faultsKind(value any, field, legField string, before []legFaults) (string, error) {
	kind, _ := value.(string)
	if value != true && kind != "quint" && kind != "go" {
		return "", v.error(legField+".faults", `expected true, "quint" or "go"`)
	}
	for _, other := range before {
		switch {
		case other.kind == "" && kind == "":
			return "", v.error(legField+".faults", fmt.Sprintf("%s[%d] is the faults leg already; one leg runs every planted fault of the depth", field, other.index))
		case other.kind == "" || kind == "":
			return "", v.error(legField+".faults", fmt.Sprintf("%s[%d] runs %s; a depth's faults legs are one leg of every planted fault, or one leg of each kind of fault",
				field, other.index, faultsLegKinds[other.kind].faults))
		case other.kind == kind:
			return "", v.error(legField+".faults", fmt.Sprintf("%s[%d] runs %s already; one leg runs each kind of planted fault", field, other.index, faultsLegKinds[kind].faults))
		}
	}
	return kind, nil
}

// faultsLeg checks the depth of faults legs (legs). Each planted fault the depth checks is run by
// one of them: a Quint fault, of a property the model checks in Quint, by a leg of every planted
// fault or of the Quint faults, and a Go fault, of a Go property, by a leg of every planted fault
// or of the Go faults. The leg that runs the Quint faults searches each with TLC at the depth's
// exhaustive bounds, as a patch, with no baseline of its property: the depth has those bounds and
// no fault module, and each such fault names exhaustive, the stage it runs in, which is how
// Leg.RunsFault tells it from a Go fault, which names none.
func (v validator) faultsLeg(d object, facts modelFacts, depth string, legs []legFaults) error {
	field := "depths." + depth
	for j, f := range facts.faults {
		p := facts.props[slices.IndexFunc(facts.props, func(p property) bool { return p.name == f.violates })]
		kind := "quint"
		if p.goTest {
			kind = "go"
		}
		if p.routing().ChecksAt(depth) && !slices.ContainsFunc(legs, func(l legFaults) bool { return l.kind == "" || l.kind == kind }) {
			return v.error(field+".legs", fmt.Sprintf("no leg runs %s, so no leg checks faults[%d] (%s)", faultsLegKinds[kind].faults, j, f.name))
		}
	}
	quint := slices.IndexFunc(legs, func(l legFaults) bool { return l.kind != "go" })
	if quint < 0 {
		return nil // The depth checks no Quint fault, and its one faults leg runs the Go faults.
	}
	leg := fmt.Sprintf("%s.legs[%d].faults", field, legs[quint].index)
	if d.has("faults") {
		return v.error(field+".faults", "a depth with a faults leg ("+leg+") runs each fault as a patch, so it takes no fault module")
	}
	if !d.has("exhaustive") {
		return v.error(field+".exhaustive", "required by: "+leg+", which searches each Quint fault with TLC")
	}
	for j, f := range facts.faults {
		p := facts.props[slices.IndexFunc(facts.props, func(p property) bool { return p.name == f.violates })]
		if !p.goTest && p.routing().ChecksAt(depth) && f.stage != "exhaustive" {
			return v.error(fmt.Sprintf("faults[%d].stage", j), leg+" searches each Quint fault of "+field+" with TLC, so the fault must name exhaustive")
		}
	}
	return nil
}

// routedFaults refuses, at a depth without a faults leg, a fault that names exhaustive on a hold
// that holds routes to simulate: the fault would be checked against its property's exhaustive
// result, which the depth no longer gives, and only a faults leg searches a fault without one.
func (v validator) routedFaults(d object, facts modelFacts, depth string, faultsLeg bool) error {
	if faultsLeg || !d.has("holds") {
		return nil
	}
	for j, f := range facts.faults {
		i := slices.IndexFunc(facts.props, func(p property) bool { return p.name == f.violates })
		p := facts.props[i]
		if f.stage == "exhaustive" && p.stage == "" && p.at(d).Stage == "simulate" && p.routing().ChecksAt(depth) {
			return v.error("depths."+depth+".holds", fmt.Sprintf(`routes properties[%d] (%s) to simulate, so the depth gives no exhaustive result of it to check faults[%d] (%s) against, which names exhaustive; only a leg with faults: true or "quint" searches a fault without its property's result`,
				i, p.name, j, f.name))
		}
	}
	return nil
}

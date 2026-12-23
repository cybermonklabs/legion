package manifest

import (
	"fmt"
	"slices"
	"strings"
)

// QuintStages are a Quint model's stages, in the order a run reports them.
var QuintStages = []string{"typecheck", "test", "inductive", "simulate", "exhaustive", "go-tests"}

// quintStagesAt returns the stages a Quint model runs at a depth: typecheck always, test where it
// has Quint tests, its own or an input the depth reads (InputAt), inductive and each search stage
// where the depth has its bounds and a property it checks there, or, for a search stage, an
// inductive hold's fault it searches, and go-tests where a property it checks names a Go test.
func quintStagesAt(m object, facts modelFacts, name string, d object) []string {
	stages := []string{"typecheck"}
	inputs, _ := m.get("inputs").([]any)
	if len(texts(facts.config, "tests")) != 0 || slices.ContainsFunc(inputs, func(in any) bool {
		return in.(object).text("use") == "quint-test" && InputAt(in.(object).text("depth"), name)
	}) {
		stages = append(stages, "test")
	}
	for _, stage := range []string{"inductive", "simulate", "exhaustive"} {
		if d.has(stage) && (slices.ContainsFunc(facts.props, func(p property) bool { return p.routing().ChecksAt(name) && p.routing().ChecksStage(stage) }) ||
			len(facts.inductiveFaults(name, stage)) != 0) {
			stages = append(stages, stage)
		}
	}
	if slices.ContainsFunc(facts.props, func(p property) bool { return p.goTest && p.routing().ChecksAt(name) }) {
		stages = append(stages, "go-tests")
	}
	return stages
}

// legs validates that every depth check has one owner. A deep property partition can repeat
// search stages, but the stages that decide a property or check its faults must stay together.
func (v validator) legs(m object, facts modelFacts) error {
	depths := m.obj("depths")
	for _, name := range []string{"ci", "deep"} {
		d := depths.obj(name)
		if !d.has("legs") {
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
		if name == "ci" {
			items, err = v.joinCIInductiveParts(facts, d, items, field)
			if err != nil {
				return err
			}
		}
		runs := quintStagesAt(m, facts, name, d)
		scoped := name == "deep" && slices.ContainsFunc(items, func(item any) bool {
			leg, _ := item.(object)
			return leg.has("properties")
		})
		var legStages []set
		var propertyLegs map[string]int
		if scoped {
			legStages = make([]set, 0, len(items))
			propertyLegs = make(map[string]int, len(facts.props))
		}
		names := make(set)
		in := map[string]int{}
		typechecked := false
		for i, item := range items {
			legField := fmt.Sprintf("%s[%d]", field, i)
			required := "name stages"
			if scoped {
				required += " properties"
			}
			leg, err := v.fields(item, legField, required, "")
			if err != nil {
				return err
			}
			if err := v.unique(leg.get("name"), names, legField+".name", modelIDPattern); err != nil {
				return err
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
				if !slices.Contains(runs, stage) {
					return v.error(stageField, "depths."+name+" runs no "+stage+" for this model")
				}
				if stage == "typecheck" {
					typechecked = true
					continue
				}
				if other, ok := in[stage]; ok {
					if scoped && (stage == "simulate" || stage == "exhaustive") {
						continue
					}
					return v.error(stageField, fmt.Sprintf("%s also runs in %s[%d]; each stage but typecheck runs in one leg", stage, field, other))
				}
				in[stage] = i
			}
			if scoped {
				legStages = append(legStages, seen)
				properties, err := v.array(leg, "properties", legField+".properties")
				if err != nil {
					return err
				}
				if len(properties) == 0 {
					return v.error(legField+".properties", "expected a non-empty array")
				}
				for _, value := range properties {
					prop, ok := value.(string)
					if !ok || !slices.ContainsFunc(facts.props, func(p property) bool { return p.name == prop && p.routing().ChecksAt(name) }) {
						return v.error(legField+".properties", fmt.Sprintf("%v is not checked at %s", value, name))
					}
					if _, assigned := propertyLegs[prop]; assigned {
						return v.error(legField+".properties", prop+" is already assigned to a leg")
					}
					propertyLegs[prop] = i
				}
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
				if p.routing().ChecksAt(name) && slices.Contains(p.routing().DecidingStages(), stage) {
					decides = fmt.Sprintf("properties[%d] (%s)", i, p.name)
					break
				}
			}
			return v.error(field, fmt.Sprintf("no leg runs %s, which depths.%s runs, so no leg decides %s", stage, name, decides))
		}
		for i, p := range facts.props {
			if !p.routing().ChecksAt(name) {
				continue
			}
			deciding := slices.DeleteFunc(slices.Clone(runs), func(stage string) bool { return !slices.Contains(p.routing().DecidingStages(), stage) })
			if scoped {
				leg, ok := propertyLegs[p.name]
				if !ok {
					return v.error(field, "no leg lists "+p.name)
				}
				for _, stage := range deciding {
					if !legStages[leg][stage] {
						return v.error(fmt.Sprintf("%s[%d].stages", field, leg), stage+" decides "+p.name+" and must run in its leg")
					}
				}
				continue
			}
			for _, stage := range deciding[min(1, len(deciding)):] {
				if in[stage] != in[deciding[0]] {
					return v.error(field, fmt.Sprintf("%s[%d] runs %s and %s[%d] runs %s, which together decide properties[%d] (%s); put the stages that decide a property in one leg",
						field, in[deciding[0]], deciding[0], field, in[stage], stage, i, p.name))
				}
			}
		}
		for j, f := range facts.faults {
			i := slices.IndexFunc(facts.props, func(p property) bool { return p.name == f.violates })
			if len(f.tests) == 0 || !facts.props[i].routing().ChecksAt(name) {
				continue
			}
			p := facts.props[i]
			if scoped {
				leg := propertyLegs[p.name]
				if !legStages[leg]["test"] {
					return v.error(fmt.Sprintf("%s[%d].stages", field, leg), "test must run in the leg that decides "+p.name+" to check fault "+f.name)
				}
				continue
			}
			deciding := slices.DeleteFunc(slices.Clone(runs), func(stage string) bool { return !slices.Contains(p.routing().DecidingStages(), stage) })
			if len(deciding) != 0 && in["test"] != in[deciding[0]] {
				return v.error(field, fmt.Sprintf("faults[%d] (%s) runs in test, which %s[%d] runs, but %s[%d] runs %s, which decides its property %s; put test in the leg that decides the property",
					j, f.name, field, in["test"], field, in[deciding[0]], deciding[0], p.name))
			}
		}
		for _, stage := range []string{"simulate", "exhaustive"} {
			for _, j := range facts.inductiveFaults(name, stage) {
				if scoped {
					f := facts.faults[j]
					leg := propertyLegs[f.violates]
					if !legStages[leg][stage] {
						return v.error(fmt.Sprintf("%s[%d].stages", field, leg), stage+" must run in the leg that decides "+f.violates+" to search fault "+f.name)
					}
					continue
				}
				if leg, ok := in[stage]; ok && leg != in["inductive"] {
					f := facts.faults[j]
					return v.error(field, fmt.Sprintf("faults[%d] (%s) is searched in %s, which %s[%d] runs, but %s[%d] runs inductive, which decides its property %s; put the stages that search it in the leg that runs inductive",
						j, f.name, stage, field, leg, field, in["inductive"], f.violates))
				}
			}
		}
	}
	return nil
}

// joinCIInductiveParts validates the split proof before the ordinary CI part
// census. Only the census sees one inductive leg; execution still sees each
// original leg and never reports a part as a proof of a whole property.
func (v validator) joinCIInductiveParts(facts modelFacts, depth object, items []any, field string) ([]any, error) {
	split := slices.ContainsFunc(items, func(item any) bool {
		leg, _ := item.(object)
		return leg.text("part") == "inductive" && leg.has("members")
	})
	if !split {
		return items, nil
	}
	bounds := depth.obj("inductive")
	entry := (Inductive{Main: bounds.text("main"), Module: bounds.text("module")}).Entry(Quint{
		Main: facts.config.text("main"), Module: facts.config.text("module"),
	})
	defs, err := v.quintModule(entry, "depths.ci.inductive", facts.dir, true)
	if err != nil {
		return nil, err
	}
	if defs["proofAssume"] != "action" {
		return nil, v.error(field, "split induction needs the model's proofAssume action")
	}
	steps, holds := make(set), make(set)
	for name, kind := range defs {
		if kind == "action" && strings.HasPrefix(name, "proof") && name != "proofAssume" {
			steps[name] = true
		}
	}
	for _, p := range facts.props {
		if p.stage == "inductive" && p.routing().ChecksAt("ci") {
			holds[p.name] = true
		}
	}
	if len(steps) == 0 || len(holds) == 0 {
		return nil, v.error(field, "split induction needs preservation actions and inductive holds")
	}
	names, seenSteps, seenHolds := make(set), make(set), make(set)
	joined := make([]any, 0, len(items))
	initials, proofs := 0, 0
	for i, item := range items {
		leg, _ := item.(object)
		where := fmt.Sprintf("%s[%d]", field, i)
		if err := v.unique(leg.get("name"), names, where+".name", modelIDPattern); err != nil {
			return nil, err
		}
		if leg.text("part") != "inductive" {
			joined = append(joined, item)
			continue
		}
		if _, err := v.fields(item, where, "name part members", ""); err != nil {
			return nil, err
		}
		members, err := v.array(leg, "members", where+".members")
		if err != nil {
			return nil, err
		}
		if len(members) == 0 {
			return nil, v.error(where+".members", "expected init, preserve, or implies")
		}
		switch members[0] {
		case "init":
			initials++
			if len(members) != 1 || initials > 1 {
				return nil, v.error(where+".members", "init must occur exactly once and name no member")
			}
		case "preserve":
			if len(members) != 2 {
				return nil, v.error(where+".members", "preserve needs exactly one proof action")
			}
			name, _ := members[1].(string)
			if !steps[name] || seenSteps[name] {
				return nil, v.error(where+".members", "unknown or repeated preservation action "+name)
			}
			seenSteps[name] = true
		case "implies":
			if len(members) < 2 {
				return nil, v.error(where+".members", "implies needs at least one hold")
			}
			for _, member := range members[1:] {
				name, _ := member.(string)
				if !holds[name] || seenHolds[name] {
					return nil, v.error(where+".members", "unknown or repeated inductive hold "+name)
				}
				seenHolds[name] = true
			}
		default:
			return nil, v.error(where+".members", "expected init, preserve, or implies")
		}
		if proofs == 0 {
			joined = append(joined, object{
				keys:   []string{"name", "part"},
				values: map[string]any{"name": leg.text("name"), "part": "inductive"},
			})
		}
		proofs++
	}
	if initials != 1 || len(seenSteps) != len(steps) || len(seenHolds) != len(holds) {
		return nil, v.error(field, "split induction does not cover init, every preservation action and every inductive hold")
	}
	return joined, nil
}

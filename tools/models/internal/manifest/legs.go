package manifest

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

var QuintStages = []string{"typecheck", "test", "inductive", "simulate", "exhaustive", "go-tests"}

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

func (v validator) legs(m object, facts modelFacts) error {
	depths := m.obj("depths")
	for _, name := range []string{"ci", "deep"} {
		d := depths.obj(name)
		if !d.has("legs") {
			continue
		}
		field := "depths." + name + ".legs"
		items, err := v.array(d, "legs", field)
		if err != nil {
			return err
		}
		if len(items) < 2 {
			return v.error(field, "expected two or more legs; a depth without legs runs in one")
		}
		if facts.kind == "lean" {
			if err := v.leanLegs(m, facts, name, d, items, field); err != nil {
				return err
			}
			continue
		}
		if name == "ci" && slices.ContainsFunc(items, func(item any) bool {
			leg, _ := item.(object)
			return leg.has("part")
		}) {
			if err := v.ciParts(facts, d, items, field); err != nil {
				return err
			}
			continue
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

func shardedSamples(simulate object) json.Number {
	return cmp.Or(number(simulate, "sharded_samples"), number(simulate, "samples"))
}

// SampleShard splits the sample count and separates Quint's starting RNG counters by the
// reviewed Slice F stride. Quint's random choices advance the counter within each shard.
func SampleShard(base, total, index, count uint64) (seed, samples uint64, ok bool) {
	const stride uint64 = 1 << 40
	if count == 0 || count > total || index >= count || index > (^uint64(0)-base)/stride {
		return 0, 0, false
	}
	samples = total / count
	if index < total%count {
		samples++
	}
	return base + index*stride, samples, true
}

func (v validator) ciParts(facts modelFacts, d object, items []any, field string) error {
	if !d.has("simulate") || d.has("exhaustive") || d.has("faults") ||
		d.has("inductive") && d.obj("inductive").get("faults") != false {
		return v.error(field, "parts require simulation without exhaustive, a fault module, or inductive fault checks")
	}
	want := map[Part]set{PartScripted: {}, PartInductive: {}, PartWitness: {}, PartFaults: {}}
	needed := map[Part]bool{PartScripted: true}
	for _, p := range facts.props {
		if !p.routing().ChecksAt("ci") {
			continue
		}
		switch {
		case p.goTest || p.temporal:
			return v.error(field, "parts do not support Go or temporal properties")
		case p.stage == "inductive":
			needed[PartInductive] = true
			want[PartInductive][p.name] = true
		case p.kind == "hold":
			needed[PartHold] = true
		case p.kind == "witness":
			needed[PartWitness] = true
			want[PartWitness][p.name] = true
		default:
			return v.error(field, "parts do not support property "+p.name)
		}
	}
	for _, f := range facts.faults {
		i := slices.IndexFunc(facts.props, func(p property) bool { return p.name == f.violates && p.routing().ChecksAt("ci") })
		if i < 0 {
			continue
		}
		if len(f.tests) != 0 {
			want[PartScripted][f.name] = true
			continue
		}
		if facts.props[i].stage != "inductive" {
			return v.error(field, "parts search only faults of inductive holds: "+f.name)
		}
		needed[PartFaults] = true
		want[PartFaults][f.name] = true
	}
	assigned := map[Part]set{PartScripted: {}, PartInductive: {}, PartWitness: {}, PartFaults: {}}
	names, count := make(set), make(map[Part]int)
	isScriptedWhole := false
	needed[PartHold] = needed[PartHold] && !needed[PartWitness]
	proofs := make(map[Obligation]int)
	steps := make(set)
	for i, item := range items {
		where := fmt.Sprintf("%s[%d]", field, i)
		leg, err := v.fields(item, where, "name part", "members obligation step")
		if err != nil {
			return err
		}
		if err := v.unique(leg.get("name"), names, where+".name", modelIDPattern); err != nil {
			return err
		}
		part := Part(leg.text("part"))
		if !needed[part] {
			return v.error(where+".part", "no CI checks for part "+string(part))
		}
		count[part]++
		if part == PartInductive {
			obligation := Obligation(leg.text("obligation"))
			proofs[obligation]++
			if leg.has("step") != (obligation == ObligationPreserve) {
				return v.error(where+".step", "only a preservation obligation requires a step name")
			}
			switch obligation {
			case "", ObligationInit, ObligationFalseInit:
				if leg.has("members") || proofs[obligation] > 1 {
					return v.error(where, "the full proof, initiation and false-init control each run once without members")
				}
				continue
			case ObligationPreserve:
				if leg.has("members") {
					return v.error(where, "a preservation obligation checks the invariant, not individual holds")
				}
				if err := v.unique(leg.get("step"), steps, where+".step", identPattern); err != nil {
					return err
				}
				continue
			case ObligationImplies:
			default:
				return v.error(where+".obligation", "expected init, false-init, preserve or implies")
			}
		} else if leg.has("obligation") || leg.has("step") {
			return v.error(where, "only an inductive part can name a proof obligation")
		}
		if part == PartScripted {
			isScriptedWhole = isScriptedWhole || !leg.has("members")
			if isScriptedWhole && count[part] > 1 {
				return v.error(where+".part", "scripted parts divide the faults: each must name its members")
			}
		}
		if !leg.has("members") && part != PartInductive && part != PartFaults {
			continue
		}
		if want[part] == nil {
			return v.error(where+".members", "a hold part names no members")
		}
		members, err := v.array(leg, "members", where+".members")
		if err != nil {
			return err
		}
		if len(members) == 0 {
			return v.error(where+".members", "expected a non-empty array")
		}
		for _, value := range members {
			name, ok := value.(string)
			if !ok || !want[part][name] {
				return v.error(where+".members", fmt.Sprintf("%v is not a CI %s check", value, part))
			}
			if assigned[part][name] {
				return v.error(where+".members", name+" is already assigned")
			}
			assigned[part][name] = true
		}
	}
	if proofs[""] > 0 && count[PartInductive] != 1 {
		return v.error(field, "cannot combine full and separate inductive obligations")
	}
	if count[PartInductive] > 0 && proofs[""] == 0 &&
		(proofs[ObligationInit] != 1 || proofs[ObligationFalseInit] != 1 || proofs[ObligationPreserve] == 0) {
		return v.error(field, "inductive obligations require one initiation, one false-init control and at least one preservation part")
	}
	for _, p := range facts.props {
		if proofs[""] == 0 && want[PartInductive][p.name] && !assigned[PartInductive][p.name] {
			return v.error(field, "no inductive part proves "+p.name)
		}
		if want[PartWitness][p.name] && !assigned[PartWitness][p.name] {
			return v.error(field, "no witness part requires "+p.name)
		}
	}
	for _, f := range facts.faults {
		if want[PartFaults][f.name] && !assigned[PartFaults][f.name] {
			return v.error(field, "no fault part checks "+f.name)
		}
		if !isScriptedWhole && want[PartScripted][f.name] && !assigned[PartScripted][f.name] {
			return v.error(field, "no scripted part checks "+f.name)
		}
	}
	sim := d.obj("simulate")
	base, seedErr := ParseSeed(sim.text("seed"))
	samples, sampleErr := strconv.ParseUint(shardedSamples(sim).String(), 10, 64)
	for _, part := range []Part{PartScripted, PartInductive, PartHold, PartWitness, PartFaults} {
		n := count[part]
		if n == 0 && needed[part] {
			return v.error(field, "no part runs "+string(part))
		}
		if n == 0 || !part.sharded() {
			continue
		}
		if sampleErr != nil || uint64(n) > samples {
			return v.error(field, "more sample shards than samples")
		}
		if _, _, ok := SampleShard(base, samples, uint64(n-1), uint64(n)); seedErr != nil || !ok {
			return v.error(field, "sample shard seed would overflow uint64")
		}
	}
	return nil
}

var LeanStages = []string{"build", "axioms", "go-tests", "fuzz"}

func leanStagesAt(m object, facts modelFacts, name string, d object) []string {
	var stages []string
	if slices.ContainsFunc(facts.props, func(p property) bool { return !p.goTest && p.routing().ChecksAt(name) }) {
		stages = append(stages, "build", "axioms")
	}
	if slices.ContainsFunc(facts.props, func(p property) bool { return p.goTest && p.routing().ChecksAt(name) }) {
		stages = append(stages, "go-tests")
		if d.text("fuzz") != "" && facts.fuzz > 0 {
			stages = append(stages, "fuzz")
		}
	}
	return stages
}

func (v validator) leanLegs(m object, facts modelFacts, name string, d object, items []any, field string) error {
	runs := leanStagesAt(m, facts, name, d)
	tests := map[string]object{}
	goTests, _ := m.get("go_tests").([]any)
	for _, item := range goTests {
		test := item.(object)
		tests[test.text("name")] = test
	}
	checked := map[string]bool{}
	for i, p := range facts.props {
		raw := m.get("properties").([]any)[i].(object)
		if p.goTest && p.routing().ChecksAt(name) {
			checked[raw.text("go_test")] = true
		}
	}
	names := make(set)
	stageLeg := map[string]int{}
	testLeg := map[string]int{}
	for i, item := range items {
		legField := fmt.Sprintf("%s[%d]", field, i)
		leg, err := v.fields(item, legField, "name stages", "go_tests")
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
			if !ok || !slices.Contains(LeanStages, stage) {
				return v.error(stageField, "expected a Lean stage: "+strings.Join(LeanStages, ", "))
			}
			if seen[stage] {
				return v.error(stageField, "the leg names "+stage+" twice")
			}
			seen[stage] = true
			if !slices.Contains(runs, stage) {
				return v.error(stageField, "depths."+name+" runs no "+stage+" for this model")
			}
			if stage == "build" || stage == "axioms" {
				if other, ok := stageLeg[stage]; ok {
					return v.error(stageField, fmt.Sprintf("%s also runs in %s[%d]; the Lean build and its axioms run in one leg", stage, field, other))
				}
				stageLeg[stage] = i
			}
		}
		if seen["build"] != seen["axioms"] {
			return v.error(legField+".stages", "build and axioms run in one leg: the axioms read the build")
		}
		named, err := v.optionalArray(leg, "go_tests", legField+".go_tests")
		if err != nil {
			return err
		}
		runsGo := seen["go-tests"] || seen["fuzz"]
		if runsGo && len(named) == 0 {
			return v.error(legField+".go_tests", "a leg that runs go-tests or fuzz names the go_tests it runs")
		}
		if !runsGo && len(named) != 0 {
			return v.error(legField+".go_tests", "a leg that names go_tests runs go-tests or fuzz")
		}
		for j, value := range named {
			testField := fmt.Sprintf("%s.go_tests[%d]", legField, j)
			test, ok := value.(string)
			if !ok || !checked[test] {
				return v.error(testField, "expected one of this model's go_tests that a property checks at "+name)
			}
			if other, ok := testLeg[test]; ok {
				return v.error(testField, fmt.Sprintf("%s also runs in %s[%d]; each Go test runs in one leg", test, field, other))
			}
			testLeg[test] = i
			fuzzes := tests[test].has("fuzz") && slices.Contains(runs, "fuzz")
			if fuzzes && !seen["fuzz"] {
				return v.error(testField, fmt.Sprintf("%s has the fuzz target %s, which depths.%s runs, so its leg runs fuzz", test, tests[test].text("fuzz"), name))
			}
			if seen["go-tests"] != true {
				return v.error(testField, fmt.Sprintf("%s is a Go test, so its leg runs go-tests", test))
			}
		}
		if seen["fuzz"] && !slices.ContainsFunc(named, func(value any) bool { t, _ := value.(string); return tests[t].has("fuzz") }) {
			return v.error(legField+".stages", "the leg runs fuzz but none of its go_tests has a fuzz target")
		}
	}
	if slices.Contains(runs, "build") {
		if _, ok := stageLeg["build"]; !ok {
			return v.error(field, "no leg runs build and axioms, which depths."+name+" runs for this model's theorems")
		}
	}
	for _, test := range slices.Sorted(maps.Keys(checked)) {
		if _, ok := testLeg[test]; !ok {
			return v.error(field, fmt.Sprintf("no leg names the Go test %s, which a property checks at %s", test, name))
		}
	}
	return nil
}

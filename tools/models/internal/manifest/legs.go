package manifest

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

var QuintStages = []string{"typecheck", "test", "simulate", "exhaustive", "go-tests"}

func quintStagesAt(m object, facts modelFacts, name string, d object) []string {
	stages := []string{"typecheck"}
	inputs, _ := m.get("inputs").([]any)
	if len(texts(facts.config, "tests")) != 0 || slices.ContainsFunc(inputs, func(in any) bool {
		return in.(object).text("use") == "quint-test" && InputAt(in.(object).text("depth"), name)
	}) {
		stages = append(stages, "test")
	}
	for _, stage := range searchStages {
		if d.has(stage) && slices.ContainsFunc(facts.props, func(p property) bool { return p.routing().ChecksAt(name) && p.routing().ChecksStage(stage) }) {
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
		runs := quintStagesAt(m, facts, name, d)
		names := make(set)
		in := map[string]int{}
		typechecked := false
		for i, item := range items {
			legField := fmt.Sprintf("%s[%d]", field, i)
			leg, err := v.fields(item, legField, "name stages", "")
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
					return v.error(stageField, fmt.Sprintf("%s also runs in %s[%d]; each stage but typecheck runs in one leg", stage, field, other))
				}
				in[stage] = i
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
			for _, stage := range deciding[min(1, len(deciding)):] {
				if in[stage] != in[deciding[0]] {
					return v.error(field, fmt.Sprintf("%s[%d] runs %s and %s[%d] runs %s, which together decide properties[%d] (%s); put the stages that decide a property in one leg",
						field, in[deciding[0]], deciding[0], field, in[stage], stage, i, p.name))
				}
			}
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

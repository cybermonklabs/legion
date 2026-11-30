package manifest

import (
	"encoding/json"
	"strconv"
)

const ToolRows = ".github/ci-tools.yaml"

type Model struct {
	ID, Kind, Dir string
	Code          []string
	Quint         Quint
	Lean          Lean
	Properties    []Property
	GoTests       []GoTest
	Faults        []Fault
	Inputs        []Input
	Depths        map[string]Depth
}

type Quint struct {
	Main, Module string
	Tests        []string
}

type Lean struct{ Exe, Proofs, AxiomsScript, ExeEnv string }
type Property struct {
	Name, Kind, Theorem, GoTest string
	Temporal                    bool
}
type GoTest struct {
	Name, Module, Package, Run, Fuzz string
	Tags                             []string
}
type Fault struct{ Name, Patch, Violates string }
type Input struct{ Path, Depth, Use string }

type Depth struct {
	Simulate, Exhaustive *Search
	Seeds                []string // Go test seeds in decimal.
	Cases                json.Number
	Fuzz                 string
}

type Search struct {
	Main, Module, Seed string
	Samples            json.Number
}

// Models returns the validated settings used by the runner, in manifest order.
func (m Manifest) Models() []Model {
	return objects(m.models, func(o object) Model {
		q, l := o.obj("quint"), o.obj("lean")
		return Model{
			ID: o.text("id"), Kind: o.text("kind"), Dir: o.text("dir"), Code: texts(o, "code"),
			Quint: Quint{q.text("main"), q.text("module"), texts(q, "tests")},
			Lean:  Lean{l.text("exe"), l.text("proofs"), l.text("axioms_script"), l.text("exe_env")},
			Properties: array(o, "properties", func(p object) Property {
				return Property{p.text("name"), p.text("kind"), p.text("theorem"), p.text("go_test"), p.get("temporal") == true}
			}),
			GoTests: array(o, "go_tests", func(t object) GoTest {
				return GoTest{t.text("name"), t.text("module"), t.text("package"), t.text("run"), t.text("fuzz"), texts(t, "tags")}
			}),
			Inputs: array(o, "inputs", func(t object) Input { return Input{t.text("path"), t.text("depth"), t.text("use")} }),
			Faults: array(o, "faults", func(f object) Fault { return Fault{f.text("name"), f.text("patch"), f.text("violates")} }),
			Depths: map[string]Depth{"ci": runnerDepth(o.obj("depths").obj("ci")), "deep": runnerDepth(o.obj("depths").obj("deep"))},
		}
	})
}

func runnerDepth(o object) Depth {
	search := func(stage string) *Search {
		if !o.has(stage) {
			return nil
		}
		s := o.obj(stage)
		return &Search{Main: s.text("main"), Module: s.text("module"), Seed: s.text("seed"), Samples: number(s, "samples")}
	}
	seeds := texts(o, "seeds")
	for i, seed := range seeds {
		n, _ := ParseSeed(seed) // Load already checked the syntax and range.
		seeds[i] = strconv.FormatUint(n, 10)
	}
	return Depth{Simulate: search("simulate"), Exhaustive: search("exhaustive"), Seeds: seeds, Cases: number(o, "cases"), Fuzz: o.text("fuzz")}
}

func objects[T any](values []any, convert func(object) T) []T {
	result := make([]T, 0, len(values))
	for _, value := range values {
		result = append(result, convert(value.(object)))
	}
	return result
}

func array[T any](o object, key string, convert func(object) T) []T {
	values, _ := o.get(key).([]any)
	return objects(values, convert)
}

func texts(o object, key string) []string {
	values, _ := o.get(key).([]any)
	result := make([]string, 0, len(values))
	for _, value := range values {
		result = append(result, value.(string))
	}
	return result
}

func number(o object, key string) json.Number {
	value, _ := o.get(key).(json.Number)
	return value
}

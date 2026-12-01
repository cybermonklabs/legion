package manifest

import (
	"encoding/json"
	"path/filepath"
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
	root          string // The repository root with its symlinks resolved, for LinkTargets.
}

// LinkTargets returns the repository path each of paths resolves to through symlinks, where that
// differs from the path. Validation and the scratch copy follow such a link, so its target is as much
// the model's as the link. A model not read from a manifest has none.
func (m Model) LinkTargets(paths []string) []string {
	if m.root == "" {
		return nil
	}
	var targets []string
	for _, p := range paths {
		resolved, err := resolve(filepath.Join(m.root, p), 0)
		if err != nil {
			continue
		}
		if rel, err := filepath.Rel(m.root, resolved); err == nil && filepath.IsLocal(rel) && rel != filepath.Clean(p) {
			targets = append(targets, rel)
		}
	}
	return targets
}

type Quint struct {
	Main, Module, TestBackend string
	Tests                     []string
}

type Lean struct{ Exe, Proofs, AxiomsScript, ExeEnv string }
type Property struct {
	// Timeout, on a check that runs alone, replaces its kind's TLC bound for that run.
	Name, Kind, Theorem, GoTest, Stage, Timeout string
	Temporal                                    bool
	Depths                                      []string
}
type GoTest struct {
	Name, Module, Package, Run, Fuzz string
	Tags                             []string
	Postgres                         bool
}

// Timeout, when set, replaces the fault kind's TLC bound for this fault's run.
type Fault struct{ Name, Patch, Violates, Stage, Timeout string }
type Input struct {
	Path, Depth, Use, Family, Timeout string
	Generate                          []string
	GeneratorFiles                    []string // Repository files named in generate.
	Shards                            int
}

type Depth struct {
	Simulate, Exhaustive *Search
	Seeds                []string // Go test seeds in decimal.
	Cases                json.Number
	Fuzz, Limit          string
}

type Search struct {
	Main, Module, TraceModule, TemporalModule, Seed, Heap string
	Samples, Steps, Workers                               json.Number
	// Timeouts bounds each exhaustive check: the transpile it runs, if any, and its TLC run.
	Timeouts map[string]string
}

// Models returns the validated settings used by the runner, in manifest order.
func (m Manifest) Models() []Model {
	root, err := filepath.EvalSymlinks(m.root)
	if err != nil {
		root = "" // LinkTargets then finds none.
	}
	return objects(m.models, func(o object) Model {
		q, l, depths := o.obj("quint"), o.obj("lean"), o.obj("depths")
		profiles := map[string]Depth{"ci": runnerDepth(depths.obj("ci")), "deep": runnerDepth(depths.obj("deep"))}
		if depths.has("sim") {
			profiles["sim"] = runnerDepth(depths.obj("sim"))
		}
		return Model{
			ID: o.text("id"), Kind: o.text("kind"), Dir: o.text("dir"), Code: texts(o, "code"),
			Quint: Quint{Main: q.text("main"), Module: q.text("module"), Tests: texts(q, "tests"), TestBackend: q.text("test_backend")},
			Lean:  Lean{l.text("exe"), l.text("proofs"), l.text("axioms_script"), l.text("exe_env")},
			Properties: array(o, "properties", func(p object) Property {
				return Property{Name: p.text("name"), Kind: p.text("kind"), Theorem: p.text("theorem"), GoTest: p.text("go_test"),
					Temporal: p.get("temporal") == true, Stage: p.text("stage"), Timeout: p.text("timeout"), Depths: texts(p, "depths")}
			}),
			GoTests: array(o, "go_tests", func(t object) GoTest {
				return GoTest{t.text("name"), t.text("module"), t.text("package"), t.text("run"), t.text("fuzz"), texts(t, "tags"), t.get("postgres") == true}
			}),
			Inputs: array(o, "inputs", func(t object) Input {
				shards, _ := strconv.Atoi(number(t, "shards").String())
				in := Input{Path: t.text("path"), Depth: t.text("depth"), Use: t.text("use"), Family: t.text("family"),
					Timeout: t.text("timeout"), Generate: texts(t, "generate"), Shards: shards}
				for i, arg := range in.Generate {
					if RelativePath(arg) && (i != 0 || !GeneratorIsTool(m.root, arg)) && RegularFile(filepath.Join(m.root, arg)) {
						in.GeneratorFiles = append(in.GeneratorFiles, filepath.Clean(arg))
					}
				}
				return in
			}),
			Faults: array(o, "faults", func(t object) Fault {
				return Fault{Name: t.text("name"), Patch: t.text("patch"), Violates: t.text("violates"), Stage: t.text("stage"), Timeout: t.text("timeout")}
			}),
			Depths: profiles, root: root,
		}
	})
}

func runnerDepth(o object) Depth {
	search := func(stage string) *Search {
		if !o.has(stage) {
			return nil
		}
		s := o.obj(stage)
		bounds := &Search{Main: s.text("main"), Module: s.text("module"), TraceModule: s.text("trace_module"), TemporalModule: s.text("temporal_module"),
			Seed: s.text("seed"), Heap: s.text("heap"), Samples: number(s, "samples"), Steps: number(s, "steps"), Workers: number(s, "workers")}
		if stage == "exhaustive" {
			bounds.Timeouts = make(map[string]string, len(tlcKinds))
			for _, kind := range tlcKinds {
				bounds.Timeouts[kind] = tlcTimeout(s, kind)
			}
		}
		return bounds
	}
	seeds := texts(o, "seeds")
	for i, seed := range seeds {
		n, _ := ParseSeed(seed) // Load already checked the syntax and range.
		seeds[i] = strconv.FormatUint(n, 10)
	}
	return Depth{Simulate: search("simulate"), Exhaustive: search("exhaustive"), Seeds: seeds, Cases: number(o, "cases"), Fuzz: o.text("fuzz"), Limit: o.text("limit")}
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

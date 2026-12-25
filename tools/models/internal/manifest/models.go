package manifest

import (
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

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
	root          string
}

func (m Model) LinkTargets(paths []string) []string {
	if m.root == "" {
		return nil
	}
	var targets []string
	for _, p := range paths {
		targets = append(targets, m.linkTargets(p)...)
	}
	return targets
}

func (m Model) NestedLinkTargets() []string {
	if m.root == "" {
		return nil
	}
	root, err := os.OpenRoot(m.root)
	if err != nil {
		return nil
	}
	defer root.Close()
	paths := append([]string{m.Dir}, m.Code...)
	for _, in := range m.Inputs {
		if in.Family == "" {
			paths = append(paths, in.Path)
		}
		paths = append(paths, in.GeneratorFiles...)
	}
	for _, f := range m.Faults {
		paths = append(paths, f.Patch)
	}
	var targets []string
	var walk func(dir string, info fs.FileInfo, parents []fs.FileInfo)
	walk = func(dir string, info fs.FileInfo, parents []fs.FileInfo) {
		if slices.ContainsFunc(parents, func(parent fs.FileInfo) bool { return os.SameFile(parent, info) }) {
			return
		}
		parents = append(parents, info)
		entries, err := fs.ReadDir(root.FS(), dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			if SkippedInCopy(entry.Name()) {
				continue
			}
			p := path.Join(dir, entry.Name())
			if entry.Type()&fs.ModeSymlink != 0 {
				targets = append(targets, m.linkTargets(p)...)
			}
			if child, err := root.Stat(p); err == nil && child.IsDir() {
				walk(p, child, parents)
			}
		}
	}
	for _, p := range paths {
		if info, err := root.Stat(p); err == nil && info.IsDir() {
			walk(filepath.Clean(p), info, nil)
		}
	}
	return targets
}

func (m Model) linkTargets(p string) []string {
	var targets []string
	keep := func(full string) {
		rel, err := filepath.Rel(m.root, full)
		if err == nil && filepath.IsLocal(rel) && rel != filepath.Clean(p) && !slices.Contains(targets, rel) {
			targets = append(targets, rel)
		}
	}
	resolved, err := resolve(filepath.Join(m.root, p), keep)
	if err != nil {
		return nil
	}
	keep(resolved)
	return targets
}

func SkippedInCopy(name string) bool {
	return name == ".git" || name == ".jj" || name == "__pycache__" || name == ".lake"
}

// LeanSourceFile says whether a file of a Lean model's package directory is one of the model's
// sources: the files a run reads as the model's sources, and so the only files of that directory a
// build of it may stage. A file the build stages that this refuses makes the run refuse the
// build's verdict, since the two sets would differ.
func LeanSourceFile(name string) bool {
	return strings.HasSuffix(name, ".lean") || strings.HasPrefix(name, "lakefile.") || name == "lean-toolchain" || name == "lake-manifest.json"
}

type Quint struct {
	Main, Module, TestBackend string
	Tests                     []string
}

type Lean struct {
	Exe, Proofs, AxiomsScript, ExeEnv string
	Cgo                               bool
}
type Property struct {
	Name, Kind, Theorem, GoTest, Stage, Timeout string
	Temporal                                    bool
	Depths                                      []string
}
type GoTest struct {
	Name, Module, Package, Run, Fuzz string
	Tags                             []string
	Postgres                         bool
	Parallel                         int
}

type Fault struct{ Name, Patch, Violates, Stage, Timeout string }
type Input struct {
	Path, Depth, Use, Family, Timeout string
	Generate                          []string
	GeneratorFiles                    []string
	Shards                            int
}

type Depth struct {
	Simulate, Exhaustive *Search
	Faults               *FaultModule
	Seeds                []string
	Cases                json.Number
	Fuzz, Limit          string
	Legs                 []Leg
}

type Leg struct {
	Name    string
	Stages  []string
	GoTests []string
}

func (d Depth) Leg(name string) (Leg, bool) {
	i := slices.IndexFunc(d.Legs, func(l Leg) bool { return l.Name == name })
	if i < 0 {
		return Leg{}, false
	}
	return d.Legs[i], true
}

type Search struct {
	Main, Module, TraceModule, TemporalModule, Seed, Heap string
	Samples, Steps, Workers                               json.Number
	SimulateTimeout                                       time.Duration
	Timeouts                                              map[string]string
}

type FaultModule struct {
	Main, Module   string
	Samples, Steps json.Number
}

func (m Manifest) Models() []Model {
	root, err := filepath.EvalSymlinks(m.root)
	if err != nil {
		root = ""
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
			Lean: Lean{Exe: l.text("exe"), Proofs: l.text("proofs"), AxiomsScript: l.text("axioms_script"),
				ExeEnv: l.text("exe_env"), Cgo: l.get("cgo") == true},
			Properties: array(o, "properties", func(p object) Property {
				return Property{Name: p.text("name"), Kind: p.text("kind"), Theorem: p.text("theorem"), GoTest: p.text("go_test"),
					Temporal: p.get("temporal") == true, Stage: p.text("stage"), Timeout: p.text("timeout"), Depths: texts(p, "depths")}
			}),
			GoTests: array(o, "go_tests", func(t object) GoTest {
				parallel, _ := strconv.Atoi(number(t, "parallel").String())
				return GoTest{Name: t.text("name"), Module: t.text("module"), Package: t.text("package"), Run: t.text("run"), Fuzz: t.text("fuzz"), Tags: texts(t, "tags"), Postgres: t.get("postgres") == true, Parallel: parallel}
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
		if stage == "simulate" {
			bounds.SimulateTimeout = duration(s.get("timeout"))
		}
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
		n, _ := ParseSeed(seed)
		seeds[i] = strconv.FormatUint(n, 10)
	}
	var faults *FaultModule
	if o.has("faults") {
		f := effectiveFaults(o)
		faults = &FaultModule{Main: f.text("main"), Module: f.text("module"), Samples: number(f, "samples"), Steps: number(f, "steps")}
	}
	var legs []Leg
	if o.has("legs") {
		legs = array(o, "legs", func(l object) Leg {
			return Leg{Name: l.text("name"), Stages: texts(l, "stages"), GoTests: texts(l, "go_tests")}
		})
	}
	return Depth{Simulate: search("simulate"), Exhaustive: search("exhaustive"), Faults: faults, Seeds: seeds, Cases: number(o, "cases"), Fuzz: o.text("fuzz"), Limit: o.text("limit"), Legs: legs}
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

package manifest

import (
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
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
	root          string
	rows          map[string][]Row // Each depth's rows (Row), as read from the manifest.
}

// Rows returns the rows of the model's exhaustive stage at depth, in manifest order; a model not
// read from a manifest has none.
func (m Model) Rows(depth string) []Row { return m.rows[depth] }

// LinkTargets returns every repository path the resolution of each of paths passes through, where
// that differs from the path itself. Validation and the scratch copy follow such a link, so each
// link in the chain and its end are as much the model's as the path that names them. A model not
// read from a manifest has none.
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

// NestedLinkTargets returns the repository path each symlink inside the model's directories resolves
// to: its dir, and each directory among its code, inputs, fault patches and generator files. It walks
// them as the scratch copy reads them: through linked directories that stay in the repository, leaving
// out what the copy leaves out, and stopping at a directory link that forms a cycle.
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
			return // The copy refuses this cycle.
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

// linkTargets returns each repository path the resolution of p passes through: every symlink it
// follows, including those in p's parent directories, and the path it ends at. Retargeting a link
// in the middle of a chain changes what the copy reads, so it counts as much as the end does.
// Paths outside the repository, and p itself, are left out.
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

// SkippedInCopy reports a directory entry that the scratch copy leaves out: version control and build
// state, which no check reads.
func SkippedInCopy(name string) bool {
	return name == ".git" || name == ".jj" || name == "__pycache__" || name == ".lake"
}

type Quint struct {
	Main, Module, TestBackend string
	Tests                     []string
}

type Lean struct{ Exe, Proofs, AxiomsScript, ExeEnv string }
type Property struct {
	// Timeout, on a check that runs alone, replaces its kind's TLC bound for that run.
	Name, Kind, Theorem, GoTest, Stage, Timeout string
	// Heap, on a property bound to exhaustive, replaces the stage's JVM heap for its runs: its own
	// TLC or Apalache run, its faults' and every fault's observation of it.
	Heap     string
	Temporal bool
	Depths   []string
	// Quint, on a property bound to exhaustive, is its own Quint call: the zero value keeps the
	// stage's entry, Quint's init and step, and TLC.
	Quint Invocation
	// Induction, on a non-temporal hold that TLC checks, names the proofs whose rows give its
	// unpatched exhaustive row in place of its own TLC search; nil keeps the search.
	Induction *Induction
}

// Induction is a hold's proof by induction (properties[].induction), each part a property of the
// model that Apalache checks: Init, that the invariant holds in the hold's initial states; each of
// Steps, that one step preserves it; and Implies, that it gives the hold.
type Induction struct {
	Init    string
	Steps   []string
	Implies string
}

// Proofs are the parts in the order a hold's row reads them: the init proof, each step proof and
// the implication.
func (in Induction) Proofs() []string {
	return append(append([]string{in.Init}, in.Steps...), in.Implies)
}

// Invocation is a property's own exhaustive check (properties[].quint). Main and Module replace
// the stage's entry where set, Init and Step name the initializer and step action, and Backend is
// "" or "tlc" for TLC and "apalache" for a bounded Apalache check of Steps steps, where an explicit
// zero is a bound of its own.
type Invocation struct {
	Main, Module, Init, Step, Backend string
	Steps                             json.Number
}

// Bounded reports a property checked by Apalache within its own step bound, not by TLC.
func (i Invocation) Bounded() bool { return i.Backend == "apalache" }

// The initializer and step action of a check, as Quint takes them when no flag names one.
const DefaultInit, DefaultStep = "init", "step"

type GoTest struct {
	Name, Module, Package, Run, Fuzz string
	Tags                             []string
	Postgres                         bool
	Parallel                         int
}

// Timeout, when set, replaces the fault kind's TLC bound for this fault's run. Checks is the closed
// set of a fault's additional observations beyond its primary Violates detection.
type Fault struct {
	Name, Patch, Violates, Stage, Timeout string
	Checks                                []Check
}

// Check is one additional observation a fault makes (faults[].checks): the hold property it
// observes, the stage it runs in, and, where the fault is permitted to also violate it, the reason.
// An empty CoViolation means the observation must hold on the patched tree; a non-empty one names
// why this fault may violate it, which the report then records as observed-or-not, not a detection.
type Check struct {
	Property, Stage, CoViolation string
}

// Permitted reports a check the fault is allowed to violate, by the reason it states.
func (c Check) Permitted() bool { return c.CoViolation != "" }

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
	Legs                 []Leg // The depth's stages in CI legs that run side by side, or none.
}

// Leg is one CI leg of a depth: a run of these stages of the model, which reports the checks they
// decide.
type Leg struct {
	Name   string
	Stages []string
}

// Leg returns the leg of the depth named name.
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
	// Timeouts bounds each exhaustive run by kind: one TLC check, or the entry's `transpile`.
	Timeouts map[string]string
	// Timeout, of a simulate stage, bounds each simulation command; empty is
	// DefaultSimulateTimeout.
	Timeout string
}

// FaultModule is a depth's Quint fault module (decision 25): one simulator call over Main's Module
// decides each planted fault by its FaultWitness, with the depth's simulate seed.
type FaultModule struct {
	Main, Module   string
	Samples, Steps json.Number // The depth's simulate bounds where the manifest omits them.
}

// Models returns the validated settings used by the runner, in manifest order.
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
			Lean:  Lean{l.text("exe"), l.text("proofs"), l.text("axioms_script"), l.text("exe_env")},
			Properties: array(o, "properties", func(p object) Property {
				return Property{Name: p.text("name"), Kind: p.text("kind"), Theorem: p.text("theorem"), GoTest: p.text("go_test"),
					Temporal: p.get("temporal") == true, Stage: p.text("stage"), Timeout: p.text("timeout"), Heap: p.text("heap"), Depths: texts(p, "depths"),
					Quint: invocation(p.obj("quint")), Induction: induction(p)}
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
				return Fault{Name: t.text("name"), Patch: t.text("patch"), Violates: t.text("violates"), Stage: t.text("stage"), Timeout: t.text("timeout"),
					Checks: array(t, "checks", func(c object) Check {
						return Check{Property: c.text("property"), Stage: c.text("stage"), CoViolation: c.text("co_violation")}
					})}
			}),
			Depths: profiles, root: root, rows: map[string][]Row{"ci": modelRows(o, "ci"), "deep": modelRows(o, "deep")},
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
			bounds.Timeout = s.text("timeout")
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
		n, _ := ParseSeed(seed) // Load already checked the syntax and range.
		seeds[i] = strconv.FormatUint(n, 10)
	}
	var faults *FaultModule
	if o.has("faults") {
		f := effectiveFaults(o)
		faults = &FaultModule{Main: f.text("main"), Module: f.text("module"), Samples: number(f, "samples"), Steps: number(f, "steps")}
	}
	var legs []Leg
	if o.has("legs") {
		legs = array(o, "legs", func(l object) Leg { return Leg{Name: l.text("name"), Stages: texts(l, "stages")} })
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

// invocation reads a property's quint object; an absent one is the zero Invocation.
func invocation(o object) Invocation {
	return Invocation{Main: o.text("main"), Module: o.text("module"), Init: o.text("init"), Step: o.text("step"),
		Backend: o.text("backend"), Steps: number(o, "steps")}
}

// induction reads a property's induction object; an absent one is nil.
func induction(p object) *Induction {
	if !p.has("induction") {
		return nil
	}
	o := p.obj("induction")
	return &Induction{Init: o.text("init"), Steps: texts(o, "steps"), Implies: o.text("implies")}
}

package manifest

import (
	"cmp"
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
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

func (m Model) RebuildsLean(depth string, paths map[string]bool) bool {
	var inputs []string
	for _, input := range m.Inputs {
		if input.Use == "lean-source" && InputAt(input.Depth, depth) {
			inputs = append(inputs, filepath.Clean(input.Path))
		}
	}
	inputs = append(inputs, m.LinkTargets(inputs)...)
	for p := range paths {
		if Within(m.Dir, p) || slices.Contains(inputs, p) {
			return true
		}
	}
	return false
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

// Timeout, when set, replaces the fault kind's TLC bound for this fault's run. Tests, when set,
// names Quint runs of quint.tests: the fault is then checked in the test stage, and caught when one
// of them fails on the patched model.
type Fault struct {
	Name, Patch, Violates, Stage, Timeout string
	Tests                                 []string
}

// InTest reports whether the test stage checks f, by its named scripted runs, in place of a search.
func (f Fault) InTest() bool { return len(f.Tests) != 0 }

// TestStageFaults are the faults with tests that m's test stage runs at depth: those whose
// property m selects and checks there.
func (m Model) TestStageFaults(depth string) []Fault {
	var faults []Fault
	for _, f := range m.Faults {
		if f.InTest() && slices.ContainsFunc(m.Properties, func(p Property) bool { return p.Name == f.Violates && p.ChecksAt(depth) }) {
			faults = append(faults, f)
		}
	}
	return faults
}

type Input struct {
	Path, Depth, Use, Family, Timeout string
	Generate                          []string
	GeneratorFiles                    []string
	Shards                            int
}

type Depth struct {
	Simulate, Exhaustive *Search
	Inductive            *Inductive
	Faults               *FaultModule
	Seeds                []string
	Cases                json.Number
	Fuzz, Limit          string
	Legs                 []Leg
}

// QuintTypecheckFiles returns the unique roots validated by a Quint typecheck stage.
func (d Depth) QuintTypecheckFiles(main string) []string {
	files := []string{filepath.Clean(main)}
	add := func(main string) {
		if file := filepath.Clean(main); main != "" && !slices.Contains(files, file) {
			files = append(files, file)
		}
	}
	for _, stage := range []*Search{d.Simulate, d.Exhaustive} {
		if stage != nil {
			add(stage.Main)
			add(stage.TraceMain)
		}
	}
	if d.Inductive != nil {
		add(d.Inductive.Main)
	}
	if d.Faults != nil {
		add(d.Faults.Main)
	}
	return files
}

// Part names one kind of independently required check in a partitioned CI depth.
type Part string

const (
	PartScripted  Part = "scripted"
	PartInductive Part = "inductive"
	PartHold      Part = "hold"
	PartWitness   Part = "witness"
	PartFaults    Part = "faults"
)

func (l Leg) partStages() []string {
	switch l.Part {
	case PartScripted:
		if len(l.Members) != 0 {
			return []string{"test"}
		}
		return []string{"typecheck", "test"}
	case PartInductive:
		return []string{"inductive"}
	default:
		return []string{"simulate"}
	}
}

func (p Part) sharded() bool { return p == PartHold || p == PartWitness }

// Obligation is one check of a partitioned inductive proof.
type Obligation string

const (
	ObligationInit      Obligation = "init"
	ObligationFalseInit Obligation = "false-init"
	ObligationPreserve  Obligation = "preserve"
	ObligationImplies   Obligation = "implies"
)

// Leg is a depth's stage selection or one separately required part of its CI checks.
type Leg struct {
	Name          string
	Stages        []string
	Properties    []string
	Part          Part
	Members       []string
	Obligation    Obligation
	Step          string
	Shard, Shards uint64
	Seed          string
	Samples       uint64
}

func (l Leg) SeparateObligation() bool {
	return l.Part == PartInductive && l.Obligation != ""
}

// Select returns the properties and patches this leg executes or needs to attribute its faults.
// Its input has already been filtered to the requested depth and properties.
func (l Leg) Select(m Model) Model {
	var keepProperty func(Property) bool
	var keepFault func(Fault) bool
	switch l.Part {
	case "":
		if l.Stages == nil {
			return m
		}
		listed := func(name string) bool { return l.Properties == nil || slices.Contains(l.Properties, name) }
		m.Faults = slices.DeleteFunc(slices.Clone(m.Faults), func(f Fault) bool {
			if f.InTest() {
				return !slices.Contains(l.Stages, "test") || !listed(f.Violates)
			}
			return !listed(f.Violates) || !slices.ContainsFunc(m.Properties, func(p Property) bool { return p.Name == f.Violates && l.Decides(p) })
		})
		m.Properties = slices.DeleteFunc(slices.Clone(m.Properties), func(p Property) bool {
			return !listed(p.Name) || !l.Decides(p) && !slices.ContainsFunc(m.Faults, func(f Fault) bool { return f.Violates == p.Name })
		})
		return m
	case PartInductive:
		keepProperty = func(p Property) bool {
			return p.ChecksStage("inductive") && (!l.SeparateObligation() || slices.Contains(l.Members, p.Name))
		}
	case PartHold:
		keepProperty = func(p Property) bool { return p.Kind == "hold" && p.ChecksStage("simulate") }
	case PartWitness:
		keepProperty = func(p Property) bool { return p.Kind == "witness" || p.Kind == "hold" }
	case PartScripted:
		keepFault = func(f Fault) bool {
			return f.InTest() && (len(l.Members) == 0 || slices.Contains(l.Members, f.Name))
		}
	case PartFaults:
		keepFault = func(f Fault) bool { return slices.Contains(l.Members, f.Name) }
	default:
		m.Properties, m.Faults = nil, nil
		return m
	}
	var faults []Fault
	if keepFault != nil {
		for _, f := range m.Faults {
			if keepFault(f) && slices.ContainsFunc(m.Properties, func(p Property) bool { return p.Name == f.Violates }) {
				faults = append(faults, f)
			}
		}
		keepProperty = func(p Property) bool {
			return slices.ContainsFunc(faults, func(f Fault) bool { return f.Violates == p.Name })
		}
	}
	var props []Property
	for _, p := range m.Properties {
		if keepProperty(p) {
			props = append(props, p)
		}
	}
	m.Properties, m.Faults = props, faults
	return m
}

// Decides reports whether the leg owes a verdict on the unpatched property, as opposed to
// running a patch or collecting supporting observations on this sample shard.
func (l Leg) Decides(p Property) bool {
	switch l.Part {
	case PartScripted, PartFaults:
		return false
	case PartWitness:
		return slices.Contains(l.Members, p.Name)
	case "":
		return l.Stages == nil || slices.ContainsFunc(p.DecidingStages(), func(stage string) bool { return slices.Contains(l.Stages, stage) })
	default:
		return true
	}
}

func (d Depth) Leg(name string) (Leg, bool) {
	i := slices.IndexFunc(d.Legs, func(l Leg) bool { return l.Name == name })
	if i < 0 {
		return Leg{}, false
	}
	return d.Legs[i], true
}

type Search struct {
	Main, Module, TraceMain, TraceModule, TemporalModule, Seed, Heap string
	Samples, Steps, Workers                                          json.Number
	SimulateTimeout                                                  time.Duration
	Timeouts                                                         map[string]string
	View                                                             string
}

// The inductive stage's bounds where the manifest omits them.
const (
	DefaultInductiveTimeout = "1800s"
	DefaultInductiveHeap    = "3G"
)

// Inductive is a depth's inductive stage: one `quint verify --inductive-invariant Invariant` in
// Main's Module decides each hold staged `inductive`. Timeout and Heap hold their defaults where
// the manifest omits them, and Faults is true unless the manifest sets it false.
type Inductive struct {
	Main, Module, Invariant, Timeout, Heap string
	Faults                                 bool
}

// Entry resolves the inductive check's main file and module.
func (i Inductive) Entry(config Quint) QuintEntry {
	e := QuintEntry{Main: config.Main, Module: config.Module, ModuleField: "module"}
	if i.Main != "" {
		e.Main = i.Main
	}
	if i.Module != "" {
		e.Module = i.Module
	}
	if e.Main != "" {
		e.Main = filepath.Clean(e.Main)
	}
	return e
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
				tool := len(in.Generate) != 0 && GeneratorIsTool(m.root, in.Generate[0])
				for i, arg := range in.Generate {
					if RelativePath(arg) && (i != 0 || !tool) && RegularFile(filepath.Join(m.root, arg)) {
						in.GeneratorFiles = append(in.GeneratorFiles, filepath.Clean(arg))
					}
				}
				if tool {
					for _, file := range GoRunFiles(in.Generate, 0, shards) {
						if file != "" && !slices.Contains(in.GeneratorFiles, file) && RegularFile(filepath.Join(m.root, file)) {
							in.GeneratorFiles = append(in.GeneratorFiles, file)
						}
					}
				}
				return in
			}),
			Faults: array(o, "faults", func(t object) Fault {
				return Fault{Name: t.text("name"), Patch: t.text("patch"), Violates: t.text("violates"), Stage: t.text("stage"), Timeout: t.text("timeout"), Tests: texts(t, "tests")}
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
		bounds := &Search{Main: s.text("main"), Module: s.text("module"), TraceMain: s.text("trace_main"), TraceModule: s.text("trace_module"), TemporalModule: s.text("temporal_module"),
			Seed: s.text("seed"), Heap: s.text("heap"), Samples: number(s, "samples"), Steps: number(s, "steps"), Workers: number(s, "workers")}
		switch stage {
		case "simulate":
			bounds.SimulateTimeout = duration(s.get("timeout"))
		case "exhaustive":
			bounds.View = s.text("view")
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
			leg := Leg{Name: l.text("name"), Stages: texts(l, "stages"), Seed: l.text("seed")}
			leg.Part, leg.Members = Part(l.text("part")), texts(l, "members")
			leg.Obligation, leg.Step = Obligation(l.text("obligation")), l.text("step")
			if leg.Part != "" {
				leg.Stages = leg.partStages()
			}
			if l.has("properties") {
				leg.Properties = texts(l, "properties")
			}
			return leg
		})
		totals, next := map[Part]uint64{}, map[Part]uint64{}
		for _, leg := range legs {
			totals[leg.Part]++
		}
		sim := o.obj("simulate")
		base, _ := ParseSeed(sim.text("seed"))
		total, _ := strconv.ParseUint(shardedSamples(sim).String(), 10, 64)
		for i := range legs {
			leg := &legs[i]
			if leg.Part.sharded() {
				leg.Shard, leg.Shards = next[leg.Part], totals[leg.Part]
				next[leg.Part]++
				seed, samples, _ := SampleShard(base, total, leg.Shard, leg.Shards)
				leg.Seed = "0x" + strconv.FormatUint(seed, 16)
				leg.Samples = samples
			}
		}
	}
	var inductive *Inductive
	if o.has("inductive") {
		i := o.obj("inductive")
		inductive = &Inductive{Main: i.text("main"), Module: i.text("module"), Invariant: i.text("invariant"),
			Timeout: cmp.Or(i.text("timeout"), DefaultInductiveTimeout), Heap: cmp.Or(i.text("heap"), DefaultInductiveHeap), Faults: i.get("faults") != false}
	}
	return Depth{Simulate: search("simulate"), Exhaustive: search("exhaustive"), Inductive: inductive, Faults: faults, Seeds: seeds, Cases: number(o, "cases"), Fuzz: o.text("fuzz"), Limit: o.text("limit"), Legs: legs}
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

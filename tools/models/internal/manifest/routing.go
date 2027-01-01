package manifest

import (
	"path/filepath"
	"slices"
	"strings"
)

func (p Property) ChecksAt(depth string) bool {
	if depth == "sim" {
		depth = "ci"
	}
	return depth == "" || len(p.Depths) == 0 || slices.Contains(p.Depths, depth)
}

func InputAt(inputDepth, depth string) bool { return inputDepth == "ci" || depth == "deep" }

func (p Property) ChecksStage(stage string) bool {
	if stage == "inductive" {
		return p.Stage == stage
	}
	return p.GoTest == "" && p.Theorem == "" && (p.Stage == "" || p.Stage == stage) &&
		(stage == "exhaustive" || stage == "simulate" && !p.Temporal)
}

func (p Property) DecidingStages() []string {
	switch {
	case p.Stage != "":
		return []string{p.Stage}
	case p.GoTest != "":
		return []string{"go-tests", "fuzz"}
	case p.Theorem != "":
		return []string{"axioms"}
	case p.Temporal:
		return []string{"exhaustive"}
	default:
		return []string{"simulate", "exhaustive"}
	}
}

type QuintEntry struct{ Main, Module, ModuleField string }

func (s Search) Entry(config Quint, stage string, p Property) QuintEntry {
	e := QuintEntry{Main: config.Main, Module: config.Module, ModuleField: "module"}
	if s.Main != "" {
		e.Main = s.Main
	}
	if s.Module != "" {
		e.Module = s.Module
	}
	if stage == "simulate" && (p.Kind != "hold" || p.Stage == "inductive") && !p.Temporal && s.TraceModule != "" {
		e.Module, e.ModuleField = s.TraceModule, "trace_module"
	}
	if stage == "exhaustive" && p.Temporal && s.TemporalModule != "" {
		e.Module, e.ModuleField = s.TemporalModule, "temporal_module"
		if s.TemporalMain != "" {
			e.Main = s.TemporalMain
		}
	}
	if e.Main != "" {
		e.Main = filepath.Clean(e.Main)
	}
	return e
}

func entryBounds(bounds object) Search {
	return Search{Main: bounds.text("main"), Module: bounds.text("module"),
		TraceModule: bounds.text("trace_module"), TemporalMain: bounds.text("temporal_main"), TemporalModule: bounds.text("temporal_module")}
}

func entryConfig(config object) Quint {
	return Quint{Main: config.text("main"), Module: config.text("module")}
}

// QuintTypecheckFiles lists the entry files checked before the other stages.
func (d Depth) QuintTypecheckFiles(config Quint) []string {
	if config.TypecheckMain != "" {
		return []string{filepath.Clean(config.TypecheckMain)}
	}
	files := []string{filepath.Clean(config.Main)}
	add := func(main string) {
		if file := filepath.Clean(main); main != "" && !slices.Contains(files, file) {
			files = append(files, file)
		}
	}
	if d.Simulate != nil {
		add(d.Simulate.Main)
	}
	if d.Exhaustive != nil {
		add(d.Exhaustive.Main)
		add(d.Exhaustive.TemporalMain)
	}
	if d.Inductive != nil {
		add(d.Inductive.Main)
	}
	if d.Faults != nil {
		add(d.Faults.Main)
	}
	return files
}

func SimulationBacked(config Quint, depth Depth, stages []string, p Property) bool {
	if depth.Simulate == nil || depth.Exhaustive == nil || !p.ChecksStage("simulate") || !p.ChecksStage("exhaustive") ||
		!slices.Contains(stages, "simulate") || !slices.Contains(stages, "exhaustive") {
		return false
	}
	sim, tlc := depth.Simulate.Entry(config, "simulate", p), depth.Exhaustive.Entry(config, "exhaustive", p)
	return SameQuintEntry(sim.Main, sim.Module, tlc.Main, tlc.Module)
}

// SearchesFault reports whether the search stage stage searches planted fault f of property p. A
// fault with tests runs in the test stage instead, and only TLC searches a witness's fault. The
// search stages search an inductive hold's faults as they search an unstaged hold's.
func SearchesFault(p Property, f Fault, stage string) bool {
	if f.InTest() || f.Stage != "" && f.Stage != stage {
		return false
	}
	if p.Stage == "inductive" {
		p.Stage = ""
	}
	return p.ChecksStage(stage) && (stage == "exhaustive" || p.Kind != "witness")
}

// SimulatesFault reports whether the simulate stage runs planted fault f of property p.
func SimulatesFault(p Property, f Fault) bool { return SearchesFault(p, f, "simulate") }

// FaultModuleDecides reports whether a depth's fault module decides planted fault f of property p
// in place of its patch. The module's one call does not wait for the inductive row that an
// inductive hold's fault searches read as their base, so such a fault keeps its patch.
func FaultModuleDecides(p Property, f Fault) bool {
	return SimulatesFault(p, f) && p.Stage != "inductive"
}

func FaultWitness(fault string) string { return "caught_" + strings.ReplaceAll(fault, "-", "_") }

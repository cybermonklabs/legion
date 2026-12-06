package manifest

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"
)

// ChecksAt maps the ad-hoc sim depth to the ci property selection.
func (p Property) ChecksAt(depth string) bool {
	if depth == "sim" {
		depth = "ci"
	}
	return depth == "" || len(p.Depths) == 0 || slices.Contains(p.Depths, depth)
}

// InputAt reports whether a run at depth reads an input declared at inputDepth: a ci input at
// every depth, a deep input at deep alone. Validation and the runner share it.
func InputAt(inputDepth, depth string) bool { return inputDepth == "ci" || depth == "deep" }

// ChecksStage is the search-stage contract shared by validation, budgets and runs.
func (p Property) ChecksStage(stage string) bool {
	return p.GoTest == "" && p.Theorem == "" && (p.Stage == "" || p.Stage == stage) &&
		(stage == "exhaustive" || stage == "simulate" && !p.Temporal)
}

// DecidingStages are the stages whose result decides p.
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

// QuintEntry identifies a check's effective source and the field that chose its module, and the
// initializer and step action the check starts from and takes.
type QuintEntry struct{ Main, Module, ModuleField, Init, Step string }

// Entry resolves the hold, searched-trace or temporal entry point of a property. In exhaustive, a
// property's own Quint call replaces what it names.
func (s Search) Entry(config Quint, stage string, p Property) QuintEntry {
	e := QuintEntry{Main: config.Main, Module: config.Module, ModuleField: "module", Init: DefaultInit, Step: DefaultStep}
	if s.Main != "" {
		e.Main = s.Main
	}
	if s.Module != "" {
		e.Module = s.Module
	}
	if stage == "simulate" && p.Kind != "hold" && !p.Temporal && s.TraceModule != "" {
		e.Module, e.ModuleField = s.TraceModule, "trace_module"
	}
	if stage == "exhaustive" && p.Temporal && s.TemporalModule != "" {
		e.Module, e.ModuleField = s.TemporalModule, "temporal_module"
	}
	if stage == "exhaustive" {
		call := p.Quint
		if call.Main != "" {
			e.Main = call.Main
		}
		if call.Module != "" {
			e.Module, e.ModuleField = call.Module, "quint.module"
		}
		e.Init, e.Step = cmp.Or(call.Init, DefaultInit), cmp.Or(call.Step, DefaultStep)
	}
	if e.Main != "" {
		e.Main = filepath.Clean(e.Main)
	}
	return e
}

// Same reports whether two entries are one translation: the same main file, module, initializer
// and step.
func (e QuintEntry) Same(o QuintEntry) bool {
	return SameQuintEntry(e.Main, e.Module, o.Main, o.Module) && e.Init == o.Init && e.Step == o.Step
}

func entryBounds(bounds object) Search {
	return Search{Main: bounds.text("main"), Module: bounds.text("module"),
		TraceModule: bounds.text("trace_module"), TemporalModule: bounds.text("temporal_module")}
}

func entryConfig(config object) Quint {
	return Quint{Main: config.text("main"), Module: config.text("module")}
}

// SimulationBacked reports whether a simulated trace can decide p in place of TLC: the depth has
// both search stages, the run selects both, both check p, and both search the same effective main
// file and module.
func SimulationBacked(config Quint, depth Depth, stages []string, p Property) bool {
	if depth.Simulate == nil || depth.Exhaustive == nil || !p.ChecksStage("simulate") || !p.ChecksStage("exhaustive") ||
		!slices.Contains(stages, "simulate") || !slices.Contains(stages, "exhaustive") {
		return false
	}
	sim, tlc := depth.Simulate.Entry(config, "simulate", p), depth.Exhaustive.Entry(config, "exhaustive", p)
	return SameQuintEntry(sim.Main, sim.Module, tlc.Main, tlc.Module)
}

// SimulatesFault reports whether the simulate stage runs planted fault f of property p: the fault
// that a depth's fault module decides in place of its patch.
func SimulatesFault(p Property, f Fault) bool {
	return p.ChecksStage("simulate") && f.Stage != "exhaustive" && p.Kind != "witness"
}

// FaultWitness names the witness a fault module declares for a planted fault:
// caught_ and the fault's name with each - as _.
func FaultWitness(fault string) string { return "caught_" + strings.ReplaceAll(fault, "-", "_") }

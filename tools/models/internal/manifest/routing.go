package manifest

import (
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

// Routed is p as depth d checks it. Where d sets holds to simulate, a hold that names no stage, Go
// test or theorem and is not temporal is decided by simulate alone, as if it named that stage at d;
// every other depth checks it as before. Validation and selection read p through it, and the runner
// reads the properties selection routed.
func (d Depth) Routed(p Property) Property {
	if d.Holds == "simulate" && p.Kind == "hold" && p.Stage == "" && p.GoTest == "" && p.Theorem == "" && !p.Temporal {
		p.Stage = "simulate"
	}
	return p
}

// QuintEntry identifies a check's effective source and the field that chose its module.
type QuintEntry struct{ Main, Module, ModuleField string }

// Entry resolves the hold, searched-trace or temporal entry point of a property.
func (s Search) Entry(config Quint, stage string, p Property) QuintEntry {
	e := QuintEntry{Main: config.Main, Module: config.Module, ModuleField: "module"}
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
	if e.Main != "" {
		e.Main = filepath.Clean(e.Main)
	}
	return e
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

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

// ChecksStage is the stage contract shared by validation, the fit rule and runs. A hold staged
// inductive is checked in that stage alone; the search stages search its planted faults
// (SearchesFault).
func (p Property) ChecksStage(stage string) bool {
	if stage == "inductive" {
		return p.Stage == stage
	}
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

// QuintEntry identifies a check's effective source and the field that chose its module.
type QuintEntry struct{ Main, Module, ModuleField string }

// Entry resolves the hold, searched-trace or temporal entry point of a property. Simulation
// searches an inductive hold where it searches witnesses: its faults, and the witness run's second
// check of the hold.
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

// FaultWitness names the witness a fault module declares for a planted fault:
// caught_ and the fault's name with each - as _.
func FaultWitness(fault string) string { return "caught_" + strings.ReplaceAll(fault, "-", "_") }

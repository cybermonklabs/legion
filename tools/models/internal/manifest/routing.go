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

func SimulationBacked(config Quint, depth Depth, stages []string, p Property) bool {
	if depth.Simulate == nil || depth.Exhaustive == nil || !p.ChecksStage("simulate") || !p.ChecksStage("exhaustive") ||
		!slices.Contains(stages, "simulate") || !slices.Contains(stages, "exhaustive") {
		return false
	}
	sim, tlc := depth.Simulate.Entry(config, "simulate", p), depth.Exhaustive.Entry(config, "exhaustive", p)
	return SameQuintEntry(sim.Main, sim.Module, tlc.Main, tlc.Module)
}

func SimulatesFault(p Property, f Fault) bool {
	return p.ChecksStage("simulate") && f.Stage != "exhaustive" && p.Kind != "witness"
}

func FaultWitness(fault string) string { return "caught_" + strings.ReplaceAll(fault, "-", "_") }

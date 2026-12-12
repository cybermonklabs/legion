// Package selection chooses models and properties before any check runs.
package selection

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

// decidedIn reports whether a stage of leg decides p.
func decidedIn(p manifest.Property, leg []string) bool {
	return slices.ContainsFunc(p.DecidingStages(), func(stage string) bool { return slices.Contains(leg, stage) })
}

// forLeg narrows m, a run of its whole depth, to the run of one leg of that depth. A leg selects
// the properties its stages decide; the faults leg (manifest.Leg.Faults) selects instead those
// the model's planted faults violate, and runs every planted fault of them, so where the depth has
// a faults leg the other legs run none.
func forLeg(m Model, leg manifest.Leg, depth manifest.Depth) Model {
	m.FaultsLeg = leg.Faults
	m.FaultsWorkers = leg.Workers
	// DIAGNOSTIC (INFRA-8376, never merged): the quint-faults leg keeps the Quint faults (those
	// naming a stage) and the go-faults leg the Go faults (those naming none).
	if leg.Faults && (leg.Name == "quint-faults" || leg.Name == "go-faults") {
		quint := leg.Name == "quint-faults"
		m.Faults = slices.DeleteFunc(slices.Clone(m.Faults), func(f manifest.Fault) bool { return (f.Stage != "") != quint })
	}
	m.Properties = slices.DeleteFunc(slices.Clone(m.Properties), func(p manifest.Property) bool {
		if leg.Faults {
			return !slices.ContainsFunc(m.Faults, func(f manifest.Fault) bool { return f.Violates == p.Name })
		}
		return !decidedIn(p, leg.Stages)
	})
	if !leg.Faults && depth.HasFaultsLeg() {
		m.Faults = nil
	}
	return m
}

type Options struct {
	Models, Stages, Properties []string
	Depth                      string
	// Leg names one leg of the model's depth: the run takes its stages, and the checks they decide.
	Leg                string
	Seed, ChangedSince *string
	Samples, Steps     *int
	Jobs               int
	All                bool
}

type Model struct {
	manifest.Model
	Stages []string
	// FaultsLeg is set on the run of a depth's faults leg (manifest.Leg.Faults). Its properties are
	// those its planted faults violate, and of their checks it runs only its stages' Go tests.
	FaultsLeg bool
	// FaultsWorkers (DIAGNOSTIC, INFRA-8376, never merged) is the faults leg's TLC workers for its
	// fault searches (manifest.Leg.Workers), "" for the depth's exhaustive workers.
	FaultsWorkers json.Number
	usesPinnedBun bool
}

// OnlyForFaults reports a property the run selects only for its planted faults: in the faults leg,
// one that none of the leg's stages decides. The run checks no unpatched row of it, so its fault
// rows alone end it.
func (m Model) OnlyForFaults(p manifest.Property) bool { return m.FaultsLeg && !decidedIn(p, m.Stages) }

// FaultsInTLC reports a run that searches each planted fault of a selected Quint property with TLC
// alone, at the depth's exhaustive bounds and with no baseline of the property: at a depth with a
// faults leg, the run of that leg, and a run of the whole depth that selects exhaustive.
func (m Model) FaultsInTLC(depth string) bool {
	d := m.Depths[depth]
	return m.Kind == "quint" && d.Exhaustive != nil && d.HasFaultsLeg() && (m.FaultsLeg || slices.Contains(m.Stages, "exhaustive"))
}

// CheckDepth checks the profiles the command accepts. Only run accepts sim.
func CheckDepth(command, depth string) error {
	if depth == "ci" || depth == "deep" || command == "run" && depth == "sim" {
		return nil
	}
	profiles := "ci or deep"
	if command == "run" {
		profiles = "ci, deep or sim"
	}
	return &Error{command + ": --depth must be " + profiles}
}

func stagesOf(kind string) []string {
	if kind == "quint" {
		return []string{"typecheck", "test", "simulate", "exhaustive", "go-tests"}
	}
	return []string{"build", "axioms", "go-tests", "fuzz"}
}

func Select(ctx context.Context, root string, catalog []manifest.Model, o Options, lister *Packages, stderr io.Writer) ([]Model, error) {
	refuse := func(message string) ([]Model, error) { return nil, &Error{"run: " + message} }
	if (len(o.Models) != 0) == o.All {
		return refuse("name one or more models or use --all")
	}
	if name, unknown := unknownModel(catalog, o.Models); unknown {
		return refuse("unknown model " + name)
	}
	if o.Jobs <= 0 {
		return refuse("--jobs must be a positive integer")
	}
	if err := CheckDepth("run", o.Depth); err != nil {
		return nil, err
	}
	switch o.Depth {
	case "ci", "deep":
		if o.Seed != nil || o.Samples != nil || o.Steps != nil {
			return refuse("--seed, --samples and --steps need --depth sim")
		}
	case "sim":
		if o.Seed == nil || !manifest.IsSeed(*o.Seed) || o.Samples == nil || *o.Samples <= 0 || o.Steps != nil && *o.Steps <= 0 {
			return refuse("sim needs --seed, positive --samples and optional positive --steps")
		}
		if slices.ContainsFunc(o.Stages, func(stage string) bool { return stage != "simulate" }) {
			return refuse("sim runs only the simulate stage of Quint models")
		}
	}
	if o.Leg != "" {
		switch {
		case o.All || len(o.Models) != 1:
			return refuse("--leg needs one model, named by its ID")
		case len(o.Stages) != 0:
			return refuse("--leg runs the stages the leg names; leave out --stage")
		case o.Depth == "sim":
			return refuse("--leg needs --depth ci or deep")
		}
	}
	return filterModels(ctx, root, catalog, o, lister, stderr, "run")
}

func unknownModel(catalog []manifest.Model, names []string) (string, bool) {
	for _, name := range names {
		if !slices.ContainsFunc(catalog, func(m manifest.Model) bool { return m.ID == name }) {
			return name, true
		}
	}
	return "", false
}

func filterModels(ctx context.Context, root string, catalog []manifest.Model, o Options, lister *Packages, stderr io.Writer, command string) ([]Model, error) {
	sim := o.Depth == "sim"
	var candidates []Model
	stageNames, propertyNames := map[string]bool{}, map[string]bool{}
	checkBun := o.ChangedSince != nil || command == "select" && o.Depth == "deep"
	bunPinned, bunPinChecked := false, false
	for _, m := range catalog {
		if !o.All && !slices.Contains(o.Models, m.ID) {
			continue
		}
		if sim && m.Kind != "quint" {
			if !o.All {
				return nil, &Error{command + ": sim runs only the simulate stage of Quint models"}
			}
			continue
		}
		var leg *manifest.Leg
		if o.Leg != "" {
			l, ok := m.Depths[o.Depth].Leg(o.Leg)
			if !ok {
				var names []string
				for _, l := range m.Depths[o.Depth].Legs {
					names = append(names, l.Name)
				}
				return nil, &Error{fmt.Sprintf("%s: %s has no leg %s at %s; its legs there: %s", command, m.ID, o.Leg, o.Depth, cmp.Or(strings.Join(names, ", "), "none"))}
			}
			leg = &l
		}
		var stages []string
		for _, stage := range stagesOf(m.Kind) {
			stageNames[stage] = true
			if (len(o.Stages) == 0 || slices.Contains(o.Stages, stage)) && (leg == nil || slices.Contains(leg.Stages, stage)) {
				if !sim || stage == "simulate" {
					stages = append(stages, stage)
				}
			}
		}
		depth := m.Depths[o.Depth]
		var props []manifest.Property
		for _, p := range m.Properties {
			propertyNames[p.Name] = true
			if p = depth.Routed(p); p.ChecksAt(o.Depth) && (len(o.Properties) == 0 || slices.Contains(o.Properties, p.Name)) {
				props = append(props, p)
			}
		}
		m.Properties = props
		candidate := Model{Model: m, Stages: stages}
		if leg != nil {
			candidate = forLeg(candidate, *leg, depth)
		}
		// A leg's typecheck and Quint tests check the model, whichever properties its stages decide.
		checksModel := leg != nil && slices.ContainsFunc(stages, func(s string) bool { return s == "typecheck" || s == "test" })
		if len(stages) != 0 && (len(candidate.Properties) != 0 || checksModel) {
			if checkBun &&
				slices.ContainsFunc(m.Inputs, func(in manifest.Input) bool {
					return in.Family != "" && len(in.Generate) != 0 && in.Generate[0] == "bun"
				}) {
				if !bunPinChecked {
					bunPinned = manifest.GeneratorIsTool(root, "bun")
					bunPinChecked = true
				}
				candidate.usesPinnedBun = bunPinned
			}
			candidates = append(candidates, candidate)
		}
	}
	for _, filter := range []struct {
		name    string
		values  []string
		allowed map[string]bool
	}{
		{"stage", o.Stages, stageNames}, {"property", o.Properties, propertyNames},
	} {
		var unknown []string
		for _, value := range filter.values {
			if !filter.allowed[value] {
				unknown = append(unknown, value)
			}
		}
		if len(unknown) != 0 {
			slices.Sort(unknown)
			return nil, &Error{command + ": no selected model has " + filter.name + " " + strings.Join(slices.Compact(unknown), ", ")}
		}
	}
	if o.ChangedSince == nil {
		return candidates, nil
	}
	changed, err := ChangedPaths(ctx, root, *o.ChangedSince)
	if ctx.Err() != nil {
		return candidates, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	selected := Changed(ctx, root, candidates, changed, lister.List, stderr)
	if ctx.Err() != nil {
		return candidates, ctx.Err()
	}
	return selected, nil
}

func noteUnknown(w io.Writer, id string, err error) {
	fmt.Fprintf(w, "Selecting %s: the Go packages its tests compile are unknown: %s\n", id, manifest.OneLine(err.Error()))
}

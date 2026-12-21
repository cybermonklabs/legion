package selection

import (
	"context"
	"io"
	"slices"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// Leg is one matrix leg: a model, or one leg of a model's depth, and the tools and services its
// checks require. ID names the leg; a leg of a depth's legs runs `run Model --leg Leg`.
type Leg struct {
	ID       string `json:"id"`
	Model    string `json:"model"`
	Leg      string `json:"leg"`
	Kind     string `json:"kind"`
	Java     bool   `json:"java"`
	Lean     bool   `json:"lean"`
	Fuzz     bool   `json:"fuzz"`
	Postgres bool   `json:"postgres"`
	Bun      bool   `json:"bun"`
}

func Matrix(ctx context.Context, root string, catalog []manifest.Model, o Options, lister *Packages, stderr io.Writer) ([]Leg, error) {
	if name, unknown := unknownModel(catalog, o.Models); unknown {
		return nil, &Error{"select: unknown model " + name}
	}
	o.All = len(o.Models) == 0
	selected, err := filterModels(ctx, root, catalog, o, lister, stderr, "select")
	if err != nil {
		return nil, err
	}
	legs := make([]Leg, 0, len(selected))
	for _, m := range selected {
		splits := m.Depths[o.Depth].Legs
		if len(splits) == 0 {
			legs = append(legs, matrixLeg(m, o.Depth, m.ID, ""))
			continue
		}
		// A leg runs its own stages and reports the checks they decide; one that the --stage filter
		// leaves no stage is not selected.
		for _, split := range splits {
			if !slices.ContainsFunc(split.Stages, func(stage string) bool { return slices.Contains(m.Stages, stage) }) {
				continue
			}
			leg := m
			leg.Stages = split.Stages
			leg.Properties = slices.DeleteFunc(slices.Clone(m.Properties), func(p manifest.Property) bool { return !decidedIn(p, split.Stages) })
			legs = append(legs, matrixLeg(leg, o.Depth, m.ID+"/"+split.Name, split.Name))
		}
	}
	return legs, nil
}

// matrixLeg is the leg that runs m's selected stages and properties.
func matrixLeg(m Model, depth, id, name string) Leg {
	profile := m.Depths[depth]
	leg := Leg{ID: id, Model: m.ID, Leg: name, Kind: m.Kind, Java: m.NeedsJava(depth), Lean: m.Kind == "lean"}
	for _, test := range m.GoTests {
		if !slices.ContainsFunc(m.Properties, func(p manifest.Property) bool { return p.GoTest == test.Name }) {
			continue
		}
		fuzz := FuzzApplies(test, profile.Fuzz) && slices.Contains(m.Stages, "fuzz")
		leg.Fuzz = leg.Fuzz || fuzz
		leg.Postgres = leg.Postgres || test.Postgres && (fuzz || slices.Contains(m.Stages, "go-tests"))
	}
	// The manifest permits families only at deep. The leg needs Bun only if it runs them.
	leg.Bun = m.usesPinnedBun && m.RunsFamilies(depth)
	return leg
}

// FuzzApplies reports whether the selected depth enables a test's fuzz target.
func FuzzApplies(test manifest.GoTest, duration string) bool {
	return test.Fuzz != "" && duration != ""
}

const FamilyCIRoute = "ci-results.yaml's formal-models job at the depth deep (its daily schedule on main, for each model a check of .dispatch/spec names)"

// HasFamilyAt reports whether the model declares a family for this depth.
func HasFamilyAt(m manifest.Model, depth string) bool {
	return slices.ContainsFunc(m.Inputs, func(in manifest.Input) bool { return in.Family != "" && in.Depth == depth })
}

func (m Model) NeedsJava(depth string) bool {
	return m.RunsFamilies(depth) || m.RunsInductive(depth) || (m.Kind == "quint" && m.Depths[depth].Exhaustive != nil && slices.Contains(m.Stages, "exhaustive") &&
		slices.ContainsFunc(m.Properties, func(p manifest.Property) bool { return p.ChecksAt(depth) && p.ChecksStage("exhaustive") }))
}

// RunsInductive reports whether the run checks a selected inductive hold at depth with Apalache: in
// the inductive stage, or, where the run selects exhaustive, the inductive baseline alone, which
// the TLC searches of the hold's faults read as their base.
func (m Model) RunsInductive(depth string) bool {
	d := m.Depths[depth]
	return m.Kind == "quint" && d.Inductive != nil &&
		(slices.Contains(m.Stages, "inductive") || d.Exhaustive != nil && slices.Contains(m.Stages, "exhaustive")) &&
		slices.ContainsFunc(m.Properties, func(p manifest.Property) bool { return p.ChecksAt(depth) && p.ChecksStage("inductive") })
}

func (m Model) RunsFamilies(depth string) bool {
	return m.Kind == "quint" && depth == "deep" && slices.Contains(m.Stages, "exhaustive") &&
		HasFamilyAt(m.Model, depth) &&
		slices.ContainsFunc(m.Properties, func(p manifest.Property) bool { return p.ChecksAt(depth) && FamilyHold(p) })
}

// FamilyHold reports whether a TLC family can check this property.
func FamilyHold(p manifest.Property) bool {
	return p.ChecksStage("exhaustive") && p.Kind == "hold" && !p.Temporal
}

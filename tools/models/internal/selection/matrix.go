package selection

import (
	"context"
	"io"
	"slices"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// Leg is one model and the tools and services its selected checks require.
type Leg struct {
	ID       string `json:"id"`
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
		profile := m.Depths[o.Depth]
		leg := Leg{ID: m.ID, Kind: m.Kind, Java: m.NeedsJava(o.Depth), Lean: m.Kind == "lean"}
		for _, test := range m.GoTests {
			if !slices.ContainsFunc(m.Properties, func(p manifest.Property) bool { return p.GoTest == test.Name }) {
				continue
			}
			fuzz := FuzzApplies(test, profile.Fuzz) && slices.Contains(m.Stages, "fuzz")
			leg.Fuzz = leg.Fuzz || fuzz
			leg.Postgres = leg.Postgres || test.Postgres && (fuzz || slices.Contains(m.Stages, "go-tests"))
		}
		// The manifest permits families only at deep. The leg needs Bun only if it runs them.
		leg.Bun = m.usesPinnedBun && m.RunsFamilies(o.Depth)
		legs = append(legs, leg)
	}
	return legs, nil
}

// FuzzApplies reports whether the selected depth enables a test's fuzz target.
func FuzzApplies(test manifest.GoTest, duration string) bool {
	return test.Fuzz != "" && duration != ""
}

const FamilyCIRoute = "the CI deep leg (dispatch ci.yaml with formal-models-deep)"

// HasFamilyAt reports whether the model declares a family for this depth.
func HasFamilyAt(m manifest.Model, depth string) bool {
	return slices.ContainsFunc(m.Inputs, func(in manifest.Input) bool { return in.Family != "" && in.Depth == depth })
}

func (m Model) NeedsJava(depth string) bool {
	return m.RunsFamilies(depth) || (m.Kind == "quint" && m.Depths[depth].Exhaustive != nil && slices.Contains(m.Stages, "exhaustive") &&
		slices.ContainsFunc(m.Properties, func(p manifest.Property) bool { return p.ChecksAt(depth) && p.ChecksStage("exhaustive") }))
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

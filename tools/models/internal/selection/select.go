// Package selection chooses models and properties before any check runs.
package selection

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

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
	Stages        []string
	Part          manifest.Leg
	usesPinnedBun bool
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
		return slices.Clone(manifest.QuintStages)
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
		var leg manifest.Leg
		if o.Leg != "" {
			l, ok := m.Depths[o.Depth].Leg(o.Leg)
			if !ok {
				var names []string
				for _, l := range m.Depths[o.Depth].Legs {
					names = append(names, l.Name)
				}
				return nil, &Error{fmt.Sprintf("%s: %s has no leg %s at %s; its legs there: %s", command, m.ID, o.Leg, o.Depth, cmp.Or(strings.Join(names, ", "), "none"))}
			}
			leg = l
			if leg.Part != "" && len(o.Properties) != 0 {
				return nil, &Error{command + ": a CI part runs its complete check; leave out --property"}
			}
		}
		var stages []string
		for _, stage := range stagesOf(m.Kind) {
			stageNames[stage] = true
			if (len(o.Stages) == 0 || slices.Contains(o.Stages, stage)) && (leg.Stages == nil || slices.Contains(leg.Stages, stage)) {
				if !sim || stage == "simulate" {
					stages = append(stages, stage)
				}
			}
		}
		var props []manifest.Property
		for _, p := range m.Properties {
			propertyNames[p.Name] = true
			if p.ChecksAt(o.Depth) && (len(o.Properties) == 0 || slices.Contains(o.Properties, p.Name)) && (leg.Stages == nil || leg.ChecksProperty(p)) {
				props = append(props, p)
			}
		}
		// A leg's typecheck and Quint tests check the model, whichever properties its stages decide.
		checksModel := leg.Stages != nil && (leg.Properties == nil || len(o.Properties) == 0) && slices.ContainsFunc(stages, func(s string) bool { return s == "typecheck" || s == "test" })
		if len(stages) != 0 && (len(props) != 0 || checksModel) {
			m.Properties = props
			switch leg.Part {
			case "scripted":
				m.Faults = slices.DeleteFunc(slices.Clone(m.Faults), func(f manifest.Fault) bool { return !f.InTest() })
			case "faults":
				m.Faults = slices.DeleteFunc(slices.Clone(m.Faults), func(f manifest.Fault) bool { return !slices.Contains(leg.Members, f.Name) })
			case "inductive", "hold", "witness":
				m.Faults = nil // Clean parts do not run or report the controls of another part.
			}
			candidate := Model{Model: m, Stages: stages, Part: leg}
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

// Package selection chooses models and properties before any check runs.
package selection

import (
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
	Seed, ChangedSince         *string
	Samples, Steps             *int
	Jobs                       int
	All                        bool
}

type Model struct {
	manifest.Model
	Stages        []string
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
		var stages []string
		for _, stage := range stagesOf(m.Kind) {
			stageNames[stage] = true
			if len(o.Stages) == 0 || slices.Contains(o.Stages, stage) {
				if !sim || stage == "simulate" {
					stages = append(stages, stage)
				}
			}
		}
		var props []manifest.Property
		for _, p := range m.Properties {
			propertyNames[p.Name] = true
			if p.ChecksAt(o.Depth) && (len(o.Properties) == 0 || slices.Contains(o.Properties, p.Name)) {
				props = append(props, p)
			}
		}
		if len(stages) != 0 && len(props) != 0 {
			m.Properties = props
			candidate := Model{Model: m, Stages: stages}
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
	selected := Changed(ctx, candidates, changed, lister.List, stderr)
	if ctx.Err() != nil {
		return candidates, ctx.Err()
	}
	return selected, nil
}

func noteUnknown(w io.Writer, id string, err error) {
	fmt.Fprintf(w, "Selecting %s: the Go packages its tests compile are unknown: %s\n", id, manifest.OneLine(err.Error()))
}

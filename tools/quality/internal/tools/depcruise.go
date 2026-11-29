package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// depcruisePin is the dependency-cruiser of tools/quality/npm/package.json.
const depcruisePin = "18.9.0"

// depcruiseConfig is dependency-cruiser's configuration, read from the base.
const depcruiseConfig = ".dependency-cruiser.json"

// depcruise is dependency-cruiser, run over the module graph of packages and scripts with the rule
// no-circular.
type depcruise struct{}

// NewDepcruise returns the adapter of dependency-cruiser.
func NewDepcruise() run.Tool { return depcruise{} }

func (depcruise) Name() string       { return census.Depcruise }
func (depcruise) Pin() string        { return depcruisePin }
func (depcruise) Classes() []string  { return tscClasses }
func (depcruise) Triggers() []string { return tscTriggers }
func (depcruise) Configs() []string  { return []string{depcruiseConfig} }

// Plan reads the whole graph on both sides, since a change anywhere can close a cycle.
func (depcruise) Plan(context.Context, run.Env, []string, []string, bool) (run.Plan, error) {
	return run.Plan{Whole: true}, nil
}

// Run cruises packages and scripts in the side's root with the base's configuration. A side with
// no package.json, such as an empty base, has nothing to cruise and installs nothing.
func (d depcruise) Run(ctx context.Context, env run.Env, side run.Side, _ run.Plan) (run.Result, error) {
	if !jsPackageAt(side.Root) {
		return run.Result{Version: d.Pin()}, nil
	}
	if err := PrepareJS(ctx, side.Root); err != nil {
		return run.Result{}, err
	}
	npm, err := NpmTools(ctx, env)
	if err != nil {
		return run.Result{}, err
	}
	bin := filepath.Join(npm, "node_modules", "dependency-cruiser", "bin", "dependency-cruiser.mjs")
	version, err := prepareJSToolVersion(ctx, side.Root, bin)
	if err != nil {
		return run.Result{}, err
	}
	out, err := command(ctx, side.Root, nil, "bun", bin, "--config", env.Config(depcruiseConfig), "--output-type", "json", "packages", "scripts")
	if err != nil {
		return run.Result{}, err
	}
	findings, inputs, err := depcruiseParse(out)
	if err != nil {
		return run.Result{}, err
	}
	return run.Result{Version: version, Inputs: inputs, Findings: findings}, nil
}

// depcruiseParse reads dependency-cruiser's JSON. Exit 0 is a result, any other exit is not. Each
// violation of no-circular is one finding, keyed by its cycle rotated to start at its smallest
// module path, so the same cycle reported from two of its edges counts once. A graph with no
// TypeScript module means the TypeScript compiler did not load, and the TypeScript was not read.
// It returns the findings and the count of modules cruised.
func depcruiseParse(out output) ([]diag.Finding, int, error) {
	if out.Exit != 0 {
		return nil, 0, &run.Unreadable{Reason: fmt.Sprintf("dependency-cruiser exited %d: %s", out.Exit, lastLines(out.Stderr, 20))}
	}
	var doc struct {
		Summary struct {
			Violations []struct {
				Rule struct {
					Name string `json:"name"`
				} `json:"rule"`
				Cycle []struct {
					Name string `json:"name"`
				} `json:"cycle"`
			} `json:"violations"`
			TotalCruised int `json:"totalCruised"`
		} `json:"summary"`
		Modules []struct {
			Source string `json:"source"`
		} `json:"modules"`
	}
	if err := json.Unmarshal(out.Stdout, &doc); err != nil {
		return nil, 0, &run.Unreadable{Reason: fmt.Sprintf("dependency-cruiser's output does not parse as JSON: %v", err)}
	}
	typescript := false
	for _, m := range doc.Modules {
		if strings.HasSuffix(m.Source, ".ts") || strings.HasSuffix(m.Source, ".tsx") {
			typescript = true
			break
		}
	}
	if !typescript {
		return nil, 0, &run.Unreadable{Reason: fmt.Sprintf("no TypeScript module: the TypeScript compiler did not load (%d modules cruised)", doc.Summary.TotalCruised)}
	}
	var findings []diag.Finding
	seen := map[string]bool{}
	for _, v := range doc.Summary.Violations {
		if v.Rule.Name != "no-circular" || len(v.Cycle) == 0 {
			continue
		}
		names := make([]string, len(v.Cycle))
		first := 0
		for i, m := range v.Cycle {
			names[i] = m.Name
			if m.Name < names[first] {
				first = i
			}
		}
		names = append(append(make([]string, 0, len(names)), names[first:]...), names[:first]...)
		anchor := strings.Join(names, " -> ")
		if seen[anchor] {
			continue
		}
		seen[anchor] = true
		findings = append(findings, diag.Finding{
			Tool: census.Depcruise, Rule: "no-circular", Path: names[0], Message: "cycle", Anchor: anchor,
		})
	}
	return findings, doc.Summary.TotalCruised, nil
}

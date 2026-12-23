package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/runner"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

type runExit int

func (e runExit) Error() string { return fmt.Sprintf("exit status %d", e) }

func newRun(dir string, stdout, stderr io.Writer) *cobra.Command {
	var filters selection.Options
	var options runner.Options
	var changed, seed, runNumber string
	var samples, steps int
	cmd := &cobra.Command{Use: "run [model...]", Short: "Run the selected checks", RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		filters.Models = args
		flags := cmd.Flags()
		if flags.Changed("seed") {
			filters.Seed = &seed
		}
		if flags.Changed("samples") {
			filters.Samples = &samples
		}
		if flags.Changed("steps") {
			filters.Steps = &steps
		}
		options.Seed, options.Samples, options.Steps = seed, samples, steps
		if flags.Changed("changed-since") {
			filters.ChangedSince = &changed
		}
		packages := &selection.Packages{Run: checker.Capture}
		selected, err := selectRun(ctx, dir, filters, packages, stderr)
		if ctx.Err() != nil {
			if selected == nil && !filters.All {
				for _, id := range args {
					if !slices.ContainsFunc(selected, func(m selection.Model) bool { return m.ID == id }) {
						selected = append(selected, selection.Model{Model: manifest.Model{ID: id}})
					}
				}
			}
		} else if err != nil {
			return err
		}
		options.Depth = filters.Depth
		options.Jobs = filters.Jobs
		if ctx.Err() == nil && runner.NeedsRunNumber(selected, options.Depth) {
			n, err := runner.ParseRunNumber(flags.Changed("run-number"), runNumber)
			if err != nil {
				return err
			}
			options.RunNumber = n
		}
		r := runner.Runner{Root: packages.Root, Stdout: stdout, Stderr: stderr, Packages: packages.List}
		status, err := r.Run(ctx, selected, options)
		if err != nil {
			return err
		}
		if status != 0 {
			return runExit(status)
		}
		return nil
	}}
	flags := cmd.Flags()
	flags.BoolVar(&filters.All, "all", false, "select every model")
	flags.StringVar(&filters.Depth, "depth", "", "depth profile: ci, deep or sim")
	flags.BoolVar(&options.EnforceLimit, "enforce-limit", false, "stop each model at its depth's limit")
	flags.StringVar(&seed, "seed", "", "seed for sim")
	flags.IntVar(&samples, "samples", 0, "sample count for sim")
	flags.IntVar(&steps, "steps", 0, "step count for sim")
	flags.IntVar(&filters.Jobs, "jobs", runner.DefaultJobs, "maximum concurrent planted faults")
	flags.StringVar(&runNumber, "run-number", "", "deep run number for choosing a family shard")
	flags.StringArrayVar(&filters.Stages, "stage", nil, "run only this stage (repeatable)")
	flags.StringVar(&filters.Leg, "leg", "", "run this leg of the model's depth: its stages and the checks they decide")
	flags.StringArrayVar(&filters.Properties, "property", nil, "select this property (repeatable)")
	flags.StringVar(&changed, "changed-since", "", "compare this commit with HEAD")
	flags.StringVar(&options.Report, "report", "", "write Go test JSON events to this file")
	flags.StringVar(&options.Summary, "summary", "", "also write the Markdown summary to this file")
	return cmd
}

func newRunLeg(dir string, stdout, stderr io.Writer) *cobra.Command {
	var reportPath, summaryPath string
	cmd := &cobra.Command{Use: "run-leg <id>", Short: "Run one CI matrix leg from its declared inputs",
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runLeg(cmd.Context(), dir, args[0], reportPath, summaryPath, stdout, stderr)
		},
	}
	cmd.Flags().StringVar(&reportPath, "report", "", "write Go test JSON events to this file")
	cmd.Flags().StringVar(&summaryPath, "summary", "", "also write the Markdown summary to this file")
	return cmd
}

func runLeg(ctx context.Context, dir, id, reportPath, summaryPath string, stdout, stderr io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	const depth = "ci"
	modelID, _, _ := strings.Cut(id, "/")
	root, err := repoRoot(dir)
	if err != nil {
		return err
	}
	catalog, err := manifest.LoadModel(ctx, root, modelID)
	if err != nil {
		return err
	}
	models := catalog.Models()
	filters := selection.Options{Depth: depth, Models: []string{modelID}, Jobs: runner.CPUs}
	if raw := os.Getenv("MODELS_JOB_LIMIT"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 {
			return usageError{fmt.Errorf("MODELS_JOB_LIMIT must be a positive integer, got %q", raw)}
		}
		filters.Jobs = min(filters.Jobs, limit)
	}
	packages := &selection.Packages{Root: root, Run: checker.Capture}
	legs, err := selection.Matrix(ctx, root, models, filters, packages, stderr)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(legs, func(leg selection.Leg) bool { return leg.ID == id })
	if i < 0 {
		var ids []string
		for _, leg := range legs {
			ids = append(ids, leg.ID)
		}
		return &selection.Error{Message: fmt.Sprintf("run-leg: no leg %s at %s; available: %s", id, depth, strings.Join(ids, ", "))}
	}
	leg := legs[i]
	filters.Leg = leg.Leg
	selected, err := selection.Select(ctx, root, models, filters, packages, stderr)
	if err != nil {
		return err
	}
	if len(selected) != 1 {
		return &selection.Error{Message: fmt.Sprintf("run-leg: %s has no selected checks at %s", id, depth)}
	}
	r := runner.Runner{Root: root, Stdout: stdout, Stderr: stderr, Packages: packages.List}
	status, err := r.Run(ctx, selected, runner.Options{
		Depth: depth, Jobs: filters.Jobs, EnforceLimit: true, Report: reportPath, Summary: summaryPath, DeclaredInputLeg: &leg,
	})
	if err != nil {
		return err
	}
	if status != 0 {
		return runExit(status)
	}
	return nil
}

func selectRun(ctx context.Context, dir string, filters selection.Options, packages *selection.Packages, stderr io.Writer) ([]selection.Model, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := selection.CheckDepth("run", filters.Depth); err != nil {
		return nil, err
	}
	root, catalog, err := loadCatalog(ctx, dir)
	if err != nil {
		return nil, err
	}
	packages.Root = root
	return selection.Select(ctx, root, catalog.Models(), filters, packages, stderr)
}

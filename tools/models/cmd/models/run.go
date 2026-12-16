package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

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
				// The requested names are known even if there is no validated catalog.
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
		// The prebuilt Go test binaries `build-go --out` wrote, which a Bazel target hands its leg.
		if dir := os.Getenv("MODELS_GO_BINARIES"); dir != "" {
			abs, err := filepath.Abs(dir)
			if err != nil {
				return err
			}
			options.GoBinaries = abs
		}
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

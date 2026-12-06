package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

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
	var changed, seed, runNumber, checkpointDir string
	var samples, steps, checkpointMinutes int
	var deadline int64
	cmd := &cobra.Command{Use: "run [model...]", Short: "Run the selected checks", RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		filters.Models = args
		flags := cmd.Flags()
		switch {
		case checkpointDir == "" && (flags.Changed("checkpoint-minutes") || flags.Changed("deadline")):
			return &selection.Error{Message: "run: --checkpoint-minutes and --deadline need --checkpoint-dir"}
		case checkpointDir != "" && filters.Row == "":
			return &selection.Error{Message: "run: --checkpoint-dir holds one row's checkpoints; name the row with --row"}
		case checkpointMinutes <= 0:
			return &selection.Error{Message: "run: --checkpoint-minutes must be a positive integer"}
		case flags.Changed("deadline") && deadline <= 0:
			return &selection.Error{Message: "run: --deadline must be a positive Unix time in seconds"}
		}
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
		if ctx.Err() == nil && checkpointDir != "" && len(selected) == 1 {
			out, err := selection.Git(ctx, packages.Root, "rev-parse", "HEAD")
			if err != nil {
				return fmt.Errorf("--checkpoint-dir keeps the checkpoints of one commit, and the commit is unknown: %w", err)
			}
			var end time.Time
			if deadline > 0 {
				end = time.Unix(deadline, 0)
			}
			options.Checkpoints, err = runner.OpenCheckpoints(checkpointDir, selected[0].ID, filters.Depth, filters.Row, strings.TrimSpace(out), checkpointMinutes, end)
			if err != nil {
				return err
			}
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
	flags.StringVar(&filters.Row, "row", "", "run this row of the model's exhaustive stage: its checks, its faults and the baselines they read")
	flags.StringArrayVar(&filters.Properties, "property", nil, "select this property (repeatable)")
	flags.StringVar(&checkpointDir, "checkpoint-dir", "", "continue the row's TLC checks from their checkpoints in this directory, and keep them there")
	flags.IntVar(&checkpointMinutes, "checkpoint-minutes", 60, "minutes between TLC's checkpoints, with --checkpoint-dir")
	flags.Int64Var(&deadline, "deadline", 0, "Unix time in seconds when the build Job ends; the run stops its checks before it, with --checkpoint-dir")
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

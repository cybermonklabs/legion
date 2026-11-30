package main

import (
	"fmt"
	"io"
	"runtime"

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
	var changed, seed string
	var samples, steps int
	cmd := &cobra.Command{Use: "run [model...]", Short: "Run the selected checks", RunE: func(cmd *cobra.Command, args []string) error {
		if err := selection.CheckDepth(filters.Depth); err != nil {
			return err
		}
		root, err := repoRoot(dir)
		if err != nil {
			return err
		}
		ctx := cmd.Context()
		catalog, err := manifest.Load(ctx, root)
		if err != nil {
			return err
		}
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
		if flags.Changed("changed-since") {
			filters.ChangedSince = &changed
		}
		packages := &selection.Packages{Root: root, Run: checker.Capture}
		selected, err := selection.Select(ctx, root, catalog.Models(), filters, packages, stderr)
		if err != nil {
			return err
		}
		options.Depth = filters.Depth
		r := runner.Runner{Root: root, Stdout: stdout, Stderr: stderr, Packages: packages.List}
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
	flags.StringVar(&filters.Depth, "depth", "", "depth profile: ci or deep (sim is reserved for search)")
	flags.StringVar(&seed, "seed", "", "seed for sim")
	flags.IntVar(&samples, "samples", 0, "sample count for sim")
	flags.IntVar(&steps, "steps", 0, "step count for sim")
	flags.IntVar(&filters.Jobs, "jobs", runtime.NumCPU(), "maximum concurrent planted faults (reserved)")
	flags.StringArrayVar(&filters.Stages, "stage", nil, "run only this stage (repeatable)")
	flags.StringArrayVar(&filters.Properties, "property", nil, "select this property (repeatable)")
	flags.StringVar(&changed, "changed-since", "", "compare this commit with HEAD")
	flags.StringVar(&options.Report, "report", "", "write Go test JSON events to this file")
	flags.StringVar(&options.Summary, "summary", "", "also write the Markdown summary to this file")
	return cmd
}

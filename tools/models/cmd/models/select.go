package main

import (
	"encoding/json"
	"io"

	"github.com/spf13/cobra"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/selection"
)

func newSelect(dir string, stdout, stderr io.Writer) *cobra.Command {
	var filters selection.Options
	var changed string
	var lists bool
	var runner manifest.Runner
	runnerFlags := []string{"runner-memory-gib", "runner-cpus", "runner-minutes"}
	cmd := &cobra.Command{Use: "select", Short: "Print the CI matrix for the selected models", Args: usageArgs(cobra.NoArgs), RunE: func(cmd *cobra.Command, _ []string) error {
		ctx := cmd.Context()
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := selection.CheckDepth("select", filters.Depth); err != nil {
			return err
		}
		if filters.All && len(filters.Models) != 0 {
			return &selection.Error{Message: "select: use --all or --model, not both"}
		}
		given := 0
		for _, name := range runnerFlags {
			if cmd.Flags().Changed(name) {
				given++
			}
		}
		switch {
		case given != 0 && (!lists || filters.Depth != "deep"):
			return &selection.Error{Message: "select: the runner flags need --lists, at --depth deep"}
		case lists && filters.Depth != "deep":
			return &selection.Error{Message: "select: --lists needs --depth deep"}
		case given != 0 && given != len(runnerFlags):
			return &selection.Error{Message: "select: give --runner-memory-gib, --runner-cpus and --runner-minutes together, or none"}
		case given != 0 && (runner.MemoryGiB <= 0 || runner.CPUs <= 0 || runner.LimitMinutes <= 0):
			return &selection.Error{Message: "select: --runner-memory-gib, --runner-cpus and --runner-minutes must be positive"}
		}
		if cmd.Flags().Changed("changed-since") {
			filters.ChangedSince = &changed
		}
		named := filters.Models
		if lists {
			named = nil
		}
		root, catalog, err := loadCatalog(ctx, dir, named...)
		if err != nil {
			return err
		}
		packages := &selection.Packages{Root: root, Run: checker.Capture}
		if lists {
			landed := &runner
			if given == 0 {
				landed = nil
			}
			legs, err := selection.Lists(ctx, root, catalog.Models(), filters, landed, packages, stderr)
			if err != nil {
				return err
			}
			return json.NewEncoder(stdout).Encode(legs)
		}
		legs, err := selection.Matrix(ctx, root, catalog.Models(), filters, packages, stderr)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(legs)
	}}
	flags := cmd.Flags()
	flags.StringVar(&filters.Depth, "depth", "", "depth profile: ci or deep")
	flags.StringArrayVar(&filters.Models, "model", nil, "select this model (repeatable)")
	flags.BoolVar(&filters.All, "all", false, "select every model (the default)")
	flags.StringArrayVar(&filters.Stages, "stage", nil, "select this stage (repeatable)")
	flags.StringArrayVar(&filters.Properties, "property", nil, "select this property (repeatable)")
	flags.StringVar(&changed, "changed-since", "", "compare this commit with HEAD")
	flags.BoolVar(&lists, "lists", false, "at --depth deep, print each leg's route, --jobs and checks")
	flags.IntVar(&runner.MemoryGiB, runnerFlags[0], 0, "with --lists: the GiB of memory of the runner the legs landed on")
	flags.IntVar(&runner.CPUs, runnerFlags[1], 0, "with --lists: the CPUs of the runner the legs landed on")
	flags.IntVar(&runner.LimitMinutes, runnerFlags[2], 0, "with --lists: the job limit, in minutes, of the runner the legs landed on")
	return cmd
}

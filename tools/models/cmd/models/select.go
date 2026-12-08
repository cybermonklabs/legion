package main

import (
	"encoding/json"
	"io"

	"github.com/spf13/cobra"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/selection"
)

func newSelect(dir string, stdout, stderr io.Writer) *cobra.Command {
	var filters selection.Options
	var changed string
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
		if cmd.Flags().Changed("changed-since") {
			filters.ChangedSince = &changed
		}
		root, catalog, err := loadCatalog(ctx, dir)
		if err != nil {
			return err
		}
		legs, err := selection.Matrix(ctx, root, catalog.Models(), filters, &selection.Packages{Root: root, Run: checker.Capture}, stderr)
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
	return cmd
}

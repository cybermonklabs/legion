package main

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/quality/internal/plant"
	"github.com/sjawhar/legion/tools/quality/internal/textout"
)

func newPlant(stdout io.Writer) *cobra.Command {
	var repo string
	cmd := &cobra.Command{
		Use:   "plant",
		Short: "Write one finding for each tool of the report, one ShellCheck error, one path with no class and one SQL file sqruff cannot parse",
		Long: "plant writes the files of a planted pull request into a clean work tree: commit them on a scratch branch and open a " +
			"pull request, and its ci.yaml run shows every row of the quality report (the pr-title job). A pull request's run " +
			"starts no test job, so neither the census stop (//.github/scripts:quality_class_census) nor the ShellCheck stop " +
			"(//.github/scripts:shellcheck_changed) runs for it: they run in a merge group or a train, which the planted pull " +
			"request never enters. Close it without a merge.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, err := repoDir(cmd.Context(), repo)
			if err != nil {
				return err
			}
			if err := plant.Write(cmd.Context(), dir); err != nil {
				return err
			}
			files, err := plant.Files()
			if err != nil {
				return err
			}
			printer := textout.Printer{W: stdout}
			for _, p := range sortedKeys(files) {
				printer.Printf("planted %s\n", p)
			}
			if printer.Err != nil {
				return fmt.Errorf("write planted paths: %w", printer.Err)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "the repository's root (default: the root of the working directory's repository)")
	return cmd
}

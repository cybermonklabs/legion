package main

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/quality/internal/plant"
)

func newPlant(stdout io.Writer) *cobra.Command {
	var repo string
	cmd := &cobra.Command{
		Use:   "plant",
		Short: "Write one finding for each tool of the report, one ShellCheck error, one path with no class and one SQL file sqruff cannot parse",
		Long: "plant writes the files of a planted pull request into a clean work tree: commit them on a scratch branch and open a " +
			"pull request, and its lint job shows every row of the quality report and each of the two stops. Close it without a merge.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(_ *cobra.Command, _ []string) error {
			dir, err := repoDir(repo)
			if err != nil {
				return err
			}
			if err := plant.Write(dir); err != nil {
				return err
			}
			files, err := plant.Files()
			if err != nil {
				return err
			}
			for _, p := range sortedKeys(files) {
				fmt.Fprintf(stdout, "planted %s\n", p)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "the repository's root (default: the root of the working directory's repository)")
	return cmd
}

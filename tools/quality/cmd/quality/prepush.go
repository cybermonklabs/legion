package main

import (
	"fmt"
	"io"
	"os/exec"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/quality/internal/prepush"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// newPrepush is `quality prepush`: the checks CI selects for the change the checkout's HEAD
// makes, run on the merge of HEAD into the fetched target before a push. Exit 0 when every
// selected check passed, 1 when one failed or the run is incomplete, 2 for a usage error.
func newPrepush(stdout, stderr io.Writer) *cobra.Command {
	var o prepush.Options
	cmd := &cobra.Command{
		Use:   "prepush",
		Short: "Run the checks CI selects for this change, on the merge of HEAD into the fetched target, before a push",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if o.Jobs < 0 {
				return usageError{fmt.Errorf("--jobs is %d, and takes 0 (this machine's CPUs, at most eight and one for each 6 GiB of its memory) or more", o.Jobs)}
			}
			if gh, err := exec.LookPath("gh"); err == nil {
				o.GH = gh
			}
			res, err := prepush.Run(cmd.Context(), o, stdout, stderr)
			if err != nil {
				return err
			}
			if res.Verdict != run.StepPassed {
				return failed{}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&o.Repo, "repo", "", "the checkout to check (default: the repository of the working directory)")
	cmd.Flags().StringVar(&o.Target, "target", "", "the branch the change merges into (default: the open pull request's base, else main)")
	cmd.Flags().IntVar(&o.Jobs, "jobs", 0, "step processes at once (default: this machine's CPUs, at most eight and one for each 6 GiB of its memory)")
	cmd.Flags().StringVar(&o.Out, "out", "", "write this run's result to this JSON file (never read back)")
	return cmd
}

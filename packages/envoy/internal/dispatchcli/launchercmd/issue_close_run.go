package launchercmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchdaemon"
	"github.com/spf13/cobra"
)

func runIssueClose(cmd *cobra.Command, frame dispatchcli.Frame, out *clikit.Output, issue string) error {
	dry, _ := cmd.Flags().GetBool("dry-run")
	body, err := newDaemonClient(cmd, frame).IssueClose(cmd.Context(), dispatchdaemon.IssueCloseOptions{Issue: issue, Reason: daemonInput(cmd, "reason"), DryRun: dry})
	return emitDaemon(cmd, out, body, err)
}

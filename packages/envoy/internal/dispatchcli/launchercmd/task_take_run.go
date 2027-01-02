package launchercmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchdaemon"
	"github.com/spf13/cobra"
)

func runTaskTake(cmd *cobra.Command, frame dispatchcli.Frame, out *clikit.Output, task string) error {
	issue, _ := cmd.Flags().GetString("issue")
	dry, _ := cmd.Flags().GetBool("dry-run")
	body, err := newDaemonClient(cmd, frame).TaskTake(cmd.Context(), dispatchdaemon.TaskTakeOptions{Issue: issue, Task: task, DryRun: dry})
	return emitDaemon(cmd, out, body, err)
}

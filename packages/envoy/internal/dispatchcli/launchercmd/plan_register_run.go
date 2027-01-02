package launchercmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchdaemon"
	"github.com/spf13/cobra"
)

func runPlanRegister(cmd *cobra.Command, frame dispatchcli.Frame, out *clikit.Output, ref string) error {
	dry, _ := cmd.Flags().GetBool("dry-run")
	client := newDaemonClient(cmd, frame)
	if !dry {
		client.DispatchURL = frame.DispatchURL()
		client.Dispatch = dispatchTransport(frame, cmd, "")
		client.CheckOperation = func(method, path string, queryKeys ...string) error {
			if err := frame.CheckOperation(cmd.Context(), "", method, path, queryKeys...); err != nil {
				problem := asProblem(err)
				return &dispatchdaemon.Error{ExitCode: clikit.Failed, Code: problem.Code, Detail: problem.Detail}
			}
			return nil
		}
	}
	body, err := client.PlanRegister(cmd.Context(), dispatchdaemon.PlanRegisterOptions{
		Ref: ref, DryRun: dry, Cancellations: daemonInput(cmd, "cancellations-json"),
		Transfers: daemonInput(cmd, "transfers-json"), Archives: daemonInput(cmd, "archives-json"),
	})
	return emitDaemon(cmd, out, body, err)
}

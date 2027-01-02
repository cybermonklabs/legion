package launchercmd

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchlauncher"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func runTaskReport(cmd *cobra.Command, frame dispatchcli.Frame, out *clikit.Output) error {
	dry, _ := cmd.Flags().GetBool("dry-run")
	if dry {
		return printDryRun(cmd)
	}
	result, err := submitReport(cmd, frame)
	return emitSaved(cmd, out, result, err)
}

func submitReport(cmd *cobra.Command, frame dispatchcli.Frame) (dispatchlauncher.SendResult, error) {
	body, err := readBody(cmd, frame)
	if err != nil {
		return dispatchlauncher.SendResult{}, err
	}
	opts, err := writeOptions(cmd, frame, reportRoute)
	if err != nil {
		return dispatchlauncher.SendResult{}, err
	}
	return dispatchlauncher.Report(cmd.Context(), opts, body)
}

func writeOptions(cmd *cobra.Command, frame dispatchcli.Frame, route string) (dispatchlauncher.WriteOptions, error) {
	identity, socket, err := agentIdentity(cmd, frame)
	if err != nil {
		return dispatchlauncher.WriteOptions{}, err
	}
	if err := frame.CheckOperation(cmd.Context(), identity.Session, http.MethodPut, route); err != nil {
		return dispatchlauncher.WriteOptions{}, launcherError(err)
	}
	return dispatchlauncher.WriteOptions{
		SocketPath: socket.Path, SavedDir: identity.Saved, DispatchURL: frame.DispatchURL(),
		Doer: dispatchTransport(frame, cmd, identity.Session), Clock: frame.Clock(), Output: cmd.ErrOrStderr(),
	}, nil
}

func emitSaved(cmd *cobra.Command, out *clikit.Output, result dispatchlauncher.SendResult, err error) error {
	if err != nil {
		return launcherError(err)
	}
	if result.State == dispatchlauncher.SendPending {
		return nil
	}
	return out.Write(cmd.OutOrStdout(), clikit.Resource, []byte(result.Answer.Body), fmt.Sprintf("Dispatch confirmed request %s.\n", result.Key))
}

func printDryRun(cmd *cobra.Command) error {
	_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s: dry run, no action taken\n", cmd.CommandPath())
	return err
}

package launchercmd

import (
	"encoding/json"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchlauncher"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func runReport(cmd *cobra.Command, frame dispatchcli.Frame, out *clikit.Output) error {
	dry, _ := cmd.Flags().GetBool("dry-run")
	if dry {
		return printDryRun(cmd)
	}
	result, err := submitReport(cmd, frame)
	if err != nil {
		return launcherError(err)
	}
	ack := struct {
		Key    string `json:"key"`
		Saved  bool   `json:"saved"`
		Sent   bool   `json:"sent"`
		Status int    `json:"status,omitempty"`
	}{Key: result.Key, Saved: true, Sent: result.Sent}
	if result.State == dispatchlauncher.SendFinal {
		ack.Status = result.Answer.Status
	}
	data, err := json.Marshal(ack)
	if err != nil {
		return launcherError(err)
	}
	return out.Write(cmd.OutOrStdout(), clikit.Composite, append(data, '\n'), string(data)+"\n")
}

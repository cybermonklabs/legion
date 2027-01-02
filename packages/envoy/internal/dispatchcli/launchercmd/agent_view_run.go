package launchercmd

import (
	"encoding/json"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func runAgentView(cmd *cobra.Command, frame Frame, out *clikit.Output) error {
	identity, _, err := agentIdentity(cmd, frame)
	if err != nil {
		return err
	}
	body, err := json.MarshalIndent(identity, "", "  ")
	if err != nil {
		return launcherError(err)
	}
	body = append(body, '\n')
	return out.Write(cmd.OutOrStdout(), clikit.Resource, body, string(body))
}

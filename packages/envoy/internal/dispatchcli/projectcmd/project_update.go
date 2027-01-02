package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func projectUpdate() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "update KEY", Short: "Change a project's defaults.", Args: cobra.ExactArgs(1)}
	return cmd, dispatchcli.Command{Tool: "dispatch_config", Run: notBuilt, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Description: "Change a project's defaults.",
		Marks: clikit.Marks{Writes: true},
	}}
}

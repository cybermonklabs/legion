package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func checkDelete() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "delete NODE", Short: "Delete a check.", Args: cobra.ExactArgs(1)}
	return cmd, dispatchcli.Command{Tool: "dispatch_check", Run: notBuilt, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Description: "Delete a check.",
		Marks: clikit.Marks{Writes: true},
	}}
}

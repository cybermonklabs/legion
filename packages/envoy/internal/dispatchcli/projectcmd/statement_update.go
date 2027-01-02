package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func statementUpdate() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "update NODE", Short: "Change a spec statement.", Args: cobra.ExactArgs(1)}
	return cmd, dispatchcli.Command{Tool: "dispatch_requirement", Run: notBuilt, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Description: "Change a spec statement.",
		Marks: clikit.Marks{Writes: true},
	}}
}

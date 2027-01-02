package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func statementDelete() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "delete NODE", Short: "Delete a spec statement.", Args: cobra.ExactArgs(1)}
	return cmd, dispatchcli.Command{Tool: "dispatch_requirement", Run: notBuilt, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Description: "Delete a spec statement.",
		Marks: clikit.Marks{Writes: true},
	}}
}

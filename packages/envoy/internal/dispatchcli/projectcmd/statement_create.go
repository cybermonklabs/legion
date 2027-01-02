package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func statementCreate() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "create", Short: "Create a spec statement.", Args: cobra.NoArgs}
	return cmd, dispatchcli.Command{Tool: "dispatch_requirement", Run: notBuilt, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Description: "Create a spec statement.",
		Marks: clikit.Marks{Writes: true},
	}}
}

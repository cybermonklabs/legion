package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func checkCreate() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "create", Short: "Create a check that serves statements.", Args: cobra.NoArgs}
	return cmd, dispatchcli.Command{Tool: "dispatch_check", Run: notBuilt, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Description: "Create a check that serves statements.",
		Marks: clikit.Marks{Writes: true},
	}}
}

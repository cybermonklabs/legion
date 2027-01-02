package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func inboxView() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "view", Short: "Show the caller's inbox.", Args: cobra.NoArgs}
	return cmd, dispatchcli.Command{Tool: "dispatch_inbox", Run: notBuilt, Declaration: clikit.Declaration{
		Kind: clikit.Composite, Source: "dispatch", Description: "Show the caller's inbox.",
	}}
}

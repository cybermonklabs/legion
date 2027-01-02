package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func architectureSourceList() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "list", Short: "List a project's architecture sources.", Args: cobra.NoArgs}
	return cmd, dispatchcli.Command{Tool: "dispatch_architecture_source", Run: notBuilt, Declaration: clikit.Declaration{
		Kind: clikit.List, Source: "dispatch", Description: "List a project's architecture sources.",
	}}
}

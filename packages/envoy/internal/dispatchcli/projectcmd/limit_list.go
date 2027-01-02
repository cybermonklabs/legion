package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func limitList() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "list", Short: "List the caller's limits.", Args: cobra.NoArgs}
	return cmd, dispatchcli.Command{Tool: "dispatch_limits", Run: notBuilt, Declaration: clikit.Declaration{
		Kind: clikit.List, Source: "dispatch", Description: "List the caller's limits.",
	}}
}

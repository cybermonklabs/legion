package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func priorityList() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "list", Short: "List priorities.", Args: cobra.NoArgs}
	return cmd, dispatchcli.Command{Tool: "dispatch_priorities", Run: notBuilt, Declaration: clikit.Declaration{
		Kind: clikit.List, Source: "dispatch", Description: "List priorities.",
	}}
}
